package http

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/feishu"
)

func TestMatchQuartzCronAndNextTimes(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)

	// 1. Every Monday 08:00: "0 0 8 ? * MON"
	mon8 := time.Date(2026, 12, 14, 8, 0, 0, 0, loc)
	tue8 := time.Date(2026, 12, 15, 8, 0, 0, 0, loc)
	if !matchQuartzCron("0 0 8 ? * MON", mon8) {
		t.Fatal("expected Monday 08:00 to match '0 0 8 ? * MON'")
	}
	if matchQuartzCron("0 0 8 ? * MON", tue8) {
		t.Fatal("expected Tuesday 08:00 NOT to match '0 0 8 ? * MON'")
	}

	// 2. Mon-Fri 22:30: "0 30 22 ? * MON-FRI" (excludes Sat & Sun)
	fri2230 := time.Date(2026, 12, 11, 22, 30, 0, 0, loc)
	sat2230 := time.Date(2026, 12, 12, 22, 30, 0, 0, loc)
	sun2230 := time.Date(2026, 12, 13, 22, 30, 0, 0, loc)
	mon2230 := time.Date(2026, 12, 14, 22, 30, 0, 0, loc)
	mon2100 := time.Date(2026, 12, 14, 21, 0, 0, 0, loc)
	if !matchQuartzCron("0 30 22 ? * MON-FRI", fri2230) || !matchQuartzCron("0 30 22 ? * MON-FRI", mon2230) {
		t.Fatal("expected Mon/Fri 22:30 to match '0 30 22 ? * MON-FRI'")
	}
	if matchQuartzCron("0 30 22 ? * MON-FRI", sat2230) || matchQuartzCron("0 30 22 ? * MON-FRI", sun2230) {
		t.Fatal("expected Sat/Sun 22:30 NOT to match '0 30 22 ? * MON-FRI'")
	}
	if matchQuartzCron("0 30 22 ? * MON-FRI", mon2100) {
		t.Fatal("expected Mon 21:00 NOT to match '0 30 22 ? * MON-FRI'")
	}

	// 3. Mon-Sat 08:00: "0 0 8 ? * MON-SAT" (excludes Sun)
	sat0800 := time.Date(2026, 12, 12, 8, 0, 0, 0, loc)
	sun0800 := time.Date(2026, 12, 13, 8, 0, 0, 0, loc)
	if !matchQuartzCron("0 0 8 ? * MON-SAT", mon8) || !matchQuartzCron("0 0 8 ? * MON-SAT", sat0800) {
		t.Fatal("expected Mon/Sat 08:00 to match '0 0 8 ? * MON-SAT'")
	}
	if matchQuartzCron("0 0 8 ? * MON-SAT", sun0800) {
		t.Fatal("expected Sun 08:00 NOT to match '0 0 8 ? * MON-SAT'")
	}

	// 3. Next 3 firing times for "0 0 8 ? * MON" starting Sat 2026-12-12 15:00
	start := time.Date(2026, 12, 12, 15, 0, 0, 0, loc)
	next := computeNextCronTimes("0 0 8 ? * MON", start, 3)
	if len(next) != 3 {
		t.Fatalf("expected 3 next times, got %d", len(next))
	}
	if next[0].Format("2006-01-02 15:04") != "2026-12-14 08:00" ||
		next[1].Format("2006-01-02 15:04") != "2026-12-21 08:00" {
		t.Fatalf("unexpected next times: %v", next)
	}

	// 4. Every Sunday 22:30: "0 30 22 ? * SUN"
	if !matchQuartzCron("0 30 22 ? * SUN", sun2230) {
		t.Fatal("expected Sun 22:30 to match '0 30 22 ? * SUN'")
	}
	if matchQuartzCron("0 30 22 ? * SUN", sat2230) || matchQuartzCron("0 30 22 ? * SUN", mon2230) || matchQuartzCron("0 30 22 ? * SUN", sun0800) {
		t.Fatal("expected Sat/Mon 22:30 and Sun 08:00 NOT to match '0 30 22 ? * SUN'")
	}

	// 5. Last day of month 22:30: "0 30 22 L * ?"
	lastDayMatches := []time.Time{
		time.Date(2026, 1, 31, 22, 30, 0, 0, loc),
		time.Date(2026, 2, 28, 22, 30, 0, 0, loc),
		time.Date(2028, 2, 29, 22, 30, 0, 0, loc), // leap year
		time.Date(2026, 4, 30, 22, 30, 0, 0, loc),
		time.Date(2026, 12, 31, 22, 30, 0, 0, loc),
	}
	for _, tm := range lastDayMatches {
		if !matchQuartzCron("0 30 22 L * ?", tm) {
			t.Fatalf("expected %s to match '0 30 22 L * ?'", tm.Format("2006-01-02 15:04"))
		}
	}
	lastDayRejects := []time.Time{
		time.Date(2028, 2, 28, 22, 30, 0, 0, loc),
		time.Date(2026, 4, 29, 22, 30, 0, 0, loc),
		time.Date(2026, 12, 30, 22, 30, 0, 0, loc),
	}
	for _, tm := range lastDayRejects {
		if matchQuartzCron("0 30 22 L * ?", tm) {
			t.Fatalf("expected %s NOT to match '0 30 22 L * ?'", tm.Format("2006-01-02 15:04"))
		}
	}

	// 6. L-1 at 09:00: "0 0 9 L-1 * ?"
	lMinus1Matches := []time.Time{
		time.Date(2026, 4, 29, 9, 0, 0, 0, loc),
		time.Date(2026, 2, 27, 9, 0, 0, 0, loc),
		time.Date(2028, 2, 28, 9, 0, 0, 0, loc),
	}
	for _, tm := range lMinus1Matches {
		if !matchQuartzCron("0 0 9 L-1 * ?", tm) {
			t.Fatalf("expected %s to match '0 0 9 L-1 * ?'", tm.Format("2006-01-02 15:04"))
		}
	}
	lMinus1Rejects := []time.Time{
		time.Date(2026, 4, 30, 9, 0, 0, 0, loc),
		time.Date(2026, 2, 28, 9, 0, 0, 0, loc),
		time.Date(2028, 2, 29, 9, 0, 0, 0, loc),
	}
	for _, tm := range lMinus1Rejects {
		if matchQuartzCron("0 0 9 L-1 * ?", tm) {
			t.Fatalf("expected %s NOT to match '0 0 9 L-1 * ?'", tm.Format("2006-01-02 15:04"))
		}
	}

	// 7. computeNextCronTimes for monthly L schedule
	monthlyStart := time.Date(2026, 12, 17, 15, 0, 0, 0, loc)
	monthlyNext := computeNextCronTimes("0 30 22 L * ?", monthlyStart, 5)
	wantMonthly := []string{
		"2026-12-31 22:30",
		"2027-01-31 22:30",
		"2027-02-28 22:30",
		"2027-03-31 22:30",
		"2027-04-30 22:30",
	}
	if len(monthlyNext) != len(wantMonthly) {
		t.Fatalf("expected %d monthly next times, got %d: %v", len(wantMonthly), len(monthlyNext), monthlyNext)
	}
	for i, w := range wantMonthly {
		if got := monthlyNext[i].Format("2006-01-02 15:04"); got != w {
			t.Fatalf("monthlyNext[%d]: got %s, want %s", i, got, w)
		}
	}

	// 8. Leap-year computeNextCronTimes for monthly L schedule
	leapStart := time.Date(2028, 1, 31, 23, 0, 0, 0, loc)
	leapNext := computeNextCronTimes("0 30 22 L * ?", leapStart, 2)
	wantLeap := []string{
		"2028-02-29 22:30",
		"2028-03-31 22:30",
	}
	if len(leapNext) != len(wantLeap) {
		t.Fatalf("expected %d leap next times, got %d: %v", len(wantLeap), len(leapNext), leapNext)
	}
	for i, w := range wantLeap {
		if got := leapNext[i].Format("2006-01-02 15:04"); got != w {
			t.Fatalf("leapNext[%d]: got %s, want %s", i, got, w)
		}
	}
}

