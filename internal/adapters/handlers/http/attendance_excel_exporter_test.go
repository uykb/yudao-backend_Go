package http

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"

	"yw-attendance-engine/internal/domain/attendance"
)

func TestExcelExportStructure(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	startDate := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	endDate := time.Date(2026, 11, 28, 0, 0, 0, 0, loc)

	var dateList []time.Time
	for d := startDate; !d.After(endDate); d = d.AddDate(0, 0, 1) {
		dateList = append(dateList, d)
	}

	entryDate := time.Date(2026, 11, 2, 0, 0, 0, 0, loc)
	emps := []*ExportEmployee{
		{
			EmployeeNo:  "10",
			Name:        "叶进有",
			FactoryName: "鳌头厂区",
			DeptName:    "广州耀威塑胶有限公司/排班打卡",
			Status:      0,
			EntryDate:   &entryDate,
		},
		{
			EmployeeNo:  "10001",
			Name:        "肖国泰",
			FactoryName: "鳌头厂区",
			DeptName:    "排班打卡",
			Status:      0,
			EntryDate:   nil,
		},
	}

	summaryMap := make(map[string]*ExportDailySummary)
	// Add some sample summaries
	summaryMap["10_鳌头厂区_2026-11-02"] = &ExportDailySummary{
		EmployeeNo:      "10",
		AttendanceDate:  "2026-11-02",
		ShiftCode:       "NIGHT_SHIFT",
		ActualWorkHours: 11.0,
		Status:          1,
	}
	summaryMap["10_鳌头厂区_2026-11-03"] = &ExportDailySummary{
		EmployeeNo:      "10",
		AttendanceDate:  "2026-11-03",
		ShiftCode:       "DAY_SHIFT",
		ActualWorkHours: 0,
		Status:          5, // 缺下班卡
	}
	summaryMap["10_鳌头厂区_2026-11-05"] = &ExportDailySummary{
		EmployeeNo:      "10",
		AttendanceDate:  "2026-11-05",
		ShiftCode:       "DAY_SHIFT",
		ActualWorkHours: 8.0,
		Status:          0, // 正常 白
	}

	f := excelize.NewFile()
	defer f.Close()

	styles, err := initExcelStyles(f)
	require.NoError(t, err)

	sheet1 := "11月考勤"
	f.SetSheetName("Sheet1", sheet1)

	nextRow := renderEmployeeSection(
		f, sheet1, styles, 1,
		"在职人员", startDate, endDate, dateList, emps, summaryMap,
		nil, attendance.DefaultDayShiftRule, attendance.DefaultNightShiftRule, loc,
		false, "鳌头厂区",
	)
	assert.Greater(t, nextRow, 10)

	// 验证未输入请假的无打卡日显示“旷”，未入职日显示空，右侧汇总公式保持不变
	absentVal, err := f.GetCellValue(sheet1, "I5") // 2026-11-04 (第4天 -> 列6+3=9=I)
	require.NoError(t, err)
	assert.Equal(t, "旷", absentVal)
	preEntryVal, err := f.GetCellValue(sheet1, "F5") // 2026-11-01 入职前
	require.NoError(t, err)
	assert.Equal(t, "", preEntryVal)
	workDaysFormula, err := f.GetCellFormula(sheet1, "AH5") // 第6+28=34=AH 列：上班天数公式
	require.NoError(t, err)
	assert.Equal(t, "AI5+AJ5+AK5+AL5", workDaysFormula)
	wDayFormula, err := f.GetCellFormula(sheet1, "AI5")
	require.NoError(t, err)
	assert.Equal(t, `COUNTIF(F5:AG5,"白*")`, wDayFormula)

	// Sheet 2
	sheet2 := "出勤逐日流水明细"
	f.NewSheet(sheet2)

	summaryList := []*ExportDailySummary{
		{
			ID:               1,
			AttendanceDate:   "2026-11-02",
			EmployeeNo:       "10",
			EmployeeName:     "叶进有",
			FactoryName:      "鳌头厂区",
			DeptName:         "排班打卡",
			ShiftCode:        "NIGHT_SHIFT",
			ActualWorkHours:  11.0,
			Status:           1,
			LateMinutes:      15,
			EarlyMinutes:     0,
			ClockInTime:      sql.NullTime{Time: time.Date(2026, 11, 2, 19, 45, 0, 0, loc), Valid: true},
			ClockOutTime:     sql.NullTime{Time: time.Date(2026, 11, 3, 8, 0, 0, 0, loc), Valid: true},
			ClockInDevice:    "西大门人脸机",
			ClockOutDevice:   "西大门人脸机",
			IsManualModified: false,
		},
	}
	rawPunchMap := map[string][]ExportRawPunch{
		"10": {
			{
				EmployeeNo:  "10",
				FactoryName: "鳌头厂区",
				PunchTime:   time.Date(2026, 11, 2, 19, 45, 0, 0, loc),
			},
			{
				EmployeeNo:  "10",
				FactoryName: "鳌头厂区",
				PunchTime:   time.Date(2026, 11, 3, 8, 0, 0, 0, loc),
			},
		},
	}
	empNameMap := map[string]string{
		"10_鳌头厂区": "叶进有",
		"10":     "叶进有",
	}

	buildDetailSheet(f, sheet2, styles, summaryList, rawPunchMap, empNameMap, loc)

	outPath := filepath.Join("..", "..", "..", "..", "test_generated_export.xlsx")
	err = f.SaveAs(outPath)
	require.NoError(t, err)

	// 验证明细表的上班/下班打卡时间仅保留时间 (HH:mm:ss)，不含年月日
	inVal, err := f.GetCellValue(sheet2, "L2")
	require.NoError(t, err)
	assert.Equal(t, "19:45:00", inVal)

	outVal, err := f.GetCellValue(sheet2, "M2")
	require.NoError(t, err)
	assert.Equal(t, "08:00:00", outVal)

	// 验证同一天全天打卡记录在 Asia/Shanghai 时区下不丢失晚间打卡
	allVal, err := f.GetCellValue(sheet2, "N2")
	require.NoError(t, err)
	assert.Equal(t, "19:45:00 / 08:00:00", allVal)
}

