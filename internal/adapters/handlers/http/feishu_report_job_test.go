package http

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"yw-attendance-engine/internal/adapters/feishu"
)

func TestSalesReportPeriodRanges(t *testing.T) {
	loc := shanghaiLocation()

	// Weekly range: Wednesday 2026-04-08 -> Mon 2026-04-06 00:00:00 ~ Sun 2026-04-12 23:59:59
	wed := time.Date(2026, 4, 8, 15, 30, 0, 0, loc)
	ws, we := salesReportWeekRange(wed)
	require.Equal(t, "2026-04-06 00:00:00", ws.Format("2006-01-02 15:04:05"))
	require.Equal(t, "2026-04-12 23:59:59", we.Format("2006-01-02 15:04:05"))
	require.Equal(t, time.Monday, ws.Weekday())
	require.Equal(t, time.Sunday, we.Weekday())

	// Weekly range on Sunday: 2026-04-12 -> still Mon 2026-04-06 ~ Sun 2026-04-12
	sun := time.Date(2026, 4, 12, 22, 30, 0, 0, loc)
	wsSun, weSun := salesReportWeekRange(sun)
	require.Equal(t, ws, wsSun)
	require.Equal(t, we, weSun)

	// Weekly range across year boundary: 2026-01-01 (Thu) -> Mon 2025-12-29 ~ Sun 2026-01-04
	jan1 := time.Date(2026, 1, 1, 9, 0, 0, 0, loc)
	wsCross, weCross := salesReportWeekRange(jan1)
	require.Equal(t, "2025-12-29 00:00:00", wsCross.Format("2006-01-02 15:04:05"))
	require.Equal(t, "2026-01-04 23:59:59", weCross.Format("2006-01-02 15:04:05"))

	// Monthly ranges: 28 / 29 / 30 / 31 days
	cases := []struct {
		now       time.Time
		wantStart string
		wantEnd   string
	}{
		{time.Date(2025, 2, 15, 10, 0, 0, 0, loc), "2025-02-01 00:00:00", "2025-02-28 23:59:59"},
		{time.Date(2024, 2, 29, 23, 0, 0, 0, loc), "2024-02-01 00:00:00", "2024-02-29 23:59:59"},
		{time.Date(2026, 4, 30, 12, 0, 0, 0, loc), "2026-04-01 00:00:00", "2026-04-30 23:59:59"},
		{time.Date(2026, 12, 17, 8, 0, 0, 0, loc), "2026-12-01 00:00:00", "2026-12-31 23:59:59"},
	}
	for _, tc := range cases {
		ms, me := salesReportMonthRange(tc.now)
		require.Equal(t, tc.wantStart, ms.Format("2006-01-02 15:04:05"))
		require.Equal(t, tc.wantEnd, me.Format("2006-01-02 15:04:05"))
	}
}

func TestSalesReportListExpectedDates(t *testing.T) {
	loc := shanghaiLocation()
	mon := time.Date(2026, 4, 6, 0, 0, 0, 0, loc)
	sun := time.Date(2026, 4, 12, 23, 59, 59, 0, loc)

	// Default Mon-Fri
	defaultDates := listExpectedReportDates(mon, sun, nil)
	require.Equal(t, []string{
		"2026-04-06", "2026-04-07", "2026-04-08", "2026-04-09", "2026-04-10",
	}, defaultDates)

	// Mid-week cutoff (Wednesday morning)
	wedMorning := time.Date(2026, 4, 8, 9, 15, 0, 0, loc)
	midDates := listExpectedReportDates(mon, wedMorning, nil)
	require.Equal(t, []string{"2026-04-06", "2026-04-07", "2026-04-08"}, midDates)

	// Custom workdays: Mon-Sat + Sunday via 7
	custom7 := listExpectedReportDates(mon, sun, []int{1, 6, 7})
	require.Equal(t, []string{"2026-04-06", "2026-04-11", "2026-04-12"}, custom7)

	// Custom workdays: Sunday via 0
	custom0 := listExpectedReportDates(mon, sun, []int{0, 3})
	require.Equal(t, []string{"2026-04-08", "2026-04-12"}, custom0)

	// Inverted range -> empty
	require.Empty(t, listExpectedReportDates(sun, mon, nil))
}

