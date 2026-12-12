package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/adapters/repositories"
	"yw-attendance-engine/internal/domain/attendance"
	"yw-attendance-engine/internal/domain/system"
)

func setupHTTPTestEnv(t *testing.T) (*db.Store, *db.HotCache, *gin.Engine, *AttendanceUIHandler, *InfraHandler, *hikvision.Service) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctx := context.Background()

	dbPath := filepath.Join(t.TempDir(), "http_integ.db")
	store, err := db.OpenSQLite(dbPath, 4, db.DefaultMmapSize, db.DefaultCacheSizeKiB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.ApplyMigrations(ctx))

	cache := db.NewHotCache(store)
	attRepo := repositories.NewSQLiteAttendanceRepo(store)
	svc := attendance.NewService(attRepo, attRepo, attRepo, attRepo)
	svc.SetLeaveRepo(attRepo)

	hikSvc := hikvision.NewService(store, cache, svc)
	t.Cleanup(func() {
		drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		hikSvc.Shutdown(drainCtx)
	})

	attUI := NewAttendanceUIHandler(store, svc, hikSvc)
	infra := NewInfraHandler(cache, store)

	r := gin.New()
	r.Use(TenantMiddleware())
	attUI.RegisterRoutes(r)
	infra.RegisterRoutes(r)

	return store, cache, r, attUI, infra, hikSvc
}

func TestAttendanceUI_MonthPayrollAndCloseMonth(t *testing.T) {
	store, _, router, _, _, _ := setupHTTPTestEnv(t)
	ctx := context.Background()

	// Seed daily summaries & raw records for a historical month (2025-11)
	_, err := store.ExecWrite(ctx, `
		INSERT INTO attendance_daily_summary (tenant_id, attendance_date, employee_no, employee_name, factory_name, dept_name, shift_code, actual_work_hours, status, deleted)
		VALUES
		(1, '2025-11-03', '2001', '李四', '新和厂区', '模具部', 'DAY_SHIFT', 11.0, 0, 0),
		(1, '2025-11-04', '2001', '李四', '新和厂区', '模具部', 'DAY_SHIFT', 10.5, 0, 0)`)
	require.NoError(t, err)

	_, err = store.ExecWrite(ctx, `
		INSERT INTO attendance_raw_record (tenant_id, employee_no, employee_name, factory_name, punch_time, device_sn, deleted)
		VALUES (1, '2001', '李四', '新和厂区', '2025-11-03 08:00:00', 'DEV01', 0)`)
	require.NoError(t, err)

	// 1. MonthPayrollSummary
	req := httptest.NewRequest(http.MethodGet, "/admin-api/attendance/daily-summary/month-payroll-summary?year=2025&month=11&factoryName=新和厂区", nil)
	req.Header.Set("tenant-id", "1")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var payrollResp struct {
		Code int `json:"code"`
		Data []struct {
			EmployeeNo     string  `json:"employeeNo"`
			TotalWorkHours float64 `json:"totalWorkHours"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payrollResp))
	require.Equal(t, 0, payrollResp.Code)
	require.Len(t, payrollResp.Data, 1)
	require.Equal(t, "2001", payrollResp.Data[0].EmployeeNo)
	require.Equal(t, 21.5, payrollResp.Data[0].TotalWorkHours)

	// 2. CloseMonth -> purges raw records, preserves summary & inserts close record
	closeBody := []byte(`{"yearMonth":"2025-11","factoryName":"新和厂区","remark":"测试封档"}`)
	closeReq := httptest.NewRequest(http.MethodPost, "/admin-api/attendance/month-close/close", bytes.NewReader(closeBody))
	closeReq.Header.Set("tenant-id", "1")
	closeReq.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, closeReq)
	require.Equal(t, http.StatusOK, w2.Code)

	var closeResp struct {
		Code int `json:"code"`
		Data struct {
			YearMonth       string `json:"yearMonth"`
			PurgedRawCount  int64  `json:"purgedRawCount"`
			SummaryCount    int    `json:"summaryCount"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &closeResp))
	require.Equal(t, 0, closeResp.Code)
	require.Equal(t, "2025-11", closeResp.Data.YearMonth)
	require.Equal(t, int64(1), closeResp.Data.PurgedRawCount)
	require.Equal(t, 2, closeResp.Data.SummaryCount)

	// 3. ListMonthCloses returns the closed record
	listReq := httptest.NewRequest(http.MethodGet, "/admin-api/attendance/month-close/list?factoryName=新和厂区", nil)
	listReq.Header.Set("tenant-id", "1")
	w3 := httptest.NewRecorder()
	router.ServeHTTP(w3, listReq)
	require.Equal(t, http.StatusOK, w3.Code)
	require.Contains(t, w3.Body.String(), "2025-11")
}

