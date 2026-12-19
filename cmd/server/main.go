package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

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
	service.SetMonthCloseRepo(attRepo)

	// 考勤核心 & 海康云端对接服务 + UI + Excel 导出处理器
	hikService := hikvision.NewService(store, hotCache, service)
	handler := httpAdapter.NewHandler(service, store)
	attUIHandler := httpAdapter.NewAttendanceUIHandler(store, service, hikService)

	// 飞书开放平台审批事件 Webhook 处理器 & 通用模块化审批配置中心
	approvalCenter := httpAdapter.NewFeishuApprovalCenterHandler(store, attUIHandler)
	feishuHandler := httpAdapter.NewFeishuWebhookHandler()
	feishuHandler.SetCache(hotCache)
	feishuHandler.SetAttendanceApprovalHook(approvalCenter.DispatchFeishuApproval)

	// 系统鉴权、菜单树、字典处理器
	sysRepo := repositories.NewSQLiteSystemRepo(store)
	sysHandler := httpAdapter.NewSystemHandler(sysRepo, hotCache)

	// WebSocket 握手保活、BPM 流程网关、基础设施配置、监控终端与 AI 安全闭环处理器
	wsHandler := httpAdapter.NewWebSocketHandler(hotCache)
	bpmHandler := httpAdapter.NewBPMHandler(store)
	infraHandler := httpAdapter.NewInfraHandler(hotCache, store)
	surveillanceHandler := httpAdapter.NewSurveillanceHandler(store, hotCache, wsHandler)

	// 注册框架原生定时任务处理器（可在「基础设施 -> 定时任务」中可视化管理、启停、修改 Cron 及一键执行）
	infraHandler.RegisterJobHandler("feishuWeeklyRankJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		force := httpAdapter.IsInfraJobManualTrigger(ctx)
		return attUIHandler.RunWeeklyRankingPushWithParam(ctx, hotCache, tenantID, param, force)
	})
	infraHandler.RegisterJobHandler("feishuSalesReportDailySummaryJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		return attUIHandler.RunSalesReportDailySummary(ctx, tenantID, param)
	})
	infraHandler.RegisterJobHandler("feishuSalesReportMissingJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		return attUIHandler.RunSalesReportMissingNotify(ctx, tenantID, param)
	})
	infraHandler.RegisterJobHandler("feishuSalesReportWeeklySummaryJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		return attUIHandler.RunSalesReportWeeklySummary(ctx, tenantID, param)
	})
	infraHandler.RegisterJobHandler("feishuSalesReportMonthlySummaryJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		return attUIHandler.RunSalesReportMonthlySummary(ctx, tenantID, param)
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
		loc := db.ShanghaiLoc()
		yesterday := time.Now().In(loc).AddDate(0, 0, -1).Format("2006-01-02")
		cnt, err := attUIHandler.SendAnomalySummaryWithWebhook(ctx, hotCache, tenantID, factory, yesterday, p.WebhookURL, httpAdapter.IsInfraJobManualTrigger(ctx))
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
	infraHandler.RegisterJobHandler("surveillanceOnlineRefreshJob", surveillanceHandler.RunOnlineRefreshJob)
	infraHandler.RegisterJobHandler("surveillanceVLMPatrolJob", surveillanceHandler.RunVLMPatrolJob)
	infraHandler.RegisterJobHandler("surveillanceSnapshotPruneJob", surveillanceHandler.RunSnapshotPruneJob)

	// 4. 配置 Gin 路由引擎
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(httpAdapter.LoggerMiddleware())
	router.Use(httpAdapter.ErrorLogMiddleware(store))
	router.Use(httpAdapter.CORSMiddleware())
	router.Use(httpAdapter.TenantMiddleware())
	router.Use(httpAdapter.AuthMiddleware(hotCache, sysRepo))

	handler.RegisterRoutes(router)
	attUIHandler.RegisterRoutes(router)
	feishuHandler.RegisterRoutes(router)
	sysHandler.RegisterRoutes(router)
	wsHandler.RegisterRoutes(router)
	bpmHandler.RegisterRoutes(router)
	approvalCenter.RegisterRoutes(router)
	infraHandler.RegisterRoutes(router)
	surveillanceHandler.RegisterRoutes(router)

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
	var bgWG sync.WaitGroup
	launchBG := func(fn func()) {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			fn()
		}()
	}
	launchBG(func() { hotCache.StartSweeper(schedulerCtx) })
	launchBG(func() { hikService.StartBackgroundScheduler(schedulerCtx) })
	launchBG(func() { attUIHandler.StartFeishuDailyNotifier(schedulerCtx, hotCache) })
	launchBG(func() { attUIHandler.StartWeeklyRankScheduler(schedulerCtx, hotCache) })
	launchBG(func() { infraHandler.StartInfraJobScheduler(schedulerCtx) })
	launchBG(func() { surveillanceHandler.Start(schedulerCtx) })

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

		allowedTLSHosts := make(map[string]bool, len(tlsHosts))
		for _, h := range tlsHosts {
			allowedTLSHosts[strings.ToLower(h)] = true
		}

		httpRedirectSrv := &http.Server{
			Addr: ":80",
			Handler: certManager.HTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqHost := strings.TrimSpace(r.Host)
				if h, _, err := net.SplitHostPort(reqHost); err == nil {
					reqHost = h
				}
				reqHost = strings.ToLower(reqHost)
				if reqHost == "" || !allowedTLSHosts[reqHost] {
					http.Error(w, "Bad Request", http.StatusBadRequest)
					return
				}
				http.Redirect(w, r, "https://"+reqHost+r.URL.RequestURI(), http.StatusMovedPermanently)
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

	// 6. 优雅退出 (Graceful Shutdown: HTTP 停止接收 -> Drain 排空 8192 Webhook 队列与防抖器 -> 停止后台调度器 -> 关闭双连接池)
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("[INFO] Shutting down Unified Core Engine gracefully...")

	var srvWG sync.WaitGroup
	for _, s := range servers {
		srvWG.Add(1)
		go func(srvItem *http.Server) {
			defer srvWG.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := srvItem.Shutdown(ctx); err != nil {
				log.Printf("[ERROR] Server (%s) forced to shutdown: %v", srvItem.Addr, err)
			}
		}(s)
	}
	srvWG.Wait()

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 10*time.Second)
	hikService.Shutdown(drainCtx)
	drainCancel()

	schedulerCancel()
	bgDone := make(chan struct{})
	go func() {
		bgWG.Wait()
		close(bgDone)
	}()
	select {
	case <-bgDone:
	case <-time.After(5 * time.Second):
		log.Printf("[WARN] Background scheduler wait timed out after 5s")
	}

	if err := store.Close(); err != nil {
		log.Printf("[WARN] SQLite store close warning: %v", err)
	}
	log.Println("[INFO] Unified Core Engine stopped cleanly.")
}
