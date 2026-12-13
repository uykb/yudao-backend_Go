package db_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"yw-attendance-engine/internal/adapters/db"
)

func TestOpenSQLite_PragmasMigrationsAndReadOnlyPool(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")

	store, err := db.OpenSQLite(dbPath, 5, db.DefaultMmapSize, db.DefaultCacheSizeKiB)
	require.NoError(t, err)
	defer store.Close()

	require.NoError(t, store.ApplyMigrations(ctx))

	// 1. Verify SQLite PRAGMAs
	snap, err := store.Pragmas(ctx)
	require.NoError(t, err)
	require.Equal(t, "wal", snap.JournalMode)
	require.Equal(t, 1, snap.Synchronous) // NORMAL = 1
	require.Equal(t, 0, snap.WalAutocheckpoint)
	require.Equal(t, 1, snap.ReadQueryOnly)

	// 2. Verify all 28 domain/system tables + schema_migrations exist
	expectedTables := []string{
		"schema_migrations",
		"attendance_employee",
		"attendance_raw_record",
		"attendance_daily_summary",
		"attendance_shift_rule",
		"attendance_hikvision_config",
		"attendance_device",
		"attendance_month_close",
		"attendance_feishu_config",
		"attendance_proxy_application",
		"attendance_weekly_rank_config",
		"attendance_leave_record",
		"hrm_employee",
		"hrm_attendance_leave",
		"system_users",
		"system_role",
		"system_user_role",
		"system_menu",
		"system_role_menu",
		"system_dept",
		"system_post",
		"system_dict_type",
		"system_dict_data",
		"bpm_process_instance",
		"bpm_task",
		"infra_job",
		"infra_job_log",
		"system_feishu_app_config",
		"sys_kv_cache",
	}
	for _, tbl := range expectedTables {
		var name string
		err := store.ReadDB.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name)
		require.NoError(t, err, "expected table %s to exist", tbl)
		require.Equal(t, tbl, name)
	}

	// 3. Verify ReadDB rejects writes (mode=ro & query_only=ON)
	_, err = store.ReadDB.ExecContext(ctx,
		`INSERT INTO sys_kv_cache (k, v, expire_at) VALUES ('ro_test', 'fail', 0)`)
	require.Error(t, err)

	// 4. Verify WriteDB writes and ReadDB reads
	_, err = store.ExecWrite(ctx,
		`INSERT INTO sys_kv_cache (k, v, expire_at) VALUES ('rw_test', 'ok', 0)`)
	require.NoError(t, err)

	var gotVal string
	err = store.ReadDB.QueryRowContext(ctx,
		`SELECT v FROM sys_kv_cache WHERE k='rw_test'`).Scan(&gotVal)
	require.NoError(t, err)
	require.Equal(t, "ok", gotVal)
}

func TestLocalTimeAndNullLocalTime(t *testing.T) {
	var lt db.LocalTime
	require.NoError(t, lt.Scan("2026-04-15 08:30:45"))
	require.Equal(t, 2026, lt.Time.Year())
	require.Equal(t, time.April, lt.Time.Month())
	require.Equal(t, 15, lt.Time.Day())
	require.Equal(t, 8, lt.Time.Hour())
	require.Equal(t, 30, lt.Time.Minute())
	require.Equal(t, 45, lt.Time.Second())

	var nlt db.NullLocalTime
	require.NoError(t, nlt.Scan(nil))
	require.False(t, nlt.Valid)

	require.NoError(t, nlt.Scan("2026-04-15T20:05:00Z"))
	require.True(t, nlt.Valid)
	require.Equal(t, 16, nlt.Time.Day())
	require.Equal(t, 4, nlt.Time.Hour())

	require.NoError(t, nlt.Scan("2026-04-15T20:05:00+08:00"))
	require.True(t, nlt.Valid)
	require.Equal(t, 15, nlt.Time.Day())
	require.Equal(t, 20, nlt.Time.Hour())
}

func TestHotCache_PersistenceSetNXAndExpiry(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "cache.db")

	store, err := db.OpenSQLite(dbPath, 4, db.DefaultMmapSize, db.DefaultCacheSizeKiB)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.ApplyMigrations(ctx))

	cache := db.NewHotCache(store)
	require.NoError(t, cache.Set(ctx, "yw_go_token:abc", `{"userId":1}`, 1*time.Hour))

	val, ok := cache.Get(ctx, "yw_go_token:abc")
	require.True(t, ok)
	require.Equal(t, `{"userId":1}`, val)

	// New HotCache on same SQLite store should reload persisted keys
	reloaded := db.NewHotCache(store)
	val2, ok := reloaded.Get(ctx, "yw_go_token:abc")
	require.True(t, ok)
	require.Equal(t, `{"userId":1}`, val2)

	// SetNX should succeed once, then return false
	locked, err := reloaded.SetNX(ctx, "infra:job:run:1:202604150800", "1", 5*time.Minute)
	require.NoError(t, err)
	require.True(t, locked)

	lockedAgain, err := reloaded.SetNX(ctx, "infra:job:run:1:202604150800", "1", 5*time.Minute)
	require.NoError(t, err)
	require.False(t, lockedAgain)

	// SetNXMemory should dedup purely in RAM
	require.True(t, reloaded.SetNXMemory("hik:dedup:1", "1", 5*time.Minute))
	require.False(t, reloaded.SetNXMemory("hik:dedup:1", "1", 5*time.Minute))

	// Del deletes key from memory and SQLite
	require.NoError(t, reloaded.Del(ctx, "yw_go_token:abc"))
	_, ok = reloaded.Get(ctx, "yw_go_token:abc")
	require.False(t, ok)

	// SetNX must NOT poison in-memory cache when key already exists in SQLite
	require.NoError(t, reloaded.Set(ctx, "nx:existing:key", "original-val", 5*time.Minute))
	cacheCold := db.NewHotCache(store)
	okNX, err := cacheCold.SetNX(ctx, "nx:existing:key", "new-val", 5*time.Minute)
	require.NoError(t, err)
	require.False(t, okNX)
	gotVal, okGet := cacheCold.Get(ctx, "nx:existing:key")
	require.True(t, okGet)
	require.Equal(t, "original-val", gotVal)
}
