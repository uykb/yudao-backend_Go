package http

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/repositories"
	"yw-attendance-engine/internal/domain/system"
)

// SystemHandler 系统鉴权、菜单树、字典、用户、角色、部门、岗位等接口处理器
type SystemHandler struct {
	sysRepo *repositories.SQLiteSystemRepo
	cache   *db.HotCache
}

func NewSystemHandler(sysRepo *repositories.SQLiteSystemRepo, cache *db.HotCache) *SystemHandler {
	return &SystemHandler{sysRepo: sysRepo, cache: cache}
}

func (h *SystemHandler) RegisterRoutes(r *gin.Engine) {
	sys := r.Group("/admin-api/system")
	{
		// 1. 鉴权
		auth := sys.Group("/auth")
		{
			auth.POST("/login", h.Login)
			auth.POST("/logout", h.Logout)
			auth.POST("/refresh-token", h.RefreshToken)
			auth.GET("/get-permission-info", h.GetPermissionInfo)
		}

		// 2. 验证码放行
		captcha := sys.Group("/captcha")
		{
			captcha.POST("/get", h.CaptchaGet)
			captcha.POST("/check", h.CaptchaCheck)
		}

		// 3. 租户管理
		tenant := sys.Group("/tenant")
		{
			tenant.GET("/get-id-by-name", func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"code": 0, "data": 1, "msg": "success"})
			})
			tenant.GET("/get-by-website", func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"id": 1, "name": "耀威包装"}, "msg": "success"})
			})
			tenant.GET("/simple-list", func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"code": 0, "data": []gin.H{{"id": 1, "name": "耀威包装"}}, "msg": "success"})
			})
			tenant.GET("/page", func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"list": []gin.H{{"id": 1, "name": "耀威包装", "status": 0, "createTime": "2024-01-01 00:00:00"}}, "total": 1}, "msg": "success"})
			})
			tenant.GET("/get", func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"id": 1, "name": "耀威包装", "status": 0}, "msg": "success"})
			})
		}
		sys.GET("/tenant-package/page", h.emptyPage)
		sys.GET("/tenant-package/simple-list", h.emptyList)

		// 4. 用户管理
		user := sys.Group("/user")
		{
			user.GET("/page", h.UserPage)
			user.GET("/list", h.UserList)
			user.GET("/get", h.UserGet)
			user.GET("/simple-list", h.UserSimpleList)
			user.GET("/get-simple", h.UserGetSimple)
			user.GET("/list-by-nickname", h.UserListByNickname)
			user.POST("/create", h.UserCreate)
			user.PUT("/update", h.UserUpdate)
			user.DELETE("/delete", h.UserDelete)
			user.PUT("/update-password", h.UserUpdatePassword)
			user.PUT("/update-status", h.UserUpdateStatus)
			user.GET("/export-excel", h.UserExportExcel)
			user.GET("/profile/get", h.UserProfileGet)
		}

		// 5. 权限分配 (角色菜单、用户角色)
		perm := sys.Group("/permission")
		{
			perm.GET("/list-user-roles", h.PermissionListUserRoles)
			perm.POST("/assign-user-role", h.PermissionAssignUserRole)
			perm.GET("/list-role-menus", h.PermissionListRoleMenus)
			perm.POST("/assign-role-menu", h.PermissionAssignRoleMenu)
			perm.POST("/assign-role-data-scope", h.PermissionAssignRoleDataScope)
		}

		// 6. 角色管理
		role := sys.Group("/role")
		{
			role.GET("/page", h.RolePage)
			role.GET("/simple-list", h.RoleSimpleList)
			role.GET("/get", h.RoleGet)
			role.POST("/create", h.RoleCreate)
			role.PUT("/update", h.RoleUpdate)
			role.DELETE("/delete", h.RoleDelete)
			role.PUT("/update-status", h.RoleUpdateStatus)
			role.GET("/export-excel", h.emptyExport)
		}

		// 7. 菜单管理
		menu := sys.Group("/menu")
		{
			menu.GET("/list", h.MenuList)
			menu.GET("/simple-list", h.MenuSimpleList)
			menu.GET("/get", h.MenuGet)
			menu.POST("/create", h.MenuCreate)
			menu.PUT("/update", h.MenuUpdate)
			menu.DELETE("/delete", h.MenuDelete)
		}

		// 8. 部门管理
		dept := sys.Group("/dept")
		{
			dept.GET("/list", h.DeptList)
			dept.GET("/simple-list", h.DeptSimpleList)
			dept.GET("/get", h.DeptGet)
			dept.POST("/create", h.DeptCreate)
			dept.PUT("/update", h.DeptUpdate)
			dept.DELETE("/delete", h.DeptDelete)
		}

		// 9. 岗位管理
		post := sys.Group("/post")
		{
			post.GET("/page", h.PostPage)
			post.GET("/simple-list", h.PostSimpleList)
			post.GET("/list-all-simple", h.PostSimpleList)
			post.GET("/get", h.PostGet)
			post.POST("/create", h.PostCreate)
			post.PUT("/update", h.PostUpdate)
			post.DELETE("/delete", h.PostDelete)
			post.GET("/export-excel", h.emptyExport)
		}

		// 10. 字典类型与数据
		sys.GET("/dict-type/page", h.DictTypePage)
		sys.GET("/dict-type/simple-list", h.DictTypeSimpleList)
		sys.GET("/dict-type/list-all-simple", h.DictTypeSimpleList)
		sys.GET("/dict-type/get", h.DictTypeGet)
		sys.POST("/dict-type/create", h.DictTypeCreate)
		sys.PUT("/dict-type/update", h.DictTypeUpdate)
		sys.DELETE("/dict-type/delete", h.DictTypeDelete)

		sys.GET("/dict-data/page", h.DictDataPage)
		sys.GET("/dict-data/simple-list", h.DictSimpleList)
		sys.GET("/dict-data/list-all-simple", h.DictSimpleList)
		sys.GET("/dict-data/type", h.DictDataByType)
		sys.GET("/dict-data/get", h.DictDataGet)
		sys.POST("/dict-data/create", h.DictDataCreate)
		sys.PUT("/dict-data/update", h.DictDataUpdate)
		sys.DELETE("/dict-data/delete", h.DictDataDelete)

		// 11. 通知公告与站内信
		sys.GET("/notice/page", h.emptyPage)
		sys.GET("/notice/get", h.emptyDetail)
		sys.POST("/notice/create", h.successTrue)
		sys.PUT("/notice/update", h.successTrue)
		sys.DELETE("/notice/delete", h.successTrue)

		sys.GET("/notify-message/page", h.emptyPage)
		sys.GET("/notify-message/my-page", h.emptyPage)
		sys.GET("/notify-message/get-unread-count", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "data": 0, "msg": "success"})
		})
		sys.PUT("/notify-message/update-read", h.successTrue)
		sys.PUT("/notify-message/update-all-read", h.successTrue)
		sys.GET("/notify-template/page", h.emptyPage)

		// 12. 审计日志与登录日志
		sys.GET("/operate-log/page", h.emptyPage)
		sys.GET("/operate-log/export-excel", h.emptyExport)
		sys.GET("/login-log/page", h.emptyPage)

		// 13. 地区管理
		sys.GET("/area/tree", h.AreaTree)
		sys.GET("/area/get-by-ip", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "data": "广东省广州市", "msg": "success"})
		})

		// 14. 社交登录、OAuth 2.0、短信、邮件
		sys.GET("/oauth2-client/page", h.emptyPage)
		sys.GET("/oauth2-token/page", h.emptyPage)
		sys.GET("/social-client/page", h.emptyPage)
		sys.GET("/social-user/page", h.emptyPage)
		sys.GET("/sms-channel/page", h.emptyPage)
		sys.GET("/sms-channel/simple-list", h.emptyList)
		sys.GET("/sms-template/page", h.emptyPage)
		sys.GET("/sms-log/page", h.emptyPage)
		sys.GET("/mail-account/page", h.emptyPage)
		sys.GET("/mail-account/simple-list", h.emptyList)
		sys.GET("/mail-template/page", h.emptyPage)
		sys.GET("/mail-log/page", h.emptyPage)
	}
}