func TestSalesReportSummaryAndMissingCards(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	expected := map[string]string{
		"u1": "张三",
		"u2": "李四",
		"u3": "王五",
	}
	tasks := []feishu.ReportTask{
		{
			TaskID:       "t1",
			FromUserID:   "u1",
			FromUserName: "张三",
			CommitTime:   time.Date(2026, 12, 12, 19, 30, 0, 0, loc).Unix(),
			Contents: []feishu.ReportTaskContent{
				{FieldName: "今日拜访客户", FieldValue: "拜访A客户确认5万个PET瓶打样需求"},
			},
		},
	}

	missing := computeMissingReportUsers(expected, tasks)
	if len(missing) != 2 || missing[0] != "李四" || missing[1] != "王五" {
		t.Fatalf("unexpected missing users: %v", missing)
	}

	sumCard, err := buildSalesReportSummaryCardJSON("销售部工作日报", "2026-12-12", len(expected), tasks, missing, loc)
	if err != nil {
		t.Fatalf("build summary card failed: %v", err)
	}
	var obj map[string]interface{}
	if err := json.Unmarshal([]byte(sumCard), &obj); err != nil {
		t.Fatalf("invalid summary card JSON: %v", err)
	}
	if !strings.Contains(sumCard, "张三") || !strings.Contains(sumCard, "李四、王五") {
		t.Fatalf("summary card missing expected content: %s", sumCard)
	}

	missCard, err := buildSalesReportMissingCardJSON("销售部工作日报", "2026-12-11", 3, 1, missing)
	if err != nil {
		t.Fatalf("build missing card failed: %v", err)
	}
	if !strings.Contains(missCard, "昨日未提交汇报人员名单") || !strings.Contains(missCard, "王五") {
		t.Fatalf("missing card missing expected content: %s", missCard)
	}
}

