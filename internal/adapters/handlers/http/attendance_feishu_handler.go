package http

import (
	"context"
	"database/sql"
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
	if h.store == nil || h.store.WriteDB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = h.store.EnsureColumn(ctx, "attendance_proxy_application", "leave_type", "TEXT NOT NULL DEFAULT ''")
	_ = h.store.EnsureColumn(ctx, "attendance_leave_record", "feishu_instance_code", "TEXT NOT NULL DEFAULT ''")
	_ = h.store.EnsureColumn(ctx, "attendance_leave_record", "reason", "TEXT NOT NULL DEFAULT ''")

	// 确保审批与协同下存在可见的「飞书审批流配置」菜单 (id=13050)，并赋权给拥有 148/149 权限的角色
	_, _ = h.store.ExecWrite(ctx, `
		INSERT INTO system_menu (
			id, name, permission, type, sort, parent_id, path, icon,
			component, component_name, status, visible, keep_alive, always_show, deleted
		)
		SELECT
			13050, '飞书审批流配置', 'attendance:feishu:config', 2, 5, 148, 'manager/feishu-approval-flow', 'ep:connection',
			'attendance/config/feishuFlow', 'FeishuApprovalFlowConfig', 0, 1, 1, 1, 0
		WHERE EXISTS (SELECT 1 FROM system_menu WHERE id = 148 AND deleted = 0)
		ON CONFLICT (id) DO UPDATE SET
			name = excluded.name,
			permission = excluded.permission,
			sort = excluded.sort,
			parent_id = excluded.parent_id,
			path = excluded.path,
			icon = excluded.icon,
			component = excluded.component,
			component_name = excluded.component_name,
			status = 0,
			visible = 1,
			deleted = 0`)

	_, _ = h.store.ExecWrite(ctx, `
		INSERT INTO system_role_menu (role_id, menu_id, tenant_id, deleted)
		SELECT DISTINCT rm.role_id, 13050, rm.tenant_id, 0
		FROM system_role_menu rm
		WHERE rm.menu_id IN (148, 149) AND rm.deleted = 0
		  AND NOT EXISTS (
			SELECT 1 FROM system_role_menu x
			WHERE x.role_id = rm.role_id AND x.menu_id = 13050 AND x.deleted = 0
		  )`)

	_, _ = h.store.ExecWrite(ctx, `
		INSERT INTO system_role_menu (role_id, menu_id, tenant_id, deleted)
		SELECT r.id, 13050, r.tenant_id, 0
		FROM system_role r
		WHERE r.id = 165 AND r.deleted = 0
		  AND EXISTS (SELECT 1 FROM system_menu WHERE id = 13050 AND deleted = 0)
		  AND NOT EXISTS (
			SELECT 1 FROM system_role_menu x
			WHERE x.role_id = r.id AND x.menu_id = 13050 AND x.deleted = 0
		  )`)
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
		if err := hikvision.ValidateExternalURL(rawURL, true); err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "非法的飞书 Webhook 地址: " + err.Error(), "data": false})
			return
		}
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
	if codes := splitApprovalCodes(req.ProxyApprovalCode); len(codes) > 0 {
		go h.subscribeCodesBackground(tenantID, codes)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func splitApprovalCodes(raw string) []string {
	cleaned := strings.ReplaceAll(raw, "，", ",")
	var out []string
	seen := make(map[string]bool)
	for _, p := range strings.Split(cleaned, ",") {
		c := strings.TrimSpace(p)
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

func (h *AttendanceUIHandler) subscribeCodesBackground(tenantID int64, codes []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	appID, appSecret, err := h.loadFeishuAppCredentials(ctx, tenantID)
	if err != nil {
		return
	}
	client := feishu.NewClient(appID, appSecret)
	for _, code := range codes {
		if sErr := client.SubscribeApproval(ctx, code); sErr != nil {
			log.Printf("[Attendance][Feishu] Auto-subscribe approval %s failed: %v", code, sErr)
		} else {
			log.Printf("[Attendance][Feishu] Subscribed approval %s successfully", code)
		}
	}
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
	if strings.Contains(rawSec, "******") {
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
	cache *db.HotCache,
	tenantID int64,
	factoryName, dateStr, webhookURL string,
	force bool,
) (int, error) {
	trimmedWebhook := strings.TrimSpace(webhookURL)
	if trimmedWebhook == "" {
		return h.SendAnomalySummaryToGroup(ctx, cache, tenantID, factoryName, dateStr, force)
	}
	if err := hikvision.ValidateExternalURL(trimmedWebhook, true); err != nil {
		return 0, fmt.Errorf("非法的飞书 Webhook 地址: %w", err)
	}
	fName := normalizeMonthCloseFactory(factoryName)
	if !force && cache != nil {
		dedupKey := fmt.Sprintf("attendance:feishu:notify:%d:%s:%s", tenantID, fName, dateStr)
		ok, _ := cache.SetNX(ctx, dedupKey, "1", 24*time.Hour)
		if !ok {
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
	LeaveType    string
	FactoryName  string
	EmployeeNo   string
	EmployeeName string
	StartTime    time.Time
	EndTime      time.Time
	Hours        float64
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
		return ""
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

type feishuRawFormWidget struct {
	ID       string      `json:"id"`
	CustomID string      `json:"custom_id"`
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Value    interface{} `json:"value"`
}

func normalizeProxyFactory(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case low == "xinhe" || strings.Contains(low, "新和"):
		return "新和厂区"
	case low == "aotou" || strings.Contains(low, "鳌头"):
		return "鳌头厂区"
	default:
		return normalizeMonthCloseFactory(raw)
	}
}

func normalizeProxyLeaveType(raw string) string {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "personal":
		return "事假"
	case "sick":
		return "病假"
	case "annual":
		return "年假"
	case "comp":
		return "调休"
	case "bereavement":
		return "婚丧假"
	case "injury":
		return "工伤"
	case "maternity":
		return "产假"
	default:
		return s
	}
}

func extractWidgetText(v interface{}) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case map[string]interface{}:
		for _, k := range []string{"text", "label", "name", "value", "start", "key"} {
			if s, ok := t[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	case []interface{}:
		var parts []string
		for _, el := range t {
			if s := extractWidgetText(el); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ",")
	}
	return strings.TrimSpace(fmt.Sprintf("%v", v))
}

func applyWidgetsToParsedForm(widgets []feishuRawFormWidget, target *parsedProxyForm, loc *time.Location) {
	for _, w := range widgets {
		id := strings.ToLower(strings.TrimSpace(w.CustomID))
		if id == "" {
			id = strings.ToLower(strings.TrimSpace(w.ID))
		}
		rawID := strings.ToLower(strings.TrimSpace(w.ID))
		name := strings.TrimSpace(w.Name)

		// Handle dateInterval widget {"start":"...", "end":"...", "interval": 8}
		if m, ok := w.Value.(map[string]interface{}); ok {
			if s, ok1 := m["start"].(string); ok1 && target.StartTime.IsZero() {
				target.StartTime = parseFlexibleTime(s, loc)
			}
			if e, ok2 := m["end"].(string); ok2 && target.EndTime.IsZero() {
				target.EndTime = parseFlexibleTime(e, loc)
			}
			if iv, ok3 := m["interval"].(float64); ok3 && iv > 0 && target.Hours <= 0 {
				target.Hours = iv
			}
		}

		val := extractWidgetText(w.Value)
		if val == "" {
			continue
		}
		switch {
		case id == "apply_type" || rawID == "apply_type" || strings.Contains(name, "申请类型") || strings.Contains(name, "考勤类型"):
			if norm := normalizeProxyApplyType(val); norm != "" {
				target.ApplyType = norm
			}
		case id == "leave_type" || rawID == "leave_type" || strings.Contains(name, "请假类型") || strings.Contains(name, "假期类型") || strings.Contains(name, "假别"):
			target.LeaveType = normalizeProxyLeaveType(val)
			if target.ApplyType == "" {
				target.ApplyType = ProxyApplyLeave
			}
		case id == "factory_name" || rawID == "factory_name" || strings.Contains(name, "厂区"):
			if f := normalizeProxyFactory(val); f != "" {
				target.FactoryName = f
			}
		case id == "employee_no" || rawID == "employee_no" || strings.Contains(name, "工号"):
			target.EmployeeNo = val
		case id == "employee_name" || rawID == "employee_name" || strings.Contains(name, "员工姓名") || name == "姓名" || strings.Contains(name, "代申请人员") || strings.Contains(name, "被代请假人") || strings.Contains(name, "请假人"):
			target.EmployeeName = val
		case id == "start_time" || rawID == "start_time" || strings.Contains(name, "开始时间") || strings.Contains(name, "补卡时间"):
			if t := parseFlexibleTime(val, loc); !t.IsZero() {
				target.StartTime = t
			}
		case id == "end_time" || rawID == "end_time" || strings.Contains(name, "结束时间"):
			if t := parseFlexibleTime(val, loc); !t.IsZero() {
				target.EndTime = t
			}
		case id == "hours" || id == "duration" || rawID == "hours" || rawID == "duration" || strings.Contains(name, "时长") || strings.Contains(name, "小时"):
			if h, err := strconv.ParseFloat(val, 64); err == nil && h > 0 {
				target.Hours = h
			}
		case id == "reason" || rawID == "reason" || strings.Contains(name, "事由") || strings.Contains(name, "原因") || strings.Contains(name, "备注"):
			target.Reason = val
		}
	}
}

func finalizeParsedProxyForm(out *parsedProxyForm, approvalName string) {
	if out.ApplyType == "" {
		if out.LeaveType != "" || strings.Contains(approvalName, "请假") || strings.Contains(approvalName, "休假") {
			out.ApplyType = ProxyApplyLeave
		} else {
			out.ApplyType = ProxyApplyMakeup
		}
	}
	if out.ApplyType == ProxyApplyLeave && out.LeaveType == "" {
		out.LeaveType = "事假"
	}
	if out.FactoryName == "" {
		out.FactoryName = "新和厂区"
	}
	if out.EndTime.IsZero() && !out.StartTime.IsZero() {
		out.EndTime = out.StartTime
	}
	if out.Hours <= 0 && !out.StartTime.IsZero() && out.EndTime.After(out.StartTime) {
		out.Hours = out.EndTime.Sub(out.StartTime).Hours()
	}
}

// parseFeishuProxyForms parses Feishu approval form JSON (supporting both single forms and fieldList detail rows).
func parseFeishuProxyForms(formJSON, approvalName string, loc *time.Location) []parsedProxyForm {
	var widgets []feishuRawFormWidget
	if err := json.Unmarshal([]byte(formJSON), &widgets); err != nil {
		return nil
	}

	var master parsedProxyForm
	applyWidgetsToParsedForm(widgets, &master, loc)

	var detailForms []parsedProxyForm
	for _, w := range widgets {
		if !strings.EqualFold(w.Type, "fieldList") && !strings.Contains(strings.ToLower(w.ID), "detail") && !strings.Contains(w.Name, "明细") {
			continue
		}
		rawRows, ok := w.Value.([]interface{})
		if !ok {
			continue
		}
		for _, rawRow := range rawRows {
			rowBytes, err := json.Marshal(rawRow)
			if err != nil {
				continue
			}
			var rowWidgets []feishuRawFormWidget
			if err := json.Unmarshal(rowBytes, &rowWidgets); err != nil || len(rowWidgets) == 0 {
				continue
			}
			item := master
			item.EmployeeNo = ""
			item.EmployeeName = ""
			applyWidgetsToParsedForm(rowWidgets, &item, loc)
			if item.EmployeeNo == "" && item.EmployeeName == "" {
				continue
			}
			finalizeParsedProxyForm(&item, approvalName)
			detailForms = append(detailForms, item)
		}
	}

	if len(detailForms) > 0 {
		return detailForms
	}

	finalizeParsedProxyForm(&master, approvalName)
	return []parsedProxyForm{master}
}

// parseFeishuProxyForm parses the primary proxy form entry for backwards compatibility.
func parseFeishuProxyForm(formJSON string, loc *time.Location) parsedProxyForm {
	items := parseFeishuProxyForms(formJSON, "", loc)
	if len(items) == 0 {
		return parsedProxyForm{ApplyType: ProxyApplyMakeup, FactoryName: "新和厂区"}
	}
	return items[0]
}

// buildFeishuProxyFormJSON dynamically maps PC proxy fields onto an existing Feishu approval template's widgets.
func buildFeishuProxyFormJSON(
	widgets []feishu.ApprovalWidget,
	applyType, leaveType, factoryName, empNo, empName string,
	startTime, endTime time.Time,
	hours float64,
	reason string,
) string {
	loc := db.ShanghaiLoc()
	if endTime.IsZero() {
		endTime = startTime
	}
	if hours <= 0 && endTime.After(startTime) {
		hours = endTime.Sub(startTime).Hours()
	}

	applyLabel := "请假"
	switch normalizeProxyApplyType(applyType) {
	case ProxyApplyMakeup:
		applyLabel = "补卡"
	case ProxyApplyOvertime:
		applyLabel = "加班"
	case ProxyApplyShiftChange:
		applyLabel = "调班"
	}

	matchOption := func(opts []feishu.ApprovalWidgetOption, target string) string {
		if len(opts) == 0 {
			return target
		}
		low := strings.ToLower(strings.TrimSpace(target))
		for _, opt := range opts {
			if strings.ToLower(strings.TrimSpace(opt.Key)) == low ||
				strings.ToLower(strings.TrimSpace(opt.Text)) == low ||
				strings.Contains(strings.ToLower(opt.Text), low) {
				if opt.Key != "" {
					return opt.Key
				}
				return opt.Text
			}
		}
		if opts[0].Key != "" {
			return opts[0].Key
		}
		return target
	}

	buildWidgetItem := func(w feishu.ApprovalWidget) (map[string]interface{}, bool) {
		keyID := strings.ToLower(strings.TrimSpace(w.CustomID))
		if keyID == "" {
			keyID = strings.ToLower(strings.TrimSpace(w.ID))
		}
		name := strings.TrimSpace(w.Name)
		wType := strings.TrimSpace(w.Type)

		var val interface{}
		switch {
		case keyID == "apply_type" || strings.Contains(name, "申请类型") || strings.Contains(name, "考勤类型"):
			val = matchOption(w.Options, applyLabel)
		case keyID == "leave_type" || strings.Contains(name, "请假类型") || strings.Contains(name, "假期类型") || strings.Contains(name, "假别"):
			if leaveType != "" {
				val = matchOption(w.Options, leaveType)
			}
		case keyID == "factory_name" || strings.Contains(name, "厂区"):
			val = matchOption(w.Options, factoryName)
		case keyID == "employee_no" || strings.Contains(name, "工号"):
			val = empNo
		case keyID == "employee_name" || strings.Contains(name, "员工姓名") || name == "姓名" || strings.Contains(name, "代申请人员") || strings.Contains(name, "被代请假人") || strings.Contains(name, "请假人"):
			val = empName
		case keyID == "start_time" || strings.Contains(name, "开始时间") || strings.Contains(name, "补卡时间") || strings.EqualFold(wType, "dateInterval"):
			if strings.EqualFold(wType, "dateInterval") {
				val = map[string]interface{}{
					"start": startTime.In(loc).Format(time.RFC3339),
					"end":   endTime.In(loc).Format(time.RFC3339),
				}
			} else {
				val = startTime.In(loc).Format(time.RFC3339)
			}
		case keyID == "end_time" || strings.Contains(name, "结束时间"):
			val = endTime.In(loc).Format(time.RFC3339)
		case keyID == "hours" || keyID == "duration" || strings.Contains(name, "时长") || strings.Contains(name, "小时"):
			if hours > 0 {
				val = hours
			}
		case keyID == "reason" || strings.Contains(name, "事由") || strings.Contains(name, "原因") || strings.Contains(name, "备注"):
			if strings.TrimSpace(reason) != "" {
				val = reason
			} else {
				val = applyLabel + "申请"
			}
		}

		if val == nil || val == "" {
			return nil, false
		}
		item := map[string]interface{}{
			"id":    w.ID,
			"type":  wType,
			"value": val,
		}
		if strings.TrimSpace(w.CustomID) != "" {
			item["custom_id"] = w.CustomID
		}
		return item, true
	}

	var formEntries []interface{}
	detailBuckets := make(map[string][]map[string]interface{})
	var detailOrder []string

	for _, w := range widgets {
		item, ok := buildWidgetItem(w)
		if !ok {
			continue
		}
		if w.ParentWidgetID != "" {
			if _, exists := detailBuckets[w.ParentWidgetID]; !exists {
				detailOrder = append(detailOrder, w.ParentWidgetID)
			}
			detailBuckets[w.ParentWidgetID] = append(detailBuckets[w.ParentWidgetID], item)
		} else {
			formEntries = append(formEntries, item)
		}
	}
	for _, parentID := range detailOrder {
		formEntries = append(formEntries, map[string]interface{}{
			"id":    parentID,
			"type":  "fieldList",
			"value": [][]map[string]interface{}{detailBuckets[parentID]},
		})
	}
	raw, _ := json.Marshal(formEntries)
	return string(raw)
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

func (h *AttendanceUIHandler) findHrmEmployeeID(ctx context.Context, tenantID int64, factoryName, empNo, empName string) int64 {
	if h.store == nil || h.store.ReadDB == nil {
		return 0
	}
	var hrmEmpID int64
	if strings.TrimSpace(empNo) != "" {
		_ = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT id FROM hrm_employee WHERE tenant_id=? AND deleted=0 AND job_number=? AND work_address=? ORDER BY id ASC LIMIT 1`,
			tenantID, empNo, factoryName).Scan(&hrmEmpID)
		if hrmEmpID == 0 {
			stripped := attendance.StripFactoryPrefix(empNo)
			_ = h.store.ReadDB.QueryRowContext(ctx, `
				SELECT id FROM hrm_employee WHERE tenant_id=? AND deleted=0 AND (job_number=? OR job_number=?) ORDER BY id ASC LIMIT 1`,
				tenantID, empNo, stripped).Scan(&hrmEmpID)
		}
	}
	if hrmEmpID == 0 && strings.TrimSpace(empName) != "" {
		_ = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT id FROM hrm_employee WHERE tenant_id=? AND deleted=0 AND name=? AND work_address=? ORDER BY id ASC LIMIT 1`,
			tenantID, empName, factoryName).Scan(&hrmEmpID)
	}
	return hrmEmpID
}

func formatWithdrawAuditNote(newStatus int, operator, remark string) string {
	statusWord := "已撤回"
	if newStatus == 2 {
		statusWord = "已驳回"
	}
	op := strings.TrimSpace(operator)
	rmk := strings.TrimSpace(remark)
	switch {
	case op != "" && rmk != "":
		return fmt.Sprintf("【%s：%s %s】", statusWord, op, rmk)
	case op != "":
		return fmt.Sprintf("【%s：%s】", statusWord, op)
	case rmk != "":
		return fmt.Sprintf("【%s：%s】", statusWord, rmk)
	default:
		return fmt.Sprintf("【%s】", statusWord)
	}
}

func appendRemarkNote(existing, note string) string {
	existing = strings.TrimSpace(existing)
	note = strings.TrimSpace(note)
	if note == "" {
		return existing
	}
	if strings.Contains(existing, note) {
		return existing
	}
	if existing == "" {
		return note
	}
	return existing + " " + note
}

func (h *AttendanceUIHandler) syncSingleLeaveToHrm(
	ctx context.Context,
	tenantID int64,
	factoryName, empNo, empName, leaveType, startStr, endStr string,
	hours float64,
	reason, procID string,
	hrmAppStatus, deletedInt int,
) {
	if h.store == nil || strings.TrimSpace(procID) == "" {
		return
	}
	hrmEmpID := h.findHrmEmployeeID(ctx, tenantID, factoryName, empNo, empName)
	if hrmEmpID == 0 {
		return
	}
	days := hours / 8.0
	if days <= 0 {
		days = 1.0
	}
	_, _ = h.store.ExecWrite(ctx, `
		INSERT INTO hrm_attendance_leave
		(employee_id, type, start_time, end_time, day, reason, remark, approval_status, process_instance_id, tenant_id, deleted)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (process_instance_id) DO UPDATE SET
			employee_id = excluded.employee_id,
			type = excluded.type,
			start_time = excluded.start_time,
			end_time = excluded.end_time,
			day = excluded.day,
			reason = excluded.reason,
			approval_status = excluded.approval_status,
			deleted = excluded.deleted,
			update_time = datetime('now', '+8 hours')`,
		hrmEmpID, leaveType, startStr, endStr, days, reason, "车间代申请联动["+factoryName+"]", hrmAppStatus, procID, tenantID, deletedInt)
}

func (h *AttendanceUIHandler) notifyProxyLeaveResult(ctx context.Context, tenantID int64, factoryName, title, color, markdown string) {
	if h.store == nil || h.store.ReadDB == nil {
		return
	}
	var encURL string
	err := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT COALESCE(notify_webhook_url,'') FROM attendance_feishu_config
		WHERE tenant_id = ? AND factory_name = ? AND deleted = 0 LIMIT 1`, tenantID, factoryName).Scan(&encURL)
	if err != nil || strings.TrimSpace(encURL) == "" {
		return
	}
	webhookURL := strings.TrimSpace(hikvision.DecryptSecretHex(encURL))
	if webhookURL == "" {
		return
	}
	if sErr := feishu.SendGroupWebhookCardWithColor(ctx, webhookURL, title, color, markdown); sErr != nil {
		log.Printf("[Attendance][ProxyApply] Group webhook notify failed (%s): %v", factoryName, sErr)
	}
}

// applyProxyApplication persists and applies a proxy attendance request (MAKEUP / LEAVE / OVERTIME / SHIFT_CHANGE).
func (h *AttendanceUIHandler) applyProxyApplication(
	ctx context.Context,
	tenantID int64,
	applyType, leaveType, factoryName, empNo, empName string,
	startTime, endTime time.Time,
	hours float64,
	reason, applicantName, instanceCode string,
	notifyGroup bool,
) error {
	if startTime.IsZero() {
		return fmt.Errorf("开始/补卡时间不能为空")
	}
	if endTime.IsZero() {
		endTime = startTime
	}
	if norm := normalizeProxyApplyType(applyType); norm != "" {
		applyType = norm
	} else {
		applyType = ProxyApplyMakeup
	}
	leaveType = strings.TrimSpace(leaveType)
	if applyType == ProxyApplyLeave && leaveType == "" {
		leaveType = "事假"
	}

	resolvedNo, resolvedName, resolvedFactory := h.resolveEmployeeForProxy(ctx, tenantID, factoryName, empNo, empName)
	if resolvedNo == "" {
		return fmt.Errorf("未找到匹配的考勤员工（工号=%s, 姓名=%s, 厂区=%s）", empNo, empName, factoryName)
	}

	// Enforce month-close lock before mutating attendance data.
	if closedYM, closedFac := h.findClosedMonthInRange(ctx, tenantID, resolvedFactory, startTime, endTime); closedYM != "" {
		return fmt.Errorf("%s %s 已完成月结封档锁账，禁止代申请写入", closedFac, closedYM)
	}

	instCode := strings.TrimSpace(instanceCode)
	// Idempotency check by Feishu instance code (only skip if already APPROVED & applied).
	if instCode != "" {
		var exists int
		_ = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM attendance_proxy_application
			WHERE tenant_id = ? AND feishu_instance_code = ? AND approval_status = 1 AND deleted = 0`,
			tenantID, instCode).Scan(&exists)
		if exists > 0 {
			return nil
		}
	}

	if hours <= 0 && endTime.After(startTime) {
		hours = endTime.Sub(startTime).Hours()
	}

	applied := false
	loc := db.ShanghaiLoc()
	stStr := startTime.In(loc).Format("2006-01-02 15:04:05")
	etStr := endTime.In(loc).Format("2006-01-02 15:04:05")
	appliedInt := 1

	var leaveRowID int64
	if err := h.store.WithWriteTx(ctx, func(tx *sql.Tx) error {
		switch applyType {
		case ProxyApplyMakeup:
			rawPayloadBytes, _ := json.Marshal(map[string]string{
				"applicant":    applicantName,
				"instanceCode": instCode,
				"reason":       reason,
			})
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO attendance_raw_record
				(tenant_id, device_sn, channel_no, direction, employee_no, employee_name, card_number,
				 punch_time, raw_punch_time, calibration_offset_seconds, verify_mode, source_type, process_status, raw_payload, access_type, auth_result, factory_name, deleted)
				VALUES (?,'FEISHU_PROXY',1,0,?,?,'',?,?,0,'PROXY','FEISHU_PROXY',0,?,1,1,?,0)`,
				tenantID, resolvedNo, resolvedName, stStr, stStr,
				string(rawPayloadBytes),
				resolvedFactory); err != nil {
				return err
			}
			applied = true
		case ProxyApplyLeave:
			res, err := tx.ExecContext(ctx, `
				INSERT INTO attendance_leave_record
				(tenant_id, factory_name, employee_no, employee_name, leave_type, start_time, end_time, leave_hours, approval_status, feishu_instance_code, reason, deleted)
				VALUES (?,?,?,?,?,?,?,?,1,?,?,0)`,
				tenantID, resolvedFactory, resolvedNo, resolvedName, leaveType,
				stStr, etStr, hours, instCode, reason)
			if err != nil {
				return err
			}
			leaveRowID, _ = res.LastInsertId()
			applied = true
		default:
			applied = true
		}

		updatedExisting := false
		if instCode != "" {
			res, err := tx.ExecContext(ctx, `
				UPDATE attendance_proxy_application
				SET factory_name = ?, employee_no = ?, employee_name = ?, apply_type = ?, leave_type = ?,
				    start_time = ?, end_time = ?, hours = ?, reason = ?, applicant_name = ?,
				    approval_status = 1, applied_to_attendance = ?, update_time = datetime('now', '+8 hours')
				WHERE tenant_id = ? AND feishu_instance_code = ? AND deleted = 0`,
				resolvedFactory, resolvedNo, resolvedName, applyType, leaveType,
				stStr, etStr, hours, reason, applicantName, appliedInt, tenantID, instCode)
			if err == nil {
				if aff, _ := res.RowsAffected(); aff > 0 {
					updatedExisting = true
				}
			}
		}
		if !updatedExisting {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO attendance_proxy_application
				(tenant_id, factory_name, employee_no, employee_name, apply_type, leave_type, start_time, end_time, hours, reason, applicant_name, feishu_instance_code, approval_status, applied_to_attendance, deleted)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?,1,?,0)`,
				tenantID, resolvedFactory, resolvedNo, resolvedName, applyType, leaveType,
				stStr, etStr, hours, reason, applicantName, instCode, appliedInt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}

	if applyType == ProxyApplyLeave && applied {
		procID := instCode
		if procID == "" {
			procID = fmt.Sprintf("ATT-%d", leaveRowID)
		}
		h.syncSingleLeaveToHrm(ctx, tenantID, resolvedFactory, resolvedNo, resolvedName, leaveType, stStr, etStr, hours, reason, procID, 2, 0)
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

	if notifyGroup {
		typeLabel := "考勤补卡"
		if applyType == ProxyApplyLeave {
			typeLabel = "代员工请假（" + leaveType + "）"
		} else if applyType == ProxyApplyOvertime {
			typeLabel = "加班申请"
		} else if applyType == ProxyApplyShiftChange {
			typeLabel = "调班申请"
		}
		sourceTag := "PC 台账代录"
		if instCode != "" {
			sourceTag = "飞书审批通过 (" + instCode + ")"
		}
		md := fmt.Sprintf("**厂区**：%s\n**员工**：%s (`%s`)\n**类型**：%s\n**时段**：%s ~ %s (%.1fh)\n**代申请人**：%s\n**事由**：%s\n**来源**：%s",
			resolvedFactory, resolvedName, resolvedNo, typeLabel, stStr, etStr, hours, applicantName, reason, sourceTag)
		go h.notifyProxyLeaveResult(context.Background(), tenantID, resolvedFactory, "✅ "+typeLabel+"已生效并完成考勤重算", "green", md)
	}
	return nil
}

// revokeProxyApplication rolls back a previously applied or pending proxy request on rejection/cancel/manual revoke.
func (h *AttendanceUIHandler) revokeProxyApplication(
	ctx context.Context,
	tenantID int64,
	proxyID int64,
	instanceCode string,
	newStatus int,
	operator, remark string,
	notifyGroup bool,
) error {
	var (
		id, tenant                       int64
		fName, empNo, empName, aType     string
		leaveType, reason, inst, appName string
		st, et                           db.LocalTime
		currStatus, appliedInt           int
	)

	var row *sql.Row
	if proxyID > 0 {
		row = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT id, tenant_id, factory_name, employee_no, employee_name, apply_type, COALESCE(leave_type,''),
			       start_time, COALESCE(end_time, start_time), COALESCE(reason,''), COALESCE(applicant_name,''),
			       COALESCE(feishu_instance_code,''), approval_status, applied_to_attendance
			FROM attendance_proxy_application
			WHERE id = ? AND tenant_id = ? AND deleted = 0 LIMIT 1`, proxyID, tenantID)
	} else if strings.TrimSpace(instanceCode) != "" {
		row = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT id, tenant_id, factory_name, employee_no, employee_name, apply_type, COALESCE(leave_type,''),
			       start_time, COALESCE(end_time, start_time), COALESCE(reason,''), COALESCE(applicant_name,''),
			       COALESCE(feishu_instance_code,''), approval_status, applied_to_attendance
			FROM attendance_proxy_application
			WHERE tenant_id = ? AND feishu_instance_code = ? AND deleted = 0 LIMIT 1`, tenantID, strings.TrimSpace(instanceCode))
	} else {
		return fmt.Errorf("id 与 instanceCode 不能同时为空")
	}

	if err := row.Scan(&id, &tenant, &fName, &empNo, &empName, &aType, &leaveType, &st, &et, &reason, &appName, &inst, &currStatus, &appliedInt); err != nil {
		if err == sql.ErrNoRows && proxyID == 0 {
			return nil
		}
		return fmt.Errorf("未找到可撤销的代申请记录")
	}

	if currStatus == newStatus && appliedInt == 0 {
		return nil
	}

	if closedYM, closedFac := h.findClosedMonthInRange(ctx, tenant, fName, st.Time, et.Time); closedYM != "" {
		return fmt.Errorf("%s %s 已完成月结封档锁账，禁止撤回/变更", closedFac, closedYM)
	}

	loc := db.ShanghaiLoc()
	stStr := st.Time.In(loc).Format("2006-01-02 15:04:05")
	etStr := et.Time.In(loc).Format("2006-01-02 15:04:05")

	hrmStatus := 4
	if newStatus == 2 {
		hrmStatus = 3
	}
	auditNote := formatWithdrawAuditNote(newStatus, operator, remark)

	// Best-effort cancel live pending Feishu approval instance when withdrawn manually from PC.
	if inst != "" && newStatus == 3 && currStatus == 0 {
		baseInst := inst
		if idx := strings.Index(baseInst, "#"); idx > 0 {
			baseInst = baseInst[:idx]
		}
		if appID, appSecret, credErr := h.loadFeishuAppCredentials(ctx, tenant); credErr == nil {
			fc := feishu.NewClient(appID, appSecret)
			if detail, gErr := fc.GetApprovalInstance(ctx, baseInst); gErr == nil && detail != nil && strings.EqualFold(detail.Status, "PENDING") {
				uid := strings.TrimSpace(detail.UserID)
				if uid == "" {
					uid = strings.TrimSpace(detail.OpenID)
				}
				if uid != "" {
					if cErr := fc.CancelApprovalInstance(ctx, detail.ApprovalCode, baseInst, uid); cErr != nil {
						log.Printf("[Attendance][ProxyApply] Non-fatal Feishu instance cancel failed (%s): %v", baseInst, cErr)
					}
				}
			}
		}
	}

	if aType == ProxyApplyLeave {
		if inst != "" {
			_, _ = h.store.ExecWrite(ctx, `
				UPDATE attendance_leave_record
				SET approval_status = ?, deleted = 1, update_time = datetime('now', '+8 hours')
				WHERE tenant_id = ? AND feishu_instance_code = ? AND deleted = 0`,
				newStatus, tenant, inst)
			h.syncSingleLeaveToHrm(ctx, tenant, fName, empNo, empName, leaveType, stStr, etStr, 0, reason, inst, hrmStatus, 0)
			_, _ = h.store.ExecWrite(ctx, `
				UPDATE hrm_attendance_leave
				SET approval_status = ?, deleted = 0,
				    remark = CASE WHEN instr(COALESCE(remark,''), ?) > 0 THEN remark WHEN COALESCE(remark,'') = '' THEN ? ELSE remark || ' ' || ? END,
				    update_time = datetime('now', '+8 hours')
				WHERE tenant_id = ? AND process_instance_id = ? AND deleted = 0`,
				hrmStatus, auditNote, auditNote, auditNote, tenant, inst)
		} else {
			var leaveIDs []int64
			if lRows, qErr := h.store.ReadDB.QueryContext(ctx, `
				SELECT id FROM attendance_leave_record
				WHERE tenant_id = ? AND factory_name = ? AND employee_no = ? AND start_time = ? AND deleted = 0`,
				tenant, fName, empNo, stStr); qErr == nil {
				for lRows.Next() {
					var lid int64
					if lRows.Scan(&lid) == nil {
						leaveIDs = append(leaveIDs, lid)
					}
				}
				lRows.Close()
			}
			_, _ = h.store.ExecWrite(ctx, `
				UPDATE attendance_leave_record
				SET approval_status = ?, deleted = 1, update_time = datetime('now', '+8 hours')
				WHERE tenant_id = ? AND factory_name = ? AND employee_no = ? AND start_time = ? AND deleted = 0`,
				newStatus, tenant, fName, empNo, stStr)
			for _, lid := range leaveIDs {
				procKey := fmt.Sprintf("ATT-%d", lid)
				_, _ = h.store.ExecWrite(ctx, `
					UPDATE hrm_attendance_leave
					SET approval_status = ?, deleted = 0,
					    remark = CASE WHEN instr(COALESCE(remark,''), ?) > 0 THEN remark WHEN COALESCE(remark,'') = '' THEN ? ELSE remark || ' ' || ? END,
					    update_time = datetime('now', '+8 hours')
					WHERE tenant_id = ? AND process_instance_id = ? AND deleted = 0`,
					hrmStatus, auditNote, auditNote, auditNote, tenant, procKey)
			}
			if hrmEmpID := h.findHrmEmployeeID(ctx, tenant, fName, empNo, empName); hrmEmpID > 0 {
				_, _ = h.store.ExecWrite(ctx, `
					UPDATE hrm_attendance_leave
					SET approval_status = ?, deleted = 0,
					    remark = CASE WHEN instr(COALESCE(remark,''), ?) > 0 THEN remark WHEN COALESCE(remark,'') = '' THEN ? ELSE remark || ' ' || ? END,
					    update_time = datetime('now', '+8 hours')
					WHERE tenant_id = ? AND employee_id = ? AND start_time = ? AND deleted = 0`,
					hrmStatus, auditNote, auditNote, auditNote, tenant, hrmEmpID, stStr)
			}
		}
	} else if aType == ProxyApplyMakeup {
		_, _ = h.store.ExecWrite(ctx, `
			UPDATE attendance_raw_record
			SET deleted = 1, update_time = datetime('now', '+8 hours')
			WHERE tenant_id = ? AND factory_name = ? AND employee_no = ? AND punch_time = ? AND source_type = 'FEISHU_PROXY' AND deleted = 0`,
			tenant, fName, empNo, stStr)
	}

	_, err := h.store.ExecWrite(ctx, `
		UPDATE attendance_proxy_application
		SET approval_status = ?, applied_to_attendance = 0, update_time = datetime('now', '+8 hours')
		WHERE id = ?`, newStatus, id)
	if err != nil {
		return err
	}

	if h.useCase != nil && appliedInt != 0 && (aType == ProxyApplyLeave || aType == ProxyApplyMakeup) {
		stLocal := st.Time.In(loc)
		startD := time.Date(stLocal.Year(), stLocal.Month(), stLocal.Day(), 0, 0, 0, 0, loc)
		if aType == ProxyApplyMakeup && stLocal.Hour() < 11 {
			startD = startD.AddDate(0, 0, -1)
		}
		endD := time.Date(et.Time.In(loc).Year(), et.Time.In(loc).Month(), et.Time.In(loc).Day(), 0, 0, 0, 0, loc)
		_, _ = h.useCase.Recalculate(ctx, attendance.RecalculateRequest{
			TenantID:    tenant,
			StartDate:   startD,
			EndDate:     endD,
			EmployeeNo:  empNo,
			FactoryName: fName,
		})
	}

	if notifyGroup {
		statusText := "已撤回"
		if newStatus == 2 {
			statusText = "已驳回"
		}
		md := fmt.Sprintf("**厂区**：%s\n**员工**：%s (`%s`)\n**时段**：%s ~ %s\n**状态**：%s\n**操作人**：%s\n**备注**：%s",
			fName, empName, empNo, stStr, etStr, statusText, operator, remark)
		go h.notifyProxyLeaveResult(context.Background(), tenant, fName, "↩️ 员工代申请"+statusText, "grey", md)
	}
	return nil
}

// HandleAttendanceFeishuApproval is invoked from FeishuWebhookHandler or sync job when an approval_instance status changes.
func (h *AttendanceUIHandler) HandleAttendanceFeishuApproval(ctx context.Context, approvalCode, instanceCode, status, operator string) {
	normStatus := strings.ToUpper(strings.TrimSpace(status))
	instCode := strings.TrimSpace(instanceCode)
	if instCode == "" {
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

	if normStatus == "REJECTED" || normStatus == "CANCELED" || normStatus == "CANCELLED" || normStatus == "DELETED" {
		// Re-query Feishu instance status to prevent forged revocation webhooks from deleting local records
		if appID, appSecret, credErr := h.loadFeishuAppCredentials(ctx, tenantID); credErr == nil {
			liveInst, liveErr := feishu.NewClient(appID, appSecret).GetApprovalInstance(ctx, instCode)
			if liveErr != nil || liveInst == nil {
				log.Printf("[Attendance][Feishu][Security] Failed to verify instance %s status from Feishu before revocation: %v", instCode, liveErr)
				return
			}
			liveStatus := strings.ToUpper(strings.TrimSpace(liveInst.Status))
			if liveStatus != "REJECTED" && liveStatus != "CANCELED" && liveStatus != "CANCELLED" && liveStatus != "DELETED" {
				log.Printf("[Attendance][Feishu][Security] Live Feishu status (%s) does not match revocation event (%s) for %s, ignored", liveStatus, normStatus, instCode)
				return
			}
			normStatus = liveStatus
		} else {
			log.Printf("[Attendance][Feishu][Security] Cannot verify instance %s without Feishu credentials, revocation skipped", instCode)
			return
		}
		newSt := 3
		if normStatus == "REJECTED" {
			newSt = 2
		}
		// Match primary instance and any batch rows (#1, #2...)
		matchRows, _ := h.store.ReadDB.QueryContext(ctx, `
			SELECT id FROM attendance_proxy_application
			WHERE tenant_id = ? AND deleted = 0
			  AND (feishu_instance_code = ? OR feishu_instance_code LIKE ?)`,
			tenantID, instCode, instCode+"#%")
		var ids []int64
		if matchRows != nil {
			for matchRows.Next() {
				var pid int64
				if matchRows.Scan(&pid) == nil {
					ids = append(ids, pid)
				}
			}
			matchRows.Close()
		}
		for _, pid := range ids {
			if rErr := h.revokeProxyApplication(ctx, tenantID, pid, "", newSt, operator, normStatus, true); rErr != nil {
				log.Printf("[Attendance][Feishu] Revoke proxy %d (%s) failed: %v", pid, instCode, rErr)
			}
		}
		return
	}

	if normStatus != "APPROVED" {
		return
	}

	appID, appSecret, err := h.loadFeishuAppCredentials(ctx, tenantID)
	if err != nil {
		log.Printf("[Attendance][Feishu] Load credentials failed for proxy approval %s: %v", instCode, err)
		return
	}
	client := feishu.NewClient(appID, appSecret)
	detail, err := client.GetApprovalInstance(ctx, instCode)
	if err != nil {
		log.Printf("[Attendance][Feishu] Fetch approval instance %s failed: %v", instCode, err)
		return
	}

	loc := db.ShanghaiLoc()
	parsedItems := parseFeishuProxyForms(detail.Form, detail.ApprovalName, loc)
	applicant := strings.TrimSpace(operator)
	if applicant == "" && detail.UserID != "" {
		if name := client.GetUserNameByID(ctx, detail.UserID); name != "" {
			applicant = name
		} else {
			applicant = detail.UserID
		}
	}

	for idx, parsed := range parsedItems {
		if parsed.FactoryName == "" {
			parsed.FactoryName = matchedFactory
		}
		rowInstCode := instCode
		if len(parsedItems) > 1 {
			rowInstCode = fmt.Sprintf("%s#%d", instCode, idx+1)
		}
		if err := h.applyProxyApplication(
			ctx, tenantID,
			parsed.ApplyType, parsed.LeaveType, parsed.FactoryName, parsed.EmployeeNo, parsed.EmployeeName,
			parsed.StartTime, parsed.EndTime, parsed.Hours, parsed.Reason, applicant, rowInstCode, true,
		); err != nil {
			log.Printf("[Attendance][Feishu] Apply proxy approval %s failed: %v", rowInstCode, err)
			continue
		}
		log.Printf("[Attendance][Feishu] Applied proxy approval %s (%s %s %s)",
			rowInstCode, parsed.ApplyType, parsed.FactoryName, parsed.EmployeeName)
	}
}

// GetFeishuApprovalSchema GET /admin-api/attendance/feishu/approval-schema?approvalCode=...
func (h *AttendanceUIHandler) GetFeishuApprovalSchema(c *gin.Context) {
	tenantID := getTenantID(c)
	code := strings.TrimSpace(c.Query("approvalCode"))
	if code == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "approvalCode 不能为空", "data": nil})
		return
	}
	appID, appSecret, err := h.loadFeishuAppCredentials(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	detail, err := feishu.NewClient(appID, appSecret).GetApprovalDetail(c.Request.Context(), code)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{
		"approvalCode": code,
		"approvalName": detail.ApprovalName,
		"status":       detail.Status,
		"nodes":        detail.Nodes,
		"widgets":      detail.Widgets,
	}})
}

// OverwriteFeishuApprovalDefinition POST /admin-api/attendance/feishu/overwrite-approval
// 安全覆写飞书已存在的 API 审批定义，支持自动订阅与绑定厂区。
func (h *AttendanceUIHandler) OverwriteFeishuApprovalDefinition(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		feishu.OverwriteApprovalReq
		BindFactories []string `json:"bindFactories"`
		AutoSubscribe *bool    `json:"autoSubscribe"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	targetCode := strings.TrimSpace(req.ApprovalCode)
	if targetCode == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "approvalCode 不能为空（仅允许覆写已有审批定义）", "data": nil})
		return
	}
	appID, appSecret, err := h.loadFeishuAppCredentials(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}

	client := feishu.NewClient(appID, appSecret)
	res, err := client.OverwriteApprovalDefinition(c.Request.Context(), req.OverwriteApprovalReq)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	autoSub := true
	if req.AutoSubscribe != nil {
		autoSub = *req.AutoSubscribe
	}
	subscribed := false
	var subscribeMsg string
	if autoSub {
		if sErr := client.SubscribeApproval(c.Request.Context(), targetCode); sErr != nil {
			subscribeMsg = sErr.Error()
		} else {
			subscribed = true
		}
	}

	boundFactories := make([]string, 0, len(req.BindFactories))
	seenFactory := make(map[string]bool)
	for _, rawF := range req.BindFactories {
		fName := normalizeMonthCloseFactory(rawF)
		if fName == "" || seenFactory[fName] {
			continue
		}
		seenFactory[fName] = true
		var existingCodes string
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COALESCE(proxy_approval_code,'') FROM attendance_feishu_config
			WHERE tenant_id = ? AND factory_name = ? AND deleted = 0 LIMIT 1`,
			tenantID, fName).Scan(&existingCodes)

		mergedCodes := targetCode
		if strings.TrimSpace(existingCodes) != "" {
			if approvalCodeMatches(existingCodes, targetCode) {
				mergedCodes = strings.TrimSpace(existingCodes)
			} else {
				mergedCodes = strings.TrimSpace(existingCodes) + "," + targetCode
			}
		}

		if _, wErr := h.store.ExecWrite(c.Request.Context(), `
			INSERT INTO attendance_feishu_config (tenant_id, factory_name, proxy_approval_code, deleted)
			VALUES (?, ?, ?, 0)
			ON CONFLICT (tenant_id, factory_name) DO UPDATE SET
				proxy_approval_code = excluded.proxy_approval_code,
				update_time = datetime('now', '+8 hours'),
				deleted = 0`,
			tenantID, fName, mergedCodes); wErr != nil {
			log.Printf("[Attendance][Feishu] Bind proxyApprovalCode %s to %s failed: %v", targetCode, fName, wErr)
			continue
		}
		boundFactories = append(boundFactories, fName)
	}

	var widgets []feishu.ApprovalWidget
	var nodes []feishu.ApprovalNodeSummary
	if detail, dErr := client.GetApprovalDetail(c.Request.Context(), targetCode); dErr == nil && detail != nil {
		widgets = detail.Widgets
		nodes = detail.Nodes
	}

	// 将本次发布的交互式流程配置持久化至 sys_kv_cache，便于 Web 端下次打开回显
	if cfgBytes, mErr := json.Marshal(req); mErr == nil {
		kvKey := fmt.Sprintf("feishu_approval_flow:%d:%s", tenantID, targetCode)
		_, _ = h.store.ExecWrite(c.Request.Context(), `
			INSERT INTO sys_kv_cache (k, v, expire_at, updated_at)
			VALUES (?, ?, 0, datetime('now', '+8 hours'))
			ON CONFLICT (k) DO UPDATE SET
				v = excluded.v,
				expire_at = 0,
				updated_at = datetime('now', '+8 hours')`,
			kvKey, string(cfgBytes))
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  fmt.Sprintf("已覆写飞书审批定义 %s", targetCode),
		"data": gin.H{
			"approvalCode":     res.ApprovalCode,
			"approvalId":       res.ApprovalID,
			"approvalName":     res.ApprovalName,
			"formMode":         res.FormMode,
			"approverStrategy": res.ApproverStrategy,
			"widgetCount":      res.WidgetCount,
			"subscribed":       subscribed,
			"subscribeMsg":     subscribeMsg,
			"boundFactories":   boundFactories,
			"nodes":            nodes,
			"widgets":          widgets,
		},
	})
}

