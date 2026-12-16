package http

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/repositories"
	"yw-attendance-engine/internal/domain/system"
)

type dictSimpleListCache struct {
	mu        sync.RWMutex
	rawJSON   []byte
	gzipJSON  []byte
	expiresAt time.Time
}

// SystemHandler 系统鉴权、菜单树、字典、用户、角色、部门、岗位等接口处理器
type SystemHandler struct {
	sysRepo   *repositories.SQLiteSystemRepo
	cache     *db.HotCache
	dictCache dictSimpleListCache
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
			user.PUT("/profile/update", h.UserProfileUpdate)
			user.PUT("/profile/update-password", h.UserProfileUpdatePassword)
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

func generateRandomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (h *SystemHandler) extractToken(c *gin.Context) string {
	authHeader := c.GetHeader("Authorization")
	if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
		return strings.TrimSpace(authHeader[7:])
	}
	return strings.TrimSpace(authHeader)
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
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Username) == "" || req.Password == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请求参数格式错误", "data": nil})
		return
	}

	failKey := "auth:login_fail:" + c.ClientIP() + ":" + strings.ToLower(strings.TrimSpace(req.Username))
	if h.cache != nil {
		if rawCnt, ok := h.cache.Get(c.Request.Context(), failKey); ok {
			if cnt, _ := strconv.Atoi(rawCnt); cnt >= 10 {
				c.JSON(http.StatusOK, gin.H{"code": 429, "msg": "登录失败次数过多，请5分钟后再试", "data": nil})
				return
			}
		}
	}

	recordLoginFail := func() {
		if h.cache == nil {
			return
		}
		cnt := 1
		if rawCnt, ok := h.cache.Get(c.Request.Context(), failKey); ok {
			if prev, err := strconv.Atoi(rawCnt); err == nil {
				cnt = prev + 1
			}
		}
		_ = h.cache.Set(context.Background(), failKey, strconv.Itoa(cnt), 5*time.Minute)
	}

	user, err := h.sysRepo.GetUserByUsername(c.Request.Context(), tenantID, req.Username)
	if err != nil || user == nil {
		recordLoginFail()
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "账号或密码不正确", "data": nil})
		return
	}

	if user.Status != 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "账号已被禁用", "data": nil})
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(req.Password)); err != nil {
		recordLoginFail()
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "账号或密码不正确", "data": nil})
		return
	}
	if h.cache != nil {
		_ = h.cache.Del(context.Background(), failKey)
	}

	accessToken, err := generateRandomToken()
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "生成令牌失败", "data": nil})
		return
	}
	refreshToken, err := generateRandomToken()
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "生成刷新令牌失败", "data": nil})
		return
	}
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
		if sess := h.getSession(c.Request.Context(), token); sess != nil && sess.RefreshToken != "" {
			_ = h.cache.Del(context.Background(), "yw_go_refresh:"+sess.RefreshToken)
		}
		_ = h.cache.Del(context.Background(), "yw_go_token:"+token)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) RefreshToken(c *gin.Context) {
	rt := strings.TrimSpace(c.Query("refreshToken"))
	if rt == "" {
		var body struct {
			RefreshToken string `json:"refreshToken"`
		}
		if c.ShouldBindJSON(&body) == nil {
			rt = strings.TrimSpace(body.RefreshToken)
		}
	}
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
	if err := json.Unmarshal([]byte(val), &old); err != nil || old.UserID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "刷新令牌无效", "data": nil})
		return
	}

	user, err := h.sysRepo.GetUserByID(c.Request.Context(), old.TenantID, old.UserID)
	if err != nil || user == nil || user.Status != 0 {
		_ = h.cache.Del(context.Background(), "yw_go_refresh:"+rt)
		if old.AccessToken != "" {
			_ = h.cache.Del(context.Background(), "yw_go_token:"+old.AccessToken)
		}
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "账号已被禁用或不存在", "data": nil})
		return
	}

	newAccess, err := generateRandomToken()
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "生成令牌失败", "data": nil})
		return
	}
	newRefresh, err := generateRandomToken()
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "生成刷新令牌失败", "data": nil})
		return
	}
	expiresAt := time.Now().Add(24 * time.Hour)
	oldAccess := old.AccessToken
	old.AccessToken = newAccess
	old.RefreshToken = newRefresh
	old.ExpiresTime = expiresAt.UnixMilli()

	data, _ := json.Marshal(old)
	_ = h.cache.Del(context.Background(), "yw_go_refresh:"+rt)
	if oldAccess != "" {
		_ = h.cache.Del(context.Background(), "yw_go_token:"+oldAccess)
	}
	_ = h.cache.Set(context.Background(), "yw_go_token:"+newAccess, string(data), 24*time.Hour)
	_ = h.cache.Set(context.Background(), "yw_go_refresh:"+newRefresh, string(data), 7*24*time.Hour)

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"userId":       old.UserID,
			"accessToken":  newAccess,
			"refreshToken": newRefresh,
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
	if err != nil || user == nil || user.Status != 0 {
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "用户不存在或已被禁用", "data": nil})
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