func (h *SystemHandler) emptyPage(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"list": []gin.H{}, "total": 0}, "msg": "success"})
}

func (h *SystemHandler) emptyList(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": []gin.H{}, "msg": "success"})
}

func (h *SystemHandler) emptyDetail(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{}, "msg": "success"})
}

func (h *SystemHandler) emptyExport(c *gin.Context) {
	c.Header("Content-Disposition", "attachment; filename=export.xlsx")
	c.Header("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	c.String(http.StatusOK, "")
}

func (h *SystemHandler) successTrue(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "success"})
}

func (h *SystemHandler) getTenantID(c *gin.Context) int64 {
	tid := c.GetInt64("tenant_id")
	if tid <= 0 {
		return 1
	}
	return tid
}

func generateRandomToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (h *SystemHandler) extractToken(c *gin.Context) string {
	authHeader := c.GetHeader("Authorization")
	if strings.HasPrefix(authHeader, "Bearer ") {
		return strings.TrimPrefix(authHeader, "Bearer ")
	}
	return authHeader
}

func (h *SystemHandler) getSession(ctx context.Context, token string) *system.SessionToken {
	if token == "" || h.cache == nil {
		return nil
	}
	val, ok := h.cache.Get(ctx, "yw_go_token:"+token)
	if !ok {
		return nil
	}
	var s system.SessionToken
	if err := json.Unmarshal([]byte(val), &s); err != nil {
		return nil
	}
	return &s
}

