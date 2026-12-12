package http

import (
	"net/http"
	"runtime"
	"strconv"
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
		// 2. 配置读取 (杜绝 Mixed Content 外部不安全 HTTP 链接)
		infra.GET("/config/get-value-by-key", func(c *gin.Context) {
			key := c.Query("key")
			val := ""
			if key == "url.swagger" {
				val = ""
			} else if key == "url.temporal-ui" {
				val = "http://127.0.0.1:8233"
			}
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": val,
				"msg":  "success",
			})
		})

		infra.GET("/config/page", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": gin.H{
					"list":  []gin.H{},
					"total": 0,
				},
				"msg": "success",
			})
		})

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
			dbPath := ""
			if h.store != nil {
				dbPath = h.store.DBPath
			}
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": []gin.H{
					{"id": 0, "name": "master", "url": "sqlite://" + dbPath + "?mode=wal"},
				},
				"msg": "success",
			})
		})

		// 5. 原生定时任务与任务日志路由 (/admin-api/infra/job/*, /admin-api/infra/job-log/*)
		h.registerJobRoutes(infra)
	}
}
