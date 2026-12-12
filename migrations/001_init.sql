-- 001_init.sql: Full 28-table SQLite (WAL) schema for yw-attendance-engine.
-- All timestamps use Asia/Shanghai wall-clock strings: datetime('now', '+8 hours').
-- All boolean flags use INTEGER (0 = false, 1 = true).

CREATE TABLE IF NOT EXISTS schema_migrations (
    version TEXT PRIMARY KEY,
    applied_at TEXT NOT NULL DEFAULT (datetime('now', '+8 hours'))
);

-- ============================================================================
-- 1. 考勤核心域 (11 tables)
-- ============================================================================

CREATE TABLE IF NOT EXISTS attendance_employee (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    employee_no TEXT NOT NULL,
    name TEXT NOT NULL,
    factory_name TEXT NOT NULL DEFAULT '新和厂区',
    dept_id INTEGER NOT NULL DEFAULT 0,
    dept_name TEXT NOT NULL DEFAULT '',
    card_number TEXT NOT NULL DEFAULT '',
    face_id TEXT NOT NULL DEFAULT '',
    face_url TEXT NOT NULL DEFAULT '',
    hik_person_no TEXT NOT NULL DEFAULT '',
    sync_status INTEGER NOT NULL DEFAULT 0,
    sync_error TEXT NOT NULL DEFAULT '',
    sync_time TEXT,
    gender INTEGER NOT NULL DEFAULT 1,
    mobile TEXT NOT NULL DEFAULT '',
    id_card TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    entry_date TEXT,
    remark TEXT NOT NULL DEFAULT '',
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_att_emp_tenant ON attendance_employee(tenant_id, employee_no, factory_name);
CREATE UNIQUE INDEX IF NOT EXISTS uk_att_emp_tenant_empno ON attendance_employee(tenant_id, employee_no) WHERE deleted = 0;

CREATE TABLE IF NOT EXISTS attendance_raw_record (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    device_sn TEXT NOT NULL DEFAULT '',
    channel_no INTEGER NOT NULL DEFAULT 1,
    direction INTEGER NOT NULL DEFAULT 0,
    employee_no TEXT NOT NULL DEFAULT '',
    employee_name TEXT NOT NULL DEFAULT '',
    card_number TEXT NOT NULL DEFAULT '',
    punch_time TEXT NOT NULL,
    raw_punch_time TEXT,
    calibration_offset_seconds INTEGER NOT NULL DEFAULT 0,
    verify_mode TEXT NOT NULL DEFAULT 'FACE',
    source_type TEXT NOT NULL DEFAULT 'HIKVISION_OPEN',
    process_status INTEGER NOT NULL DEFAULT 0,
    raw_payload TEXT NOT NULL DEFAULT '',
    access_type INTEGER NOT NULL DEFAULT 2,
    auth_result INTEGER NOT NULL DEFAULT 1,
    sec_msg_code TEXT NOT NULL DEFAULT '',
    factory_name TEXT NOT NULL DEFAULT '新和厂区',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_att_raw_punch ON attendance_raw_record(tenant_id, punch_time);
CREATE INDEX IF NOT EXISTS idx_att_raw_emp ON attendance_raw_record(tenant_id, employee_no, factory_name);

CREATE TABLE IF NOT EXISTS attendance_daily_summary (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    attendance_date TEXT NOT NULL,
    employee_no TEXT NOT NULL,
    employee_name TEXT NOT NULL DEFAULT '',
    factory_name TEXT NOT NULL DEFAULT '新和厂区',
    dept_id INTEGER NOT NULL DEFAULT 0,
    dept_name TEXT NOT NULL DEFAULT '',
    shift_code TEXT NOT NULL DEFAULT 'DAY_SHIFT',
    clock_in_time TEXT,
    clock_out_time TEXT,
    clock_in_device TEXT NOT NULL DEFAULT '',
    clock_out_device TEXT NOT NULL DEFAULT '',
    actual_work_hours REAL NOT NULL DEFAULT 0,
    status INTEGER NOT NULL DEFAULT 0,
    late_minutes INTEGER NOT NULL DEFAULT 0,
    early_minutes INTEGER NOT NULL DEFAULT 0,
    is_manual_modified INTEGER NOT NULL DEFAULT 0,
    modify_reason TEXT NOT NULL DEFAULT '',
    modify_user TEXT NOT NULL DEFAULT '',
    modify_time TEXT,
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tenant_id, attendance_date, employee_no, factory_name)
);

CREATE INDEX IF NOT EXISTS idx_att_sum_date ON attendance_daily_summary(tenant_id, attendance_date, factory_name);

CREATE TABLE IF NOT EXISTS attendance_shift_rule (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    shift_code TEXT NOT NULL,
    shift_name TEXT NOT NULL,
    start_time TEXT NOT NULL,
    end_time TEXT NOT NULL,
    is_cross_day INTEGER NOT NULL DEFAULT 0,
    clock_in_window_start TEXT NOT NULL DEFAULT '',
    clock_in_window_end TEXT NOT NULL DEFAULT '',
    clock_out_window_start TEXT NOT NULL DEFAULT '',
    clock_out_window_end TEXT NOT NULL DEFAULT '',
    late_tolerance_minutes INTEGER NOT NULL DEFAULT 0,
    early_tolerance_minutes INTEGER NOT NULL DEFAULT 0,
    standard_work_hours REAL NOT NULL DEFAULT 11.0,
    status INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tenant_id, shift_code)
);