// ----------------------------------------------------
// 鉴权接口
// ----------------------------------------------------

func (h *SystemHandler) Login(c *gin.Context) {
	tenantID := h.getTenantID(c)

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请求参数格式错误", "data": nil})
		return
	}

	user, err := h.sysRepo.GetUserByUsername(c.Request.Context(), tenantID, req.Username)
	if err != nil || user == nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "账号或密码不正确", "data": nil})
		return
	}

	if user.Status != 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "账号已被禁用", "data": nil})
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(req.Password)); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "账号或密码不正确", "data": nil})
		return
	}

	accessToken := generateRandomToken()
	refreshToken := generateRandomToken()
	expiresAt := time.Now().Add(24 * time.Hour)

	session := system.SessionToken{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		UserID:       user.ID,
		TenantID:     tenantID,
		Username:     user.Username,
		ExpiresTime:  expiresAt.UnixMilli(),
		CreatedAt:    time.Now(),
	}

	if h.cache != nil {
		data, _ := json.Marshal(session)
		_ = h.cache.Set(context.Background(), "yw_go_token:"+accessToken, string(data), 24*time.Hour)
		_ = h.cache.Set(context.Background(), "yw_go_refresh:"+refreshToken, string(data), 7*24*time.Hour)
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"userId":       user.ID,
			"accessToken":  accessToken,
			"refreshToken": refreshToken,
			"expiresTime":  expiresAt.UnixMilli(),
		},
	})
}

func (h *SystemHandler) Logout(c *gin.Context) {
	token := h.extractToken(c)
	if token != "" && h.cache != nil {
		h.cache.Del(context.Background(), "yw_go_token:"+token)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) RefreshToken(c *gin.Context) {
	rt := c.Query("refreshToken")
	if rt == "" || h.cache == nil {
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "刷新令牌无效", "data": nil})
		return
	}
	val, ok := h.cache.Get(c.Request.Context(), "yw_go_refresh:"+rt)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "刷新令牌已过期", "data": nil})
		return
	}
	var old system.SessionToken
	_ = json.Unmarshal([]byte(val), &old)

	newAccess := generateRandomToken()
	expiresAt := time.Now().Add(24 * time.Hour)
	old.AccessToken = newAccess
	old.ExpiresTime = expiresAt.UnixMilli()

	data, _ := json.Marshal(old)
	_ = h.cache.Set(context.Background(), "yw_go_token:"+newAccess, string(data), 24*time.Hour)

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"userId":       old.UserID,
			"accessToken":  newAccess,
			"refreshToken": rt,
			"expiresTime":  expiresAt.UnixMilli(),
		},
	})
}

