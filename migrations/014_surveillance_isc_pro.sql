-- 014_surveillance_isc_pro.sql: Hierarchical surveillance regions for Hikvision iSC Pro integration

CREATE TABLE IF NOT EXISTS surveillance_region (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_id INTEGER NOT NULL DEFAULT 1,
    region_code TEXT NOT NULL DEFAULT '',
    region_name TEXT NOT NULL DEFAULT '',
    parent_code TEXT NOT NULL DEFAULT '',
    region_path TEXT NOT NULL DEFAULT '',
    factory_code TEXT NOT NULL DEFAULT 'XINHE',
    sort INTEGER NOT NULL DEFAULT 0,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_surv_region_unique
    ON surveillance_region(tenant_id, provider_id, region_code) WHERE deleted = 0;

CREATE INDEX IF NOT EXISTS idx_surv_region_parent
    ON surveillance_region(tenant_id, provider_id, parent_code) WHERE deleted = 0;
