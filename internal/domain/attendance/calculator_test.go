package attendance

import (
	"testing"
	"time"
)

func TestCalculator_DayShift_Normal(t *testing.T) {
	calc := NewCalculator(DefaultDayShiftRule, DefaultNightShiftRule)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	targetDate := time.Date(2026, 11, 2, 0, 0, 0, 0, loc)

	emp := Employee{
		ID:          52,
		TenantID:    1,
		EmployeeNo:  "52",
		Name:        "石和勇",
		FactoryName: "鳌头厂区",
	}

	punches := []RawPunch{
		{PunchTime: time.Date(2026, 11, 2, 7, 59, 0, 0, loc), DeviceSN: "GT7038151-1"},
		{PunchTime: time.Date(2026, 11, 2, 12, 30, 0, 0, loc), DeviceSN: "GT7038176-1"},
		{PunchTime: time.Date(2026, 11, 2, 20, 11, 0, 0, loc), DeviceSN: "GT7038176-1"},
	}

	summary := calc.CalculateEmployeeDay(emp, targetDate, punches, nil)

	if summary.ShiftCode != string(ShiftDay) {
		t.Fatalf("expected DAY_SHIFT, got %s", summary.ShiftCode)
	}
	if summary.Status != StatusNormal {
		t.Fatalf("expected StatusNormal (0), got %d", summary.Status)
	}
	if summary.ActualWorkHours != 12.0 {
		t.Fatalf("expected 12.0 hours, got %f", summary.ActualWorkHours)
	}
	if summary.ClockInDevice != "GT7038151-1" {
		t.Fatalf("expected clock in device GT7038151-1, got %s", summary.ClockInDevice)
	}
	if summary.ClockOutDevice != "GT7038176-1" {
		t.Fatalf("expected clock out device GT7038176-1, got %s", summary.ClockOutDevice)
	}
}

func TestCalculator_NightShift_CrossDay(t *testing.T) {
	calc := NewCalculator(DefaultDayShiftRule, DefaultNightShiftRule)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	targetDate := time.Date(2026, 11, 23, 0, 0, 0, 0, loc)

	emp := Employee{
		ID:          52,
		TenantID:    1,
		EmployeeNo:  "52",
		Name:        "石和勇",
		FactoryName: "鳌头厂区",
	}

	// 19:48 进厂，次日 08:01 出厂
	punches := []RawPunch{
		{PunchTime: time.Date(2026, 11, 23, 19, 48, 38, 0, loc), DeviceSN: "GT7038176-1"},
		{PunchTime: time.Date(2026, 11, 23, 22, 28, 37, 0, loc), DeviceSN: "GT7038176-1"},
		{PunchTime: time.Date(2026, 11, 24, 0, 45, 15, 0, loc), DeviceSN: "GT7038176-1"},
		{PunchTime: time.Date(2026, 11, 24, 8, 1, 54, 0, loc), DeviceSN: "GT7038176-1"},
	}

	summary := calc.CalculateEmployeeDay(emp, targetDate, punches, nil)

	if summary.ShiftCode != string(ShiftNight) {
		t.Fatalf("expected NIGHT_SHIFT, got %s", summary.ShiftCode)
	}
	if summary.Status != StatusNormal {
		t.Fatalf("expected StatusNormal (0), got %d", summary.Status)
	}
	if summary.ActualWorkHours != 12.0 {
		t.Fatalf("expected 12.0 hours, got %f", summary.ActualWorkHours)
	}
	if summary.ClockInTime == nil || summary.ClockInTime.Format("15:04:05") != "19:48:38" {
		t.Fatalf("unexpected clock in: %v", summary.ClockInTime)
	}
	if summary.ClockOutTime == nil || summary.ClockOutTime.Format("15:04:05") != "08:01:54" {
		t.Fatalf("unexpected clock out: %v", summary.ClockOutTime)
	}
}

func TestCalculator_MissingClockOut(t *testing.T) {
	calc := NewCalculator(DefaultDayShiftRule, DefaultNightShiftRule)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	targetDate := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)

	emp := Employee{
		ID:          52,
		TenantID:    1,
		EmployeeNo:  "52",
		Name:        "石和勇",
		FactoryName: "鳌头厂区",
	}

	punches := []RawPunch{
		{PunchTime: time.Date(2026, 11, 1, 6, 12, 0, 0, loc), DeviceSN: "GT7038176-1"},
		{PunchTime: time.Date(2026, 11, 1, 6, 27, 0, 0, loc), DeviceSN: "GT7038176-1"},
	}

	summary := calc.CalculateEmployeeDay(emp, targetDate, punches, nil)

	if summary.Status != StatusMissingOut {
		t.Fatalf("expected StatusMissingOut (50), got %d", summary.Status)
	}
	if summary.ActualWorkHours != 0.0 {
		t.Fatalf("expected 0.0 hours for missing out card, got %f", summary.ActualWorkHours)
	}
}
