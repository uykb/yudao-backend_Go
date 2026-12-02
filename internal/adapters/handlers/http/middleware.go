package http

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// CORSMiddleware 处理跨域请求与 OPTIONS 预检 (支撑 Vercel 前端跨域名对接)
func CORSMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin == "" {
			origin = "*"
		}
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

		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// TenantMiddleware 强制要求内部业务 API 请求附带 tenant-id 请求头
func TenantMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		// 放行健康检查、外部 Webhook (飞书/海康)、租户查询与验证码接口、WebSocket 及监控探针
		if path == "/health" || path == "/metrics" || path == "/infra/ws" || strings.HasPrefix(path, "/infra/ws") ||
			strings.HasPrefix(path, "/admin-api/infra/ws") ||
			path == "/webhook" || (len(path) > 9 && path[:9] == "/webhook/") ||
			strings.Contains(path, "feishu/webhook") ||
			strings.HasPrefix(path, "/admin-api/attendance/device/hik-push") ||
			strings.HasPrefix(path, "/admin-api/attendance/device/webhook") ||
			strings.HasPrefix(path, "/attendance/device/hik-push") ||
			strings.HasPrefix(path, "/attendance/device/webhook") ||
			strings.HasPrefix(path, "/admin-api/system/tenant/") ||
			strings.HasPrefix(path, "/admin-api/system/captcha/") ||
			strings.HasPrefix(path, "/admin-api/system/auth/") ||
			strings.HasPrefix(path, "/.well-known/acme-challenge/") ||
			strings.HasPrefix(path, "/cad-models/") ||
			path == "/m" || strings.HasPrefix(path, "/m/") {
			c.Set("tenant_id", int64(1))
			c.Next()
			return
		}

		tenantIDStr := c.GetHeader("tenant-id")
		if tenantIDStr == "" {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"code": 400,
				"msg":  "全链路规范拦截：未携带有效租户标识请求头 (tenant-id)",
				"data": nil,
			})
			return
		}

		tid, err := strconv.ParseInt(tenantIDStr, 10, 64)
		if err != nil || tid <= 0 {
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
