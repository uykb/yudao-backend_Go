-- 菜单结构化扁平重排与全套 ep:* 线性图标统一（「耀威智能制造」方案A）
-- 所有二级路由均保持原有完整 URL 路径，确保书签、权限标识与 router.push(...) 100% 兼容

-- 1. 顶级业务域顺序重排与语义化重命名（高频优先）
UPDATE system_menu SET name = '考勤与人事', sort = 10, icon = 'ep:calendar', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 1476;
UPDATE system_menu SET name = '审批与协同', sort = 20, icon = 'ep:stamp', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 148;
UPDATE system_menu SET name = '运维与平台', sort = 30, icon = 'ep:monitor', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 2;
UPDATE system_menu SET name = '组织与权限', sort = 40, icon = 'ep:setting', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 1;

-- 2. 域一：考勤与人事（上提为扁平 2 级）
UPDATE system_menu SET parent_id = 1476, name = '考勤核算台账', path = 'attendance/month', sort = 1, icon = 'ep:data-analysis', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 1524;
UPDATE system_menu SET parent_id = 1476, name = '打卡流水日志', path = 'attendance/clock', sort = 2, icon = 'ep:timer', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 1510;
UPDATE system_menu SET parent_id = 1476, name = '请假与补卡', path = 'attendance/leave', sort = 3, icon = 'ep:calendar', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 1521;
UPDATE system_menu SET parent_id = 1476, name = '员工花名册', path = 'employee/list', sort = 4, icon = 'ep:user', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 1478;
UPDATE system_menu SET parent_id = 1476, name = '班次与设备配置', path = 'attendance/config', sort = 5, icon = 'ep:setting', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 1520;

-- 清除无意义的单子项中间目录（员工管理 1477、考勤管理 1509）及空历史 HRM 骨架目录
WITH RECURSIVE obsolete_hrm_ids(id) AS (
    SELECT id FROM system_menu
    WHERE deleted = 0
      AND id NOT IN (1476, 1478, 1510, 1520, 1521, 1524)
      AND id IN (1477, 1509, 1610, 1612, 1635, 1486, 1485, 1571, 1533, 1585, 1614)
    UNION
    SELECT m.id FROM system_menu m
    JOIN obsolete_hrm_ids o ON m.parent_id = o.id
    WHERE m.deleted = 0
      AND m.id NOT IN (1476, 1478, 1510, 1520, 1521, 1524)
)
UPDATE system_menu
SET visible = 0,
    status = 1,
    deleted = 1,
    update_time = datetime('now', '+8 hours')
WHERE id IN (SELECT id FROM obsolete_hrm_ids);

-- 3. 域二：审批与协同（上提为扁平 2 级并统一 ep:* 图标）
UPDATE system_menu SET parent_id = 148, name = '待办审批', path = 'task/todo', sort = 1, icon = 'ep:bell', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 166;
UPDATE system_menu SET parent_id = 148, name = '发起申请', path = 'task/create', sort = 2, icon = 'ep:edit-pen', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 753;
UPDATE system_menu SET parent_id = 148, name = '我的申请', path = 'task/my', sort = 3, icon = 'ep:document', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 164;
UPDATE system_menu SET parent_id = 148, name = '已办记录', path = 'task/done', sort = 4, icon = 'ep:circle-check', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 167;
UPDATE system_menu SET parent_id = 148, name = '飞书审批流配置', path = 'manager/feishu-approval-flow', sort = 5, icon = 'ep:connection', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 13050;

UPDATE system_menu SET visible = 0, status = 1, deleted = 1, update_time = datetime('now', '+8 hours') WHERE id = 163 AND deleted = 0;
UPDATE system_menu SET visible = 0, update_time = datetime('now', '+8 hours') WHERE id = 149 AND deleted = 0;

-- 4. 域三：运维与平台（统一图标与顺序）
UPDATE system_menu SET name = '系统运行状态', sort = 1, icon = 'ep:odometer', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 13060;
UPDATE system_menu SET name = '定时任务', sort = 2, icon = 'ep:alarm-clock', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 14;
UPDATE system_menu SET name = '文件与图纸库', sort = 3, icon = 'ep:folder-opened', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 95;
UPDATE system_menu SET name = '异常与回调日志', sort = 4, icon = 'ep:warning', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 89;
UPDATE system_menu SET name = '系统参数配置', sort = 5, icon = 'ep:operation', visible = 1, status = 0, deleted = 0, update_time = datetime('now', '+8 hours') WHERE id = 10;

-- 5. 域四：组织与权限（按部门 -> 岗位 -> 用户 -> 角色 -> 字典 -> 菜单排序并统一图标）
UPDATE system_menu SET sort = 1, icon = 'ep:office-building', update_time = datetime('now', '+8 hours') WHERE id = 7;
UPDATE system_menu SET sort = 2, icon = 'ep:postcard', update_time = datetime('now', '+8 hours') WHERE id = 8;
UPDATE system_menu SET sort = 3, icon = 'ep:user', update_time = datetime('now', '+8 hours') WHERE id = 4;
UPDATE system_menu SET sort = 4, icon = 'ep:user-filled', update_time = datetime('now', '+8 hours') WHERE id = 5;
UPDATE system_menu SET sort = 5, icon = 'ep:collection', update_time = datetime('now', '+8 hours') WHERE id = 9;
UPDATE system_menu SET sort = 6, icon = 'ep:menu', update_time = datetime('now', '+8 hours') WHERE id = 6;
