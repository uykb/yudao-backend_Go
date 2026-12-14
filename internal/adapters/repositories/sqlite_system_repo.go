package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/domain/system"
)

// SQLiteSystemRepo SQLite (WAL) 系统权限、字典、组织架构、岗位仓储
type SQLiteSystemRepo struct {
	store *db.Store
}

func NewSQLiteSystemRepo(store *db.Store) *SQLiteSystemRepo {
	return &SQLiteSystemRepo{store: store}
}

// ----------------------------------------------------
// 1. 用户管理 (User)
// ----------------------------------------------------

func (r *SQLiteSystemRepo) GetUserByUsername(ctx context.Context, tenantID int64, username string) (*system.User, error) {
	query := `SELECT id, username, password, nickname, COALESCE(dept_id,0), COALESCE(email,''), COALESCE(mobile,''),
                     COALESCE(sex,0), COALESCE(avatar,''), status, tenant_id, COALESCE(feishu_open_id,'')
              FROM system_users
              WHERE tenant_id = ? AND username = ? AND deleted = 0
              LIMIT 1`
	var u system.User
	err := r.store.ReadDB.QueryRowContext(ctx, query, tenantID, username).Scan(
		&u.ID, &u.Username, &u.Password, &u.Nickname, &u.DeptID, &u.Email, &u.Mobile,
		&u.Sex, &u.Avatar, &u.Status, &u.TenantID, &u.FeishuOpen,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &u, err
}

func (r *SQLiteSystemRepo) GetUserByID(ctx context.Context, tenantID, userID int64) (*system.User, error) {
	query := `SELECT id, username, password, nickname, COALESCE(dept_id,0), COALESCE(email,''), COALESCE(mobile,''),
                     COALESCE(sex,0), COALESCE(avatar,''), status, tenant_id, COALESCE(feishu_open_id,'')
              FROM system_users
              WHERE tenant_id = ? AND id = ? AND deleted = 0
              LIMIT 1`
	var u system.User
	err := r.store.ReadDB.QueryRowContext(ctx, query, tenantID, userID).Scan(
		&u.ID, &u.Username, &u.Password, &u.Nickname, &u.DeptID, &u.Email, &u.Mobile,
		&u.Sex, &u.Avatar, &u.Status, &u.TenantID, &u.FeishuOpen,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &u, err
}

func (r *SQLiteSystemRepo) GetSimpleUsers(ctx context.Context, tenantID int64) ([]system.User, error) {
	query := `SELECT id, username, nickname, COALESCE(dept_id,0), COALESCE(mobile,'')
              FROM system_users
              WHERE tenant_id = ? AND deleted = 0 AND status = 0
              ORDER BY id ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, tenantID)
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

func (r *SQLiteSystemRepo) GetUserPage(ctx context.Context, tenantID int64, pageNo, pageSize int, username, mobile string, status *int, deptID int64) ([]system.UserVO, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `u.tenant_id = ? AND u.deleted = 0`
	args := []interface{}{tenantID}

	if username != "" {
		baseWhere += " AND u.username LIKE ?"
		args = append(args, "%"+username+"%")
	}
	if mobile != "" {
		baseWhere += " AND u.mobile LIKE ?"
		args = append(args, "%"+mobile+"%")
	}
	if status != nil {
		baseWhere += " AND u.status = ?"
		args = append(args, *status)
	}
	if deptID > 0 {
		baseWhere += " AND u.dept_id = ?"
		args = append(args, deptID)
	}

	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_users u WHERE %s`, baseWhere)
	var total int64
	if err := r.store.ReadDB.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT u.id, u.username, u.nickname, COALESCE(u.dept_id,0), COALESCE(d.name,''),
		       COALESCE(u.post_ids,''), COALESCE(u.email,''), COALESCE(u.mobile,''),
		       COALESCE(u.sex,0), COALESCE(u.avatar,''), u.status, COALESCE(u.remark,''),
		       COALESCE(u.login_ip,''), u.login_date, u.create_time
		FROM system_users u
		LEFT JOIN system_dept d ON u.dept_id = d.id AND d.deleted = 0
		WHERE %s
		ORDER BY u.id DESC
		LIMIT ? OFFSET ?`, baseWhere)

	args = append(args, pageSize, offset)
	rows, err := r.store.ReadDB.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.UserVO
	for rows.Next() {
		var u system.UserVO
		var postIDsStr string
		var loginDate db.NullLocalTime
		var createTime db.LocalTime
		if err := rows.Scan(
			&u.ID, &u.Username, &u.Nickname, &u.DeptID, &u.DeptName,
			&postIDsStr, &u.Email, &u.Mobile,
			&u.Sex, &u.Avatar, &u.Status, &u.Remark,
			&u.LoginIP, &loginDate, &createTime,
		); err != nil {
			return nil, 0, err
		}
		if loginDate.Valid {
			t := loginDate.Time
			u.LoginDate = &t
		}
		u.CreateTime = createTime.Time
		u.PostIDs = parseCommaInt64s(postIDsStr)
		list = append(list, u)
	}

	return list, total, nil
}

func (r *SQLiteSystemRepo) GetUserDetail(ctx context.Context, tenantID, userID int64) (*system.UserVO, []int64, []int64, error) {
	query := `SELECT u.id, u.username, u.nickname, COALESCE(u.dept_id,0), COALESCE(d.name,''),
                     COALESCE(u.post_ids,''), COALESCE(u.email,''), COALESCE(u.mobile,''),
                     COALESCE(u.sex,0), COALESCE(u.avatar,''), u.status, COALESCE(u.remark,''),
                     COALESCE(u.login_ip,''), u.login_date, u.create_time
              FROM system_users u
              LEFT JOIN system_dept d ON u.dept_id = d.id AND d.deleted = 0
              WHERE u.tenant_id = ? AND u.id = ? AND u.deleted = 0`
	var u system.UserVO
	var postIDsStr string
	var loginDate db.NullLocalTime
	var createTime db.LocalTime
	err := r.store.ReadDB.QueryRowContext(ctx, query, tenantID, userID).Scan(
		&u.ID, &u.Username, &u.Nickname, &u.DeptID, &u.DeptName,
		&postIDsStr, &u.Email, &u.Mobile,
		&u.Sex, &u.Avatar, &u.Status, &u.Remark,
		&u.LoginIP, &loginDate, &createTime,
	)
	if err != nil {
		return nil, nil, nil, err
	}
	if loginDate.Valid {
		t := loginDate.Time
		u.LoginDate = &t
	}
	u.CreateTime = createTime.Time
	postIDs := parseCommaInt64s(postIDsStr)
	u.PostIDs = postIDs

	roleIDs, _ := r.GetUserRoleIDs(ctx, tenantID, userID)
	return &u, roleIDs, postIDs, nil
}

func (r *SQLiteSystemRepo) CreateUser(ctx context.Context, tenantID int64, u *system.UserVO, passwordBcrypt string, roleIDs []int64) (int64, error) {
	postIDsStr := joinInt64s(u.PostIDs)
	query := `INSERT INTO system_users (
		tenant_id, username, password, nickname, dept_id, post_ids, email, mobile, sex, avatar, status, remark, create_time, update_time, deleted
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, datetime('now', '+8 hours'), datetime('now', '+8 hours'), 0) RETURNING id`

	newID, err := r.store.WriteQueryRowInt64(ctx, query,
		tenantID, u.Username, passwordBcrypt, u.Nickname, u.DeptID, postIDsStr,
		u.Email, u.Mobile, u.Sex, u.Avatar, u.Status, u.Remark,
	)
	if err != nil {
		return 0, err
	}

	if len(roleIDs) > 0 {
		if err := r.AssignUserRoles(ctx, tenantID, newID, roleIDs); err != nil {
			return newID, err
		}
	}
	return newID, nil
}

func (r *SQLiteSystemRepo) UpdateUser(ctx context.Context, tenantID int64, u *system.UserVO, roleIDs []int64) error {
	postIDsStr := joinInt64s(u.PostIDs)
	query := `UPDATE system_users SET
		nickname = ?, dept_id = ?, post_ids = ?, email = ?, mobile = ?,
		sex = ?, remark = ?, status = ?, update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query,
		u.Nickname, u.DeptID, postIDsStr, u.Email, u.Mobile,
		u.Sex, u.Remark, u.Status, tenantID, u.ID,
	)
	if err != nil {
		return err
	}
	if roleIDs != nil {
		if err := r.AssignUserRoles(ctx, tenantID, u.ID, roleIDs); err != nil {
			return err
		}
	}
	return nil
}

