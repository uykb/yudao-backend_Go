package http

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"

	"yw-attendance-engine/internal/domain/attendance"
)

// AttendanceUIHandler 考勤前端完整页面接口与 Excel 导出处理器
type AttendanceUIHandler struct {
	db      *sql.DB
	useCase attendance.UseCase
}

func NewAttendanceUIHandler(db *sql.DB, useCase attendance.UseCase) *AttendanceUIHandler {
	return &AttendanceUIHandler{db: db, useCase: useCase}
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
		att.GET("/employee/page", h.PageEmployee)
		att.GET("/employee/list-active", h.ListActiveEmployees)
		att.GET("/employee/get", h.GetEmployee)
		att.GET("/shift-rule/list", h.ListShiftRules)
		att.PUT("/shift-rule/update", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
		})
		att.GET("/device-config/page", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": []gin.H{}, "total": 0}})
		})
		att.GET("/hikvision-config/list", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": []gin.H{}})
		})
		att.GET("/hikvision-config/get", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": nil})
		})
	}

	// HRM 人力资源融合路由组 (对接已整合的考勤/员工菜单)
	hrm := r.Group("/admin-api/hrm")
	{
		hrm.GET("/employee/page", h.PageEmployee)
		hrm.GET("/attendance/statistics/month-record-page", h.MonthRecordPage)
		hrm.GET("/attendance/statistics/month-record-export-excel", h.ExportExcel)
		hrm.GET("/attendance/clock/page", h.PageRawRecord)
		hrm.GET("/attendance/leave/page", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": []gin.H{}, "total": 0}})
		})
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

