-- 002_seed_defaults.sql: Idempotent default shift rules and built-in Feishu scheduled jobs.

INSERT OR IGNORE INTO attendance_shift_rule (
    tenant_id, shift_code, shift_name, start_time, end_time, is_cross_day,
    clock_in_window_start, clock_in_window_end, clock_out_window_start, clock_out_window_end,
    late_tolerance_minutes, early_tolerance_minutes, standard_work_hours, status, remark, deleted
) VALUES
    (1, 'DAY_SHIFT', '白班 (08:00-20:00)', '08:00:00', '20:00:00', 0, '06:00:00', '13:00:00', '16:00:00', '23:59:59', 0, 0, 11.0, 0, '默认两班倒白班', 0),
    (1, 'NIGHT_SHIFT', '晚班 (20:00-08:00)', '20:00:00', '08:00:00', 1, '18:00:00', '23:59:59', '00:00:00', '10:30:00', 0, 0, 11.5, 0, '默认两班倒晚班', 0);

INSERT OR IGNORE INTO infra_job (
    name, status, handler_name, handler_param, cron_expression, retry_count, retry_interval, monitor_timeout, deleted
) VALUES
    ('飞书上周考勤排行榜推送', 2, 'feishuWeeklyRankJob', '{"roleId":"dxd17vadaxy1ro9","operatorUserId":"7b6f547g","webhookUrl":"","punchHourStart":6,"punchHourEnd":8}', '0 0 8 ? * MON', 0, 0, 0, 0),
    ('销售部工作日报-22:30当日汇总', 2, 'feishuSalesReportDailySummaryJob', '{"ruleName":"销售部工作日报","webhookUrl":""}', '0 30 22 ? * MON-FRI', 0, 0, 0, 0),
    ('销售部工作日报-次日8点未提交提醒', 2, 'feishuSalesReportMissingJob', '{"ruleName":"销售部工作日报","webhookUrl":""}', '0 0 8 ? * TUE-SAT', 0, 0, 0, 0),
    ('车间管理群每日考勤异常汇总', 2, 'attendanceDailyAnomalyNotifyJob', '{"factoryName":"新和厂区","webhookUrl":""}', '0 30 9 * * ?', 0, 0, 0, 0),
    ('飞书代员工请假审批同步兜底', 1, 'feishuProxyApprovalSyncJob', '{"days":3}', '0 */15 * * * ?', 0, 0, 0, 0);
