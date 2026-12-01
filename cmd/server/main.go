package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
	gormMySQL "gorm.io/driver/mysql"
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

	// 1. 初始化数据库连接池
	sqlDriverName := "pgx"
	if cfg.DBDriver == "mysql" {
		sqlDriverName = "mysql"
	}

	db, err := sql.Open(sqlDriverName, cfg.DBDSN)
	if err != nil {
		log.Fatalf("[FATAL] Failed to open database (%s): %v", cfg.DBDriver, err)
	}
	defer db.Close()

	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(6)
	db.SetConnMaxIdleTime(3 * time.Minute)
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
	var service *attendance.Service
	var gormDB *gorm.DB

	if cfg.DBDriver == "postgres" {
		pgRepo := repositories.NewPGAttendanceRepo(db)
		service = attendance.NewService(pgRepo, pgRepo, pgRepo, pgRepo)
		gormDB, err = gorm.Open(gormPG.New(gormPG.Config{Conn: db}), &gorm.Config{
			Logger: gormLogger.Default.LogMode(gormLogger.Silent),
		})
	} else {
		mysqlRepo := repositories.NewMySQLAttendanceRepo(db)
		service = attendance.NewService(mysqlRepo, mysqlRepo, mysqlRepo, mysqlRepo)
		gormDB, err = gorm.Open(gormMySQL.New(gormMySQL.Config{Conn: db}), &gorm.Config{
			Logger: gormLogger.Default.LogMode(gormLogger.Silent),
		})
	}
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

	srv := &http.Server{
		Addr:         ":" + cfg.Port,
		Handler:      router,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second,
	}

	// 5. 启动后台海康云端补偿拉取与定时考勤核算任务 + HTTP 服务
	schedulerCtx, schedulerCancel := context.WithCancel(context.Background())
	defer schedulerCancel()
	go hikService.StartBackgroundScheduler(schedulerCtx)

	go func() {
		log.Printf("[INFO] Yaowei Unified Core Engine listening on port %s (DB: %s)", cfg.Port, cfg.DBDriver)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[FATAL] Listen error: %s\n", err)
		}
	}()

	// 6. 优雅退出 (Graceful Shutdown)
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	schedulerCancel()
	log.Println("[INFO] Shutting down Unified Core Engine gracefully...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Fatalf("[ERROR] Server forced to shutdown: %v", err)
	}
	log.Println("[INFO] Unified Core Engine stopped cleanly.")
}