CREATE TABLE IF NOT EXISTS attendance_hikvision_config (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    factory_code TEXT NOT NULL,
    factory_name TEXT NOT NULL,
    app_key TEXT NOT NULL DEFAULT '',
    app_secret TEXT NOT NULL DEFAULT '',
    verification_token TEXT NOT NULL DEFAULT '',
    encrypt_key TEXT NOT NULL DEFAULT '',
    team_no TEXT NOT NULL DEFAULT '',
    api_base_url TEXT NOT NULL DEFAULT 'https://open-api.hikiot.com',
    auto_sync_employee INTEGER NOT NULL DEFAULT 1,
    enabled INTEGER NOT NULL DEFAULT 1,
    remark TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS attendance_device (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    device_sn TEXT NOT NULL,
    channel_no INTEGER NOT NULL DEFAULT 1,
    name TEXT NOT NULL DEFAULT '',
    direction INTEGER NOT NULL DEFAULT 0,
    location TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    last_heartbeat_time TEXT,
    factory_code TEXT NOT NULL DEFAULT 'XINHE',
    factory_name TEXT NOT NULL DEFAULT '新和',
    remark TEXT NOT NULL DEFAULT '',
    calibration_mode TEXT NOT NULL DEFAULT 'AUTO',
    time_offset_seconds INTEGER NOT NULL DEFAULT 0,
    observed_offset_seconds INTEGER NOT NULL DEFAULT 0,
    last_calibrated_at TEXT,
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tenant_id, device_sn, channel_no, deleted)
);

CREATE TABLE IF NOT EXISTS attendance_month_close (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    factory_name TEXT NOT NULL,
    year_month TEXT NOT NULL,
    status INTEGER NOT NULL DEFAULT 1,
    summary_count INTEGER NOT NULL DEFAULT 0,
    total_work_hours REAL NOT NULL DEFAULT 0,
    purged_raw_count INTEGER NOT NULL DEFAULT 0,
    closed_by TEXT NOT NULL DEFAULT '',
    closed_at TEXT,
    remark TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tenant_id, factory_name, year_month)
);

CREATE TABLE IF NOT EXISTS attendance_feishu_config (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    factory_name TEXT NOT NULL,
    notify_webhook_url TEXT NOT NULL DEFAULT '',
    notify_enabled INTEGER NOT NULL DEFAULT 0,
    notify_time TEXT NOT NULL DEFAULT '09:30',
    proxy_approval_code TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tenant_id, factory_name)
);

