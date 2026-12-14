-- 008_hikvision_deep_integration.sql: 第一阶段海康互联深度整合（User-Access-Token 授权、组织映射、人员改删销权与凭证回执追踪）

ALTER TABLE attendance_hikvision_config ADD COLUMN auth_username TEXT NOT NULL DEFAULT '';
ALTER TABLE attendance_hikvision_config ADD COLUMN auth_password TEXT NOT NULL DEFAULT '';
ALTER TABLE attendance_hikvision_config ADD COLUMN auth_redirect_url TEXT NOT NULL DEFAULT '';
ALTER TABLE attendance_hikvision_config ADD COLUMN root_depart_no TEXT NOT NULL DEFAULT '';
ALTER TABLE attendance_hikvision_config ADD COLUMN root_depart_name TEXT NOT NULL DEFAULT '';

ALTER TABLE attendance_employee ADD COLUMN hik_depart_no TEXT NOT NULL DEFAULT '';
ALTER TABLE attendance_employee ADD COLUMN hik_face_synced INTEGER NOT NULL DEFAULT 0;
ALTER TABLE attendance_employee ADD COLUMN hik_card_synced INTEGER NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS attendance_hik_dept_mapping (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    factory_code TEXT NOT NULL DEFAULT 'XINHE',
    factory_name TEXT NOT NULL DEFAULT '新和厂区',
    local_dept_name TEXT NOT NULL,
    hik_depart_no TEXT NOT NULL,
    hik_depart_name TEXT NOT NULL DEFAULT '',
    parent_depart_no TEXT NOT NULL DEFAULT '',
    is_root INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tenant_id, factory_code, local_dept_name)
);

CREATE INDEX IF NOT EXISTS idx_hik_dept_map_factory
    ON attendance_hik_dept_mapping (tenant_id, factory_code, deleted);
