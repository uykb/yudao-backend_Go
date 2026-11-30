package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"yw-attendance-engine/internal/domain/system"
)

// PGSystemRepo PostgreSQL 系统权限、字典、组织架构、岗位仓储
type PGSystemRepo struct {
	db *sql.DB
}

func NewPGSystemRepo(db *sql.DB) *PGSystemRepo {
	return &PGSystemRepo{db: db}
}

// ----------------------------------------------------
// 1. 用户管理 (User)
// ----------------------------------------------------

func (r *PGSystemRepo) GetUserByUsername(ctx context.Context, tenantID int64, username string) (*system.User, error) {
	query := `SELECT id, username, password, nickname, COALESCE(dept_id,0), COALESCE(email,''), COALESCE(mobile,''),
                     COALESCE(sex,0), COALESCE(avatar,''), status, tenant_id, COALESCE(feishu_open_id,'')
              FROM system_users
              WHERE tenant_id = $1 AND username = $2 AND deleted = false
              LIMIT 1`
	var u system.User
	err := r.db.QueryRowContext(ctx, query, tenantID, username).Scan(
		&u.ID, &u.Username, &u.Password, &u.Nickname, &u.DeptID, &u.Email, &u.Mobile,
		&u.Sex, &u.Avatar, &u.Status, &u.TenantID, &u.FeishuOpen,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &u, err
}

func (r *PGSystemRepo) GetUserByID(ctx context.Context, tenantID, userID int64) (*system.User, error) {
	query := `SELECT id, username, password, nickname, COALESCE(dept_id,0), COALESCE(email,''), COALESCE(mobile,''),
                     COALESCE(sex,0), COALESCE(avatar,''), status, tenant_id, COALESCE(feishu_open_id,'')
              FROM system_users
              WHERE tenant_id = $1 AND id = $2 AND deleted = false
              LIMIT 1`
	var u system.User
	err := r.db.QueryRowContext(ctx, query, tenantID, userID).Scan(
		&u.ID, &u.Username, &u.Password, &u.Nickname, &u.DeptID, &u.Email, &u.Mobile,
		&u.Sex, &u.Avatar, &u.Status, &u.TenantID, &u.FeishuOpen,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &u, err
}

func (r *PGSystemRepo) GetSimpleUsers(ctx context.Context, tenantID int64) ([]system.User, error) {
	query := `SELECT id, username, nickname, COALESCE(dept_id,0), COALESCE(mobile,'') 
              FROM system_users 
              WHERE tenant_id = $1 AND deleted = false AND status = 0 
              ORDER BY id ASC`
	rows, err := r.db.QueryContext(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.User
	for rows.Next() {
		var u system.User
		if err := rows.Scan(&u.ID, &u.Username, &u.Nickname, &u.DeptID, &u.Mobile); err != nil {
			return nil, err
		}
		list = append(list, u)
	}
	return list, nil
}

func (r *PGSystemRepo) GetUserPage(ctx context.Context, tenantID int64, pageNo, pageSize int, username, mobile string, status *int, deptID int64) ([]system.UserVO, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `u.tenant_id = $1 AND u.deleted = false`
	args := []interface{}{tenantID}
	idx := 2

	if username != "" {
		baseWhere += fmt.Sprintf(" AND u.username ILIKE $%d", idx)
		args = append(args, "%"+username+"%")
		idx++
	}
	if mobile != "" {
		baseWhere += fmt.Sprintf(" AND u.mobile ILIKE $%d", idx)
		args = append(args, "%"+mobile+"%")
		idx++
	}
	if status != nil {
		baseWhere += fmt.Sprintf(" AND u.status = $%d", idx)
		args = append(args, *status)
		idx++
	}
	if deptID > 0 {
		baseWhere += fmt.Sprintf(" AND u.dept_id = $%d", idx)
		args = append(args, deptID)
		idx++
	}

	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_users u WHERE %s`, baseWhere)
	var total int64
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT u.id, u.username, u.nickname, COALESCE(u.dept_id,0), COALESCE(d.name,''),
		       COALESCE(u.post_ids,''), COALESCE(u.email,''), COALESCE(u.mobile,''),
		       COALESCE(u.sex,0), COALESCE(u.avatar,''), u.status, COALESCE(u.remark,''),
		       COALESCE(u.login_ip,''), u.login_date, u.create_time
		FROM system_users u
		LEFT JOIN system_dept d ON u.dept_id = d.id AND d.deleted = false
		WHERE %s
		ORDER BY u.id DESC
		LIMIT $%d OFFSET $%d`, baseWhere, idx, idx+1)

	args = append(args, pageSize, offset)
	rows, err := r.db.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.UserVO
	for rows.Next() {
		var u system.UserVO
		var postIDsStr string
		var loginDate sql.NullTime
		if err := rows.Scan(
			&u.ID, &u.Username, &u.Nickname, &u.DeptID, &u.DeptName,
			&postIDsStr, &u.Email, &u.Mobile,
			&u.Sex, &u.Avatar, &u.Status, &u.Remark,
			&u.LoginIP, &loginDate, &u.CreateTime,
		); err != nil {
			return nil, 0, err
		}
		if loginDate.Valid {
			u.LoginDate = &loginDate.Time
		}
		u.PostIDs = parseCommaInt64s(postIDsStr)
		list = append(list, u)
	}

	return list, total, nil
}

func (r *PGSystemRepo) GetUserDetail(ctx context.Context, tenantID, userID int64) (*system.UserVO, []int64, []int64, error) {
	query := `SELECT u.id, u.username, u.nickname, COALESCE(u.dept_id,0), COALESCE(d.name,''),
                     COALESCE(u.post_ids,''), COALESCE(u.email,''), COALESCE(u.mobile,''),
                     COALESCE(u.sex,0), COALESCE(u.avatar,''), u.status, COALESCE(u.remark,''),
                     COALESCE(u.login_ip,''), u.login_date, u.create_time
              FROM system_users u
              LEFT JOIN system_dept d ON u.dept_id = d.id AND d.deleted = false
              WHERE u.tenant_id = $1 AND u.id = $2 AND u.deleted = false`
	var u system.UserVO
	var postIDsStr string
	var loginDate sql.NullTime
	err := r.db.QueryRowContext(ctx, query, tenantID, userID).Scan(
		&u.ID, &u.Username, &u.Nickname, &u.DeptID, &u.DeptName,
		&postIDsStr, &u.Email, &u.Mobile,
		&u.Sex, &u.Avatar, &u.Status, &u.Remark,
		&u.LoginIP, &loginDate, &u.CreateTime,
	)
	if err != nil {
		return nil, nil, nil, err
	}
	if loginDate.Valid {
		u.LoginDate = &loginDate.Time
	}
	postIDs := parseCommaInt64s(postIDsStr)
	u.PostIDs = postIDs

	roleIDs, _ := r.GetUserRoleIDs(ctx, tenantID, userID)
	return &u, roleIDs, postIDs, nil
}

func (r *PGSystemRepo) CreateUser(ctx context.Context, tenantID int64, u *system.UserVO, passwordBcrypt string, roleIDs []int64) (int64, error) {
	postIDsStr := joinInt64s(u.PostIDs)
	query := `INSERT INTO system_users (
		tenant_id, username, password, nickname, dept_id, post_ids, email, mobile, sex, avatar, status, remark, create_time, update_time, deleted
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NOW(), NOW(), false) RETURNING id`

	var newID int64
	err := r.db.QueryRowContext(ctx, query,
		tenantID, u.Username, passwordBcrypt, u.Nickname, u.DeptID, postIDsStr,
		u.Email, u.Mobile, u.Sex, u.Avatar, u.Status, u.Remark,
	).Scan(&newID)
	if err != nil {
		return 0, err
	}

	if len(roleIDs) > 0 {
		_ = r.AssignUserRoles(ctx, tenantID, newID, roleIDs)
	}
	return newID, nil
}

func (r *PGSystemRepo) UpdateUser(ctx context.Context, tenantID int64, u *system.UserVO, roleIDs []int64) error {
	postIDsStr := joinInt64s(u.PostIDs)
	query := `UPDATE system_users SET
		nickname = $1, dept_id = $2, post_ids = $3, email = $4, mobile = $5,
		sex = $6, remark = $7, status = $8, update_time = NOW()
		WHERE tenant_id = $9 AND id = $10 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query,
		u.Nickname, u.DeptID, postIDsStr, u.Email, u.Mobile,
		u.Sex, u.Remark, u.Status, tenantID, u.ID,
	)
	if err != nil {
		return err
	}
	if roleIDs != nil {
		_ = r.AssignUserRoles(ctx, tenantID, u.ID, roleIDs)
	}
	return nil
}

func (r *PGSystemRepo) DeleteUser(ctx context.Context, tenantID, userID int64) error {
	query := `UPDATE system_users SET deleted = true, update_time = NOW() WHERE tenant_id = $1 AND id = $2`
	_, err := r.db.ExecContext(ctx, query, tenantID, userID)
	return err
}

func (r *PGSystemRepo) UpdateUserPassword(ctx context.Context, tenantID, userID int64, bcryptPwd string) error {
	query := `UPDATE system_users SET password = $1, update_time = NOW() WHERE tenant_id = $2 AND id = $3 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query, bcryptPwd, tenantID, userID)
	return err
}

func (r *PGSystemRepo) UpdateUserStatus(ctx context.Context, tenantID, userID int64, status int) error {
	query := `UPDATE system_users SET status = $1, update_time = NOW() WHERE tenant_id = $2 AND id = $3 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query, status, tenantID, userID)
	return err
}

func (r *PGSystemRepo) GetUserRoleIDs(ctx context.Context, tenantID, userID int64) ([]int64, error) {
	query := `SELECT role_id FROM system_user_role WHERE user_id = $1 AND tenant_id = $2 AND deleted = false`
	rows, err := r.db.QueryContext(ctx, query, userID, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var roleIDs []int64
	for rows.Next() {
		var rid int64
		if err := rows.Scan(&rid); err == nil {
			roleIDs = append(roleIDs, rid)
		}
	}
	return roleIDs, nil
}

func (r *PGSystemRepo) AssignUserRoles(ctx context.Context, tenantID, userID int64, roleIDs []int64) error {
	// 标记旧角色为删除
	_, _ = r.db.ExecContext(ctx, `DELETE FROM system_user_role WHERE user_id = $1 AND tenant_id = $2`, userID, tenantID)
	for _, rid := range roleIDs {
		_, _ = r.db.ExecContext(ctx, `INSERT INTO system_user_role (user_id, role_id, tenant_id, create_time, update_time, deleted) VALUES ($1, $2, $3, NOW(), NOW(), false)`, userID, rid, tenantID)
	}
	return nil
}

// ----------------------------------------------------
// 2. 角色管理 (Role)
// ----------------------------------------------------

func (r *PGSystemRepo) GetRolesByUserID(ctx context.Context, tenantID, userID int64) ([]system.Role, error) {
	query := `SELECT r.id, r.name, r.code, r.status, r.tenant_id
              FROM system_role r
              INNER JOIN system_user_role ur ON r.id = ur.role_id
              WHERE ur.user_id = $1 AND r.tenant_id = $2 AND r.deleted = false AND ur.deleted = false AND r.status = 0`
	rows, err := r.db.QueryContext(ctx, query, userID, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var roles []system.Role
	for rows.Next() {
		var role system.Role
		if err := rows.Scan(&role.ID, &role.Name, &role.Code, &role.Status, &role.TenantID); err != nil {
			return nil, err
		}
		roles = append(roles, role)
	}
	return roles, nil
}

func (r *PGSystemRepo) GetRolePage(ctx context.Context, tenantID int64, pageNo, pageSize int, name, code string, status *int) ([]system.Role, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `tenant_id = $1 AND deleted = false`
	args := []interface{}{tenantID}
	idx := 2

	if name != "" {
		baseWhere += fmt.Sprintf(" AND name ILIKE $%d", idx)
		args = append(args, "%"+name+"%")
		idx++
	}
	if code != "" {
		baseWhere += fmt.Sprintf(" AND code ILIKE $%d", idx)
		args = append(args, "%"+code+"%")
		idx++
	}
	if status != nil {
		baseWhere += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, *status)
		idx++
	}

	var total int64
	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_role WHERE %s`, baseWhere)
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT id, name, code, sort, data_scope, COALESCE(data_scope_dept_ids,''), status, type, COALESCE(remark,''), tenant_id, create_time
		FROM system_role
		WHERE %s
		ORDER BY sort ASC, id ASC
		LIMIT $%d OFFSET $%d`, baseWhere, idx, idx+1)

	args = append(args, pageSize, offset)
	rows, err := r.db.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.Role
	for rows.Next() {
		var role system.Role
		var deptIDsStr string
		if err := rows.Scan(
			&role.ID, &role.Name, &role.Code, &role.Sort, &role.DataScope, &deptIDsStr,
			&role.Status, &role.Type, &role.Remark, &role.TenantID, &role.CreateTime,
		); err != nil {
			return nil, 0, err
		}
		role.DataScopeDeptIDs = parseCommaInt64s(deptIDsStr)
		list = append(list, role)
	}

	return list, total, nil
}

func (r *PGSystemRepo) GetSimpleRoles(ctx context.Context, tenantID int64) ([]system.Role, error) {
	query := `SELECT id, name, code, sort, status, type, tenant_id FROM system_role WHERE tenant_id = $1 AND deleted = false AND status = 0 ORDER BY sort ASC, id ASC`
	rows, err := r.db.QueryContext(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.Role
	for rows.Next() {
		var role system.Role
		if err := rows.Scan(&role.ID, &role.Name, &role.Code, &role.Sort, &role.Status, &role.Type, &role.TenantID); err != nil {
			return nil, err
		}
		list = append(list, role)
	}
	return list, nil
}

func (r *PGSystemRepo) GetRole(ctx context.Context, tenantID, id int64) (*system.Role, error) {
	query := `SELECT id, name, code, sort, data_scope, COALESCE(data_scope_dept_ids,''), status, type, COALESCE(remark,''), tenant_id, create_time
              FROM system_role WHERE tenant_id = $1 AND id = $2 AND deleted = false`
	var role system.Role
	var deptIDsStr string
	err := r.db.QueryRowContext(ctx, query, tenantID, id).Scan(
		&role.ID, &role.Name, &role.Code, &role.Sort, &role.DataScope, &deptIDsStr,
		&role.Status, &role.Type, &role.Remark, &role.TenantID, &role.CreateTime,
	)
	if err != nil {
		return nil, err
	}
	role.DataScopeDeptIDs = parseCommaInt64s(deptIDsStr)
	return &role, nil
}

func (r *PGSystemRepo) CreateRole(ctx context.Context, tenantID int64, role *system.Role) (int64, error) {
	query := `INSERT INTO system_role (
		tenant_id, name, code, sort, data_scope, data_scope_dept_ids, status, type, remark, create_time, update_time, deleted
	) VALUES ($1, $2, $3, $4, 1, '', $5, 0, $6, NOW(), NOW(), false) RETURNING id`
	var newID int64
	err := r.db.QueryRowContext(ctx, query, tenantID, role.Name, role.Code, role.Sort, role.Status, role.Remark).Scan(&newID)
	return newID, err
}

func (r *PGSystemRepo) UpdateRole(ctx context.Context, tenantID int64, role *system.Role) error {
	query := `UPDATE system_role SET name = $1, code = $2, sort = $3, status = $4, remark = $5, update_time = NOW()
              WHERE tenant_id = $6 AND id = $7 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query, role.Name, role.Code, role.Sort, role.Status, role.Remark, tenantID, role.ID)
	return err
}

