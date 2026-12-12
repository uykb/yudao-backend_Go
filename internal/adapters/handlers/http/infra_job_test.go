package http

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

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

	// 2. Every day 21:00: "0 0 21 * * ?"
	daily21 := time.Date(2026, 12, 12, 21, 0, 0, 0, loc)
	if !matchQuartzCron("0 0 21 * * ?", daily21) {
		t.Fatal("expected 21:00 to match '0 0 21 * * ?'")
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
