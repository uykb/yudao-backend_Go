package http

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/feishu"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/domain/attendance"
)

const (
	ProxyApplyMakeup      = "MAKEUP"       // 补卡
	ProxyApplyLeave       = "LEAVE"        // 请假
	ProxyApplyOvertime    = "OVERTIME"     // 加班
	ProxyApplyShiftChange = "SHIFT_CHANGE" // 调班
)

func (h *AttendanceUIHandler) ensureAttendanceFeishuSchema() {
	// Managed idempotently by embedded migrations/001_init.sql.
}

func maskWebhookURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) <= 24 {
		return "******"
	}
	return s[:18] + "******" + s[len(s)-6:]
}

func approvalCodeMatches(configuredCodes, targetCode string) bool {
	target := strings.TrimSpace(targetCode)
	if target == "" {
		return false
	}
	for _, part := range strings.Split(configuredCodes, ",") {
		if strings.EqualFold(strings.TrimSpace(part), target) {
			return true
		}
	}
	return false
}

// ListAttendanceFeishuConfigs GET /admin-api/attendance/feishu/config/list
func (h *AttendanceUIHandler) ListAttendanceFeishuConfigs(c *gin.Context) {
	tenantID := getTenantID(c)
	factories := []string{"新和厂区", "鳌头厂区"}
	cfgMap := make(map[string]gin.H)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, factory_name, COALESCE(notify_webhook_url,''), COALESCE(notify_enabled,0),
		       COALESCE(notify_time,'09:30'), COALESCE(proxy_approval_code,'')
		FROM attendance_feishu_config
		WHERE tenant_id = ? AND deleted = 0`, tenantID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var id int64
			var fName, encURL, nTime, appCode string
			var enabledInt int
			if err := rows.Scan(&id, &fName, &encURL, &enabledInt, &nTime, &appCode); err == nil {
				plain := hikvision.DecryptSecretHex(encURL)
				cfgMap[fName] = gin.H{
					"id":                id,
					"factoryName":       fName,
					"notifyWebhookUrl":  maskWebhookURL(plain),
					"hasWebhookUrl":     strings.TrimSpace(plain) != "",
					"notifyEnabled":     enabledInt != 0,
					"notifyTime":        nTime,
					"proxyApprovalCode": appCode,
				}
			}
		}
	}

	result := make([]gin.H, 0, len(factories))
	for _, f := range factories {
		if item, ok := cfgMap[f]; ok {
			result = append(result, item)
		} else {
			result = append(result, gin.H{
				"factoryName":       f,
				"notifyWebhookUrl":  "",
				"hasWebhookUrl":     false,
				"notifyEnabled":     false,
				"notifyTime":        "09:30",
				"proxyApprovalCode": "",
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": result})
}

// SaveAttendanceFeishuConfig PUT /admin-api/attendance/feishu/config/save
func (h *AttendanceUIHandler) SaveAttendanceFeishuConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		FactoryName       string `json:"factoryName"`
		NotifyWebhookUrl  string `json:"notifyWebhookUrl"`
		NotifyEnabled     bool   `json:"notifyEnabled"`
		NotifyTime        string `json:"notifyTime"`
		ProxyApprovalCode string `json:"proxyApprovalCode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	fName := normalizeMonthCloseFactory(req.FactoryName)
	if fName == "" {
		fName = "新和厂区"
	}
	nTime := strings.TrimSpace(req.NotifyTime)
	if len(nTime) != 5 || nTime[2] != ':' {
		nTime = "09:30"
	}

	// Keep existing encrypted webhook URL if user submitted masked placeholder.
	var encURL string
	rawURL := strings.TrimSpace(req.NotifyWebhookUrl)
	if strings.Contains(rawURL, "******") {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COALESCE(notify_webhook_url,'') FROM attendance_feishu_config
			WHERE tenant_id = ? AND factory_name = ? AND deleted = 0`, tenantID, fName).Scan(&encURL)
	} else if rawURL != "" {
		if encrypted, encErr := hikvision.EncryptSecretHex(rawURL); encErr == nil {
			encURL = encrypted
		} else {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": encErr.Error(), "data": false})
			return
		}
	}

	enabledInt := 0
	if req.NotifyEnabled {
		enabledInt = 1
	}

	_, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO attendance_feishu_config
		(tenant_id, factory_name, notify_webhook_url, notify_enabled, notify_time, proxy_approval_code, deleted)
		VALUES (?,?,?,?,?,?,0)
		ON CONFLICT (tenant_id, factory_name) DO UPDATE SET
			notify_webhook_url = excluded.notify_webhook_url,
			notify_enabled = excluded.notify_enabled,
			notify_time = excluded.notify_time,
			proxy_approval_code = excluded.proxy_approval_code,
			update_time = datetime('now', '+8 hours'),
			deleted = 0`,
		tenantID, fName, encURL, enabledInt, nTime, strings.TrimSpace(req.ProxyApprovalCode))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// GetFeishuAppConfig GET /admin-api/attendance/feishu/app-config
func (h *AttendanceUIHandler) GetFeishuAppConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var appID, encSecret, remark string
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT COALESCE(app_id,''), COALESCE(app_secret,''), COALESCE(remark,'')
		FROM system_feishu_app_config
		WHERE tenant_id = ? AND deleted = 0 LIMIT 1`, tenantID).Scan(&appID, &encSecret, &remark)
	plainSecret := hikvision.DecryptSecretHex(encSecret)
	masked := ""
	if strings.TrimSpace(plainSecret) != "" {
		masked = "******"
		if len(plainSecret) > 6 {
			masked = plainSecret[:3] + "******" + plainSecret[len(plainSecret)-3:]
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"appId":        appID,
			"appSecret":    masked,
			"hasAppSecret": strings.TrimSpace(plainSecret) != "",
			"remark":       remark,
		},
	})
}

// SaveFeishuAppConfig PUT /admin-api/attendance/feishu/app-config
func (h *AttendanceUIHandler) SaveFeishuAppConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		AppID     string `json:"appId"`
		AppSecret string `json:"appSecret"`
		Remark    string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	var encSecret string
	rawSec := strings.TrimSpace(req.AppSecret)
	if strings.Contains(rawSec, "*") {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COALESCE(app_secret,'') FROM system_feishu_app_config
			WHERE tenant_id = ? AND deleted = 0 LIMIT 1`, tenantID).Scan(&encSecret)
	} else if rawSec != "" {
		var err error
		encSecret, err = hikvision.EncryptSecretHex(rawSec)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
			return
		}
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO system_feishu_app_config (tenant_id, app_id, app_secret, remark, deleted)
		VALUES (?, ?, ?, ?, 0)
		ON CONFLICT (tenant_id) DO UPDATE SET
			app_id = excluded.app_id,
			app_secret = excluded.app_secret,
			remark = excluded.remark,
			update_time = datetime('now', '+8 hours'),
			deleted = 0`,
		tenantID, strings.TrimSpace(req.AppID), encSecret, strings.TrimSpace(req.Remark))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

type anomalyStats struct {
	Total   int
	Normal  int
	Late    int
	Early   int
	Missing int
	Absent  int
	Leave   int
}

type anomalyItem struct {
	EmployeeNo   string
	EmployeeName string
	ShiftCode    string
	Status       int
	LateMinutes  int
	EarlyMinutes int
}

func statusLabelForCard(it anomalyItem) string {
	switch it.Status {
	case attendance.StatusLate:
		return fmt.Sprintf("迟到 %d 分钟", it.LateMinutes)
	case attendance.StatusEarly:
		return fmt.Sprintf("早退 %d 分钟", it.EarlyMinutes)
	case attendance.StatusLateAndEarly:
		return fmt.Sprintf("迟到 %d 分 / 早退 %d 分", it.LateMinutes, it.EarlyMinutes)
	case attendance.StatusMissingIn:
		return "缺上班卡"
	case attendance.StatusMissingOut:
		return "缺下班卡"
	case attendance.StatusAbsent:
		return "旷工/无打卡"
	default:
		return "异常"
	}
}

func buildAnomalySummaryMarkdown(factoryName, dateStr string, stats anomalyStats, items []anomalyItem) (string, string) {
	title := fmt.Sprintf("【%s】%s 考勤异常汇总", factoryName, dateStr)
	var b strings.Builder
	b.WriteString(fmt.Sprintf("**统计概览**：应核查 **%d** 人 | 正常 **%d** | 请假 **%d** | 迟到 **%d** | 早退 **%d** | 缺卡 **%d** | 旷工 **%d**\n",
		stats.Total, stats.Normal, stats.Leave, stats.Late, stats.Early, stats.Missing, stats.Absent))

	if len(items) == 0 {
		b.WriteString("\n🎉 当日全员考勤正常，无迟到、早退、缺卡或旷工记录。")
		return title, b.String()
	}

	b.WriteString(fmt.Sprintf("\n**待核实异常明细（共 %d 人）**：\n", len(items)))
	limit := len(items)
	if limit > 20 {
		limit = 20
	}
	for i := 0; i < limit; i++ {
		it := items[i]
		shiftLabel := "白班"
		if it.ShiftCode == string(attendance.ShiftNight) {
			shiftLabel = "晚班"
		}
		b.WriteString(fmt.Sprintf("- %s (`%s`) | %s | **%s**\n",
			it.EmployeeName, it.EmployeeNo, shiftLabel, statusLabelForCard(it)))
	}
	if len(items) > 20 {
		b.WriteString(fmt.Sprintf("\n> 其余 %d 条异常请在 PC 考勤台账查看。请车间领班/文员核实后在飞书提交【代员工申请】补卡或请假。", len(items)-20))
	} else {
		b.WriteString("\n> 请车间领班/文员核实后，在飞书提交【代员工申请】补卡或请假。")
	}
	return title, b.String()
}

// SendAnomalySummaryToGroup queries daily_summary for (factoryName, dateStr) and sends a Feishu group card.
func (h *AttendanceUIHandler) SendAnomalySummaryToGroup(
	ctx context.Context,
	cache *db.HotCache,
	tenantID int64,
	factoryName, dateStr string,
	force bool,
) (int, error) {
	fName := normalizeMonthCloseFactory(factoryName)
	var encURL string
	var enabledInt int
	err := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT COALESCE(notify_webhook_url,''), COALESCE(notify_enabled,0)
		FROM attendance_feishu_config
		WHERE tenant_id = ? AND factory_name = ? AND deleted = 0`, tenantID, fName).Scan(&encURL, &enabledInt)
	if err != nil {
		return 0, fmt.Errorf("未配置 %s 飞书管理群推送", fName)
	}
	enabled := enabledInt != 0
	webhookURL := strings.TrimSpace(hikvision.DecryptSecretHex(encURL))
	if webhookURL == "" {
		return 0, fmt.Errorf("%s 未配置飞书群机器人 Webhook URL", fName)
	}
	if !force && !enabled {
		return 0, nil
	}

	if !force && cache != nil {
		dedupKey := fmt.Sprintf("attendance:feishu:notify:%d:%s:%s", tenantID, fName, dateStr)
		ok, rErr := cache.SetNX(ctx, dedupKey, "1", 24*time.Hour)
		if rErr == nil && !ok {
			return 0, nil
		}
	}

	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT COALESCE(employee_no,''), COALESCE(employee_name,''), COALESCE(shift_code,'DAY_SHIFT'),
		       COALESCE(status,0), COALESCE(late_minutes,0), COALESCE(early_minutes,0)
		FROM attendance_daily_summary
		WHERE tenant_id = ? AND deleted = 0
		  AND factory_name = ? AND attendance_date = ?
		ORDER BY CASE
			WHEN status IN (4,5,6) THEN 1
			WHEN status IN (1,2,3) THEN 2
			ELSE 3
		END, employee_no ASC`, tenantID, fName, dateStr)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var stats anomalyStats
	var anomalies []anomalyItem
	for rows.Next() {
		var it anomalyItem
		if err := rows.Scan(&it.EmployeeNo, &it.EmployeeName, &it.ShiftCode, &it.Status, &it.LateMinutes, &it.EarlyMinutes); err != nil {
			continue
		}
		stats.Total++
		switch it.Status {
		case attendance.StatusNormal, attendance.StatusRest:
			stats.Normal++
		case attendance.StatusLeave:
			stats.Leave++
		case attendance.StatusLate:
			stats.Late++
			anomalies = append(anomalies, it)
		case attendance.StatusEarly:
			stats.Early++
			anomalies = append(anomalies, it)
		case attendance.StatusLateAndEarly:
			stats.Late++
			stats.Early++
			anomalies = append(anomalies, it)
		case attendance.StatusMissingIn, attendance.StatusMissingOut:
			stats.Missing++
			anomalies = append(anomalies, it)
		case attendance.StatusAbsent:
			stats.Absent++
			anomalies = append(anomalies, it)
		}
	}

	title, md := buildAnomalySummaryMarkdown(fName, dateStr, stats, anomalies)
	if err := feishu.SendGroupWebhookCard(ctx, webhookURL, title, md); err != nil {
		return 0, err
	}
	log.Printf("[Attendance][Feishu] Sent anomaly summary for %s %s (total=%d anomalies=%d)", fName, dateStr, stats.Total, len(anomalies))
	return len(anomalies), nil
}

// SendAnomalySummaryWithWebhook sends anomaly summary using an explicit webhookUrl override if provided,
// otherwise falls back to attendance_feishu_config.
func (h *AttendanceUIHandler) SendAnomalySummaryWithWebhook(
	ctx context.Context,
	tenantID int64,
	factoryName, dateStr, webhookURL string,
) (int, error) {
	if strings.TrimSpace(webhookURL) == "" {
		return h.SendAnomalySummaryToGroup(ctx, nil, tenantID, factoryName, dateStr, true)
	}
	fName := normalizeMonthCloseFactory(factoryName)
	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT COALESCE(employee_no,''), COALESCE(employee_name,''), COALESCE(shift_code,'DAY_SHIFT'),
		       COALESCE(status,0), COALESCE(late_minutes,0), COALESCE(early_minutes,0)
		FROM attendance_daily_summary
		WHERE tenant_id = ? AND deleted = 0
		  AND factory_name = ? AND attendance_date = ?
		ORDER BY CASE
			WHEN status IN (4,5,6) THEN 1
			WHEN status IN (1,2,3) THEN 2
			ELSE 3
		END, employee_no ASC`, tenantID, fName, dateStr)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var stats anomalyStats
	var anomalies []anomalyItem
	for rows.Next() {
		var it anomalyItem
		if err := rows.Scan(&it.EmployeeNo, &it.EmployeeName, &it.ShiftCode, &it.Status, &it.LateMinutes, &it.EarlyMinutes); err != nil {
			continue
		}
		stats.Total++
		switch it.Status {
		case attendance.StatusNormal, attendance.StatusRest:
			stats.Normal++
		case attendance.StatusLeave:
			stats.Leave++
		case attendance.StatusLate:
			stats.Late++
			anomalies = append(anomalies, it)
		case attendance.StatusEarly:
			stats.Early++
			anomalies = append(anomalies, it)
		case attendance.StatusLateAndEarly:
			stats.Late++
			stats.Early++
			anomalies = append(anomalies, it)
		case attendance.StatusMissingIn, attendance.StatusMissingOut:
			stats.Missing++
			anomalies = append(anomalies, it)
		case attendance.StatusAbsent:
			stats.Absent++
			anomalies = append(anomalies, it)
		}
	}
	title, md := buildAnomalySummaryMarkdown(fName, dateStr, stats, anomalies)
	if err := feishu.SendGroupWebhookCard(ctx, strings.TrimSpace(webhookURL), title, md); err != nil {
		return 0, err
	}
	return len(anomalies), nil
}

