package http

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"yw-attendance-engine/internal/adapters/db"
)

var (
	infraStartTime = time.Now()
	dbOpenConns    = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "yw_sqlite_read_pool_open_connections",
		Help: "Current number of open connections in SQLite ReadDB pool",
	})
	dbInUseConns = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "yw_sqlite_read_pool_in_use_connections",
		Help: "Current number of in-use connections in SQLite ReadDB pool",
	})
	dbIdleConns = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "yw_sqlite_read_pool_idle_connections",
		Help: "Current number of idle connections in SQLite ReadDB pool",
	})
	dbWriteOpenConns = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "yw_sqlite_write_pool_open_connections",
		Help: "Current number of open connections in SQLite WriteDB pool",
	})
)

// InfraHandler 基础设施、Prometheus 指标探针、HotCache 监控与原生定时任务处理器
type InfraHandler struct {
	cache  *db.HotCache
	store  *db.Store
	jobReg *infraJobRegistry
}

func NewInfraHandler(cache *db.HotCache, store *db.Store) *InfraHandler {
	h := &InfraHandler{
		cache:  cache,
		store:  store,
		jobReg: newInfraJobRegistry(),
	}
	h.ensureInfraJobSchema()
	return h
}

func (h *InfraHandler) RegisterRoutes(r *gin.Engine) {
	// 1. Prometheus /metrics 标准指标暴露
	promHandler := promhttp.Handler()
	r.GET("/metrics", func(c *gin.Context) {
		if h.store != nil {
			stats := h.store.Stats()
			dbOpenConns.Set(float64(stats.Read.OpenConnections))
			dbInUseConns.Set(float64(stats.Read.InUse))
			dbIdleConns.Set(float64(stats.Read.Idle))
			dbWriteOpenConns.Set(float64(stats.Write.OpenConnections))
		}
		promHandler.ServeHTTP(c.Writer, c.Request)
	})

	infra := r.Group("/admin-api/infra")
	{
		// 2. 参数配置管理
		infra.GET("/config/get-value-by-key", h.GetConfigValueByKey)
		infra.GET("/config/page", h.PageInfraConfig)
		infra.GET("/config/get", h.GetInfraConfig)
		infra.POST("/config/create", h.CreateInfraConfig)
		infra.PUT("/config/update", h.UpdateInfraConfig)
		infra.DELETE("/config/delete", h.DeleteInfraConfig)
		infra.DELETE("/config/delete-list", h.DeleteInfraConfigList)
		infra.GET("/config/export-excel", h.ExportInfraConfig)

		// 3. 文件管理与静态访问
		infra.POST("/file/upload", h.UploadFile)
		infra.GET("/file/static/:filename", h.ServeUploadedFile)
		infra.GET("/file/page", h.PageInfraFile)
		infra.POST("/file/create", h.CreateInfraFile)
		infra.DELETE("/file/delete", h.DeleteInfraFile)
		infra.DELETE("/file/delete-list", h.DeleteInfraFileList)

		// 4. 轻量异常与回调日志
		infra.GET("/api-error-log/page", h.PageAPIErrorLog)
		infra.PUT("/api-error-log/update-status", h.UpdateAPIErrorLogStatus)
		infra.PUT("/api-error-log/batch-update-status", h.BatchUpdateAPIErrorLogStatus)
		infra.GET("/api-error-log/export-excel", h.ExportAPIErrorLog)

		// 5. 系统运行状态实时监控
		infra.GET("/monitor/status", h.GetSystemMonitorStatus)

		// 3. HotCache + SQLite 实时监控指标（兼容原 /redis/get-monitor-info 接口结构）
		infra.GET("/redis/get-monitor-info", func(c *gin.Context) {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			cacheSize := 0
			if h.cache != nil {
				cacheSize = h.cache.Size()
			}
			infoMap := map[string]string{
				"cache_mode":                "in-memory + sqlite",
				"redis_version":             "hotcache-sqlite-wal",
				"redis_mode":                "embedded",
				"os":                        runtime.GOOS + "/" + runtime.GOARCH,
				"tcp_port":                  "0",
				"uptime_in_seconds":         strconv.FormatInt(int64(time.Since(infraStartTime).Seconds()), 10),
				"connected_clients":         "1",
				"used_memory_human":         strconv.FormatUint(ms.Alloc/1024/1024, 10) + "M",
				"maxmemory_human":           "0B",
				"instantaneous_ops_per_sec": "0",
				"mem_fragmentation_ratio":   "1.00",
			}

			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": gin.H{
					"info":         infoMap,
					"dbSize":       cacheSize,
					"commandStats": []gin.H{},
				},
				"msg": "success",
			})
		})

		infra.GET("/redis/get-key-list", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": []string{},
				"msg":  "success",
			})
		})

		// 4. 代码生成与数据源配置基础路由（避免前端进入菜单报错 404）
		infra.GET("/codegen/table/page", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": gin.H{
					"list":  []gin.H{},
					"total": 0,
				},
				"msg": "success",
			})
		})

		infra.GET("/data-source-config/list", func(c *gin.Context) {
			dbName := "yudao.db"
			if h.store != nil && h.store.DBPath != "" {
				dbName = filepath.Base(h.store.DBPath)
			}
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": []gin.H{
					{"id": 0, "name": "master", "url": "sqlite://" + dbName + "?mode=wal"},
				},
				"msg": "success",
			})
		})

		// 5. 原生定时任务与任务日志路由 (/admin-api/infra/job/*, /admin-api/infra/job-log/*)
		h.registerJobRoutes(infra)
	}
}