func (r *PGSystemRepo) DeleteRole(ctx context.Context, tenantID, id int64) error {
	query := `UPDATE system_role SET deleted = true, update_time = NOW() WHERE tenant_id = $1 AND id = $2`
	_, err := r.db.ExecContext(ctx, query, tenantID, id)
	return err
}

func (r *PGSystemRepo) UpdateRoleStatus(ctx context.Context, tenantID, id int64, status int) error {
	query := `UPDATE system_role SET status = $1, update_time = NOW() WHERE tenant_id = $2 AND id = $3 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query, status, tenantID, id)
	return err
}

func (r *PGSystemRepo) GetRoleMenuIDs(ctx context.Context, roleID int64) ([]int64, error) {
	query := `SELECT menu_id FROM system_role_menu WHERE role_id = $1 AND deleted = false`
	rows, err := r.db.QueryContext(ctx, query, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []int64
	for rows.Next() {
		var mid int64
		if err := rows.Scan(&mid); err == nil {
			list = append(list, mid)
		}
	}
	return list, nil
}

func (r *PGSystemRepo) AssignRoleMenus(ctx context.Context, roleID int64, menuIDs []int64) error {
	_, _ = r.db.ExecContext(ctx, `DELETE FROM system_role_menu WHERE role_id = $1`, roleID)
	for _, mid := range menuIDs {
		_, _ = r.db.ExecContext(ctx, `INSERT INTO system_role_menu (role_id, menu_id, tenant_id, create_time, update_time, deleted) VALUES ($1, $2, 1, NOW(), NOW(), false)`, roleID, mid)
	}
	return nil
}

func (r *PGSystemRepo) AssignRoleDataScope(ctx context.Context, roleID int64, dataScope int, deptIDs []int64) error {
	deptIDsStr := joinInt64s(deptIDs)
	query := `UPDATE system_role SET data_scope = $1, data_scope_dept_ids = $2, update_time = NOW() WHERE id = $3 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query, dataScope, deptIDsStr, roleID)
	return err
}

