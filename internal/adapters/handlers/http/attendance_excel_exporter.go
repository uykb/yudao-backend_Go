package http

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/domain/attendance"
)

// ExportEmployee 导出考勤专用的员工基础信息
type ExportEmployee struct {
	EmployeeNo  string
	Name        string
	FactoryName string
	DeptName    string
	Remark      string
	Status      int
	EntryDate   *time.Time
}

// ExportDailySummary 导出考勤专用的核算日报明细
type ExportDailySummary struct {
	ID               int64
	AttendanceDate   string
	EmployeeNo       string
	EmployeeName     string
	FactoryName      string
	DeptName         string
	ShiftCode        string
	ClockInTime      sql.NullTime
	ClockOutTime     sql.NullTime
	ClockInDevice    string
	ClockOutDevice   string
	ActualWorkHours  float64
	Status           int
	LateMinutes      int
	EarlyMinutes     int
	IsManualModified bool
	ModifyReason     string
	ModifyUser       string
	ModifyTime       sql.NullTime
}

// ExportRawPunch 导出考勤专用的流水打卡
type ExportRawPunch struct {
	EmployeeNo  string
	FactoryName string
	PunchTime   time.Time
}

// ExcelStyles 缓存样式 ID，避免重复创建超过 Excel 限制
type ExcelStyles struct {
	TitleStyle                int
	SubtitleStyle             int
	LegendRedStyle            int
	SectionTagStyle           int
	HeaderNormalStyle         int
	HeaderDayStyle            int
	HeaderWeekdayStyle        int
	HeaderWeekendStyle        int
	SummaryHeaderBlueStyle    int
	DataNormalStyle           int
	DataWeekendStyle          int
	DataWorkdaysStyle         int
	DataSummaryCountStyle     int
	FooterLabelStyle          int
	FooterFormulaNormalStyle  int
	FooterFormulaWeekendStyle int
	SignatureStyle            int
	DetailHeaderStyle         int
	DetailRowStyle            int
	DetailZebraStyle          int
}