func TestSalesReportAggregatePeriod(t *testing.T) {
	loc := shanghaiLocation()
	ts := func(y, m, d, hh, mm int) int64 {
		return time.Date(y, time.Month(m), d, hh, mm, 0, 0, loc).Unix()
	}

	expectedDates := []string{"2026-04-06", "2026-04-07", "2026-04-08", "2026-04-09", "2026-04-10"}
	expectedUsers := map[string]string{
		"u1": "张三",
		"u2": "李四",
		"u3": "王五",
		"u4": "赵六",
	}

	tasks := []feishu.ReportTask{
		// u1: 5 workdays + same-day double edit on 04-06 + extra Saturday submission -> 6 distinct days, 7 submissions
		{TaskID: "t1", FromUserID: "u1", FromUserName: "张三", CommitTime: ts(2026, 4, 6, 18, 0)},
		{TaskID: "t2", FromUserID: "u1", FromUserName: "张三", CommitTime: ts(2026, 4, 6, 20, 30)}, // same-day dedup
		{TaskID: "t3", FromUserID: "u1", FromUserName: "张三", CommitTime: ts(2026, 4, 7, 19, 0)},
		{TaskID: "t4", FromUserID: "u1", FromUserName: "张三", CommitTime: ts(2026, 4, 8, 19, 0)},
		{TaskID: "t5", FromUserID: "u1", FromUserName: "张三", CommitTime: ts(2026, 4, 9, 19, 0)},
		{TaskID: "t6", FromUserID: "u1", FromUserName: "张三", CommitTime: ts(2026, 4, 10, 19, 0)},
		{TaskID: "t7", FromUserID: "u1", FromUserName: "张三", CommitTime: ts(2026, 4, 11, 11, 0)}, // Saturday

		// u2: missed Friday 04-10, made up on Saturday 04-11 -> 5 submitted days (weekend makeup credit)
		{TaskID: "t8", FromUserID: "u2", FromUserName: "李四", CommitTime: ts(2026, 4, 6, 18, 0)},
		{TaskID: "t9", FromUserID: "u2", FromUserName: "李四", CommitTime: ts(2026, 4, 7, 18, 0)},
		{TaskID: "t10", FromUserID: "u2", FromUserName: "李四", CommitTime: ts(2026, 4, 8, 18, 0)},
		{TaskID: "t11", FromUserID: "u2", FromUserName: "李四", CommitTime: ts(2026, 4, 9, 18, 0)},
		{TaskID: "t12", FromUserID: "u2", FromUserName: "李四", CommitTime: ts(2026, 4, 11, 10, 0)},

		// u3: partial (2 days)
		{TaskID: "t13", FromUserID: "u3", FromUserName: "王五", CommitTime: ts(2026, 4, 6, 18, 0)},
		{TaskID: "t14", FromUserID: "u3", FromUserName: "王五", CommitTime: ts(2026, 4, 8, 18, 0)},

		// u4: zero submissions
	}

	summary := aggregateSalesReportPeriod(expectedUsers, tasks, expectedDates, loc)
	require.Equal(t, 4, summary.MemberCount)
	require.Equal(t, 5, summary.ExpectedDays)
	require.Equal(t, 20, summary.TotalExpectedPersonDays)
	require.Equal(t, 12, summary.TotalEffectiveSubmittedPersonDays) // min(6,5)+min(5,5)+2+0
	require.Equal(t, 13, summary.TotalActualSubmittedPersonDays)    // 6+5+2+0
	require.Equal(t, 14, summary.TotalSubmissions)
	require.InDelta(t, 60.0, summary.OverallRate, 0.001)
	require.Equal(t, 2, summary.FullCount)
	require.Equal(t, 1, summary.IncompleteCount)
	require.Equal(t, 1, summary.ZeroCount)

	// Deterministic sort: u1 (6 days, 7 subs) -> u2 (5 days, 5 subs) -> u3 (2 days) -> u4 (0 days)
	require.Len(t, summary.Members, 4)
	require.Equal(t, "u1", summary.Members[0].UserID)
	require.Equal(t, 6, summary.Members[0].SubmittedDays)
	require.Equal(t, 7, summary.Members[0].TotalSubmissions)
	require.Equal(t, 0, summary.Members[0].MissingDays)
	require.Equal(t, 100.0, summary.Members[0].CompletionRate)
	require.Equal(t, "full", summary.Members[0].Status)
	require.Equal(t, ts(2026, 4, 11, 11, 0), summary.Members[0].LatestCommitTime)

	require.Equal(t, "u2", summary.Members[1].UserID)
	require.Equal(t, 5, summary.Members[1].SubmittedDays)
	require.Equal(t, 0, summary.Members[1].MissingDays)
	require.Equal(t, "full", summary.Members[1].Status)
	require.Equal(t, []string{"04-10"}, summary.Members[1].MissingWorkdayDates)

	require.Equal(t, "u3", summary.Members[2].UserID)
	require.Equal(t, 2, summary.Members[2].SubmittedDays)
	require.Equal(t, 3, summary.Members[2].MissingDays)
	require.Equal(t, "partial", summary.Members[2].Status)
	require.Equal(t, []string{"04-07", "04-09", "04-10"}, summary.Members[2].MissingWorkdayDates)

	require.Equal(t, "u4", summary.Members[3].UserID)
	require.Equal(t, 0, summary.Members[3].SubmittedDays)
	require.Equal(t, 5, summary.Members[3].MissingDays)
	require.Equal(t, "none", summary.Members[3].Status)
	require.Equal(t, []string{"04-06", "04-07", "04-08", "04-09", "04-10"}, summary.Members[3].MissingWorkdayDates)

	// Derive roster from tasks when expectedUsers is empty + custom workdays
	customDates := listExpectedReportDates(
		time.Date(2026, 4, 6, 0, 0, 0, 0, loc),
		time.Date(2026, 4, 12, 23, 59, 59, 0, loc),
		[]int{1, 2, 3, 4, 5, 6}, // Mon-Sat = 6 days
	)
	derived := aggregateSalesReportPeriod(nil, tasks, customDates, loc)
	require.Equal(t, 3, derived.MemberCount)
	require.Equal(t, 6, derived.ExpectedDays)
	require.Equal(t, 18, derived.TotalExpectedPersonDays)

	// >40 members check
	manyUsers := make(map[string]string, 45)
	for i := 1; i <= 45; i++ {
		manyUsers[fmt.Sprintf("u%02d", i)] = fmt.Sprintf("员工%02d", i)
	}
	manySummary := aggregateSalesReportPeriod(manyUsers, nil, expectedDates, loc)
	require.Equal(t, 45, manySummary.MemberCount)
	require.Equal(t, 45, manySummary.ZeroCount)
	require.Equal(t, 225, manySummary.TotalExpectedPersonDays)
}

