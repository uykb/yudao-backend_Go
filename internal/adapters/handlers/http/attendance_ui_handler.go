package http

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/domain/attendance"
)

// AttendanceUIHandler 考勤前端完整页面接口与 Excel 导出处理器
type AttendanceUIHandler struct {
	db         *sql.DB
	useCase    attendance.UseCase
	hikService *hikvision.Service
}

func NewAttendanceUIHandler(db *sql.DB, useCase attendance.UseCase, hikService *hikvision.Service) *AttendanceUIHandler {
	return &AttendanceUIHandler{db: db, useCase: useCase, hikService: hikService}
}

func (h *AttendanceUIHandler) RegisterRoutes(r *gin.Engine) {
	att := r.Group("/admin-api/attendance")
	{
		summary := att.Group("/daily-summary")
		{
			summary.GET("/page", h.PageDailySummary)
			summary.POST("/recalculate", h.RecalculateTrigger)
			summary.GET("/export-excel", h.ExportExcel)
			summary.GET("/month-payroll-summary", h.MonthPayrollSummary)
			summary.PUT("/manual-modify", h.ManualModify)
		}
		att.GET("/raw-record/page", h.PageRawRecord)

		emp := att.Group("/employee")
		{
			emp.GET("/page", h.PageEmployee)
			emp.GET("/list-active", h.ListActiveEmployees)
			emp.GET("/get", h.GetEmployee)
			emp.POST("/create", h.CreateEmployee)
			emp.PUT("/update", h.UpdateEmployee)
			emp.DELETE("/delete", h.DeleteEmployee)
			emp.POST("/sync-hikvision", h.SyncEmployeeToHikvision)
			emp.POST("/batch-sync-hikvision", h.BatchSyncEmployeeToHikvision)
			emp.POST("/sync-hrm", h.SyncAllToHRM)
		}

		att.GET("/shift-rule/list", h.ListShiftRules)
		att.PUT("/shift-rule/update", h.UpdateShiftRule)

		dev := att.Group("/device-config")
		{
			dev.GET("/page", h.PageDeviceConfig)
			dev.GET("/get", h.GetDeviceConfig)
			dev.POST("/create", h.CreateDeviceConfig)
			dev.PUT("/update", h.UpdateDeviceConfig)
			dev.DELETE("/delete", h.DeleteDeviceConfig)
			dev.POST("/sync-from-records", h.SyncDevicesFromRecords)
		}

		hik := att.Group("/hikvision-config")
		{
			hik.GET("/get", h.GetHikvisionConfig)
			hik.GET("/list", h.ListHikvisionConfigs)
			hik.PUT("/save", h.SaveHikvisionConfig)
			hik.POST("/test-connection", h.TestHikvisionConnection)
			hik.POST("/sync-raw-records", h.SyncHikvisionRawRecords)
		}

		att.GET("/device/hik-push", h.HikPushVerify)
		att.POST("/device/hik-push", h.HikPushReceive)
		att.GET("/device/webhook", h.HikPushVerify)
		att.POST("/device/webhook", h.HikPushReceive)
	}

	// 兼容不带 /admin-api 前缀的海康回调路径
	r.GET("/attendance/device/hik-push", h.HikPushVerify)
	r.POST("/attendance/device/hik-push", h.HikPushReceive)
	r.GET("/attendance/device/webhook", h.HikPushVerify)
	r.POST("/attendance/device/webhook", h.HikPushReceive)

	// HRM 人力资源融合路由组 (对接已整合的考勤/员工菜单)
	hrm := r.Group("/admin-api/hrm")
	{
		hrm.GET("/employee/page", h.PageHrmEmployee)
		hrm.GET("/attendance/statistics/month-record-page", h.MonthRecordPage)
		hrm.GET("/attendance/statistics/month-record-export-excel", h.ExportExcel)
		hrm.GET("/attendance/clock/page", h.PageRawRecord)
		hrm.GET("/attendance/leave/page", h.PageHrmLeave)
		hrm.GET("/attendance/shift/page", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": []gin.H{}, "total": 0}})
		})
		hrm.GET("/attendance/group/page", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": []gin.H{}, "total": 0}})
		})
		hrm.GET("/attendance/rule/page", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": []gin.H{}, "total": 0}})
		})
	}
}

