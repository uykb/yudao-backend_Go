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
	if summary.ActualWorkHours != 11.0 {
		t.Fatalf("expected 11.0 hours, got %f", summary.ActualWorkHours)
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
	if summary.ActualWorkHours != 11.5 {
		t.Fatalf("expected 11.5 hours, got %f", summary.ActualWorkHours)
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

func TestCalculator_DayShift_MiddayEarlyOut(t *testing.T) {
	calc := NewCalculator(DefaultDayShiftRule, DefaultNightShiftRule)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	targetDate := time.Date(2026, 11, 28, 0, 0, 0, 0, loc)
	emp := Employee{ID: 1, TenantID: 1, EmployeeNo: "a10046", Name: "徐灼君", FactoryName: "鳌头厂区"}

	punches := []RawPunch{
		{PunchTime: time.Date(2026, 11, 28, 7, 50, 27, 0, loc), DeviceSN: "GT7038151-1"},
		{PunchTime: time.Date(2026, 11, 28, 12, 8, 37, 0, loc), DeviceSN: "GT7038151-1"},
		{PunchTime: time.Date(2026, 11, 28, 12, 10, 20, 0, loc), DeviceSN: "GT7038151-1"},
	}

	got := calc.CalculateEmployeeDay(emp, targetDate, punches, nil)
	if got.Status != StatusEarly {
		t.Fatalf("expected StatusEarly (2), got %d", got.Status)
	}
	if got.ClockInTime == nil || got.ClockInTime.Format("15:04:05") != "07:50:27" {
		t.Fatalf("expected clockIn 07:50:27, got %v", got.ClockInTime)
	}
	if got.ClockOutTime == nil || got.ClockOutTime.Format("15:04:05") != "12:10:20" {
		t.Fatalf("expected clockOut 12:10:20, got %v", got.ClockOutTime)
	}
	if got.ActualWorkHours != 4.0 {
		t.Fatalf("expected 4.0 hours, got %.1f", got.ActualWorkHours)
	}
}

func TestCalculator_NightShift_MissingClockInNoCascade(t *testing.T) {
	calc := NewCalculator(DefaultDayShiftRule, DefaultNightShiftRule)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	emp := Employee{ID: 5, TenantID: 1, EmployeeNo: "xA104", Name: "张赵华", FactoryName: "新和厂区"}

	punches := []RawPunch{
		{PunchTime: time.Date(2026, 11, 10, 19, 53, 16, 0, loc)},
		{PunchTime: time.Date(2026, 11, 11, 8, 0, 59, 0, loc)},
		// 11-11 缺上班卡，次日 01:05:09 & 08:02:43 下班
		{PunchTime: time.Date(2026, 11, 12, 1, 5, 9, 0, loc)},
		{PunchTime: time.Date(2026, 11, 12, 8, 2, 43, 0, loc)},
		// 11-12 正常晚班
		{PunchTime: time.Date(2026, 11, 12, 19, 57, 45, 0, loc)},
		{PunchTime: time.Date(2026, 11, 13, 8, 0, 27, 0, loc)},
		// 11-13 正常晚班
		{PunchTime: time.Date(2026, 11, 13, 19, 54, 10, 0, loc)},
		{PunchTime: time.Date(2026, 11, 14, 8, 0, 18, 0, loc)},
	}

	s10 := calc.CalculateEmployeeDay(emp, time.Date(2026, 11, 10, 0, 0, 0, 0, loc), punches, nil)
	s11 := calc.CalculateEmployeeDay(emp, time.Date(2026, 11, 11, 0, 0, 0, 0, loc), punches, &s10)
	s12 := calc.CalculateEmployeeDay(emp, time.Date(2026, 11, 12, 0, 0, 0, 0, loc), punches, &s11)
	s13 := calc.CalculateEmployeeDay(emp, time.Date(2026, 11, 13, 0, 0, 0, 0, loc), punches, &s12)

	if s11.ShiftCode != string(ShiftNight) || s11.Status != StatusMissingIn || s11.ClockOutTime == nil || s11.ClockOutTime.Format("15:04:05") != "08:02:43" {
		t.Fatalf("11-11 expected NIGHT_SHIFT StatusMissingIn out=08:02:43, got shift=%s status=%d out=%v", s11.ShiftCode, s11.Status, s11.ClockOutTime)
	}
	if s12.ShiftCode != string(ShiftNight) || s12.Status != StatusNormal || s12.ActualWorkHours != 11.5 {
		t.Fatalf("11-12 expected NIGHT_SHIFT StatusNormal 11.5h, got shift=%s status=%d hrs=%.1f", s12.ShiftCode, s12.Status, s12.ActualWorkHours)
	}
	if s13.ShiftCode != string(ShiftNight) || s13.Status != StatusNormal || s13.ActualWorkHours != 11.5 {
		t.Fatalf("11-13 expected NIGHT_SHIFT StatusNormal 11.5h, got shift=%s status=%d hrs=%.1f", s13.ShiftCode, s13.Status, s13.ActualWorkHours)
	}
}

func TestCalculator_HalfHourCeilingAndMealDeductions(t *testing.T) {
	calc := NewCalculator(DefaultDayShiftRule, DefaultNightShiftRule)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	emp := Employee{ID: 1, TenantID: 1, EmployeeNo: "10035", Name: "测试员", FactoryName: "新和厂区"}

	makeTime := func(day int, clock string) time.Time {
		t, _ := time.ParseInLocation("2006-01-02 15:04:05", "2026-11-"+string(rune('0'+day/10))+string(rune('0'+day%10))+" "+clock, loc)
		return t
	}

	cases := []struct {
		name      string
		inDay     int
		inClock   string
		outDay    int
		outClock  string
		wantShift ShiftCode
		wantHours float64
		wantLate  int
		wantEarly int
		wantStat  int
	}{
		// 白班满勤：08:00-20:00 扣除两次就餐共1h -> 11.0h
		{"DayFull", 2, "07:49:19", 2, "20:00:08", ShiftDay, 11.0, 0, 0, StatusNormal},
		// 白班早退1秒/8秒 -> 计早退1分钟 -> 扣0.5h -> 10.5h
		{"DayEarly8s", 2, "07:36:18", 2, "19:59:52", ShiftDay, 10.5, 0, 1, StatusEarly},
		// 白班早退30分钟内 (29m42s -> 30m) -> 扣0.5h -> 10.5h
		{"DayEarly30m", 2, "07:11:52", 2, "19:30:18", ShiftDay, 10.5, 0, 30, StatusEarly},
		// 白班早退31分钟 -> 扣1.0h -> 10.0h
		{"DayEarly31m", 2, "07:14:04", 2, "19:29:51", ShiftDay, 10.0, 0, 31, StatusEarly},
		// 白班迟到50分钟 -> 扣1.0h -> 10.0h
		{"DayLate50m", 2, "08:49:30", 2, "20:06:20", ShiftDay, 10.0, 50, 0, StatusLate},
		// 白班迟到6分(0.5h)+早退79分(1.5h) -> 9.0h
		{"DayLate6Early79", 2, "08:05:22", 2, "18:41:56", ShiftDay, 9.0, 6, 79, StatusLateAndEarly},
		// 白班迟到53分(1.0h)+早退63分(1.5h) -> 8.5h
		{"DayLate53Early63", 2, "08:52:32", 2, "18:57:24", ShiftDay, 8.5, 53, 63, StatusLateAndEarly},
		// 白班早退至18:21:12(取整18:00)，仅含午休12:00-12:30 -> 10h - 0.5h = 9.5h
		{"DayOut1821", 2, "07:44:20", 2, "18:21:12", ShiftDay, 9.5, 0, 99, StatusEarly},
		// 白班早退至16:04:14(取整16:00)，仅含午休12:00-12:30 -> 8h - 0.5h = 7.5h
		{"DayOut1604", 2, "06:56:36", 2, "16:04:14", ShiftDay, 7.5, 0, 236, StatusEarly},
		// 晚班满勤：20:00-08:00 扣除00:00-00:30共0.5h -> 11.5h
		{"NightFull", 3, "19:45:00", 4, "08:01:00", ShiftNight, 11.5, 0, 0, StatusNormal},
		// 晚班早退5秒 -> 计早退1分钟 -> 扣0.5h -> 11.0h
		{"NightEarly5s", 3, "19:45:49", 4, "07:59:55", ShiftNight, 11.0, 0, 1, StatusEarly},
		// 晚班 20:00:21 未满1分钟不算迟到，早退 07:50:32 (10m) -> 11.0h
		{"NightGraceInEarly10m", 3, "20:00:21", 4, "07:50:32", ShiftNight, 11.0, 0, 10, StatusEarly},
		// 晚班迟到17分钟 -> 扣0.5h -> 11.0h
		{"NightLate17m", 3, "20:16:25", 4, "08:01:05", ShiftNight, 11.0, 17, 0, StatusLate},
		// 晚班迟到64分钟 -> 扣1.5h -> 10.0h
		{"NightLate64m", 3, "21:03:53", 4, "08:00:05", ShiftNight, 10.0, 64, 0, StatusLate},
		// 晚班早退至03:26:02(取整03:00)，含00:00-00:30 -> 7h - 0.5h = 6.5h
		{"NightOut0326", 3, "19:42:21", 4, "03:26:02", ShiftNight, 6.5, 0, 274, StatusEarly},
		// 晚班早退至00:40:07(取整00:30)，含00:00-00:30 -> 4.5h - 0.5h = 4.0h
		{"NightOut0040", 3, "19:46:14", 4, "00:40:07", ShiftNight, 4.0, 0, 440, StatusEarly},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			targetDate := time.Date(2026, 11, tc.inDay, 0, 0, 0, 0, loc)
			punches := []RawPunch{
				{PunchTime: makeTime(tc.inDay, tc.inClock), DeviceSN: "DEV1"},
				{PunchTime: makeTime(tc.outDay, tc.outClock), DeviceSN: "DEV1"},
			}
			got := calc.CalculateEmployeeDay(emp, targetDate, punches, nil)
			if got.ShiftCode != string(tc.wantShift) {
				t.Errorf("shift got %s, want %s", got.ShiftCode, tc.wantShift)
			}
			if got.ActualWorkHours != tc.wantHours {
				t.Errorf("hours got %.1f, want %.1f (late=%d, early=%d)", got.ActualWorkHours, tc.wantHours, got.LateMinutes, got.EarlyMinutes)
			}
			if got.LateMinutes != tc.wantLate || got.EarlyMinutes != tc.wantEarly {
				t.Errorf("late/early got %d/%d, want %d/%d", got.LateMinutes, got.EarlyMinutes, tc.wantLate, tc.wantEarly)
			}
			if got.Status != tc.wantStat {
				t.Errorf("status got %d, want %d", got.Status, tc.wantStat)
			}
		})
	}
}