// initExcelStyles 初始化考勤导出全套企业级样式
func initExcelStyles(f *excelize.File) (*ExcelStyles, error) {
	thinBorders := []excelize.Border{
		{Type: "left", Color: "000000", Style: 1},
		{Type: "top", Color: "000000", Style: 1},
		{Type: "bottom", Color: "000000", Style: 1},
		{Type: "right", Color: "000000", Style: 1},
	}

	// 1. 标题 (居中，宋体 18 粗体)
	titleStyle, err := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Family: "宋体", Size: 18, Bold: true, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 2. 副标题 (靠左，宋体 11 常规)
	subtitleStyle, err := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "left", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 3. 图例红字 (居中，宋体 11 粗体 红色)
	legendRedStyle, err := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: true, Color: "FF0000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 4. 区块分隔标签 (如离职人员，宋体 14 粗体)
	sectionTagStyle, err := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Family: "宋体", Size: 14, Bold: true, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "left", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 5. 表头普通单元格 (居中，宋体 11 粗体，细边框)
	headerNormalStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: true, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center", WrapText: true},
	})
	if err != nil {
		return nil, err
	}

	// 6. 表头日期天数字 (居中，宋体 12 粗体，细边框)
	headerDayStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Font:      &excelize.Font{Family: "宋体", Size: 12, Bold: true, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 7. 表头工作日星期 (居中，宋体 11 常规，细边框)
	headerWeekdayStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 8. 表头周末星期 (醒目黄底 #FFFF00，细边框)
	headerWeekendStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#FFFF00"}, Pattern: 1},
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 9. 汇总列蓝色表头 (柔和浅蓝 #99CCFF，宋体 10 粗体，细边框)
	summaryHeaderBlueStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#99CCFF"}, Pattern: 1},
		Font:      &excelize.Font{Family: "宋体", Size: 10, Bold: true, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 10. 数据行普通单元格 (居中，宋体 11 常规，细边框)
	dataNormalStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 11. 数据行周末单元格 (黄底 #FFFF00，宋体 11 常规，细边框)
	dataWeekendStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#FFFF00"}, Pattern: 1},
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 12. 上班天数数据列 (柔和浅蓝 #99CCFF，宋体 11 粗体，细边框)
	dataWorkdaysStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#99CCFF"}, Pattern: 1},
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: true, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 13. 汇总计数字段 (居中，宋体 10 粗体，细边框)
	dataSummaryCountStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Font:      &excelize.Font{Family: "宋体", Size: 10, Bold: true, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 14. 底部合计行标签 (居中，宋体 11 粗体，细边框)
	footerLabelStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: true, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 15. 底部公式普通工作日 (居中，宋体 11 常规，细边框)
	footerFormulaNormalStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 16. 底部公式周末 (黄底 #FFFF00，宋体 11 常规，细边框)
	footerFormulaWeekendStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#FFFF00"}, Pattern: 1},
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 17. 签名栏 (靠左，宋体 11 常规，无边框)
	signatureStyle, err := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "left", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 18. 明细表表头 (深蓝底 #3366FF，白字宋体 11 粗体，细边框)
	detailHeaderStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#3366FF"}, Pattern: 1},
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: true, Color: "FFFFFF"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 19. 明细表普通数据行 (居中，宋体 11 常规，细边框)
	detailRowStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	// 20. 明细表斑马线行 (灰底 #C0C0C0，宋体 11 常规，细边框)
	detailZebraStyle, err := f.NewStyle(&excelize.Style{
		Border:    thinBorders,
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#C0C0C0"}, Pattern: 1},
		Font:      &excelize.Font{Family: "宋体", Size: 11, Bold: false, Color: "000000"},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center"},
	})
	if err != nil {
		return nil, err
	}

	return &ExcelStyles{
		TitleStyle:                titleStyle,
		SubtitleStyle:             subtitleStyle,
		LegendRedStyle:            legendRedStyle,
		SectionTagStyle:           sectionTagStyle,
		HeaderNormalStyle:         headerNormalStyle,
		HeaderDayStyle:            headerDayStyle,
		HeaderWeekdayStyle:        headerWeekdayStyle,
		HeaderWeekendStyle:        headerWeekendStyle,
		SummaryHeaderBlueStyle:    summaryHeaderBlueStyle,
		DataNormalStyle:           dataNormalStyle,
		DataWeekendStyle:          dataWeekendStyle,
		DataWorkdaysStyle:         dataWorkdaysStyle,
		DataSummaryCountStyle:     dataSummaryCountStyle,
		FooterLabelStyle:          footerLabelStyle,
		FooterFormulaNormalStyle:  footerFormulaNormalStyle,
		FooterFormulaWeekendStyle: footerFormulaWeekendStyle,
		SignatureStyle:            signatureStyle,
		DetailHeaderStyle:         detailHeaderStyle,
		DetailRowStyle:            detailRowStyle,
		DetailZebraStyle:          detailZebraStyle,
	}, nil
}

// cleanDeptName 清洗部门路径为车间职位名称
func cleanDeptName(deptName string) string {
	if hikvision.IsPlaceholderHikDeptName(deptName) {
		return "车间员工"
	}
	clean := strings.ReplaceAll(deptName, "广州耀威塑胶有限公司/", "")
	clean = strings.ReplaceAll(clean, "广州耀威塑胶有限公司", "")
	clean = strings.ReplaceAll(clean, "耀威的互联/", "")
	clean = strings.ReplaceAll(clean, "耀威的互联", "")
	clean = strings.TrimSpace(clean)
	if clean == "" || hikvision.IsPlaceholderHikDeptName(clean) {
		return "车间员工"
	}
	return clean
}

// getChineseWeekday 获取星期汉字
func getChineseWeekday(weekday time.Weekday) string {
	switch weekday {
	case time.Monday:
		return "一"
	case time.Tuesday:
		return "二"
	case time.Wednesday:
		return "三"
	case time.Thursday:
		return "四"
	case time.Friday:
		return "五"
	case time.Saturday:
		return "六"
	case time.Sunday:
		return "日"
	default:
		return ""
	}
}

type leaveTimeInterval struct {
	start time.Time
	end   time.Time
}

func parseExporterClockOnDate(date time.Time, timeStr string, loc *time.Location) time.Time {
	t, err := time.ParseInLocation("15:04:05", timeStr, loc)
	if err != nil {
		t, _ = time.ParseInLocation("15:04", timeStr, loc)
	}
	y, m, d := date.In(loc).Date()
	return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), 0, loc)
}

func normalizeExporterFactoryName(factoryName string) string {
	if strings.Contains(factoryName, "鳌头") {
		return "鳌头厂区"
	}
	return "新和厂区"
}

func isSameExporterDay(a, b time.Time, loc *time.Location) bool {
	ay, am, ad := a.In(loc).Date()
	by, bm, bd := b.In(loc).Date()
	return ay == by && am == bm && ad == bd
}

// resolveExporterShiftRules 加载当前租户班次规则（失败或未配置时回退默认白/夜班规则）
func resolveExporterShiftRules(ctx context.Context, store *db.Store, tenantID int64) (attendance.ShiftRule, attendance.ShiftRule) {
	dayRule := attendance.DefaultDayShiftRule
	nightRule := attendance.DefaultNightShiftRule
	if store == nil || store.ReadDB == nil {
		return dayRule, nightRule
	}

	rows, err := store.ReadDB.QueryContext(ctx, `
		SELECT shift_code, shift_name, start_time, end_time, is_cross_day,
		       late_tolerance_minutes, early_tolerance_minutes, standard_work_hours
		FROM attendance_shift_rule
		WHERE tenant_id = ? AND deleted = 0`, tenantID)
	if err != nil {
		return dayRule, nightRule
	}
	defer rows.Close()

	for rows.Next() {
		var code, name, start, end string
		var crossDay int
		var lateTol, earlyTol int
		var stdHours float64
		if err := rows.Scan(&code, &name, &start, &end, &crossDay, &lateTol, &earlyTol, &stdHours); err == nil {
			if code == string(attendance.ShiftDay) {
				dayRule.ShiftName = name
				dayRule.StartTime = start
				dayRule.EndTime = end
				dayRule.IsCrossDay = crossDay != 0
				dayRule.LateTolerance = lateTol
				dayRule.EarlyTolerance = earlyTol
				dayRule.StandardWorkHours = stdHours
			} else if code == string(attendance.ShiftNight) {
				nightRule.ShiftName = name
				nightRule.StartTime = start
				nightRule.EndTime = end
				nightRule.IsCrossDay = crossDay != 0
				nightRule.LateTolerance = lateTol
				nightRule.EarlyTolerance = earlyTol
				nightRule.StandardWorkHours = stdHours
			}
		}
	}
	return dayRule, nightRule
}

// loadApprovedLeaveMap 查询导出区间内已审批通过的请假记录，按标准化工号与厂区索引
func loadApprovedLeaveMap(
	ctx context.Context,
	store *db.Store,
	tenantID int64,
	startDate, endDate time.Time,
	loc *time.Location,
) map[string][]attendance.LeaveRecord {
	leaveMap := make(map[string][]attendance.LeaveRecord)
	if store == nil || store.ReadDB == nil {
		return leaveMap
	}

	rows, err := store.ReadDB.QueryContext(ctx, `
		SELECT COALESCE(employee_no,''), COALESCE(factory_name,'新和厂区'), start_time, end_time, COALESCE(leave_hours,0)
		FROM attendance_leave_record
		WHERE tenant_id = ? AND deleted = 0 AND approval_status = 1
		  AND end_time >= ? AND start_time <= ?`,
		tenantID,
		startDate.In(loc).Format("2006-01-02 00:00:00"),
		endDate.AddDate(0, 0, 1).In(loc).Format("2006-01-02 23:59:59"))
	if err != nil {
		return leaveMap
	}
	defer rows.Close()

	for rows.Next() {
		var empNo, fName string
		var st, et db.LocalTime
		var hrs float64
		if err := rows.Scan(&empNo, &fName, &st, &et, &hrs); err == nil {
			fac := normalizeExporterFactoryName(fName)
			normEmpNo := attendance.FormatFactoryEmployeeNo(empNo, fac)
			rec := attendance.LeaveRecord{
				EmployeeNo:  normEmpNo,
				FactoryName: fac,
				StartTime:   st.Time,
				EndTime:     et.Time,
				LeaveHours:  hrs,
			}
			facKey := fmt.Sprintf("%s_%s", normEmpNo, fac)
			leaveMap[facKey] = append(leaveMap[facKey], rec)
			if empNo != "" && empNo != normEmpNo {
				rawKey := fmt.Sprintf("%s_%s", empNo, fac)
				leaveMap[rawKey] = append(leaveMap[rawKey], rec)
			}
			if normEmpNo != "" {
				leaveMap[normEmpNo] = append(leaveMap[normEmpNo], rec)
			}
		}
	}
	return leaveMap
}

func computeShiftLeaveDuration(
	d time.Time,
	empLeaves []attendance.LeaveRecord,
	rule attendance.ShiftRule,
	isNight bool,
	loc *time.Location,
) (float64, float64, bool) {
	shiftStart := parseExporterClockOnDate(d, rule.StartTime, loc)
	endBase := d
	if rule.IsCrossDay || isNight {
		endBase = d.AddDate(0, 0, 1)
	}
	shiftEnd := parseExporterClockOnDate(endBase, rule.EndTime, loc)
	if !shiftEnd.After(shiftStart) {
		shiftEnd = parseExporterClockOnDate(d.AddDate(0, 0, 1), rule.EndTime, loc)
	}

	var clipped []leaveTimeInterval
	for _, lv := range empLeaves {
		lvStart := lv.StartTime.In(loc)
		lvEnd := lv.EndTime.In(loc)
		if lvStart.Equal(lvEnd) {
			if isSameExporterDay(lvStart, d, loc) {
				std := rule.StandardWorkHours
				if std <= 0 {
					if isNight {
						std = 11.5
					} else {
						std = 11.0
					}
				}
				return std, std, true
			}
			continue
		}
		if lvEnd.Before(lvStart) {
			continue
		}
		cs := lvStart
		if shiftStart.After(cs) {
			cs = shiftStart
		}
		ce := lvEnd
		if shiftEnd.Before(ce) {
			ce = shiftEnd
		}
		if ce.After(cs) {
			clipped = append(clipped, leaveTimeInterval{start: cs, end: ce})
		}
	}
	if len(clipped) == 0 {
		return 0, 0, false
	}

	sort.Slice(clipped, func(i, j int) bool {
		if clipped[i].start.Equal(clipped[j].start) {
			return clipped[i].end.Before(clipped[j].end)
		}
		return clipped[i].start.Before(clipped[j].start)
	})
	merged := []leaveTimeInterval{clipped[0]}
	for _, iv := range clipped[1:] {
		last := &merged[len(merged)-1]
		if !iv.start.After(last.end) {
			if iv.end.After(last.end) {
				last.end = iv.end
			}
		} else {
			merged = append(merged, iv)
		}
	}

	mealBreaks := rule.MealBreaks
	if len(mealBreaks) == 0 {
		if isNight {
			mealBreaks = attendance.DefaultNightShiftRule.MealBreaks
		} else {
			mealBreaks = attendance.DefaultDayShiftRule.MealBreaks
		}
	}

	var totalLeaveDur time.Duration
	for _, iv := range merged {
		segDur := iv.end.Sub(iv.start)
		for _, mb := range mealBreaks {
			mBase := d
			if mb.IsNextDay {
				mBase = d.AddDate(0, 0, 1)
			}
			mStart := parseExporterClockOnDate(mBase, mb.StartTime, loc)
			mEnd := parseExporterClockOnDate(mBase, mb.EndTime, loc)
			ovStart := iv.start
			if mStart.After(ovStart) {
				ovStart = mStart
			}
			ovEnd := iv.end
			if mEnd.Before(ovEnd) {
				ovEnd = mEnd
			}
			if ovEnd.After(ovStart) {
				segDur -= ovEnd.Sub(ovStart)
			}
		}
		if segDur > 0 {
			totalLeaveDur += segDur
		}
	}

	leaveHours := math.Round(totalLeaveDur.Hours()*10) / 10
	if leaveHours <= 0 {
		return 0, 0, false
	}

	stdHours := rule.StandardWorkHours
	if stdHours <= 0 {
		if isNight {
			stdHours = 11.5
		} else {
			stdHours = 11.0
		}
	}
	return leaveHours, stdHours, true
}

// resolveDailyLeaveLabel 计算当日请假标识：全天返回"假"，时段请假返回"假XH"（X 为剔除就餐后的剩余可出勤/实出勤工时）
func resolveDailyLeaveLabel(
	d time.Time,
	s *ExportDailySummary,
	empLeaves []attendance.LeaveRecord,
	dayRule, nightRule attendance.ShiftRule,
	loc *time.Location,
) (string, bool) {
	if len(empLeaves) == 0 {
		return "", false
	}
	if loc == nil {
		loc = db.ShanghaiLoc()
	}

	var leaveHours, stdHours float64
	var ok bool

	if s != nil && strings.EqualFold(s.ShiftCode, string(attendance.ShiftNight)) {
		leaveHours, stdHours, ok = computeShiftLeaveDuration(d, empLeaves, nightRule, true, loc)
	} else {
		leaveHours, stdHours, ok = computeShiftLeaveDuration(d, empLeaves, dayRule, false, loc)
		if !ok && (s == nil || (!s.ClockInTime.Valid && !s.ClockOutTime.Valid)) {
			leaveHours, stdHours, ok = computeShiftLeaveDuration(d, empLeaves, nightRule, true, loc)
		}
	}

	if !ok {
		return "", false
	}
	if leaveHours >= stdHours-1e-9 {
		return "假", true
	}

	remainHours := math.Round((stdHours-leaveHours)*10) / 10
	if remainHours <= 0 {
		return "假", true
	}
	return "假" + strconv.FormatFloat(remainHours, 'f', -1, 64) + "H", true
}

// calculateCellShiftText 核心状态映射计算
func calculateCellShiftText(
	emp *ExportEmployee,
	d time.Time,
	s *ExportDailySummary,
	isWeekend bool,
	empLeaves []attendance.LeaveRecord,
	dayRule, nightRule attendance.ShiftRule,
	loc *time.Location,
) string {
	if loc == nil {
		loc = db.ShanghaiLoc()
	}
	dayStart := time.Date(d.In(loc).Year(), d.In(loc).Month(), d.In(loc).Day(), 0, 0, 0, 0, loc)
	if emp.EntryDate != nil {
		ed := emp.EntryDate.In(loc)
		entryDayStart := time.Date(ed.Year(), ed.Month(), ed.Day(), 0, 0, 0, 0, loc)
		if dayStart.Before(entryDayStart) {
			return "" // 未入职
		}
	}

	if leaveLabel, ok := resolveDailyLeaveLabel(d, s, empLeaves, dayRule, nightRule, loc); ok {
		return leaveLabel
	}

	if s == nil {
		return "旷" // 无打卡且未输入请假，标注“旷”
	}

	// 入职日期特殊显示（若有需要，保留入职标记）
	if emp.EntryDate != nil && isSameExporterDay(*emp.EntryDate, d, loc) {
		if !s.ClockInTime.Valid && !s.ClockOutTime.Valid {
			return fmt.Sprintf("%d月%d日入职", int(d.In(loc).Month()), d.In(loc).Day())
		}
	}

	status := s.Status
	// 7: 请假（无请假单但人工修改或旧数据标记为请假）
	if status == 7 {
		return "假"
	}
	// 6: 旷工, 8: 休息（未请假的无出勤记录统一标注“旷”）
	if status == 6 || status == 8 {
		return "旷"
	}
	if status == 4 {
		return "缺上班卡"
	}
	if status == 5 {
		return "缺下班卡"
	}

	isNight := strings.EqualFold(s.ShiftCode, "NIGHT_SHIFT")
	shiftBase := "白"
	if isNight {
		shiftBase = "晚"
	}
	prefix := ""
	if isWeekend {
		prefix = "周末"
	}

	// 只有完全正常打卡（status == 0）才显示纯粹的“白”或“晚”（或“周末白”/“周末晚”）
	if status == 0 {
		return prefix + shiftBase
	}

	// 存在异常（迟到、早退、迟到且早退、工时不足）：显示带具体工时
	if s.ActualWorkHours > 0 {
		hStr := strconv.FormatFloat(s.ActualWorkHours, 'f', -1, 64) + "H"
		return prefix + shiftBase + hStr
	}

	if status == 1 {
		return "迟到"
	}
	if status == 2 {
		return "早退"
	}
	if status == 3 {
		return "迟到且早退"
	}
	return prefix + shiftBase
}

// statusName 考勤状态文本
func statusName(status int) string {
	switch status {
	case 0:
		return "正常"
	case 1:
		return "迟到"
	case 2:
		return "早退"
	case 3:
		return "迟到且早退"
	case 4:
		return "缺上班卡"
	case 5:
		return "缺下班卡"
	case 6:
		return "旷工"
	case 7:
		return "请假"
	case 8:
		return "休息"
	default:
		return "正常"
	}
}

// renderEmployeeSection 渲染在职或离职人员考勤月度矩阵区块 (Sheet 1)
func renderEmployeeSection(
	f *excelize.File,
	sheet string,
	styles *ExcelStyles,
	startRowIdx int,
	sectionName string,
	startDate, endDate time.Time,
	dateList []time.Time,
	employeeList []*ExportEmployee,
	summaryMap map[string]*ExportDailySummary,
	leaveMap map[string][]attendance.LeaveRecord,
	dayRule, nightRule attendance.ShiftRule,
	loc *time.Location,
	isResignedSection bool,
	factoryTag string,
) int {
	dayCount := len(dateList)
	lastCol := 13 + dayCount // 1-based: 1=序号, 2=工号, 3=厂区, 4=职位, 5=姓名, 6..5+dayCount=逐日, 6+dayCount..13+dayCount=汇总
	lastColName, _ := excelize.ColumnNumberToName(lastCol)
	subMergeEndCol, _ := excelize.ColumnNumberToName(lastCol - 1)
	rowIdx := startRowIdx

	// 1. 标题行
	titleRowNum := rowIdx
	rowIdx++
	_ = f.SetRowHeight(sheet, titleRowNum, 37.5)
	var titleStr string
	if startDate.Year() == endDate.Year() && startDate.Month() == endDate.Month() {
		titleStr = fmt.Sprintf("广州耀威%s%d年%d月%s考勤表", factoryTag, startDate.Year(), int(startDate.Month()), sectionName)
	} else {
		titleStr = fmt.Sprintf("广州耀威%s%s至%s%s考勤表", factoryTag, startDate.Format("2006-01-02"), endDate.Format("2006-01-02"), sectionName)
	}
	titleStartCell, _ := excelize.CoordinatesToCellName(1, titleRowNum)
	titleEndCell, _ := excelize.CoordinatesToCellName(lastCol, titleRowNum)
	_ = f.MergeCell(sheet, titleStartCell, titleEndCell)
	_ = f.SetCellValue(sheet, titleStartCell, titleStr)
	_ = f.SetCellStyle(sheet, titleStartCell, titleEndCell, styles.TitleStyle)

	// 2. 副标题 / 图例说明行
	subRowNum := rowIdx
	rowIdx++
	_ = f.SetRowHeight(sheet, subRowNum, 22.5)
	subStartCell, _ := excelize.CoordinatesToCellName(1, subRowNum)
	subEndCell := fmt.Sprintf("%s%d", subMergeEndCol, subRowNum)
	_ = f.MergeCell(sheet, subStartCell, subEndCell)
	_ = f.SetCellValue(sheet, subStartCell, "本记录保存期限为3年           版本1")
	_ = f.SetCellStyle(sheet, subStartCell, subEndCell, styles.SubtitleStyle)

	legendCell := fmt.Sprintf("%s%d", lastColName, subRowNum)
	_ = f.SetCellValue(sheet, legendCell, "缺下班卡")
	_ = f.SetCellStyle(sheet, legendCell, legendCell, styles.LegendRedStyle)

	// 3. 表头第一行与第二行
	h1RowNum := rowIdx
	h2RowNum := rowIdx + 1
	rowIdx += 2
	_ = f.SetRowHeight(sheet, h1RowNum, 21.0)
	_ = f.SetRowHeight(sheet, h2RowNum, 21.0)

	// 前置固定列
	fixedHeaders := []string{"序号", "工号", "厂区", "职位", "姓名"}
	for c, hText := range fixedHeaders {
		colNum := c + 1
		colLetter, _ := excelize.ColumnNumberToName(colNum)
		c1 := fmt.Sprintf("%s%d", colLetter, h1RowNum)
		c2 := fmt.Sprintf("%s%d", colLetter, h2RowNum)
		_ = f.MergeCell(sheet, c1, c2)
		_ = f.SetCellValue(sheet, c1, hText)
		_ = f.SetCellStyle(sheet, c1, c2, styles.HeaderNormalStyle)
	}

	// 逐日表头 (1..N 以及星期汉字)
	for i := 0; i < dayCount; i++ {
		d := dateList[i]
		colNum := 6 + i
		colLetter, _ := excelize.ColumnNumberToName(colNum)
		isWeekend := (d.Weekday() == time.Saturday || d.Weekday() == time.Sunday)

		c1 := fmt.Sprintf("%s%d", colLetter, h1RowNum)
		_ = f.SetCellValue(sheet, c1, strconv.Itoa(d.Day()))
		_ = f.SetCellStyle(sheet, c1, c1, styles.HeaderDayStyle)

		c2 := fmt.Sprintf("%s%d", colLetter, h2RowNum)
		_ = f.SetCellValue(sheet, c2, getChineseWeekday(d.Weekday()))
		if isWeekend {
			_ = f.SetCellStyle(sheet, c2, c2, styles.HeaderWeekendStyle)
		} else {
			_ = f.SetCellStyle(sheet, c2, c2, styles.HeaderWeekdayStyle)
		}
	}

	// 后置汇总列
	summaryHeaders := []string{"上班天数", "周一至周五白", "周六日白", "周一至周五晚", "周六日晚", "确认签字", "入职"}
	for i, sText := range summaryHeaders {
		colNum := 6 + dayCount + i
		colLetter, _ := excelize.ColumnNumberToName(colNum)
		c1 := fmt.Sprintf("%s%d", colLetter, h1RowNum)
		c2 := fmt.Sprintf("%s%d", colLetter, h2RowNum)
		_ = f.MergeCell(sheet, c1, c2)
		_ = f.SetCellValue(sheet, c1, sText)
		if i == 0 {
			_ = f.SetCellStyle(sheet, c1, c2, styles.SummaryHeaderBlueStyle)
		} else {
			_ = f.SetCellStyle(sheet, c1, c2, styles.HeaderNormalStyle)
		}
	}

	// 最后一列: 上行"缺上班卡", 下行"无打卡记录"
	missC1 := fmt.Sprintf("%s%d", lastColName, h1RowNum)
	_ = f.SetCellValue(sheet, missC1, "缺上班卡")
	_ = f.SetCellStyle(sheet, missC1, missC1, styles.HeaderNormalStyle)

	missC2 := fmt.Sprintf("%s%d", lastColName, h2RowNum)
	_ = f.SetCellValue(sheet, missC2, "无打卡记录")
	_ = f.SetCellStyle(sheet, missC2, missC2, styles.HeaderNormalStyle)

	// 4. 数据行填充
	activeStartRow := rowIdx
	seq := 1

	dayStartCol, _ := excelize.ColumnNumberToName(6)
	dayEndCol, _ := excelize.ColumnNumberToName(5 + dayCount)
	wDayCol, _ := excelize.ColumnNumberToName(7 + dayCount)
	weDayCol, _ := excelize.ColumnNumberToName(8 + dayCount)
	wNightCol, _ := excelize.ColumnNumberToName(9 + dayCount)
	weNightCol, _ := excelize.ColumnNumberToName(10 + dayCount)

	for _, emp := range employeeList {
		rNum := rowIdx
		rowIdx++
		_ = f.SetRowHeight(sheet, rNum, 21.0)

		// 基础信息
		c0, _ := excelize.CoordinatesToCellName(1, rNum)
		_ = f.SetCellValue(sheet, c0, seq)
		_ = f.SetCellStyle(sheet, c0, c0, styles.DataNormalStyle)
		seq++

		c1, _ := excelize.CoordinatesToCellName(2, rNum)
		_ = f.SetCellValue(sheet, c1, emp.EmployeeNo)
		_ = f.SetCellStyle(sheet, c1, c1, styles.DataNormalStyle)

		c2, _ := excelize.CoordinatesToCellName(3, rNum)
		facName := emp.FactoryName
		if facName == "" {
			facName = "新和"
		}
		_ = f.SetCellValue(sheet, c2, facName)
		_ = f.SetCellStyle(sheet, c2, c2, styles.DataNormalStyle)

		c3, _ := excelize.CoordinatesToCellName(4, rNum)
		position := emp.Remark
		if position == "" {
			position = cleanDeptName(emp.DeptName)
		}
		_ = f.SetCellValue(sheet, c3, position)
		_ = f.SetCellStyle(sheet, c3, c3, styles.DataNormalStyle)

		c4, _ := excelize.CoordinatesToCellName(5, rNum)
		_ = f.SetCellValue(sheet, c4, emp.Name)
		_ = f.SetCellStyle(sheet, c4, c4, styles.DataNormalStyle)

		// 逐日出勤
		for i := 0; i < dayCount; i++ {
			d := dateList[i]
			colNum := 6 + i
			colLetter, _ := excelize.ColumnNumberToName(colNum)
			isWeekend := (d.Weekday() == time.Saturday || d.Weekday() == time.Sunday)

			dayCell := fmt.Sprintf("%s%d", colLetter, rNum)

			fac := normalizeExporterFactoryName(emp.FactoryName)
			sumKey := fmt.Sprintf("%s_%s_%s", emp.EmployeeNo, fac, d.Format("2006-01-02"))
			s := summaryMap[sumKey]
			if s == nil {
				s = summaryMap[fmt.Sprintf("%s_%s", emp.EmployeeNo, d.Format("2006-01-02"))]
			}

			var empLeaves []attendance.LeaveRecord
			if len(leaveMap) > 0 {
				normEmpNo := attendance.FormatFactoryEmployeeNo(emp.EmployeeNo, fac)
				empLeaves = leaveMap[fmt.Sprintf("%s_%s", normEmpNo, fac)]
				if len(empLeaves) == 0 && emp.EmployeeNo != "" {
					empLeaves = leaveMap[fmt.Sprintf("%s_%s", emp.EmployeeNo, fac)]
				}
				if len(empLeaves) == 0 && normEmpNo != "" {
					empLeaves = leaveMap[normEmpNo]
				}
				if len(empLeaves) == 0 && emp.EmployeeNo != "" {
					empLeaves = leaveMap[emp.EmployeeNo]
				}
			}

			cellText := calculateCellShiftText(emp, d, s, isWeekend, empLeaves, dayRule, nightRule, loc)
			_ = f.SetCellValue(sheet, dayCell, cellText)
			if isWeekend {
				_ = f.SetCellStyle(sheet, dayCell, dayCell, styles.DataWeekendStyle)
			} else {
				_ = f.SetCellStyle(sheet, dayCell, dayCell, styles.DataNormalStyle)
			}
		}

		// 汇总公式计算
		// 上班天数 = 周一至周五白 + 周六日白 + 周一至周五晚 + 周六日晚
		workDaysCell, _ := excelize.CoordinatesToCellName(6+dayCount, rNum)
		_ = f.SetCellFormula(sheet, workDaysCell, fmt.Sprintf("%s%d+%s%d+%s%d+%s%d", wDayCol, rNum, weDayCol, rNum, wNightCol, rNum, weNightCol, rNum))
		_ = f.SetCellStyle(sheet, workDaysCell, workDaysCell, styles.DataWorkdaysStyle)

		// 周一至周五白
		wDayCell, _ := excelize.CoordinatesToCellName(7+dayCount, rNum)
		_ = f.SetCellFormula(sheet, wDayCell, fmt.Sprintf("COUNTIF(%s%d:%s%d,\"白*\")", dayStartCol, rNum, dayEndCol, rNum))
		_ = f.SetCellStyle(sheet, wDayCell, wDayCell, styles.DataSummaryCountStyle)

		// 周六日白
		weDayCell, _ := excelize.CoordinatesToCellName(8+dayCount, rNum)
		_ = f.SetCellFormula(sheet, weDayCell, fmt.Sprintf("COUNTIF(%s%d:%s%d,\"周末白*\")", dayStartCol, rNum, dayEndCol, rNum))
		_ = f.SetCellStyle(sheet, weDayCell, weDayCell, styles.DataSummaryCountStyle)

		// 周一至周五晚
		wNightCell, _ := excelize.CoordinatesToCellName(9+dayCount, rNum)
		_ = f.SetCellFormula(sheet, wNightCell, fmt.Sprintf("COUNTIF(%s%d:%s%d,\"晚*\")", dayStartCol, rNum, dayEndCol, rNum))
		_ = f.SetCellStyle(sheet, wNightCell, wNightCell, styles.DataSummaryCountStyle)

		// 周六日晚
		weNightCell, _ := excelize.CoordinatesToCellName(10+dayCount, rNum)
		_ = f.SetCellFormula(sheet, weNightCell, fmt.Sprintf("COUNTIF(%s%d:%s%d,\"周末晚*\")", dayStartCol, rNum, dayEndCol, rNum))
		_ = f.SetCellStyle(sheet, weNightCell, weNightCell, styles.DataSummaryCountStyle)

		// 确认签字
		signCell, _ := excelize.CoordinatesToCellName(11+dayCount, rNum)
		_ = f.SetCellValue(sheet, signCell, "")
		_ = f.SetCellStyle(sheet, signCell, signCell, styles.DataNormalStyle)

		// 入职日期
		entryCell, _ := excelize.CoordinatesToCellName(12+dayCount, rNum)
		if emp.EntryDate != nil {
			_ = f.SetCellValue(sheet, entryCell, emp.EntryDate.Format("2006-01-02"))
		} else {
			_ = f.SetCellValue(sheet, entryCell, "")
		}
		_ = f.SetCellStyle(sheet, entryCell, entryCell, styles.DataNormalStyle)

		// 缺卡汇总（含缺上班卡与缺下班卡）
		missInCell, _ := excelize.CoordinatesToCellName(13+dayCount, rNum)
		_ = f.SetCellFormula(sheet, missInCell, fmt.Sprintf("COUNTIF(%s%d:%s%d,\"缺上班卡\")+COUNTIF(%s%d:%s%d,\"缺下班卡\")", dayStartCol, rNum, dayEndCol, rNum, dayStartCol, rNum, dayEndCol, rNum))
		_ = f.SetCellStyle(sheet, missInCell, missInCell, styles.DataSummaryCountStyle)
	}

	activeEndRow := rowIdx - 1
	if len(employeeList) == 0 {
		activeStartRow = rowIdx
		activeEndRow = rowIdx
	}

	// 5. 底部合计行 (白班合计、晚班合计)
	// 白班合计
	dayTotalRowNum := rowIdx
	rowIdx++
	_ = f.SetRowHeight(sheet, dayTotalRowNum, 21.0)
	for c := 1; c <= lastCol; c++ {
		cellName, _ := excelize.CoordinatesToCellName(c, dayTotalRowNum)
		_ = f.SetCellStyle(sheet, cellName, cellName, styles.DataNormalStyle)
	}
	dayTotalLabelCell, _ := excelize.CoordinatesToCellName(2, dayTotalRowNum)
	_ = f.SetCellValue(sheet, dayTotalLabelCell, "白班合计")
	_ = f.SetCellStyle(sheet, dayTotalLabelCell, dayTotalLabelCell, styles.FooterLabelStyle)

	for i := 0; i < dayCount; i++ {
		d := dateList[i]
		colNum := 6 + i
		colLetter, _ := excelize.ColumnNumberToName(colNum)
		isWeekend := (d.Weekday() == time.Saturday || d.Weekday() == time.Sunday)
		cCell := fmt.Sprintf("%s%d", colLetter, dayTotalRowNum)

		if len(employeeList) == 0 {
			_ = f.SetCellValue(sheet, cCell, 0)
		} else if isWeekend {
			_ = f.SetCellFormula(sheet, cCell, fmt.Sprintf("COUNTIF(%s%d:%s%d,\"周末白*\")", colLetter, activeStartRow, colLetter, activeEndRow))
		} else {
			_ = f.SetCellFormula(sheet, cCell, fmt.Sprintf("COUNTIF(%s%d:%s%d,\"白*\")", colLetter, activeStartRow, colLetter, activeEndRow))
		}

		if isWeekend {
			_ = f.SetCellStyle(sheet, cCell, cCell, styles.FooterFormulaWeekendStyle)
		} else {
			_ = f.SetCellStyle(sheet, cCell, cCell, styles.FooterFormulaNormalStyle)
		}
	}

	// 晚班合计
	nightTotalRowNum := rowIdx
	rowIdx++
	_ = f.SetRowHeight(sheet, nightTotalRowNum, 21.0)
	for c := 1; c <= lastCol; c++ {
		cellName, _ := excelize.CoordinatesToCellName(c, nightTotalRowNum)
		_ = f.SetCellStyle(sheet, cellName, cellName, styles.DataNormalStyle)
	}
	nightTotalLabelCell, _ := excelize.CoordinatesToCellName(2, nightTotalRowNum)
	_ = f.SetCellValue(sheet, nightTotalLabelCell, "晚班合计")
	_ = f.SetCellStyle(sheet, nightTotalLabelCell, nightTotalLabelCell, styles.FooterLabelStyle)

	for i := 0; i < dayCount; i++ {
		d := dateList[i]
		colNum := 6 + i
		colLetter, _ := excelize.ColumnNumberToName(colNum)
		isWeekend := (d.Weekday() == time.Saturday || d.Weekday() == time.Sunday)
		cCell := fmt.Sprintf("%s%d", colLetter, nightTotalRowNum)

		if len(employeeList) == 0 {
			_ = f.SetCellValue(sheet, cCell, 0)
		} else if isWeekend {
			_ = f.SetCellFormula(sheet, cCell, fmt.Sprintf("COUNTIF(%s%d:%s%d,\"周末晚*\")", colLetter, activeStartRow, colLetter, activeEndRow))
		} else {
			_ = f.SetCellFormula(sheet, cCell, fmt.Sprintf("COUNTIF(%s%d:%s%d,\"晚*\")", colLetter, activeStartRow, colLetter, activeEndRow))
		}

		if isWeekend {
			_ = f.SetCellStyle(sheet, cCell, cCell, styles.FooterFormulaWeekendStyle)
		} else {
			_ = f.SetCellStyle(sheet, cCell, cCell, styles.FooterFormulaNormalStyle)
		}
	}

	// 备注行
	remarkRowNum := rowIdx
	rowIdx++
	_ = f.SetRowHeight(sheet, remarkRowNum, 20.0)
	remarkCell, _ := excelize.CoordinatesToCellName(2, remarkRowNum)
	_ = f.SetCellValue(sheet, remarkCell, "备注:")
	_ = f.SetCellStyle(sheet, remarkCell, remarkCell, styles.SignatureStyle)

	// 缺上班卡与下班卡统计说明
	missInfoRowNum := rowIdx
	rowIdx++
	_ = f.SetRowHeight(sheet, missInfoRowNum, 20.0)
	mInCell, _ := excelize.CoordinatesToCellName(1, missInfoRowNum)
	_ = f.SetCellValue(sheet, mInCell, "缺上班卡：")
	_ = f.SetCellStyle(sheet, mInCell, mInCell, styles.SignatureStyle)

	mOutCell, _ := excelize.CoordinatesToCellName(5, missInfoRowNum)
	_ = f.SetCellValue(sheet, mOutCell, "缺下班卡：")
	_ = f.SetCellStyle(sheet, mOutCell, mOutCell, styles.SignatureStyle)

	// 审批签字栏
	signRowNum := rowIdx
	rowIdx++
	_ = f.SetRowHeight(sheet, signRowNum, 22.5)
	zhiBiaoCell, _ := excelize.CoordinatesToCellName(3, signRowNum)
	_ = f.SetCellValue(sheet, zhiBiaoCell, "制表：")
	_ = f.SetCellStyle(sheet, zhiBiaoCell, zhiBiaoCell, styles.SignatureStyle)

	shenHeCell, _ := excelize.CoordinatesToCellName(9, signRowNum)
	_ = f.SetCellValue(sheet, shenHeCell, "审核：")
	_ = f.SetCellStyle(sheet, shenHeCell, shenHeCell, styles.SignatureStyle)

	approvalCol := 23
	if approvalCol > lastCol-1 {
		approvalCol = lastCol - 1
	}
	shenPiCell, _ := excelize.CoordinatesToCellName(approvalCol, signRowNum)
	if isResignedSection {
		_ = f.SetCellValue(sheet, shenPiCell, "批准：")
	} else {
		_ = f.SetCellValue(sheet, shenPiCell, "审批：")
	}
	_ = f.SetCellStyle(sheet, shenPiCell, shenPiCell, styles.SignatureStyle)

	return rowIdx
}

// buildDetailSheet 构建 Sheet 2: 出勤逐日流水明细
func buildDetailSheet(
	f *excelize.File,
	sheet string,
	styles *ExcelStyles,
	summaryList []*ExportDailySummary,
	rawPunchMap map[string][]ExportRawPunch,
	empNameMap map[string]string,
	loc *time.Location,
) {
	headers := []string{
		"序号", "归属工作日", "所属厂区", "员工工号", "员工姓名", "车间班组",
		"识别班次", "实际工时(小时)", "考勤核算结果", "迟到分钟", "早退分钟",
		"实际上班打卡时间", "实际下班打卡时间", "当日所有打卡记录", "上班打卡设备", "下班打卡设备",
		"是否人事修正", "修正/补卡说明", "修正人", "修正时间",
	}

	widths := []float64{6, 12, 10, 10, 12, 22, 10, 14, 14, 10, 10, 18, 18, 32, 20, 20, 12, 25, 12, 20}
	for i, w := range widths {
		colLetter, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetColWidth(sheet, colLetter, colLetter, w)
	}

	// 标题行 (Row 1)
	_ = f.SetRowHeight(sheet, 1, 22.5)
	for i, hText := range headers {
		cellName, _ := excelize.CoordinatesToCellName(i+1, 1)
		_ = f.SetCellValue(sheet, cellName, hText)
		_ = f.SetCellStyle(sheet, cellName, cellName, styles.DetailHeaderStyle)
	}

	// 构建昨日夜班索引，避免跨天凌晨下班卡 (00:00~10:30) 被重复显示在次日“当日所有打卡记录”中
	prevNightMap := make(map[string]bool)
	for _, s := range summaryList {
		if strings.EqualFold(s.ShiftCode, "NIGHT_SHIFT") && (s.ClockInTime.Valid || s.ClockOutTime.Valid) {
			facKey := "新和厂区"
			if strings.Contains(s.FactoryName, "鳌头") {
				facKey = "鳌头厂区"
			}
			prevNightMap[s.EmployeeNo+"_"+facKey+"_"+s.AttendanceDate] = true
		}
	}

	// 数据行
	rowIdx := 2
	for _, s := range summaryList {
		_ = f.SetRowHeight(sheet, rowIdx, 19.0)
		rowStyle := styles.DetailRowStyle
		if rowIdx%2 == 1 {
			rowStyle = styles.DetailZebraStyle
		}

		// 0. 序号
		c0, _ := excelize.CoordinatesToCellName(1, rowIdx)
		_ = f.SetCellValue(sheet, c0, rowIdx-1)
		_ = f.SetCellStyle(sheet, c0, c0, rowStyle)

		// 1. 归属工作日
		c1, _ := excelize.CoordinatesToCellName(2, rowIdx)
		_ = f.SetCellValue(sheet, c1, s.AttendanceDate)
		_ = f.SetCellStyle(sheet, c1, c1, rowStyle)

		// 2. 所属厂区
		c2, _ := excelize.CoordinatesToCellName(3, rowIdx)
		fac := s.FactoryName
		if fac == "" {
			fac = "新和"
		}
		_ = f.SetCellValue(sheet, c2, fac)
		_ = f.SetCellStyle(sheet, c2, c2, rowStyle)

		// 3. 员工工号
		c3, _ := excelize.CoordinatesToCellName(4, rowIdx)
		_ = f.SetCellValue(sheet, c3, s.EmployeeNo)
		_ = f.SetCellStyle(sheet, c3, c3, rowStyle)

		// 4. 员工姓名
		c4, _ := excelize.CoordinatesToCellName(5, rowIdx)
		targetFac := "新和厂区"
		if strings.Contains(s.FactoryName, "鳌头") {
			targetFac = "鳌头厂区"
		}
		currentName := empNameMap[s.EmployeeNo+"_"+targetFac]
		if currentName == "" {
			currentName = empNameMap[s.EmployeeNo]
		}
		if currentName == "" {
			currentName = s.EmployeeName
		}
		_ = f.SetCellValue(sheet, c4, currentName)
		_ = f.SetCellStyle(sheet, c4, c4, rowStyle)

		// 5. 车间班组
		c5, _ := excelize.CoordinatesToCellName(6, rowIdx)
		_ = f.SetCellValue(sheet, c5, s.DeptName)
		_ = f.SetCellStyle(sheet, c5, c5, rowStyle)

		// 6. 班次
		c6, _ := excelize.CoordinatesToCellName(7, rowIdx)
		shiftName := "白班"
		if strings.EqualFold(s.ShiftCode, "NIGHT_SHIFT") {
			shiftName = "晚班"
		}
		_ = f.SetCellValue(sheet, c6, shiftName)
		_ = f.SetCellStyle(sheet, c6, c6, rowStyle)

		// 7. 实际工时 (数值)
		c7, _ := excelize.CoordinatesToCellName(8, rowIdx)
		_ = f.SetCellValue(sheet, c7, s.ActualWorkHours)
		_ = f.SetCellStyle(sheet, c7, c7, rowStyle)

		// 8. 考勤核算结果
		c8, _ := excelize.CoordinatesToCellName(9, rowIdx)
		_ = f.SetCellValue(sheet, c8, statusName(s.Status))
		_ = f.SetCellStyle(sheet, c8, c8, rowStyle)

		// 9. 迟到分钟 (数值)
		c9, _ := excelize.CoordinatesToCellName(10, rowIdx)
		_ = f.SetCellValue(sheet, c9, s.LateMinutes)
		_ = f.SetCellStyle(sheet, c9, c9, rowStyle)

		// 10. 早退分钟 (数值)
		c10, _ := excelize.CoordinatesToCellName(11, rowIdx)
		_ = f.SetCellValue(sheet, c10, s.EarlyMinutes)
		_ = f.SetCellStyle(sheet, c10, c10, rowStyle)

		// 11. 上班打卡时间 (仅保留时分秒，前面已有归属工作日)
		c11, _ := excelize.CoordinatesToCellName(12, rowIdx)
		inStr := ""
		if s.ClockInTime.Valid {
			inStr = s.ClockInTime.Time.Format("15:04:05")
		}
		_ = f.SetCellValue(sheet, c11, inStr)
		_ = f.SetCellStyle(sheet, c11, c11, rowStyle)

		// 12. 下班打卡时间 (仅保留时分秒，前面已有归属工作日)
		c12, _ := excelize.CoordinatesToCellName(13, rowIdx)
		outStr := ""
		if s.ClockOutTime.Valid {
			outStr = s.ClockOutTime.Time.Format("15:04:05")
		}
		_ = f.SetCellValue(sheet, c12, outStr)
		_ = f.SetCellStyle(sheet, c12, c12, rowStyle)

		// 13. 当日所有打卡记录
		c13, _ := excelize.CoordinatesToCellName(14, rowIdx)
		var allPunchesStr string
		if rawPunches, ok := rawPunchMap[s.EmployeeNo]; ok && len(rawPunches) > 0 {
			aDate, err := time.ParseInLocation("2006-01-02", s.AttendanceDate, loc)
			if err == nil {
				isNight := strings.EqualFold(s.ShiftCode, "NIGHT_SHIFT")
				var wStart, wEnd time.Time
				if isNight {
					wStart = time.Date(aDate.Year(), aDate.Month(), aDate.Day(), 18, 0, 0, 0, loc)
					nextDay := aDate.AddDate(0, 0, 1)
					wEnd = time.Date(nextDay.Year(), nextDay.Month(), nextDay.Day(), 10, 30, 0, 0, loc)
				} else {
					facKey := "新和厂区"
					if strings.Contains(s.FactoryName, "鳌头") {
						facKey = "鳌头厂区"
					}
					prevDayKey := s.EmployeeNo + "_" + facKey + "_" + aDate.AddDate(0, 0, -1).Format("2006-01-02")
					if prevNightMap[prevDayKey] {
						wStart = time.Date(aDate.Year(), aDate.Month(), aDate.Day(), 10, 30, 0, 0, loc)
					} else {
						wStart = time.Date(aDate.Year(), aDate.Month(), aDate.Day(), 5, 0, 0, 0, loc)
					}
					wEnd = time.Date(aDate.Year(), aDate.Month(), aDate.Day(), 23, 59, 59, 0, loc)
				}

				punchFac := "新和厂区"
				if strings.Contains(s.FactoryName, "鳌头") {
					punchFac = "鳌头厂区"
				}

				var punchStrs []string
				var lastFmt string
				for _, p := range rawPunches {
					if p.PunchTime.Before(wStart) || p.PunchTime.After(wEnd) {
						continue
					}
					if p.FactoryName != "" {
						rFac := "新和厂区"
						if strings.Contains(p.FactoryName, "鳌头") {
							rFac = "鳌头厂区"
						}
						if rFac != punchFac {
							continue
						}
					}
					fmtTime := p.PunchTime.Format("15:04:05")
					if fmtTime != lastFmt {
						punchStrs = append(punchStrs, fmtTime)
						lastFmt = fmtTime
					}
				}
				allPunchesStr = strings.Join(punchStrs, " / ")
			}
		}
		_ = f.SetCellValue(sheet, c13, allPunchesStr)
		_ = f.SetCellStyle(sheet, c13, c13, rowStyle)

		// 14. 上班设备
		c14, _ := excelize.CoordinatesToCellName(15, rowIdx)
		_ = f.SetCellValue(sheet, c14, s.ClockInDevice)
		_ = f.SetCellStyle(sheet, c14, c14, rowStyle)

		// 15. 下班设备
		c15, _ := excelize.CoordinatesToCellName(16, rowIdx)
		_ = f.SetCellValue(sheet, c15, s.ClockOutDevice)
		_ = f.SetCellStyle(sheet, c15, c15, rowStyle)

		// 16. 是否人事修正
		c16, _ := excelize.CoordinatesToCellName(17, rowIdx)
		manualStr := "否"
		if s.IsManualModified {
			manualStr = "是"
		}
		_ = f.SetCellValue(sheet, c16, manualStr)
		_ = f.SetCellStyle(sheet, c16, c16, rowStyle)

		// 17. 修正说明
		c17, _ := excelize.CoordinatesToCellName(18, rowIdx)
		_ = f.SetCellValue(sheet, c17, s.ModifyReason)
		_ = f.SetCellStyle(sheet, c17, c17, rowStyle)

		// 18. 修正人
		c18, _ := excelize.CoordinatesToCellName(19, rowIdx)
		_ = f.SetCellValue(sheet, c18, s.ModifyUser)
		_ = f.SetCellStyle(sheet, c18, c18, rowStyle)

		// 19. 修正时间
		c19, _ := excelize.CoordinatesToCellName(20, rowIdx)
		modTimeStr := ""
		if s.ModifyTime.Valid {
			modTimeStr = s.ModifyTime.Time.Format("2006-01-02 15:04:05")
		}
		_ = f.SetCellValue(sheet, c19, modTimeStr)
		_ = f.SetCellStyle(sheet, c19, c19, rowStyle)

		rowIdx++
	}
}

// ExportAttendanceMatrixExcel 主入口方法
func (h *AttendanceUIHandler) ExportAttendanceMatrixExcel(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}
	loc := db.ShanghaiLoc()
	now := time.Now().In(loc)

	// 1. 确定统计起止日期
	var startDate, endDate time.Time
	dateRange0 := c.Query("dateRange[0]")
	dateRange1 := c.Query("dateRange[1]")
	if dateRange0 == "" {
		arr := c.QueryArray("dateRange")
		if len(arr) == 0 {
			arr = c.QueryArray("dateRange[]")
		}
		if len(arr) >= 2 {
			dateRange0 = arr[0]
			dateRange1 = arr[1]
		} else if len(arr) == 1 && strings.Contains(arr[0], ",") {
			parts := strings.Split(arr[0], ",")
			dateRange0 = parts[0]
			dateRange1 = parts[1]
		}
	}
	if dateRange0 == "" {
		dateRange0 = c.Query("startDate")
		dateRange1 = c.Query("endDate")
	}

	if dateRange0 != "" && dateRange1 != "" {
		if d0, err := time.ParseInLocation("2006-01-02", dateRange0, loc); err == nil {
			if d1, err2 := time.ParseInLocation("2006-01-02", dateRange1, loc); err2 == nil {
				startDate = d0
				endDate = d1
			}
		}
	}

	if startDate.IsZero() {
		attDate := c.Query("attendanceDate")
		if attDate != "" {
			if parsed, err := time.ParseInLocation("2006-01-02", attDate, loc); err == nil {
				startDate = time.Date(parsed.Year(), parsed.Month(), 1, 0, 0, 0, 0, loc)
				endDate = startDate.AddDate(0, 1, -1)
			}
		}
	}

	if startDate.IsZero() {
		if yStr, mStr := strings.TrimSpace(c.Query("year")), strings.TrimSpace(c.Query("month")); yStr != "" && mStr != "" {
			if yVal, errY := strconv.Atoi(yStr); errY == nil && yVal >= 2000 && yVal <= 2100 {
				if mVal, errM := strconv.Atoi(mStr); errM == nil && mVal >= 1 && mVal <= 12 {
					startDate = time.Date(yVal, time.Month(mVal), 1, 0, 0, 0, 0, loc)
					endDate = startDate.AddDate(0, 1, -1)
				}
			}
		}
	}

	if startDate.IsZero() {
		startDate = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
		endDate = startDate.AddDate(0, 1, -1)
	}

	if startDate.After(endDate) {
		startDate, endDate = endDate, startDate
	}
	if endDate.Sub(startDate) > 93*24*time.Hour {
		endDate = startDate.AddDate(0, 0, 92)
	}

	var dateList []time.Time
	for d := startDate; !d.After(endDate); d = d.AddDate(0, 0, 1) {
		dateList = append(dateList, d)
	}
	dayCount := len(dateList)

	factoryNameParam := c.Query("factoryName")
	employeeNoParam := c.Query("employeeNo")
	employeeNameParam := c.Query("employeeName")
	deptIdParam, _ := strconv.ParseInt(c.Query("deptId"), 10, 64)
	shiftCodeParam := c.Query("shiftCode")
	var statusParam *int
	if stStr := c.Query("status"); stStr != "" {
		if stVal, err := strconv.Atoi(stStr); err == nil {
			statusParam = &stVal
		}
	}

	// 2. 查询员工档案（在职人员与离职人员）
	queryEmps := func(status int, onlyInRange bool) ([]*ExportEmployee, error) {
		q := `SELECT employee_no, name, factory_name, COALESCE(dept_name,''), COALESCE(remark,''), status, entry_date
              FROM attendance_employee
              WHERE tenant_id = ? AND deleted = 0 AND status = ?`
		args := []interface{}{tenantID, status}
		if onlyInRange {
			rangeStartStr := startDate.Format("2006-01-02")
			rangeEndStr := endDate.Format("2006-01-02")
			q += ` AND (EXISTS (
				SELECT 1 FROM attendance_daily_summary s
				WHERE s.tenant_id = attendance_employee.tenant_id AND s.deleted = 0
				  AND s.employee_no = attendance_employee.employee_no
				  AND s.attendance_date >= ? AND s.attendance_date <= ?
			) OR (update_time >= ? AND update_time <= ?))`
			args = append(args, rangeStartStr, rangeEndStr, rangeStartStr+" 00:00:00", rangeEndStr+" 23:59:59")
		}

		if factoryNameParam != "" {
			facTrim := strings.ReplaceAll(factoryNameParam, "厂区", "")
			q += " AND (factory_name LIKE ? OR factory_name LIKE ?)"
			args = append(args, "%"+factoryNameParam+"%", "%"+facTrim+"%")
		}
		if employeeNoParam != "" {
			q += " AND employee_no LIKE ?"
			args = append(args, "%"+employeeNoParam+"%")
		}
		if employeeNameParam != "" {
			q += " AND name LIKE ?"
			args = append(args, "%"+employeeNameParam+"%")
		}
		if deptIdParam > 0 {
			q += " AND dept_id = ?"
			args = append(args, deptIdParam)
		}

		rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		var emps []*ExportEmployee
		for rows.Next() {
			var e ExportEmployee
			var entryDate db.NullLocalTime
			if err := rows.Scan(&e.EmployeeNo, &e.Name, &e.FactoryName, &e.DeptName, &e.Remark, &e.Status, &entryDate); err == nil {
				if entryDate.Valid {
					t := entryDate.Time
					e.EntryDate = &t
				}
				emps = append(emps, &e)
			}
		}

		// 按工号纯文本升序排序
		sort.Slice(emps, func(i, j int) bool {
			return emps[i].EmployeeNo < emps[j].EmployeeNo
		})
		return emps, nil
	}

	allActive, err := queryEmps(0, false)
	if err != nil {
		c.JSON(500, gin.H{"code": 500, "msg": "查询在职员工失败: " + err.Error()})
		return
	}
	allResigned, _ := queryEmps(1, true)

	// 3. 查询考勤日核算记录（包含 startDate - 1 以便 Sheet2 识别 1 日凌晨的跨天夜班下班卡）
	prevAnchorDate := startDate.AddDate(0, 0, -1).Format("2006-01-02")
	startDateStr := startDate.Format("2006-01-02")
	sumQ := `SELECT id, attendance_date, employee_no, employee_name, factory_name, COALESCE(dept_name,''),
                    COALESCE(shift_code,''), clock_in_time, clock_out_time, COALESCE(clock_in_device,''),
                    COALESCE(clock_out_device,''), actual_work_hours, status, late_minutes, early_minutes,
                    is_manual_modified, COALESCE(modify_reason,''), COALESCE(modify_user,''), modify_time
             FROM attendance_daily_summary
             WHERE tenant_id = ? AND deleted = 0
               AND attendance_date >= ? AND attendance_date <= ?`
	sumArgs := []interface{}{tenantID, prevAnchorDate, endDate.Format("2006-01-02")}

	if factoryNameParam != "" {
		facTrim := strings.ReplaceAll(factoryNameParam, "厂区", "")
		sumQ += " AND (factory_name LIKE ? OR factory_name LIKE ?)"
		sumArgs = append(sumArgs, "%"+factoryNameParam+"%", "%"+facTrim+"%")
	}
	if employeeNoParam != "" {
		sumQ += " AND employee_no LIKE ?"
		sumArgs = append(sumArgs, "%"+employeeNoParam+"%")
	}
	if employeeNameParam != "" {
		sumQ += " AND employee_name LIKE ?"
		sumArgs = append(sumArgs, "%"+employeeNameParam+"%")
	}
	if deptIdParam > 0 {
		sumQ += " AND dept_id = ?"
		sumArgs = append(sumArgs, deptIdParam)
	}
	if shiftCodeParam != "" {
		sumQ += " AND shift_code = ?"
		sumArgs = append(sumArgs, shiftCodeParam)
	}
	if statusParam != nil {
		if *statusParam == -1 {
			sumQ += " AND status IN (1, 2, 3, 4, 5, 6)"
		} else {
			sumQ += " AND status = ?"
			sumArgs = append(sumArgs, *statusParam)
		}
	}
	sumQ += " ORDER BY attendance_date DESC, employee_no ASC"

	sumRows, err := h.store.ReadDB.QueryContext(c.Request.Context(), sumQ, sumArgs...)
	if err != nil {
		c.JSON(500, gin.H{"code": 500, "msg": "查询考勤日统计失败: " + err.Error()})
		return
	}
	defer sumRows.Close()

	var summaryList []*ExportDailySummary
	summaryMap := make(map[string]*ExportDailySummary)

	for sumRows.Next() {
		var s ExportDailySummary
		var cIn, cOut, modTime db.NullLocalTime
		var manualInt int
		if err := sumRows.Scan(
			&s.ID, &s.AttendanceDate, &s.EmployeeNo, &s.EmployeeName, &s.FactoryName, &s.DeptName,
			&s.ShiftCode, &cIn, &cOut, &s.ClockInDevice, &s.ClockOutDevice,
			&s.ActualWorkHours, &s.Status, &s.LateMinutes, &s.EarlyMinutes, &manualInt,
			&s.ModifyReason, &s.ModifyUser, &modTime,
		); err == nil {
			s.IsManualModified = manualInt != 0
			s.ClockInTime = sql.NullTime{Time: cIn.Time, Valid: cIn.Valid}
			s.ClockOutTime = sql.NullTime{Time: cOut.Time, Valid: cOut.Valid}
			s.ModifyTime = sql.NullTime{Time: modTime.Time, Valid: modTime.Valid}
			summaryList = append(summaryList, &s)
			fac := s.FactoryName
			if fac == "" {
				fac = "新和厂区"
			}
			if strings.Contains(fac, "鳌头") {
				fac = "鳌头厂区"
			} else {
				fac = "新和厂区"
			}
			summaryMap[fmt.Sprintf("%s_%s_%s", s.EmployeeNo, fac, s.AttendanceDate)] = &s
			if _, exists := summaryMap[fmt.Sprintf("%s_%s", s.EmployeeNo, s.AttendanceDate)]; !exists {
				summaryMap[fmt.Sprintf("%s_%s", s.EmployeeNo, s.AttendanceDate)] = &s
			}
		}
	}

	// 构建姓名与入职日期映射表
	empNameMap := make(map[string]string)
	empEntryDateMap := make(map[string]time.Time)
	for _, emp := range allActive {
		fac := "新和厂区"
		if strings.Contains(emp.FactoryName, "鳌头") {
			fac = "鳌头厂区"
		}
		empNameMap[emp.EmployeeNo+"_"+fac] = emp.Name
		if _, exists := empNameMap[emp.EmployeeNo]; !exists {
			empNameMap[emp.EmployeeNo] = emp.Name
		}
		if emp.EntryDate != nil {
			empEntryDateMap[emp.EmployeeNo+"_"+fac] = *emp.EntryDate
		}
	}
	for _, emp := range allResigned {
		fac := "新和厂区"
		if strings.Contains(emp.FactoryName, "鳌头") {
			fac = "鳌头厂区"
		}
		if _, exists := empNameMap[emp.EmployeeNo+"_"+fac]; !exists {
			empNameMap[emp.EmployeeNo+"_"+fac] = emp.Name
		}
		if _, exists := empNameMap[emp.EmployeeNo]; !exists {
			empNameMap[emp.EmployeeNo] = emp.Name
		}
		if emp.EntryDate != nil {
			if _, exists := empEntryDateMap[emp.EmployeeNo+"_"+fac]; !exists {
				empEntryDateMap[emp.EmployeeNo+"_"+fac] = *emp.EntryDate
			}
		}
	}

	// 过滤明细中飞书打卡人员以及前置锚点日 (startDate - 1)，仅在 summaryList 中保留前日夜班索引给 Sheet2
	var filteredSummaryList []*ExportDailySummary
	for _, s := range summaryList {
		if s.AttendanceDate < startDateStr {
			continue
		}
		if strings.Contains(s.DeptName, "飞书") {
			continue
		}
		filteredSummaryList = append(filteredSummaryList, s)
	}

	// 4. 构建 POI 规范工作簿
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	styles, err := initExcelStyles(f)
	if err != nil {
		c.JSON(500, gin.H{"code": 500, "msg": "初始化样式失败: " + err.Error()})
		return
	}

	// Sheet 1: 考勤月度矩阵表
	factoryTag := factoryNameParam
	matrixSheetTitle := "在职人员考勤表"
	if startDate.Year() == endDate.Year() && startDate.Month() == endDate.Month() {
		matrixSheetTitle = fmt.Sprintf("%d月考勤", int(startDate.Month()))
	}
	_ = f.SetSheetName("Sheet1", matrixSheetTitle)

	// 列宽设置
	_ = f.SetColWidth(matrixSheetTitle, "A", "A", 6.5)
	_ = f.SetColWidth(matrixSheetTitle, "B", "B", 8.5)
	_ = f.SetColWidth(matrixSheetTitle, "C", "C", 8.5)
	_ = f.SetColWidth(matrixSheetTitle, "D", "D", 15.0)
	_ = f.SetColWidth(matrixSheetTitle, "E", "E", 12.0)
	dayStartColName, _ := excelize.ColumnNumberToName(6)
	dayEndColName, _ := excelize.ColumnNumberToName(5 + dayCount)
	_ = f.SetColWidth(matrixSheetTitle, dayStartColName, dayEndColName, 6.8)

	cWorkdays, _ := excelize.ColumnNumberToName(6 + dayCount)
	cWDay, _ := excelize.ColumnNumberToName(7 + dayCount)
	cWeDay, _ := excelize.ColumnNumberToName(8 + dayCount)
	cWNight, _ := excelize.ColumnNumberToName(9 + dayCount)
	cWeNight, _ := excelize.ColumnNumberToName(10 + dayCount)
	cSign, _ := excelize.ColumnNumberToName(11 + dayCount)
	cEntry, _ := excelize.ColumnNumberToName(12 + dayCount)
	cMissIn, _ := excelize.ColumnNumberToName(13 + dayCount)

	_ = f.SetColWidth(matrixSheetTitle, cWorkdays, cWorkdays, 9.0)
	_ = f.SetColWidth(matrixSheetTitle, cWDay, cWDay, 9.5)
	_ = f.SetColWidth(matrixSheetTitle, cWeDay, cWeDay, 9.0)
	_ = f.SetColWidth(matrixSheetTitle, cWNight, cWNight, 9.5)
	_ = f.SetColWidth(matrixSheetTitle, cWeNight, cWeNight, 9.0)
	_ = f.SetColWidth(matrixSheetTitle, cSign, cSign, 14.0)
	_ = f.SetColWidth(matrixSheetTitle, cEntry, cEntry, 13.0)
	_ = f.SetColWidth(matrixSheetTitle, cMissIn, cMissIn, 10.0)

	dayRule, nightRule := resolveExporterShiftRules(c.Request.Context(), h.store, tenantID)
	leaveMap := loadApprovedLeaveMap(c.Request.Context(), h.store, tenantID, startDate, endDate, loc)

	currentRowIndex := 1
	currentRowIndex = renderEmployeeSection(
		f, matrixSheetTitle, styles, currentRowIndex,
		"在职人员", startDate, endDate, dateList, allActive, summaryMap, leaveMap, dayRule, nightRule, loc, false, factoryTag,
	)

	// 离职人员部分 (若有)
	if len(allResigned) > 0 {
		// 空行
		_ = f.SetRowHeight(matrixSheetTitle, currentRowIndex, 15.0)
		currentRowIndex++

		// 离职人员分割标识
		_ = f.SetRowHeight(matrixSheetTitle, currentRowIndex, 20.0)
		sepCell, _ := excelize.CoordinatesToCellName(4, currentRowIndex)
		_ = f.SetCellValue(matrixSheetTitle, sepCell, "当月离职人员")
		_ = f.SetCellStyle(matrixSheetTitle, sepCell, sepCell, styles.SectionTagStyle)
		currentRowIndex++

		currentRowIndex = renderEmployeeSection(
			f, matrixSheetTitle, styles, currentRowIndex,
			"离职人员", startDate, endDate, dateList, allResigned, summaryMap, leaveMap, dayRule, nightRule, loc, true, factoryTag,
		)
	}

	// Sheet 2: 出勤逐日流水明细 (提供审计与追溯)
	rawStart := startDate.AddDate(0, 0, -1)
	rawEnd := endDate.AddDate(0, 0, 1)
	rawQ := `SELECT employee_no, factory_name, punch_time
             FROM attendance_raw_record
             WHERE tenant_id = ? AND deleted = 0
               AND punch_time >= ? AND punch_time <= ?`
	rawArgs := []interface{}{
		tenantID,
		rawStart.Format("2006-01-02") + " 00:00:00",
		rawEnd.Format("2006-01-02") + " 23:59:59",
	}
	if factoryNameParam != "" {
		facTrim := strings.ReplaceAll(factoryNameParam, "厂区", "")
		rawQ += " AND (factory_name LIKE ? OR factory_name LIKE ?)"
		rawArgs = append(rawArgs, "%"+factoryNameParam+"%", "%"+facTrim+"%")
	}
	rawQ += " ORDER BY employee_no, punch_time ASC"

	rawRows, err := h.store.ReadDB.QueryContext(c.Request.Context(), rawQ, rawArgs...)
	rawPunchMap := make(map[string][]ExportRawPunch)
	if err == nil {
		defer rawRows.Close()
		for rawRows.Next() {
			var rp ExportRawPunch
			var pt db.LocalTime
			if err := rawRows.Scan(&rp.EmployeeNo, &rp.FactoryName, &pt); err == nil {
				rp.PunchTime = pt.Time
				rawPunchMap[rp.EmployeeNo] = append(rawPunchMap[rp.EmployeeNo], rp)
			}
		}
	}

	detailSheetName := "出勤逐日流水明细"
	_, _ = f.NewSheet(detailSheetName)
	buildDetailSheet(f, detailSheetName, styles, filteredSummaryList, rawPunchMap, empNameMap, loc)

	// 5. 输出响应流
	var fileName string
	if startDate.Year() == endDate.Year() && startDate.Month() == endDate.Month() {
		fileName = fmt.Sprintf("广州耀威%s%d年%d月员工考勤表.xlsx", factoryTag, startDate.Year(), int(startDate.Month()))
	} else {
		fileName = fmt.Sprintf("广州耀威%s%s至%s员工考勤表.xlsx", factoryTag, startDate.Format("2006-01-02"), endDate.Format("2006-01-02"))
	}

	c.Header("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet;charset=UTF-8")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%s; filename*=utf-8''%s", url.PathEscape(fileName), url.PathEscape(fileName)))

	_ = f.Write(c.Writer)
}