// ----------------------------------------------------
// 3. 菜单管理 (Menu)
// ----------------------------------------------------

func (r *PGSystemRepo) GetMenusByRoleIDs(ctx context.Context, roleIDs []int64, isSuperAdmin bool) ([]system.Menu, error) {
	var query string
	var args []interface{}

	if isSuperAdmin {
		query = `SELECT id, name, COALESCE(permission,''), type, sort, parent_id, COALESCE(path,''),
                        COALESCE(icon,'#'), COALESCE(component,''), COALESCE(component_name,''),
                        status, visible, keep_alive, always_show, create_time
                 FROM system_menu
                 WHERE deleted = false AND status = 0
                 ORDER BY sort ASC, id ASC`
	} else {
		if len(roleIDs) == 0 {
			return []system.Menu{}, nil
		}
		placeholders := make([]string, len(roleIDs))
		for i, id := range roleIDs {
			placeholders[i] = fmt.Sprintf("$%d", i+1)
			args = append(args, id)
		}
		query = fmt.Sprintf(`SELECT DISTINCT m.id, m.name, COALESCE(m.permission,''), m.type, m.sort, m.parent_id, COALESCE(m.path,''),
                                            COALESCE(m.icon,'#'), COALESCE(m.component,''), COALESCE(m.component_name,''),
                                            m.status, m.visible, m.keep_alive, m.always_show, m.create_time
                             FROM system_menu m
                             INNER JOIN system_role_menu rm ON m.id = rm.menu_id
                             WHERE m.deleted = false AND m.status = 0 AND rm.deleted = false
                               AND rm.role_id IN (%s)
                             ORDER BY m.sort ASC, m.id ASC`, strings.Join(placeholders, ","))
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var menus []system.Menu
	for rows.Next() {
		var m system.Menu
		if err := rows.Scan(
			&m.ID, &m.Name, &m.Permission, &m.Type, &m.Sort, &m.ParentID, &m.Path,
			&m.Icon, &m.Component, &m.ComponentName, &m.Status, &m.Visible, &m.KeepAlive, &m.AlwaysShow, &m.CreateTime,
		); err != nil {
			return nil, err
		}
		menus = append(menus, m)
	}
	return menus, nil
}

func (r *PGSystemRepo) GetMenuList(ctx context.Context, name string, status *int) ([]system.Menu, error) {
	baseWhere := `deleted = false`
	var args []interface{}
	idx := 1

	if name != "" {
		baseWhere += fmt.Sprintf(" AND name ILIKE $%d", idx)
		args = append(args, "%"+name+"%")
		idx++
	}
	if status != nil {
		baseWhere += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, *status)
		idx++
	}

	query := fmt.Sprintf(`SELECT id, name, COALESCE(permission,''), type, sort, parent_id, COALESCE(path,''),
                                 COALESCE(icon,'#'), COALESCE(component,''), COALESCE(component_name,''),
                                 status, visible, keep_alive, always_show, create_time
                          FROM system_menu WHERE %s ORDER BY sort ASC, id ASC`, baseWhere)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.Menu
	for rows.Next() {
		var m system.Menu
		if err := rows.Scan(
			&m.ID, &m.Name, &m.Permission, &m.Type, &m.Sort, &m.ParentID, &m.Path,
			&m.Icon, &m.Component, &m.ComponentName, &m.Status, &m.Visible, &m.KeepAlive, &m.AlwaysShow, &m.CreateTime,
		); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, nil
}

func (r *PGSystemRepo) GetMenu(ctx context.Context, id int64) (*system.Menu, error) {
	query := `SELECT id, name, COALESCE(permission,''), type, sort, parent_id, COALESCE(path,''),
                     COALESCE(icon,'#'), COALESCE(component,''), COALESCE(component_name,''),
                     status, visible, keep_alive, always_show, create_time
              FROM system_menu WHERE id = $1 AND deleted = false`
	var m system.Menu
	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&m.ID, &m.Name, &m.Permission, &m.Type, &m.Sort, &m.ParentID, &m.Path,
		&m.Icon, &m.Component, &m.ComponentName, &m.Status, &m.Visible, &m.KeepAlive, &m.AlwaysShow, &m.CreateTime,
	)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (r *PGSystemRepo) CreateMenu(ctx context.Context, m *system.Menu) (int64, error) {
	query := `INSERT INTO system_menu (
		name, permission, type, sort, parent_id, path, icon, component, component_name, status, visible, keep_alive, always_show, create_time, update_time, deleted
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NOW(), NOW(), false) RETURNING id`
	var newID int64
	err := r.db.QueryRowContext(ctx, query,
		m.Name, m.Permission, m.Type, m.Sort, m.ParentID, m.Path, m.Icon,
		m.Component, m.ComponentName, m.Status, m.Visible, m.KeepAlive, m.AlwaysShow,
	).Scan(&newID)
	return newID, err
}

func (r *PGSystemRepo) UpdateMenu(ctx context.Context, m *system.Menu) error {
	query := `UPDATE system_menu SET
		name = $1, permission = $2, type = $3, sort = $4, parent_id = $5, path = $6,
		icon = $7, component = $8, component_name = $9, status = $10, visible = $11,
		keep_alive = $12, always_show = $13, update_time = NOW()
		WHERE id = $14 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query,
		m.Name, m.Permission, m.Type, m.Sort, m.ParentID, m.Path, m.Icon,
		m.Component, m.ComponentName, m.Status, m.Visible, m.KeepAlive, m.AlwaysShow, m.ID,
	)
	return err
}

func (r *PGSystemRepo) DeleteMenu(ctx context.Context, id int64) error {
	query := `UPDATE system_menu SET deleted = true, update_time = NOW() WHERE id = $1`
	_, err := r.db.ExecContext(ctx, query, id)
	return err
}

// ----------------------------------------------------
// 4. 部门管理 (Dept)
// ----------------------------------------------------

func (r *PGSystemRepo) GetAllDepts(ctx context.Context, tenantID int64) ([]system.Dept, error) {
	query := `SELECT id, name, parent_id, status FROM system_dept WHERE tenant_id = $1 AND deleted = false ORDER BY sort ASC, id ASC`
	rows, err := r.db.QueryContext(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.Dept
	for rows.Next() {
		var d system.Dept
		if err := rows.Scan(&d.ID, &d.Name, &d.ParentID, &d.Status); err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, nil
}

func (r *PGSystemRepo) GetDeptList(ctx context.Context, tenantID int64, name string, status *int) ([]system.Dept, error) {
	baseWhere := `tenant_id = $1 AND deleted = false`
	args := []interface{}{tenantID}
	idx := 2

	if name != "" {
		baseWhere += fmt.Sprintf(" AND name ILIKE $%d", idx)
		args = append(args, "%"+name+"%")
		idx++
	}
	if status != nil {
		baseWhere += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, *status)
		idx++
	}

	query := fmt.Sprintf(`SELECT id, name, parent_id, sort, COALESCE(leader_user_id,0), COALESCE(phone,''), COALESCE(email,''), status, create_time
                          FROM system_dept WHERE %s ORDER BY sort ASC, id ASC`, baseWhere)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.Dept
	for rows.Next() {
		var d system.Dept
		if err := rows.Scan(&d.ID, &d.Name, &d.ParentID, &d.Sort, &d.LeaderUserID, &d.Phone, &d.Email, &d.Status, &d.CreateTime); err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, nil
}

func (r *PGSystemRepo) GetDept(ctx context.Context, tenantID, id int64) (*system.Dept, error) {
	query := `SELECT id, name, parent_id, sort, COALESCE(leader_user_id,0), COALESCE(phone,''), COALESCE(email,''), status, create_time
              FROM system_dept WHERE tenant_id = $1 AND id = $2 AND deleted = false`
	var d system.Dept
	err := r.db.QueryRowContext(ctx, query, tenantID, id).Scan(
		&d.ID, &d.Name, &d.ParentID, &d.Sort, &d.LeaderUserID, &d.Phone, &d.Email, &d.Status, &d.CreateTime,
	)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (r *PGSystemRepo) CreateDept(ctx context.Context, tenantID int64, d *system.Dept) (int64, error) {
	query := `INSERT INTO system_dept (
		tenant_id, name, parent_id, sort, leader_user_id, phone, email, status, create_time, update_time, deleted
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW(), NOW(), false) RETURNING id`
	var newID int64
	err := r.db.QueryRowContext(ctx, query,
		tenantID, d.Name, d.ParentID, d.Sort, d.LeaderUserID, d.Phone, d.Email, d.Status,
	).Scan(&newID)
	return newID, err
}

func (r *PGSystemRepo) UpdateDept(ctx context.Context, tenantID int64, d *system.Dept) error {
	query := `UPDATE system_dept SET
		name = $1, parent_id = $2, sort = $3, leader_user_id = $4, phone = $5, email = $6, status = $7, update_time = NOW()
		WHERE tenant_id = $8 AND id = $9 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query,
		d.Name, d.ParentID, d.Sort, d.LeaderUserID, d.Phone, d.Email, d.Status, tenantID, d.ID,
	)
	return err
}