func getTenantID(c *gin.Context) int64 {
	tid := c.GetInt64("tenant_id")
	if tid <= 0 {
		tid = 1
	}
	return tid
}

func getQueryDateRange(c *gin.Context) (string, string) {
	sd := c.Query("startDate")
	if sd == "" {
		sd = c.Query("dateRange[0]")
	}
	ed := c.Query("endDate")
	if ed == "" {
		ed = c.Query("dateRange[1]")
	}
	if arr := c.QueryArray("dateRange"); len(arr) >= 2 {
		if sd == "" {
			sd = arr[0]
		}
		if ed == "" {
			ed = arr[1]
		}
	}
	if arr := c.QueryArray("dateRange[]"); len(arr) >= 2 {
		if sd == "" {
			sd = arr[0]
		}
		if ed == "" {
			ed = arr[1]
		}
	}
	return sd, ed
}

func (h *AttendanceUIHandler) PageDailySummary(c *gin.Context) {
	tenantID := getTenantID(c)

	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	empNo := strings.TrimSpace(c.Query("employeeNo"))
	empName := strings.TrimSpace(c.Query("employeeName"))
	factory := strings.TrimSpace(c.Query("factoryName"))
	shiftCode := strings.TrimSpace(c.Query("shiftCode"))
	attDate := strings.TrimSpace(c.Query("attendanceDate"))
	startDate, endDate := getQueryDateRange(c)
	statusStr := strings.TrimSpace(c.Query("status"))

	where := "WHERE tenant_id = $1 AND deleted = false"
	args := []interface{}{tenantID}
	argIdx := 2

	if empNo != "" {
		where += fmt.Sprintf(" AND employee_no = $%d", argIdx)
		args = append(args, empNo)
		argIdx++
	}
	if empName != "" {
		where += fmt.Sprintf(" AND employee_name LIKE $%d", argIdx)
		args = append(args, "%"+empName+"%")
		argIdx++
	}
	if factory != "" {
		if strings.Contains(factory, "鳌头") {
			where += fmt.Sprintf(" AND factory_name LIKE $%d", argIdx)
			args = append(args, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			where += fmt.Sprintf(" AND factory_name LIKE $%d", argIdx)
			args = append(args, "%新和%")
		} else {
			where += fmt.Sprintf(" AND factory_name = $%d", argIdx)
			args = append(args, factory)
		}
		argIdx++
	}
	if shiftCode != "" {
		where += fmt.Sprintf(" AND shift_code = $%d", argIdx)
		args = append(args, shiftCode)
		argIdx++
	}
	if attDate != "" {
		where += fmt.Sprintf(" AND attendance_date = $%d::date", argIdx)
		args = append(args, attDate)
		argIdx++
	}
	if startDate != "" {
		where += fmt.Sprintf(" AND attendance_date >= $%d::date", argIdx)
		args = append(args, startDate)
		argIdx++
	}
	if endDate != "" {
		where += fmt.Sprintf(" AND attendance_date <= $%d::date", argIdx)
		args = append(args, endDate)
		argIdx++
	}
	if statusStr != "" {
		if st, err := strconv.Atoi(statusStr); err == nil {
			if st == -1 {
				where += " AND status IN (1,2,3,4,5,6)"
			} else {
				where += fmt.Sprintf(" AND status = $%d", argIdx)
				args = append(args, st)
				argIdx++
			}
		}
	}

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM attendance_daily_summary "+where, args...).Scan(&total)

	query := fmt.Sprintf(`SELECT id, attendance_date::text, employee_no, employee_name, factory_name, COALESCE(dept_name,''),
                                 COALESCE(shift_code,''), clock_in_time, clock_out_time, COALESCE(clock_in_device,''),
                                 COALESCE(clock_out_device,''), actual_work_hours, status, late_minutes, early_minutes,
                                 is_manual_modified, COALESCE(modify_reason,'')
                          FROM attendance_daily_summary %s
                          ORDER BY attendance_date DESC, id DESC
                          LIMIT $%d OFFSET $%d`, where, argIdx, argIdx+1)
	args = append(args, pageSize, offset)

	rows, err := h.db.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var dateStr, eNo, eName, fName, dName, sCode, inDev, outDev, mReason string
		var cIn, cOut sql.NullTime
		var hours float64
		var status, late, early int
		var manual bool

		if err := rows.Scan(&id, &dateStr, &eNo, &eName, &fName, &dName, &sCode, &cIn, &cOut, &inDev, &outDev, &hours, &status, &late, &early, &manual, &mReason); err == nil {
			item := gin.H{
				"id":               id,
				"attendanceDate":   dateStr,
				"employeeNo":       eNo,
				"employeeName":     eName,
				"factoryName":      fName,
				"deptName":         dName,
				"shiftCode":        sCode,
				"clockInDevice":    inDev,
				"clockOutDevice":   outDev,
				"actualWorkHours":  hours,
				"status":           status,
				"lateMinutes":      late,
				"earlyMinutes":     early,
				"isManualModified": manual,
				"modifyReason":     mReason,
			}
			if cIn.Valid {
				item["clockInTime"] = cIn.Time.Format("2006-01-02 15:04:05")
			}
			if cOut.Valid {
				item["clockOutTime"] = cOut.Time.Format("2006-01-02 15:04:05")
			}
			list = append(list, item)
		}
	}
	if list == nil {
		list = []gin.H{}
	}

	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *AttendanceUIHandler) RecalculateTrigger(c *gin.Context) {
	tenantID := getTenantID(c)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	now := time.Now().In(loc)

	defaultStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
	defaultEnd := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)

	var reqVO struct {
		StartDate   string `json:"startDate"`
		EndDate     string `json:"endDate"`
		TargetDate  string `json:"targetDate"`
		Month       string `json:"month"`
		EmployeeNo  string `json:"employeeNo"`
		FactoryName string `json:"factoryName"`
	}
	_ = c.ShouldBindJSON(&reqVO)

	sd := c.DefaultQuery("startDate", reqVO.StartDate)
	ed := c.DefaultQuery("endDate", reqVO.EndDate)
	td := c.DefaultQuery("targetDate", reqVO.TargetDate)
	month := c.DefaultQuery("month", reqVO.Month)
	empNo := c.DefaultQuery("employeeNo", reqVO.EmployeeNo)
	factory := c.DefaultQuery("factoryName", reqVO.FactoryName)

	startDate := defaultStart
	endDate := defaultEnd

	if td != "" {
		if parsed, err := time.ParseInLocation("2006-01-02", td, loc); err == nil {
			startDate = parsed
			endDate = parsed
		}
	} else if month != "" {
		if parsed, err := time.ParseInLocation("2006-01", month, loc); err == nil {
			startDate = time.Date(parsed.Year(), parsed.Month(), 1, 0, 0, 0, 0, loc)
			endDate = startDate.AddDate(0, 1, -1)
		}
	} else {
		if sd != "" {
			if parsed, err := time.ParseInLocation("2006-01-02", sd, loc); err == nil {
				startDate = parsed
			}
		}
		if ed != "" {
			if parsed, err := time.ParseInLocation("2006-01-02", ed, loc); err == nil {
				endDate = parsed
			}
		}
	}

	// 若重算包含最近48小时内日期，先顺手补拉一次海康云端流水，防止遗漏推送
	if h.hikService != nil && !endDate.Before(now.AddDate(0, 0, -3)) {
		pullStart := startDate
		if pullStart.Before(now.AddDate(0, 0, -7)) {
			pullStart = now.AddDate(0, 0, -3)
		}
		_, _ = h.hikService.PullAndCompensateRawRecords(c.Request.Context(), tenantID, pullStart, endDate, empNo, "", factory)
	}

	res, err := h.useCase.Recalculate(c.Request.Context(), attendance.RecalculateRequest{
		TenantID:    tenantID,
		StartDate:   startDate,
		EndDate:     endDate,
		EmployeeNo:  empNo,
		FactoryName: factory,
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}

	// 同步标记已匹配的原始打卡流水为已匹配 (1)
	_, _ = h.db.ExecContext(context.Background(), `
		UPDATE attendance_raw_record
		SET process_status = 1, update_time = NOW()
		WHERE tenant_id = $1 AND deleted = false AND process_status = 0
		  AND employee_no IS NOT NULL AND employee_no != ''
		  AND punch_time >= $2::timestamp AND punch_time <= $3::timestamp`,
		tenantID, startDate.Format("2006-01-02 00:00:00"), endDate.AddDate(0, 0, 1).Format("2006-01-02 23:59:59"))

	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": res.Message, "data": res})
}

