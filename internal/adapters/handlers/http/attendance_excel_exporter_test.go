package http

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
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
		"在职人员", startDate, endDate, dateList, emps, summaryMap, false, "鳌头厂区",
	)
	assert.Greater(t, nextRow, 10)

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
