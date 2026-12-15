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

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/domain/attendance"
)

// AttendanceUIHandler 考勤前端完整页面接口与 Excel 导出处理器
type AttendanceUIHandler struct {
	store      *db.Store
	useCase    attendance.UseCase
	hikService *hikvision.Service
}

func NewAttendanceUIHandler(store *db.Store, useCase attendance.UseCase, hikService *hikvision.Service) *AttendanceUIHandler {
	h := &AttendanceUIHandler{store: store, useCase: useCase, hikService: hikService}
	h.ensureAttendanceFeishuSchema()
	return h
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

		mc := att.Group("/month-close")
		{
			mc.GET("/list", h.ListMonthCloses)
			mc.POST("/close", h.CloseMonth)
			mc.POST("/reopen", h.ReopenMonth)
		}

		fs := att.Group("/feishu")
		{
			fs.GET("/config/list", h.ListAttendanceFeishuConfigs)
			fs.PUT("/config/save", h.SaveAttendanceFeishuConfig)
			fs.GET("/app-config", h.GetFeishuAppConfig)
			fs.PUT("/app-config", h.SaveFeishuAppConfig)
			fs.GET("/approval-schema", h.GetFeishuApprovalSchema)
			fs.POST("/subscribe-approval", h.SubscribeFeishuApproval)
			fs.POST("/overwrite-approval", h.OverwriteFeishuApprovalDefinition)
			fs.GET("/org-options", h.GetFeishuOrgOptions)
			fs.GET("/approval-flow-config", h.GetFeishuApprovalFlowConfig)
			fs.PUT("/approval-flow-config", h.SaveFeishuApprovalFlowConfig)
			fs.POST("/send-anomaly-summary", h.TriggerSendAnomalySummary)
			fs.GET("/weekly-rank/get", h.GetWeeklyRankConfig)
			fs.PUT("/weekly-rank/save", h.SaveWeeklyRankConfig)
			fs.POST("/weekly-rank/trigger", h.TriggerWeeklyRankPush)
		}

		pa := att.Group("/proxy-apply")
		{
			pa.GET("/page", h.PageProxyApplications)
			pa.POST("/create", h.CreateProxyApplication)
			pa.POST("/sync-feishu", h.SyncFeishuProxyApprovals)
			pa.DELETE("/cancel", h.CancelProxyApplication)
		}

		emp := att.Group("/employee")
		{
			emp.GET("/page", h.PageEmployee)
			emp.GET("/list-active", h.ListActiveEmployees)
			emp.GET("/get", h.GetEmployee)
			emp.POST("/create", h.CreateEmployee)
			emp.PUT("/update", h.UpdateEmployee)
			emp.PUT("/batch-update-org", h.BatchUpdateAttendanceEmployeeOrg)
			emp.DELETE("/delete", h.DeleteEmployee)
			emp.POST("/sync-hikvision", h.SyncEmployeeToHikvision)
			emp.POST("/batch-sync-hikvision", h.BatchSyncEmployeeToHikvision)
			emp.POST("/revoke-hikvision", h.RevokeEmployeeHikvision)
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
			dev.POST("/recalibrate-records", h.RecalibrateDeviceRecords)
		}

		hik := att.Group("/hikvision-config")
		{
			hik.GET("/get", h.GetHikvisionConfig)
			hik.GET("/list", h.ListHikvisionConfigs)
			hik.PUT("/save", h.SaveHikvisionConfig)
			hik.POST("/test-connection", h.TestHikvisionConnection)
			hik.POST("/sync-raw-records", h.SyncHikvisionRawRecords)
			hik.POST("/discover-root-depart", h.DiscoverHikRootDepart)
			hik.GET("/dept-mappings", h.ListHikDeptMappings)
			hik.PUT("/dept-mappings/save", h.SaveHikDeptMapping)
			hik.POST("/dept-mappings/create-hik", h.CreateHikSubDept)
			hik.POST("/pull-persons", h.PullHikPersons)
		}

		att.GET("/device/hik-push", h.HikPushVerify)
		att.POST("/device/hik-push", h.HikPushReceive)
		att.GET("/device/webhook", h.HikPushVerify)
		att.POST("/device/webhook", h.HikPushReceive)
	}

	// 兼容不带 /admin-api 前缀的海康回调路径
	r.GET("/hik-push", h.HikPushVerify)
	r.POST("/hik-push", h.HikPushReceive)
	r.GET("/attendance/device/hik-push", h.HikPushVerify)
	r.POST("/attendance/device/hik-push", h.HikPushReceive)
	r.GET("/attendance/device/webhook", h.HikPushVerify)
	r.POST("/attendance/device/webhook", h.HikPushReceive)

	// HRM 人力资源融合路由组 (对接已整合的考勤/员工菜单)
	hrm := r.Group("/admin-api/hrm")
	{
		hrm.GET("/employee/page", h.PageHrmEmployee)
		hrm.PUT("/employee/update-org", h.UpdateHrmEmployeeOrg)
		hrm.PUT("/employee/batch-update-org", h.BatchUpdateHrmEmployeeOrg)
		hrm.GET("/attendance/statistics/month-record-page", h.MonthRecordPage)
		hrm.GET("/attendance/statistics/month-record-export-excel", h.ExportExcel)
		hrm.GET("/attendance/clock/page", h.PageRawRecord)
		hrm.GET("/attendance/leave/page", h.PageHrmLeave)
		hrm.POST("/attendance/leave/cancel", h.CancelHrmLeave)
		hrm.DELETE("/attendance/leave/cancel", h.CancelHrmLeave)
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
	} else if pageSize > 200 {
		pageSize = 200
	}
	offset := (pageNo - 1) * pageSize

	empNo := strings.TrimSpace(c.Query("employeeNo"))
	empName := strings.TrimSpace(c.Query("employeeName"))
	factory := strings.TrimSpace(c.Query("factoryName"))
	shiftCode := strings.TrimSpace(c.Query("shiftCode"))
	attDate := strings.TrimSpace(c.Query("attendanceDate"))
	startDate, endDate := getQueryDateRange(c)
	statusStr := strings.TrimSpace(c.Query("status"))

	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []interface{}{tenantID}

	if empNo != "" {
		where += " AND (employee_no = ? OR employee_no = 'a' || ? OR employee_no = 'x' || ?)"
		args = append(args, empNo, empNo, empNo)
	}
	if empName != "" {
		where += " AND employee_name LIKE ?"
		args = append(args, "%"+empName+"%")
	}
	if factory != "" {
		if strings.Contains(factory, "鳌头") {
			where += " AND factory_name LIKE ?"
			args = append(args, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			where += " AND factory_name LIKE ?"
			args = append(args, "%新和%")
		} else {
			where += " AND factory_name = ?"
			args = append(args, factory)
		}
	}
	if shiftCode != "" {
		where += " AND shift_code = ?"
		args = append(args, shiftCode)
	}
	if attDate != "" {
		where += " AND attendance_date = ?"
		args = append(args, attDate)
	}
	if startDate != "" {
		where += " AND attendance_date >= ?"
		args = append(args, startDate)
	}
	if endDate != "" {
		where += " AND attendance_date <= ?"
		args = append(args, endDate)
	}
	if statusStr != "" {
		if st, err := strconv.Atoi(statusStr); err == nil {
			if st == -1 {
				where += " AND status IN (1,2,3,4,5,6)"
			} else {
				where += " AND status = ?"
				args = append(args, st)
			}
		}
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM attendance_daily_summary "+where, args...).Scan(&total)

	query := fmt.Sprintf(`SELECT id, attendance_date, employee_no, employee_name, factory_name, COALESCE(dept_name,''),
                                 COALESCE(shift_code,''), clock_in_time, clock_out_time, COALESCE(clock_in_device,''),
                                 COALESCE(clock_out_device,''), actual_work_hours, status, late_minutes, early_minutes,
                                 is_manual_modified, COALESCE(modify_reason,''), COALESCE(modify_user,'')
                          FROM attendance_daily_summary %s
                          ORDER BY attendance_date DESC, id DESC
                          LIMIT ? OFFSET ?`, where)
	args = append(args, pageSize, offset)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var dateStr, eNo, eName, fName, dName, sCode, inDev, outDev, mReason, mUser string
		var cIn, cOut db.NullLocalTime
		var hours float64
		var status, late, early, manualInt int

		if err := rows.Scan(&id, &dateStr, &eNo, &eName, &fName, &dName, &sCode, &cIn, &cOut, &inDev, &outDev, &hours, &status, &late, &early, &manualInt, &mReason, &mUser); err == nil {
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
				"isManualModified": manualInt != 0,
				"modifyReason":     mReason,
				"modifyUser":       mUser,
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
	if strings.TrimSpace(empNo) != "" && strings.TrimSpace(factory) != "" {
		empNo = attendance.FormatFactoryEmployeeNo(empNo, factory)
	}

	startDate := defaultStart
	endDate := defaultEnd

	if td != "" {
		parsed, err := time.ParseInLocation("2006-01-02", td, loc)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "targetDate 格式错误，需为 YYYY-MM-DD", "data": false})
			return
		}
		startDate = parsed
		endDate = parsed
	} else if month != "" {
		parsed, err := time.ParseInLocation("2006-01", month, loc)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "month 格式错误，需为 YYYY-MM", "data": false})
			return
		}
		startDate = time.Date(parsed.Year(), parsed.Month(), 1, 0, 0, 0, 0, loc)
		endDate = startDate.AddDate(0, 1, -1)
	} else {
		if sd != "" {
			parsed, err := time.ParseInLocation("2006-01-02", sd, loc)
			if err != nil {
				c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "startDate 格式错误，需为 YYYY-MM-DD", "data": false})
				return
			}
			startDate = parsed
		}
		if ed != "" {
			parsed, err := time.ParseInLocation("2006-01-02", ed, loc)
			if err != nil {
				c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "endDate 格式错误，需为 YYYY-MM-DD", "data": false})
				return
			}
			endDate = parsed
		}
	}

	if closedYM, closedFac := h.findClosedMonthInRange(c.Request.Context(), tenantID, factory, startDate, endDate); closedYM != "" {
		c.JSON(http.StatusOK, gin.H{
			"code": 400,
			"msg":  fmt.Sprintf("%s %s 已完成月结封档锁账，禁止重算该月考勤", closedFac, closedYM),
			"data": false,
		})
		return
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

	// 同步标记已匹配的原始打卡流水为已匹配 (1)，严格按重算范围限定工号/厂区
	markQ := `
		UPDATE attendance_raw_record
		SET process_status = 1, update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND deleted = 0 AND process_status = 0
		  AND employee_no IS NOT NULL AND employee_no != ''
		  AND punch_time >= ? AND punch_time <= ?`
	markArgs := []interface{}{tenantID, startDate.Format("2006-01-02 00:00:00"), endDate.AddDate(0, 0, 1).Format("2006-01-02 23:59:59")}
	if strings.TrimSpace(empNo) != "" {
		markQ += " AND employee_no = ?"
		markArgs = append(markArgs, empNo)
	}
	if strings.TrimSpace(factory) != "" {
		if strings.Contains(factory, "鳌头") {
			markQ += " AND factory_name LIKE ?"
			markArgs = append(markArgs, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			markQ += " AND factory_name LIKE ?"
			markArgs = append(markArgs, "%新和%")
		} else {
			markQ += " AND factory_name = ?"
			markArgs = append(markArgs, factory)
		}
	}
	_, _ = h.store.ExecWrite(context.Background(), markQ, markArgs...)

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
	} else if pageSize > 200 {
		pageSize = 200
	}
	offset := (pageNo - 1) * pageSize

	deviceSn := strings.TrimSpace(c.Query("deviceSn"))
	factory := strings.TrimSpace(c.Query("factoryName"))
	empNo := strings.TrimSpace(c.Query("employeeNo"))
	directionStr := strings.TrimSpace(c.Query("direction"))
	procStatusStr := strings.TrimSpace(c.Query("processStatus"))
	startDate, endDate := getQueryDateRange(c)

	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []interface{}{tenantID}

	if deviceSn != "" {
		where += " AND device_sn LIKE ?"
		args = append(args, "%"+deviceSn+"%")
	}
	if factory != "" {
		if strings.Contains(factory, "鳌头") {
			where += " AND factory_name LIKE ?"
			args = append(args, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			where += " AND factory_name LIKE ?"
			args = append(args, "%新和%")
		} else {
			where += " AND factory_name = ?"
			args = append(args, factory)
		}
	}
	if empNo != "" {
		where += " AND (employee_no = ? OR employee_no = 'a' || ? OR employee_no = 'x' || ?)"
		args = append(args, empNo, empNo, empNo)
	}
	if directionStr != "" {
		if dir, err := strconv.Atoi(directionStr); err == nil {
			where += " AND direction = ?"
			args = append(args, dir)
		}
	}
	if procStatusStr != "" {
		if ps, err := strconv.Atoi(procStatusStr); err == nil {
			where += " AND process_status = ?"
			args = append(args, ps)
		}
	}
	if startDate != "" {
		where += " AND punch_time >= ?"
		args = append(args, startDate+" 00:00:00")
	}
	if endDate != "" {
		where += " AND punch_time <= ?"
		args = append(args, endDate+" 23:59:59")
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM attendance_raw_record "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT id, COALESCE(device_sn,''), COALESCE(channel_no,1), COALESCE(direction,0),
		       COALESCE(employee_no,''), COALESCE(employee_name,''), COALESCE(factory_name,'新和厂区'),
		       COALESCE(card_number,''), punch_time, raw_punch_time, COALESCE(calibration_offset_seconds,0),
		       COALESCE(verify_mode,'FACE'),
		       COALESCE(source_type,'HIKVISION'), COALESCE(process_status,0),
		       COALESCE(access_type,2), COALESCE(auth_result,1), COALESCE(sec_msg_code,''), COALESCE(raw_payload,'')
		FROM attendance_raw_record
		%s
		ORDER BY punch_time DESC, id DESC
		LIMIT ? OFFSET ?`, where)
	args = append(args, pageSize, offset)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	includePayload := c.Query("includePayload") == "1"
	var list []gin.H
	for rows.Next() {
		var id int64
		var ch, dir, ps, accType, authRes, calOffsetSec int
		var dev, eNo, eName, fName, card, mode, src, secCode, rawPayload string
		var pt db.LocalTime
		var rawPt db.NullLocalTime
		if err := rows.Scan(&id, &dev, &ch, &dir, &eNo, &eName, &fName, &card, &pt, &rawPt, &calOffsetSec, &mode, &src, &ps, &accType, &authRes, &secCode, &rawPayload); err == nil {
			item := gin.H{
				"id":                       id,
				"deviceSn":                 dev,
				"channelNo":                ch,
				"direction":                dir,
				"employeeNo":               eNo,
				"employeeName":             eName,
				"factoryName":              fName,
				"cardNumber":               card,
				"punchTime":                pt.Time.Format("2006-01-02 15:04:05"),
				"calibrationOffsetSeconds": calOffsetSec,
				"verifyMode":               mode,
				"sourceType":               src,
				"processStatus":            ps,
				"accessType":               accType,
				"authResult":               authRes,
				"secMsgCode":               secCode,
			}
			if includePayload {
				item["rawPayload"] = rawPayload
			}
			if rawPt.Valid {
				item["rawPunchTime"] = rawPt.Time.Format("2006-01-02 15:04:05")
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
	tenantID := getTenantID(c)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, shift_code, shift_name, start_time, end_time, is_cross_day,
		       COALESCE(clock_in_window_start,''), COALESCE(clock_in_window_end,''),
		       COALESCE(clock_out_window_start,''), COALESCE(clock_out_window_end,''),
		       late_tolerance_minutes, early_tolerance_minutes, standard_work_hours, status, COALESCE(remark,'')
		FROM attendance_shift_rule WHERE tenant_id = ? AND deleted = 0 ORDER BY id ASC`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var code, name, st, et, inStart, inEnd, outStart, outEnd, remark string
		var crossInt, lateTol, earlyTol, status int
		var hrs float64
		if err := rows.Scan(&id, &code, &name, &st, &et, &crossInt, &inStart, &inEnd, &outStart, &outEnd, &lateTol, &earlyTol, &hrs, &status, &remark); err == nil {
			list = append(list, gin.H{
				"id":                    id,
				"shiftCode":             code,
				"shiftName":             name,
				"startTime":             st,
				"endTime":               et,
				"isCrossDay":            crossInt != 0,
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
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE attendance_shift_rule
		SET shift_name=?, start_time=?, end_time=?,
		    clock_in_window_start=COALESCE(NULLIF(?,''),''), clock_in_window_end=COALESCE(NULLIF(?,''),''),
		    clock_out_window_start=COALESCE(NULLIF(?,''),''), clock_out_window_end=COALESCE(NULLIF(?,''),''),
		    late_tolerance_minutes=?, early_tolerance_minutes=?, standard_work_hours=?, update_time=datetime('now', '+8 hours')
		WHERE id=?`,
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
	endDate := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, db.ShanghaiLoc()).Format("2006-01-02")

	where := "WHERE tenant_id = ? AND deleted = 0 AND attendance_date >= ? AND attendance_date <= ?"
	args := []interface{}{tenantID, startDate, endDate}
	if factory != "" {
		if strings.Contains(factory, "鳌头") {
			where += " AND factory_name LIKE ?"
			args = append(args, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			where += " AND factory_name LIKE ?"
			args = append(args, "%新和%")
		} else {
			where += " AND factory_name = ?"
			args = append(args, factory)
		}
	}

	query := fmt.Sprintf(`
		SELECT employee_no, employee_name, factory_name, COALESCE(dept_name,''),
		       COUNT(*) AS attend_days,
		       COUNT(CASE WHEN status IN (0,1,2,3) OR actual_work_hours > 0 THEN 1 END) AS actual_days,
		       COALESCE(SUM(actual_work_hours), 0) AS total_hours,
		       COALESCE(SUM(CASE WHEN shift_code = 'DAY_SHIFT' THEN actual_work_hours ELSE 0 END), 0) AS day_hours,
		       COALESCE(SUM(CASE WHEN shift_code = 'NIGHT_SHIFT' THEN actual_work_hours ELSE 0 END), 0) AS night_hours,
		       COUNT(CASE WHEN shift_code = 'NIGHT_SHIFT' AND (status IN (0,1,2,3) OR actual_work_hours > 0) THEN 1 END) AS night_days,
		       COALESCE(SUM(CASE WHEN CAST(strftime('%%w', attendance_date) AS INTEGER) IN (0,6) THEN actual_work_hours ELSE 0 END), 0) AS weekend_hours,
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

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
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
	} else if pageSize > 200 {
		pageSize = 200
	}
	offset := (pageNo - 1) * pageSize

	startDate := fmt.Sprintf("%04d-%02d-01", year, month)
	endDate := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, db.ShanghaiLoc()).Format("2006-01-02")

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT COUNT(*) FROM (
			SELECT 1 FROM attendance_daily_summary
			WHERE tenant_id = ? AND deleted = 0 AND attendance_date >= ? AND attendance_date <= ?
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
		WHERE tenant_id = ? AND deleted = 0 AND attendance_date >= ? AND attendance_date <= ?
		GROUP BY employee_no, employee_name, factory_name, dept_name
		ORDER BY factory_name ASC, employee_no ASC
		LIMIT ? OFFSET ?`

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, tenantID, startDate, endDate, pageSize, offset)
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
	} else if pageSize > 200 {
		pageSize = 200
	}
	offset := (pageNo - 1) * pageSize
	appStatus := strings.TrimSpace(c.Query("approvalStatus"))

	where := "WHERE l.tenant_id = ? AND l.deleted = 0"
	args := []interface{}{tenantID}
	if appStatus != "" {
		if st, err := strconv.Atoi(appStatus); err == nil {
			where += " AND l.approval_status = ?"
			args = append(args, st)
		}
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM hrm_attendance_leave l "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT l.id, COALESCE(e.name,''), COALESCE(e.job_number,''), COALESCE(e.work_address,''), COALESCE(l.type,''),
		       l.start_time, l.end_time, COALESCE(l.day,0), l.approval_status, COALESCE(l.reason,''), COALESCE(l.remark,''),
		       COALESCE(l.process_instance_id,'')
		FROM hrm_attendance_leave l
		LEFT JOIN hrm_employee e ON l.employee_id = e.id
		%s
		ORDER BY l.id DESC
		LIMIT ? OFFSET ?`, where)
	args = append(args, pageSize, offset)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": []gin.H{}, "total": 0}})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var empName, jobNo, factoryName, lType, reason, remark, procID string
		var st, et db.NullLocalTime
		var day float64
		var approvalStatus int
		if err := rows.Scan(&id, &empName, &jobNo, &factoryName, &lType, &st, &et, &day, &approvalStatus, &reason, &remark, &procID); err == nil {
			item := gin.H{
				"id":                id,
				"employeeName":      empName,
				"jobNumber":         jobNo,
				"factoryName":       factoryName,
				"type":              lType,
				"day":               day,
				"approvalStatus":    approvalStatus,
				"reason":            reason,
				"remark":            remark,
				"processInstanceId": procID,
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
	tenantID := getTenantID(c)
	var req struct {
		ID              int64   `json:"id"`
		ShiftCode       string  `json:"shiftCode"`
		ClockInTime     string  `json:"clockInTime"`
		ClockOutTime    string  `json:"clockOutTime"`
		ActualWorkHours float64 `json:"actualWorkHours"`
		Status          int     `json:"status"`
		ModifyReason    string  `json:"modifyReason"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数无效", "data": false})
		return
	}
	var recFactory string
	var recDate db.LocalTime
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT COALESCE(factory_name,''), attendance_date
		FROM attendance_daily_summary
		WHERE id = ? AND tenant_id = ? AND deleted = 0`,
		req.ID, tenantID).Scan(&recFactory, &recDate)
	if err == sql.ErrNoRows {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "考勤日汇总记录不存在", "data": false})
		return
	}
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "查询考勤记录失败: " + err.Error(), "data": false})
		return
	}
	if closedYM, closedFac := h.findClosedMonthInRange(c.Request.Context(), tenantID, recFactory, recDate.Time, recDate.Time); closedYM != "" {
		c.JSON(http.StatusOK, gin.H{
			"code": 400,
			"msg":  fmt.Sprintf("%s %s 已完成月结封档锁账，禁止修改（如需调整请先反结账）", closedFac, closedYM),
			"data": false,
		})
		return
	}

	operator := strings.TrimSpace(c.GetString("username"))
	if operator == "" {
		operator = "admin"
	}

	clearLateEarly := 0
	if req.Status == 0 || req.Status == 7 {
		clearLateEarly = 1
	}

	_, err = h.store.ExecWrite(c.Request.Context(), `
		UPDATE attendance_daily_summary
		SET actual_work_hours = ?,
		    status = ?,
		    late_minutes = CASE WHEN ? = 1 THEN 0 ELSE late_minutes END,
		    early_minutes = CASE WHEN ? = 1 THEN 0 ELSE early_minutes END,
		    modify_reason = ?,
		    modify_user = ?,
		    shift_code = CASE WHEN ? != '' THEN ? ELSE shift_code END,
		    clock_in_time = CASE WHEN ? != '' THEN ? ELSE clock_in_time END,
		    clock_out_time = CASE WHEN ? != '' THEN ? ELSE clock_out_time END,
		    is_manual_modified = 1,
		    modify_time = datetime('now', '+8 hours'),
		    update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ? AND deleted = 0`,
		req.ActualWorkHours, req.Status,
		clearLateEarly, clearLateEarly,
		req.ModifyReason, operator,
		req.ShiftCode, req.ShiftCode,
		req.ClockInTime, req.ClockInTime,
		req.ClockOutTime, req.ClockOutTime,
		req.ID, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func parseYearMonth(c *gin.Context) (int, int) {
	now := time.Now().In(db.ShanghaiLoc())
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
	if year < 2000 || year > 2100 {
		year = now.Year()
	}
	if month < 1 || month > 12 {
		month = int(now.Month())
	}
	return year, month
}