// ExportExcel 使用 Go excelize 毫秒级生成考勤月度矩阵 + 出勤逐日流水明细双 Sheet 企业级标准 Excel
func (h *AttendanceUIHandler) ExportExcel(c *gin.Context) {
	h.ExportAttendanceMatrixExcel(c)
}

func (h *AttendanceUIHandler) PageRawRecord(c *gin.Context) {
	tenantID := getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	deviceSn := strings.TrimSpace(c.Query("deviceSn"))
	factory := strings.TrimSpace(c.Query("factoryName"))
	empNo := strings.TrimSpace(c.Query("employeeNo"))
	directionStr := strings.TrimSpace(c.Query("direction"))
	procStatusStr := strings.TrimSpace(c.Query("processStatus"))
	startDate, endDate := getQueryDateRange(c)

	where := "WHERE tenant_id = $1 AND deleted = false"
	args := []interface{}{tenantID}
	argIdx := 2

	if deviceSn != "" {
		where += fmt.Sprintf(" AND device_sn LIKE $%d", argIdx)
		args = append(args, "%"+deviceSn+"%")
		argIdx++
	}
	if factory != "" {
		if strings.Contains(factory, "鳌头") {
			where += fmt.Sprintf(" AND factory_name LIKE $%d", argIdx)
			args = append(args, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			where += fmt.Sprintf(" AND factory_name LIKE $%d", argIdx)
			args = append(args, "%新和%")
		} else {
			where += fmt.Sprintf(" AND factory_name = $%d", argIdx)
			args = append(args, factory)
		}
		argIdx++
	}
	if empNo != "" {
		where += fmt.Sprintf(" AND employee_no = $%d", argIdx)
		args = append(args, empNo)
		argIdx++
	}
	if directionStr != "" {
		if dir, err := strconv.Atoi(directionStr); err == nil {
			where += fmt.Sprintf(" AND direction = $%d", argIdx)
			args = append(args, dir)
			argIdx++
		}
	}
	if procStatusStr != "" {
		if ps, err := strconv.Atoi(procStatusStr); err == nil {
			where += fmt.Sprintf(" AND process_status = $%d", argIdx)
			args = append(args, ps)
			argIdx++
		}
	}
	if startDate != "" {
		where += fmt.Sprintf(" AND punch_time >= $%d::timestamp", argIdx)
		args = append(args, startDate+" 00:00:00")
		argIdx++
	}
	if endDate != "" {
		where += fmt.Sprintf(" AND punch_time <= $%d::timestamp", argIdx)
		args = append(args, endDate+" 23:59:59")
		argIdx++
	}

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM attendance_raw_record "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT id, COALESCE(device_sn,''), COALESCE(channel_no,1), COALESCE(direction,0),
		       COALESCE(employee_no,''), COALESCE(employee_name,''), COALESCE(factory_name,'新和厂区'),
		       COALESCE(card_number,''), punch_time, COALESCE(verify_mode,'FACE'),
		       COALESCE(source_type,'HIKVISION'), COALESCE(process_status,0),
		       COALESCE(access_type,2), COALESCE(auth_result,1), COALESCE(sec_msg_code,''), COALESCE(raw_payload,'')
		FROM attendance_raw_record
		%s
		ORDER BY punch_time DESC, id DESC
		LIMIT $%d OFFSET $%d`, where, argIdx, argIdx+1)
	args = append(args, pageSize, offset)

	rows, err := h.db.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var ch, dir, ps, accType, authRes int
		var dev, eNo, eName, fName, card, mode, src, secCode, rawPayload string
		var pt time.Time
		if err := rows.Scan(&id, &dev, &ch, &dir, &eNo, &eName, &fName, &card, &pt, &mode, &src, &ps, &accType, &authRes, &secCode, &rawPayload); err == nil {
			list = append(list, gin.H{
				"id":            id,
				"deviceSn":      dev,
				"channelNo":     ch,
				"direction":     dir,
				"employeeNo":    eNo,
				"employeeName":  eName,
				"factoryName":   fName,
				"cardNumber":    card,
				"punchTime":     pt.Format("2006-01-02 15:04:05"),
				"verifyMode":    mode,
				"sourceType":    src,
				"processStatus": ps,
				"accessType":    accType,
				"authResult":    authRes,
				"secMsgCode":    secCode,
				"rawPayload":    rawPayload,
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *AttendanceUIHandler) ListShiftRules(c *gin.Context) {
	tenantID := getTenantID(c)
	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT id, shift_code, shift_name, start_time::text, end_time::text, is_cross_day,
		       COALESCE(clock_in_window_start::text,''), COALESCE(clock_in_window_end::text,''),
		       COALESCE(clock_out_window_start::text,''), COALESCE(clock_out_window_end::text,''),
		       late_tolerance_minutes, early_tolerance_minutes, standard_work_hours, status, COALESCE(remark,'')
		FROM attendance_shift_rule WHERE tenant_id = $1 AND deleted = false ORDER BY id ASC`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var code, name, st, et, inStart, inEnd, outStart, outEnd, remark string
		var cross bool
		var lateTol, earlyTol, status int
		var hrs float64
		if err := rows.Scan(&id, &code, &name, &st, &et, &cross, &inStart, &inEnd, &outStart, &outEnd, &lateTol, &earlyTol, &hrs, &status, &remark); err == nil {
			list = append(list, gin.H{
				"id":                    id,
				"shiftCode":             code,
				"shiftName":             name,
				"startTime":             st,
				"endTime":               et,
				"isCrossDay":            cross,
				"clockInWindowStart":    inStart,
				"clockInWindowEnd":      inEnd,
				"clockOutWindowStart":   outStart,
				"clockOutWindowEnd":     outEnd,
				"lateToleranceMinutes":  lateTol,
				"earlyToleranceMinutes": earlyTol,
				"standardWorkHours":     hrs,
				"status":                status,
				"remark":                remark,
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *AttendanceUIHandler) UpdateShiftRule(c *gin.Context) {
	var req struct {
		ID                    int64   `json:"id"`
		ShiftName             string  `json:"shiftName"`
		StartTime             string  `json:"startTime"`
		EndTime               string  `json:"endTime"`
		ClockInWindowStart    string  `json:"clockInWindowStart"`
		ClockInWindowEnd      string  `json:"clockInWindowEnd"`
		ClockOutWindowStart   string  `json:"clockOutWindowStart"`
		ClockOutWindowEnd     string  `json:"clockOutWindowEnd"`
		LateToleranceMinutes  int     `json:"lateToleranceMinutes"`
		EarlyToleranceMinutes int     `json:"earlyToleranceMinutes"`
		StandardWorkHours     float64 `json:"standardWorkHours"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数无效", "data": false})
		return
	}
	_, err := h.db.ExecContext(c.Request.Context(), `
		UPDATE attendance_shift_rule
		SET shift_name=$1, start_time=$2::time, end_time=$3::time,
		    clock_in_window_start=NULLIF($4,'')::time, clock_in_window_end=NULLIF($5,'')::time,
		    clock_out_window_start=NULLIF($6,'')::time, clock_out_window_end=NULLIF($7,'')::time,
		    late_tolerance_minutes=$8, early_tolerance_minutes=$9, standard_work_hours=$10, update_time=NOW()
		WHERE id=$11`,
		req.ShiftName, req.StartTime, req.EndTime, req.ClockInWindowStart, req.ClockInWindowEnd,
		req.ClockOutWindowStart, req.ClockOutWindowEnd, req.LateToleranceMinutes, req.EarlyToleranceMinutes,
		req.StandardWorkHours, req.ID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) MonthPayrollSummary(c *gin.Context) {
	tenantID := getTenantID(c)
	year, month := parseYearMonth(c)
	factory := strings.TrimSpace(c.Query("factoryName"))

	startDate := fmt.Sprintf("%04d-%02d-01", year, month)
	endDate := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.Local).Format("2006-01-02")

	where := "WHERE tenant_id = $1 AND deleted = false AND attendance_date >= $2::date AND attendance_date <= $3::date"
	args := []interface{}{tenantID, startDate, endDate}
	if factory != "" {
		where += " AND factory_name = $4"
		args = append(args, factory)
	}

	query := fmt.Sprintf(`
		SELECT employee_no, employee_name, factory_name, COALESCE(dept_name,''),
		       COUNT(*) AS attend_days,
		       COUNT(CASE WHEN status IN (0,1,2,3) OR actual_work_hours > 0 THEN 1 END) AS actual_days,
		       COALESCE(SUM(actual_work_hours), 0) AS total_hours,
		       COALESCE(SUM(CASE WHEN shift_code = 'DAY_SHIFT' THEN actual_work_hours ELSE 0 END), 0) AS day_hours,
		       COALESCE(SUM(CASE WHEN shift_code = 'NIGHT_SHIFT' THEN actual_work_hours ELSE 0 END), 0) AS night_hours,
		       COUNT(CASE WHEN shift_code = 'NIGHT_SHIFT' AND (status IN (0,1,2,3) OR actual_work_hours > 0) THEN 1 END) AS night_days,
		       COALESCE(SUM(CASE WHEN EXTRACT(ISODOW FROM attendance_date) IN (6,7) THEN actual_work_hours ELSE 0 END), 0) AS weekend_hours,
		       COALESCE(SUM(late_minutes), 0) AS late_minutes,
		       COUNT(CASE WHEN late_minutes > 0 THEN 1 END) AS late_count,
		       COALESCE(SUM(early_minutes), 0) AS early_minutes,
		       COUNT(CASE WHEN early_minutes > 0 THEN 1 END) AS early_count,
		       COUNT(CASE WHEN status IN (4,5) THEN 1 END) AS misscard_count,
		       COUNT(CASE WHEN status = 6 THEN 1 END) AS absent_days,
		       COUNT(CASE WHEN status = 7 THEN 1 END) AS leave_days
		FROM attendance_daily_summary
		%s
		GROUP BY employee_no, employee_name, factory_name, dept_name
		ORDER BY factory_name ASC, employee_no ASC`, where)

	rows, err := h.db.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var eNo, eName, fName, dName string
		var attendDays, actualDays, nightDays, lateMin, lateCnt, earlyMin, earlyCnt, misscardCnt, absentDays, leaveDays int
		var totalHrs, dayHrs, nightHrs, weekendHrs float64
		if err := rows.Scan(&eNo, &eName, &fName, &dName, &attendDays, &actualDays, &totalHrs, &dayHrs, &nightHrs, &nightDays, &weekendHrs,
			&lateMin, &lateCnt, &earlyMin, &earlyCnt, &misscardCnt, &absentDays, &leaveDays); err == nil {
			list = append(list, gin.H{
				"employeeNo":           eNo,
				"employeeName":         eName,
				"factoryName":          fName,
				"deptName":             dName,
				"attendDays":           attendDays,
				"actualWorkDays":       actualDays,
				"attendanceDays":       actualDays,
				"totalWorkHours":       totalHrs,
				"dayShiftHours":        dayHrs,
				"nightShiftHours":      nightHrs,
				"nightShiftDays":       nightDays,
				"weekendOvertimeHours": weekendHrs,
				"lateMinutes":          lateMin,
				"lateCount":            lateCnt,
				"earlyMinutes":         earlyMin,
				"earlyCount":           earlyCnt,
				"misscardCount":        misscardCnt,
				"absentDays":           absentDays,
				"leaveDays":            leaveDays,
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *AttendanceUIHandler) MonthRecordPage(c *gin.Context) {
	tenantID := getTenantID(c)
	year, month := parseYearMonth(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	startDate := fmt.Sprintf("%04d-%02d-01", year, month)
	endDate := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.Local).Format("2006-01-02")

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), `
		SELECT COUNT(*) FROM (
			SELECT 1 FROM attendance_daily_summary
			WHERE tenant_id = $1 AND deleted = false AND attendance_date >= $2::date AND attendance_date <= $3::date
			GROUP BY employee_no, employee_name, factory_name, dept_name
		) t`, tenantID, startDate, endDate).Scan(&total)

	query := `
		SELECT employee_no, employee_name, factory_name, COALESCE(dept_name,''),
		       COUNT(*) AS attend_days,
		       COUNT(CASE WHEN status IN (0,1,2,3) OR actual_work_hours > 0 THEN 1 END) AS actual_days,
		       COALESCE(SUM(actual_work_hours), 0) AS total_hours,
		       COALESCE(SUM(late_minutes), 0) AS late_min,
		       COALESCE(SUM(early_minutes), 0) AS early_min,
		       COUNT(CASE WHEN status IN (4,5) THEN 1 END) AS misscard_count,
		       COUNT(CASE WHEN status = 6 THEN 1 END) AS absent_days,
		       COUNT(CASE WHEN status = 7 THEN 1 END) AS leave_days
		FROM attendance_daily_summary
		WHERE tenant_id = $1 AND deleted = false AND attendance_date >= $2::date AND attendance_date <= $3::date
		GROUP BY employee_no, employee_name, factory_name, dept_name
		ORDER BY factory_name ASC, employee_no ASC
		LIMIT $4 OFFSET $5`

	rows, err := h.db.QueryContext(c.Request.Context(), query, tenantID, startDate, endDate, pageSize, offset)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var eNo, eName, fName, dName string
		var attendDays, actualDays, lateMin, earlyMin, misscardCnt, absentDays, leaveDays int
		var totalHrs float64
		if err := rows.Scan(&eNo, &eName, &fName, &dName, &attendDays, &actualDays, &totalHrs, &lateMin, &earlyMin, &misscardCnt, &absentDays, &leaveDays); err == nil {
			fullAtt := attendDays > 0 && lateMin == 0 && earlyMin == 0 && misscardCnt == 0 && absentDays == 0 && leaveDays == 0
			list = append(list, gin.H{
				"employeeNo":          eNo,
				"jobNumber":           eNo,
				"employeeName":        eName,
				"factoryName":         fName,
				"deptName":            dName,
				"attendanceGroupName": fName + "两班倒班组",
				"attendDays":          attendDays,
				"actualDays":          actualDays,
				"attendanceDays":      actualDays,
				"totalWorkHours":      totalHrs,
				"lateMinute":          lateMin,
				"earlyMinute":         earlyMin,
				"misscardCount":       misscardCnt,
				"absenteeismDays":     absentDays,
				"leaveDays":           leaveDays,
				"fullAttendance":      fullAtt,
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *AttendanceUIHandler) PageHrmLeave(c *gin.Context) {
	tenantID := getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "20"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	offset := (pageNo - 1) * pageSize
	appStatus := strings.TrimSpace(c.Query("approvalStatus"))

	where := "WHERE l.tenant_id = $1 AND l.deleted = false"
	args := []interface{}{tenantID}
	argIdx := 2
	if appStatus != "" {
		if st, err := strconv.Atoi(appStatus); err == nil {
			where += fmt.Sprintf(" AND l.approval_status = $%d", argIdx)
			args = append(args, st)
			argIdx++
		}
	}

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM hrm_attendance_leave l "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT l.id, COALESCE(e.name,''), COALESCE(e.job_number,''), COALESCE(l.type,''),
		       l.start_time, l.end_time, COALESCE(l.day,0), l.approval_status, COALESCE(l.reason,''), COALESCE(l.remark,'')
		FROM hrm_attendance_leave l
		LEFT JOIN hrm_employee e ON l.employee_id = e.id
		%s
		ORDER BY l.id DESC
		LIMIT $%d OFFSET $%d`, where, argIdx, argIdx+1)
	args = append(args, pageSize, offset)

	rows, err := h.db.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": []gin.H{}, "total": 0}})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var empName, jobNo, lType, reason, remark string
		var st, et sql.NullTime
		var day float64
		var approvalStatus int
		if err := rows.Scan(&id, &empName, &jobNo, &lType, &st, &et, &day, &approvalStatus, &reason, &remark); err == nil {
			item := gin.H{
				"id":             id,
				"employeeName":   empName,
				"jobNumber":      jobNo,
				"type":           lType,
				"day":            day,
				"approvalStatus": approvalStatus,
				"reason":         reason,
				"remark":         remark,
			}
			if st.Valid {
				item["startTime"] = st.Time.Format("2006-01-02 15:04:05")
			}
			if et.Valid {
				item["endTime"] = et.Time.Format("2006-01-02 15:04:05")
			}
			list = append(list, item)
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *AttendanceUIHandler) ManualModify(c *gin.Context) {
	var req struct {
		ID              int64   `json:"id"`
		ShiftCode       string  `json:"shiftCode"`
		ClockInTime     string  `json:"clockInTime"`
		ClockOutTime    string  `json:"clockOutTime"`
		ActualWorkHours float64 `json:"actualWorkHours"`
		Status          int     `json:"status"`
		ModifyReason    string  `json:"modifyReason"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	_, err := h.db.ExecContext(c.Request.Context(), `
		UPDATE attendance_daily_summary
		SET actual_work_hours = $1,
		    status = $2,
		    modify_reason = $3,
		    shift_code = CASE WHEN $4 != '' THEN $4 ELSE shift_code END,
		    clock_in_time = CASE WHEN $5 != '' THEN $5::timestamp ELSE clock_in_time END,
		    clock_out_time = CASE WHEN $6 != '' THEN $6::timestamp ELSE clock_out_time END,
		    is_manual_modified = true,
		    modify_time = NOW(),
		    update_time = NOW()
		WHERE id = $7`,
		req.ActualWorkHours, req.Status, req.ModifyReason, req.ShiftCode, req.ClockInTime, req.ClockOutTime, req.ID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func parseYearMonth(c *gin.Context) (int, int) {
	now := time.Now()
	year, _ := strconv.Atoi(c.DefaultQuery("year", strconv.Itoa(now.Year())))
	month, _ := strconv.Atoi(c.DefaultQuery("month", strconv.Itoa(int(now.Month()))))
	if ym := c.Query("month"); len(ym) >= 7 && strings.Contains(ym, "-") {
		parts := strings.Split(ym, "-")
		if y, err := strconv.Atoi(parts[0]); err == nil && y > 2000 {
			year = y
		}
		if m, err := strconv.Atoi(parts[1]); err == nil && m >= 1 && m <= 12 {
			month = m
		}
	}
	return year, month
}
