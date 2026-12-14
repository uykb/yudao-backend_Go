package http

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/hikvision"
)

// HikPushVerify GET /admin-api/attendance/device/hik-push (海康回调握手探测)
func (h *AttendanceUIHandler) HikPushVerify(c *gin.Context) {
	if ch := c.Query("challenge"); ch != "" {
		c.String(http.StatusOK, ch)
		return
	}
	if echo := c.Query("echostr"); echo != "" {
		c.String(http.StatusOK, echo)
		return
	}
	c.String(http.StatusOK, "SUCCESS")
}

// HikPushReceive POST /admin-api/attendance/device/hik-push (海康实时打卡推送接收)
func (h *AttendanceUIHandler) HikPushReceive(c *gin.Context) {
	rawBytes, err := io.ReadAll(io.LimitReader(c.Request.Body, 256*1024))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
		return
	}
	rawBody := string(rawBytes)
	tenantID := int64(1)
	if th := c.GetHeader("tenant-id"); th != "" {
		if parsed, err := strconv.ParseInt(th, 10, 64); err == nil && parsed > 0 {
			tenantID = parsed
		}
	}
	verToken := c.GetHeader("Verification-Token")
	receivedAt := time.Now()

	if h.hikService != nil && strings.TrimSpace(rawBody) != "" {
		h.hikService.EnqueueHikPush(c.Request.Context(), tenantID, verToken, rawBody, receivedAt)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) GetHikvisionConfig(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": nil})
		return
	}
	cfg, err := h.hikService.GetConfig(c.Request.Context(), getTenantID(c), c.Query("factoryCode"))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": cfg})
}

func (h *AttendanceUIHandler) ListHikvisionConfigs(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": []gin.H{}})
		return
	}
	list, err := h.hikService.GetConfigList(c.Request.Context(), getTenantID(c))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *AttendanceUIHandler) SaveHikvisionConfig(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": false})
		return
	}
	var req hikvision.ConfigDTO
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	if err := h.hikService.SaveConfig(c.Request.Context(), getTenantID(c), req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) TestHikvisionConnection(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": nil})
		return
	}
	var req hikvision.ConfigDTO
	_ = c.ShouldBindJSON(&req)
	res := h.hikService.TestConnection(c.Request.Context(), getTenantID(c), req)
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": res})
}

func (h *AttendanceUIHandler) SyncHikvisionRawRecords(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": 0})
		return
	}
	tenantID := getTenantID(c)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	now := time.Now().In(loc)

	td := strings.TrimSpace(c.Query("targetDate"))
	sd := strings.TrimSpace(c.Query("startDate"))
	ed := strings.TrimSpace(c.Query("endDate"))
	empNo := strings.TrimSpace(c.Query("employeeNo"))
	empName := strings.TrimSpace(c.Query("employeeName"))
	factoryCode := strings.TrimSpace(c.Query("factoryCode"))

	var startDate, endDate time.Time
	if td != "" {
		if t, err := time.ParseInLocation("2006-01-02", td, loc); err == nil {
			startDate, endDate = t, t
		}
	} else {
		if sd != "" {
			if t, err := time.ParseInLocation("2006-01-02", sd, loc); err == nil {
				startDate = t
			}
		}
		if ed != "" {
			if t, err := time.ParseInLocation("2006-01-02", ed, loc); err == nil {
				endDate = t
			}
		}
	}
	if startDate.IsZero() {
		startDate = now
	}
	if endDate.IsZero() {
		endDate = startDate
	}

	if closedYM, closedFac := h.findClosedMonthInRange(c.Request.Context(), tenantID, factoryCode, startDate, endDate); closedYM != "" {
		c.JSON(http.StatusOK, gin.H{
			"code": 400,
			"msg":  fmt.Sprintf("%s %s 已完成月结封档锁账，禁止再向该月补拉原始打卡流水", closedFac, closedYM),
			"data": 0,
		})
		return
	}

	cnt, err := h.hikService.PullAndCompensateRawRecords(c.Request.Context(), tenantID, startDate, endDate, empNo, empName, factoryCode)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": 0})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": cnt})
}