func TestHikvision_RecalibrateDeviceRecordsSQLite(t *testing.T) {
	store, _, _, _, _, hikSvc := setupHTTPTestEnv(t)
	ctx := context.Background()

	_, err := store.ExecWrite(ctx, `
		INSERT INTO attendance_device (tenant_id, name, device_sn, channel_no, factory_name, status, calibration_mode, time_offset_seconds, deleted)
		VALUES (1, '新和门禁1', 'SN_CALIB_1', 1, '新和厂区', 0, 'MANUAL', 120, 0)`)
	require.NoError(t, err)

	_, err = store.ExecWrite(ctx, `
		INSERT INTO attendance_raw_record (tenant_id, employee_no, employee_name, factory_name, punch_time, device_sn, deleted)
		VALUES (1, '3001', '王五', '新和厂区', '2026-04-10 07:58:00', 'SN_CALIB_1', 0)`)
	require.NoError(t, err)

	loc := db.ShanghaiLoc()
	targetDate := time.Date(2026, 4, 10, 0, 0, 0, 0, loc)
	affected, err := hikSvc.RecalibrateDeviceRecords(ctx, 1, "SN_CALIB_1", targetDate, targetDate)
	require.NoError(t, err)
	require.Equal(t, int64(1), affected)

	var shiftedPunch string
	var offset int
	err = store.ReadDB.QueryRowContext(ctx, `
		SELECT punch_time, calibration_offset_seconds FROM attendance_raw_record
		WHERE tenant_id = 1 AND device_sn = 'SN_CALIB_1'`).Scan(&shiftedPunch, &offset)
	require.NoError(t, err)
	require.Equal(t, 120, offset)
	require.Equal(t, "2026-04-10 08:00:00", shiftedPunch)
}

func TestFilterOutCRMMenus(t *testing.T) {
	menus := []system.Menu{
		{ID: 1, ParentID: 0, Name: "智能考勤", Path: "/attendance", Component: "attendance/index", Permission: ""},
		{ID: 2, ParentID: 1, Name: "每日考勤", Path: "daily", Permission: "attendance:daily:query"},
		{ID: 10, ParentID: 0, Name: "CRM系统", Path: "/crm", Component: "Layout", Permission: ""},
		{ID: 11, ParentID: 10, Name: "客户管理", Path: "customer", Component: "crm/customer/index", Permission: "crm:customer:query"},
		{ID: 12, ParentID: 11, Name: "客户新增", Path: "", Permission: "any:perm"}, // Child without "crm" in fields, must be removed transitively
		{ID: 20, ParentID: 0, Name: "基础设施", Path: "/infra", Permission: ""},
	}

	filtered := filterOutCRMMenus(menus)
	require.Len(t, filtered, 3)
	for _, m := range filtered {
		require.NotEqual(t, int64(10), m.ID)
		require.NotEqual(t, int64(11), m.ID)
		require.NotEqual(t, int64(12), m.ID)
	}
}

func TestInfraJob_CRUDAndExecutionLogSQLite(t *testing.T) {
	_, _, router, _, infra, _ := setupHTTPTestEnv(t)

	infra.RegisterJobHandler("testEchoJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		return "echo:" + param, nil
	})

	// 1. Create job
	createBody := []byte(`{"name":"测试任务","handlerName":"testEchoJob","handlerParam":"ok","cronExpression":"0 0 8 * * ?"}`)
	req := httptest.NewRequest(http.MethodPost, "/admin-api/infra/job/create", bytes.NewReader(createBody))
	req.Header.Set("tenant-id", "1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var createResp struct {
		Code int   `json:"code"`
		Data int64 `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &createResp))
	require.Equal(t, 0, createResp.Code)
	require.Greater(t, createResp.Data, int64(0))
	jobIDStr := strconv.FormatInt(createResp.Data, 10)

	// 2. Page jobs (includes seeded jobs + testEchoJob)
	pageReq := httptest.NewRequest(http.MethodGet, "/admin-api/infra/job/page?handlerName=testEchoJob", nil)
	pageReq.Header.Set("tenant-id", "1")
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, pageReq)
	require.Equal(t, http.StatusOK, w2.Code)
	require.Contains(t, w2.Body.String(), "testEchoJob")

	// 3. Update status
	stReq := httptest.NewRequest(http.MethodPut, "/admin-api/infra/job/update-status?id="+jobIDStr+"&status=2", nil)
	stReq.Header.Set("tenant-id", "1")
	w3 := httptest.NewRecorder()
	router.ServeHTTP(w3, stReq)
	require.Equal(t, http.StatusOK, w3.Code)

	// 4. Execute synchronously and inspect job-log page
	infra.executeInfraJob(context.Background(), createResp.Data, "testEchoJob", "hello")
	logReq := httptest.NewRequest(http.MethodGet, "/admin-api/infra/job-log/page?jobId="+jobIDStr, nil)
	logReq.Header.Set("tenant-id", "1")
	w4 := httptest.NewRecorder()
	router.ServeHTTP(w4, logReq)
	require.Equal(t, http.StatusOK, w4.Code)
	require.Contains(t, w4.Body.String(), "echo:hello")

	// 5. Delete job
	delReq := httptest.NewRequest(http.MethodDelete, "/admin-api/infra/job/delete?id="+jobIDStr, nil)
	delReq.Header.Set("tenant-id", "1")
	w5 := httptest.NewRecorder()
	router.ServeHTTP(w5, delReq)
	require.Equal(t, http.StatusOK, w5.Code)
}
