package http

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"yw-attendance-engine/internal/adapters/feishu"
)

func TestGetLastWeekDateRange(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	// 2026-12-14 is Monday -> last week is 2026-12-07 .. 2026-12-13.
	mon := time.Date(2026, 12, 14, 8, 0, 0, 0, loc)
	from, to := getLastWeekDateRange(mon)
	if from != "20261207" || to != "20261213" {
		t.Fatalf("expected 20261207..20261213, got %s..%s", from, to)
	}

	// 2026-12-12 is Saturday -> last week is 2026-11-30 .. 2026-12-06.
	sat := time.Date(2026, 12, 12, 15, 0, 0, 0, loc)
	from, to = getLastWeekDateRange(sat)
	if from != "20261130" || to != "20261206" {
		t.Fatalf("expected 20261130..20261206, got %s..%s", from, to)
	}
}

func TestParseFeishuNormalPunchSeconds(t *testing.T) {
	if secs, ok := parseFeishuNormalPunchSeconds("正常(07:35)", 6, 8); !ok || secs != 7*3600+35*60 {
		t.Fatalf("expected 07:35 valid, got secs=%d ok=%v", secs, ok)
	}
	if _, ok := parseFeishuNormalPunchSeconds("正常(08:15)", 6, 8); ok {
		t.Fatal("expected 08:15 outside [6,8] to be ignored")
	}
	if _, ok := parseFeishuNormalPunchSeconds("迟到(08:05)", 6, 8); ok {
		t.Fatal("expected non-normal status to be ignored")
	}
}

func TestComputePersonalAndDeptRankingAndCard(t *testing.T) {
	userDatas := []feishu.AttendanceUserStatData{
		{
			Name: "张三",
			Datas: []feishu.AttendanceUserStatField{
				{Title: "部门", Value: "研发部"},
				{Title: "周一", Value: "正常(07:30)"},
				{Title: "周二", Value: "正常(07:40)"},
			},
		},
		{
			Name: "李四",
			Datas: []feishu.AttendanceUserStatField{
				{Title: "部门", Value: "生产部"},
				{Title: "周一", Value: "正常(07:10)"},
			},
		},
		{
			Name: "王五",
			Datas: []feishu.AttendanceUserStatField{
				{Title: "部门", Value: "研发部"},
				{Title: "周一", Value: "缺卡"},
			},
		},
	}

	personal, depts := computePersonalAndDeptRanking(userDatas, 6, 8)
	if len(personal) != 3 {
		t.Fatalf("expected 3 personal items, got %d", len(personal))
	}
	if personal[0].Name != "李四" || personal[0].AvgTime != "07:10" || personal[0].Rank != 1 {
		t.Fatalf("unexpected rank 1: %+v", personal[0])
	}
	if personal[1].Name != "张三" || personal[1].AvgTime != "07:35" || personal[1].Count != 2 {
		t.Fatalf("unexpected rank 2: %+v", personal[1])
	}
	if personal[2].Name != "王五" || personal[2].AvgTime != "无打卡" {
		t.Fatalf("unexpected rank 3: %+v", personal[2])
	}

	if len(depts) != 2 || depts[0].Department != "生产部" || depts[1].Department != "研发部" {
		t.Fatalf("unexpected dept ranking: %+v", depts)
	}

	cardJSON, err := buildWeeklyRankingCardJSON(personal, depts, "20261207", "20261213")
	if err != nil {
		t.Fatalf("build card failed: %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(cardJSON), &parsed); err != nil {
		t.Fatalf("invalid card JSON: %v", err)
	}
	if !strings.Contains(cardJSON, "🥇") || !strings.Contains(cardJSON, "2026-12-07 至 2026-12-13") {
		t.Fatalf("card missing medal or date range: %s", cardJSON)
	}
}
