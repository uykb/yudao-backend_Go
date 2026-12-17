-- 新增销售部工作日报周报汇总（每周日 22:30）与月报汇总（每月最后一天 22:30）定时任务（默认停用 status=2）
INSERT OR IGNORE INTO infra_job (
    name, status, handler_name, handler_param, cron_expression, retry_count, retry_interval, monitor_timeout, deleted
) VALUES
(
    '销售部工作日报-周报汇总',
    2,
    'feishuSalesReportWeeklySummaryJob',
    COALESCE((SELECT handler_param FROM infra_job WHERE handler_name = 'feishuSalesReportDailySummaryJob' AND deleted = 0 AND TRIM(handler_param) != '' LIMIT 1), '{"ruleName":"销售部工作日报","webhookUrl":""}'),
    '0 30 22 ? * SUN',
    0,
    0,
    0,
    0
),
(
    '销售部工作日报-月报汇总',
    2,
    'feishuSalesReportMonthlySummaryJob',
    COALESCE((SELECT handler_param FROM infra_job WHERE handler_name = 'feishuSalesReportDailySummaryJob' AND deleted = 0 AND TRIM(handler_param) != '' LIMIT 1), '{"ruleName":"销售部工作日报","webhookUrl":""}'),
    '0 30 22 L * ?',
    0,
    0,
    0,
    0
);