func TestSalesReportPeriodCardJSON(t *testing.T) {
	loc := shanghaiLocation()
	wStart := time.Date(2026, 4, 6, 0, 0, 0, 0, loc)
	wEnd := time.Date(2026, 4, 12, 23, 59, 59, 0, loc)

	// 1. Weekly card >= 80% -> template "blue", missing dates capped at 5
	weeklySummary := salesReportPeriodSummary{
		MemberCount:                       2,
		ExpectedDays:                      6,
		TotalExpectedPersonDays:           12,
		TotalEffectiveSubmittedPersonDays: 10,
		TotalActualSubmittedPersonDays:    10,
		TotalSubmissions:                  10,
		OverallRate:                       83.3,
		FullCount:                         1,
		IncompleteCount:                   1,
		ZeroCount:                         0,
		Members: []salesReportMemberPeriodStat{
			{UserID: "u1", Name: "张三", SubmittedDays: 6, ExpectedDays: 6, TotalSubmissions: 6, CompletionRate: 100, Status: "full"},
			{
				UserID: "u2", Name: "李四", SubmittedDays: 4, ExpectedDays: 6, MissingDays: 2,
				TotalSubmissions: 4, CompletionRate: 66.7, Status: "partial",
				MissingWorkdayDates: []string{"04-06", "04-07", "04-08", "04-09", "04-10", "04-11"},
			},
		},
	}
	wJSON, err := buildSalesReportPeriodCardJSON("weekly", "销售部工作日报", wStart, wEnd, weeklySummary)
	require.NoError(t, err)
	var wParsed map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(wJSON), &wParsed))
	wHeader := wParsed["header"].(map[string]interface{})
	require.Equal(t, "blue", wHeader["template"])
	require.Equal(t, "📊 销售部工作日报 - 当周汇报统计（2026-04-06 ~ 2026-04-12）", wHeader["title"].(map[string]interface{})["content"])
	wContent := wParsed["elements"].([]interface{})[0].(map[string]interface{})["content"].(string)
	require.Contains(t, wContent, "04-06、04-07、04-08、04-09、04-10")
	require.NotContains(t, wContent, "04-11")

	// 2. Monthly card >= 80% -> template "indigo", monthly title & "姓名(缺K天)"
	mStart := time.Date(2026, 4, 1, 0, 0, 0, 0, loc)
	mEnd := time.Date(2026, 4, 30, 23, 59, 59, 0, loc)
	mJSON, err := buildSalesReportPeriodCardJSON("monthly", "销售部工作日报", mStart, mEnd, weeklySummary)
	require.NoError(t, err)
	var mParsed map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(mJSON), &mParsed))
	mHeader := mParsed["header"].(map[string]interface{})
	require.Equal(t, "indigo", mHeader["template"])
	require.Equal(t, "📈 销售部工作日报 - 当月汇报统计（2026年04月）", mHeader["title"].(map[string]interface{})["content"])
	mContent := mParsed["elements"].([]interface{})[0].(map[string]interface{})["content"].(string)
	require.Contains(t, mContent, "2026-04-01 ~ 2026-04-30")
	require.Contains(t, mContent, "李四(缺2天)")

	// 3. Full attendance -> template "green" and praise
	fullSummary := salesReportPeriodSummary{
		MemberCount:                       1,
		ExpectedDays:                      5,
		TotalExpectedPersonDays:           5,
		TotalEffectiveSubmittedPersonDays: 5,
		TotalActualSubmittedPersonDays:    5,
		TotalSubmissions:                  5,
		OverallRate:                       100.0,
		FullCount:                         1,
		Members: []salesReportMemberPeriodStat{
			{UserID: "u1", Name: "张三", SubmittedDays: 5, ExpectedDays: 5, TotalSubmissions: 5, CompletionRate: 100, Status: "full"},
		},
	}
	gJSON, err := buildSalesReportPeriodCardJSON("monthly", "销售部工作日报", mStart, mEnd, fullSummary)
	require.NoError(t, err)
	var gParsed map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(gJSON), &gParsed))
	require.Equal(t, "green", gParsed["header"].(map[string]interface{})["template"])
	gContent := gParsed["elements"].([]interface{})[0].(map[string]interface{})["content"].(string)
	require.Contains(t, gContent, "全员满勤")

	// 4. >40 members truncation + <80% template "orange"
	manyUsers := make(map[string]string, 45)
	for i := 1; i <= 45; i++ {
		manyUsers[fmt.Sprintf("u%02d", i)] = fmt.Sprintf("员工%02d", i)
	}
	manySummary := aggregateSalesReportPeriod(manyUsers, nil, []string{"2026-04-06"}, loc)
	tJSON, err := buildSalesReportPeriodCardJSON("weekly", "销售部工作日报", wStart, wEnd, manySummary)
	require.NoError(t, err)
	var tParsed map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(tJSON), &tParsed))
	require.Equal(t, "orange", tParsed["header"].(map[string]interface{})["template"])
	tContent := tParsed["elements"].([]interface{})[0].(map[string]interface{})["content"].(string)
	require.Contains(t, tContent, "其余 5 人已省略")
	require.Equal(t, 40, strings.Count(tContent, "🔴 **员工"))
}

