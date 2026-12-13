package http

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"yw-attendance-engine/internal/adapters/feishu"
)

type salesReportJobParam struct {
	RuleName       string   `json:"ruleName"`
	RuleID         string   `json:"ruleId"`
	WebhookURL     string   `json:"webhookUrl"`
	ChatID         string   `json:"chatId"`
	RoleID         string   `json:"roleId"`
	DepartmentIDs  []string `json:"departmentIds"`
	ExtraUserIDs   []string `json:"extraUserIds"`
	UserIDs        []string `json:"userIds"`
	ExcludeUserIDs []string `json:"excludeUserIds"`
}

func parseSalesReportParam(paramJSON string) salesReportJobParam {
	p := salesReportJobParam{RuleName: "销售部工作日报"}
	if strings.TrimSpace(paramJSON) != "" {
		_ = json.Unmarshal([]byte(paramJSON), &p)
	}
	if strings.TrimSpace(p.RuleName) == "" {
		p.RuleName = "销售部工作日报"
	}
	return p
}

func (h *AttendanceUIHandler) resolveSalesReportRuleAndMembers(
	ctx context.Context,
	cli *feishu.Client,
	param salesReportJobParam,
) (ruleID, ruleName, webhookURL string, expectedUsers map[string]string, err error) {
	ruleName = param.RuleName
	ruleID = strings.TrimSpace(param.RuleID)
	webhookURL = strings.TrimSpace(param.WebhookURL)
	if webhookURL == "" {
		webhookURL = strings.TrimSpace(param.ChatID)
	}
	expectedUsers = make(map[string]string)

	var matchedRule *feishu.ReportRule
	rules, qErr := cli.QueryReportRules(ctx, ruleName)
	if qErr != nil && ruleID == "" {
		return "", "", "", nil, fmt.Errorf("查询飞书汇报规则[%s]失败: %w", ruleName, qErr)
	}
	// Fallback: if exact rule_name returned empty, scan recent 14 days of tasks/query (no rule_id)
	// to discover the exact rule_id & rule_name in Feishu.
	var discoveredRules []string
	if len(rules) == 0 && ruleID == "" {
		nowUnix := time.Now().Unix()
		recentTasks, tErr := cli.QueryReportTasks(ctx, "", nowUnix-14*86400, nowUnix)
		if tErr != nil {
			return "", "", "", nil, fmt.Errorf("按名称[%s]未查到规则，且兜底查询近期汇报任务失败: %w", ruleName, tErr)
		}
		seen := make(map[string]string)
		for _, rt := range recentTasks {
			if rt.RuleID != "" {
				seen[rt.RuleID] = strings.TrimSpace(rt.RuleName)
			}
		}
		for rid, rname := range seen {
			discoveredRules = append(discoveredRules, fmt.Sprintf("%s(%s)", rname, rid))
			if strings.Contains(rname, strings.TrimSpace(ruleName)) || strings.Contains(strings.TrimSpace(ruleName), rname) {
				ruleID = rid
				if rname != "" {
					ruleName = rname
					if exactRules, eErr := cli.QueryReportRules(ctx, rname); eErr == nil && len(exactRules) > 0 {
						rules = exactRules
					}
				}
				break
			}
		}
	}
	for i := range rules {
		r := &rules[i]
		if ruleID != "" && r.RuleID == ruleID {
			matchedRule = r
			break
		}
		if strings.TrimSpace(r.Name) == strings.TrimSpace(ruleName) {
			matchedRule = r
			break
		}
	}
	if matchedRule == nil && ruleID == "" {
		for i := range rules {
			r := &rules[i]
			if strings.Contains(strings.TrimSpace(r.Name), strings.TrimSpace(ruleName)) {
				matchedRule = r
				break
			}
		}
	}
	if matchedRule != nil {
		if ruleID == "" {
			ruleID = matchedRule.RuleID
		}
		if matchedRule.Name != "" {
			ruleName = matchedRule.Name
		}
		for _, uid := range matchedRule.FromUserIDs {
			if strings.TrimSpace(uid) != "" {
				expectedUsers[strings.TrimSpace(uid)] = ""
			}
		}
		for _, deptID := range matchedRule.FromDepartmentIDs {
			users, uErr := cli.GetDepartmentUsers(ctx, deptID)
			if uErr != nil {
				return "", "", "", nil, fmt.Errorf("查询汇报部门[%s]成员失败: %w", deptID, uErr)
			}
			for _, u := range users {
				expectedUsers[u.UserID] = u.Name
			}
		}
	}

	if strings.TrimSpace(param.RoleID) != "" {
		uids, rErr := cli.GetFunctionalRoleMembers(ctx, param.RoleID)
		if rErr != nil {
			return "", "", "", nil, fmt.Errorf("查询汇报角色[%s]成员失败: %w", param.RoleID, rErr)
		}
		for _, uid := range uids {
			if _, exists := expectedUsers[uid]; !exists {
				expectedUsers[uid] = ""
			}
		}
	}
	for _, deptID := range param.DepartmentIDs {
		users, uErr := cli.GetDepartmentUsers(ctx, deptID)
		if uErr != nil {
			return "", "", "", nil, fmt.Errorf("查询部门[%s]成员失败: %w", deptID, uErr)
		}
		for _, u := range users {
			expectedUsers[u.UserID] = u.Name
		}
	}
	for _, uid := range append(param.ExtraUserIDs, param.UserIDs...) {
		if u := strings.TrimSpace(uid); u != "" {
			if _, exists := expectedUsers[u]; !exists {
				expectedUsers[u] = ""
			}
		}
	}

	excludeSet := make(map[string]bool, len(param.ExcludeUserIDs))
	for _, ex := range param.ExcludeUserIDs {
		excludeSet[strings.TrimSpace(ex)] = true
	}
	for uid := range excludeSet {
		delete(expectedUsers, uid)
	}

	if ruleID == "" {
		var avail []string
		for _, r := range rules {
			avail = append(avail, fmt.Sprintf("%s(%s)", r.Name, r.RuleID))
		}
		avail = append(avail, discoveredRules...)
		if len(avail) > 0 {
			return "", "", "", nil, fmt.Errorf("未找到名为[%s]的飞书汇报规则，近14天发现的规则: %s", ruleName, strings.Join(avail, ", "))
		}
		return "", "", "", nil, fmt.Errorf("未找到名为[%s]的飞书汇报规则（rules/query 与近14天 tasks/query 均返回0条，请核对应用权限是否已发布生效及规则名称）", ruleName)
	}
	if !strings.HasPrefix(strings.ToLower(webhookURL), "http") {
		return "", "", "", nil, fmt.Errorf("未配置有效的飞书群机器人 Webhook URL，请在 handlerParam 中填写 webhookUrl")
	}

	// Resolve missing display names for user IDs without names
	for uid, name := range expectedUsers {
		if strings.TrimSpace(name) == "" {
			expectedUsers[uid] = cli.GetUserNameByID(ctx, uid)
		}
	}
	return ruleID, ruleName, webhookURL, expectedUsers, nil
}