func TestInfraJobManualTriggerContextPropagation(t *testing.T) {
	infra := NewInfraHandler(nil, nil)
	var observed []bool
	infra.RegisterJobHandler("manualFlagProbeJob", func(ctx context.Context, tenantID int64, param string) (string, error) {
		observed = append(observed, IsInfraJobManualTrigger(ctx))
		return "ok", nil
	})

	infra.executeInfraJob(context.Background(), 9991, "manualFlagProbeJob", "{}")
	infra.executeInfraJob(WithInfraJobManualTrigger(context.Background()), 9992, "manualFlagProbeJob", "{}")

	if len(observed) != 2 || observed[0] || !observed[1] {
		t.Fatalf("expected [false, true], got %v", observed)
	}
	if IsInfraJobManualTrigger(nil) {
		t.Fatal("expected nil context not to be marked manual")
	}
}

func TestWeeklyRankDedupSkipMessageAndForceBypass(t *testing.T) {
	loc := db.ShanghaiLoc()
	fromDate, _ := getLastWeekDateRange(time.Now().In(loc))
	dedupKey := "attendance:feishu:weekly_rank:1:" + fromDate

	cache := db.NewHotCache(nil)
	cache.SetMemory(dedupKey, "1", time.Hour)

	h := &AttendanceUIHandler{}
	cfg := weeklyRankConfig{
		TenantID:       1,
		Enabled:        true,
		RoleID:         "role-1",
		OperatorUserID: "op-1",
		ChatID:         "oc_test",
	}

	msg, err := h.runWeeklyRankingPushWithConfig(context.Background(), cache, 1, cfg, false)
	if err != nil {
		t.Fatalf("expected skip without error when force=false, got err: %v", err)
	}
	if !strings.Contains(msg, "命中 7 天防重锁") || !strings.Contains(msg, fromDate) {
		t.Fatalf("expected descriptive skip message, got %q", msg)
	}

	// force=true must bypass the dedup lock and proceed to loadFeishuAppCredentials (which fails cleanly on nil store).
	msgForce, errForce := h.runWeeklyRankingPushWithConfig(context.Background(), cache, 1, cfg, true)
	if errForce == nil {
		t.Fatalf("expected force=true to bypass dedup and reach credential check, got msg=%q", msgForce)
	}
}
