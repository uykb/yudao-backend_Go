package http

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/feishu"
	"yw-attendance-engine/internal/adapters/hikvision"
)

const (
	defaultWeeklyRankRoleID     = "dxd17vadaxy1ro9"
	defaultWeeklyRankChatID     = "oc_0f81f2f7bb235456299dfbdee92d998f"
	defaultWeeklyRankOperatorID = "7b6f547g"
)

var feishuNormalPunchRegex = regexp.MustCompile(`正常\((\d{2}):(\d{2})\)`)

type weeklyRankConfig struct {
	ID             int64  `json:"id"`
	TenantID       int64  `json:"tenantId"`
	Name           string `json:"name"`
	Enabled        bool   `json:"enabled"`
	PushWeekday    int    `json:"pushWeekday"` // 1=周一 .. 7=周日
	PushTime       string `json:"pushTime"`    // "08:00"
	RoleID         string `json:"roleId"`
	OperatorUserID string `json:"operatorUserId"`
	ChatID         string `json:"chatId"`
	PunchHourStart int    `json:"punchHourStart"`
	PunchHourEnd   int    `json:"punchHourEnd"`
	LastPushTime   string `json:"lastPushTime"`
	LastPushStatus string `json:"lastPushStatus"`
	LastPushMsg    string `json:"lastPushMsg"`
}

func (h *AttendanceUIHandler) ensureWeeklyRankSchema() {
	// Managed idempotently by embedded migrations/001_init.sql.
}