func (r *SQLiteSystemRepo) UpdateUserProfile(ctx context.Context, tenantID, userID int64, nickname, email, mobile, avatar *string, sex *int) error {
	var sets []string
	var args []interface{}
	if nickname != nil {
		sets = append(sets, "nickname = ?")
		args = append(args, strings.TrimSpace(*nickname))
	}
	if email != nil {
		sets = append(sets, "email = ?")
		args = append(args, strings.TrimSpace(*email))
	}
	if mobile != nil {
		sets = append(sets, "mobile = ?")
		args = append(args, strings.TrimSpace(*mobile))
	}
	if avatar != nil {
		sets = append(sets, "avatar = ?")
		args = append(args, strings.TrimSpace(*avatar))
	}
	if sex != nil {
		sets = append(sets, "sex = ?")
		args = append(args, *sex)
	}
	if len(sets) == 0 {
		return nil
	}
	sets = append(sets, "update_time = datetime('now', '+8 hours')")
	args = append(args, tenantID, userID)
	query := `UPDATE system_users SET ` + strings.Join(sets, ", ") + ` WHERE tenant_id = ? AND id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query, args...)
	return err
}

func (r *SQLiteSystemRepo) DeleteUser(ctx context.Context, tenantID, userID int64) error {
	query := `UPDATE system_users SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE tenant_id = ? AND id = ?`
	_, err := r.store.ExecWrite(ctx, query, tenantID, userID)
	return err
}

func (r *SQLiteSystemRepo) UpdateUserPassword(ctx context.Context, tenantID, userID int64, bcryptPwd string) error {
	query := `UPDATE system_users SET password = ?, update_time = datetime('now', '+8 hours') WHERE tenant_id = ? AND id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query, bcryptPwd, tenantID, userID)
	return err
}