// TriggerSendAnomalySummary POST /admin-api/attendance/feishu/send-anomaly-summary
func (h *AttendanceUIHandler) TriggerSendAnomalySummary(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		FactoryName string `json:"factoryName"`
		TargetDate  string `json:"targetDate"`
	}
	_ = c.ShouldBindJSON(&req)

	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	dateStr := strings.TrimSpace(req.TargetDate)
	if dateStr == "" {
		dateStr = time.Now().In(loc).AddDate(0, 0, -1).Format("2006-01-02")
	}
	fName := normalizeMonthCloseFactory(req.FactoryName)
	if fName == "" {
		fName = "新和厂区"
	}

	cnt, err := h.SendAnomalySummaryToGroup(c.Request.Context(), nil, tenantID, fName, dateStr, true)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": 0})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": fmt.Sprintf("已推送 %s %s 考勤异常汇总（异常 %d 人）", fName, dateStr, cnt), "data": cnt})
}

// StartFeishuDailyNotifier checks once per minute and sends yesterday's anomaly summary to configured management groups.
func (h *AttendanceUIHandler) StartFeishuDailyNotifier(ctx context.Context, cache *db.HotCache) {
	loc := db.ShanghaiLoc()
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			shNow := now.In(loc)
			hm := shNow.Format("15:04")
			yesterday := shNow.AddDate(0, 0, -1).Format("2006-01-02")

			rows, err := h.store.ReadDB.QueryContext(ctx, `
				SELECT tenant_id, factory_name, COALESCE(notify_time,'09:30')
				FROM attendance_feishu_config
				WHERE deleted = 0 AND notify_enabled = 1 AND notify_webhook_url != ''`)
			if err != nil {
				continue
			}
			type target struct {
				tenantID int64
				factory  string
				nTime    string
			}
			var targets []target
			for rows.Next() {
				var t target
				if err := rows.Scan(&t.tenantID, &t.factory, &t.nTime); err == nil {
					targets = append(targets, t)
				}
			}
			_ = rows.Close()

			for _, t := range targets {
				if strings.TrimSpace(t.nTime) == hm {
					if _, err := h.SendAnomalySummaryToGroup(ctx, cache, t.tenantID, t.factory, yesterday, false); err != nil {
						log.Printf("[Attendance][Feishu] Daily notify failed (%s %s): %v", t.factory, yesterday, err)
					}
				}
			}
		}
	}
}