func (r *PGSystemRepo) DeleteDept(ctx context.Context, tenantID, id int64) error {
	query := `UPDATE system_dept SET deleted = true, update_time = NOW() WHERE tenant_id = $1 AND id = $2`
	_, err := r.db.ExecContext(ctx, query, tenantID, id)
	return err
}

// ----------------------------------------------------
// 5. 岗位管理 (Post)
// ----------------------------------------------------

func (r *PGSystemRepo) GetPostPage(ctx context.Context, tenantID int64, pageNo, pageSize int, name, code string, status *int) ([]system.Post, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `tenant_id = $1 AND deleted = false`
	args := []interface{}{tenantID}
	idx := 2

	if name != "" {
		baseWhere += fmt.Sprintf(" AND name ILIKE $%d", idx)
		args = append(args, "%"+name+"%")
		idx++
	}
	if code != "" {
		baseWhere += fmt.Sprintf(" AND code ILIKE $%d", idx)
		args = append(args, "%"+code+"%")
		idx++
	}
	if status != nil {
		baseWhere += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, *status)
		idx++
	}

	var total int64
	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_post WHERE %s`, baseWhere)
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT id, name, code, sort, status, COALESCE(remark,''), tenant_id, create_time
		FROM system_post
		WHERE %s
		ORDER BY sort ASC, id ASC
		LIMIT $%d OFFSET $%d`, baseWhere, idx, idx+1)

	args = append(args, pageSize, offset)
	rows, err := r.db.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.Post
	for rows.Next() {
		var p system.Post
		if err := rows.Scan(&p.ID, &p.Name, &p.Code, &p.Sort, &p.Status, &p.Remark, &p.TenantID, &p.CreateTime); err != nil {
			return nil, 0, err
		}
		list = append(list, p)
	}

	return list, total, nil
}