func (r *SQLiteSystemRepo) UpdateUserStatus(ctx context.Context, tenantID, userID int64, status int) error {
	query := `UPDATE system_users SET status = ?, update_time = datetime('now', '+8 hours') WHERE tenant_id = ? AND id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query, status, tenantID, userID)
	return err
}

func (r *SQLiteSystemRepo) GetUserRoleIDs(ctx context.Context, tenantID, userID int64) ([]int64, error) {
	query := `SELECT DISTINCT role_id FROM system_user_role WHERE user_id = ? AND tenant_id = ? AND deleted = 0 ORDER BY role_id ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, userID, tenantID)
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

func (r *SQLiteSystemRepo) AssignUserRoles(ctx context.Context, tenantID, userID int64, roleIDs []int64) error {
	uniqueIDs := make([]int64, 0, len(roleIDs))
	seen := make(map[int64]struct{}, len(roleIDs))
	for _, rid := range roleIDs {
		if rid <= 0 {
			continue
		}
		if _, ok := seen[rid]; ok {
			continue
		}
		seen[rid] = struct{}{}
		uniqueIDs = append(uniqueIDs, rid)
	}

	return r.store.WithWriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM system_user_role WHERE user_id = ? AND tenant_id = ?`, userID, tenantID); err != nil {
			return err
		}
		for _, rid := range uniqueIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO system_user_role (user_id, role_id, tenant_id, create_time, update_time, deleted) VALUES (?, ?, ?, datetime('now', '+8 hours'), datetime('now', '+8 hours'), 0)`, userID, rid, tenantID); err != nil {
				return err
			}
		}
		return nil
	})
}

// ----------------------------------------------------
// 2. 角色管理 (Role)
// ----------------------------------------------------

func (r *SQLiteSystemRepo) GetRolesByUserID(ctx context.Context, tenantID, userID int64) ([]system.Role, error) {
	query := `SELECT DISTINCT r.id, r.name, r.code, r.status, r.tenant_id
              FROM system_role r
              INNER JOIN system_user_role ur ON r.id = ur.role_id AND r.tenant_id = ur.tenant_id
              WHERE ur.user_id = ? AND r.tenant_id = ? AND r.deleted = 0 AND ur.deleted = 0 AND r.status = 0
              ORDER BY r.sort ASC, r.id ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, userID, tenantID)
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

func (r *SQLiteSystemRepo) GetRolePage(ctx context.Context, tenantID int64, pageNo, pageSize int, name, code string, status *int) ([]system.Role, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `tenant_id = ? AND deleted = 0`
	args := []interface{}{tenantID}

	if name != "" {
		baseWhere += " AND name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if code != "" {
		baseWhere += " AND code LIKE ?"
		args = append(args, "%"+code+"%")
	}
	if status != nil {
		baseWhere += " AND status = ?"
		args = append(args, *status)
	}

	var total int64
	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_role WHERE %s`, baseWhere)
	if err := r.store.ReadDB.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT id, name, code, sort, data_scope, COALESCE(data_scope_dept_ids,''), status, type, COALESCE(remark,''), tenant_id, create_time
		FROM system_role
		WHERE %s
		ORDER BY sort ASC, id ASC
		LIMIT ? OFFSET ?`, baseWhere)

	args = append(args, pageSize, offset)
	rows, err := r.store.ReadDB.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.Role
	for rows.Next() {
		var role system.Role
		var deptIDsStr string
		var createTime db.LocalTime
		if err := rows.Scan(
			&role.ID, &role.Name, &role.Code, &role.Sort, &role.DataScope, &deptIDsStr,
			&role.Status, &role.Type, &role.Remark, &role.TenantID, &createTime,
		); err != nil {
			return nil, 0, err
		}
		role.CreateTime = createTime.Time
		role.DataScopeDeptIDs = parseCommaInt64s(deptIDsStr)
		list = append(list, role)
	}

	return list, total, nil
}

func (r *SQLiteSystemRepo) GetSimpleRoles(ctx context.Context, tenantID int64) ([]system.Role, error) {
	query := `SELECT id, name, code, sort, status, type, tenant_id FROM system_role WHERE tenant_id = ? AND deleted = 0 AND status = 0 ORDER BY sort ASC, id ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, tenantID)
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

func (r *SQLiteSystemRepo) GetRole(ctx context.Context, tenantID, id int64) (*system.Role, error) {
	query := `SELECT id, name, code, sort, data_scope, COALESCE(data_scope_dept_ids,''), status, type, COALESCE(remark,''), tenant_id, create_time
              FROM system_role WHERE tenant_id = ? AND id = ? AND deleted = 0`
	var role system.Role
	var deptIDsStr string
	var createTime db.LocalTime
	err := r.store.ReadDB.QueryRowContext(ctx, query, tenantID, id).Scan(
		&role.ID, &role.Name, &role.Code, &role.Sort, &role.DataScope, &deptIDsStr,
		&role.Status, &role.Type, &role.Remark, &role.TenantID, &createTime,
	)
	if err != nil {
		return nil, err
	}
	role.CreateTime = createTime.Time
	role.DataScopeDeptIDs = parseCommaInt64s(deptIDsStr)
	return &role, nil
}