type parsedProxyForm struct {
	ApplyType    string
	FactoryName  string
	EmployeeNo   string
	EmployeeName string
	StartTime    time.Time
	EndTime      time.Time
	Reason       string
}

func normalizeProxyApplyType(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	switch {
	case strings.Contains(s, "MAKEUP") || strings.Contains(s, "补卡") || strings.Contains(s, "补签"):
		return ProxyApplyMakeup
	case strings.Contains(s, "LEAVE") || strings.Contains(s, "请假") || strings.Contains(s, "休假"):
		return ProxyApplyLeave
	case strings.Contains(s, "OVERTIME") || strings.Contains(s, "加班"):
		return ProxyApplyOvertime
	case strings.Contains(s, "SHIFT") || strings.Contains(s, "调班"):
		return ProxyApplyShiftChange
	default:
		return ProxyApplyMakeup
	}
}

func parseFlexibleTime(raw string, loc *time.Location) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	layouts := []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.In(loc)
		}
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil && ms > 1000000000000 {
		return time.UnixMilli(ms).In(loc)
	}
	return time.Time{}
}

// parseFeishuProxyForm parses Feishu approval instance form JSON array into structured proxy application fields.
func parseFeishuProxyForm(formJSON string, loc *time.Location) parsedProxyForm {
	var out parsedProxyForm
	var widgets []struct {
		ID    string      `json:"id"`
		Name  string      `json:"name"`
		Value interface{} `json:"value"`
	}
	if err := json.Unmarshal([]byte(formJSON), &widgets); err != nil {
		return out
	}

	valToStr := func(v interface{}) string {
		if v == nil {
			return ""
		}
		switch t := v.(type) {
		case string:
			return strings.TrimSpace(t)
		case float64:
			return strconv.FormatInt(int64(t), 10)
		case map[string]interface{}:
			if start, ok := t["start"].(string); ok {
				return strings.TrimSpace(start)
			}
			if text, ok := t["text"].(string); ok {
				return strings.TrimSpace(text)
			}
		}
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	}

	for _, w := range widgets {
		id := strings.ToLower(strings.TrimSpace(w.ID))
		name := strings.TrimSpace(w.Name)

		// Handle dateInterval widget {"start":"...", "end":"..."}
		if m, ok := w.Value.(map[string]interface{}); ok {
			if s, ok1 := m["start"].(string); ok1 && out.StartTime.IsZero() {
				out.StartTime = parseFlexibleTime(s, loc)
			}
			if e, ok2 := m["end"].(string); ok2 && out.EndTime.IsZero() {
				out.EndTime = parseFlexibleTime(e, loc)
			}
		}

		val := valToStr(w.Value)
		if val == "" {
			continue
		}
		switch {
		case id == "apply_type" || strings.Contains(name, "申请类型") || strings.Contains(name, "考勤类型"):
			out.ApplyType = normalizeProxyApplyType(val)
		case id == "factory_name" || strings.Contains(name, "厂区"):
			out.FactoryName = normalizeMonthCloseFactory(val)
		case id == "employee_no" || strings.Contains(name, "工号"):
			out.EmployeeNo = val
		case id == "employee_name" || strings.Contains(name, "员工姓名") || name == "姓名" || strings.Contains(name, "代申请人员"):
			out.EmployeeName = val
		case id == "start_time" || strings.Contains(name, "开始时间") || strings.Contains(name, "补卡时间"):
			if t := parseFlexibleTime(val, loc); !t.IsZero() {
				out.StartTime = t
			}
		case id == "end_time" || strings.Contains(name, "结束时间"):
			if t := parseFlexibleTime(val, loc); !t.IsZero() {
				out.EndTime = t
			}
		case id == "reason" || strings.Contains(name, "事由") || strings.Contains(name, "原因") || strings.Contains(name, "备注"):
			out.Reason = val
		}
	}
	if out.ApplyType == "" {
		out.ApplyType = ProxyApplyMakeup
	}
	if out.FactoryName == "" {
		out.FactoryName = "新和厂区"
	}
	if out.EndTime.IsZero() && !out.StartTime.IsZero() {
		out.EndTime = out.StartTime
	}
	return out
}