func (h *SystemHandler) GetPermissionInfo(c *gin.Context) {
	token := h.extractToken(c)
	session := h.getSession(c.Request.Context(), token)
	if session == nil {
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "账号未登录", "data": nil})
		return
	}

	user, err := h.sysRepo.GetUserByID(c.Request.Context(), session.TenantID, session.UserID)
	if err != nil || user == nil {
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "用户不存在", "data": nil})
		return
	}

	roles, _ := h.sysRepo.GetRolesByUserID(c.Request.Context(), session.TenantID, user.ID)
	var roleCodes []string
	var roleIDs []int64
	isSuperAdmin := false
	for _, r := range roles {
		roleCodes = append(roleCodes, r.Code)
		roleIDs = append(roleIDs, r.ID)
		if r.Code == "super_admin" {
			isSuperAdmin = true
		}
	}

	menus, _ := h.sysRepo.GetMenusByRoleIDs(c.Request.Context(), roleIDs, isSuperAdmin)
	menus = filterOutCRMMenus(menus)

	var permissions []string
	var navMenus []system.Menu
	for _, m := range menus {
		if m.Permission != "" {
			permissions = append(permissions, m.Permission)
		}
		if m.Type == 1 || m.Type == 2 {
			navMenus = append(navMenus, m)
		}
	}
	if isSuperAdmin {
		permissions = append(permissions, "*:*:*")
	}

	menuTree := buildMenuTree(navMenus, 0)

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"user": gin.H{
				"id":       user.ID,
				"nickname": user.Nickname,
				"avatar":   user.Avatar,
				"deptId":   user.DeptID,
			},
			"roles":       roleCodes,
			"permissions": permissions,
			"menus":       menuTree,
		},
	})
}

func isCRMMenu(m system.Menu) bool {
	name := strings.ToLower(m.Name)
	path := strings.ToLower(m.Path)
	comp := strings.ToLower(m.Component)
	perm := strings.ToLower(m.Permission)
	return strings.Contains(name, "crm") ||
		strings.Trim(path, "/") == "crm" ||
		strings.HasPrefix(strings.TrimLeft(path, "/"), "crm/") ||
		strings.Contains(comp, "crm/") ||
		strings.HasPrefix(perm, "crm:")
}

// filterOutCRMMenus 过滤掉所有 CRM 系统菜单及其所有子孙菜单
func filterOutCRMMenus(menus []system.Menu) []system.Menu {
	excluded := make(map[int64]bool)
	for _, m := range menus {
		if isCRMMenu(m) {
			excluded[m.ID] = true
		}
	}
	changed := true
	for changed {
		changed = false
		for _, m := range menus {
			if !excluded[m.ID] && m.ParentID != 0 && excluded[m.ParentID] {
				excluded[m.ID] = true
				changed = true
			}
		}
	}
	out := make([]system.Menu, 0, len(menus))
	for _, m := range menus {
		if !excluded[m.ID] {
			out = append(out, m)
		}
	}
	return out
}

func buildMenuTree(menus []system.Menu, parentID int64) []*system.MenuTreeNode {
	var tree []*system.MenuTreeNode
	for _, m := range menus {
		if m.ParentID == parentID {
			node := &system.MenuTreeNode{
				ID:            m.ID,
				ParentID:      m.ParentID,
				Name:          m.Name,
				Path:          m.Path,
				Component:     m.Component,
				ComponentName: m.ComponentName,
				Icon:          m.Icon,
				Visible:       m.Visible,
				KeepAlive:     m.KeepAlive,
				AlwaysShow:    m.AlwaysShow,
			}
			node.Children = buildMenuTree(menus, m.ID)
			tree = append(tree, node)
		}
	}
	return tree
}

func (h *SystemHandler) CaptchaGet(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"repCode": "0000",
		"repData": gin.H{"captchaId": "go-bypass", "projectCode": "yudao"},
		"success": true,
	})
}

func (h *SystemHandler) CaptchaCheck(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"repCode": "0000",
		"repData": gin.H{"result": true},
		"success": true,
	})
}

// ----------------------------------------------------
// 用户管理
// ----------------------------------------------------

