package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/acme/autocert"
	gormPG "gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormLogger "gorm.io/gorm/logger"

	"yw-attendance-engine/configs"
	httpAdapter "yw-attendance-engine/internal/adapters/handlers/http"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/adapters/repositories"
	"yw-attendance-engine/internal/domain/attendance"
	crmDomain "yw-attendance-engine/internal/domain/crm"
)

func main() {
	cfg := configs.LoadConfig()

	log.Printf("[INFO] Initializing Yaowei Unified Core Engine (Go DDD Hexagonal) [DB=%s]...", cfg.DBDriver)

	// 1. 初始化数据库连接池 (低内存调优: 严格控制最大连接数与空闲连接)
	if cfg.DBDriver != "postgres" {
		log.Fatalf("[FATAL] Unsupported DB_DRIVER %q: production build only bundles PostgreSQL driver", cfg.DBDriver)
	}

	db, err := sql.Open("pgx", cfg.DBDSN)
	if err != nil {
		log.Fatalf("[FATAL] Failed to open database (%s): %v", cfg.DBDriver, err)
	}
	defer db.Close()

	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(10 * time.Minute)

	if err := db.Ping(); err != nil {
		log.Printf("[WARN] Initial database ping failed: %v", err)
	} else {
		log.Printf("[INFO] Successfully connected to %s database pool.", cfg.DBDriver)
	}

	// 2. 初始化 Redis 会话缓存连接
	redisAddr := os.Getenv("REDIS_ADDR")
	if redisAddr == "" {
		redisAddr = "127.0.0.1:6379"
	}
	rdb := redis.NewClient(&redis.Options{
		Addr:            redisAddr,
		PoolTimeout:     4 * time.Second,
		ConnMaxIdleTime: 3 * time.Minute,
		ReadTimeout:     3 * time.Second,
		WriteTimeout:    3 * time.Second,
	})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		log.Printf("[WARN] Redis connection check failed (%s): %v", redisAddr, err)
	} else {
		log.Printf("[INFO] Successfully connected to Redis (%s).", redisAddr)
	}

	// 3. 组装六边形依赖关系 (DDD 依赖倒置：Adapter -> Port -> Domain)
	pgRepo := repositories.NewPGAttendanceRepo(db)
	service := attendance.NewService(pgRepo, pgRepo, pgRepo, pgRepo)
	gormDB, err := gorm.Open(gormPG.New(gormPG.Config{Conn: db}), &gorm.Config{
		Logger: gormLogger.Default.LogMode(gormLogger.Silent),
	})
	if err != nil {
		log.Fatalf("[FATAL] Failed to initialize GORM (%s): %v", cfg.DBDriver, err)
	}

	// 考勤核心 & 海康云端对接服务 + UI + Excel 导出处理器
	hikService := hikvision.NewService(db, rdb, service)
	handler := httpAdapter.NewHandler(service)
	attUIHandler := httpAdapter.NewAttendanceUIHandler(db, service, hikService)

	// CRM 客户 & 合同处理器
	customerRepo := repositories.NewGORMCustomerRepo(gormDB)
	contractRepo := repositories.NewGORMContractRepo(gormDB)
	crmService := crmDomain.NewService(customerRepo, contractRepo)
	wfManager := httpAdapter.NewWorkflowManager(nil)
	feishuHandler := httpAdapter.NewFeishuWebhookHandler(wfManager)
	crmHandler := httpAdapter.NewCRMHandler(crmService, wfManager, db)

	// 系统鉴权、菜单树、字典处理器
	sysRepo := repositories.NewPGSystemRepo(db)
	sysHandler := httpAdapter.NewSystemHandler(sysRepo, rdb)

	// WebSocket 握手保活、BPM 流程网关、基础设施配置处理器
	wsHandler := httpAdapter.NewWebSocketHandler()
	bpmHandler := httpAdapter.NewBPMHandler(db)
	infraHandler := httpAdapter.NewInfraHandler(rdb, db)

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
	crmHandler.RegisterRoutes(router)
	sysHandler.RegisterRoutes(router)
	wsHandler.RegisterRoutes(router)
	bpmHandler.RegisterRoutes(router)
	infraHandler.RegisterRoutes(router)

	// 4.1 原生接管 CAD 静态模型缓存目录与移动端 /m 301 重定向 (替代 Caddy)
	cadCacheDir := os.Getenv("CAD_CACHE_DIR")
	if cadCacheDir == "" {
		cadCacheDir = "/opt/yudao/script/cad_cache"
	}
	cadFileServer := http.StripPrefix("/cad-models", http.FileServer(http.Dir(cadCacheDir)))
	cadHandler := func(c *gin.Context) {
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			c.AbortWithStatus(http.StatusMethodNotAllowed)
			return
		}
		c.Writer.Header().Del("Access-Control-Allow-Credentials")
		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		c.Header("Cache-Control", "public, max-age=86400")
		cadFileServer.ServeHTTP(c.Writer, c.Request)
	}
	router.GET("/cad-models/*filepath", cadHandler)
	router.HEAD("/cad-models/*filepath", cadHandler)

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
	go hikService.StartBackgroundScheduler(schedulerCtx)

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

	// 6. 优雅退出 (Graceful Shutdown)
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
	log.Println("[INFO] Unified Core Engine stopped cleanly.")
}