func (r *SQLiteSystemRepo) CreateRole(ctx context.Context, tenantID int64, role *system.Role) (int64, error) {
	query := `INSERT INTO system_role (
		tenant_id, name, code, sort, data_scope, data_scope_dept_ids, status, type, remark, create_time, update_time, deleted
	) VALUES (?, ?, ?, ?, 1, '', ?, 0, ?, datetime('now', '+8 hours'), datetime('now', '+8 hours'), 0) RETURNING id`
	return r.store.WriteQueryRowInt64(ctx, query, tenantID, role.Name, role.Code, role.Sort, role.Status, role.Remark)
}

func (r *SQLiteSystemRepo) UpdateRole(ctx context.Context, tenantID int64, role *system.Role) error {
	query := `UPDATE system_role SET name = ?, code = ?, sort = ?, status = ?, remark = ?, update_time = datetime('now', '+8 hours')
              WHERE tenant_id = ? AND id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query, role.Name, role.Code, role.Sort, role.Status, role.Remark, tenantID, role.ID)
	return err
}

func (r *SQLiteSystemRepo) DeleteRole(ctx context.Context, tenantID, id int64) error {
	query := `UPDATE system_role SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE tenant_id = ? AND id = ?`
	_, err := r.store.ExecWrite(ctx, query, tenantID, id)
	return err
}

func (r *SQLiteSystemRepo) UpdateRoleStatus(ctx context.Context, tenantID, id int64, status int) error {
	query := `UPDATE system_role SET status = ?, update_time = datetime('now', '+8 hours') WHERE tenant_id = ? AND id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query, status, tenantID, id)
	return err
}

func (r *SQLiteSystemRepo) GetRoleMenuIDs(ctx context.Context, tenantID, roleID int64) ([]int64, error) {
	query := `SELECT menu_id FROM system_role_menu WHERE tenant_id = ? AND role_id = ? AND deleted = 0`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, tenantID, roleID)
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