func TestCalculator_CrossMonthAndCrossYearNightShiftAndDebounce(t *testing.T) {
	calc := NewCalculator(DefaultDayShiftRule, DefaultNightShiftRule)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	emp := Employee{ID: 7, TenantID: 1, EmployeeNo: "10099", Name: "跨月测试员", FactoryName: "新和厂区"}

	// 1. Cross-month (2026-03-31 -> 2026-04-01) normal night shift + MissingIn recovery
	punchesMonth := []RawPunch{
		{PunchTime: time.Date(2026, 3, 30, 19, 55, 0, 0, loc)},
		{PunchTime: time.Date(2026, 3, 31, 8, 1, 0, 0, loc)},
		// 2026-03-31 missed 20:00 clock-in, only midnight/morning punches on 2026-04-01
		{PunchTime: time.Date(2026, 4, 1, 1, 5, 0, 0, loc)},
		{PunchTime: time.Date(2026, 4, 1, 8, 2, 0, 0, loc)},
	}
	sMar30 := calc.CalculateEmployeeDay(emp, time.Date(2026, 3, 30, 0, 0, 0, 0, loc), punchesMonth, nil)
	if sMar30.Status != StatusNormal || sMar30.ShiftCode != string(ShiftNight) || sMar30.ActualWorkHours != 11.5 {
		t.Fatalf("2026-03-30 cross-month night shift got shift=%s status=%d hrs=%.1f", sMar30.ShiftCode, sMar30.Status, sMar30.ActualWorkHours)
	}
	sMar31 := calc.CalculateEmployeeDay(emp, time.Date(2026, 3, 31, 0, 0, 0, 0, loc), punchesMonth, &sMar30)
	if sMar31.ShiftCode != string(ShiftNight) || sMar31.Status != StatusMissingIn || sMar31.ClockOutTime == nil || sMar31.ClockOutTime.Format("2006-01-02 15:04") != "2026-04-01 08:02" {
		t.Fatalf("2026-03-31 cross-month MissingIn got shift=%s status=%d out=%v", sMar31.ShiftCode, sMar31.Status, sMar31.ClockOutTime)
	}

	// 2. Cross-year (2026-12-31 -> 2027-01-01) night shift + MissingIn recovery
	punchesYear := []RawPunch{
		{PunchTime: time.Date(2026, 12, 30, 19, 50, 0, 0, loc)},
		{PunchTime: time.Date(2026, 12, 31, 8, 0, 0, 0, loc)},
		{PunchTime: time.Date(2026, 12, 31, 19, 58, 0, 0, loc)},
		{PunchTime: time.Date(2027, 1, 1, 8, 3, 0, 0, loc)},
	}
	sDec30 := calc.CalculateEmployeeDay(emp, time.Date(2026, 12, 30, 0, 0, 0, 0, loc), punchesYear, nil)
	sDec31 := calc.CalculateEmployeeDay(emp, time.Date(2026, 12, 31, 0, 0, 0, 0, loc), punchesYear, &sDec30)
	if sDec31.ShiftCode != string(ShiftNight) || sDec31.Status != StatusNormal || sDec31.ActualWorkHours != 11.5 {
		t.Fatalf("2026-12-31 cross-year night shift got shift=%s status=%d hrs=%.1f", sDec31.ShiftCode, sDec31.Status, sDec31.ActualWorkHours)
	}

	// 3. 30-minute debounce on night-shift early leave (duplicate punch within 10m of 20:00 clock-in stays MissingOut, not early leave)
	punchesDebounce := []RawPunch{
		{PunchTime: time.Date(2026, 4, 2, 19, 56, 0, 0, loc)},
		{PunchTime: time.Date(2026, 4, 2, 20, 8, 0, 0, loc)},
	}
	sDeb := calc.CalculateEmployeeDay(emp, time.Date(2026, 4, 2, 0, 0, 0, 0, loc), punchesDebounce, nil)
	if sDeb.ShiftCode != string(ShiftNight) || sDeb.Status != StatusMissingOut {
		t.Fatalf("expected NIGHT_SHIFT StatusMissingOut due to 30m debounce, got shift=%s status=%d", sDeb.ShiftCode, sDeb.Status)
	}
}