func isObsoleteMenu(m system.Menu) bool {
	if isCRMMenu(m) {
		return true
	}
	trimmedPath := strings.Trim(strings.ToLower(strings.TrimSpace(m.Path)), "/")
	comp := strings.ToLower(strings.TrimSpace(m.Component))
	perm := strings.ToLower(strings.TrimSpace(m.Permission))

	// 1. 保留核心业务与基础管理菜单（避免误伤）
	switch m.ID {
	case 1, 2, 4, 5, 6, 7, 8, 9, 10, 14, 89, 95,
		148, 149, 163, 164, 166, 167, 753,
		1476, 1477, 1478, 1509, 1510, 1520, 1521, 1524,
		13000, 13001, 13002, 13003, 13004, 13050, 13060, 13070, 13071:
		return false
	}

	// 2. 已下线顶层套件模块
	legacyTopPrefixes := []string{
		"pay", "report", "member", "mall", "erp", "wms", "mes",
		"oa", "fms", "pms", "ai", "iot", "im", "mp", "cms",
	}
	for _, p := range legacyTopPrefixes {
		if (m.ParentID == 0 && trimmedPath == p) ||
			strings.HasPrefix(trimmedPath, p+"/") ||
			strings.HasPrefix(comp, p+"/") ||
			strings.HasPrefix(perm, p+":") {
			return true
		}
	}

	// 3. 基础设施下与 Go + SQLite 无关或未实现的菜单（保留定时任务、文件管理、配置管理、异常日志、系统运行状态与根 /infra）
	if m.ID == 88 || m.ID == 193 || m.ID == 773 {
		return true
	}
	obsoleteInfraComps := []string{
		"infra/redis", "infra/druid", "infra/server", "infra/skywalking",
		"infra/codegen", "infra/datasourceconfig", "infra/build", "infra/swagger",
		"infra/apiaccesslog", "infra/websocket",
		"infra/fileconfig",
	}
	for _, c := range obsoleteInfraComps {
		if strings.HasPrefix(comp, c) {
			return true
		}
	}
	obsoleteInfraPaths := map[string]bool{
		"redis": true, "druid": true, "admin-server": true, "skywalking": true,
		"codegen": true, "data-source-config": true, "build": true, "swagger": true,
		"api-access-log": true, "websocket": true,
		"file-config": true, "monitors": true,
	}
	if obsoleteInfraPaths[trimmedPath] {
		return true
	}
	obsoleteInfraPerms := []string{
		"infra:redis:", "infra:codegen:", "infra:data-source-config:", "infra:build:",
		"infra:api-access-log:", "infra:file-config:",
	}
	for _, p := range obsoleteInfraPerms {
		if strings.HasPrefix(perm, p) {
			return true
		}
	}

	// 4. 系统管理下未实际启用的菜单（保留 user/role/menu/dept/post/dict）
	if m.ID == 181 || m.ID == 772 || m.ID == 12 || m.ID == 201 || m.ID == 529 || m.ID == 2800 {
		return true
	}
	obsoleteSysComps := []string{
		"system/tenant", "system/sms/", "system/mail/", "system/notify/",
		"system/notice/", "system/operatelog/", "system/loginlog/",
		"system/oauth2/", "system/social/", "system/area/",
	}
	for _, c := range obsoleteSysComps {
		if strings.HasPrefix(comp, c) {
			return true
		}
	}
	obsoleteSysPaths := map[string]bool{
		"tenant": true, "messages": true, "sms": true, "mail": true, "notify": true,
		"notice": true, "operate-log": true, "login-log": true,
		"oauth2": true, "oauth2/application": true, "social": true, "area": true,
		"feishu-kingdee": true,
	}
	if obsoleteSysPaths[trimmedPath] {
		return true
	}
	obsoleteSysPerms := []string{
		"system:tenant:", "system:tenant-package:", "system:sms-", "system:mail-",
		"system:notify-", "system:notice:", "system:operate-log:", "system:login-log:",
		"system:oauth2-", "system:social-", "system:area:",
	}
	for _, p := range obsoleteSysPerms {
		if strings.HasPrefix(perm, p) {
			return true
		}
	}

	// 5. 工作流程中未启用的空存根菜单
	if m.ID == 168 || m.ID == 747 ||
		strings.HasPrefix(comp, "bpm/group") ||
		strings.HasPrefix(comp, "bpm/task/copy") ||
		trimmedPath == "user-group" ||
		trimmedPath == "copy" ||
		strings.HasPrefix(perm, "bpm:user-group:") {
		return true
	}

	return false
}