func (r *SQLiteSystemRepo) AssignRoleMenus(ctx context.Context, tenantID, roleID int64, menuIDs []int64) error {
	return r.store.WithWriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM system_role_menu WHERE tenant_id = ? AND role_id = ?`, tenantID, roleID); err != nil {
			return err
		}
		for _, mid := range menuIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO system_role_menu (role_id, menu_id, tenant_id, create_time, update_time, deleted) VALUES (?, ?, ?, datetime('now', '+8 hours'), datetime('now', '+8 hours'), 0)`, roleID, mid, tenantID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *SQLiteSystemRepo) AssignRoleDataScope(ctx context.Context, tenantID, roleID int64, dataScope int, deptIDs []int64) error {
	deptIDsStr := joinInt64s(deptIDs)
	query := `UPDATE system_role SET data_scope = ?, data_scope_dept_ids = ?, update_time = datetime('now', '+8 hours') WHERE tenant_id = ? AND id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query, dataScope, deptIDsStr, tenantID, roleID)
	return err
}

// ----------------------------------------------------
// 3. 菜单管理 (Menu)
// ----------------------------------------------------

func (r *SQLiteSystemRepo) GetMenusByRoleIDs(ctx context.Context, roleIDs []int64, isSuperAdmin bool) ([]system.Menu, error) {
	var query string
	var args []interface{}

	if isSuperAdmin {
		query = `SELECT id, name, COALESCE(permission,''), type, sort, parent_id, COALESCE(path,''),
                        COALESCE(icon,'#'), COALESCE(component,''), COALESCE(component_name,''),
                        status, visible, keep_alive, always_show, create_time
                 FROM system_menu
                 WHERE deleted = 0 AND status = 0
                 ORDER BY sort ASC, id ASC`
	} else {
		if len(roleIDs) == 0 {
			return []system.Menu{}, nil
		}
		placeholders := make([]string, len(roleIDs))
		for i, id := range roleIDs {
			placeholders[i] = "?"
			args = append(args, id)
		}
		query = fmt.Sprintf(`SELECT DISTINCT m.id, m.name, COALESCE(m.permission,''), m.type, m.sort, m.parent_id, COALESCE(m.path,''),
                                            COALESCE(m.icon,'#'), COALESCE(m.component,''), COALESCE(m.component_name,''),
                                            m.status, m.visible, m.keep_alive, m.always_show, m.create_time
                             FROM system_menu m
                             INNER JOIN system_role_menu rm ON m.id = rm.menu_id
                             WHERE m.deleted = 0 AND m.status = 0 AND rm.deleted = 0
                               AND rm.role_id IN (%s)
                             ORDER BY m.sort ASC, m.id ASC`, strings.Join(placeholders, ","))
	}

	rows, err := r.store.ReadDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var menus []system.Menu
	for rows.Next() {
		var m system.Menu
		var visibleInt, keepAliveInt, alwaysShowInt int
		var createTime db.LocalTime
		if err := rows.Scan(
			&m.ID, &m.Name, &m.Permission, &m.Type, &m.Sort, &m.ParentID, &m.Path,
			&m.Icon, &m.Component, &m.ComponentName, &m.Status, &visibleInt, &keepAliveInt, &alwaysShowInt, &createTime,
		); err != nil {
			return nil, err
		}
		m.Visible = visibleInt != 0
		m.KeepAlive = keepAliveInt != 0
		m.AlwaysShow = alwaysShowInt != 0
		m.CreateTime = createTime.Time
		menus = append(menus, m)
	}
	return menus, nil
}

func (r *SQLiteSystemRepo) GetMenuList(ctx context.Context, name string, status *int) ([]system.Menu, error) {
	baseWhere := `deleted = 0`
	var args []interface{}

	if name != "" {
		baseWhere += " AND name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if status != nil {
		baseWhere += " AND status = ?"
		args = append(args, *status)
	}

	query := fmt.Sprintf(`SELECT id, name, COALESCE(permission,''), type, sort, parent_id, COALESCE(path,''),
                                 COALESCE(icon,'#'), COALESCE(component,''), COALESCE(component_name,''),
                                 status, visible, keep_alive, always_show, create_time
                          FROM system_menu WHERE %s ORDER BY sort ASC, id ASC`, baseWhere)
	rows, err := r.store.ReadDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.Menu
	for rows.Next() {
		var m system.Menu
		var visibleInt, keepAliveInt, alwaysShowInt int
		var createTime db.LocalTime
		if err := rows.Scan(
			&m.ID, &m.Name, &m.Permission, &m.Type, &m.Sort, &m.ParentID, &m.Path,
			&m.Icon, &m.Component, &m.ComponentName, &m.Status, &visibleInt, &keepAliveInt, &alwaysShowInt, &createTime,
		); err != nil {
			return nil, err
		}
		m.Visible = visibleInt != 0
		m.KeepAlive = keepAliveInt != 0
		m.AlwaysShow = alwaysShowInt != 0
		m.CreateTime = createTime.Time
		list = append(list, m)
	}
	return list, nil
}

func (r *SQLiteSystemRepo) GetMenu(ctx context.Context, id int64) (*system.Menu, error) {
	query := `SELECT id, name, COALESCE(permission,''), type, sort, parent_id, COALESCE(path,''),
                     COALESCE(icon,'#'), COALESCE(component,''), COALESCE(component_name,''),
                     status, visible, keep_alive, always_show, create_time
              FROM system_menu WHERE id = ? AND deleted = 0`
	var m system.Menu
	var visibleInt, keepAliveInt, alwaysShowInt int
	var createTime db.LocalTime
	err := r.store.ReadDB.QueryRowContext(ctx, query, id).Scan(
		&m.ID, &m.Name, &m.Permission, &m.Type, &m.Sort, &m.ParentID, &m.Path,
		&m.Icon, &m.Component, &m.ComponentName, &m.Status, &visibleInt, &keepAliveInt, &alwaysShowInt, &createTime,
	)
	if err != nil {
		return nil, err
	}
	m.Visible = visibleInt != 0
	m.KeepAlive = keepAliveInt != 0
	m.AlwaysShow = alwaysShowInt != 0
	m.CreateTime = createTime.Time
	return &m, nil
}

func (r *SQLiteSystemRepo) CreateMenu(ctx context.Context, m *system.Menu) (int64, error) {
	query := `INSERT INTO system_menu (
		name, permission, type, sort, parent_id, path, icon, component, component_name, status, visible, keep_alive, always_show, create_time, update_time, deleted
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, datetime('now', '+8 hours'), datetime('now', '+8 hours'), 0) RETURNING id`
	return r.store.WriteQueryRowInt64(ctx, query,
		m.Name, m.Permission, m.Type, m.Sort, m.ParentID, m.Path, m.Icon,
		m.Component, m.ComponentName, m.Status, boolToInt(m.Visible), boolToInt(m.KeepAlive), boolToInt(m.AlwaysShow),
	)
}

func (r *SQLiteSystemRepo) UpdateMenu(ctx context.Context, m *system.Menu) error {
	query := `UPDATE system_menu SET
		name = ?, permission = ?, type = ?, sort = ?, parent_id = ?, path = ?,
		icon = ?, component = ?, component_name = ?, status = ?, visible = ?,
		keep_alive = ?, always_show = ?, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query,
		m.Name, m.Permission, m.Type, m.Sort, m.ParentID, m.Path, m.Icon,
		m.Component, m.ComponentName, m.Status, boolToInt(m.Visible), boolToInt(m.KeepAlive), boolToInt(m.AlwaysShow), m.ID,
	)
	return err
}

func (r *SQLiteSystemRepo) DeleteMenu(ctx context.Context, id int64) error {
	query := `UPDATE system_menu SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE id = ?`
	_, err := r.store.ExecWrite(ctx, query, id)
	return err
}

// ----------------------------------------------------
// 4. 部门管理 (Dept)
// ----------------------------------------------------

