-- 016_surveillance_ai_hybrid.sql
-- Zero-GPU 混合智能识别升级：超脑 NVR 事件订阅 + 云端 VLM 语义复核 + 低频定时巡检
-- 严格遵守：零 SQLite BLOB；密钥字段均 AES 加密落库；运行时计数/冷却纯内存 HotCache 维护

-- 1. 云端多模态 VLM 供应商配置表（支持 PRIMARY 主模型 + 可选 TIER2_VERIFIER 二阶复核）
CREATE TABLE IF NOT EXISTS surveillance_vlm_config (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_code TEXT NOT NULL DEFAULT 'gemini',
    provider_name TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'PRIMARY',
    api_base_url TEXT NOT NULL DEFAULT '',
    model_name TEXT NOT NULL DEFAULT '',
    api_key_enc TEXT NOT NULL DEFAULT '',
    media_resolution TEXT NOT NULL DEFAULT 'medium',
    disable_thinking INTEGER NOT NULL DEFAULT 1,
    timeout_sec INTEGER NOT NULL DEFAULT 20,
    max_concurrency INTEGER NOT NULL DEFAULT 2,
    max_snapshot_kb INTEGER NOT NULL DEFAULT 1536,
    daily_call_limit INTEGER NOT NULL DEFAULT 1000,
    enabled INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_surv_vlm_cfg_tenant
    ON surveillance_vlm_config(tenant_id, deleted, enabled DESC, role);

-- 2. 海康 iSC 事件订阅状态表（独立存储，避免 webhook_token_enc 随 provider 列表暴露或被覆盖）
CREATE TABLE IF NOT EXISTS surveillance_isc_subscription (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_id INTEGER NOT NULL DEFAULT 0,
    event_dest TEXT NOT NULL DEFAULT '',
    sub_type INTEGER NOT NULL DEFAULT 0,
    event_types_json TEXT NOT NULL DEFAULT '[]',
    event_lvl_json TEXT NOT NULL DEFAULT '[1,2,3]',
    webhook_token_enc TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    last_sync_at TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_surv_isc_sub_provider
    ON surveillance_isc_subscription(tenant_id, provider_id) WHERE deleted = 0;

-- 3. 扩展 AI 规则表以支持混合触发模式、多点位/区域绑定、巡检间隔与自定义时段
ALTER TABLE surveillance_ai_rule ADD COLUMN trigger_mode TEXT NOT NULL DEFAULT 'EDGE_GPU';
ALTER TABLE surveillance_ai_rule ADD COLUMN isc_event_types_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE surveillance_ai_rule ADD COLUMN patrol_interval_min INTEGER NOT NULL DEFAULT 10;
ALTER TABLE surveillance_ai_rule ADD COLUMN target_camera_codes_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE surveillance_ai_rule ADD COLUMN target_region_codes_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE surveillance_ai_rule ADD COLUMN custom_schedule_json TEXT NOT NULL DEFAULT '';

-- 4. 幂等预置 Google AI Ultra Gemini Flash-Lite 主模型 & Flash 二阶复核预设（默认关闭，填入 API Key 后启用）
INSERT INTO surveillance_vlm_config (
    provider_code, provider_name, role, api_base_url, model_name, api_key_enc,
    media_resolution, disable_thinking, timeout_sec, max_concurrency, max_snapshot_kb,
    daily_call_limit, enabled, remark, tenant_id, creator, updater, deleted
)
SELECT
    'gemini', 'Google Gemini Flash-Lite (AI Ultra)', 'PRIMARY',
    'https://generativelanguage.googleapis.com/v1beta/openai', 'gemini-2.5-flash-lite', '',
    'medium', 1, 20, 2, 1536, 3000, 0,
    'Google AI Ultra 订阅月度 Credits 推荐主巡检/初筛模型（支持后台随时切换至新版 Flash-Lite 或国内百炼/豆包）',
    1, 'system', 'system', 0
WHERE NOT EXISTS (
    SELECT 1 FROM surveillance_vlm_config
    WHERE tenant_id = 1 AND role = 'PRIMARY' AND deleted = 0
);

INSERT INTO surveillance_vlm_config (
    provider_code, provider_name, role, api_base_url, model_name, api_key_enc,
    media_resolution, disable_thinking, timeout_sec, max_concurrency, max_snapshot_kb,
    daily_call_limit, enabled, remark, tenant_id, creator, updater, deleted
)
SELECT
    'gemini', 'Google Gemini Flash 二阶复核', 'TIER2_VERIFIER',
    'https://generativelanguage.googleapis.com/v1beta/openai', 'gemini-2.5-flash', '',
    'high', 1, 25, 1, 1536, 300, 0,
    '可选：仅对主模型命中违规的 1-2% 抓拍进行高精度二次复核，进一步压低飞书误报',
    1, 'system', 'system', 0
WHERE NOT EXISTS (
    SELECT 1 FROM surveillance_vlm_config
    WHERE tenant_id = 1 AND role = 'TIER2_VERIFIER' AND deleted = 0
);

-- 5. 幂等预置 3 个试点点位 AI 混合规则（VLM 配置未启用且巡检任务默认暂停前不会产生任何外部费用）
INSERT INTO surveillance_ai_rule (
    rule_code, rule_name, rule_type, alert_level, factory_code, camera_index_code,
    schedule_mode, cooldown_seconds, confidence_threshold, vlm_verify_enabled, vlm_prompt,
    roi_polygon_json, feishu_webhook_enc, enabled, remark,
    trigger_mode, isc_event_types_json, patrol_interval_min,
    target_camera_codes_json, target_region_codes_json, custom_schedule_json,
    tenant_id, creator, updater, deleted
)
SELECT
    'PILOT_DOCK_SAFETY', '12栋卸货平台 安全与占道巡检', 'VEHICLE_DOCK', 'HIGH', 'XINHE',
    '11c6437069c842fe8ab6f3eba89fce5f',
    'ALL_DAY', 300, 0.78, 1,
    '你是工厂安全巡检员。请检查【12栋卸货平台】监控画面：1) 是否存在明火或浓烟；2) 卸货通道是否被杂物/托盘长时间堵塞影响通行安全；3) 是否存在叉车与行人近距离危险交互或人员闯入危险区；4) 非作业时间是否出现可疑人员逗留。正常装卸货、规范停放车辆均判定为正常。',
    '[]', '', 1, '首批试点：超脑周界事件(131585/131588/131591)触发 + 5分钟低频巡检',
    'HYBRID', '[131585,131588,131591]', 5,
    '["11c6437069c842fe8ab6f3eba89fce5f"]', '[]', '',
    1, 'system', 'system', 0
WHERE NOT EXISTS (
    SELECT 1 FROM surveillance_ai_rule
    WHERE tenant_id = 1 AND rule_code = 'PILOT_DOCK_SAFETY' AND deleted = 0
);

INSERT INTO surveillance_ai_rule (
    rule_code, rule_name, rule_type, alert_level, factory_code, camera_index_code,
    schedule_mode, cooldown_seconds, confidence_threshold, vlm_verify_enabled, vlm_prompt,
    roi_polygon_json, feishu_webhook_enc, enabled, remark,
    trigger_mode, isc_event_types_json, patrol_interval_min,
    target_camera_codes_json, target_region_codes_json, custom_schedule_json,
    tenant_id, creator, updater, deleted
)
SELECT
    'PILOT_SHOE_ZONE', '12栋1楼换鞋区 5S与着装巡检', 'HYGIENE_5S', 'MEDIUM', 'XINHE',
    'ecb552a79064440fa7fe1c98267f8e3b',
    'DAY_SHIFT', 300, 0.78, 1,
    '你是包装车间5S管理员。请检查【12栋1楼换鞋区】监控画面：1) 地面或通道是否严重散落鞋子、纸箱、垃圾杂物导致脏乱堵路；2) 是否有人明显在抽烟；3) 是否有明显未按规定换鞋/穿戴工服直接通过（仅当画面清晰可辨认时判定，模糊或远景无法判断则判定为正常）。',
    '[]', '', 1, '首批试点：白班 5 分钟云端 VLM 定时巡检',
    'PATROL_VLM', '[131585,131588]', 5,
    '["ecb552a79064440fa7fe1c98267f8e3b"]', '[]', '',
    1, 'system', 'system', 0
WHERE NOT EXISTS (
    SELECT 1 FROM surveillance_ai_rule
    WHERE tenant_id = 1 AND rule_code = 'PILOT_SHOE_ZONE' AND deleted = 0
);

INSERT INTO surveillance_ai_rule (
    rule_code, rule_name, rule_type, alert_level, factory_code, camera_index_code,
    schedule_mode, cooldown_seconds, confidence_threshold, vlm_verify_enabled, vlm_prompt,
    roi_polygon_json, feishu_webhook_enc, enabled, remark,
    trigger_mode, isc_event_types_json, patrol_interval_min,
    target_camera_codes_json, target_region_codes_json, custom_schedule_json,
    tenant_id, creator, updater, deleted
)
SELECT
    'PILOT_LOBBY_GUARD', '前台大厅1 值守与夜间安防', 'OFF_DUTY', 'HIGH', 'XINHE',
    '8942166be8ca42e5a07c2d54ec44707f',
    'ALL_DAY', 600, 0.80, 1,
    '你是工厂值班安防员。请检查【前台大厅1】监控画面：1) 是否存在明火、浓烟或异常积水；2) 白班期间前台/大厅是否有明显趴桌睡觉或大件杂物阻塞大门；3) 夜间(20:00-08:00)非值班时段是否出现陌生人员闯入或长时间逗留。画面正常通行或空无一人的夜间状态均判定为正常。',
    '[]', '', 1, '首批试点：超脑周界/离岗事件(131585/131588/131603)触发 + 10分钟低频巡检',
    'HYBRID', '[131585,131588,131603]', 10,
    '["8942166be8ca42e5a07c2d54ec44707f"]', '[]', '',
    1, 'system', 'system', 0
WHERE NOT EXISTS (
    SELECT 1 FROM surveillance_ai_rule
    WHERE tenant_id = 1 AND rule_code = 'PILOT_LOBBY_GUARD' AND deleted = 0
);

-- 6. 内置定时任务（巡检任务默认 status=2 暂停，待填入 Gemini API Key 试跑确认后启动；清理任务默认启用）
INSERT INTO infra_job (name, status, handler_name, handler_param, cron_expression, retry_count, retry_interval, monitor_timeout, deleted)
SELECT '监控 AI 云端 VLM 定时巡检', 2, 'surveillanceVLMPatrolJob', '{}', '0 */1 * * * ?', 0, 0, 180, 0
WHERE NOT EXISTS (
    SELECT 1 FROM infra_job WHERE handler_name = 'surveillanceVLMPatrolJob' AND deleted = 0
);

INSERT INTO infra_job (name, status, handler_name, handler_param, cron_expression, retry_count, retry_interval, monitor_timeout, deleted)
SELECT '监控抓拍图片 30 天自动清理', 1, 'surveillanceSnapshotPruneJob', '{"retainDays":30}', '0 30 3 * * ?', 0, 0, 120, 0
WHERE NOT EXISTS (
    SELECT 1 FROM infra_job WHERE handler_name = 'surveillanceSnapshotPruneJob' AND deleted = 0
);