// filterOutCRMMenus 过滤掉所有 CRM 及未实现/已下线的历史冗余菜单及其子孙与空目录菜单
func filterOutCRMMenus(menus []system.Menu) []system.Menu {
	excluded := make(map[int64]bool)
	for _, m := range menus {
		if isObsoleteMenu(m) {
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
	// 级联裁剪无任何剩余子项的空目录菜单（Type == 1 且 Component 为空）
	for {
		hasChild := make(map[int64]bool)
		for _, m := range menus {
			if !excluded[m.ID] && m.ParentID != 0 {
				hasChild[m.ParentID] = true
			}
		}
		pruned := false
		for _, m := range menus {
			if !excluded[m.ID] && m.Type == 1 && strings.TrimSpace(m.Component) == "" && !hasChild[m.ID] {
				excluded[m.ID] = true
				pruned = true
			}
		}
		if !pruned {
			break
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
	if strings.TrimSpace(req.Username) == "" || len(req.Password) == 0 || len(req.Password) > 72 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "用户名不能为空且密码长度需在1-72位之间", "data": nil})
		return
	}

	bcryptPwd, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "密码加密失败: " + err.Error(), "data": nil})
		return
	}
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
	if len(req.Password) == 0 || len(req.Password) > 72 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "密码长度需在1-72位之间", "data": nil})
		return
	}
	bcryptPwd, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "密码加密失败: " + err.Error(), "data": nil})
		return
	}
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
	user, roleIDs, postIDs, err := h.sysRepo.GetUserDetail(c.Request.Context(), session.TenantID, session.UserID)
	if err != nil || user == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "用户不存在", "data": nil})
		return
	}
	roles, _ := h.sysRepo.GetRolesByUserID(c.Request.Context(), session.TenantID, session.UserID)
	roleItems := make([]gin.H, 0, len(roles))
	for _, r := range roles {
		roleItems = append(roleItems, gin.H{"id": r.ID, "name": r.Name})
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"id":         user.ID,
			"username":   user.Username,
			"nickname":   user.Nickname,
			"email":      user.Email,
			"mobile":     user.Mobile,
			"sex":        user.Sex,
			"avatar":     user.Avatar,
			"status":     user.Status,
			"remark":     user.Remark,
			"loginIp":    user.LoginIP,
			"loginDate":  user.LoginDate,
			"createTime": user.CreateTime,
			"dept":       gin.H{"id": user.DeptID, "name": user.DeptName},
			"roles":      roleItems,
			"posts":      []gin.H{},
			"user":       user,
			"roleIds":    roleIDs,
			"postIds":    postIDs,
		},
	})
}

func (h *SystemHandler) UserProfileUpdate(c *gin.Context) {
	token := h.extractToken(c)
	session := h.getSession(c.Request.Context(), token)
	if session == nil {
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "账号未登录", "data": nil})
		return
	}
	var req struct {
		Nickname *string `json:"nickname"`
		Email    *string `json:"email"`
		Mobile   *string `json:"mobile"`
		Avatar   *string `json:"avatar"`
		Sex      *int    `json:"sex"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": false})
		return
	}
	if err := h.sysRepo.UpdateUserProfile(c.Request.Context(), session.TenantID, session.UserID, req.Nickname, req.Email, req.Mobile, req.Avatar, req.Sex); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) UserProfileUpdatePassword(c *gin.Context) {
	token := h.extractToken(c)
	session := h.getSession(c.Request.Context(), token)
	if session == nil {
		c.JSON(http.StatusOK, gin.H{"code": 401, "msg": "账号未登录", "data": false})
		return
	}
	var req struct {
		OldPassword string `json:"oldPassword"`
		NewPassword string `json:"newPassword"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.OldPassword == "" || len(req.NewPassword) < 6 || len(req.NewPassword) > 72 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "新密码长度需在6-72位之间", "data": false})
		return
	}
	user, err := h.sysRepo.GetUserByID(c.Request.Context(), session.TenantID, session.UserID)
	if err != nil || user == nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "用户不存在", "data": false})
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(req.OldPassword)); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "原密码不正确", "data": false})
		return
	}
	bcryptPwd, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "密码加密失败", "data": false})
		return
	}
	if err := h.sysRepo.UpdateUserPassword(c.Request.Context(), session.TenantID, session.UserID, string(bcryptPwd)); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	if h.cache != nil {
		if session.RefreshToken != "" {
			_ = h.cache.Del(context.Background(), "yw_go_refresh:"+session.RefreshToken)
		}
		_ = h.cache.Del(context.Background(), "yw_go_token:"+token)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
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
	tenantID := h.getTenantID(c)
	roleID, _ := strconv.ParseInt(c.Query("roleId"), 10, 64)
	menuIDs, err := h.sysRepo.GetRoleMenuIDs(c.Request.Context(), tenantID, roleID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": []int64{}, "msg": "success"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": menuIDs, "msg": "success"})
}