func TestExcelCellLeaveAndAbsenceLabels(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	dayRule := attendance.DefaultDayShiftRule
	nightRule := attendance.DefaultNightShiftRule
	entryDate := time.Date(2026, 12, 2, 0, 0, 0, 0, loc)
	emp := &ExportEmployee{
		EmployeeNo:  "a1001",
		Name:        "测试员工",
		FactoryName: "新和厂区",
		Status:      0,
		EntryDate:   &entryDate,
	}

	makeDate := func(day int) time.Time {
		return time.Date(2026, 12, day, 0, 0, 0, 0, loc)
	}
	makeTS := func(day, hour, min int) time.Time {
		return time.Date(2026, 12, day, hour, min, 0, 0, loc)
	}

	// 1. 未入职 -> ""
	assert.Equal(t, "", calculateCellShiftText(emp, makeDate(1), nil, false, nil, dayRule, nightRule, loc))

	// 2. 无打卡且无请假记录 -> "旷"
	assert.Equal(t, "旷", calculateCellShiftText(emp, makeDate(3), nil, false, nil, dayRule, nightRule, loc))
	assert.Equal(t, "旷", calculateCellShiftText(emp, makeDate(3), &ExportDailySummary{Status: 6}, false, nil, dayRule, nightRule, loc))
	assert.Equal(t, "旷", calculateCellShiftText(emp, makeDate(3), &ExportDailySummary{Status: 8}, false, nil, dayRule, nightRule, loc))

	// 3. 人工修改为 Status==7 且无请假记录 -> "假"
	assert.Equal(t, "假", calculateCellShiftText(emp, makeDate(3), &ExportDailySummary{Status: 7}, false, nil, dayRule, nightRule, loc))

	// 4. 全天白班请假（08:00-20:00 及跨多天请假）-> "假"
	fullDayLeaves := []attendance.LeaveRecord{
		{EmployeeNo: "a1001", FactoryName: "新和厂区", StartTime: makeTS(4, 8, 0), EndTime: makeTS(4, 20, 0)},
	}
	assert.Equal(t, "假", calculateCellShiftText(emp, makeDate(4), &ExportDailySummary{Status: 7, ShiftCode: "DAY_SHIFT"}, false, fullDayLeaves, dayRule, nightRule, loc))

	multiDayLeaves := []attendance.LeaveRecord{
		{EmployeeNo: "a1001", FactoryName: "新和厂区", StartTime: makeTS(5, 8, 0), EndTime: makeTS(6, 20, 0)},
	}
	assert.Equal(t, "假", calculateCellShiftText(emp, makeDate(5), nil, false, multiDayLeaves, dayRule, nightRule, loc))
	assert.Equal(t, "假", calculateCellShiftText(emp, makeDate(6), nil, false, multiDayLeaves, dayRule, nightRule, loc))

	// 5. 白班时段请假 08:30-11:00（请假 2.5H，无就餐重叠，剩余 11 - 2.5 = 8.5H）-> "假8.5H"
	// 无论当日是部分打卡(Status=1/2)还是无打卡(nil/Status=7)，均显示"假8.5H"
	morningLeaves := []attendance.LeaveRecord{
		{EmployeeNo: "a1001", FactoryName: "新和厂区", StartTime: makeTS(7, 8, 30), EndTime: makeTS(7, 11, 0)},
	}
	assert.Equal(t, "假8.5H", calculateCellShiftText(emp, makeDate(7), nil, false, morningLeaves, dayRule, nightRule, loc))
	assert.Equal(t, "假8.5H", calculateCellShiftText(emp, makeDate(7), &ExportDailySummary{
		Status: 1, ShiftCode: "DAY_SHIFT", ActualWorkHours: 8.5,
		ClockInTime:  sql.NullTime{Time: makeTS(7, 11, 0), Valid: true},
		ClockOutTime: sql.NullTime{Time: makeTS(7, 20, 0), Valid: true},
	}, false, morningLeaves, dayRule, nightRule, loc))

	// 6. 白班时段请假 08:00-13:00（剔除 12:00-12:30 午餐 0.5H，请假 4.5H，剩余 11 - 4.5 = 6.5H）-> "假6.5H"
	lunchOverlapLeaves := []attendance.LeaveRecord{
		{EmployeeNo: "a1001", FactoryName: "新和厂区", StartTime: makeTS(8, 8, 0), EndTime: makeTS(8, 13, 0)},
	}
	assert.Equal(t, "假6.5H", calculateCellShiftText(emp, makeDate(8), nil, false, lunchOverlapLeaves, dayRule, nightRule, loc))

	// 7. 白班时段请假 11:00-19:00（剔除 12:00-12:30 与 18:00-18:30 共 1H，请假 7H，剩余 11 - 7 = 4H）-> "假4H"
	twoMealsLeaves := []attendance.LeaveRecord{
		{EmployeeNo: "a1001", FactoryName: "新和厂区", StartTime: makeTS(9, 11, 0), EndTime: makeTS(9, 19, 0)},
	}
	assert.Equal(t, "假4H", calculateCellShiftText(emp, makeDate(9), nil, false, twoMealsLeaves, dayRule, nightRule, loc))

	// 8. 晚班时段请假 20:00-次日02:00（剔除 00:00-00:30 夜宵 0.5H，请假 5.5H，剩余 11.5 - 5.5 = 6H）-> "假6H"
	// 且测试即使 Status=7 的 summary 带默认 DAY_SHIFT，只要未打卡也能匹配到晚班窗口
	nightPartLeaves := []attendance.LeaveRecord{
		{EmployeeNo: "a1001", FactoryName: "新和厂区", StartTime: makeTS(10, 20, 0), EndTime: makeTS(11, 2, 0)},
	}
	assert.Equal(t, "假6H", calculateCellShiftText(emp, makeDate(10), &ExportDailySummary{Status: 7, ShiftCode: "DAY_SHIFT"}, false, nightPartLeaves, dayRule, nightRule, loc))

	// 9. 晚班全天请假 20:00-次日08:00 -> "假"
	nightFullLeaves := []attendance.LeaveRecord{
		{EmployeeNo: "a1001", FactoryName: "新和厂区", StartTime: makeTS(12, 20, 0), EndTime: makeTS(13, 8, 0)},
	}
	assert.Equal(t, "假", calculateCellShiftText(emp, makeDate(12), &ExportDailySummary{Status: 7, ShiftCode: "NIGHT_SHIFT"}, false, nightFullLeaves, dayRule, nightRule, loc))

	// 10. 同一天多条重叠请假合并去重（08:30-10:30 与 09:30-11:00 合并为 08:30-11:00，请假 2.5H -> 假8.5H）
	dupLeaves := []attendance.LeaveRecord{
		{EmployeeNo: "a1001", FactoryName: "新和厂区", StartTime: makeTS(14, 8, 30), EndTime: makeTS(14, 10, 30)},
		{EmployeeNo: "a1001", FactoryName: "新和厂区", StartTime: makeTS(14, 9, 30), EndTime: makeTS(14, 11, 0)},
	}
	assert.Equal(t, "假8.5H", calculateCellShiftText(emp, makeDate(14), nil, false, dupLeaves, dayRule, nightRule, loc))
}
