-- 清理与当前 Go 1.26 + SQLite WAL 生产架构不符的历史冗余/未实现菜单（如 Redis/Java/MySQL 监控、代码生成、租户/短信/邮件/OAuth2 等）
-- 严格保留系统管理基础菜单、基础设施/定时任务、HRM 员工与考勤、车间考勤及工作流程核心审批菜单

WITH RECURSIVE obsolete_ids(id) AS (
    SELECT id FROM system_menu
    WHERE deleted = 0
      AND id NOT IN (1, 2, 4, 5, 6, 7, 8, 9, 10, 14, 89, 95, 148, 149, 163, 164, 166, 167, 753, 1476, 1477, 1478, 1509, 1510, 1520, 1521, 1524, 13000, 13001, 13002, 13003, 13004, 13050, 13060)
      AND (
        -- 已知冗余目录与页面 ID
        id IN (
            17, 15, 16, 85, 773,          -- 监控中心及 Redis/MySQL/Java/链路追踪
            19, 195, 18, 20,              -- 代码生成、数据源配置、表单构建、API接口
            88, 86, 565, 193, 187,        -- API日志、WebSocket、文件管理目录与文件配置
            181, 129, 182,                -- 租户管理
            772, 98, 99, 104, 111, 318, 319, 324, 329, 332, 333, 339, 11, -- 消息中心及短信/邮件/站内信/公告
            12, 21, 22,                   -- 审计日志
            201, 202, 13,                 -- OAuth 2.0
            529, 530, 535,                -- 三方登录
            271, 2800,                    -- 地区管理、映射管理
            168, 747                      -- BPM 用户分组、抄送我的
        )
        -- 已下线顶层套件模块
        OR (parent_id = 0 AND lower(trim(path, '/')) IN ('crm', 'pay', 'report', 'member', 'mall', 'erp', 'wms', 'mes', 'oa', 'fms', 'pms', 'ai', 'iot', 'im', 'mp', 'cms'))
        -- 按组件路径匹配未实现基础设施/系统模块
        OR lower(component) LIKE 'infra/redis%'
        OR lower(component) LIKE 'infra/druid%'
        OR lower(component) LIKE 'infra/server%'
        OR lower(component) LIKE 'infra/skywalking%'
        OR lower(component) LIKE 'infra/codegen%'
        OR lower(component) LIKE 'infra/datasourceconfig%'
        OR lower(component) LIKE 'infra/build%'
        OR lower(component) LIKE 'infra/swagger%'
        OR lower(component) LIKE 'infra/apiaccesslog%'
        OR lower(component) LIKE 'infra/websocket%'
        OR lower(component) LIKE 'infra/fileconfig%'
        OR lower(component) LIKE 'system/tenant%'
        OR lower(component) LIKE 'system/sms/%'
        OR lower(component) LIKE 'system/mail/%'
        OR lower(component) LIKE 'system/notify/%'
        OR lower(component) LIKE 'system/notice/%'
        OR lower(component) LIKE 'system/operatelog/%'
        OR lower(component) LIKE 'system/loginlog/%'
        OR lower(component) LIKE 'system/oauth2/%'
        OR lower(component) LIKE 'system/social/%'
        OR lower(component) LIKE 'system/area/%'
        OR lower(component) LIKE 'bpm/group%'
        OR lower(component) LIKE 'bpm/task/copy%'
      )
    UNION
    SELECT m.id FROM system_menu m
    JOIN obsolete_ids o ON m.parent_id = o.id
    WHERE m.deleted = 0
      AND m.id NOT IN (1, 2, 4, 5, 6, 7, 8, 9, 10, 14, 89, 95, 148, 149, 163, 164, 166, 167, 753, 1476, 1477, 1478, 1509, 1510, 1520, 1521, 1524, 13000, 13001, 13002, 13003, 13004, 13050, 13060)
)
UPDATE system_menu
SET visible = 0,
    status = 1,
    deleted = 1,
    update_time = datetime('now', '+8 hours')
WHERE id IN (SELECT id FROM obsolete_ids);
