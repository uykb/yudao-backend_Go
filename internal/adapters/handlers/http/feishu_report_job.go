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
	Workdays       []int    `json:"workdays,omitempty"`
}

func parseSalesReportParamRaw(paramJSON string) salesReportJobParam {
	var p salesReportJobParam
	if strings.TrimSpace(paramJSON) != "" {
		_ = json.Unmarshal([]byte(paramJSON), &p)
	}
	return p
}

func parseSalesReportParam(paramJSON string) salesReportJobParam {
	p := parseSalesReportParamRaw(paramJSON)
	if strings.TrimSpace(p.RuleName) == "" {
		p.RuleName = "销售部工作日报"
	}
	return p
}

func mergeSalesReportParamFallback(primary, fallback salesReportJobParam) salesReportJobParam {
	out := primary
	if strings.TrimSpace(out.RuleName) == "" && strings.TrimSpace(fallback.RuleName) != "" {
		out.RuleName = fallback.RuleName
	}
	if strings.TrimSpace(out.RuleID) == "" {
		out.RuleID = fallback.RuleID
	}
	if strings.TrimSpace(out.WebhookURL) == "" {
		out.WebhookURL = fallback.WebhookURL
	}
	if strings.TrimSpace(out.ChatID) == "" {
		out.ChatID = fallback.ChatID
	}
	if strings.TrimSpace(out.RoleID) == "" {
		out.RoleID = fallback.RoleID
	}
	if len(out.DepartmentIDs) == 0 && len(fallback.DepartmentIDs) > 0 {
		out.DepartmentIDs = append([]string(nil), fallback.DepartmentIDs...)
	}
	if len(out.ExtraUserIDs) == 0 && len(fallback.ExtraUserIDs) > 0 {
		out.ExtraUserIDs = append([]string(nil), fallback.ExtraUserIDs...)
	}
	if len(out.UserIDs) == 0 && len(fallback.UserIDs) > 0 {
		out.UserIDs = append([]string(nil), fallback.UserIDs...)
	}
	if len(out.ExcludeUserIDs) == 0 && len(fallback.ExcludeUserIDs) > 0 {
		out.ExcludeUserIDs = append([]string(nil), fallback.ExcludeUserIDs...)
	}
	if len(out.Workdays) == 0 && len(fallback.Workdays) > 0 {
		out.Workdays = append([]int(nil), fallback.Workdays...)
	}
	return out
}

func (h *AttendanceUIHandler) loadSalesReportParamWithFallback(ctx context.Context, paramJSON string) salesReportJobParam {
	param := parseSalesReportParamRaw(paramJSON)
	if strings.TrimSpace(param.WebhookURL) == "" && strings.TrimSpace(param.ChatID) == "" && h != nil && h.store != nil && h.store.ReadDB != nil {
		fallbackHandlers := []string{"feishuSalesReportDailySummaryJob", "feishuSalesReportMissingJob"}
		for _, handlerName := range fallbackHandlers {
			var rawParam string
			err := h.store.ReadDB.QueryRowContext(
				ctx,
				`SELECT COALESCE(handler_param, '') FROM infra_job WHERE handler_name = ? AND deleted = 0 ORDER BY id ASC LIMIT 1`,
				handlerName,
			).Scan(&rawParam)
			if err == nil && strings.TrimSpace(rawParam) != "" {
				param = mergeSalesReportParamFallback(param, parseSalesReportParamRaw(rawParam))
			}
			if strings.TrimSpace(param.WebhookURL) != "" || strings.TrimSpace(param.ChatID) != "" {
				break
			}
		}
	}
	if strings.TrimSpace(param.RuleName) == "" {
		param.RuleName = "销售部工作日报"
	}
	return param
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

func shanghaiLocation() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil && loc != nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}

func salesReportWeekRange(now time.Time) (start, end time.Time) {
	loc := shanghaiLocation()
	t := now.In(loc)
	offset := (int(t.Weekday()) + 6) % 7
	start = time.Date(t.Year(), t.Month(), t.Day()-offset, 0, 0, 0, 0, loc)
	end = time.Date(start.Year(), start.Month(), start.Day()+6, 23, 59, 59, 0, loc)
	return start, end
}

func salesReportMonthRange(now time.Time) (start, end time.Time) {
	loc := shanghaiLocation()
	t := now.In(loc)
	start = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc)
	lastDay := start.AddDate(0, 1, -1)
	end = time.Date(lastDay.Year(), lastDay.Month(), lastDay.Day(), 23, 59, 59, 0, loc)
	return start, end
}