func (h *SystemHandler) UserPage(c *gin.Context) {
	tenantID := h.getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	username := c.Query("username")
	mobile := c.Query("mobile")
	deptID, _ := strconv.ParseInt(c.Query("deptId"), 10, 64)

	var statusPtr *int
	if s := c.Query("status"); s != "" {
		if st, err := strconv.Atoi(s); err == nil {
			statusPtr = &st
		}
	}

	list, total, err := h.sysRepo.GetUserPage(c.Request.Context(), tenantID, pageNo, pageSize, username, mobile, statusPtr, deptID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *SystemHandler) UserList(c *gin.Context) {
	h.UserPage(c)
}

func (h *SystemHandler) UserGet(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	user, roleIDs, postIDs, err := h.sysRepo.GetUserDetail(c.Request.Context(), tenantID, id)
	if err != nil || user == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "用户不存在", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"id":         user.ID,
			"username":   user.Username,
			"nickname":   user.Nickname,
			"deptId":     user.DeptID,
			"deptName":   user.DeptName,
			"postIds":    postIDs,
			"roleIds":    roleIDs,
			"email":      user.Email,
			"mobile":     user.Mobile,
			"sex":        user.Sex,
			"avatar":     user.Avatar,
			"status":     user.Status,
			"remark":     user.Remark,
			"loginIp":    user.LoginIP,
			"loginDate":  user.LoginDate,
			"createTime": user.CreateTime,
		},
	})
}

func (h *SystemHandler) UserSimpleList(c *gin.Context) {
	tenantID := h.getTenantID(c)
	list, err := h.sysRepo.GetSimpleUsers(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SystemHandler) UserGetSimple(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	user, err := h.sysRepo.GetUserByID(c.Request.Context(), tenantID, id)
	if err != nil || user == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "用户不存在", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": user})
}

func (h *SystemHandler) UserListByNickname(c *gin.Context) {
	h.UserSimpleList(c)
}

func (h *SystemHandler) UserCreate(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		Username string  `json:"username"`
		Nickname string  `json:"nickname"`
		Password string  `json:"password"`
		DeptID   int64   `json:"deptId"`
		PostIDs  []int64 `json:"postIds"`
		RoleIDs  []int64 `json:"roleIds"`
		Email    string  `json:"email"`
		Mobile   string  `json:"mobile"`
		Sex      int     `json:"sex"`
		Status   int     `json:"status"`
		Remark   string  `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请求参数错误", "data": nil})
		return
	}

	bcryptPwd, _ := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	u := system.UserVO{
		Username: req.Username,
		Nickname: req.Nickname,
		DeptID:   req.DeptID,
		PostIDs:  req.PostIDs,
		Email:    req.Email,
		Mobile:   req.Mobile,
		Sex:      req.Sex,
		Status:   req.Status,
		Remark:   req.Remark,
	}
	newID, err := h.sysRepo.CreateUser(c.Request.Context(), tenantID, &u, string(bcryptPwd), req.RoleIDs)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *SystemHandler) UserUpdate(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		ID      int64   `json:"id"`
		Nickname string  `json:"nickname"`
		DeptID   int64   `json:"deptId"`
		PostIDs  []int64 `json:"postIds"`
		RoleIDs  []int64 `json:"roleIds"`
		Email    string  `json:"email"`
		Mobile   string  `json:"mobile"`
		Sex      int     `json:"sex"`
		Status   int     `json:"status"`
		Remark   string  `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请求参数错误", "data": nil})
		return
	}
	u := system.UserVO{
		ID:       req.ID,
		Nickname: req.Nickname,
		DeptID:   req.DeptID,
		PostIDs:  req.PostIDs,
		Email:    req.Email,
		Mobile:   req.Mobile,
		Sex:      req.Sex,
		Status:   req.Status,
		Remark:   req.Remark,
	}
	if err := h.sysRepo.UpdateUser(c.Request.Context(), tenantID, &u, req.RoleIDs); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) UserDelete(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if err := h.sysRepo.DeleteUser(c.Request.Context(), tenantID, id); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) UserUpdatePassword(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		ID       int64  `json:"id"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	bcryptPwd, _ := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err := h.sysRepo.UpdateUserPassword(c.Request.Context(), tenantID, req.ID, string(bcryptPwd)); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) UserUpdateStatus(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		ID     int64 `json:"id"`
		Status int   `json:"status"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.UpdateUserStatus(c.Request.Context(), tenantID, req.ID, req.Status); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) UserExportExcel(c *gin.Context) {
	h.emptyExport(c)
}

