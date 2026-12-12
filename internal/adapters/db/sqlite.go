package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	_ "modernc.org/sqlite"

	"yw-attendance-engine/migrations"
)

const (
	// DefaultMmapSize sets 32 MiB mmap ceiling for 1 GB EC2 low-memory footprint.
	DefaultMmapSize int64 = 33554432
	// DefaultCacheSizeKiB sets ~8 MiB page cache (negative means KiB).
	DefaultCacheSizeKiB int = -8000
)

// PragmaSnapshot captures active SQLite PRAGMAs on WriteDB and ReadDB.
type PragmaSnapshot struct {
	JournalMode       string `json:"journal_mode"`
	Synchronous       int    `json:"synchronous"`
	MmapSize          int64  `json:"mmap_size"`
	CacheSize         int    `json:"cache_size"`
	WalAutocheckpoint int    `json:"wal_autocheckpoint"`
	ReadQueryOnly     int    `json:"read_query_only"`
}

// StoreStats exposes ReadDB and WriteDB pool telemetry.
type StoreStats struct {
	Read  sql.DBStats `json:"read"`
	Write sql.DBStats `json:"write"`
}

// Store manages explicitly split ReadDB (4..6 RO connections) and WriteDB (1 RW serialized connection).
type Store struct {
	DBPath       string
	WriteDSN     string
	ReadDSN      string
	ReadDB       *sql.DB
	WriteDB      *sql.DB
	writeMu      sync.Mutex
	readMaxConns int
}

// OpenSQLite initializes WriteDB first (creating file & WAL state) and then ReadDB.
func OpenSQLite(dbPath string, readMaxConns int, mmapSize int64, cacheSizeKiB int) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("dbPath must not be empty")
	}
	if readMaxConns < 4 {
		readMaxConns = 4
	} else if readMaxConns > 6 {
		readMaxConns = 6
	}
	if mmapSize < 0 {
		mmapSize = 0
	}
	if cacheSizeKiB == 0 {
		cacheSizeKiB = DefaultCacheSizeKiB
	}

	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve db path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}

	slashPath := filepath.ToSlash(absPath)
	writeDSN := fmt.Sprintf(
		"file:%s?mode=rwc&_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=mmap_size(%d)&_pragma=cache_size(%d)&_pragma=wal_autocheckpoint(0)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)",
		slashPath, mmapSize, cacheSizeKiB,
	)
	readDSN := fmt.Sprintf(
		"file:%s?mode=ro&_query_only=on&_pragma=query_only(ON)&_pragma=synchronous(NORMAL)&_pragma=mmap_size(%d)&_pragma=cache_size(%d)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)",
		slashPath, mmapSize, cacheSizeKiB,
	)

	writeDB, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("open WriteDB: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	if err := writeDB.Ping(); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("ping WriteDB: %w", err)
	}

	initPragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		fmt.Sprintf("PRAGMA mmap_size = %d;", mmapSize),
		fmt.Sprintf("PRAGMA cache_size = %d;", cacheSizeKiB),
		"PRAGMA wal_autocheckpoint = 0;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA temp_store = MEMORY;",
	}
	for _, stmt := range initPragmas {
		if _, err := writeDB.Exec(stmt); err != nil {
			_ = writeDB.Close()
			return nil, fmt.Errorf("apply %q on WriteDB: %w", stmt, err)
		}
	}

	readDB, err := sql.Open("sqlite", readDSN)
	if err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("open ReadDB: %w", err)
	}
	readDB.SetMaxOpenConns(readMaxConns)
	readDB.SetMaxIdleConns(readMaxConns)
	readDB.SetConnMaxLifetime(0)

	if err := readDB.Ping(); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		return nil, fmt.Errorf("ping ReadDB: %w", err)
	}

	return &Store{
		DBPath:       absPath,
		WriteDSN:     writeDSN,
		ReadDSN:      readDSN,
		ReadDB:       readDB,
		WriteDB:      writeDB,
		readMaxConns: readMaxConns,
	}, nil
}