func (r *SQLiteSystemRepo) GetAllDepts(ctx context.Context, tenantID int64) ([]system.Dept, error) {
	query := `SELECT id, name, parent_id, status FROM system_dept WHERE tenant_id = ? AND deleted = 0 ORDER BY sort ASC, id ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, tenantID)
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

func (r *SQLiteSystemRepo) GetDeptList(ctx context.Context, tenantID int64, name string, status *int) ([]system.Dept, error) {
	baseWhere := `tenant_id = ? AND deleted = 0`
	args := []interface{}{tenantID}

	if name != "" {
		baseWhere += " AND name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if status != nil {
		baseWhere += " AND status = ?"
		args = append(args, *status)
	}

	query := fmt.Sprintf(`SELECT id, name, parent_id, sort, COALESCE(leader_user_id,0), COALESCE(phone,''), COALESCE(email,''), status, create_time
                          FROM system_dept WHERE %s ORDER BY sort ASC, id ASC`, baseWhere)
	rows, err := r.store.ReadDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.Dept
	for rows.Next() {
		var d system.Dept
		var createTime db.LocalTime
		if err := rows.Scan(&d.ID, &d.Name, &d.ParentID, &d.Sort, &d.LeaderUserID, &d.Phone, &d.Email, &d.Status, &createTime); err != nil {
			return nil, err
		}
		d.CreateTime = createTime.Time
		list = append(list, d)
	}
	return list, nil
}

func (r *SQLiteSystemRepo) GetDept(ctx context.Context, tenantID, id int64) (*system.Dept, error) {
	query := `SELECT id, name, parent_id, sort, COALESCE(leader_user_id,0), COALESCE(phone,''), COALESCE(email,''), status, create_time
              FROM system_dept WHERE tenant_id = ? AND id = ? AND deleted = 0`
	var d system.Dept
	var createTime db.LocalTime
	err := r.store.ReadDB.QueryRowContext(ctx, query, tenantID, id).Scan(
		&d.ID, &d.Name, &d.ParentID, &d.Sort, &d.LeaderUserID, &d.Phone, &d.Email, &d.Status, &createTime,
	)
	if err != nil {
		return nil, err
	}
	d.CreateTime = createTime.Time
	return &d, nil
}

func (r *SQLiteSystemRepo) CreateDept(ctx context.Context, tenantID int64, d *system.Dept) (int64, error) {
	query := `INSERT INTO system_dept (
		tenant_id, name, parent_id, sort, leader_user_id, phone, email, status, create_time, update_time, deleted
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, datetime('now', '+8 hours'), datetime('now', '+8 hours'), 0) RETURNING id`
	return r.store.WriteQueryRowInt64(ctx, query,
		tenantID, d.Name, d.ParentID, d.Sort, d.LeaderUserID, d.Phone, d.Email, d.Status,
	)
}

func (r *SQLiteSystemRepo) UpdateDept(ctx context.Context, tenantID int64, d *system.Dept) error {
	query := `UPDATE system_dept SET
		name = ?, parent_id = ?, sort = ?, leader_user_id = ?, phone = ?, email = ?, status = ?, update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query,
		d.Name, d.ParentID, d.Sort, d.LeaderUserID, d.Phone, d.Email, d.Status, tenantID, d.ID,
	)
	return err
}

func (r *SQLiteSystemRepo) DeleteDept(ctx context.Context, tenantID, id int64) error {
	query := `UPDATE system_dept SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE tenant_id = ? AND id = ?`
	_, err := r.store.ExecWrite(ctx, query, tenantID, id)
	return err
}

// ----------------------------------------------------
// 5. 岗位管理 (Post)
// ----------------------------------------------------

func (r *SQLiteSystemRepo) GetPostPage(ctx context.Context, tenantID int64, pageNo, pageSize int, name, code string, status *int) ([]system.Post, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `tenant_id = ? AND deleted = 0`
	args := []interface{}{tenantID}

	if name != "" {
		baseWhere += " AND name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if code != "" {
		baseWhere += " AND code LIKE ?"
		args = append(args, "%"+code+"%")
	}
	if status != nil {
		baseWhere += " AND status = ?"
		args = append(args, *status)
	}

	var total int64
	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_post WHERE %s`, baseWhere)
	if err := r.store.ReadDB.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT id, name, code, sort, status, COALESCE(remark,''), tenant_id, create_time
		FROM system_post
		WHERE %s
		ORDER BY sort ASC, id ASC
		LIMIT ? OFFSET ?`, baseWhere)

	args = append(args, pageSize, offset)
	rows, err := r.store.ReadDB.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.Post
	for rows.Next() {
		var p system.Post
		var createTime db.LocalTime
		if err := rows.Scan(&p.ID, &p.Name, &p.Code, &p.Sort, &p.Status, &p.Remark, &p.TenantID, &createTime); err != nil {
			return nil, 0, err
		}
		p.CreateTime = createTime.Time
		list = append(list, p)
	}

	return list, total, nil
}

