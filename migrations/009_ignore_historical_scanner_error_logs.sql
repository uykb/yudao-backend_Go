-- 009_ignore_historical_scanner_error_logs.sql
-- 将降噪补丁上线前因公网扫描探测与客户端 HTTP/2 断流产生的历史误报日志批量标记为已忽略 (process_status = 2)
UPDATE infra_api_error_log
SET process_status = 2,
    process_time = COALESCE(process_time, datetime('now', '+8 hours'))
WHERE deleted = 0
  AND process_status = 0
  AND (
    (
      request_url NOT LIKE '/admin-api/%'
      AND request_url NOT LIKE '/attendance/%'
      AND request_url NOT LIKE '%webhook%'
      AND request_url NOT LIKE '%hik-push%'
    )
    OR LOWER(exception_message) LIKE '%http2: stream closed%'
    OR LOWER(exception_message) LIKE '%context canceled%'
    OR LOWER(exception_message) LIKE '%broken pipe%'
    OR LOWER(exception_message) LIKE '%connection reset by peer%'
    OR LOWER(exception_message) LIKE '%client disconnected%'
  );