func (h *AttendanceUIHandler) loadFeishuAppCredentials(ctx context.Context, tenantID int64) (string, string, error) {
	if h.store != nil && h.store.ReadDB != nil {
		var appID, encSecret string
		err := h.store.ReadDB.QueryRowContext(ctx, `
			SELECT COALESCE(app_id,''), COALESCE(app_secret,'')
			FROM system_feishu_app_config
			WHERE tenant_id = ? AND deleted = 0 LIMIT 1`, tenantID).Scan(&appID, &encSecret)
		if err == nil && strings.TrimSpace(appID) != "" && strings.TrimSpace(encSecret) != "" {
			plainSecret := strings.TrimSpace(hikvision.DecryptSecretHex(encSecret))
			if plainSecret != "" {
				return strings.TrimSpace(appID), plainSecret, nil
			}
		}
	}

	envAppID := strings.TrimSpace(os.Getenv("FEISHU_APP_ID"))
	envAppSecret := strings.TrimSpace(hikvision.DecryptSecretHex(strings.TrimSpace(os.Getenv("FEISHU_APP_SECRET"))))
	if envAppID != "" && envAppSecret != "" {
		return envAppID, envAppSecret, nil
	}
	return "", "", fmt.Errorf("未配置飞书应用 AppId/AppSecret，请在飞书配置中设置或配置 FEISHU_APP_ID/FEISHU_APP_SECRET")
}

