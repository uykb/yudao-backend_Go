-- 清理历史遗留 CRM 角色、重复用户角色绑定，并为 admin 保留唯一超级管理员角色

-- 1. 软删除 system_user_role 中重复的 (tenant_id, user_id, role_id) 有效记录，仅保留最早一条
UPDATE system_user_role
SET deleted = 1,
    update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND id NOT IN (
      SELECT MIN(id)
      FROM system_user_role
      WHERE deleted = 0
      GROUP BY tenant_id, user_id, role_id
  );

-- 2. 若某用户仅绑定了历史 CRM 角色且无其他有效非 CRM 角色，为其补充绑定普通角色 (code='common')
INSERT INTO system_user_role (user_id, role_id, tenant_id, creator, create_time, updater, update_time, deleted)
SELECT DISTINCT ur.user_id, c_role.id, ur.tenant_id, 'migration_007', datetime('now', '+8 hours'), 'migration_007', datetime('now', '+8 hours'), 0
FROM system_user_role ur
JOIN system_role r
  ON r.id = ur.role_id AND r.tenant_id = ur.tenant_id AND r.deleted = 0
JOIN system_role c_role
  ON c_role.tenant_id = ur.tenant_id AND c_role.code = 'common' AND c_role.deleted = 0 AND c_role.status = 0
WHERE ur.deleted = 0
  AND (r.code IN ('crm_admin', 'crm_seller') OR r.name LIKE '%CRM%')
  AND NOT EXISTS (
      SELECT 1
      FROM system_user_role ur2
      JOIN system_role r2
        ON r2.id = ur2.role_id AND r2.tenant_id = ur2.tenant_id AND r2.deleted = 0 AND r2.status = 0
      WHERE ur2.user_id = ur.user_id
        AND ur2.tenant_id = ur.tenant_id
        AND ur2.deleted = 0
        AND r2.code NOT IN ('crm_admin', 'crm_seller')
        AND r2.name NOT LIKE '%CRM%'
  );

-- 3. 软删除历史 CRM 角色的用户绑定、菜单授权与角色本身
UPDATE system_user_role
SET deleted = 1,
    update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND role_id IN (
      SELECT id FROM system_role WHERE code IN ('crm_admin', 'crm_seller') OR name LIKE '%CRM%'
  );

UPDATE system_role_menu
SET deleted = 1,
    update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND role_id IN (
      SELECT id FROM system_role WHERE code IN ('crm_admin', 'crm_seller') OR name LIKE '%CRM%'
  );

UPDATE system_role
SET status = 1,
    deleted = 1,
    update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND (code IN ('crm_admin', 'crm_seller') OR name LIKE '%CRM%');

-- 4. 若 admin 账号已持有超级管理员 (super_admin)，移除冗余的普通角色 (common) 绑定
UPDATE system_user_role
SET deleted = 1,
    update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND user_id IN (
      SELECT id FROM system_users WHERE username = 'admin' AND deleted = 0
  )
  AND role_id IN (
      SELECT id FROM system_role WHERE code = 'common' AND deleted = 0
  )
  AND EXISTS (
      SELECT 1
      FROM system_user_role ur_sa
      JOIN system_role r_sa
        ON r_sa.id = ur_sa.role_id AND r_sa.tenant_id = ur_sa.tenant_id AND r_sa.deleted = 0
      WHERE ur_sa.user_id = system_user_role.user_id
        AND ur_sa.tenant_id = system_user_role.tenant_id
        AND ur_sa.deleted = 0
        AND r_sa.code = 'super_admin'
  );

-- 5. 建立部分唯一索引，从数据库层杜绝同租户同用户重复绑定同一有效角色
CREATE UNIQUE INDEX IF NOT EXISTS idx_sys_user_role_active_uniq
    ON system_user_role (tenant_id, user_id, role_id)
    WHERE deleted = 0;
