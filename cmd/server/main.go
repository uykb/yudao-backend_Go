package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/acme/autocert"

	"yw-attendance-engine/configs"
	"yw-attendance-engine/internal/adapters/db"
	httpAdapter "yw-attendance-engine/internal/adapters/handlers/http"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/adapters/repositories"
	"yw-attendance-engine/internal/domain/attendance"
)

func main() {
	cfg := configs.LoadConfig()

	log.Printf("[INFO] Initializing Yaowei Unified Core Engine (Go DDD Hexagonal) [DB=%s]...", cfg.DBDriver)

	// 1. 初始化嵌入式 SQLite (WAL 双连接池 + 异步 Litestream 托管检查点)
	if cfg.DBDriver != "" && cfg.DBDriver != "sqlite" {
		log.Fatalf("[FATAL] Unsupported DB_DRIVER %q: production build only bundles SQLite (WAL) driver", cfg.DBDriver)
	}

	store, err := db.OpenSQLite(cfg.DBDSN, cfg.DBReadMaxConns, cfg.SQLiteMmapSize, cfg.SQLiteCacheSize)
	if err != nil {
		log.Fatalf("[FATAL] Failed to open SQLite database (%s): %v", cfg.DBDSN, err)
	}

	initCtx, initCancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := store.ApplyMigrations(initCtx); err != nil {
		initCancel()
		_ = store.Close()
		log.Fatalf("[FATAL] Failed to apply embedded SQLite migrations: %v", err)
	}
	initCancel()
	log.Printf("[INFO] SQLite (WAL) dual-pool opened cleanly (db=%s, readConns=%d).", store.DBPath, cfg.DBReadMaxConns)

	// 2. 初始化进程内 HotCache (L1 并发内存 + L2 SQLite kv_cache 持久化, 彻底告别 Redis)
	hotCache := db.NewHotCache(store)

	// 3. 组装六边形依赖关系 (DDD 依赖倒置：Adapter -> Port -> Domain)
	attRepo := repositories.NewSQLiteAttendanceRepo(store)
	service := attendance.NewService(attRepo, attRepo, attRepo, attRepo)
	service.SetLeaveRepo(attRepo)

	// 考勤核心 & 海康云端对接服务 + UI + Excel 导出处理器
	hikService := hikvision.NewService(store, hotCache, service)
	handler := httpAdapter.NewHandler(service, store)
	attUIHandler := httpAdapter.NewAttendanceUIHandler(store, service, hikService)

	// 飞书开放平台审批事件 Webhook 处理器 & 通用模块化审批配置中心
	approvalCenter := httpAdapter.NewFeishuApprovalCenterHandler(store, attUIHandler)
	feishuHandler := httpAdapter.NewFeishuWebhookHandler()
	feishuHandler.SetAttendanceApprovalHook(approvalCenter.DispatchFeishuApproval)

	// 系统鉴权、菜单树、字典处理器
	sysRepo := repositories.NewSQLiteSystemRepo(store)
	sysHandler := httpAdapter.NewSystemHandler(sysRepo, hotCache)

	// WebSocket 握手保活、BPM 流程网关、基础设施配置处理器
	wsHandler := httpAdapter.NewWebSocketHandler()
	bpmHandler := httpAdapter.NewBPMHandler(store)
	infraHandler := httpAdapter.NewInfraHandler(hotCache, store)

	// 注册框架原生定时任务处理器（可在「基础设施 -> 定时任务」中可视化管理、启停、修改 Cron 及一键执行）
	infraHandler.RegisterJobHandler("feishuWeeklyRankJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		return attUIHandler.RunWeeklyRankingPushWithParam(ctx, tenantID, param)
	})
	infraHandler.RegisterJobHandler("feishuSalesReportDailySummaryJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		return attUIHandler.RunSalesReportDailySummary(ctx, tenantID, param)
	})
	infraHandler.RegisterJobHandler("feishuSalesReportMissingJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		return attUIHandler.RunSalesReportMissingNotify(ctx, tenantID, param)
	})
	infraHandler.RegisterJobHandler("attendanceDailyAnomalyNotifyJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		var p struct {
			FactoryName string `json:"factoryName"`
			WebhookURL  string `json:"webhookUrl"`
		}
		_ = json.Unmarshal([]byte(param), &p)
		factory := strings.TrimSpace(p.FactoryName)
		if factory == "" {
			factory = "新和厂区"
		}
		loc, _ := time.LoadLocation("Asia/Shanghai")
		if loc == nil {
			loc = time.FixedZone("CST", 8*3600)
		}
		yesterday := time.Now().In(loc).AddDate(0, 0, -1).Format("2006-01-02")
		cnt, err := attUIHandler.SendAnomalySummaryWithWebhook(ctx, tenantID, factory, yesterday, p.WebhookURL)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已推送[%s %s]异常汇总（异常 %d 人）", factory, yesterday, cnt), nil
	})
	infraHandler.RegisterJobHandler("feishuProxyApprovalSyncJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		var p struct {
			Days int `json:"days"`
		}
		_ = json.Unmarshal([]byte(param), &p)
		if p.Days <= 0 {
			p.Days = 3
		}
		checked, synced, failed, err := attUIHandler.SyncFeishuProxyApprovalsForTenant(ctx, tenantID, p.Days)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("检查飞书审批实例 %d 条，新同步/更新 %d 条，失败 %d 条", checked, synced, failed), nil
	})

	// 4. 配置 Gin 路由引擎
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(httpAdapter.LoggerMiddleware())
	router.Use(httpAdapter.CORSMiddleware())
	router.Use(httpAdapter.TenantMiddleware())

	handler.RegisterRoutes(router)
	attUIHandler.RegisterRoutes(router)
	feishuHandler.RegisterRoutes(router)
	sysHandler.RegisterRoutes(router)
	wsHandler.RegisterRoutes(router)
	bpmHandler.RegisterRoutes(router)
	approvalCenter.RegisterRoutes(router)
	infraHandler.RegisterRoutes(router)

	// 4.1 移动端 /m 301 重定向 (替代 Caddy)
	redirectMobile := func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, "https://m.uykb.eu.org/")
	}
	router.Any("/m", redirectMobile)
	router.Any("/m/*filepath", redirectMobile)

	srv := &http.Server{
		Addr:         ":" + cfg.Port,
		Handler:      router,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 120 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// 5. 启动后台海康云端补偿拉取与定时考勤核算任务 + HTTP/HTTPS 服务
	schedulerCtx, schedulerCancel := context.WithCancel(context.Background())
	defer schedulerCancel()
	go hotCache.StartSweeper(schedulerCtx)
	go hikService.StartBackgroundScheduler(schedulerCtx)
	go attUIHandler.StartFeishuDailyNotifier(schedulerCtx, hotCache)
	go attUIHandler.StartWeeklyRankScheduler(schedulerCtx, hotCache)
	go infraHandler.StartInfraJobScheduler(schedulerCtx)

	go func() {
		log.Printf("[INFO] Yaowei Unified Core Engine listening on HTTP port %s (DB: %s)", cfg.Port, cfg.DBDriver)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[FATAL] Listen error: %s\n", err)
		}
	}()

	servers := []*http.Server{srv}
	if strings.EqualFold(os.Getenv("ENABLE_TLS"), "true") {
		certDir := os.Getenv("CERT_DIR")
		if certDir == "" {
			certDir = "/opt/yw-attendance-engine/certs"
		}
		if err := os.MkdirAll(certDir, 0700); err != nil {
			log.Fatalf("[FATAL] Failed to prepare CERT_DIR (%s): %v", certDir, err)
		}
		tlsHostsRaw := os.Getenv("TLS_HOSTS")
		if tlsHostsRaw == "" {
			tlsHostsRaw = "crm.gzyaowei.cn,api.uykb.eu.org"
		}
		var tlsHosts []string
		for _, h := range strings.Split(tlsHostsRaw, ",") {
			if trimmed := strings.TrimSpace(h); trimmed != "" {
				tlsHosts = append(tlsHosts, trimmed)
			}
		}

		certManager := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(tlsHosts...),
			Cache:      autocert.DirCache(certDir),
		}

		httpRedirectSrv := &http.Server{
			Addr: ":80",
			Handler: certManager.HTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Host == "" {
					http.Error(w, "Bad Request", http.StatusBadRequest)
					return
				}
				http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusMovedPermanently)
			})),
			ReadTimeout:  15 * time.Second,
			WriteTimeout: 15 * time.Second,
			IdleTimeout:  30 * time.Second,
		}

		tlsCfg := certManager.TLSConfig()
		tlsCfg.MinVersion = tls.VersionTLS12
		httpsSrv := &http.Server{
			Addr:         ":443",
			Handler:      router,
			TLSConfig:    tlsCfg,
			ReadTimeout:  30 * time.Second,
			WriteTimeout: 120 * time.Second,
			IdleTimeout:  60 * time.Second,
		}

		servers = append(servers, httpRedirectSrv, httpsSrv)

		go func() {
			log.Printf("[INFO] HTTP-01 ACME & HTTPS redirect listening on :80")
			if err := httpRedirectSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Fatalf("[FATAL] HTTP :80 listen error: %v", err)
			}
		}()
		go func() {
			log.Printf("[INFO] Native HTTPS (autocert) listening on :443 for hosts %v (cache=%s)", tlsHosts, certDir)
			if err := httpsSrv.ListenAndServeTLS("", ""); err != nil && err != http.ErrServerClosed {
				log.Fatalf("[FATAL] HTTPS :443 listen error: %v", err)
			}
		}()
	}

	// 6. 优雅退出 (Graceful Shutdown: HTTP 停止接收 -> Drain 排空 8192 Webhook 队列与防抖器 -> 关闭双连接池)
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	schedulerCancel()
	log.Println("[INFO] Shutting down Unified Core Engine gracefully...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range servers {
		if err := s.Shutdown(ctx); err != nil {
			log.Printf("[ERROR] Server (%s) forced to shutdown: %v", s.Addr, err)
		}
	}

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 10*time.Second)
	hikService.Shutdown(drainCtx)
	drainCancel()

	if err := store.Close(); err != nil {
		log.Printf("[WARN] SQLite store close warning: %v", err)
	}
	log.Println("[INFO] Unified Core Engine stopped cleanly.")
}