func (h *AttendanceUIHandler) PageDeviceConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "50"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 50
	} else if pageSize > 200 {
		pageSize = 200
	}
	offset := (pageNo - 1) * pageSize

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `SELECT COUNT(*) FROM attendance_device WHERE tenant_id = ? AND deleted = 0`, tenantID).Scan(&total)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, device_sn, name, COALESCE(channel_no,1), direction, COALESCE(location,''),
		       status, last_heartbeat_time, COALESCE(factory_code,'XINHE'), COALESCE(factory_name,'新和'), COALESCE(remark,''),
		       COALESCE(calibration_mode,'AUTO'), COALESCE(time_offset_seconds,0), COALESCE(observed_offset_seconds,0), last_calibrated_at
		FROM attendance_device
		WHERE tenant_id = ? AND deleted = 0
		ORDER BY id ASC
		LIMIT ? OFFSET ?`, tenantID, pageSize, offset)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var sn, name, loc, fCode, fName, remark, calMode string
		var ch, dir, status, timeOffsetSec, obsOffsetSec int
		var hb, lastCal db.NullLocalTime
		if err := rows.Scan(&id, &sn, &name, &ch, &dir, &loc, &status, &hb, &fCode, &fName, &remark, &calMode, &timeOffsetSec, &obsOffsetSec, &lastCal); err == nil {
			item := gin.H{
				"id":                    id,
				"deviceSn":              sn,
				"name":                  name,
				"channelNo":             ch,
				"direction":             dir,
				"location":              loc,
				"status":                status,
				"factoryCode":           fCode,
				"factoryName":           fName,
				"remark":                remark,
				"calibrationMode":       calMode,
				"timeOffsetSeconds":     timeOffsetSec,
				"observedOffsetSeconds": obsOffsetSec,
			}
			if hb.Valid {
				item["lastHeartbeatTime"] = hb.Time.Format("2006-01-02 15:04:05")
			}
			if lastCal.Valid {
				item["lastCalibratedAt"] = lastCal.Time.Format("2006-01-02 15:04:05")
			}
			list = append(list, item)
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *AttendanceUIHandler) GetDeviceConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	var sn, name, loc, fCode, fName, remark, calMode string
	var ch, dir, status, timeOffsetSec, obsOffsetSec int
	var hb, lastCal db.NullLocalTime
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT device_sn, name, COALESCE(channel_no,1), direction, COALESCE(location,''),
		       status, last_heartbeat_time, COALESCE(factory_code,'XINHE'), COALESCE(factory_name,'新和'), COALESCE(remark,''),
		       COALESCE(calibration_mode,'AUTO'), COALESCE(time_offset_seconds,0), COALESCE(observed_offset_seconds,0), last_calibrated_at
		FROM attendance_device WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID).Scan(
		&sn, &name, &ch, &dir, &loc, &status, &hb, &fCode, &fName, &remark, &calMode, &timeOffsetSec, &obsOffsetSec, &lastCal)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": nil})
		return
	}
	item := gin.H{
		"id": id, "deviceSn": sn, "name": name, "channelNo": ch, "direction": dir,
		"location": loc, "status": status, "factoryCode": fCode, "factoryName": fName, "remark": remark,
		"calibrationMode": calMode, "timeOffsetSeconds": timeOffsetSec, "observedOffsetSeconds": obsOffsetSec,
	}
	if hb.Valid {
		item["lastHeartbeatTime"] = hb.Time.Format("2006-01-02 15:04:05")
	}
	if lastCal.Valid {
		item["lastCalibratedAt"] = lastCal.Time.Format("2006-01-02 15:04:05")
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": item})
}

func normalizeDeviceCalibrationMode(mode string) string {
	switch strings.ToUpper(strings.TrimSpace(mode)) {
	case hikvision.CalibrationModeManual:
		return hikvision.CalibrationModeManual
	case hikvision.CalibrationModeNone, "DISABLED":
		return hikvision.CalibrationModeNone
	default:
		return hikvision.CalibrationModeAuto
	}
}

func (h *AttendanceUIHandler) CreateDeviceConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		DeviceSN          string `json:"deviceSn"`
		Name              string `json:"name"`
		ChannelNo         int    `json:"channelNo"`
		Direction         int    `json:"direction"`
		Location          string `json:"location"`
		Status            int    `json:"status"`
		FactoryCode       string `json:"factoryCode"`
		FactoryName       string `json:"factoryName"`
		Remark            string `json:"remark"`
		CalibrationMode   string `json:"calibrationMode"`
		TimeOffsetSeconds int    `json:"timeOffsetSeconds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	if req.ChannelNo <= 0 {
		req.ChannelNo = 1
	}
	calMode := normalizeDeviceCalibrationMode(req.CalibrationMode)
	if calMode == hikvision.CalibrationModeNone {
		req.TimeOffsetSeconds = 0
	}
	if req.FactoryCode == "" {
		if strings.Contains(req.FactoryName, "鳌头") {
			req.FactoryCode = "AOTOU"
		} else {
			req.FactoryCode = "XINHE"
		}
	}
	if req.FactoryName == "" {
		if req.FactoryCode == "AOTOU" {
			req.FactoryName = "鳌头厂区"
		} else {
			req.FactoryName = "新和厂区"
		}
	}
	newID, err := h.store.WriteQueryRowInt64(c.Request.Context(), `
		INSERT INTO attendance_device
		(tenant_id, device_sn, name, channel_no, direction, location, status, factory_code, factory_name, remark, calibration_mode, time_offset_seconds, deleted)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,0)
		RETURNING id`,
		tenantID, strings.TrimSpace(req.DeviceSN), strings.TrimSpace(req.Name), req.ChannelNo,
		req.Direction, req.Location, req.Status, req.FactoryCode, req.FactoryName, req.Remark, calMode, req.TimeOffsetSeconds)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *AttendanceUIHandler) UpdateDeviceConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID                int64  `json:"id"`
		DeviceSN          string `json:"deviceSn"`
		Name              string `json:"name"`
		ChannelNo         int    `json:"channelNo"`
		Direction         int    `json:"direction"`
		Location          string `json:"location"`
		Status            int    `json:"status"`
		FactoryCode       string `json:"factoryCode"`
		FactoryName       string `json:"factoryName"`
		Remark            string `json:"remark"`
		CalibrationMode   string `json:"calibrationMode"`
		TimeOffsetSeconds int    `json:"timeOffsetSeconds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数无效", "data": false})
		return
	}
	if req.ChannelNo <= 0 {
		req.ChannelNo = 1
	}
	calMode := normalizeDeviceCalibrationMode(req.CalibrationMode)
	if calMode == hikvision.CalibrationModeNone {
		req.TimeOffsetSeconds = 0
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE attendance_device
		SET device_sn=?, name=?, channel_no=?, direction=?, location=?,
		    status=?, factory_code=?, factory_name=?, remark=?,
		    calibration_mode=?, time_offset_seconds=?, update_time=datetime('now', '+8 hours')
		WHERE id=? AND tenant_id=? AND deleted=0`,
		req.DeviceSN, req.Name, req.ChannelNo, req.Direction, req.Location,
		req.Status, req.FactoryCode, req.FactoryName, req.Remark, calMode, req.TimeOffsetSeconds, req.ID, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) DeleteDeviceConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE attendance_device SET deleted=1, update_time=datetime('now', '+8 hours') WHERE id=? AND tenant_id=?`, id, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) SyncDevicesFromRecords(c *gin.Context) {
	tenantID := getTenantID(c)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT device_sn, COALESCE(MAX(factory_name),'新和厂区'), MAX(punch_time)
		FROM attendance_raw_record
		WHERE tenant_id = ? AND deleted = 0 AND device_sn IS NOT NULL AND device_sn != ''
		GROUP BY device_sn`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": 0})
		return
	}

	type devRec struct {
		sn     string
		fName  string
		lastPt string
	}
	var devs []devRec
	for rows.Next() {
		var sn, fName string
		var lastPt db.LocalTime
		if err := rows.Scan(&sn, &fName, &lastPt); err == nil {
			devs = append(devs, devRec{sn: sn, fName: fName, lastPt: db.FormatDateTime(lastPt.Time)})
		}
	}
	_ = rows.Close()

	added := 0
	if len(devs) > 0 {
		_ = h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
			for _, d := range devs {
				fCode := "XINHE"
				if strings.Contains(d.fName, "鳌头") {
					fCode = "AOTOU"
				}
				var exists int
				_ = tx.QueryRowContext(c.Request.Context(), `SELECT COUNT(*) FROM attendance_device WHERE tenant_id=? AND device_sn=? AND deleted=0`, tenantID, d.sn).Scan(&exists)
				if exists == 0 {
					res, err := tx.ExecContext(c.Request.Context(), `
						INSERT INTO attendance_device (tenant_id, device_sn, name, channel_no, direction, status, last_heartbeat_time, factory_code, factory_name, deleted)
						VALUES (?,?,?,1,0,0,?,?,?,0)`, tenantID, d.sn, fmt.Sprintf("门禁设备(%s)", d.sn), d.lastPt, fCode, d.fName)
					if err == nil {
						if n, _ := res.RowsAffected(); n > 0 {
							added++
						}
					}
				}
			}
			return nil
		})
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": added})
}

