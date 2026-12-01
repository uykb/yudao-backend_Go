package http

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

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
	rawBytes, err := io.ReadAll(c.Request.Body)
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

	if h.hikService != nil && strings.TrimSpace(rawBody) != "" {
		go h.hikService.ReceiveHikPush(context.Background(), tenantID, verToken, rawBody)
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
	}
	offset := (pageNo - 1) * pageSize

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), `SELECT COUNT(*) FROM attendance_device WHERE tenant_id = $1 AND deleted = false`, tenantID).Scan(&total)

	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT id, device_sn, name, COALESCE(channel_no,1), direction, COALESCE(location,''),
		       status, last_heartbeat_time, COALESCE(factory_code,'XINHE'), COALESCE(factory_name,'新和'), COALESCE(remark,'')
		FROM attendance_device
		WHERE tenant_id = $1 AND deleted = false
		ORDER BY id ASC
		LIMIT $2 OFFSET $3`, tenantID, pageSize, offset)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var sn, name, loc, fCode, fName, remark string
		var ch, dir, status int
		var hb sql.NullTime
		if err := rows.Scan(&id, &sn, &name, &ch, &dir, &loc, &status, &hb, &fCode, &fName, &remark); err == nil {
			item := gin.H{
				"id":          id,
				"deviceSn":    sn,
				"name":        name,
				"channelNo":   ch,
				"direction":   dir,
				"location":    loc,
				"status":      status,
				"factoryCode": fCode,
				"factoryName": fName,
				"remark":      remark,
			}
			if hb.Valid {
				item["lastHeartbeatTime"] = hb.Time.Format("2006-01-02 15:04:05")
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
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	var sn, name, loc, fCode, fName, remark string
	var ch, dir, status int
	var hb sql.NullTime
	err := h.db.QueryRowContext(c.Request.Context(), `
		SELECT device_sn, name, COALESCE(channel_no,1), direction, COALESCE(location,''),
		       status, last_heartbeat_time, COALESCE(factory_code,'XINHE'), COALESCE(factory_name,'新和'), COALESCE(remark,'')
		FROM attendance_device WHERE id = $1 AND deleted = false`, id).Scan(
		&sn, &name, &ch, &dir, &loc, &status, &hb, &fCode, &fName, &remark)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": nil})
		return
	}
	item := gin.H{
		"id": id, "deviceSn": sn, "name": name, "channelNo": ch, "direction": dir,
		"location": loc, "status": status, "factoryCode": fCode, "factoryName": fName, "remark": remark,
	}
	if hb.Valid {
		item["lastHeartbeatTime"] = hb.Time.Format("2006-01-02 15:04:05")
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": item})
}

func (h *AttendanceUIHandler) CreateDeviceConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		DeviceSN    string `json:"deviceSn"`
		Name        string `json:"name"`
		ChannelNo   int    `json:"channelNo"`
		Direction   int    `json:"direction"`
		Location    string `json:"location"`
		Status      int    `json:"status"`
		FactoryCode string `json:"factoryCode"`
		FactoryName string `json:"factoryName"`
		Remark      string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	if req.ChannelNo <= 0 {
		req.ChannelNo = 1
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
	var newID int64
	err := h.db.QueryRowContext(c.Request.Context(), `
		INSERT INTO attendance_device
		(tenant_id, device_sn, name, channel_no, direction, location, status, factory_code, factory_name, remark, deleted)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,false)
		RETURNING id`,
		tenantID, strings.TrimSpace(req.DeviceSN), strings.TrimSpace(req.Name), req.ChannelNo,
		req.Direction, req.Location, req.Status, req.FactoryCode, req.FactoryName, req.Remark).Scan(&newID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *AttendanceUIHandler) UpdateDeviceConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID          int64  `json:"id"`
		DeviceSN    string `json:"deviceSn"`
		Name        string `json:"name"`
		ChannelNo   int    `json:"channelNo"`
		Direction   int    `json:"direction"`
		Location    string `json:"location"`
		Status      int    `json:"status"`
		FactoryCode string `json:"factoryCode"`
		FactoryName string `json:"factoryName"`
		Remark      string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数无效", "data": false})
		return
	}
	_, err := h.db.ExecContext(c.Request.Context(), `
		UPDATE attendance_device
		SET device_sn=$1, name=$2, channel_no=$3, direction=$4, location=$5,
		    status=$6, factory_code=$7, factory_name=$8, remark=$9, update_time=NOW()
		WHERE id=$10 AND tenant_id=$11 AND deleted=false`,
		req.DeviceSN, req.Name, req.ChannelNo, req.Direction, req.Location,
		req.Status, req.FactoryCode, req.FactoryName, req.Remark, req.ID, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) DeleteDeviceConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	_, err := h.db.ExecContext(c.Request.Context(), `
		UPDATE attendance_device SET deleted=true, update_time=NOW() WHERE id=$1 AND tenant_id=$2`, id, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) SyncDevicesFromRecords(c *gin.Context) {
	tenantID := getTenantID(c)
	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT device_sn, COALESCE(MAX(factory_name),'新和厂区'), MAX(punch_time)
		FROM attendance_raw_record
		WHERE tenant_id = $1 AND deleted = false AND device_sn IS NOT NULL AND device_sn != ''
		GROUP BY device_sn`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": 0})
		return
	}
	defer rows.Close()

	added := 0
	for rows.Next() {
		var sn, fName string
		var lastPt time.Time
		if err := rows.Scan(&sn, &fName, &lastPt); err != nil {
			continue
		}
		fCode := "XINHE"
		if strings.Contains(fName, "鳌头") {
			fCode = "AOTOU"
		}
		var exists int
		_ = h.db.QueryRowContext(c.Request.Context(), `SELECT COUNT(*) FROM attendance_device WHERE tenant_id=$1 AND device_sn=$2 AND deleted=false`, tenantID, sn).Scan(&exists)
		if exists == 0 {
			res, err := h.db.ExecContext(c.Request.Context(), `
				INSERT INTO attendance_device (tenant_id, device_sn, name, channel_no, direction, status, last_heartbeat_time, factory_code, factory_name, deleted)
				VALUES ($1,$2,$3,1,0,0,$4,$5,$6,false)`, tenantID, sn, fmt.Sprintf("门禁设备(%s)", sn), lastPt, fCode, fName)
			if err == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					added++
				}
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": added})
}
