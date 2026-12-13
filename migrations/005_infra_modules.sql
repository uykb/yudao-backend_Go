-- 落地并启用基础设施四大实用模块：
-- 1) 文件管理 (infra_file, menu_id=95)
-- 2) 参数配置管理 (infra_config, menu_id=10)
-- 3) 轻量异常与回调日志 (infra_api_error_log, menu_id=89)
-- 4) 系统运行状态实时监控 (menu_id=13060)

CREATE TABLE IF NOT EXISTS infra_file (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    config_id INTEGER NOT NULL DEFAULT 0,
    name TEXT NOT NULL DEFAULT '',
    path TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    type TEXT NOT NULL DEFAULT '',
    size INTEGER NOT NULL DEFAULT 0,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_infra_file_deleted_ctime ON infra_file(deleted, create_time DESC);

CREATE TABLE IF NOT EXISTS infra_config (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    category TEXT NOT NULL DEFAULT 'custom',
    type INTEGER NOT NULL DEFAULT 2,
    name TEXT NOT NULL DEFAULT '',
    config_key TEXT NOT NULL,
    value TEXT NOT NULL DEFAULT '',
    visible INTEGER NOT NULL DEFAULT 1,
    remark TEXT NOT NULL DEFAULT '',
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_infra_config_key_active ON infra_config(config_key) WHERE deleted = 0;

INSERT OR IGNORE INTO infra_config (category, type, name, config_key, value, visible, remark)
VALUES
    ('attendance', 1, '打卡防抖合并秒数', 'attendance.recalc.debounce.seconds', '3', 1, '海康门禁推送防抖窗口（秒）'),
    ('attendance', 1, '考勤导出最大天数', 'attendance.export.max_days', '93', 1, '单次 Excel 导出允许的最大日期跨度'),
    ('infra', 1, '异常日志保留天数', 'infra.error_log.retention_days', '30', 1, '系统自动清理超过保留天数的异常日志'),
    ('system', 1, '系统品牌名称', 'sys.brand.name', '耀威智能制造', 1, '前台展示的品牌名称');

CREATE TABLE IF NOT EXISTS infra_api_error_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    trace_id TEXT NOT NULL DEFAULT '',
    user_id INTEGER NOT NULL DEFAULT 0,
    user_type INTEGER NOT NULL DEFAULT 2,
    application_name TEXT NOT NULL DEFAULT 'yw-attendance-engine',
    request_method TEXT NOT NULL DEFAULT '',
    request_url TEXT NOT NULL DEFAULT '',
    request_params TEXT NOT NULL DEFAULT '',
    user_ip TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    exception_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    exception_name TEXT NOT NULL DEFAULT '',
    exception_message TEXT NOT NULL DEFAULT '',
    exception_root_cause_message TEXT NOT NULL DEFAULT '',
    exception_stack_trace TEXT NOT NULL DEFAULT '',
    result_code INTEGER NOT NULL DEFAULT 500,
    process_status INTEGER NOT NULL DEFAULT 0,
    process_time TEXT,
    process_user_id INTEGER NOT NULL DEFAULT 0,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_infra_errlog_time_status ON infra_api_error_log(deleted, process_status, exception_time DESC);

-- 对齐基础设施菜单挂接与顺序
UPDATE system_menu SET sort = 1, visible = 1, status = 0, deleted = 0 WHERE id = 14;
UPDATE system_menu SET parent_id = 2, name = '文件管理', path = 'file', component = 'infra/file/index', component_name = 'InfraFile', sort = 2, visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 95;
UPDATE system_menu SET parent_id = 2, name = '配置管理', path = 'config', component = 'infra/config/index', component_name = 'InfraConfig', sort = 3, visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 10;
UPDATE system_menu SET parent_id = 2, name = '异常日志', path = 'api-error-log', component = 'infra/apiErrorLog/index', component_name = 'InfraApiErrorLog', sort = 4, visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 89;

INSERT OR IGNORE INTO system_menu (
    id, name, permission, type, sort, parent_id, path, icon,
    component, component_name, status, visible, keep_alive, always_show, deleted
) VALUES (
    13060, '系统运行状态', 'infra:monitor:query', 2, 5, 2, 'monitor', 'ep:monitor',
    'infra/monitor/index', 'InfraMonitor', 0, 1, 1, 1, 0
);

-- 为已拥有定时任务菜单权限的角色同步授予文件管理、配置管理、异常日志与系统运行状态菜单权限
INSERT INTO system_role_menu (role_id, menu_id, tenant_id, deleted)
SELECT r.role_id, m.mid, r.tenant_id, 0
FROM system_role_menu r
CROSS JOIN (
    SELECT 95 AS mid
    UNION ALL SELECT 10
    UNION ALL SELECT 89
    UNION ALL SELECT 13060
) m
WHERE r.menu_id = 14
  AND r.deleted = 0
  AND NOT EXISTS (
      SELECT 1 FROM system_role_menu x
      WHERE x.role_id = r.role_id AND x.menu_id = m.mid AND x.deleted = 0
  );