func (h *AttendanceUIHandler) resolveEmployeeForProxy(ctx context.Context, tenantID int64, factoryName, empNo, empName string) (string, string, string) {
	fName := normalizeMonthCloseFactory(factoryName)
	if fName == "" {
		fName = "新和厂区"
	}
	if strings.TrimSpace(empNo) != "" {
		prefixed := attendance.FormatFactoryEmployeeNo(empNo, fName)
		var dbNo, dbName, dbFac string
		if err := h.store.ReadDB.QueryRowContext(ctx, `
			SELECT employee_no, name, factory_name FROM attendance_employee
			WHERE tenant_id = ? AND deleted = 0 AND (employee_no = ? OR employee_no = ?)
			ORDER BY CASE WHEN factory_name = ? THEN 0 ELSE 1 END LIMIT 1`,
			tenantID, prefixed, strings.TrimSpace(empNo), fName).Scan(&dbNo, &dbName, &dbFac); err == nil {
			return dbNo, dbName, dbFac
		}
		return prefixed, strings.TrimSpace(empName), fName
	}
	if strings.TrimSpace(empName) != "" {
		var dbNo, dbName, dbFac string
		if err := h.store.ReadDB.QueryRowContext(ctx, `
			SELECT employee_no, name, factory_name FROM attendance_employee
			WHERE tenant_id = ? AND deleted = 0 AND name = ?
			ORDER BY CASE WHEN factory_name = ? THEN 0 ELSE 1 END LIMIT 1`,
			tenantID, strings.TrimSpace(empName), fName).Scan(&dbNo, &dbName, &dbFac); err == nil {
			return dbNo, dbName, dbFac
		}
	}
	return "", strings.TrimSpace(empName), fName
}