// GetFeishuOrgOptions GET /admin-api/attendance/feishu/org-options
// 返回已同步的飞书部门（含负责人）、已同步 feishu_open_id 的人员、以及车间在职员工厂区概况。
func (h *AttendanceUIHandler) GetFeishuOrgOptions(c *gin.Context) {
	tenantID := getTenantID(c)
	ctx := c.Request.Context()

	type deptItem struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		ParentID     int64  `json:"parentId"`
		LeaderUserID int64  `json:"leaderUserId"`
		LeaderName   string `json:"leaderName"`
		LeaderOpenID string `json:"leaderOpenId"`
	}
	depts := make([]deptItem, 0)
	if rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT d.id, d.name, d.parent_id, d.leader_user_id,
		       COALESCE(u.nickname, ''), COALESCE(u.feishu_open_id, '')
		FROM system_dept d
		LEFT JOIN system_users u ON u.id = d.leader_user_id AND u.deleted = 0
		WHERE d.tenant_id = ? AND d.deleted = 0 AND d.status = 0
		ORDER BY d.sort ASC, d.id ASC`, tenantID); err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var it deptItem
			if rows.Scan(&it.ID, &it.Name, &it.ParentID, &it.LeaderUserID, &it.LeaderName, &it.LeaderOpenID) == nil {
				depts = append(depts, it)
			}
		}
	}

	type userItem struct {
		ID           int64  `json:"id"`
		Nickname     string `json:"nickname"`
		Username     string `json:"username"`
		DeptID       int64  `json:"deptId"`
		DeptName     string `json:"deptName"`
		FeishuOpenID string `json:"feishuOpenId"`
		Mobile       string `json:"mobile"`
	}
	users := make([]userItem, 0)
	if rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT u.id, COALESCE(u.nickname,''), COALESCE(u.username,''), u.dept_id,
		       COALESCE(d.name, '未分配部门'), COALESCE(u.feishu_open_id,''), COALESCE(u.mobile,'')
		FROM system_users u
		LEFT JOIN system_dept d ON d.id = u.dept_id AND d.deleted = 0
		WHERE u.tenant_id = ? AND u.deleted = 0 AND u.status = 0 AND COALESCE(u.feishu_open_id,'') != ''
		ORDER BY d.sort ASC, u.dept_id ASC, u.id ASC`, tenantID); err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var it userItem
			if rows.Scan(&it.ID, &it.Nickname, &it.Username, &it.DeptID, &it.DeptName, &it.FeishuOpenID, &it.Mobile) == nil {
				users = append(users, it)
			}
		}
	}

	type factoryItem struct {
		FactoryName   string   `json:"factoryName"`
		EmployeeCount int      `json:"employeeCount"`
		Workshops     []string `json:"workshops"`
	}
	factoryOrder := []string{"新和厂区", "鳌头厂区"}
	facCount := make(map[string]int)
	facWorkshops := make(map[string][]string)
	facSeenWs := make(map[string]map[string]bool)
	if rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(factory_name,''), '新和厂区') AS fn,
		       COALESCE(dept_name, ''), COUNT(*)
		FROM attendance_employee
		WHERE tenant_id = ? AND deleted = 0 AND status = 0
		GROUP BY fn, COALESCE(dept_name, '')
		ORDER BY fn, COUNT(*) DESC`, tenantID); err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var fn, ws string
			var cnt int
			if rows.Scan(&fn, &ws, &cnt) == nil {
				normFn := normalizeMonthCloseFactory(fn)
				if normFn == "" {
					normFn = fn
				}
				facCount[normFn] += cnt
				ws = strings.TrimSpace(ws)
				if ws != "" {
					if facSeenWs[normFn] == nil {
						facSeenWs[normFn] = make(map[string]bool)
					}
					if !facSeenWs[normFn][ws] {
						facSeenWs[normFn][ws] = true
						facWorkshops[normFn] = append(facWorkshops[normFn], ws)
					}
				}
			}
		}
	}
	factories := make([]factoryItem, 0, len(factoryOrder))
	for _, fn := range factoryOrder {
		ws := facWorkshops[fn]
		if ws == nil {
			ws = []string{}
		}
		factories = append(factories, factoryItem{
			FactoryName:   fn,
			EmployeeCount: facCount[fn],
			Workshops:     ws,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"depts":     depts,
			"users":     users,
			"factories": factories,
		},
	})
}

// GetFeishuApprovalFlowConfig GET /admin-api/attendance/feishu/approval-flow-config?approvalCode=...
func (h *AttendanceUIHandler) GetFeishuApprovalFlowConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	code := strings.TrimSpace(c.Query("approvalCode"))
	if code == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "approvalCode 不能为空", "data": nil})
		return
	}

	var rawCfg string
	kvKey := fmt.Sprintf("feishu_approval_flow:%d:%s", tenantID, code)
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT v FROM sys_kv_cache WHERE k = ? LIMIT 1`, kvKey).Scan(&rawCfg)

	var flowConfig interface{}
	if strings.TrimSpace(rawCfg) != "" {
		var parsed map[string]interface{}
		if json.Unmarshal([]byte(rawCfg), &parsed) == nil {
			flowConfig = parsed
		}
	}

	var liveDetail *feishu.ApprovalDefinitionDetail
	if appID, appSecret, err := h.loadFeishuAppCredentials(c.Request.Context(), tenantID); err == nil {
		if d, dErr := feishu.NewClient(appID, appSecret).GetApprovalDetail(c.Request.Context(), code); dErr == nil {
			liveDetail = d
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"approvalCode": code,
			"flowConfig":   flowConfig,
			"liveDetail":   liveDetail,
		},
	})
}