func (r *PGSystemRepo) GetSimplePosts(ctx context.Context, tenantID int64) ([]system.Post, error) {
	query := `SELECT id, name, code, sort, status, COALESCE(remark,''), tenant_id, create_time
              FROM system_post WHERE tenant_id = $1 AND deleted = false AND status = 0 ORDER BY sort ASC, id ASC`
	rows, err := r.db.QueryContext(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.Post
	for rows.Next() {
		var p system.Post
		if err := rows.Scan(&p.ID, &p.Name, &p.Code, &p.Sort, &p.Status, &p.Remark, &p.TenantID, &p.CreateTime); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, nil
}

func (r *PGSystemRepo) GetPost(ctx context.Context, tenantID, id int64) (*system.Post, error) {
	query := `SELECT id, name, code, sort, status, COALESCE(remark,''), tenant_id, create_time
              FROM system_post WHERE tenant_id = $1 AND id = $2 AND deleted = false`
	var p system.Post
	err := r.db.QueryRowContext(ctx, query, tenantID, id).Scan(
		&p.ID, &p.Name, &p.Code, &p.Sort, &p.Status, &p.Remark, &p.TenantID, &p.CreateTime,
	)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (r *PGSystemRepo) CreatePost(ctx context.Context, tenantID int64, p *system.Post) (int64, error) {
	query := `INSERT INTO system_post (
		tenant_id, name, code, sort, status, remark, create_time, update_time, deleted
	) VALUES ($1, $2, $3, $4, $5, $6, NOW(), NOW(), false) RETURNING id`
	var newID int64
	err := r.db.QueryRowContext(ctx, query, tenantID, p.Name, p.Code, p.Sort, p.Status, p.Remark).Scan(&newID)
	return newID, err
}

func (r *PGSystemRepo) UpdatePost(ctx context.Context, tenantID int64, p *system.Post) error {
	query := `UPDATE system_post SET name = $1, code = $2, sort = $3, status = $4, remark = $5, update_time = NOW()
              WHERE tenant_id = $6 AND id = $7 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query, p.Name, p.Code, p.Sort, p.Status, p.Remark, tenantID, p.ID)
	return err
}

func (r *PGSystemRepo) DeletePost(ctx context.Context, tenantID, id int64) error {
	query := `UPDATE system_post SET deleted = true, update_time = NOW() WHERE tenant_id = $1 AND id = $2`
	_, err := r.db.ExecContext(ctx, query, tenantID, id)
	return err
}

// ----------------------------------------------------
// 6. 字典管理 (Dict Type & Data)
// ----------------------------------------------------

func (r *PGSystemRepo) GetAllDictData(ctx context.Context) ([]system.DictData, error) {
	query := `SELECT id, sort, label, value, dict_type, status, COALESCE(color_type,''), COALESCE(css_class,'')
              FROM system_dict_data
              WHERE deleted = false AND status = 0
              ORDER BY dict_type ASC, sort ASC`
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.DictData
	for rows.Next() {
		var d system.DictData
		if err := rows.Scan(&d.ID, &d.Sort, &d.Label, &d.Value, &d.DictType, &d.Status, &d.ColorType, &d.CssClass); err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, nil
}

func (r *PGSystemRepo) GetDictTypePage(ctx context.Context, pageNo, pageSize int, name, typeStr string, status *int) ([]system.DictType, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `deleted = false`
	var args []interface{}
	idx := 1

	if name != "" {
		baseWhere += fmt.Sprintf(" AND name ILIKE $%d", idx)
		args = append(args, "%"+name+"%")
		idx++
	}
	if typeStr != "" {
		baseWhere += fmt.Sprintf(" AND type ILIKE $%d", idx)
		args = append(args, "%"+typeStr+"%")
		idx++
	}
	if status != nil {
		baseWhere += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, *status)
		idx++
	}

	var total int64
	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_dict_type WHERE %s`, baseWhere)
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT id, name, type, status, COALESCE(remark,''), create_time
		FROM system_dict_type
		WHERE %s
		ORDER BY id DESC
		LIMIT $%d OFFSET $%d`, baseWhere, idx, idx+1)

	args = append(args, pageSize, offset)
	rows, err := r.db.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.DictType
	for rows.Next() {
		var dt system.DictType
		if err := rows.Scan(&dt.ID, &dt.Name, &dt.Type, &dt.Status, &dt.Remark, &dt.CreateTime); err != nil {
			return nil, 0, err
		}
		list = append(list, dt)
	}

	return list, total, nil
}

func (r *PGSystemRepo) GetSimpleDictTypes(ctx context.Context) ([]system.DictType, error) {
	query := `SELECT id, name, type, status, COALESCE(remark,''), create_time
              FROM system_dict_type WHERE deleted = false AND status = 0 ORDER BY id ASC`
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.DictType
	for rows.Next() {
		var dt system.DictType
		if err := rows.Scan(&dt.ID, &dt.Name, &dt.Type, &dt.Status, &dt.Remark, &dt.CreateTime); err != nil {
			return nil, err
		}
		list = append(list, dt)
	}
	return list, nil
}

func (r *PGSystemRepo) GetDictType(ctx context.Context, id int64) (*system.DictType, error) {
	query := `SELECT id, name, type, status, COALESCE(remark,''), create_time FROM system_dict_type WHERE id = $1 AND deleted = false`
	var dt system.DictType
	err := r.db.QueryRowContext(ctx, query, id).Scan(&dt.ID, &dt.Name, &dt.Type, &dt.Status, &dt.Remark, &dt.CreateTime)
	if err != nil {
		return nil, err
	}
	return &dt, nil
}

func (r *PGSystemRepo) CreateDictType(ctx context.Context, dt *system.DictType) (int64, error) {
	query := `INSERT INTO system_dict_type (name, type, status, remark, create_time, update_time, deleted) VALUES ($1, $2, $3, $4, NOW(), NOW(), false) RETURNING id`
	var newID int64
	err := r.db.QueryRowContext(ctx, query, dt.Name, dt.Type, dt.Status, dt.Remark).Scan(&newID)
	return newID, err
}

func (r *PGSystemRepo) UpdateDictType(ctx context.Context, dt *system.DictType) error {
	query := `UPDATE system_dict_type SET name = $1, type = $2, status = $3, remark = $4, update_time = NOW() WHERE id = $5 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query, dt.Name, dt.Type, dt.Status, dt.Remark, dt.ID)
	return err
}

func (r *PGSystemRepo) DeleteDictType(ctx context.Context, id int64) error {
	query := `UPDATE system_dict_type SET deleted = true, update_time = NOW() WHERE id = $1`
	_, err := r.db.ExecContext(ctx, query, id)
	return err
}

func (r *PGSystemRepo) GetDictDataPage(ctx context.Context, pageNo, pageSize int, label, dictType string, status *int) ([]system.DictData, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `deleted = false`
	var args []interface{}
	idx := 1

	if label != "" {
		baseWhere += fmt.Sprintf(" AND label ILIKE $%d", idx)
		args = append(args, "%"+label+"%")
		idx++
	}
	if dictType != "" {
		baseWhere += fmt.Sprintf(" AND dict_type = $%d", idx)
		args = append(args, dictType)
		idx++
	}
	if status != nil {
		baseWhere += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, *status)
		idx++
	}

	var total int64
	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_dict_data WHERE %s`, baseWhere)
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT id, sort, label, value, dict_type, status, COALESCE(color_type,''), COALESCE(css_class,''), COALESCE(remark,''), create_time
		FROM system_dict_data
		WHERE %s
		ORDER BY sort ASC, id ASC
		LIMIT $%d OFFSET $%d`, baseWhere, idx, idx+1)

	args = append(args, pageSize, offset)
	rows, err := r.db.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.DictData
	for rows.Next() {
		var dd system.DictData
		if err := rows.Scan(
			&dd.ID, &dd.Sort, &dd.Label, &dd.Value, &dd.DictType, &dd.Status,
			&dd.ColorType, &dd.CssClass, &dd.Remark, &dd.CreateTime,
		); err != nil {
			return nil, 0, err
		}
		list = append(list, dd)
	}

	return list, total, nil
}