func computeMissingReportUsers(expectedUsers map[string]string, tasks []feishu.ReportTask) []string {
	submitted := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		if strings.TrimSpace(t.FromUserID) != "" {
			submitted[strings.TrimSpace(t.FromUserID)] = true
		}
	}
	var missing []string
	for uid, name := range expectedUsers {
		if !submitted[uid] {
			display := strings.TrimSpace(name)
			if display == "" {
				display = uid
			}
			missing = append(missing, display)
		}
	}
	sort.Strings(missing)
	return missing
}

func truncateTextRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", " "), "\n", " "))
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func buildSalesReportSummaryCardJSON(
	ruleName, dateStr string,
	expectedCount int,
	tasks []feishu.ReportTask,
	missingNames []string,
	loc *time.Location,
) (string, error) {
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	submittedSet := make(map[string]feishu.ReportTask)
	for _, t := range tasks {
		uid := t.FromUserID
		if uid == "" {
			uid = t.FromUserName
		}
		if prev, ok := submittedSet[uid]; !ok || t.CommitTime > prev.CommitTime {
			submittedSet[uid] = t
		}
	}

	submittedList := make([]feishu.ReportTask, 0, len(submittedSet))
	for _, t := range submittedSet {
		submittedList = append(submittedList, t)
	}
	sort.Slice(submittedList, func(i, j int) bool {
		return submittedList[i].CommitTime < submittedList[j].CommitTime
	})

	submittedCount := len(submittedList)
	if expectedCount < submittedCount {
		expectedCount = submittedCount
	}
	rateStr := "100%"
	if expectedCount > 0 {
		rateStr = fmt.Sprintf("%.1f%%", float64(submittedCount)*100.0/float64(expectedCount))
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("**汇总统计**：应交 **%d** 人 | 已提交 **%d** 人 | 暂未提交 **%d** 人 | 提交率 **%s**\n",
		expectedCount, submittedCount, len(missingNames), rateStr))

	if len(submittedList) > 0 {
		b.WriteString("\n**✅ 已提交汇报摘要**：\n")
		limit := len(submittedList)
		if limit > 25 {
			limit = 25
		}
		for i := 0; i < limit; i++ {
			t := submittedList[i]
			tm := ""
			if t.CommitTime > 0 {
				tm = time.Unix(t.CommitTime, 0).In(loc).Format("15:04")
			}
			snippet := ""
			for _, f := range t.Contents {
				if strings.TrimSpace(f.FieldValue) != "" {
					snippet = fmt.Sprintf("%s：%s", f.FieldName, truncateTextRunes(f.FieldValue, 45))
					break
				}
			}
			if snippet != "" {
				b.WriteString(fmt.Sprintf("- **%s**（%s）— %s\n", t.FromUserName, tm, snippet))
			} else {
				b.WriteString(fmt.Sprintf("- **%s**（%s）已提交\n", t.FromUserName, tm))
			}
		}
		if len(submittedList) > 25 {
			b.WriteString(fmt.Sprintf("… 其余 %d 人已省略\n", len(submittedList)-25))
		}
	} else {
		b.WriteString("\n⚠️ 截至目前暂无人员提交当日汇报。\n")
	}

	if len(missingNames) > 0 {
		b.WriteString(fmt.Sprintf("\n**⏳ 截至 22:30 暂未提交（%d 人）**：%s", len(missingNames), strings.Join(missingNames, "、")))
	} else if expectedCount > 0 {
		b.WriteString("\n🎉 全员已完成当日汇报提交！")
	}

	card := map[string]interface{}{
		"config": map[string]interface{}{"wide_screen_mode": true},
		"header": map[string]interface{}{
			"title": map[string]interface{}{
				"tag":     "plain_text",
				"content": fmt.Sprintf("📋 %s - 当日汇报汇总（%s）", ruleName, dateStr),
			},
			"template": "blue",
		},
		"elements": []map[string]interface{}{
			{"tag": "markdown", "content": b.String()},
		},
	}
	raw, err := json.Marshal(card)
	return string(raw), err
}

