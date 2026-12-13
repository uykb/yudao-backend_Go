-- 003_indexes_and_fixes.sql: Idempotent hot-query indexes for SQLite WAL performance.

CREATE INDEX IF NOT EXISTS idx_att_leave_tenant_dates
    ON attendance_leave_record (tenant_id, deleted, approval_status, start_time, end_time);

CREATE INDEX IF NOT EXISTS idx_att_proxy_tenant_inst
    ON attendance_proxy_application (tenant_id, feishu_instance_code);

CREATE INDEX IF NOT EXISTS idx_att_raw_tenant_fac_time
    ON attendance_raw_record (tenant_id, factory_name, punch_time);

CREATE INDEX IF NOT EXISTS idx_att_raw_tenant_dev_time
    ON attendance_raw_record (tenant_id, device_sn, punch_time);

CREATE INDEX IF NOT EXISTS idx_sys_user_role_user
    ON system_user_role (tenant_id, user_id, deleted);

CREATE INDEX IF NOT EXISTS idx_sys_role_menu_role
    ON system_role_menu (role_id, deleted);

CREATE INDEX IF NOT EXISTS idx_sys_dict_data_type
    ON system_dict_data (dict_type, deleted);

CREATE INDEX IF NOT EXISTS idx_hrm_emp_tenant
    ON hrm_employee (tenant_id, deleted);

CREATE INDEX IF NOT EXISTS idx_bpm_proc_tenant
    ON bpm_process_instance (tenant_id, deleted);

CREATE INDEX IF NOT EXISTS idx_bpm_task_tenant_status
    ON bpm_task (tenant_id, status, deleted);
