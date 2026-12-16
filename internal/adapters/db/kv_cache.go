package db

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

type cacheEntry struct {
	value    string
	expireAt int64 // unix seconds; 0 means never expires
	persist  bool
}

// HotCache replaces Redis with an in-memory TTL store optionally backed by SQLite sys_kv_cache
// so login sessions and Feishu/job dedup locks survive process restarts.
type HotCache struct {
	store *Store
	mu    sync.RWMutex
	items map[string]cacheEntry
}

// NewHotCache initializes the in-memory cache and warms persisted non-expired keys from SQLite.
func NewHotCache(store *Store) *HotCache {
	hc := &HotCache{
		store: store,
		items: make(map[string]cacheEntry, 256),
	}
	if store != nil && store.ReadDB != nil {
		hc.warmLoad(context.Background())
	}
	return hc
}

func (hc *HotCache) warmLoad(ctx context.Context) {
	nowUnix := time.Now().Unix()
	rows, err := hc.store.ReadDB.QueryContext(ctx, `
		SELECT k, v, expire_at FROM sys_kv_cache
		WHERE expire_at = 0 OR expire_at > ?`, nowUnix)
	if err != nil {
		return
	}
	defer rows.Close()

	hc.mu.Lock()
	defer hc.mu.Unlock()
	for rows.Next() {
		var k, v string
		var exp int64
		if err := rows.Scan(&k, &v, &exp); err == nil {
			hc.items[k] = cacheEntry{value: v, expireAt: exp, persist: true}
		}
	}
}

// StartSweeper periodically removes expired keys from memory and sys_kv_cache.
func (hc *HotCache) StartSweeper(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			nowUnix := time.Now().Unix()
			hc.mu.Lock()
			for k, ent := range hc.items {
				if ent.expireAt > 0 && ent.expireAt <= nowUnix {
					delete(hc.items, k)
				}
			}
			hc.mu.Unlock()

			if hc.store != nil {
				_, _ = hc.store.ExecWrite(ctx, `DELETE FROM sys_kv_cache WHERE expire_at > 0 AND expire_at <= ?`, nowUnix)
			}
		}
	}
}

// Get retrieves a non-expired value from memory, falling back to ReadDB if store is attached.
func (hc *HotCache) Get(ctx context.Context, key string) (string, bool) {
	nowUnix := time.Now().Unix()
	hc.mu.RLock()
	ent, ok := hc.items[key]
	hc.mu.RUnlock()
	if ok {
		if ent.expireAt > 0 && ent.expireAt <= nowUnix {
			hc.mu.Lock()
			if latest, still := hc.items[key]; still && latest.expireAt > 0 && latest.expireAt <= nowUnix {
				delete(hc.items, key)
			}
			hc.mu.Unlock()
			return "", false
		}
		return ent.value, true
	}

	if hc.store == nil || hc.store.ReadDB == nil {
		return "", false
	}
	var val string
	var exp int64
	err := hc.store.ReadDB.QueryRowContext(ctx, `
		SELECT v, expire_at FROM sys_kv_cache WHERE k = ? LIMIT 1`, key).Scan(&val, &exp)
	if err != nil {
		return "", false
	}
	if exp > 0 && exp <= nowUnix {
		return "", false
	}
	hc.mu.Lock()
	hc.items[key] = cacheEntry{value: val, expireAt: exp, persist: true}
	hc.mu.Unlock()
	return val, true
}

// Set stores a key-value pair in memory and persists it to sys_kv_cache.
func (hc *HotCache) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	exp := calcExpireAt(ttl)
	hc.mu.Lock()
	hc.items[key] = cacheEntry{value: val, expireAt: exp, persist: true}
	hc.mu.Unlock()

	if hc.store == nil {
		return nil
	}
	_, err := hc.store.ExecWrite(ctx, `
		INSERT INTO sys_kv_cache (k, v, expire_at, updated_at)
		VALUES (?, ?, ?, datetime('now', '+8 hours'))
		ON CONFLICT(k) DO UPDATE SET
			v = excluded.v,
			expire_at = excluded.expire_at,
			updated_at = excluded.updated_at`,
		key, val, exp)
	return err
}