func buildSalesReportMissingCardJSON(ruleName, dateStr string, expectedCount, submittedCount int, missingNames []string) (string, error) {
	template := "orange"
	var b strings.Builder
	b.WriteString(fmt.Sprintf("**统计日期**：%s\n**提交情况**：应交 **%d** 人 | 已交 **%d** 人 | 未提交 **%d** 人\n",
		dateStr, expectedCount, submittedCount, len(missingNames)))

	if len(missingNames) == 0 {
		template = "green"
		b.WriteString("\n🎉 昨日全员均已按时提交工作日报，无遗漏人员！")
	} else {
		b.WriteString("\n**🚨 昨日未提交汇报人员名单**：\n")
		for _, name := range missingNames {
			b.WriteString(fmt.Sprintf("- %s\n", name))
		}
		b.WriteString("\n> 请相关同事及时补交昨日工作日报。")
	}

	card := map[string]interface{}{
		"config": map[string]interface{}{"wide_screen_mode": true},
		"header": map[string]interface{}{
			"title": map[string]interface{}{
				"tag":     "plain_text",
				"content": fmt.Sprintf("⏰ %s - 昨日未提交提醒（%s）", ruleName, dateStr),
			},
			"template": template,
		},
		"elements": []map[string]interface{}{
			{"tag": "markdown", "content": b.String()},
		},
	}
	raw, err := json.Marshal(card)
	return string(raw), err
}