func (h *SystemHandler) UserProfileGet(c *gin.Context) {
	token := h.extractToken(c)
	session := h.getSession(c.Request.Context(), token)
	if session == nil {
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "账号未登录", "data": nil})
		return
	}
	user, roleIDs, postIDs, _ := h.sysRepo.GetUserDetail(c.Request.Context(), session.TenantID, session.UserID)
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"user":    user,
			"roles":   roleIDs,
			"postIds": postIDs,
		},
	})
}

// ----------------------------------------------------
// 权限管理
// ----------------------------------------------------

func (h *SystemHandler) PermissionListUserRoles(c *gin.Context) {
	tenantID := h.getTenantID(c)
	userID, _ := strconv.ParseInt(c.Query("userId"), 10, 64)
	roleIDs, err := h.sysRepo.GetUserRoleIDs(c.Request.Context(), tenantID, userID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": []int64{}, "msg": "success"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": roleIDs, "msg": "success"})
}

func (h *SystemHandler) PermissionAssignUserRole(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		UserID  int64   `json:"userId"`
		RoleIDs []int64 `json:"roleIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.AssignUserRoles(c.Request.Context(), tenantID, req.UserID, req.RoleIDs); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "success"})
}

func (h *SystemHandler) PermissionListRoleMenus(c *gin.Context) {
	roleID, _ := strconv.ParseInt(c.Query("roleId"), 10, 64)
	menuIDs, err := h.sysRepo.GetRoleMenuIDs(c.Request.Context(), roleID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": []int64{}, "msg": "success"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": menuIDs, "msg": "success"})
}

func (h *SystemHandler) PermissionAssignRoleMenu(c *gin.Context) {
	var req struct {
		RoleID  int64   `json:"roleId"`
		MenuIDs []int64 `json:"menuIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.AssignRoleMenus(c.Request.Context(), req.RoleID, req.MenuIDs); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "success"})
}