func (r *SQLiteSystemRepo) GetSimplePosts(ctx context.Context, tenantID int64) ([]system.Post, error) {
	query := `SELECT id, name, code, sort, status, COALESCE(remark,''), tenant_id, create_time
              FROM system_post WHERE tenant_id = ? AND deleted = 0 AND status = 0 ORDER BY sort ASC, id ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.Post
	for rows.Next() {
		var p system.Post
		var createTime db.LocalTime
		if err := rows.Scan(&p.ID, &p.Name, &p.Code, &p.Sort, &p.Status, &p.Remark, &p.TenantID, &createTime); err != nil {
			return nil, err
		}
		p.CreateTime = createTime.Time
		list = append(list, p)
	}
	return list, nil
}

func (r *SQLiteSystemRepo) GetPost(ctx context.Context, tenantID, id int64) (*system.Post, error) {
	query := `SELECT id, name, code, sort, status, COALESCE(remark,''), tenant_id, create_time
              FROM system_post WHERE tenant_id = ? AND id = ? AND deleted = 0`
	var p system.Post
	var createTime db.LocalTime
	err := r.store.ReadDB.QueryRowContext(ctx, query, tenantID, id).Scan(
		&p.ID, &p.Name, &p.Code, &p.Sort, &p.Status, &p.Remark, &p.TenantID, &createTime,
	)
	if err != nil {
		return nil, err
	}
	p.CreateTime = createTime.Time
	return &p, nil
}

func (r *SQLiteSystemRepo) CreatePost(ctx context.Context, tenantID int64, p *system.Post) (int64, error) {
	query := `INSERT INTO system_post (
		tenant_id, name, code, sort, status, remark, create_time, update_time, deleted
	) VALUES (?, ?, ?, ?, ?, ?, datetime('now', '+8 hours'), datetime('now', '+8 hours'), 0) RETURNING id`
	return r.store.WriteQueryRowInt64(ctx, query, tenantID, p.Name, p.Code, p.Sort, p.Status, p.Remark)
}

func (r *SQLiteSystemRepo) UpdatePost(ctx context.Context, tenantID int64, p *system.Post) error {
	query := `UPDATE system_post SET name = ?, code = ?, sort = ?, status = ?, remark = ?, update_time = datetime('now', '+8 hours')
              WHERE tenant_id = ? AND id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query, p.Name, p.Code, p.Sort, p.Status, p.Remark, tenantID, p.ID)
	return err
}

func (r *SQLiteSystemRepo) DeletePost(ctx context.Context, tenantID, id int64) error {
	query := `UPDATE system_post SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE tenant_id = ? AND id = ?`
	_, err := r.store.ExecWrite(ctx, query, tenantID, id)
	return err
}

// ----------------------------------------------------
// 6. 字典管理 (Dict Type & Data)
// ----------------------------------------------------

func (r *SQLiteSystemRepo) GetAllDictData(ctx context.Context) ([]system.DictData, error) {
	query := `SELECT id, sort, label, value, dict_type, status, COALESCE(color_type,''), COALESCE(css_class,'')
              FROM system_dict_data
              WHERE deleted = 0 AND status = 0
              ORDER BY dict_type ASC, sort ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query)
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

func (r *SQLiteSystemRepo) GetDictTypePage(ctx context.Context, pageNo, pageSize int, name, typeStr string, status *int) ([]system.DictType, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `deleted = 0`
	var args []interface{}

	if name != "" {
		baseWhere += " AND name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if typeStr != "" {
		baseWhere += " AND type LIKE ?"
		args = append(args, "%"+typeStr+"%")
	}
	if status != nil {
		baseWhere += " AND status = ?"
		args = append(args, *status)
	}

	var total int64
	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_dict_type WHERE %s`, baseWhere)
	if err := r.store.ReadDB.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT id, name, type, status, COALESCE(remark,''), create_time
		FROM system_dict_type
		WHERE %s
		ORDER BY id DESC
		LIMIT ? OFFSET ?`, baseWhere)

	args = append(args, pageSize, offset)
	rows, err := r.store.ReadDB.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.DictType
	for rows.Next() {
		var dt system.DictType
		var createTime db.LocalTime
		if err := rows.Scan(&dt.ID, &dt.Name, &dt.Type, &dt.Status, &dt.Remark, &createTime); err != nil {
			return nil, 0, err
		}
		dt.CreateTime = createTime.Time
		list = append(list, dt)
	}

	return list, total, nil
}

func (r *SQLiteSystemRepo) GetSimpleDictTypes(ctx context.Context) ([]system.DictType, error) {
	query := `SELECT id, name, type, status, COALESCE(remark,''), create_time
              FROM system_dict_type WHERE deleted = 0 AND status = 0 ORDER BY id ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.DictType
	for rows.Next() {
		var dt system.DictType
		var createTime db.LocalTime
		if err := rows.Scan(&dt.ID, &dt.Name, &dt.Type, &dt.Status, &dt.Remark, &createTime); err != nil {
			return nil, err
		}
		dt.CreateTime = createTime.Time
		list = append(list, dt)
	}
	return list, nil
}

func (r *SQLiteSystemRepo) GetDictType(ctx context.Context, id int64) (*system.DictType, error) {
	query := `SELECT id, name, type, status, COALESCE(remark,''), create_time FROM system_dict_type WHERE id = ? AND deleted = 0`
	var dt system.DictType
	var createTime db.LocalTime
	err := r.store.ReadDB.QueryRowContext(ctx, query, id).Scan(&dt.ID, &dt.Name, &dt.Type, &dt.Status, &dt.Remark, &createTime)
	if err != nil {
		return nil, err
	}
	dt.CreateTime = createTime.Time
	return &dt, nil
}

func (r *SQLiteSystemRepo) CreateDictType(ctx context.Context, dt *system.DictType) (int64, error) {
	query := `INSERT INTO system_dict_type (name, type, status, remark, create_time, update_time, deleted) VALUES (?, ?, ?, ?, datetime('now', '+8 hours'), datetime('now', '+8 hours'), 0) RETURNING id`
	return r.store.WriteQueryRowInt64(ctx, query, dt.Name, dt.Type, dt.Status, dt.Remark)
}