func (h *AttendanceUIHandler) loadWeeklyRankConfig(ctx context.Context, tenantID int64) weeklyRankConfig {
	cfg := weeklyRankConfig{
		TenantID:       tenantID,
		Name:           "上周考勤排行榜",
		Enabled:        false,
		PushWeekday:    1,
		PushTime:       "08:00",
		RoleID:         defaultWeeklyRankRoleID,
		OperatorUserID: defaultWeeklyRankOperatorID,
		ChatID:         defaultWeeklyRankChatID,
		PunchHourStart: 6,
		PunchHourEnd:   8,
	}
	if h.store == nil || h.store.ReadDB == nil {
		return cfg
	}
	var lastTime db.NullLocalTime
	var enabledInt int
	err := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT id, COALESCE(name,'上周考勤排行榜'), COALESCE(enabled,0),
		       COALESCE(push_weekday,1), COALESCE(push_time,'08:00'),
		       COALESCE(role_id,''), COALESCE(operator_user_id,''), COALESCE(chat_id,''),
		       COALESCE(punch_hour_start,6), COALESCE(punch_hour_end,8),
		       last_push_time, COALESCE(last_push_status,''), COALESCE(last_push_msg,'')
		FROM attendance_weekly_rank_config
		WHERE tenant_id = ? AND deleted = 0 LIMIT 1`, tenantID).Scan(
		&cfg.ID, &cfg.Name, &enabledInt, &cfg.PushWeekday, &cfg.PushTime,
		&cfg.RoleID, &cfg.OperatorUserID, &cfg.ChatID, &cfg.PunchHourStart, &cfg.PunchHourEnd,
		&lastTime, &cfg.LastPushStatus, &cfg.LastPushMsg)
	if err == nil {
		cfg.Enabled = enabledInt != 0
		cfg.ChatID = hikvision.DecryptSecretHex(cfg.ChatID)
		if lastTime.Valid {
			cfg.LastPushTime = lastTime.Time.Format("2006-01-02 15:04:05")
		}
	}
	return cfg
}

// GetWeeklyRankConfig GET /admin-api/attendance/feishu/weekly-rank/get
func (h *AttendanceUIHandler) GetWeeklyRankConfig(c *gin.Context) {
	cfg := h.loadWeeklyRankConfig(c.Request.Context(), getTenantID(c))
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.ChatID)), "http") {
		cfg.ChatID = maskWebhookURL(cfg.ChatID)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": cfg})
}

// SaveWeeklyRankConfig PUT /admin-api/attendance/feishu/weekly-rank/save
func (h *AttendanceUIHandler) SaveWeeklyRankConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var req weeklyRankConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		req.Name = "上周考勤排行榜"
	}
	if req.PushWeekday < 1 || req.PushWeekday > 7 {
		req.PushWeekday = 1
	}
	pt := strings.TrimSpace(req.PushTime)
	if len(pt) != 5 || pt[2] != ':' {
		pt = "08:00"
	}
	if req.PunchHourStart < 0 || req.PunchHourStart > 23 {
		req.PunchHourStart = 6
	}
	if req.PunchHourEnd < 0 || req.PunchHourEnd > 23 {
		req.PunchHourEnd = 8
	}
	if req.PunchHourEnd < req.PunchHourStart {
		req.PunchHourEnd = req.PunchHourStart
	}

	rawChat := strings.TrimSpace(req.ChatID)
	storedChat := rawChat
	if strings.Contains(rawChat, "******") {
		var prevEnc string
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COALESCE(chat_id,'') FROM attendance_weekly_rank_config
			WHERE tenant_id = ? AND deleted = 0 LIMIT 1`, tenantID).Scan(&prevEnc)
		storedChat = prevEnc
	} else if strings.HasPrefix(strings.ToLower(rawChat), "http") {
		if err := hikvision.ValidateExternalURL(rawChat, true); err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "非法的飞书 Webhook 地址: " + err.Error(), "data": false})
			return
		}
		enc, encErr := hikvision.EncryptSecretHex(rawChat)
		if encErr != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": encErr.Error(), "data": false})
			return
		}
		storedChat = enc
	}

	enabledInt := 0
	if req.Enabled {
		enabledInt = 1
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO attendance_weekly_rank_config
		(tenant_id, name, enabled, push_weekday, push_time, role_id, operator_user_id, chat_id, punch_hour_start, punch_hour_end, deleted)
		VALUES (?,?,?,?,?,?,?,?,?,?,0)
		ON CONFLICT (tenant_id) DO UPDATE SET
			name = excluded.name,
			enabled = excluded.enabled,
			push_weekday = excluded.push_weekday,
			push_time = excluded.push_time,
			role_id = excluded.role_id,
			operator_user_id = excluded.operator_user_id,
			chat_id = excluded.chat_id,
			punch_hour_start = excluded.punch_hour_start,
			punch_hour_end = excluded.punch_hour_end,
			update_time = datetime('now', '+8 hours'),
			deleted = 0`,
		tenantID, strings.TrimSpace(req.Name), enabledInt, req.PushWeekday, pt,
		strings.TrimSpace(req.RoleID), strings.TrimSpace(req.OperatorUserID), storedChat,
		req.PunchHourStart, req.PunchHourEnd)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// getLastWeekDateRange returns (lastMonday, lastSunday) formatted as YYYYMMDD.
func getLastWeekDateRange(now time.Time) (string, string) {
	// Go Weekday: Sunday=0, Monday=1 .. Saturday=6 -> convert to Monday=0 .. Sunday=6
	offset := (int(now.Weekday()) + 6) % 7
	thisMonday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -offset)
	lastMonday := thisMonday.AddDate(0, 0, -7)
	lastSunday := lastMonday.AddDate(0, 0, 6)
	return lastMonday.Format("20060102"), lastSunday.Format("20060102")
}

// parseFeishuNormalPunchSeconds extracts seconds-of-day from "正常(HH:MM)" within [startHour, endHour].
func parseFeishuNormalPunchSeconds(val string, startHour, endHour int) (int, bool) {
	m := feishuNormalPunchRegex.FindStringSubmatch(val)
	if len(m) != 3 {
		return 0, false
	}
	hh, err1 := strconv.Atoi(m[1])
	mm, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return 0, false
	}
	secs := hh*3600 + mm*60
	if secs >= startHour*3600 && secs <= endHour*3600 {
		return secs, true
	}
	return 0, false
}

type personalRankItem struct {
	Rank    int
	Name    string
	Count   int
	AvgTime string
	AvgSecs float64
}

type deptRankItem struct {
	Rank       int
	Department string
	Members    int
	AvgTime    string
	AvgSecs    float64
}

func formatAvgSecondsHHMM(avgSecs float64) string {
	if math.IsInf(avgSecs, 0) || math.IsNaN(avgSecs) {
		return "无打卡"
	}
	total := int(avgSecs)
	return fmt.Sprintf("%02d:%02d", total/3600, (total%3600)/60)
}

func rankMedalIcon(rank int) string {
	switch rank {
	case 1:
		return "🥇"
	case 2:
		return "🥈"
	case 3:
		return "🥉"
	default:
		return strconv.Itoa(rank)
	}
}

func computePersonalAndDeptRanking(
	userDatas []feishu.AttendanceUserStatData,
	startHour, endHour int,
) ([]personalRankItem, []deptRankItem) {
	type acc struct {
		name       string
		count      int
		totalSecs  int
		department string
	}
	userStats := make(map[string]*acc)
	var order []string

	for _, entry := range userDatas {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			name = "未知"
		}
		userKey := strings.TrimSpace(entry.UserID)
		if userKey == "" {
			userKey = name
		}
		dept := "未知部门"
		for _, field := range entry.Datas {
			if field.Title == "部门" && strings.TrimSpace(field.Value) != "" {
				dept = strings.TrimSpace(field.Value)
				break
			}
		}
		st, ok := userStats[userKey]
		if !ok {
			st = &acc{name: name, department: dept}
			userStats[userKey] = st
			order = append(order, userKey)
		}
		for _, field := range entry.Datas {
			if secs, valid := parseFeishuNormalPunchSeconds(field.Value, startHour, endHour); valid {
				st.count++
				st.totalSecs += secs
			}
		}
	}

	personal := make([]personalRankItem, 0, len(userStats))
	deptMembers := make(map[string][]float64)
	var deptNames []string

	for _, userKey := range order {
		st := userStats[userKey]
		if _, exists := deptMembers[st.department]; !exists {
			deptMembers[st.department] = nil
			deptNames = append(deptNames, st.department)
		}
		avgSecs := math.Inf(1)
		if st.count > 0 {
			avgSecs = float64(st.totalSecs) / float64(st.count)
			deptMembers[st.department] = append(deptMembers[st.department], avgSecs)
		}
		personal = append(personal, personalRankItem{
			Name:    st.name,
			Count:   st.count,
			AvgTime: formatAvgSecondsHHMM(avgSecs),
			AvgSecs: avgSecs,
		})
	}

	sort.SliceStable(personal, func(i, j int) bool {
		return personal[i].AvgSecs < personal[j].AvgSecs
	})
	for i := range personal {
		personal[i].Rank = i + 1
	}

	depts := make([]deptRankItem, 0, len(deptMembers))
	for _, dName := range deptNames {
		emps := deptMembers[dName]
		avgSecs := math.Inf(1)
		if len(emps) > 0 {
			sum := 0.0
			for _, v := range emps {
				sum += v
			}
			avgSecs = sum / float64(len(emps))
		}
		depts = append(depts, deptRankItem{
			Department: dName,
			Members:    len(emps),
			AvgTime:    formatAvgSecondsHHMM(avgSecs),
			AvgSecs:    avgSecs,
		})
	}
	sort.SliceStable(depts, func(i, j int) bool {
		return depts[i].AvgSecs < depts[j].AvgSecs
	})
	for i := range depts {
		depts[i].Rank = i + 1
	}

	return personal, depts
}

func buildWeeklyRankingCardJSON(personal []personalRankItem, depts []deptRankItem, fromDate, toDate string) (string, error) {
	fmtDate := func(d string) string {
		if len(d) == 8 {
			return d[:4] + "-" + d[4:6] + "-" + d[6:]
		}
		return d
	}

	personalRows := make([]map[string]interface{}, 0, len(personal))
	for _, it := range personal {
		personalRows = append(personalRows, map[string]interface{}{
			"rank":  rankMedalIcon(it.Rank),
			"name":  it.Name,
			"count": it.Count,
			"time":  it.AvgTime,
		})
	}
	deptRows := make([]map[string]interface{}, 0, len(depts))
	for _, it := range depts {
		deptRows = append(deptRows, map[string]interface{}{
			"rank":       rankMedalIcon(it.Rank),
			"department": it.Department,
			"members":    it.Members,
			"avgTime":    it.AvgTime,
		})
	}

	card := map[string]interface{}{
		"config": map[string]interface{}{
			"wide_screen_mode": true,
			"update_multi":     true,
		},
		"i18n_header": map[string]interface{}{
			"zh_cn": map[string]interface{}{
				"title": map[string]interface{}{
					"tag":     "plain_text",
					"content": "🏆 上周考勤排行榜",
				},
				"subtitle": map[string]interface{}{
					"tag":     "plain_text",
					"content": fmt.Sprintf("📊 数据范围：%s 至 %s", fmtDate(fromDate), fmtDate(toDate)),
				},
				"template": "blue",
			},
		},
		"i18n_elements": map[string]interface{}{
			"zh_cn": []map[string]interface{}{
				{"tag": "markdown", "content": "**👤 个人打卡排名**"},
				{
					"tag": "table",
					"columns": []map[string]interface{}{
						{"data_type": "text", "name": "rank", "display_name": "排名", "horizontal_align": "center"},
						{"data_type": "text", "name": "name", "display_name": "姓名", "horizontal_align": "left"},
						{"data_type": "number", "name": "count", "display_name": "打卡次数", "horizontal_align": "right"},
						{"data_type": "text", "name": "time", "display_name": "平均上班时间", "horizontal_align": "center"},
					},
					"rows":         personalRows,
					"row_height":   "low",
					"header_style": map[string]interface{}{"background_style": "none", "bold": true},
					"page_size":    10,
				},
				{"tag": "hr"},
				{"tag": "markdown", "content": "**🏢 部门打卡排名**"},
				{
					"tag": "table",
					"columns": []map[string]interface{}{
						{"data_type": "text", "name": "rank", "display_name": "排名", "horizontal_align": "center"},
						{"data_type": "text", "name": "department", "display_name": "部门", "horizontal_align": "left"},
						{"data_type": "number", "name": "members", "display_name": "员工人数", "horizontal_align": "right"},
						{"data_type": "text", "name": "avgTime", "display_name": "平均上班时间", "horizontal_align": "center"},
					},
					"rows":         deptRows,
					"row_height":   "low",
					"header_style": map[string]interface{}{"background_style": "none", "bold": true},
					"page_size":    10,
				},
				{
					"tag": "note",
					"elements": []map[string]interface{}{
						{"tag": "standard_icon", "token": "robot_outlined"},
						{"tag": "plain_text", "content": "如需查看完整榜单，请点击翻页按钮"},
					},
				},
			},
		},
	}
	raw, err := json.Marshal(card)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (h *AttendanceUIHandler) recordWeeklyRankResult(ctx context.Context, tenantID int64, status, msg string) {
	if h.store == nil {
		return
	}
	_, _ = h.store.ExecWrite(ctx, `
		UPDATE attendance_weekly_rank_config
		SET last_push_time = ?, last_push_status = ?, last_push_msg = ?, update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND deleted = 0`,
		db.NowShanghai().Format("2006-01-02 15:04:05"), status, msg, tenantID)
}

// RunWeeklyRankingPush executes the feishu_st ranking pipeline and sends the interactive card to the configured chat.
func (h *AttendanceUIHandler) RunWeeklyRankingPush(
	ctx context.Context,
	cache *db.HotCache,
	tenantID int64,
	force bool,
) (string, error) {
	cfg := h.loadWeeklyRankConfig(ctx, tenantID)
	if !force && !cfg.Enabled {
		return "每周考勤排行榜未启用，跳过自动推送；如需测试请点击「执行一次」", nil
	}
	return h.runWeeklyRankingPushWithConfig(ctx, cache, tenantID, cfg, force)
}

func (h *AttendanceUIHandler) runWeeklyRankingPushWithConfig(
	ctx context.Context,
	cache *db.HotCache,
	tenantID int64,
	cfg weeklyRankConfig,
	force bool,
) (string, error) {
	if strings.TrimSpace(cfg.RoleID) == "" || strings.TrimSpace(cfg.ChatID) == "" || strings.TrimSpace(cfg.OperatorUserID) == "" {
		err := fmt.Errorf("每周排名配置不完整（roleId/operatorUserId/chatId 均必填）")
		h.recordWeeklyRankResult(ctx, tenantID, "FAILED", err.Error())
		return "", err
	}

	loc := db.ShanghaiLoc()
	fromDate, toDate := getLastWeekDateRange(time.Now().In(loc))

	dedupKey := fmt.Sprintf("attendance:feishu:weekly_rank:%d:%s", tenantID, fromDate)
	acquiredDedup := false
	if !force && cache != nil {
		ok, rErr := cache.SetNX(ctx, dedupKey, "1", 7*24*time.Hour)
		if rErr == nil && !ok {
			return fmt.Sprintf("上周 (%s~%s) 排行榜已推送过（命中 7 天防重锁），跳过自动推送；如需重推请点击「执行一次」", fromDate, toDate), nil
		}
		if rErr == nil && ok {
			acquiredDedup = true
		}
	}
	releaseDedup := func() {
		if acquiredDedup && cache != nil {
			_ = cache.Del(context.Background(), dedupKey)
		}
	}

	appID, appSecret, err := h.loadFeishuAppCredentials(ctx, tenantID)
	if err != nil {
		releaseDedup()
		h.recordWeeklyRankResult(ctx, tenantID, "FAILED", err.Error())
		return "", err
	}
	cli := feishu.NewClient(appID, appSecret)

	userIDs, err := cli.GetFunctionalRoleMembers(ctx, cfg.RoleID)
	if err != nil {
		releaseDedup()
		h.recordWeeklyRankResult(ctx, tenantID, "FAILED", err.Error())
		return "", err
	}
	if len(userIDs) == 0 {
		msg := fmt.Sprintf("角色 %s 成员为空，跳过推送", cfg.RoleID)
		h.recordWeeklyRankResult(ctx, tenantID, "SKIPPED", msg)
		return msg, nil
	}

	userDatas, err := cli.QueryAttendanceUserStats(ctx, userIDs, fromDate, toDate, cfg.OperatorUserID)
	if err != nil {
		releaseDedup()
		h.recordWeeklyRankResult(ctx, tenantID, "FAILED", err.Error())
		return "", err
	}
	if len(userDatas) == 0 {
		msg := fmt.Sprintf("上周 (%s..%s) 未查询到飞书考勤数据，跳过推送", fromDate, toDate)
		h.recordWeeklyRankResult(ctx, tenantID, "SKIPPED", msg)
		return msg, nil
	}

	personal, depts := computePersonalAndDeptRanking(userDatas, cfg.PunchHourStart, cfg.PunchHourEnd)
	cardJSON, err := buildWeeklyRankingCardJSON(personal, depts, fromDate, toDate)
	if err != nil {
		releaseDedup()
		h.recordWeeklyRankResult(ctx, tenantID, "FAILED", err.Error())
		return "", err
	}
	targetChat := strings.TrimSpace(cfg.ChatID)
	if strings.HasPrefix(strings.ToLower(targetChat), "http") {
		if err := hikvision.ValidateExternalURL(targetChat, true); err != nil {
			releaseDedup()
			h.recordWeeklyRankResult(ctx, tenantID, "FAILED", err.Error())
			return "", err
		}
		err = feishu.SendRawInteractiveCardToWebhook(ctx, targetChat, cardJSON)
	} else {
		err = cli.SendInteractiveCardToChat(ctx, targetChat, cardJSON)
	}
	if err != nil {
		releaseDedup()
		h.recordWeeklyRankResult(ctx, tenantID, "FAILED", err.Error())
		return "", err
	}

	summaryMsg := fmt.Sprintf("已推送上周 (%s~%s) 排行榜：个人 %d 人，部门 %d 个", fromDate, toDate, len(personal), len(depts))
	h.recordWeeklyRankResult(ctx, tenantID, "SUCCESS", summaryMsg)
	log.Printf("[Attendance][WeeklyRank] %s", summaryMsg)
	return summaryMsg, nil
}

// RunWeeklyRankingPushWithParam runs the weekly ranking push using optional JSON overrides in memory without mutating DB config.
func (h *AttendanceUIHandler) RunWeeklyRankingPushWithParam(ctx context.Context, cache *db.HotCache, tenantID int64, paramJSON string, force bool) (string, error) {
	return h.runWeeklyRankingPushInternal(ctx, cache, tenantID, paramJSON, force)
}

func (h *AttendanceUIHandler) runWeeklyRankingPushInternal(ctx context.Context, cache *db.HotCache, tenantID int64, paramJSON string, force bool) (string, error) {
	// Fallback wrapper updated in Step 4; apply overrides safely on a copy if provided.
	if strings.TrimSpace(paramJSON) != "" {
		var override struct {
			RoleID         string `json:"roleId"`
			OperatorUserID string `json:"operatorUserId"`
			ChatID         string `json:"chatId"`
			WebhookURL     string `json:"webhookUrl"`
			PunchHourStart int    `json:"punchHourStart"`
			PunchHourEnd   int    `json:"punchHourEnd"`
		}
		if json.Unmarshal([]byte(paramJSON), &override) == nil && (override.RoleID != "" || override.ChatID != "" || override.WebhookURL != "") {
			cfg := h.loadWeeklyRankConfig(ctx, tenantID)
			if override.RoleID != "" {
				cfg.RoleID = override.RoleID
			}
			if override.OperatorUserID != "" {
				cfg.OperatorUserID = override.OperatorUserID
			}
			if override.WebhookURL != "" {
				cfg.ChatID = override.WebhookURL
			} else if override.ChatID != "" {
				cfg.ChatID = override.ChatID
			}
			if override.PunchHourStart > 0 {
				cfg.PunchHourStart = override.PunchHourStart
			}
			if override.PunchHourEnd > 0 {
				cfg.PunchHourEnd = override.PunchHourEnd
			}
			return h.runWeeklyRankingPushWithConfig(ctx, cache, tenantID, cfg, force)
		}
	}
	return h.RunWeeklyRankingPush(ctx, cache, tenantID, force)
}

// TriggerWeeklyRankPush POST /admin-api/attendance/feishu/weekly-rank/trigger
func (h *AttendanceUIHandler) TriggerWeeklyRankPush(c *gin.Context) {
	msg, err := h.RunWeeklyRankingPush(c.Request.Context(), nil, getTenantID(c), true)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": msg, "data": true})
}

// StartWeeklyRankScheduler checks once per minute whether it matches the configured weekday & HH:MM.
func (h *AttendanceUIHandler) StartWeeklyRankScheduler(ctx context.Context, cache *db.HotCache) {
	loc := db.ShanghaiLoc()
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			shNow := now.In(loc)
			isoWeekday := int(shNow.Weekday())
			if isoWeekday == 0 {
				isoWeekday = 7 // Sunday = 7
			}
			hm := shNow.Format("15:04")

			rows, err := h.store.ReadDB.QueryContext(ctx, `
				SELECT tenant_id, COALESCE(push_weekday,1), COALESCE(push_time,'08:00')
				FROM attendance_weekly_rank_config
				WHERE deleted = 0 AND enabled = 1`)
			if err != nil {
				continue
			}
			type job struct {
				tenantID int64
				wd       int
				pt       string
			}
			var jobs []job
			for rows.Next() {
				var j job
				if err := rows.Scan(&j.tenantID, &j.wd, &j.pt); err == nil {
					jobs = append(jobs, j)
				}
			}
			_ = rows.Close()

			for _, j := range jobs {
				if j.wd == isoWeekday && strings.TrimSpace(j.pt) == hm {
					if _, err := h.RunWeeklyRankingPush(ctx, cache, j.tenantID, false); err != nil {
						log.Printf("[Attendance][WeeklyRank] Scheduled push failed (tenant=%d): %v", j.tenantID, err)
					}
				}
			}
		}
	}
}