func (h *InfraHandler) uploadBaseDir() string {
	if dir := strings.TrimSpace(os.Getenv("UPLOAD_DIR")); dir != "" {
		return dir
	}
	if h.store != nil && strings.TrimSpace(h.store.DBPath) != "" {
		return filepath.Join(filepath.Dir(h.store.DBPath), "uploads")
	}
	return filepath.Join(os.TempDir(), "yw-attendance-uploads")
}

func isAllowedUploadExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".pdf", ".xlsx", ".xls", ".doc", ".docx", ".csv", ".txt":
		return true
	default:
		return false
	}
}

// UploadFile POST /admin-api/infra/file/upload
func (h *InfraHandler) UploadFile(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 12<<20)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "上传文件无效或超过10MB限制", "data": nil})
		return
	}
	defer file.Close()

	if header.Size > 10<<20 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "文件大小不能超过 10MB", "data": nil})
		return
	}

	ext := strings.ToLower(filepath.Ext(header.Filename))
	if !isAllowedUploadExt(ext) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "不支持的文件扩展名: " + ext, "data": nil})
		return
	}

	randBytes := make([]byte, 16)
	if _, err := rand.Read(randBytes); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "生成文件名失败", "data": nil})
		return
	}
	storedName := fmt.Sprintf("%s_%s%s", time.Now().Format("20060102150405"), hex.EncodeToString(randBytes), ext)

	dir := h.uploadBaseDir()
	if err := os.MkdirAll(dir, 0750); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "创建上传目录失败", "data": nil})
		return
	}
	dstPath := filepath.Join(dir, storedName)
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0640)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "保存文件失败", "data": nil})
		return
	}
	written, copyErr := io.Copy(dst, io.LimitReader(file, (10<<20)+1))
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(dstPath)
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "写入文件失败", "data": nil})
		return
	}

	relPath := "/admin-api/infra/file/static/" + storedName
	fileURL := relPath
	if pub := strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")), "/"); pub != "" {
		fileURL = pub + relPath
	} else if c.Request.Host != "" {
		scheme := "http"
		if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		fileURL = scheme + "://" + c.Request.Host + relPath
	}
	if h.store != nil {
		mimeType := mime.TypeByExtension(ext)
		if mimeType == "" {
			mimeType = strings.TrimSpace(header.Header.Get("Content-Type"))
		}
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		origName := strings.TrimSpace(header.Filename)
		if origName == "" {
			origName = storedName
		}
		_, _ = h.store.ExecWrite(c.Request.Context(), `
			INSERT INTO infra_file (config_id, name, path, url, type, size, creator, deleted)
			VALUES (0, ?, ?, ?, ?, ?, ?, 0)`,
			origName, storedName, fileURL, mimeType, written, c.GetString("username"))
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": fileURL})
}

// ServeUploadedFile GET /admin-api/infra/file/static/:filename
func (h *InfraHandler) ServeUploadedFile(c *gin.Context) {
	rawName := strings.TrimSpace(c.Param("filename"))
	cleanName := filepath.Base(rawName)
	if cleanName == "" || cleanName == "." || cleanName == ".." || cleanName != rawName || !isAllowedUploadExt(filepath.Ext(cleanName)) {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	fullPath := filepath.Join(h.uploadBaseDir(), cleanName)
	if _, err := os.Stat(fullPath); err != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.File(fullPath)
}