func (h *SystemHandler) PermissionAssignRoleMenu(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		RoleID  int64   `json:"roleId"`
		MenuIDs []int64 `json:"menuIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.AssignRoleMenus(c.Request.Context(), tenantID, req.RoleID, req.MenuIDs); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "success"})
}

func (h *SystemHandler) PermissionAssignRoleDataScope(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		RoleID           int64   `json:"roleId"`
		DataScope        int     `json:"dataScope"`
		DataScopeDeptIDs []int64 `json:"dataScopeDeptIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数错误", "data": nil})
		return
	}
	if err := h.sysRepo.AssignRoleDataScope(c.Request.Context(), tenantID, req.RoleID, req.DataScope, req.DataScopeDeptIDs); err != nil {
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
	list = filterOutCRMMenus(list)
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
	h.invalidateDictSimpleListCache()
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
	h.invalidateDictSimpleListCache()
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) DictTypeDelete(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if err := h.sysRepo.DeleteDictType(c.Request.Context(), id); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	h.invalidateDictSimpleListCache()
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
	h.invalidateDictSimpleListCache()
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
	h.invalidateDictSimpleListCache()
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) DictDataDelete(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if err := h.sysRepo.DeleteDictData(c.Request.Context(), id); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	h.invalidateDictSimpleListCache()
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SystemHandler) invalidateDictSimpleListCache() {
	h.dictCache.mu.Lock()
	h.dictCache.rawJSON = nil
	h.dictCache.gzipJSON = nil
	h.dictCache.expiresAt = time.Time{}
	h.dictCache.mu.Unlock()
}

func (h *SystemHandler) getOrBuildDictSimpleListPayload(ctx context.Context) ([]byte, []byte, error) {
	now := time.Now()
	h.dictCache.mu.RLock()
	if len(h.dictCache.rawJSON) > 0 && now.Before(h.dictCache.expiresAt) {
		raw := h.dictCache.rawJSON
		gz := h.dictCache.gzipJSON
		h.dictCache.mu.RUnlock()
		return raw, gz, nil
	}
	h.dictCache.mu.RUnlock()

	h.dictCache.mu.Lock()
	defer h.dictCache.mu.Unlock()
	if len(h.dictCache.rawJSON) > 0 && time.Now().Before(h.dictCache.expiresAt) {
		return h.dictCache.rawJSON, h.dictCache.gzipJSON, nil
	}

	list, err := h.sysRepo.GetAllDictData(ctx)
	if err != nil {
		return nil, nil, err
	}
	if list == nil {
		list = []system.DictData{}
	}
	raw, err := json.Marshal(gin.H{"code": 0, "msg": "success", "data": list})
	if err != nil {
		return nil, nil, err
	}

	var buf bytes.Buffer
	var gzBytes []byte
	if zw, zErr := gzip.NewWriterLevel(&buf, gzip.BestSpeed); zErr == nil {
		if _, wErr := zw.Write(raw); wErr == nil && zw.Close() == nil {
			gzBytes = buf.Bytes()
		}
	}

	h.dictCache.rawJSON = raw
	h.dictCache.gzipJSON = gzBytes
	h.dictCache.expiresAt = time.Now().Add(5 * time.Minute)
	return raw, gzBytes, nil
}

func (h *SystemHandler) DictSimpleList(c *gin.Context) {
	raw, gz, err := h.getOrBuildDictSimpleListPayload(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.Writer.Header().Add("Vary", "Accept-Encoding")
	if strings.Contains(strings.ToLower(c.GetHeader("Accept-Encoding")), "gzip") && len(gz) > 0 {
		c.Header("Content-Encoding", "gzip")
		c.Data(http.StatusOK, "application/json; charset=utf-8", gz)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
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