CREATE TABLE IF NOT EXISTS attendance_proxy_application (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    factory_name TEXT NOT NULL DEFAULT '新和厂区',
    employee_no TEXT NOT NULL DEFAULT '',
    employee_name TEXT NOT NULL DEFAULT '',
    apply_type TEXT NOT NULL DEFAULT 'MAKEUP',
    leave_type TEXT NOT NULL DEFAULT '',
    start_time TEXT NOT NULL,
    end_time TEXT,
    hours REAL NOT NULL DEFAULT 0,
    reason TEXT NOT NULL DEFAULT '',
    applicant_name TEXT NOT NULL DEFAULT '',
    feishu_instance_code TEXT NOT NULL DEFAULT '',
    approval_status INTEGER NOT NULL DEFAULT 1,
    applied_to_attendance INTEGER NOT NULL DEFAULT 0,
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS attendance_weekly_rank_config (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    name TEXT NOT NULL DEFAULT '上周考勤排行榜',
    enabled INTEGER NOT NULL DEFAULT 0,
    push_weekday INTEGER NOT NULL DEFAULT 1,
    push_time TEXT NOT NULL DEFAULT '08:00',
    role_id TEXT NOT NULL DEFAULT '',
    operator_user_id TEXT NOT NULL DEFAULT '',
    chat_id TEXT NOT NULL DEFAULT '',
    punch_hour_start INTEGER NOT NULL DEFAULT 6,
    punch_hour_end INTEGER NOT NULL DEFAULT 8,
    last_push_time TEXT,
    last_push_status TEXT NOT NULL DEFAULT '',
    last_push_msg TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tenant_id)
);