// ApplyMigrations executes embedded *.sql files in lexical order inside a serialized write transaction.
func (s *Store) ApplyMigrations(ctx context.Context) error {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)

	return s.WithWriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			CREATE TABLE IF NOT EXISTS schema_migrations (
				version TEXT PRIMARY KEY,
				applied_at TEXT NOT NULL DEFAULT (datetime('now', '+8 hours'))
			)`); err != nil {
			return fmt.Errorf("bootstrap schema_migrations: %w", err)
		}

		for _, name := range files {
			var applied int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM schema_migrations WHERE version = ?`, name).Scan(&applied); err != nil {
				return fmt.Errorf("check migration %s: %w", name, err)
			}
			if applied > 0 {
				continue
			}

			rawSQL, err := fs.ReadFile(migrations.FS, name)
			if err != nil {
				return fmt.Errorf("read migration %s: %w", name, err)
			}
			if _, err := tx.ExecContext(ctx, string(rawSQL)); err != nil {
				return fmt.Errorf("exec migration %s: %w", name, err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version) VALUES (?)`, name); err != nil {
				return fmt.Errorf("record migration %s: %w", name, err)
			}
		}
		return nil
	})
}

// EnsureColumn checks PRAGMA table_info(table) and adds the column if missing.
func (s *Store) EnsureColumn(ctx context.Context, table, column, colDef string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	rows, err := s.WriteDB.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s);", table))
	if err != nil {
		return err
	}
	exists := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			if strings.EqualFold(name, column) {
				exists = true
				break
			}
		}
	}
	_ = rows.Close()
	if exists {
		return nil
	}
	_, err = s.WriteDB.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s;", table, column, colDef))
	return err
}

// WithWriteTx serializes a write transaction via writeMu on WriteDB (MaxOpenConns=1, _txlock=immediate).
func (s *Store) WithWriteTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.WriteDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin write tx: %w", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit write tx: %w", err)
	}
	return nil
}

// ExecWrite executes a single write statement serialized by writeMu.
func (s *Store) ExecWrite(ctx context.Context, query string, args ...any) (sql.Result, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.WriteDB.ExecContext(ctx, query, args...)
}

// WriteQueryRowInt64 executes an INSERT ... RETURNING id statement under writeMu and scans the returned int64.
func (s *Store) WriteQueryRowInt64(ctx context.Context, query string, args ...any) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var id int64
	err := s.WriteDB.QueryRowContext(ctx, query, args...).Scan(&id)
	return id, err
}

// Pragmas queries active PRAGMA settings from WriteDB and ReadDB.
func (s *Store) Pragmas(ctx context.Context) (PragmaSnapshot, error) {
	var snap PragmaSnapshot
	if err := s.WriteDB.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&snap.JournalMode); err != nil {
		return snap, err
	}
	if err := s.WriteDB.QueryRowContext(ctx, "PRAGMA synchronous;").Scan(&snap.Synchronous); err != nil {
		return snap, err
	}
	if err := s.WriteDB.QueryRowContext(ctx, "PRAGMA mmap_size;").Scan(&snap.MmapSize); err != nil {
		return snap, err
	}
	if err := s.WriteDB.QueryRowContext(ctx, "PRAGMA cache_size;").Scan(&snap.CacheSize); err != nil {
		return snap, err
	}
	if err := s.WriteDB.QueryRowContext(ctx, "PRAGMA wal_autocheckpoint;").Scan(&snap.WalAutocheckpoint); err != nil {
		return snap, err
	}
	if err := s.ReadDB.QueryRowContext(ctx, "PRAGMA query_only;").Scan(&snap.ReadQueryOnly); err != nil {
		return snap, err
	}
	return snap, nil
}

// Stats returns pool statistics for ReadDB and WriteDB.
func (s *Store) Stats() StoreStats {
	return StoreStats{
		Read:  s.ReadDB.Stats(),
		Write: s.WriteDB.Stats(),
	}
}

// Close closes ReadDB and WriteDB without forcing a manual WAL checkpoint,
// preserving Litestream's exclusive checkpoint ownership.
func (s *Store) Close() error {
	var errs []string
	if s.ReadDB != nil {
		if err := s.ReadDB.Close(); err != nil {
			errs = append(errs, "readDB: "+err.Error())
		}
	}
	if s.WriteDB != nil {
		if err := s.WriteDB.Close(); err != nil {
			errs = append(errs, "writeDB: "+err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}