// SaveFeishuApprovalFlowConfig PUT /admin-api/attendance/feishu/approval-flow-config
func (h *AttendanceUIHandler) SaveFeishuApprovalFlowConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var rawBody map[string]interface{}
	if err := c.ShouldBindJSON(&rawBody); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	code, _ := rawBody["approvalCode"].(string)
	code = strings.TrimSpace(code)
	if code == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "approvalCode 不能为空", "data": false})
		return
	}
	bytesCfg, err := json.Marshal(rawBody)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	kvKey := fmt.Sprintf("feishu_approval_flow:%d:%s", tenantID, code)
	if _, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO sys_kv_cache (k, v, expire_at, updated_at)
		VALUES (?, ?, 0, datetime('now', '+8 hours'))
		ON CONFLICT (k) DO UPDATE SET
			v = excluded.v,
			expire_at = 0,
			updated_at = datetime('now', '+8 hours')`,
		kvKey, string(bytesCfg)); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "流程草稿已保存", "data": true})
}

// SubscribeFeishuApproval POST /admin-api/attendance/feishu/subscribe-approval
func (h *AttendanceUIHandler) SubscribeFeishuApproval(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ApprovalCode string `json:"approvalCode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	codes := splitApprovalCodes(req.ApprovalCode)
	if len(codes) == 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请先填写 approval_code", "data": false})
		return
	}
	appID, appSecret, err := h.loadFeishuAppCredentials(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	client := feishu.NewClient(appID, appSecret)
	for _, code := range codes {
		if sErr := client.SubscribeApproval(c.Request.Context(), code); sErr != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": fmt.Sprintf("订阅 %s 失败: %v", code, sErr), "data": false})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "已成功订阅飞书审批事件回调", "data": true})
}

// SyncFeishuProxyApprovalsForTenant 主动拉取最近 N 天内已绑定审批模版的实例状态，作为飞书 Webhook 的兜底同步。
func (h *AttendanceUIHandler) SyncFeishuProxyApprovalsForTenant(ctx context.Context, tenantID int64, days int) (int, int, int, error) {
	if days <= 0 {
		days = 7
	}
	if days > 30 {
		days = 30
	}
	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT COALESCE(proxy_approval_code,'')
		FROM attendance_feishu_config
		WHERE tenant_id = ? AND deleted = 0 AND proxy_approval_code != ''`, tenantID)
	if err != nil {
		return 0, 0, 0, err
	}
	codeSet := make(map[string]bool)
	var codes []string
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) == nil {
			for _, c := range splitApprovalCodes(raw) {
				if !codeSet[c] {
					codeSet[c] = true
					codes = append(codes, c)
				}
			}
		}
	}
	rows.Close()
	if len(codes) == 0 {
		return 0, 0, 0, nil
	}

	appID, appSecret, err := h.loadFeishuAppCredentials(ctx, tenantID)
	if err != nil {
		return 0, 0, 0, err
	}
	client := feishu.NewClient(appID, appSecret)

	now := time.Now()
	startMs := now.AddDate(0, 0, -days).UnixMilli()
	endMs := now.UnixMilli()

	checked, synced, failed := 0, 0, 0
	for _, appCode := range codes {
		instCodes, lErr := client.ListApprovalInstanceCodes(ctx, appCode, startMs, endMs)
		if lErr != nil {
			failed++
			log.Printf("[Attendance][FeishuSync] List instances for %s failed: %v", appCode, lErr)
			continue
		}
		for _, instCode := range instCodes {
			checked++
			detail, dErr := client.GetApprovalInstance(ctx, instCode)
			if dErr != nil {
				failed++
				continue
			}
			st := strings.ToUpper(strings.TrimSpace(detail.Status))
			var localCnt int
			var localStatus int
			_ = h.store.ReadDB.QueryRowContext(ctx, `
				SELECT COUNT(*), COALESCE(MAX(approval_status), 0)
				FROM attendance_proxy_application
				WHERE tenant_id = ? AND deleted = 0
				  AND (feishu_instance_code = ? OR feishu_instance_code LIKE ?)`,
				tenantID, instCode, instCode+"#%").Scan(&localCnt, &localStatus)

			if st == "APPROVED" && localCnt > 0 && localStatus == 1 {
				continue
			}
			if (st == "REJECTED" && localCnt > 0 && localStatus == 2) ||
				((st == "CANCELED" || st == "CANCELLED" || st == "DELETED") && localCnt > 0 && localStatus == 3) {
				continue
			}
			if st == "PENDING" {
				continue
			}
			h.HandleAttendanceFeishuApproval(ctx, appCode, instCode, st, "")
			synced++
		}
	}
	return checked, synced, failed, nil
}

// SyncFeishuProxyApprovals POST /admin-api/attendance/proxy-apply/sync-feishu
func (h *AttendanceUIHandler) SyncFeishuProxyApprovals(c *gin.Context) {
	tenantID := getTenantID(c)
	days, _ := strconv.Atoi(c.DefaultQuery("days", "7"))
	checked, synced, failed, err := h.SyncFeishuProxyApprovalsForTenant(c.Request.Context(), tenantID, days)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  fmt.Sprintf("已扫描 %d 条飞书审批，新同步 %d 条", checked, synced),
		"data": gin.H{
			"checked": checked,
			"synced":  synced,
			"failed":  failed,
		},
	})
}

// CancelProxyApplication DELETE /admin-api/attendance/proxy-apply/cancel?id=...
func (h *AttendanceUIHandler) CancelProxyApplication(c *gin.Context) {
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "id 无效", "data": false})
		return
	}
	operator := strings.TrimSpace(c.GetString("username"))
	if operator == "" {
		operator = "admin"
	}
	reason := strings.TrimSpace(c.Query("reason"))
	if reason == "" {
		reason = "PC端手动撤销"
	}
	if err := h.revokeProxyApplication(c.Request.Context(), tenantID, id, "", 3, operator, reason, true); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "已撤销并恢复考勤重算", "data": true})
}

// CancelHrmLeave POST/DELETE /admin-api/hrm/attendance/leave/cancel
func (h *AttendanceUIHandler) CancelHrmLeave(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID     int64  `json:"id"`
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&req)
	if req.ID <= 0 {
		req.ID, _ = strconv.ParseInt(c.Query("id"), 10, 64)
	}
	if strings.TrimSpace(req.Reason) == "" {
		req.Reason = c.Query("reason")
	}
	if req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请假记录 ID 无效", "data": false})
		return
	}

	ctx := c.Request.Context()
	var (
		leaveID, empID                              int64
		jobNo, empName, workAddr, leaveType, procID string
		oldRemark                                   string
		st, et                                      db.NullLocalTime
		currStatus                                  int
	)
	err := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT l.id, l.employee_id, COALESCE(e.job_number,''), COALESCE(e.name,''), COALESCE(e.work_address,''),
		       COALESCE(l.type,''), l.start_time, COALESCE(l.end_time, l.start_time), l.approval_status,
		       COALESCE(l.process_instance_id,''), COALESCE(l.remark,'')
		FROM hrm_attendance_leave l
		LEFT JOIN hrm_employee e ON l.employee_id = e.id
		WHERE l.id = ? AND l.tenant_id = ? AND l.deleted = 0
		LIMIT 1`, req.ID, tenantID).Scan(&leaveID, &empID, &jobNo, &empName, &workAddr, &leaveType, &st, &et, &currStatus, &procID, &oldRemark)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "未找到可撤回的请假记录", "data": false})
		return
	}
	if currStatus == 4 || currStatus == 3 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "该请假记录已处于取消或驳回状态，无需重复撤回", "data": false})
		return
	}

	loc := db.ShanghaiLoc()
	startTime := time.Time{}
	if st.Valid {
		startTime = st.Time.In(loc)
	}
	endTime := startTime
	if et.Valid {
		endTime = et.Time.In(loc)
	}
	if !startTime.IsZero() {
		if closedYM, closedFac := h.findClosedMonthInRange(ctx, tenantID, workAddr, startTime, endTime); closedYM != "" {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": fmt.Sprintf("%s %s 已完成月结封档锁账，禁止撤回", closedFac, closedYM), "data": false})
			return
		}
	}

	operator := strings.TrimSpace(c.GetString("username"))
	if operator == "" {
		operator = "admin"
	}
	remark := strings.TrimSpace(req.Reason)
	if remark == "" {
		remark = "PC端手动撤回"
	}

	procID = strings.TrimSpace(procID)
	if procID != "" && !strings.HasPrefix(procID, "ATT-") {
		if rErr := h.revokeProxyApplication(ctx, tenantID, 0, procID, 3, operator, remark, true); rErr != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": rErr.Error(), "data": false})
			return
		}
	} else {
		var attLeaveID int64
		if strings.HasPrefix(procID, "ATT-") {
			attLeaveID, _ = strconv.ParseInt(strings.TrimPrefix(procID, "ATT-"), 10, 64)
		}
		recFac := workAddr
		recEmpNo := jobNo
		stStr := ""
		if !startTime.IsZero() {
			stStr = startTime.Format("2006-01-02 15:04:05")
		}
		if attLeaveID > 0 {
			var rFac, rEmp, rSt string
			if qErr := h.store.ReadDB.QueryRowContext(ctx, `
				SELECT factory_name, employee_no, start_time
				FROM attendance_leave_record
				WHERE id = ? AND tenant_id = ? LIMIT 1`, attLeaveID, tenantID).Scan(&rFac, &rEmp, &rSt); qErr == nil {
				recFac = rFac
				recEmpNo = rEmp
				stStr = rSt
			}
		}

		var proxyID int64
		if stStr != "" {
			if recFac != "" && recEmpNo != "" {
				_ = h.store.ReadDB.QueryRowContext(ctx, `
					SELECT id FROM attendance_proxy_application
					WHERE tenant_id = ? AND factory_name = ? AND employee_no = ? AND start_time = ? AND apply_type = 'LEAVE' AND deleted = 0
					ORDER BY id DESC LIMIT 1`, tenantID, recFac, recEmpNo, stStr).Scan(&proxyID)
			}
			if proxyID == 0 && recEmpNo != "" {
				stripped := attendance.StripFactoryPrefix(recEmpNo)
				_ = h.store.ReadDB.QueryRowContext(ctx, `
					SELECT id FROM attendance_proxy_application
					WHERE tenant_id = ? AND (employee_no = ? OR employee_no = ?) AND start_time = ? AND apply_type = 'LEAVE' AND deleted = 0
					ORDER BY id DESC LIMIT 1`, tenantID, recEmpNo, stripped, stStr).Scan(&proxyID)
			}
		}

		if proxyID > 0 {
			if rErr := h.revokeProxyApplication(ctx, tenantID, proxyID, "", 3, operator, remark, true); rErr != nil {
				c.JSON(http.StatusOK, gin.H{"code": 400, "msg": rErr.Error(), "data": false})
				return
			}
		} else {
			if attLeaveID > 0 {
				_, _ = h.store.ExecWrite(ctx, `
					UPDATE attendance_leave_record
					SET approval_status = 3, deleted = 1, update_time = datetime('now', '+8 hours')
					WHERE id = ? AND tenant_id = ? AND deleted = 0`, attLeaveID, tenantID)
			} else if stStr != "" && recEmpNo != "" {
				_, _ = h.store.ExecWrite(ctx, `
					UPDATE attendance_leave_record
					SET approval_status = 3, deleted = 1, update_time = datetime('now', '+8 hours')
					WHERE tenant_id = ? AND (employee_no = ? OR employee_no = ?) AND start_time = ? AND deleted = 0`,
					tenantID, recEmpNo, attendance.StripFactoryPrefix(recEmpNo), stStr)
			}
			if h.useCase != nil && !startTime.IsZero() && recEmpNo != "" {
				startD := time.Date(startTime.Year(), startTime.Month(), startTime.Day(), 0, 0, 0, 0, loc)
				endD := time.Date(endTime.Year(), endTime.Month(), endTime.Day(), 0, 0, 0, 0, loc)
				_, _ = h.useCase.Recalculate(ctx, attendance.RecalculateRequest{
					TenantID:    tenantID,
					StartDate:   startD,
					EndDate:     endD,
					EmployeeNo:  recEmpNo,
					FactoryName: recFac,
				})
			}
		}
	}

	auditNote := formatWithdrawAuditNote(3, operator, remark)
	updatedRemark := appendRemarkNote(oldRemark, auditNote)
	_, err = h.store.ExecWrite(ctx, `
		UPDATE hrm_attendance_leave
		SET approval_status = 4, deleted = 0, remark = ?, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ?`, updatedRemark, leaveID, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "请假记录已撤回并完成考勤重算", "data": true})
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

	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []interface{}{tenantID}
	if f := normalizeMonthCloseFactory(c.Query("factoryName")); f != "" {
		where += " AND factory_name = ?"
		args = append(args, f)
	}
	if at := strings.TrimSpace(c.Query("applyType")); at != "" {
		where += " AND apply_type = ?"
		args = append(args, at)
	}
	if stStr := strings.TrimSpace(c.Query("approvalStatus")); stStr != "" {
		if st, err := strconv.Atoi(stStr); err == nil {
			where += " AND approval_status = ?"
			args = append(args, st)
		}
	}
	if emp := strings.TrimSpace(c.Query("employeeName")); emp != "" {
		where += " AND (employee_name LIKE ? OR employee_no LIKE ?)"
		args = append(args, "%"+emp+"%", "%"+emp+"%")
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM attendance_proxy_application "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT id, factory_name, employee_no, employee_name, apply_type, COALESCE(leave_type,''),
		       start_time, end_time, COALESCE(hours,0), COALESCE(reason,''), COALESCE(applicant_name,''),
		       COALESCE(feishu_instance_code,''), approval_status, applied_to_attendance, create_time
		FROM attendance_proxy_application %s
		ORDER BY id DESC LIMIT ? OFFSET ?`, where)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, append(args, pageSize, offset)...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": gin.H{"list": []gin.H{}, "total": 0}})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var fName, empNo, empName, aType, lType, reason, applicant, instCode string
		var st, ct db.LocalTime
		var et db.NullLocalTime
		var hours float64
		var status, appliedInt int
		if err := rows.Scan(&id, &fName, &empNo, &empName, &aType, &lType, &st, &et, &hours, &reason, &applicant, &instCode, &status, &appliedInt, &ct); err == nil {
			item := gin.H{
				"id":                  id,
				"factoryName":         fName,
				"employeeNo":          empNo,
				"employeeName":        empName,
				"applyType":           aType,
				"leaveType":           lType,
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
		FactoryName       string  `json:"factoryName"`
		EmployeeNo        string  `json:"employeeNo"`
		EmployeeName      string  `json:"employeeName"`
		ApplyType         string  `json:"applyType"`
		LeaveType         string  `json:"leaveType"`
		StartTime         string  `json:"startTime"`
		EndTime           string  `json:"endTime"`
		Hours             float64 `json:"hours"`
		Reason            string  `json:"reason"`
		ApplicantName     string  `json:"applicantName"`
		SubmitToFeishu    bool    `json:"submitToFeishu"`
		ApplicantFeishuID string  `json:"applicantFeishuId"`
		ApprovalCode      string  `json:"approvalCode"`
		NotifyGroup       *bool   `json:"notifyGroup"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	loc := db.ShanghaiLoc()
	st := parseFlexibleTime(req.StartTime, loc)
	et := parseFlexibleTime(req.EndTime, loc)
	if et.IsZero() {
		et = st
	}
	applicant := strings.TrimSpace(req.ApplicantName)
	if applicant == "" {
		applicant = strings.TrimSpace(c.GetString("username"))
	}
	if applicant == "" {
		applicant = "车间领班/文员"
	}
	notifyGroup := true
	if req.NotifyGroup != nil {
		notifyGroup = *req.NotifyGroup
	}

	if req.SubmitToFeishu {
		if st.IsZero() {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "开始时间不能为空", "data": nil})
			return
		}
		applyType := normalizeProxyApplyType(req.ApplyType)
		if applyType == "" {
			applyType = ProxyApplyLeave
		}
		leaveType := strings.TrimSpace(req.LeaveType)
		if applyType == ProxyApplyLeave && leaveType == "" {
			leaveType = "事假"
		}
		resolvedNo, resolvedName, resolvedFactory := h.resolveEmployeeForProxy(c.Request.Context(), tenantID, req.FactoryName, req.EmployeeNo, req.EmployeeName)
		if resolvedNo == "" {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "未找到匹配的考勤员工", "data": nil})
			return
		}
		if closedYM, closedFac := h.findClosedMonthInRange(c.Request.Context(), tenantID, resolvedFactory, st, et); closedYM != "" {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": fmt.Sprintf("%s %s 已完成月结封档锁账", closedFac, closedYM), "data": nil})
			return
		}
		approvalCode := strings.TrimSpace(req.ApprovalCode)
		if approvalCode == "" {
			var cfgCodes string
			_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
				SELECT COALESCE(proxy_approval_code,'') FROM attendance_feishu_config
				WHERE tenant_id = ? AND factory_name = ? AND deleted = 0 LIMIT 1`, tenantID, resolvedFactory).Scan(&cfgCodes)
			if codes := splitApprovalCodes(cfgCodes); len(codes) > 0 {
				approvalCode = codes[0]
			}
		}
		if approvalCode == "" {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "该厂区未绑定代申请审批 approval_code，请先在配置中填写已有飞书审批 Code", "data": nil})
			return
		}
		feishuApplicant := strings.TrimSpace(req.ApplicantFeishuID)
		if feishuApplicant == "" {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "发起飞书审批时必须填写发起人飞书 user_id 或 open_id", "data": nil})
			return
		}

		appID, appSecret, err := h.loadFeishuAppCredentials(c.Request.Context(), tenantID)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
			return
		}
		client := feishu.NewClient(appID, appSecret)
		widgets, err := client.GetApprovalSchema(c.Request.Context(), approvalCode)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "拉取飞书审批模版控件失败: " + err.Error(), "data": nil})
			return
		}
		formJSON := buildFeishuProxyFormJSON(widgets, applyType, leaveType, resolvedFactory, resolvedNo, resolvedName, st, et, req.Hours, req.Reason)
		instCode, err := client.CreateApprovalInstance(c.Request.Context(), approvalCode, feishuApplicant, formJSON)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "发起飞书审批失败: " + err.Error(), "data": nil})
			return
		}
		hours := req.Hours
		if hours <= 0 && et.After(st) {
			hours = et.Sub(st).Hours()
		}
		stStr := st.In(loc).Format("2006-01-02 15:04:05")
		etStr := et.In(loc).Format("2006-01-02 15:04:05")
		_, _ = h.store.ExecWrite(c.Request.Context(), `
			INSERT INTO attendance_proxy_application
			(tenant_id, factory_name, employee_no, employee_name, apply_type, leave_type, start_time, end_time, hours, reason, applicant_name, feishu_instance_code, approval_status, applied_to_attendance, deleted)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,0,0,0)`,
			tenantID, resolvedFactory, resolvedNo, resolvedName, applyType, leaveType,
			stStr, etStr,
			hours, req.Reason, applicant, instCode)

		if applyType == ProxyApplyLeave {
			h.syncSingleLeaveToHrm(c.Request.Context(), tenantID, resolvedFactory, resolvedNo, resolvedName, leaveType, stStr, etStr, hours, req.Reason, instCode, 1, 0)
		}

		c.JSON(http.StatusOK, gin.H{
			"code": 0,
			"msg":  "已提交飞书审批，审批通过后自动回写考勤",
			"data": gin.H{"instanceCode": instCode, "status": "PENDING"},
		})
		return
	}

	if err := h.applyProxyApplication(
		c.Request.Context(), tenantID,
		req.ApplyType, req.LeaveType, req.FactoryName, req.EmployeeNo, req.EmployeeName,
		st, et, req.Hours, req.Reason, applicant, "", notifyGroup,
	); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "代申请已生效并完成考勤重算", "data": true})
}