// RunSalesReportDailySummary 21:00 当日销售部工作日报汇总推送
func (h *AttendanceUIHandler) RunSalesReportDailySummary(ctx context.Context, tenantID int64, paramJSON string) (string, error) {
	appID, appSecret, err := h.loadFeishuAppCredentials(ctx, tenantID)
	if err != nil {
		return "", err
	}
	cli := feishu.NewClient(appID, appSecret)
	param := parseSalesReportParam(paramJSON)

	ruleID, ruleName, chatID, expectedUsers, err := h.resolveSalesReportRuleAndMembers(ctx, cli, param)
	if err != nil {
		return "", err
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	now := time.Now().In(loc)
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	dayEnd := time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 59, 0, loc)
	dateStr := now.Format("2006-01-02")

	tasks, err := cli.QueryReportTasks(ctx, ruleID, dayStart.Unix(), dayEnd.Unix())
	if err != nil {
		return "", err
	}
	missing := computeMissingReportUsers(expectedUsers, tasks)
	cardJSON, err := buildSalesReportSummaryCardJSON(ruleName, dateStr, len(expectedUsers), tasks, missing, loc)
	if err != nil {
		return "", err
	}
	if err := feishu.SendRawInteractiveCardToWebhook(ctx, chatID, cardJSON); err != nil {
		return "", err
	}
	return fmt.Sprintf("已推送[%s %s]当日汇总：应交%d人，已交%d条，暂未交%d人", ruleName, dateStr, len(expectedUsers), len(tasks), len(missing)), nil
}

// RunSalesReportMissingNotify 次日 08:00 前一日未提交销售部工作日报人员推送
func (h *AttendanceUIHandler) RunSalesReportMissingNotify(ctx context.Context, tenantID int64, paramJSON string) (string, error) {
	appID, appSecret, err := h.loadFeishuAppCredentials(ctx, tenantID)
	if err != nil {
		return "", err
	}
	cli := feishu.NewClient(appID, appSecret)
	param := parseSalesReportParam(paramJSON)

	ruleID, ruleName, chatID, expectedUsers, err := h.resolveSalesReportRuleAndMembers(ctx, cli, param)
	if err != nil {
		return "", err
	}

	loc := time.FixedZone("CST", 8*3600)
	if loaded, lErr := time.LoadLocation("Asia/Shanghai"); lErr == nil && loaded != nil {
		loc = loaded
	}
	yesterday := time.Now().In(loc).AddDate(0, 0, -1)
	if yesterday.Weekday() == time.Sunday {
		return "昨日为周日无销售日报任务，跳过未提交提醒", nil
	}
	dayStart := time.Date(yesterday.Year(), yesterday.Month(), yesterday.Day(), 0, 0, 0, 0, loc)
	dayEnd := time.Date(yesterday.Year(), yesterday.Month(), yesterday.Day(), 23, 59, 59, 0, loc)
	dateStr := yesterday.Format("2006-01-02")

	tasks, err := cli.QueryReportTasks(ctx, ruleID, dayStart.Unix(), dayEnd.Unix())
	if err != nil {
		return "", err
	}
	missing := computeMissingReportUsers(expectedUsers, tasks)
	submittedCount := len(expectedUsers) - len(missing)
	if submittedCount < 0 {
		submittedCount = len(tasks)
	}

	cardJSON, err := buildSalesReportMissingCardJSON(ruleName, dateStr, len(expectedUsers), submittedCount, missing)
	if err != nil {
		return "", err
	}
	if err := feishu.SendRawInteractiveCardToWebhook(ctx, chatID, cardJSON); err != nil {
		return "", err
	}
	return fmt.Sprintf("已推送[%s %s]未提交提醒：应交%d人，未交%d人", ruleName, dateStr, len(expectedUsers), len(missing)), nil
}
