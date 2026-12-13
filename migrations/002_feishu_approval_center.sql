-- ============================================================================
-- 通用模块化飞书审批定义与 API 字段映射中心表
-- 支持多业务场景（车间考勤代申请、金蝶云星空 ERP 单据审核、自定义扩展模块等）
-- ============================================================================

CREATE TABLE IF NOT EXISTS feishu_approval_definition (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    module_code TEXT NOT NULL DEFAULT 'custom',
    biz_code TEXT NOT NULL DEFAULT '',
    approval_code TEXT NOT NULL,
    approval_name TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    form_schema_json TEXT NOT NULL DEFAULT '[]',
    flow_nodes_json TEXT NOT NULL DEFAULT '[]',
    viewer_config_json TEXT NOT NULL DEFAULT '{}',
    field_mappings_json TEXT NOT NULL DEFAULT '[]',
    target_config_json TEXT NOT NULL DEFAULT '{}',
    subscribed INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    last_sync_time TEXT NOT NULL DEFAULT '',
    last_sync_status TEXT NOT NULL DEFAULT '',
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tenant_id, approval_code)
);

CREATE INDEX IF NOT EXISTS idx_feishu_approval_def_module
    ON feishu_approval_definition(tenant_id, module_code, deleted);