// RecalibrateDeviceRecords POST /admin-api/attendance/device-config/recalibrate-records
func (h *AttendanceUIHandler) RecalibrateDeviceRecords(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": 0})
		return
	}
	var req struct {
		DeviceSN  string `json:"deviceSn"`
		StartDate string `json:"startDate"`
		EndDate   string `json:"endDate"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.DeviceSN) == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "deviceSn is required", "data": 0})
		return
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	now := time.Now().In(loc)
	startDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	endDate := startDate
	if s := strings.TrimSpace(req.StartDate); s != "" {
		if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
			startDate = t
		}
	}
	if e := strings.TrimSpace(req.EndDate); e != "" {
		if t, err := time.ParseInLocation("2006-01-02", e, loc); err == nil {
			endDate = t
		}
	}
	affected, err := h.hikService.RecalibrateDeviceRecords(c.Request.Context(), getTenantID(c), req.DeviceSN, startDate, endDate)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": 0})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": affected})
}

// DiscoverHikRootDepart POST /admin-api/attendance/hikvision-config/discover-root-depart
func (h *AttendanceUIHandler) DiscoverHikRootDepart(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": nil})
		return
	}
	var req struct {
		FactoryCode string `json:"factoryCode"`
	}
	_ = c.ShouldBindJSON(&req)
	fCode := strings.TrimSpace(req.FactoryCode)
	if fCode == "" {
		fCode = strings.TrimSpace(c.Query("factoryCode"))
	}
	dept, err := h.hikService.DiscoverRootDepart(c.Request.Context(), getTenantID(c), fCode)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": dept})
}

// ListHikDeptMappings GET /admin-api/attendance/hikvision-config/dept-mappings
func (h *AttendanceUIHandler) ListHikDeptMappings(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": []gin.H{}})
		return
	}
	list, err := h.hikService.ListDeptMappings(c.Request.Context(), getTenantID(c), c.Query("factoryCode"))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

// SaveHikDeptMapping PUT /admin-api/attendance/hikvision-config/dept-mappings/save
func (h *AttendanceUIHandler) SaveHikDeptMapping(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": false})
		return
	}
	var req hikvision.HikDeptMappingDTO
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	if err := h.hikService.SaveDeptMapping(c.Request.Context(), getTenantID(c), req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// CreateHikSubDept POST /admin-api/attendance/hikvision-config/dept-mappings/create-hik
func (h *AttendanceUIHandler) CreateHikSubDept(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": nil})
		return
	}
	var req struct {
		FactoryCode    string `json:"factoryCode"`
		LocalDeptName  string `json:"localDeptName"`
		ParentDepartNo string `json:"parentDepartNo"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	mapping, err := h.hikService.CreateHikDepartment(c.Request.Context(), getTenantID(c), req.FactoryCode, req.LocalDeptName, req.ParentDepartNo)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": mapping})
}

// PullHikPersons POST /admin-api/attendance/hikvision-config/pull-persons
func (h *AttendanceUIHandler) PullHikPersons(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": nil})
		return
	}
	var req struct {
		FactoryCode string `json:"factoryCode"`
	}
	_ = c.ShouldBindJSON(&req)
	fCode := strings.TrimSpace(req.FactoryCode)
	if fCode == "" {
		fCode = strings.TrimSpace(c.Query("factoryCode"))
	}
	res, err := h.hikService.PullPersonsFromHikvision(c.Request.Context(), getTenantID(c), fCode)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": res})
}