// SetNX atomically sets a key only if absent/expired, persisting to sys_kv_cache so dedup locks survive restarts.
func (hc *HotCache) SetNX(ctx context.Context, key, val string, ttl time.Duration) (bool, error) {
	nowUnix := time.Now().Unix()
	exp := calcExpireAt(ttl)

	hc.mu.RLock()
	if ent, ok := hc.items[key]; ok && (ent.expireAt == 0 || ent.expireAt > nowUnix) {
		hc.mu.RUnlock()
		return false, nil
	}
	hc.mu.RUnlock()

	if hc.store == nil {
		hc.mu.Lock()
		defer hc.mu.Unlock()
		if ent, ok := hc.items[key]; ok && (ent.expireAt == 0 || ent.expireAt > nowUnix) {
			return false, nil
		}
		hc.items[key] = cacheEntry{value: val, expireAt: exp, persist: true}
		return true, nil
	}

	inserted := false
	err := hc.store.WithWriteTx(ctx, func(tx *sql.Tx) error {
		var existingExp int64
		err := tx.QueryRowContext(ctx, `SELECT expire_at FROM sys_kv_cache WHERE k = ? LIMIT 1`, key).Scan(&existingExp)
		if err == nil && (existingExp == 0 || existingExp > nowUnix) {
			inserted = false
			return nil
		}
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO sys_kv_cache (k, v, expire_at, updated_at)
			VALUES (?, ?, ?, datetime('now', '+8 hours'))
			ON CONFLICT(k) DO UPDATE SET
				v = excluded.v,
				expire_at = excluded.expire_at,
				updated_at = excluded.updated_at`,
			key, val, exp)
		if err == nil {
			inserted = true
		}
		return err
	})
	if err != nil {
		return false, err
	}
	if inserted {
		hc.mu.Lock()
		hc.items[key] = cacheEntry{value: val, expireAt: exp, persist: true}
		hc.mu.Unlock()
	}
	return inserted, nil
}

func (hc *HotCache) evictIfFullLocked(nowUnix int64) {
	if len(hc.items) < 10000 {
		return
	}
	for k, ent := range hc.items {
		if ent.expireAt > 0 && ent.expireAt <= nowUnix {
			delete(hc.items, k)
		}
	}
	if len(hc.items) >= 10000 {
		evicted := 0
		for k, ent := range hc.items {
			if !ent.persist {
				delete(hc.items, k)
				evicted++
				if evicted >= 2000 {
					break
				}
			}
		}
	}
}

// SetMemory stores a key-value pair in memory only (persist=false, zero disk I/O),
// reusing the 10,000-entry eviction policy.
func (hc *HotCache) SetMemory(key, val string, ttl time.Duration) {
	nowUnix := time.Now().Unix()
	exp := calcExpireAt(ttl)

	hc.mu.Lock()
	defer hc.mu.Unlock()
	if _, exists := hc.items[key]; !exists {
		hc.evictIfFullLocked(nowUnix)
	}
	hc.items[key] = cacheEntry{value: val, expireAt: exp, persist: false}
}

// GetMemory retrieves a non-expired value strictly from in-memory items without touching ReadDB.
func (hc *HotCache) GetMemory(key string) (string, bool) {
	nowUnix := time.Now().Unix()
	hc.mu.RLock()
	ent, ok := hc.items[key]
	hc.mu.RUnlock()
	if !ok {
		return "", false
	}
	if ent.expireAt > 0 && ent.expireAt <= nowUnix {
		hc.mu.Lock()
		if latest, still := hc.items[key]; still && latest.expireAt > 0 && latest.expireAt <= nowUnix {
			delete(hc.items, key)
		}
		hc.mu.Unlock()
		return "", false
	}
	return ent.value, true
}

// SetNXMemory sets a key in memory only (zero disk I/O), ideal for high-frequency webhook replay dedup.
func (hc *HotCache) SetNXMemory(key, val string, ttl time.Duration) bool {
	nowUnix := time.Now().Unix()
	exp := calcExpireAt(ttl)

	hc.mu.Lock()
	defer hc.mu.Unlock()
	if ent, ok := hc.items[key]; ok && (ent.expireAt == 0 || ent.expireAt > nowUnix) {
		return false
	}
	hc.evictIfFullLocked(nowUnix)
	hc.items[key] = cacheEntry{value: val, expireAt: exp, persist: false}
	return true
}

// Del removes a key from memory and sys_kv_cache.
func (hc *HotCache) Del(ctx context.Context, key string) error {
	hc.mu.Lock()
	delete(hc.items, key)
	hc.mu.Unlock()

	if hc.store == nil {
		return nil
	}
	_, err := hc.store.ExecWrite(ctx, `DELETE FROM sys_kv_cache WHERE k = ?`, key)
	return err
}

// Size returns current number of entries in memory.
func (hc *HotCache) Size() int {
	hc.mu.RLock()
	defer hc.mu.RUnlock()
	return len(hc.items)
}

func calcExpireAt(ttl time.Duration) int64 {
	if ttl <= 0 {
		return 0
	}
	return time.Now().Add(ttl).Unix()
}