CREATE TABLE IF NOT EXISTS attendance_leave_record (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    factory_name TEXT NOT NULL DEFAULT '新和厂区',
    employee_no TEXT NOT NULL DEFAULT '',
    employee_name TEXT NOT NULL DEFAULT '',
    leave_type TEXT NOT NULL DEFAULT '请假',
    start_time TEXT NOT NULL,
    end_time TEXT NOT NULL,
    leave_hours REAL NOT NULL DEFAULT 0,
    approval_status INTEGER NOT NULL DEFAULT 1,
    feishu_instance_code TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

-- ============================================================================
-- 2. HRM 联动域 (2 tables)
-- ============================================================================

CREATE TABLE IF NOT EXISTS hrm_employee (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    job_number TEXT,
    mobile TEXT,
    id_type INTEGER,
    id_number TEXT,
    sex INTEGER NOT NULL DEFAULT 1,
    dept_id INTEGER,
    post_name TEXT NOT NULL DEFAULT '',
    work_city TEXT NOT NULL DEFAULT '广州',
    work_address TEXT NOT NULL DEFAULT '',
    entry_status INTEGER NOT NULL DEFAULT 1,
    status INTEGER NOT NULL DEFAULT 1,
    type INTEGER NOT NULL DEFAULT 1,
    entry_time TEXT,
    remark TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS hrm_attendance_leave (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    employee_id INTEGER NOT NULL,
    type TEXT NOT NULL DEFAULT '',
    start_time TEXT NOT NULL,
    end_time TEXT NOT NULL,
    day REAL NOT NULL DEFAULT 0,
    reason TEXT NOT NULL DEFAULT '',
    remark TEXT NOT NULL DEFAULT '',
    approval_status INTEGER NOT NULL DEFAULT 1,
    process_instance_id TEXT NOT NULL,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (process_instance_id)
);

-- ============================================================================
-- 3. 系统 RBAC 与字典域 (9 tables)
-- ============================================================================

CREATE TABLE IF NOT EXISTS system_users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL,
    password TEXT NOT NULL,
    nickname TEXT NOT NULL DEFAULT '',
    remark TEXT NOT NULL DEFAULT '',
    dept_id INTEGER NOT NULL DEFAULT 0,
    post_ids TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT '',
    mobile TEXT NOT NULL DEFAULT '',
    sex INTEGER NOT NULL DEFAULT 0,
    avatar TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    login_ip TEXT NOT NULL DEFAULT '',
    login_date TEXT,
    feishu_open_id TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_sys_users_tenant_user ON system_users(tenant_id, username);

CREATE TABLE IF NOT EXISTS system_role (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    code TEXT NOT NULL,
    sort INTEGER NOT NULL DEFAULT 0,
    data_scope INTEGER NOT NULL DEFAULT 1,
    data_scope_dept_ids TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    type INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS system_user_role (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL,
    role_id INTEGER NOT NULL,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS system_menu (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    permission TEXT NOT NULL DEFAULT '',
    type INTEGER NOT NULL DEFAULT 2,
    sort INTEGER NOT NULL DEFAULT 0,
    parent_id INTEGER NOT NULL DEFAULT 0,
    path TEXT NOT NULL DEFAULT '',
    icon TEXT NOT NULL DEFAULT '#',
    component TEXT NOT NULL DEFAULT '',
    component_name TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    visible INTEGER NOT NULL DEFAULT 1,
    keep_alive INTEGER NOT NULL DEFAULT 1,
    always_show INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS system_role_menu (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    role_id INTEGER NOT NULL,
    menu_id INTEGER NOT NULL,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS system_dept (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    parent_id INTEGER NOT NULL DEFAULT 0,
    sort INTEGER NOT NULL DEFAULT 0,
    leader_user_id INTEGER NOT NULL DEFAULT 0,
    phone TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS system_post (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    code TEXT NOT NULL,
    sort INTEGER NOT NULL DEFAULT 0,
    status INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS system_dict_type (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    type TEXT NOT NULL,
    status INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS system_dict_data (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    sort INTEGER NOT NULL DEFAULT 0,
    label TEXT NOT NULL,
    value TEXT NOT NULL,
    dict_type TEXT NOT NULL,
    status INTEGER NOT NULL DEFAULT 0,
    color_type TEXT NOT NULL DEFAULT '',
    css_class TEXT NOT NULL DEFAULT '',
    remark TEXT NOT NULL DEFAULT '',
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

-- ============================================================================
-- 4. BPM 与基础设施定时任务域 (4 tables)
-- ============================================================================

CREATE TABLE IF NOT EXISTS bpm_process_instance (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    name TEXT NOT NULL,
    process_definition_id TEXT NOT NULL DEFAULT '',
    category TEXT NOT NULL DEFAULT 'attendance',
    status INTEGER NOT NULL DEFAULT 1,
    result INTEGER NOT NULL DEFAULT 1,
    start_user_id INTEGER NOT NULL DEFAULT 1,
    start_user_name TEXT NOT NULL DEFAULT '',
    start_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    end_time TEXT,
    business_key TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS bpm_task (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    process_instance_id INTEGER NOT NULL,
    process_instance_name TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL DEFAULT '',
    assignee_user_id INTEGER NOT NULL DEFAULT 1,
    assignee_user_name TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    reason TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    end_time TEXT,
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS infra_job (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    status INTEGER NOT NULL DEFAULT 2,
    handler_name TEXT NOT NULL,
    handler_param TEXT NOT NULL DEFAULT '',
    cron_expression TEXT NOT NULL,
    retry_count INTEGER NOT NULL DEFAULT 0,
    retry_interval INTEGER NOT NULL DEFAULT 0,
    monitor_timeout INTEGER NOT NULL DEFAULT 0,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (handler_name)
);

CREATE TABLE IF NOT EXISTS infra_job_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id INTEGER NOT NULL,
    handler_name TEXT NOT NULL,
    handler_param TEXT NOT NULL DEFAULT '',
    execute_index INTEGER NOT NULL DEFAULT 1,
    begin_time TEXT NOT NULL,
    end_time TEXT,
    duration INTEGER NOT NULL DEFAULT 0,
    status INTEGER NOT NULL DEFAULT 0,
    result TEXT NOT NULL DEFAULT '',
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_infra_job_log_job_id ON infra_job_log(job_id, id DESC);

-- ============================================================================
-- 5. 轻量应用配置与内存缓存落盘表 (2 tables, 替代 crm_config 与 Redis)
-- ============================================================================

CREATE TABLE IF NOT EXISTS system_feishu_app_config (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    app_id TEXT NOT NULL DEFAULT '',
    app_secret TEXT NOT NULL DEFAULT '',
    remark TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tenant_id)
);

CREATE TABLE IF NOT EXISTS sys_kv_cache (
    k TEXT PRIMARY KEY,
    v TEXT NOT NULL,
    expire_at INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL DEFAULT (datetime('now', '+8 hours'))
);