func (r *PGSystemRepo) GetDictDataByType(ctx context.Context, dictType string) ([]system.DictData, error) {
	query := `SELECT id, sort, label, value, dict_type, status, COALESCE(color_type,''), COALESCE(css_class,''), COALESCE(remark,''), create_time
              FROM system_dict_data WHERE dict_type = $1 AND deleted = false AND status = 0 ORDER BY sort ASC, id ASC`
	rows, err := r.db.QueryContext(ctx, query, dictType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.DictData
	for rows.Next() {
		var dd system.DictData
		if err := rows.Scan(
			&dd.ID, &dd.Sort, &dd.Label, &dd.Value, &dd.DictType, &dd.Status,
			&dd.ColorType, &dd.CssClass, &dd.Remark, &dd.CreateTime,
		); err != nil {
			return nil, err
		}
		list = append(list, dd)
	}
	return list, nil
}

func (r *PGSystemRepo) GetDictData(ctx context.Context, id int64) (*system.DictData, error) {
	query := `SELECT id, sort, label, value, dict_type, status, COALESCE(color_type,''), COALESCE(css_class,''), COALESCE(remark,''), create_time
              FROM system_dict_data WHERE id = $1 AND deleted = false`
	var dd system.DictData
	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&dd.ID, &dd.Sort, &dd.Label, &dd.Value, &dd.DictType, &dd.Status,
		&dd.ColorType, &dd.CssClass, &dd.Remark, &dd.CreateTime,
	)
	if err != nil {
		return nil, err
	}
	return &dd, nil
}