// applyProxyApplication persists and applies a proxy attendance request (MAKEUP / LEAVE / OVERTIME / SHIFT_CHANGE).
func (h *AttendanceUIHandler) applyProxyApplication(
	ctx context.Context,
	tenantID int64,
	applyType, factoryName, empNo, empName string,
	startTime, endTime time.Time,
	hours float64,
	reason, applicantName, instanceCode string,
) error {
	if startTime.IsZero() {
		return fmt.Errorf("开始/补卡时间不能为空")
	}
	if endTime.IsZero() {
		endTime = startTime
	}
	applyType = normalizeProxyApplyType(applyType)
	resolvedNo, resolvedName, resolvedFactory := h.resolveEmployeeForProxy(ctx, tenantID, factoryName, empNo, empName)
	if resolvedNo == "" {
		return fmt.Errorf("未找到匹配的考勤员工（工号=%s, 姓名=%s, 厂区=%s）", empNo, empName, factoryName)
	}

	// Enforce month-close lock before mutating attendance data.
	if closedYM, closedFac := h.findClosedMonthInRange(ctx, tenantID, resolvedFactory, startTime, endTime); closedYM != "" {
		return fmt.Errorf("%s %s 已完成月结封档锁账，禁止代申请写入", closedFac, closedYM)
	}

	// Idempotency check by Feishu instance code.
	if strings.TrimSpace(instanceCode) != "" {
		var exists int
		_ = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM attendance_proxy_application
			WHERE tenant_id = ? AND feishu_instance_code = ? AND deleted = 0`,
			tenantID, strings.TrimSpace(instanceCode)).Scan(&exists)
		if exists > 0 {
			return nil
		}
	}

	if hours <= 0 && endTime.After(startTime) {
		hours = endTime.Sub(startTime).Hours()
	}

	applied := false
	loc := db.ShanghaiLoc()

	switch applyType {
	case ProxyApplyMakeup:
		stStr := startTime.In(loc).Format("2006-01-02 15:04:05")
		_, err := h.store.ExecWrite(ctx, `
			INSERT INTO attendance_raw_record
			(tenant_id, device_sn, channel_no, direction, employee_no, employee_name, card_number,
			 punch_time, raw_punch_time, calibration_offset_seconds, verify_mode, source_type, process_status, raw_payload, access_type, auth_result, factory_name, deleted)
			VALUES (?,'FEISHU_PROXY',1,0,?,?,'',?,?,0,'PROXY','FEISHU_PROXY',0,?,1,1,?,0)`,
			tenantID, resolvedNo, resolvedName, stStr, stStr,
			fmt.Sprintf(`{"applicant":"%s","instanceCode":"%s","reason":"%s"}`, applicantName, instanceCode, reason),
			resolvedFactory)
		if err != nil {
			return err
		}
		applied = true
	case ProxyApplyLeave:
		_, err := h.store.ExecWrite(ctx, `
			INSERT INTO attendance_leave_record
			(tenant_id, factory_name, employee_no, employee_name, leave_type, start_time, end_time, leave_hours, approval_status, deleted)
			VALUES (?,?,?,?,'代申请请假',?,?,?,1,0)`,
			tenantID, resolvedFactory, resolvedNo, resolvedName,
			startTime.In(loc).Format("2006-01-02 15:04:05"),
			endTime.In(loc).Format("2006-01-02 15:04:05"),
			hours)
		if err != nil {
			return err
		}
		applied = true
	default:
		applied = true
	}

	appliedInt := 0
	if applied {
		appliedInt = 1
	}
	_, err := h.store.ExecWrite(ctx, `
		INSERT INTO attendance_proxy_application
		(tenant_id, factory_name, employee_no, employee_name, apply_type, start_time, end_time, hours, reason, applicant_name, feishu_instance_code, approval_status, applied_to_attendance, deleted)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,1,?,0)`,
		tenantID, resolvedFactory, resolvedNo, resolvedName, applyType,
		startTime.In(loc).Format("2006-01-02 15:04:05"),
		endTime.In(loc).Format("2006-01-02 15:04:05"),
		hours, reason, applicantName, strings.TrimSpace(instanceCode), appliedInt)
	if err != nil {
		return err
	}

	if h.useCase != nil && (applyType == ProxyApplyMakeup || applyType == ProxyApplyLeave) {
		startD := time.Date(startTime.In(loc).Year(), startTime.In(loc).Month(), startTime.In(loc).Day(), 0, 0, 0, 0, loc)
		if applyType == ProxyApplyMakeup && startTime.In(loc).Hour() < 11 {
			startD = startD.AddDate(0, 0, -1)
		}
		endD := time.Date(endTime.In(loc).Year(), endTime.In(loc).Month(), endTime.In(loc).Day(), 0, 0, 0, 0, loc)
		_, _ = h.useCase.Recalculate(ctx, attendance.RecalculateRequest{
			TenantID:    tenantID,
			StartDate:   startD,
			EndDate:     endD,
			EmployeeNo:  resolvedNo,
			FactoryName: resolvedFactory,
		})
	}
	return nil
}

// HandleAttendanceFeishuApproval is invoked from FeishuWebhookHandler when an approval_instance callback arrives.
func (h *AttendanceUIHandler) HandleAttendanceFeishuApproval(ctx context.Context, approvalCode, instanceCode, status, operator string) {
	if !strings.EqualFold(strings.TrimSpace(status), "APPROVED") || strings.TrimSpace(instanceCode) == "" {
		return
	}
	tenantID := int64(1)
	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT factory_name, COALESCE(proxy_approval_code,'')
		FROM attendance_feishu_config
		WHERE tenant_id = ? AND deleted = 0 AND proxy_approval_code != ''`, tenantID)
	if err != nil {
		return
	}
	matchedFactory := ""
	for rows.Next() {
		var fName, codes string
		if err := rows.Scan(&fName, &codes); err == nil {
			if approvalCodeMatches(codes, approvalCode) {
				matchedFactory = fName
				break
			}
		}
	}
	rows.Close()
	if matchedFactory == "" {
		return
	}

	appID, appSecret, err := h.loadFeishuAppCredentials(ctx, tenantID)
	if err != nil {
		log.Printf("[Attendance][Feishu] Load credentials failed for proxy approval %s: %v", instanceCode, err)
		return
	}
	detail, err := feishu.NewClient(appID, appSecret).GetApprovalInstance(ctx, instanceCode)
	if err != nil {
		log.Printf("[Attendance][Feishu] Fetch approval instance %s failed: %v", instanceCode, err)
		return
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	parsed := parseFeishuProxyForm(detail.Form, loc)
	if parsed.FactoryName == "" {
		parsed.FactoryName = matchedFactory
	}
	applicant := strings.TrimSpace(operator)
	if applicant == "" {
		applicant = detail.UserID
	}

	if err := h.applyProxyApplication(
		ctx, tenantID,
		parsed.ApplyType, parsed.FactoryName, parsed.EmployeeNo, parsed.EmployeeName,
		parsed.StartTime, parsed.EndTime, 0, parsed.Reason, applicant, instanceCode,
	); err != nil {
		log.Printf("[Attendance][Feishu] Apply proxy approval %s failed: %v", instanceCode, err)
		return
	}
	log.Printf("[Attendance][Feishu] Applied proxy approval %s (%s %s %s)",
		instanceCode, parsed.ApplyType, parsed.FactoryName, parsed.EmployeeName)
}