func (h *SystemHandler) PermissionAssignRoleDataScope(c *gin.Context) {
	var req struct {
		RoleID          int64   `json:"roleId"`
		DataScope       int     `json:"dataScope"`
		DataScopeDeptIDs []int64 `json:"dataScopeDeptIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.AssignRoleDataScope(c.Request.Context(), req.RoleID, req.DataScope, req.DataScopeDeptIDs); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "success"})
}

// ----------------------------------------------------
// 角色管理
// ----------------------------------------------------

func (h *SystemHandler) RolePage(c *gin.Context) {
	tenantID := h.getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	name := c.Query("name")
	code := c.Query("code")

	var statusPtr *int
	if s := c.Query("status"); s != "" {
		if st, err := strconv.Atoi(s); err == nil {
			statusPtr = &st
		}
	}

	list, total, err := h.sysRepo.GetRolePage(c.Request.Context(), tenantID, pageNo, pageSize, name, code, statusPtr)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *SystemHandler) RoleSimpleList(c *gin.Context) {
	tenantID := h.getTenantID(c)
	list, err := h.sysRepo.GetSimpleRoles(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SystemHandler) RoleGet(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	role, err := h.sysRepo.GetRole(c.Request.Context(), tenantID, id)
	if err != nil || role == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "角色不存在", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": role})
}

func (h *SystemHandler) RoleCreate(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req system.Role
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	newID, err := h.sysRepo.CreateRole(c.Request.Context(), tenantID, &req)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *SystemHandler) RoleUpdate(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req system.Role
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.UpdateRole(c.Request.Context(), tenantID, &req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) RoleDelete(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if err := h.sysRepo.DeleteRole(c.Request.Context(), tenantID, id); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) RoleUpdateStatus(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		ID     int64 `json:"id"`
		Status int   `json:"status"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.UpdateRoleStatus(c.Request.Context(), tenantID, req.ID, req.Status); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// ----------------------------------------------------
// 菜单管理
// ----------------------------------------------------

func (h *SystemHandler) MenuList(c *gin.Context) {
	name := c.Query("name")
	var statusPtr *int
	if s := c.Query("status"); s != "" {
		if st, err := strconv.Atoi(s); err == nil {
			statusPtr = &st
		}
	}
	list, err := h.sysRepo.GetMenuList(c.Request.Context(), name, statusPtr)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SystemHandler) MenuSimpleList(c *gin.Context) {
	h.MenuList(c)
}

func (h *SystemHandler) MenuGet(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	m, err := h.sysRepo.GetMenu(c.Request.Context(), id)
	if err != nil || m == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "菜单不存在", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": m})
}

func (h *SystemHandler) MenuCreate(c *gin.Context) {
	var m system.Menu
	if err := c.ShouldBindJSON(&m); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	newID, err := h.sysRepo.CreateMenu(c.Request.Context(), &m)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *SystemHandler) MenuUpdate(c *gin.Context) {
	var m system.Menu
	if err := c.ShouldBindJSON(&m); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.UpdateMenu(c.Request.Context(), &m); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) MenuDelete(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if err := h.sysRepo.DeleteMenu(c.Request.Context(), id); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// ----------------------------------------------------
// 部门管理
// ----------------------------------------------------

func (h *SystemHandler) DeptList(c *gin.Context) {
	tenantID := h.getTenantID(c)
	name := c.Query("name")
	var statusPtr *int
	if s := c.Query("status"); s != "" {
		if st, err := strconv.Atoi(s); err == nil {
			statusPtr = &st
		}
	}
	list, err := h.sysRepo.GetDeptList(c.Request.Context(), tenantID, name, statusPtr)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SystemHandler) DeptSimpleList(c *gin.Context) {
	tenantID := h.getTenantID(c)
	list, err := h.sysRepo.GetAllDepts(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SystemHandler) DeptGet(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	d, err := h.sysRepo.GetDept(c.Request.Context(), tenantID, id)
	if err != nil || d == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "部门不存在", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": d})
}

func (h *SystemHandler) DeptCreate(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var d system.Dept
	if err := c.ShouldBindJSON(&d); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	newID, err := h.sysRepo.CreateDept(c.Request.Context(), tenantID, &d)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *SystemHandler) DeptUpdate(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var d system.Dept
	if err := c.ShouldBindJSON(&d); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.UpdateDept(c.Request.Context(), tenantID, &d); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) DeptDelete(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if err := h.sysRepo.DeleteDept(c.Request.Context(), tenantID, id); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// ----------------------------------------------------
// 岗位管理
// ----------------------------------------------------

func (h *SystemHandler) PostPage(c *gin.Context) {
	tenantID := h.getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	name := c.Query("name")
	code := c.Query("code")

	var statusPtr *int
	if s := c.Query("status"); s != "" {
		if st, err := strconv.Atoi(s); err == nil {
			statusPtr = &st
		}
	}

	list, total, err := h.sysRepo.GetPostPage(c.Request.Context(), tenantID, pageNo, pageSize, name, code, statusPtr)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *SystemHandler) PostSimpleList(c *gin.Context) {
	tenantID := h.getTenantID(c)
	list, err := h.sysRepo.GetSimplePosts(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SystemHandler) PostGet(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	p, err := h.sysRepo.GetPost(c.Request.Context(), tenantID, id)
	if err != nil || p == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "岗位不存在", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": p})
}

func (h *SystemHandler) PostCreate(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var p system.Post
	if err := c.ShouldBindJSON(&p); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	newID, err := h.sysRepo.CreatePost(c.Request.Context(), tenantID, &p)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *SystemHandler) PostUpdate(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var p system.Post
	if err := c.ShouldBindJSON(&p); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.UpdatePost(c.Request.Context(), tenantID, &p); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) PostDelete(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if err := h.sysRepo.DeletePost(c.Request.Context(), tenantID, id); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// ----------------------------------------------------
// 字典类型与数据
// ----------------------------------------------------

func (h *SystemHandler) DictTypePage(c *gin.Context) {
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	name := c.Query("name")
	typeStr := c.Query("type")

	var statusPtr *int
	if s := c.Query("status"); s != "" {
		if st, err := strconv.Atoi(s); err == nil {
			statusPtr = &st
		}
	}

	list, total, err := h.sysRepo.GetDictTypePage(c.Request.Context(), pageNo, pageSize, name, typeStr, statusPtr)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *SystemHandler) DictTypeSimpleList(c *gin.Context) {
	list, err := h.sysRepo.GetSimpleDictTypes(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SystemHandler) DictTypeGet(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	dt, err := h.sysRepo.GetDictType(c.Request.Context(), id)
	if err != nil || dt == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "字典类型不存在", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": dt})
}

func (h *SystemHandler) DictTypeCreate(c *gin.Context) {
	var dt system.DictType
	if err := c.ShouldBindJSON(&dt); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	newID, err := h.sysRepo.CreateDictType(c.Request.Context(), &dt)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *SystemHandler) DictTypeUpdate(c *gin.Context) {
	var dt system.DictType
	if err := c.ShouldBindJSON(&dt); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.UpdateDictType(c.Request.Context(), &dt); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) DictTypeDelete(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if err := h.sysRepo.DeleteDictType(c.Request.Context(), id); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) DictDataPage(c *gin.Context) {
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	label := c.Query("label")
	dictType := c.Query("dictType")

	var statusPtr *int
	if s := c.Query("status"); s != "" {
		if st, err := strconv.Atoi(s); err == nil {
			statusPtr = &st
		}
	}

	list, total, err := h.sysRepo.GetDictDataPage(c.Request.Context(), pageNo, pageSize, label, dictType, statusPtr)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *SystemHandler) DictDataByType(c *gin.Context) {
	dictType := c.Query("type")
	list, err := h.sysRepo.GetDictDataByType(c.Request.Context(), dictType)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SystemHandler) DictDataGet(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	dd, err := h.sysRepo.GetDictData(c.Request.Context(), id)
	if err != nil || dd == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "字典数据不存在", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": dd})
}

func (h *SystemHandler) DictDataCreate(c *gin.Context) {
	var dd system.DictData
	if err := c.ShouldBindJSON(&dd); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	newID, err := h.sysRepo.CreateDictData(c.Request.Context(), &dd)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *SystemHandler) DictDataUpdate(c *gin.Context) {
	var dd system.DictData
	if err := c.ShouldBindJSON(&dd); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.UpdateDictData(c.Request.Context(), &dd); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) DictDataDelete(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if err := h.sysRepo.DeleteDictData(c.Request.Context(), id); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) DictSimpleList(c *gin.Context) {
	list, err := h.sysRepo.GetAllDictData(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

// ----------------------------------------------------
// 地区管理
// ----------------------------------------------------

func (h *SystemHandler) AreaTree(c *gin.Context) {
	tree := []gin.H{
		{
			"id":   110000,
			"name": "北京市",
			"children": []gin.H{
				{
					"id":   110100,
					"name": "北京市",
					"children": []gin.H{
						{"id": 110101, "name": "东城区"},
						{"id": 110102, "name": "西城区"},
						{"id": 110105, "name": "朝阳区"},
						{"id": 110108, "name": "海淀区"},
					},
				},
			},
		},
		{
			"id":   440000,
			"name": "广东省",
			"children": []gin.H{
				{
					"id":   440100,
					"name": "广州市",
					"children": []gin.H{
						{"id": 440103, "name": "荔湾区"},
						{"id": 440104, "name": "越秀区"},
						{"id": 440105, "name": "海珠区"},
						{"id": 440106, "name": "天河区"},
						{"id": 440111, "name": "白云区"},
						{"id": 440112, "name": "黄埔区"},
						{"id": 440117, "name": "从化区"},
					},
				},
				{
					"id":   440300,
					"name": "深圳市",
					"children": []gin.H{
						{"id": 440303, "name": "罗湖区"},
						{"id": 440304, "name": "福田区"},
						{"id": 440305, "name": "南山区"},
					},
				},
			},
		},
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": tree, "msg": "success"})
}