func (r *PGSystemRepo) CreateDictData(ctx context.Context, dd *system.DictData) (int64, error) {
	query := `INSERT INTO system_dict_data (
		sort, label, value, dict_type, status, color_type, css_class, remark, create_time, update_time, deleted
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW(), NOW(), false) RETURNING id`
	var newID int64
	err := r.db.QueryRowContext(ctx, query,
		dd.Sort, dd.Label, dd.Value, dd.DictType, dd.Status, dd.ColorType, dd.CssClass, dd.Remark,
	).Scan(&newID)
	return newID, err
}

func (r *PGSystemRepo) UpdateDictData(ctx context.Context, dd *system.DictData) error {
	query := `UPDATE system_dict_data SET
		sort = $1, label = $2, value = $3, dict_type = $4, status = $5,
		color_type = $6, css_class = $7, remark = $8, update_time = NOW()
		WHERE id = $9 AND deleted = false`
	_, err := r.db.ExecContext(ctx, query,
		dd.Sort, dd.Label, dd.Value, dd.DictType, dd.Status,
		dd.ColorType, dd.CssClass, dd.Remark, dd.ID,
	)
	return err
}

func (r *PGSystemRepo) DeleteDictData(ctx context.Context, id int64) error {
	query := `UPDATE system_dict_data SET deleted = true, update_time = NOW() WHERE id = $1`
	_, err := r.db.ExecContext(ctx, query, id)
	return err
}

// ----------------------------------------------------
// 辅助函数
// ----------------------------------------------------

func parseCommaInt64s(s string) []int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return []int64{}
	}
	parts := strings.Split(s, ",")
	var result []int64
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if n, err := strconv.ParseInt(p, 10, 64); err == nil {
			result = append(result, n)
		}
	}
	return result
}

func joinInt64s(nums []int64) string {
	if len(nums) == 0 {
		return ""
	}
	strs := make([]string, len(nums))
	for i, n := range nums {
		strs[i] = strconv.FormatInt(n, 10)
	}
	return strings.Join(strs, ",")
}