// PageProxyApplications GET /admin-api/attendance/proxy-apply/page
func (h *AttendanceUIHandler) PageProxyApplications(c *gin.Context) {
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

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT COUNT(*) FROM attendance_proxy_application WHERE tenant_id = ? AND deleted = 0`, tenantID).Scan(&total)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, factory_name, employee_no, employee_name, apply_type, start_time, end_time,
		       COALESCE(hours,0), COALESCE(reason,''), COALESCE(applicant_name,''),
		       COALESCE(feishu_instance_code,''), approval_status, applied_to_attendance, create_time
		FROM attendance_proxy_application
		WHERE tenant_id = ? AND deleted = 0
		ORDER BY id DESC LIMIT ? OFFSET ?`, tenantID, pageSize, offset)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": gin.H{"list": []gin.H{}, "total": 0}})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var fName, empNo, empName, aType, reason, applicant, instCode string
		var st, ct db.LocalTime
		var et db.NullLocalTime
		var hours float64
		var status, appliedInt int
		if err := rows.Scan(&id, &fName, &empNo, &empName, &aType, &st, &et, &hours, &reason, &applicant, &instCode, &status, &appliedInt, &ct); err == nil {
			item := gin.H{
				"id":                  id,
				"factoryName":         fName,
				"employeeNo":          empNo,
				"employeeName":        empName,
				"applyType":           aType,
				"startTime":           st.Time.Format("2006-01-02 15:04:05"),
				"hours":               hours,
				"reason":              reason,
				"applicantName":       applicant,
				"feishuInstanceCode":  instCode,
				"approvalStatus":      status,
				"appliedToAttendance": appliedInt != 0,
				"createTime":          ct.Time.Format("2006-01-02 15:04:05"),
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

// CreateProxyApplication POST /admin-api/attendance/proxy-apply/create
func (h *AttendanceUIHandler) CreateProxyApplication(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		FactoryName   string  `json:"factoryName"`
		EmployeeNo    string  `json:"employeeNo"`
		EmployeeName  string  `json:"employeeName"`
		ApplyType     string  `json:"applyType"`
		StartTime     string  `json:"startTime"`
		EndTime       string  `json:"endTime"`
		Hours         float64 `json:"hours"`
		Reason        string  `json:"reason"`
		ApplicantName string  `json:"applicantName"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	st := parseFlexibleTime(req.StartTime, loc)
	et := parseFlexibleTime(req.EndTime, loc)
	applicant := strings.TrimSpace(req.ApplicantName)
	if applicant == "" {
		applicant = strings.TrimSpace(c.GetString("username"))
	}
	if applicant == "" {
		applicant = "车间领班/文员"
	}

	if err := h.applyProxyApplication(
		c.Request.Context(), tenantID,
		req.ApplyType, req.FactoryName, req.EmployeeNo, req.EmployeeName,
		st, et, req.Hours, req.Reason, applicant, "",
	); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "代申请已生效并完成考勤重算", "data": true})
}
