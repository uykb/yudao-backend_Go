package http

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/repositories"
	"yw-attendance-engine/internal/domain/system"
)

func isAllowedOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return false
	}
	if custom := strings.TrimSpace(os.Getenv("CORS_ALLOWED_ORIGINS")); custom != "" {
		for _, item := range strings.Split(custom, ",") {
			if strings.EqualFold(strings.TrimSpace(item), origin) {
				return true
			}
		}
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	if scheme == "https" {
		if host == "crm.gzyaowei.cn" || host == "api.uykb.eu.org" || host == "m.uykb.eu.org" ||
			strings.HasSuffix(host, ".gzyaowei.cn") ||
			strings.HasSuffix(host, ".uykb.eu.org") ||
			strings.HasSuffix(host, ".vercel.app") {
			return true
		}
	}
	if (scheme == "http" || scheme == "https") && (host == "localhost" || host == "127.0.0.1") {
		return true
	}
	return false
}

// CORSMiddleware 处理跨域请求与 OPTIONS 预检 (严格白名单校验，禁止任意 Origin 反射携带凭证)
func CORSMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		c.Header("Vary", "Origin")
		allowed := isAllowedOrigin(origin)
		if allowed {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, PATCH, OPTIONS")
			reqHeaders := c.GetHeader("Access-Control-Request-Headers")
			if reqHeaders != "" {
				c.Header("Access-Control-Allow-Headers", reqHeaders)
			} else {
				c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, tenant-id, visit-tenant-id, X-Requested-With, Cache-Control, Pragma, Expires")
			}
			c.Header("Access-Control-Max-Age", "86400")
		}

		if c.Request.Method == http.MethodOptions {
			if origin != "" && !allowed {
				c.Set("cors_preflight_rejected", true)
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

func isPublicPath(path string) bool {
	if path == "/health" || path == "/metrics" || path == "/hik-push" ||
		path == "/infra/ws" || strings.HasPrefix(path, "/infra/ws/") ||
		strings.HasPrefix(path, "/admin-api/infra/ws") ||
		strings.HasPrefix(path, "/admin-api/infra/file/static/") ||
		path == "/webhook" || strings.HasPrefix(path, "/webhook/") ||
		strings.Contains(path, "feishu/webhook") ||
		strings.HasPrefix(path, "/admin-api/attendance/device/hik-push") ||
		strings.HasPrefix(path, "/admin-api/attendance/device/webhook") ||
		strings.HasPrefix(path, "/attendance/device/hik-push") ||
		strings.HasPrefix(path, "/attendance/device/webhook") ||
		strings.HasPrefix(path, "/.well-known/acme-challenge/") ||
		path == "/m" || strings.HasPrefix(path, "/m/") {
		return true
	}
	return false
}

func isAuthPublicPath(path string) bool {
	if isPublicPath(path) {
		return true
	}
	if path == "/admin-api/system/auth/login" ||
		path == "/admin-api/system/auth/refresh-token" ||
		path == "/admin-api/system/auth/logout" ||
		strings.HasPrefix(path, "/admin-api/system/captcha/") ||
		path == "/admin-api/system/tenant/get-id-by-name" ||
		path == "/admin-api/system/tenant/get-by-website" {
		return true
	}
	return false
}

// TenantMiddleware 强制要求内部业务 API 请求附带 tenant-id 请求头
func TenantMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if isPublicPath(path) ||
			!strings.HasPrefix(path, "/admin-api/") ||
			strings.HasPrefix(path, "/admin-api/system/tenant/") ||
			strings.HasPrefix(path, "/admin-api/system/captcha/") ||
			strings.HasPrefix(path, "/admin-api/system/auth/") {
			c.Set("tenant_id", int64(1))
			c.Next()
			return
		}

		tenantIDStr := c.GetHeader("tenant-id")
		if tenantIDStr == "" {
			c.Set("tenant_header_rejected", true)
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"code": 400,
				"msg":  "全链路规范拦截：未携带有效租户标识请求头 (tenant-id)",
				"data": nil,
			})
			return
		}

		tid, err := strconv.ParseInt(tenantIDStr, 10, 64)
		if err != nil || tid <= 0 {
			c.Set("tenant_header_rejected", true)
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"code": 400,
				"msg":  "非法租户标识格式",
				"data": nil,
			})
			return
		}

		c.Set("tenant_id", tid)
		c.Next()
	}
}

// AuthMiddleware 校验 /admin-api/** 的 Bearer Token 会话并将用户与租户绑定至请求上下文
func AuthMiddleware(cache *db.HotCache, sysRepo *repositories.SQLiteSystemRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		if isAuthPublicPath(path) || !strings.HasPrefix(path, "/admin-api/") {
			c.Next()
			return
		}

		authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
		token := authHeader
		if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
			token = strings.TrimSpace(authHeader[7:])
		}
		if token == "" || cache == nil {
			c.AbortWithStatusJSON(http.StatusOK, gin.H{"code": 401, "msg": "账号未登录", "data": nil})
			return
		}

		val, ok := cache.Get(c.Request.Context(), "yw_go_token:"+token)
		if !ok || strings.TrimSpace(val) == "" {
			c.AbortWithStatusJSON(http.StatusOK, gin.H{"code": 401, "msg": "账号未登录", "data": nil})
			return
		}

		var session system.SessionToken
		if err := json.Unmarshal([]byte(val), &session); err != nil || session.UserID <= 0 {
			c.AbortWithStatusJSON(http.StatusOK, gin.H{"code": 401, "msg": "账号未登录", "data": nil})
			return
		}

		if sysRepo != nil {
			user, err := sysRepo.GetUserByID(c.Request.Context(), session.TenantID, session.UserID)
			if err != nil || user == nil || user.Status != 0 {
				c.AbortWithStatusJSON(http.StatusOK, gin.H{"code": 401, "msg": "账号已被禁用或不存在", "data": nil})
				return
			}
		}

		if session.TenantID <= 0 {
			session.TenantID = 1
		}
		c.Set("user_id", session.UserID)
		c.Set("username", session.Username)
		c.Set("tenant_id", session.TenantID)
		c.Next()
	}
}

// LoggerMiddleware 极轻量日志统计与性能耗时记录
func LoggerMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		latency := time.Since(start)
		status := c.Writer.Status()

		if status >= 400 || latency > 100*time.Millisecond {
			println("[HTTP]", c.Request.Method, c.Request.URL.Path, status, latency.String())
		}
	}
}
