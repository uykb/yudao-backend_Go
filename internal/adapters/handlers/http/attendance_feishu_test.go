package http

import (
	"strings"
	"testing"
	"time"

	"yw-attendance-engine/internal/domain/attendance"
)

func TestApprovalCodeMatches(t *testing.T) {
	if !approvalCodeMatches("CODE_A, CODE_B", "code_b") {
		t.Fatal("expected case-insensitive comma-separated match")
	}
	if approvalCodeMatches("CODE_A,CODE_B", "CODE_C") {
		t.Fatal("expected non-matching code to return false")
	}
}

func TestParseFeishuProxyForm(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	formJSON := `[
		{"id":"apply_type","name":"申请类型","value":"补卡"},
		{"id":"factory_name","name":"所属厂区","value":"新和厂区"},
		{"id":"employee_no","name":"员工工号","value":"10035"},
		{"id":"employee_name","name":"员工姓名","value":"张三"},
		{"id":"start_time","name":"补卡时间","value":"2026-12-12 08:00:00"},
		{"id":"reason","name":"申请事由","value":"人脸机识别失败领班代补"}
	]`

	parsed := parseFeishuProxyForm(formJSON, loc)
	if parsed.ApplyType != ProxyApplyMakeup {
		t.Fatalf("expected MAKEUP, got %s", parsed.ApplyType)
	}
	if parsed.FactoryName != "新和厂区" || parsed.EmployeeNo != "10035" || parsed.EmployeeName != "张三" {
		t.Fatalf("unexpected employee fields: %+v", parsed)
	}
	if parsed.StartTime.Format("2006-01-02 15:04:05") != "2026-12-12 08:00:00" {
		t.Fatalf("unexpected startTime: %v", parsed.StartTime)
	}
}

func TestBuildAnomalySummaryMarkdown(t *testing.T) {
	stats := anomalyStats{Total: 50, Normal: 47, Late: 1, Missing: 1, Absent: 1}
	items := []anomalyItem{
		{EmployeeNo: "x1001", EmployeeName: "李四", ShiftCode: string(attendance.ShiftDay), Status: attendance.StatusMissingOut},
		{EmployeeNo: "x1002", EmployeeName: "王五", ShiftCode: string(attendance.ShiftNight), Status: attendance.StatusLate, LateMinutes: 5},
	}
	title, md := buildAnomalySummaryMarkdown("新和厂区", "2026-12-11", stats, items)
	if !strings.Contains(title, "新和厂区") || !strings.Contains(title, "2026-12-11") {
		t.Fatalf("unexpected title: %s", title)
	}
	if !strings.Contains(md, "李四") || !strings.Contains(md, "缺下班卡") || !strings.Contains(md, "迟到 5 分钟") {
		t.Fatalf("missing expected details in markdown:\n%s", md)
	}
}
