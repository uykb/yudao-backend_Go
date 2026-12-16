-- 011_surveillance_mvp.sql: Surveillance Terminal + AI Safety Alert Closed-Loop MVP Schema & Seed Data

-- 1. 接入平台配置表 (Mock / 海康 iSC / MediaMTX)
CREATE TABLE IF NOT EXISTS surveillance_provider_config (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_code TEXT NOT NULL DEFAULT 'mock',
    provider_name TEXT NOT NULL DEFAULT '',
    factory_code TEXT NOT NULL DEFAULT 'ALL',
    api_base_url TEXT NOT NULL DEFAULT '',
    public_wss_url TEXT NOT NULL DEFAULT '',
    app_key TEXT NOT NULL DEFAULT '',
    app_secret_enc TEXT NOT NULL DEFAULT '',
    webhook_secret_enc TEXT NOT NULL DEFAULT '',
    extra_config_json TEXT NOT NULL DEFAULT '{}',
    is_default INTEGER NOT NULL DEFAULT 0,
    status INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_surv_provider_tenant ON surveillance_provider_config(tenant_id, deleted, is_default DESC);

-- 2. 超脑 NVR 设备台账表
CREATE TABLE IF NOT EXISTS surveillance_nvr (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_id INTEGER NOT NULL DEFAULT 1,
    nvr_code TEXT NOT NULL DEFAULT '',
    nvr_name TEXT NOT NULL DEFAULT '',
    factory_code TEXT NOT NULL DEFAULT 'XINHE',
    device_model TEXT NOT NULL DEFAULT 'iDS-8664NX-i9/X',
    ip_address TEXT NOT NULL DEFAULT '',
    port INTEGER NOT NULL DEFAULT 8000,
    access_protocol TEXT NOT NULL DEFAULT 'sdk8000',
    channel_capacity INTEGER NOT NULL DEFAULT 64,
    active_channels INTEGER NOT NULL DEFAULT 0,
    status INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_surv_nvr_code
    ON surveillance_nvr(tenant_id, nvr_code) WHERE deleted = 0;

-- 3. 监控通道表（严禁落盘高频 online_status，在线态纯内存 HotCache 维护）
CREATE TABLE IF NOT EXISTS surveillance_camera (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_id INTEGER NOT NULL DEFAULT 1,
    nvr_id INTEGER NOT NULL DEFAULT 0,
    nvr_code TEXT NOT NULL DEFAULT '',
    factory_code TEXT NOT NULL DEFAULT 'XINHE',
    region_code TEXT NOT NULL DEFAULT '',
    region_name TEXT NOT NULL DEFAULT '',
    camera_index_code TEXT NOT NULL DEFAULT '',
    camera_name TEXT NOT NULL DEFAULT '',
    channel_no INTEGER NOT NULL DEFAULT 1,
    capability TEXT NOT NULL DEFAULT 'video',
    ptz_supported INTEGER NOT NULL DEFAULT 0,
    stream_url_override TEXT NOT NULL DEFAULT '',
    install_location TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1,
    sort INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_surv_cam_code
    ON surveillance_camera(tenant_id, provider_id, camera_index_code) WHERE deleted = 0;

-- 4. AI 安全识别规则表
CREATE TABLE IF NOT EXISTS surveillance_ai_rule (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    rule_code TEXT NOT NULL DEFAULT '',
    rule_name TEXT NOT NULL DEFAULT '',
    rule_type TEXT NOT NULL DEFAULT 'NO_HELMET',
    alert_level TEXT NOT NULL DEFAULT 'HIGH',
    factory_code TEXT NOT NULL DEFAULT 'ALL',
    camera_index_code TEXT NOT NULL DEFAULT '',
    schedule_mode TEXT NOT NULL DEFAULT 'ALL_DAY',
    cooldown_seconds INTEGER NOT NULL DEFAULT 300,
    confidence_threshold REAL NOT NULL DEFAULT 0.65,
    vlm_verify_enabled INTEGER NOT NULL DEFAULT 1,
    vlm_prompt TEXT NOT NULL DEFAULT '',
    roi_polygon_json TEXT NOT NULL DEFAULT '[]',
    feishu_webhook_enc TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1,
    remark TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_surv_ai_rule_code
    ON surveillance_ai_rule(tenant_id, rule_code) WHERE rule_code != '' AND deleted = 0;

-- 5. AI 安全告警台账表（仅存事件元数据与 R2/MinIO URL，严禁存图片/视频 BLOB）
CREATE TABLE IF NOT EXISTS surveillance_ai_alert (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_type TEXT NOT NULL DEFAULT 'EDGE_GPU',
    external_event_id TEXT NOT NULL DEFAULT '',
    factory_code TEXT NOT NULL DEFAULT 'XINHE',
    camera_index_code TEXT NOT NULL DEFAULT '',
    camera_name TEXT NOT NULL DEFAULT '',
    rule_id INTEGER NOT NULL DEFAULT 0,
    rule_type TEXT NOT NULL DEFAULT '',
    rule_name TEXT NOT NULL DEFAULT '',
    alert_level TEXT NOT NULL DEFAULT 'HIGH',
    alert_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    is_backfill INTEGER NOT NULL DEFAULT 0,
    stream_source TEXT NOT NULL DEFAULT '',
    yolo_confidence REAL NOT NULL DEFAULT 0,
    vlm_verified INTEGER NOT NULL DEFAULT 0,
    vlm_model TEXT NOT NULL DEFAULT '',
    vlm_confidence REAL NOT NULL DEFAULT 0,
    vlm_reason TEXT NOT NULL DEFAULT '',
    snapshot_url TEXT NOT NULL DEFAULT '',
    thumb_url TEXT NOT NULL DEFAULT '',
    clip_url TEXT NOT NULL DEFAULT '',
    raw_payload_json TEXT NOT NULL DEFAULT '{}',
    review_status INTEGER NOT NULL DEFAULT 0,
    review_note TEXT NOT NULL DEFAULT '',
    reviewed_by TEXT NOT NULL DEFAULT '',
    reviewed_at TEXT NOT NULL DEFAULT '',
    feishu_notified INTEGER NOT NULL DEFAULT 0,
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_surv_ai_alert_ext
    ON surveillance_ai_alert(tenant_id, source_type, external_event_id)
    WHERE external_event_id != '' AND deleted = 0;

CREATE INDEX IF NOT EXISTS idx_surv_ai_alert_time
    ON surveillance_ai_alert(tenant_id, deleted, alert_time DESC);

-- 6. 边缘 AI 推理节点台账表（节点心跳与 GPU 遥测纯内存 HotCache 维护）
CREATE TABLE IF NOT EXISTS surveillance_edge_node (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    node_id TEXT NOT NULL DEFAULT '',
    node_name TEXT NOT NULL DEFAULT '',
    factory_code TEXT NOT NULL DEFAULT 'XINHE',
    node_type TEXT NOT NULL DEFAULT 'GPU_EDGE',
    gpu_model TEXT NOT NULL DEFAULT 'RTX 4060 Ti 16GB',
    vram_gb INTEGER NOT NULL DEFAULT 16,
    host_ip TEXT NOT NULL DEFAULT '',
    webhook_secret_enc TEXT NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    remark TEXT NOT NULL DEFAULT '',
    tenant_id INTEGER NOT NULL DEFAULT 1,
    creator TEXT NOT NULL DEFAULT '',
    create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    updater TEXT NOT NULL DEFAULT '',
    update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
    deleted INTEGER NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_surv_edge_node
    ON surveillance_edge_node(tenant_id, node_id) WHERE deleted = 0;

-- ============================================================================
-- 预置企业真实占位数据（幂等写入）
-- ============================================================================

-- A. 默认演示联调源（id=1）
INSERT OR IGNORE INTO surveillance_provider_config (
    id, provider_code, provider_name, factory_code, is_default, status, remark, tenant_id, deleted
) VALUES (
    1, 'mock', '演示联调源（待切换新和iSC）', 'ALL', 1, 0, '无 GPU / 无 iSC 阶段内置离线联调源', 1, 0
);

-- B. 6 台海康超脑 NVR (iDS-8664NX-i9/X): 新和 4 台 (sdk8000) + 鳌头 2 台 (isup5)
INSERT OR IGNORE INTO surveillance_nvr (
    provider_id, nvr_code, nvr_name, factory_code, device_model, ip_address, port, access_protocol, channel_capacity, active_channels, status, remark, tenant_id, deleted
) VALUES
    (1, 'XINHE-NVR-01', '新和超脑 NVR #1（一车间印刷）', 'XINHE', 'iDS-8664NX-i9/X', '', 8000, 'sdk8000', 64, 1, 0, '新和主厂区印刷工段超脑主机', 1, 0),
    (1, 'XINHE-NVR-02', '新和超脑 NVR #2（二车间注塑）', 'XINHE', 'iDS-8664NX-i9/X', '', 8000, 'sdk8000', 64, 1, 0, '新和二车间注塑工段超脑主机', 1, 0),
    (1, 'XINHE-NVR-03', '新和超脑 NVR #3（成品原料仓）', 'XINHE', 'iDS-8664NX-i9/X', '', 8000, 'sdk8000', 64, 0, 0, '新和仓储及装卸通道超脑主机', 1, 0),
    (1, 'XINHE-NVR-04', '新和超脑 NVR #4（厂区周界出入口）', 'XINHE', 'iDS-8664NX-i9/X', '', 8000, 'sdk8000', 64, 0, 0, '新和厂区周界及门岗超脑主机', 1, 0),
    (1, 'AOTOU-NVR-01', '鳌头超脑 NVR #1（成品仓与走廊）', 'AOTOU', 'iDS-8664NX-i9/X', '', 7660, 'isup5', 64, 1, 0, '鳌头厂区通过 ISUP5.0 接入新和 iSC', 1, 0),
    (1, 'AOTOU-NVR-02', '鳌头超脑 NVR #2（车间出入口）', 'AOTOU', 'iDS-8664NX-i9/X', '', 7660, 'isup5', 64, 1, 0, '鳌头厂区通过 ISUP5.0 接入新和 iSC', 1, 0);

-- C. 1 个待上线边缘 GPU 节点
INSERT OR IGNORE INTO surveillance_edge_node (
    node_id, node_name, factory_code, node_type, gpu_model, vram_gb, host_ip, status, remark, tenant_id, deleted
) VALUES (
    'xinhe-gpu-01', '新和 AI 推理主机 #1', 'XINHE', 'GPU_EDGE', 'RTX 4060 Ti 16GB', 16, '', 0, '待 GPU 硬件到位后按部署配置接入', 1, 0
);

-- D. 4 条演示摄像头（挂在 provider_id=1，覆盖新和印刷/注塑、鳌头成品仓/安全帽出入口）
INSERT OR IGNORE INTO surveillance_camera (
    provider_id, nvr_id, nvr_code, factory_code, region_code, region_name, camera_index_code, camera_name,
    channel_no, capability, ptz_supported, install_location, enabled, sort, remark, tenant_id, deleted
) VALUES
    (1, 0, 'XINHE-NVR-01', 'XINHE', 'XINHE_PRINT', '新和印刷车间', 'MOCK-XINHE-01', '新和一车间印刷机东侧', 1, 'video,ptz', 1, '一车间印刷机东侧走廊', 1, 1, 'MVP 演示点位（支持模拟 PTZ）', 1, 0),
    (1, 0, 'XINHE-NVR-02', 'XINHE', 'XINHE_INJECTION', '新和注塑车间', 'MOCK-XINHE-02', '新和二车间注塑机台区', 2, 'video', 0, '二车间注塑机台 3-6 号', 1, 2, 'MVP 演示点位', 1, 0),
    (1, 0, 'AOTOU-NVR-01', 'AOTOU', 'AOTOU_WAREHOUSE', '鳌头成品仓库', 'MOCK-AOTOU-01', '鳌头成品仓禁烟监控点', 1, 'video,ptz', 1, '成品仓西门装卸通道', 1, 3, 'MVP 演示点位（禁烟重点点位）', 1, 0),
    (1, 0, 'AOTOU-NVR-02', 'AOTOU', 'AOTOU_GATE', '鳌头安全帽准入区', 'MOCK-AOTOU-02', '鳌头车间安全帽出入口', 2, 'video', 0, '鳌头主车间东侧出入口', 1, 4, 'MVP 演示点位（安全帽重点点位）', 1, 0);

-- E. 2 条默认 AI 安全规则（未戴安全帽、车间禁烟）
INSERT OR IGNORE INTO surveillance_ai_rule (
    rule_code, rule_name, rule_type, alert_level, factory_code, camera_index_code,
    schedule_mode, cooldown_seconds, confidence_threshold, vlm_verify_enabled, vlm_prompt, roi_polygon_json, enabled, remark, tenant_id, deleted
) VALUES
    ('RULE_NO_HELMET', '未戴安全帽识别', 'NO_HELMET', 'HIGH', 'ALL', '', 'ALL_DAY', 300, 0.70, 1,
     '请检查画面中进入作业区的人员头部是否规范佩戴安全帽，排除鸭舌帽、帽檐反光及遮挡误判。', '[]', 1, '全厂区车间作业区安全帽强制规范', 1, 0),
    ('RULE_SMOKING', '车间禁烟识别', 'SMOKING', 'HIGH', 'ALL', '', 'ALL_DAY', 600, 0.65, 1,
     '请结合连续帧检查人员手嘴交互动作及烟支/烟雾特征，排除喝水、擦汗、手持对讲机或红外反光误判。', '[]', 1, '全厂区印刷/注塑/成品仓禁烟红线', 1, 0);

-- F. 挂载「视频监控墙 (13070)」与「AI安全告警与配置 (13071)」到运维与平台 (parent_id=2)
INSERT OR IGNORE INTO system_menu (
    id, name, permission, type, sort, parent_id, path, icon,
    component, component_name, status, visible, keep_alive, always_show, deleted
) VALUES
    (13070, '视频监控墙', 'surveillance:camera:query', 2, 6, 2, 'surveillance/wall', 'ep:video-camera',
     'surveillance/wall/index', 'SurveillanceWall', 0, 1, 1, 1, 0),
    (13071, 'AI安全告警与配置', 'surveillance:alert:query', 2, 7, 2, 'surveillance/center', 'ep:warning-filled',
     'surveillance/center/index', 'SurveillanceCenter', 0, 1, 1, 1, 0);

-- 同步授予所有拥有定时任务 (14) 菜单的角色
INSERT INTO system_role_menu (role_id, menu_id, tenant_id, deleted)
SELECT r.role_id, m.mid, r.tenant_id, 0
FROM system_role_menu r
CROSS JOIN (
    SELECT 13070 AS mid
    UNION ALL SELECT 13071
) m
WHERE r.menu_id = 14
  AND r.deleted = 0
  AND NOT EXISTS (
      SELECT 1 FROM system_role_menu x
      WHERE x.role_id = r.role_id AND x.menu_id = m.mid AND x.deleted = 0
  );

-- G. 预置监控通道在线状态内存刷新定时任务（纯写 HotCache，零 SQLite 写盘）
INSERT OR IGNORE INTO infra_job (
    name, status, handler_name, handler_param, cron_expression, retry_count, retry_interval, monitor_timeout, deleted
) VALUES (
    '监控通道在线状态内存刷新', 1, 'surveillanceOnlineRefreshJob', '{}', '0 */2 * * * ?', 0, 0, 0, 0
);
