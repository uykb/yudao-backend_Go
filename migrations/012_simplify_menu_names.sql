-- 简化冗余长菜单名称，提升侧边栏与顶部导航可读性（幂等更新）
UPDATE system_menu
SET name = '飞书审批流', update_time = datetime('now', '+8 hours')
WHERE id = 13050 AND COALESCE(name, '') <> '飞书审批流';

UPDATE system_menu
SET name = '班次与设备', update_time = datetime('now', '+8 hours')
WHERE id = 1520 AND COALESCE(name, '') <> '班次与设备';

UPDATE system_menu
SET name = 'AI告警配置', update_time = datetime('now', '+8 hours')
WHERE id = 13071 AND COALESCE(name, '') <> 'AI告警配置';

UPDATE system_menu
SET name = '异常回调日志', update_time = datetime('now', '+8 hours')
WHERE id = 89 AND COALESCE(name, '') <> '异常回调日志';