func (h *AttendanceUIHandler) PageDailySummary(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	empNo := c.Query("employeeNo")
	empName := c.Query("employeeName")
	factory := c.Query("factoryName")
	attDate := c.Query("attendanceDate")
	startDate := c.Query("startDate")
	if startDate == "" {
		startDate = c.Query("dateRange[0]")
	}
	endDate := c.Query("endDate")
	if endDate == "" {
		endDate = c.Query("dateRange[1]")
	}
	statusStr := c.Query("status")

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
		where += fmt.Sprintf(" AND factory_name = $%d", argIdx)
		args = append(args, factory)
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
				where += " AND status != 0"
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
                                 COALESCE(clock_out_device,''), actual_work_hours, status, late_minutes, early_minutes, is_manual_modified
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
		var dateStr, eNo, eName, fName, dName, sCode, inDev, outDev string
		var cIn, cOut sql.NullTime
		var hours float64
		var status, late, early int
		var manual bool

		if err := rows.Scan(&id, &dateStr, &eNo, &eName, &fName, &dName, &sCode, &cIn, &cOut, &inDev, &outDev, &hours, &status, &late, &early, &manual); err == nil {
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
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	now := time.Now().In(loc)

	// 默认重算当月全周期 (1日至月末)
	defaultStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
	defaultEnd := defaultStart.AddDate(0, 1, -1)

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
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": res.Message, "data": res})
}

// ExportExcel 使用 Go excelize 毫秒级生成考勤月度矩阵 + 出勤逐日流水明细双 Sheet Excel
func (h *AttendanceUIHandler) ExportExcel(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	target := time.Now().In(loc)
	if attDate := c.Query("attendanceDate"); attDate != "" {
		if parsed, err := time.ParseInLocation("2006-01-02", attDate, loc); err == nil {
			target = parsed
		}
	}

	startDate := time.Date(target.Year(), target.Month(), 1, 0, 0, 0, 0, loc)
	endDate := startDate.AddDate(0, 1, -1)
	daysInMonth := endDate.Day()

	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT attendance_date::text, employee_no, employee_name, factory_name, COALESCE(dept_name,''),
		       COALESCE(shift_code,''), clock_in_time, clock_out_time, COALESCE(clock_in_device,''),
		       COALESCE(clock_out_device,''), actual_work_hours, status, late_minutes, early_minutes, is_manual_modified
		FROM attendance_daily_summary
		WHERE tenant_id = $1 AND deleted = false
		  AND attendance_date >= $2::date AND attendance_date <= $3::date
		ORDER BY attendance_date DESC, factory_name ASC, employee_no ASC`,
		tenantID, startDate.Format("2006-01-02"), endDate.Format("2006-01-02"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": err.Error()})
		return
	}
	defer rows.Close()

	type rowRec struct {
		Date, EmpNo, EmpName, Factory, Dept, Shift, InDev, OutDev string
		InTime, OutTime                                           sql.NullTime
		Hours                                                     float64
		Status, Late, Early                                       int
		Manual                                                    bool
	}
	var records []rowRec
	type empKey struct{ Factory, EmpNo string }
	empOrder := []empKey{}
	empMap := map[empKey]map[int]float64{}
	empMeta := map[empKey]rowRec{}

	for rows.Next() {
		var r rowRec
		if err := rows.Scan(&r.Date, &r.EmpNo, &r.EmpName, &r.Factory, &r.Dept, &r.Shift, &r.InTime, &r.OutTime, &r.InDev, &r.OutDev, &r.Hours, &r.Status, &r.Late, &r.Early, &r.Manual); err == nil {
			records = append(records, r)
			k := empKey{r.Factory, r.EmpNo}
			if _, ok := empMap[k]; !ok {
				empMap[k] = make(map[int]float64)
				empOrder = append(empOrder, k)
				empMeta[k] = r
			}
			if t, err := time.Parse("2006-01-02", r.Date); err == nil {
				empMap[k][t.Day()] = r.Hours
			}
		}
	}

	f := excelize.NewFile()
	sheet1 := fmt.Sprintf("%d月考勤", int(startDate.Month()))
	_ = f.SetSheetName("Sheet1", sheet1)

	// Sheet 1 表头
	headers1 := []interface{}{"厂区", "工号", "姓名", "部门"}
	for d := 1; d <= daysInMonth; d++ {
		headers1 = append(headers1, fmt.Sprintf("%d日", d))
	}
	headers1 = append(headers1, "合计工时")
	_ = f.SetSheetRow(sheet1, "A1", &headers1)

	for i, k := range empOrder {
		meta := empMeta[k]
		row := []interface{}{meta.Factory, meta.EmpNo, meta.EmpName, meta.Dept}
		var totalH float64
		for d := 1; d <= daysInMonth; d++ {
			hVal := empMap[k][d]
			totalH += hVal
			row = append(row, hVal)
		}
		row = append(row, totalH)
		cell, _ := excelize.CoordinatesToCellName(1, i+2)
		_ = f.SetSheetRow(sheet1, cell, &row)
	}

	// Sheet 2: 出勤逐日流水明细
	sheet2 := "出勤逐日流水明细"
	_, _ = f.NewSheet(sheet2)
	headers2 := []interface{}{"考勤日期", "厂区", "工号", "姓名", "部门", "班次", "有效工时", "考勤状态", "迟到(分)", "早退(分)", "上班打卡", "下班打卡", "上班设备", "下班设备", "人工修正"}
	_ = f.SetSheetRow(sheet2, "A1", &headers2)

	statusLabel := func(st int) string {
		switch st {
		case 0:
			return "正常"
		case 1, 10:
			return "迟到"
		case 2, 20:
			return "早退"
		case 3:
			return "迟到且早退"
		case 4, 40:
			return "缺上班卡"
		case 5, 50:
			return "缺下班卡"
		case 6, 30:
			return "旷工"
		case 7:
			return "请假"
		case 8, 60:
			return "休息"
		default:
			return "其他"
		}
	}

	for i, r := range records {
		inStr, outStr := "", ""
		if r.InTime.Valid {
			inStr = r.InTime.Time.Format("15:04:05")
		}
		if r.OutTime.Valid {
			outStr = r.OutTime.Time.Format("15:04:05")
		}
		shiftName := "白班"
		if r.Shift == "NIGHT_SHIFT" {
			shiftName = "晚班"
		}
		manualStr := "否"
		if r.Manual {
			manualStr = "是"
		}
		row := []interface{}{r.Date, r.Factory, r.EmpNo, r.EmpName, r.Dept, shiftName, r.Hours, statusLabel(r.Status), r.Late, r.Early, inStr, outStr, r.InDev, r.OutDev, manualStr}
		cell, _ := excelize.CoordinatesToCellName(1, i+2)
		_ = f.SetSheetRow(sheet2, cell, &row)
	}

	filename := url.QueryEscape(fmt.Sprintf("%d年%d月考勤报表.xlsx", startDate.Year(), int(startDate.Month())))
	c.Header("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	c.Header("Content-Disposition", "attachment; filename="+filename)
	_ = f.Write(c.Writer)
}

func (h *AttendanceUIHandler) PageRawRecord(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	offset := (pageNo - 1) * pageSize

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM attendance_raw_record WHERE tenant_id = $1 AND deleted = false", tenantID).Scan(&total)

	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT id, COALESCE(employee_no,''), COALESCE(employee_name,''), factory_name, COALESCE(device_sn,''), punch_time, COALESCE(verify_mode,'FACE')
		FROM attendance_raw_record
		WHERE tenant_id = $1 AND deleted = false
		ORDER BY punch_time DESC
		LIMIT $2 OFFSET $3`, tenantID, pageSize, offset)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var eNo, eName, fName, dev, mode string
		var pt time.Time
		if err := rows.Scan(&id, &eNo, &eName, &fName, &dev, &pt, &mode); err == nil {
			list = append(list, gin.H{
				"id":           id,
				"employeeNo":   eNo,
				"employeeName": eName,
				"factoryName":  fName,
				"deviceSn":     dev,
				"punchTime":    pt.Format("2006-01-02 15:04:05"),
				"verifyMode":   mode,
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *AttendanceUIHandler) PageEmployee(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	offset := (pageNo - 1) * pageSize

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM attendance_employee WHERE tenant_id = $1 AND deleted = false", tenantID).Scan(&total)

	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT id, employee_no, name, factory_name, COALESCE(dept_name,''), COALESCE(card_number,''), status, entry_date
		FROM attendance_employee
		WHERE tenant_id = $1 AND deleted = false
		ORDER BY id DESC
		LIMIT $2 OFFSET $3`, tenantID, pageSize, offset)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var eNo, name, fName, dName, card string
		var status int
		var entry sql.NullTime
		if err := rows.Scan(&id, &eNo, &name, &fName, &dName, &card, &status, &entry); err == nil {
			item := gin.H{
				"id":          id,
				"employeeNo":  eNo,
				"name":        name,
				"factoryName": fName,
				"deptName":    dName,
				"cardNumber":  card,
				"status":      status,
			}
			if entry.Valid {
				item["entryDate"] = entry.Time.Format("2006-01-02")
			}
			list = append(list, item)
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *AttendanceUIHandler) ListShiftRules(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}
	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT id, shift_code, shift_name, start_time::text, end_time::text, is_cross_day, standard_work_hours
		FROM attendance_shift_rule WHERE tenant_id = $1 AND deleted = false ORDER BY id ASC`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var code, name, st, et string
		var cross bool
		var hrs float64
		if err := rows.Scan(&id, &code, &name, &st, &et, &cross, &hrs); err == nil {
			list = append(list, gin.H{
				"id":                id,
				"shiftCode":         code,
				"shiftName":         name,
				"startTime":         st,
				"endTime":           et,
				"isCrossDay":        cross,
				"standardWorkHours": hrs,
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}


func (h *AttendanceUIHandler) MonthPayrollSummary(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}
	year, _ := strconv.Atoi(c.DefaultQuery("year", strconv.Itoa(time.Now().Year())))
	month, _ := strconv.Atoi(c.DefaultQuery("month", strconv.Itoa(int(time.Now().Month()))))
	factory := c.Query("factoryName")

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
		       COUNT(CASE WHEN actual_work_hours > 0 OR clock_in_time IS NOT NULL THEN 1 END) AS attendance_days,
		       COALESCE(SUM(actual_work_hours), 0) AS total_hours,
		       COUNT(CASE WHEN late_minutes > 0 THEN 1 END) AS late_count,
		       COUNT(CASE WHEN early_minutes > 0 THEN 1 END) AS early_count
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
		var days, lateCnt, earlyCnt int
		var totalHrs float64
		if err := rows.Scan(&eNo, &eName, &fName, &dName, &days, &totalHrs, &lateCnt, &earlyCnt); err == nil {
			list = append(list, gin.H{
				"employeeNo":     eNo,
				"employeeName":   eName,
				"factoryName":    fName,
				"deptName":       dName,
				"attendanceDays": days,
				"totalWorkHours": totalHrs,
				"lateCount":      lateCnt,
				"earlyCount":     earlyCnt,
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *AttendanceUIHandler) MonthRecordPage(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}
	year, _ := strconv.Atoi(c.DefaultQuery("year", strconv.Itoa(time.Now().Year())))
	month, _ := strconv.Atoi(c.DefaultQuery("month", strconv.Itoa(int(time.Now().Month()))))
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	offset := (pageNo - 1) * pageSize

	startDate := fmt.Sprintf("%04d-%02d-01", year, month)
	endDate := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.Local).Format("2006-01-02")

	query := `
		SELECT employee_no, employee_name, factory_name, COALESCE(dept_name,''),
		       COUNT(CASE WHEN actual_work_hours > 0 OR clock_in_time IS NOT NULL THEN 1 END) AS attendance_days,
		       COALESCE(SUM(actual_work_hours), 0) AS total_hours,
		       COUNT(CASE WHEN late_minutes > 0 THEN 1 END) AS late_count,
		       COUNT(CASE WHEN early_minutes > 0 THEN 1 END) AS early_count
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
		var days, lateCnt, earlyCnt int
		var totalHrs float64
		if err := rows.Scan(&eNo, &eName, &fName, &dName, &days, &totalHrs, &lateCnt, &earlyCnt); err == nil {
			list = append(list, gin.H{
				"employeeNo":     eNo,
				"employeeName":   eName,
				"factoryName":    fName,
				"deptName":       dName,
				"attendanceDays": days,
				"totalWorkHours": totalHrs,
				"lateCount":      lateCnt,
				"earlyCount":     earlyCnt,
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": len(list)}})
}

func (h *AttendanceUIHandler) ManualModify(c *gin.Context) {
	var req struct {
		ID              int64   `json:"id"`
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
		SET actual_work_hours = $1, status = $2, modify_reason = $3, is_manual_modified = true, modify_time = NOW(), update_time = NOW()
		WHERE id = $4`, req.ActualWorkHours, req.Status, req.ModifyReason, req.ID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) ListActiveEmployees(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}
	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT id, employee_no, name, factory_name FROM attendance_employee
		WHERE tenant_id = $1 AND deleted = false AND status = 0 ORDER BY employee_no ASC`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()
	var list []gin.H
	for rows.Next() {
		var id int64
		var eNo, name, fName string
		if err := rows.Scan(&id, &eNo, &name, &fName); err == nil {
			list = append(list, gin.H{"id": id, "employeeNo": eNo, "name": name, "factoryName": fName})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *AttendanceUIHandler) GetEmployee(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	var eNo, name, fName, dName, card string
	var status int
	err := h.db.QueryRowContext(c.Request.Context(), `
		SELECT employee_no, name, factory_name, COALESCE(dept_name,''), COALESCE(card_number,''), status
		FROM attendance_employee WHERE id = $1 AND deleted = false`, id).Scan(&eNo, &name, &fName, &dName, &card, &status)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{
		"id": id, "employeeNo": eNo, "name": name, "factoryName": fName, "deptName": dName, "cardNumber": card, "status": status,
	}})
}