func TestSalesReportMergeParamFallback(t *testing.T) {
	primary := salesReportJobParam{
		RuleName: "大客户销售日报",
		Workdays: []int{1, 2, 3, 4, 5, 6},
		UserIDs:  []string{"u_primary"},
	}
	fallback := salesReportJobParam{
		RuleName:       "默认销售日报",
		RuleID:         "rule_123",
		WebhookURL:     "https://example.invalid/webhook/fallback",
		ChatID:         "oc_123",
		RoleID:         "role_1",
		DepartmentIDs:  []string{"dept_1"},
		ExtraUserIDs:   []string{"u_extra"},
		UserIDs:        []string{"u_fallback"},
		ExcludeUserIDs: []string{"u_ex"},
		Workdays:       []int{1, 2, 3, 4, 5},
	}

	merged := mergeSalesReportParamFallback(primary, fallback)
	require.Equal(t, "大客户销售日报", merged.RuleName)
	require.Equal(t, []int{1, 2, 3, 4, 5, 6}, merged.Workdays)
	require.Equal(t, []string{"u_primary"}, merged.UserIDs)
	require.Equal(t, "rule_123", merged.RuleID)
	require.Equal(t, "https://example.invalid/webhook/fallback", merged.WebhookURL)
	require.Equal(t, "oc_123", merged.ChatID)
	require.Equal(t, "role_1", merged.RoleID)
	require.Equal(t, []string{"dept_1"}, merged.DepartmentIDs)
	require.Equal(t, []string{"u_extra"}, merged.ExtraUserIDs)
	require.Equal(t, []string{"u_ex"}, merged.ExcludeUserIDs)

	// Empty primary RuleName inherits fallback RuleName and Workdays
	emptyPrimary := salesReportJobParam{}
	mergedEmpty := mergeSalesReportParamFallback(emptyPrimary, fallback)
	require.Equal(t, "默认销售日报", mergedEmpty.RuleName)
	require.Equal(t, []int{1, 2, 3, 4, 5}, mergedEmpty.Workdays)
}