func listExpectedReportDates(start, cutoffEnd time.Time, workdays []int) []string {
	loc := start.Location()
	if loc == nil {
		loc = shanghaiLocation()
	}
	allowed := make(map[time.Weekday]bool, 7)
	if len(workdays) == 0 {
		for _, d := range []int{1, 2, 3, 4, 5} {
			allowed[time.Weekday(d)] = true
		}
	} else {
		for _, d := range workdays {
			if d == 7 {
				allowed[time.Sunday] = true
			} else if d >= 0 && d <= 6 {
				allowed[time.Weekday(d)] = true
			}
		}
	}

	cur := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, loc)
	endInLoc := cutoffEnd.In(loc)
	endDay := time.Date(endInLoc.Year(), endInLoc.Month(), endInLoc.Day(), 0, 0, 0, 0, loc)
	if endDay.Before(cur) {
		return nil
	}

	var dates []string
	for !cur.After(endDay) {
		if allowed[cur.Weekday()] {
			dates = append(dates, cur.Format("2006-01-02"))
		}
		cur = cur.AddDate(0, 0, 1)
	}
	return dates
}

type salesReportMemberPeriodStat struct {
	UserID              string
	Name                string
	SubmittedDays       int
	TotalSubmissions    int
	ExpectedDays        int
	MissingDays         int
	CompletionRate      float64
	MissingWorkdayDates []string
	LatestCommitTime    int64
	Status              string
}

type salesReportPeriodSummary struct {
	MemberCount                     int
	ExpectedDays                    int
	TotalExpectedPersonDays         int
	TotalEffectiveSubmittedPersonDays int
	TotalActualSubmittedPersonDays  int
	TotalSubmissions                int
	OverallRate                     float64
	FullCount                       int
	IncompleteCount                 int
	ZeroCount                       int
	Members                         []salesReportMemberPeriodStat
}