func (r *SQLiteSystemRepo) UpdateDictType(ctx context.Context, dt *system.DictType) error {
	query := `UPDATE system_dict_type SET name = ?, type = ?, status = ?, remark = ?, update_time = datetime('now', '+8 hours') WHERE id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query, dt.Name, dt.Type, dt.Status, dt.Remark, dt.ID)
	return err
}

func (r *SQLiteSystemRepo) DeleteDictType(ctx context.Context, id int64) error {
	query := `UPDATE system_dict_type SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE id = ?`
	_, err := r.store.ExecWrite(ctx, query, id)
	return err
}

func (r *SQLiteSystemRepo) GetDictDataPage(ctx context.Context, pageNo, pageSize int, label, dictType string, status *int) ([]system.DictData, int64, error) {
	if pageNo < 1 {
		pageNo = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	baseWhere := `deleted = 0`
	var args []interface{}

	if label != "" {
		baseWhere += " AND label LIKE ?"
		args = append(args, "%"+label+"%")
	}
	if dictType != "" {
		baseWhere += " AND dict_type = ?"
		args = append(args, dictType)
	}
	if status != nil {
		baseWhere += " AND status = ?"
		args = append(args, *status)
	}

	var total int64
	countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM system_dict_data WHERE %s`, baseWhere)
	if err := r.store.ReadDB.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	dataQuery := fmt.Sprintf(`
		SELECT id, sort, label, value, dict_type, status, COALESCE(color_type,''), COALESCE(css_class,''), COALESCE(remark,''), create_time
		FROM system_dict_data
		WHERE %s
		ORDER BY sort ASC, id ASC
		LIMIT ? OFFSET ?`, baseWhere)

	args = append(args, pageSize, offset)
	rows, err := r.store.ReadDB.QueryContext(ctx, dataQuery, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var list []system.DictData
	for rows.Next() {
		var dd system.DictData
		var createTime db.LocalTime
		if err := rows.Scan(
			&dd.ID, &dd.Sort, &dd.Label, &dd.Value, &dd.DictType, &dd.Status,
			&dd.ColorType, &dd.CssClass, &dd.Remark, &createTime,
		); err != nil {
			return nil, 0, err
		}
		dd.CreateTime = createTime.Time
		list = append(list, dd)
	}

	return list, total, nil
}

func (r *SQLiteSystemRepo) GetDictDataByType(ctx context.Context, dictType string) ([]system.DictData, error) {
	query := `SELECT id, sort, label, value, dict_type, status, COALESCE(color_type,''), COALESCE(css_class,''), COALESCE(remark,''), create_time
              FROM system_dict_data WHERE dict_type = ? AND deleted = 0 AND status = 0 ORDER BY sort ASC, id ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, dictType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []system.DictData
	for rows.Next() {
		var dd system.DictData
		var createTime db.LocalTime
		if err := rows.Scan(
			&dd.ID, &dd.Sort, &dd.Label, &dd.Value, &dd.DictType, &dd.Status,
			&dd.ColorType, &dd.CssClass, &dd.Remark, &createTime,
		); err != nil {
			return nil, err
		}
		dd.CreateTime = createTime.Time
		list = append(list, dd)
	}
	return list, nil
}

func (r *SQLiteSystemRepo) GetDictData(ctx context.Context, id int64) (*system.DictData, error) {
	query := `SELECT id, sort, label, value, dict_type, status, COALESCE(color_type,''), COALESCE(css_class,''), COALESCE(remark,''), create_time
              FROM system_dict_data WHERE id = ? AND deleted = 0`
	var dd system.DictData
	var createTime db.LocalTime
	err := r.store.ReadDB.QueryRowContext(ctx, query, id).Scan(
		&dd.ID, &dd.Sort, &dd.Label, &dd.Value, &dd.DictType, &dd.Status,
		&dd.ColorType, &dd.CssClass, &dd.Remark, &createTime,
	)
	if err != nil {
		return nil, err
	}
	dd.CreateTime = createTime.Time
	return &dd, nil
}

func (r *SQLiteSystemRepo) CreateDictData(ctx context.Context, dd *system.DictData) (int64, error) {
	query := `INSERT INTO system_dict_data (
		sort, label, value, dict_type, status, color_type, css_class, remark, create_time, update_time, deleted
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, datetime('now', '+8 hours'), datetime('now', '+8 hours'), 0) RETURNING id`
	return r.store.WriteQueryRowInt64(ctx, query,
		dd.Sort, dd.Label, dd.Value, dd.DictType, dd.Status, dd.ColorType, dd.CssClass, dd.Remark,
	)
}

func (r *SQLiteSystemRepo) UpdateDictData(ctx context.Context, dd *system.DictData) error {
	query := `UPDATE system_dict_data SET
		sort = ?, label = ?, value = ?, dict_type = ?, status = ?,
		color_type = ?, css_class = ?, remark = ?, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND deleted = 0`
	_, err := r.store.ExecWrite(ctx, query,
		dd.Sort, dd.Label, dd.Value, dd.DictType, dd.Status,
		dd.ColorType, dd.CssClass, dd.Remark, dd.ID,
	)
	return err
}

func (r *SQLiteSystemRepo) DeleteDictData(ctx context.Context, id int64) error {
	query := `UPDATE system_dict_data SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE id = ?`
	_, err := r.store.ExecWrite(ctx, query, id)
	return err
}

// ----------------------------------------------------
// 辅助函数
// ----------------------------------------------------

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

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
