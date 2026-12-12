package http

import (
	"net/http"
	"runtime"
	"time"

	"github.com/gin-gonic/gin"
	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/domain/attendance"
)

// Handler HTTP 路由处理器
type Handler struct {
	useCase attendance.UseCase
	store   *db.Store
}

// NewHandler 创建 HTTP 处理器
func NewHandler(useCase attendance.UseCase, store *db.Store) *Handler {
	return &Handler{useCase: useCase, store: store}
}

// RegisterRoutes 注册路由组
func (h *Handler) RegisterRoutes(r *gin.Engine) {
	// 系统级探针
	r.GET("/health", h.HealthCheck)

	// 考勤业务路由组 (对齐 /admin-api 规范)
	api := r.Group("/admin-api/attendance/engine")
	{
		api.POST("/recalculate", h.Recalculate)
		api.GET("/recalculate", h.Recalculate) // 同时支持便捷 GET 测试触发
	}
}

// HealthCheck 健康检查与运行时资源度量 (用于验证极低内存占用)
func (h *Handler) HealthCheck(c *gin.Context) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	resp := gin.H{
		"code":    200,
		"msg":     "Yaowei Attendance Engine (Go + SQLite WAL) is healthy",
		"version": "2.0.0-sqlite-wal",
		"memory_stats": gin.H{
			"alloc_mb":       float64(m.Alloc) / 1024 / 1024,
			"total_alloc_mb": float64(m.TotalAlloc) / 1024 / 1024,
			"sys_mb":         float64(m.Sys) / 1024 / 1024,
			"num_gc":         m.NumGC,
			"goroutines":     runtime.NumGoroutine(),
		},
		"timestamp": time.Now().Format(time.RFC3339),
	}
	if h.store != nil {
		resp["db_stats"] = h.store.Stats()
		if pragmas, err := h.store.Pragmas(c.Request.Context()); err == nil {
			resp["pragmas"] = pragmas
		}
	}

	c.JSON(http.StatusOK, resp)
}

// RecalculateRequestVO 考勤重算请求模型
type RecalculateRequestVO struct {
	StartDate   string `json:"start_date" form:"startDate"`
	EndDate     string `json:"end_date" form:"endDate"`
	EmployeeNo  string `json:"employee_no" form:"employeeNo"`
	FactoryName string `json:"factory_name" form:"factoryName"`
}

// Recalculate 触发高速考勤重算接口
func (h *Handler) Recalculate(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	var reqVO RecalculateRequestVO
	if c.Request.Method == http.MethodPost {
		_ = c.ShouldBindJSON(&reqVO)
	}
	if reqVO.StartDate == "" {
		_ = c.ShouldBindQuery(&reqVO)
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	var startDate, endDate time.Time
	var err error

	if reqVO.StartDate != "" {
		startDate, err = time.ParseInLocation("2006-01-02", reqVO.StartDate, loc)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "startDate 格式错误，需为 YYYY-MM-DD"})
			return
		}
	} else {
		// 默认当日
		now := time.Now().In(loc)
		startDate = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	}

	if reqVO.EndDate != "" {
		endDate, err = time.ParseInLocation("2006-01-02", reqVO.EndDate, loc)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "endDate 格式错误，需为 YYYY-MM-DD"})
			return
		}
	} else {
		endDate = startDate
	}

	result, err := h.useCase.Recalculate(c.Request.Context(), attendance.RecalculateRequest{
		TenantID:    tenantID,
		StartDate:   startDate,
		EndDate:     endDate,
		EmployeeNo:  reqVO.EmployeeNo,
		FactoryName: reqVO.FactoryName,
	})

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"code": 500,
			"msg":  "重算执行失败: " + err.Error(),
			"data": nil,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "考勤状态机高速重算执行成功",
		"data": gin.H{
			"processed_employees": result.ProcessedEmployees,
			"calculated_days":     result.CalculatedDays,
			"saved_records":       result.SavedRecords,
			"elapsed_time_ms":     float64(result.ElapsedTime.Nanoseconds()) / 1e6,
			"message":             result.Message,
		},
	})
}