func aggregateSalesReportPeriod(
	expectedUsers map[string]string,
	tasks []feishu.ReportTask,
	expectedDates []string,
	loc *time.Location,
) salesReportPeriodSummary {
	if loc == nil {
		loc = shanghaiLocation()
	}

	userDates := make(map[string]map[string]bool)
	userSubmissions := make(map[string]int)
	userLatestCommit := make(map[string]int64)
	taskNames := make(map[string]string)

	for _, t := range tasks {
		uid := strings.TrimSpace(t.FromUserID)
		if uid == "" {
			uid = strings.TrimSpace(t.FromUserName)
		}
		if uid == "" {
			continue
		}
		if name := strings.TrimSpace(t.FromUserName); name != "" {
			taskNames[uid] = name
		}
		userSubmissions[uid]++
		if t.CommitTime > 0 {
			if t.CommitTime > userLatestCommit[uid] {
				userLatestCommit[uid] = t.CommitTime
			}
			localDate := time.Unix(t.CommitTime, 0).In(loc).Format("2006-01-02")
			if userDates[uid] == nil {
				userDates[uid] = make(map[string]bool)
			}
			userDates[uid][localDate] = true
		}
	}

	roster := make(map[string]string)
	if len(expectedUsers) > 0 {
		for rawUID, rawName := range expectedUsers {
			uid := strings.TrimSpace(rawUID)
			if uid == "" {
				continue
			}
			name := strings.TrimSpace(rawName)
			if name == "" {
				name = taskNames[uid]
			}
			if name == "" {
				name = uid
			}
			roster[uid] = name
		}
	} else {
		for uid := range userSubmissions {
			name := taskNames[uid]
			if name == "" {
				name = uid
			}
			roster[uid] = name
		}
	}

	expectedDays := len(expectedDates)
	expectedShortDates := make([]string, len(expectedDates))
	for i, d := range expectedDates {
		if len(d) >= 10 {
			expectedShortDates[i] = d[5:10]
		} else {
			expectedShortDates[i] = d
		}
	}

	summary := salesReportPeriodSummary{
		MemberCount:             len(roster),
		ExpectedDays:            expectedDays,
		TotalExpectedPersonDays: len(roster) * expectedDays,
		Members:                 make([]salesReportMemberPeriodStat, 0, len(roster)),
	}

	for uid, name := range roster {
		subDateSet := userDates[uid]
		submittedDays := len(subDateSet)
		totalSubs := userSubmissions[uid]
		missingDays := expectedDays - submittedDays
		if missingDays < 0 {
			missingDays = 0
		}

		var missingWorkdayDates []string
		for i, fullDate := range expectedDates {
			if !subDateSet[fullDate] {
				missingWorkdayDates = append(missingWorkdayDates, expectedShortDates[i])
			}
		}

		rate := 0.0
		if expectedDays > 0 {
			rate = float64(submittedDays) * 100.0 / float64(expectedDays)
			if rate > 100.0 {
				rate = 100.0
			}
		} else if submittedDays > 0 {
			rate = 100.0
		}

		status := "partial"
		if submittedDays == 0 {
			status = "none"
			summary.ZeroCount++
		} else if expectedDays == 0 || submittedDays >= expectedDays {
			status = "full"
			summary.FullCount++
		} else {
			summary.IncompleteCount++
		}

		effectiveDays := submittedDays
		if effectiveDays > expectedDays {
			effectiveDays = expectedDays
		}
		summary.TotalEffectiveSubmittedPersonDays += effectiveDays
		summary.TotalActualSubmittedPersonDays += submittedDays
		summary.TotalSubmissions += totalSubs

		summary.Members = append(summary.Members, salesReportMemberPeriodStat{
			UserID:              uid,
			Name:                name,
			SubmittedDays:       submittedDays,
			TotalSubmissions:    totalSubs,
			ExpectedDays:        expectedDays,
			MissingDays:         missingDays,
			CompletionRate:      rate,
			MissingWorkdayDates: missingWorkdayDates,
			LatestCommitTime:    userLatestCommit[uid],
			Status:              status,
		})
	}

	if summary.TotalExpectedPersonDays > 0 {
		summary.OverallRate = float64(summary.TotalEffectiveSubmittedPersonDays) * 100.0 / float64(summary.TotalExpectedPersonDays)
		if summary.OverallRate > 100.0 {
			summary.OverallRate = 100.0
		}
	}

	sort.Slice(summary.Members, func(i, j int) bool {
		a, b := summary.Members[i], summary.Members[j]
		if a.SubmittedDays != b.SubmittedDays {
			return a.SubmittedDays > b.SubmittedDays
		}
		if a.TotalSubmissions != b.TotalSubmissions {
			return a.TotalSubmissions > b.TotalSubmissions
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.UserID < b.UserID
	})

	return summary
}

func buildSalesReportPeriodCardJSON(
	periodType, ruleName string,
	start, end time.Time,
	summary salesReportPeriodSummary,
) (string, error) {
	startStr := start.Format("2006-01-02")
	endStr := end.Format("2006-01-02")

	var title string
	if periodType == "monthly" {
		title = fmt.Sprintf("📈 %s - 当月汇报统计（%s）", ruleName, start.Format("2006年01月"))
	} else {
		title = fmt.Sprintf("📊 %s - 当周汇报统计（%s ~ %s）", ruleName, startStr, endStr)
	}

	template := "orange"
	if summary.MemberCount > 0 && summary.OverallRate >= 99.95 {
		template = "green"
	} else if summary.OverallRate >= 80 {
		if periodType == "monthly" {
			template = "indigo"
		} else {
			template = "blue"
		}
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("**统计周期**：%s ~ %s\n", startStr, endStr))
	b.WriteString(fmt.Sprintf("**应交工作日天数**：%d 天 | **应交人数**：%d 人 | **应交人天**：%d 人天\n",
		summary.ExpectedDays, summary.MemberCount, summary.TotalExpectedPersonDays))
	b.WriteString(fmt.Sprintf("**实交人天 / 总份数**：%d 人天（有效 %d 人天） / **%d** 份 | **整体提交率**：**%.1f%%**\n",
		summary.TotalActualSubmittedPersonDays, summary.TotalEffectiveSubmittedPersonDays, summary.TotalSubmissions, summary.OverallRate))
	b.WriteString(fmt.Sprintf("**人员分布**：全勤 **%d** 人 | 缺交 **%d** 人 | 零提交 **%d** 人\n",
		summary.FullCount, summary.IncompleteCount, summary.ZeroCount))

	b.WriteString("\n**🏆 个人提交排行**：\n")
	if len(summary.Members) == 0 {
		b.WriteString("暂无统计人员或汇报记录。\n")
	} else {
		limit := len(summary.Members)
		if limit > 40 {
			limit = 40
		}
		for i := 0; i < limit; i++ {
			m := summary.Members[i]
			icon := "🟡"
			switch m.Status {
			case "full":
				icon = "✅"
			case "none":
				icon = "🔴"
			}
			b.WriteString(fmt.Sprintf("%d. %s **%s**：%d/%d 天（%.1f%%，共 %d 份）\n",
				i+1, icon, m.Name, m.SubmittedDays, m.ExpectedDays, m.CompletionRate, m.TotalSubmissions))
		}
		if len(summary.Members) > 40 {
			b.WriteString(fmt.Sprintf("… 其余 %d 人已省略\n", len(summary.Members)-40))
		}
	}

	var missingMembers []salesReportMemberPeriodStat
	for _, m := range summary.Members {
		if m.MissingDays > 0 {
			missingMembers = append(missingMembers, m)
		}
	}

	if summary.MemberCount > 0 && len(missingMembers) == 0 {
		b.WriteString("\n🎉 本周期全员满勤完成汇报提交！")
	} else if len(missingMembers) > 0 {
		if periodType == "monthly" {
			parts := make([]string, 0, len(missingMembers))
			for _, m := range missingMembers {
				parts = append(parts, fmt.Sprintf("%s(缺%d天)", m.Name, m.MissingDays))
			}
			b.WriteString(fmt.Sprintf("\n**⏳ 缺交汇总（%d 人）**：%s", len(missingMembers), strings.Join(parts, "、")))
		} else {
			b.WriteString(fmt.Sprintf("\n**⏳ 缺交明细（%d 人）**：\n", len(missingMembers)))
			for _, m := range missingMembers {
				if len(m.MissingWorkdayDates) > 0 {
					dates := m.MissingWorkdayDates
					suffix := ""
					if len(dates) > 5 {
						dates = dates[:5]
						suffix = " 等"
					}
					b.WriteString(fmt.Sprintf("- **%s**：缺 %d 天（未交：%s%s）\n",
						m.Name, m.MissingDays, strings.Join(dates, "、"), suffix))
				} else {
					b.WriteString(fmt.Sprintf("- **%s**：缺 %d 天\n", m.Name, m.MissingDays))
				}
			}
		}
	}

	card := map[string]interface{}{
		"config": map[string]interface{}{"wide_screen_mode": true},
		"header": map[string]interface{}{
			"title": map[string]interface{}{
				"tag":     "plain_text",
				"content": title,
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

func (h *AttendanceUIHandler) runSalesReportPeriodSummary(ctx context.Context, tenantID int64, paramJSON, periodType string) (string, error) {
	appID, appSecret, err := h.loadFeishuAppCredentials(ctx, tenantID)
	if err != nil {
		return "", err
	}
	cli := feishu.NewClient(appID, appSecret)
	param := h.loadSalesReportParamWithFallback(ctx, paramJSON)

	ruleID, ruleName, webhookURL, expectedUsers, err := h.resolveSalesReportRuleAndMembers(ctx, cli, param)
	if err != nil {
		return "", err
	}

	loc := shanghaiLocation()
	now := time.Now().In(loc)

	var periodStart, periodEnd time.Time
	periodLabel := "当周"
	if periodType == "monthly" {
		periodLabel = "当月"
		periodStart, periodEnd = salesReportMonthRange(now)
	} else {
		periodType = "weekly"
		periodStart, periodEnd = salesReportWeekRange(now)
	}

	cutoffEnd := periodEnd
	if now.Before(cutoffEnd) {
		cutoffEnd = now
	}
	queryEnd := cutoffEnd

	expectedDates := listExpectedReportDates(periodStart, cutoffEnd, param.Workdays)
	tasks, err := cli.QueryReportTasks(ctx, ruleID, periodStart.Unix(), queryEnd.Unix())
	if err != nil {
		return "", err
	}

	summary := aggregateSalesReportPeriod(expectedUsers, tasks, expectedDates, loc)
	cardJSON, err := buildSalesReportPeriodCardJSON(periodType, ruleName, periodStart, periodEnd, summary)
	if err != nil {
		return "", err
	}
	if err := feishu.SendRawInteractiveCardToWebhook(ctx, webhookURL, cardJSON); err != nil {
		return "", err
	}
	return fmt.Sprintf("已推送[%s %s~%s]%s统计：应交%d人，工作日%d天，实交%d/%d人天，整体提交率%.1f%%",
		ruleName, periodStart.Format("2006-01-02"), periodEnd.Format("2006-01-02"), periodLabel,
		summary.MemberCount, summary.ExpectedDays, summary.TotalActualSubmittedPersonDays, summary.TotalExpectedPersonDays, summary.OverallRate), nil
}

// RunSalesReportWeeklySummary 当周销售部工作日报统计推送
func (h *AttendanceUIHandler) RunSalesReportWeeklySummary(ctx context.Context, tenantID int64, paramJSON string) (string, error) {
	return h.runSalesReportPeriodSummary(ctx, tenantID, paramJSON, "weekly")
}

// RunSalesReportMonthlySummary 当月销售部工作日报统计推送
func (h *AttendanceUIHandler) RunSalesReportMonthlySummary(ctx context.Context, tenantID int64, paramJSON string) (string, error) {
	return h.runSalesReportPeriodSummary(ctx, tenantID, paramJSON, "monthly")
}
