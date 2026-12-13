package attendance

import (
	"fmt"
	"math"
	"sort"
	"time"
)

var shanghaiLoc = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil || loc == nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}()

// Calculator 考勤状态机与核算引擎
type Calculator struct {
	DayRule   ShiftRule
	NightRule ShiftRule
}

// NewCalculator 创建考勤计算器
func NewCalculator(dayRule, nightRule ShiftRule) *Calculator {
	return &Calculator{
		DayRule:   dayRule,
		NightRule: nightRule,
	}
}

// CalculateEmployeeDay 执行单个员工在指定日期的状态机计算
func (c *Calculator) CalculateEmployeeDay(
	emp Employee,
	targetDate time.Time,
	punches []RawPunch,
	prevSummary *DailySummary,
) DailySummary {
	loc := shanghaiLoc

	year, month, day := targetDate.In(loc).Date()
	dateStr := fmt.Sprintf("%04d-%02d-%02d", year, month, day)

	dayStart := time.Date(year, month, day, 0, 0, 0, 0, loc)
	dayEnd := time.Date(year, month, day, 23, 59, 59, 999999999, loc)
	nextDay := dayStart.AddDate(0, 0, 1)
	nextYear, nextMonth, nextDayNum := nextDay.Date()
	nextDayEnd := dayEnd.Add(24 * time.Hour)

	// 1. 规范化所有打卡记录为业务时区 (Asia/Shanghai)
	// 无论数据库驱动 Scan 出来的位置是 UTC 还是本地，均将其按“年月日时分秒”重新锚定到 Asia/Shanghai
	var validPunches []RawPunch
	for _, p := range punches {
		pt := p.PunchTime
		ptInLoc := time.Date(pt.Year(), pt.Month(), pt.Day(), pt.Hour(), pt.Minute(), pt.Second(), pt.Nanosecond(), loc)
		pCopy := p
		pCopy.PunchTime = ptInLoc

		if (pCopy.PunchTime.After(dayStart) || pCopy.PunchTime.Equal(dayStart)) &&
			(pCopy.PunchTime.Before(nextDayEnd) || pCopy.PunchTime.Equal(nextDayEnd)) {
			validPunches = append(validPunches, pCopy)
		}
	}

	// 按时间升序排序
	sort.Slice(validPunches, func(i, j int) bool {
		return validPunches[i].PunchTime.Before(validPunches[j].PunchTime)
	})

	// 2. 研判前一日是否为跨天晚班 (防止把前一日的下班卡误当成今日的上班卡)
	prevIsNight := false
	if prevSummary != nil {
		if prevSummary.ShiftCode == string(ShiftNight) &&
			(prevSummary.ClockInTime != nil || prevSummary.ClockOutTime != nil) {
			prevIsNight = true
		}
	}

	// 3. 统计目标日的打卡分布
	var daytimePunches []RawPunch     // 06:00 ~ 16:00 (白班上班及日间打卡)
	var eveningPunches []RawPunch     // 18:00 ~ 23:59:59 (晚班上班或白班下班打卡)
	var targetDatePunches []RawPunch
	var nextMorningPunches []RawPunch // targetDate+1 00:00 ~ 10:30 (晚班下班打卡)

	nextMorningCutoff := time.Date(nextYear, nextMonth, nextDayNum, 10, 30, 0, 0, loc)
	dayCutoffStart := time.Date(year, month, day, 6, 0, 0, 0, loc)
	dayCutoffEnd := time.Date(year, month, day, 16, 0, 0, 0, loc)
	eveCutoffStart := time.Date(year, month, day, 18, 0, 0, 0, loc)

	for _, p := range validPunches {
		pt := p.PunchTime
		// 收集当日打卡
		if pt.Year() == year && pt.Month() == month && pt.Day() == day {
			// 若前一日是夜班，且打卡发生在早晨 00:00~10:30，归属前一日下班卡，不列入当日主流水研判
			if prevIsNight && pt.Before(time.Date(year, month, day, 10, 30, 0, 0, loc)) {
				continue
			}
			targetDatePunches = append(targetDatePunches, p)
			if (pt.After(dayCutoffStart) || pt.Equal(dayCutoffStart)) && pt.Before(dayCutoffEnd) {
				daytimePunches = append(daytimePunches, p)
			}
			if pt.After(eveCutoffStart) || pt.Equal(eveCutoffStart) {
				eveningPunches = append(eveningPunches, p)
			}
		} else if pt.Year() == nextYear && pt.Month() == nextMonth && pt.Day() == nextDayNum {
			// 次日打卡 (用于晚班跨天匹配，跨月/跨年同样准确)
			if pt.Before(nextMorningCutoff) || pt.Equal(nextMorningCutoff) {
				nextMorningPunches = append(nextMorningPunches, p)
			}
		}
	}

	// 4. 研判班次类型：
	// 只有在【白天(06:00~16:00)完全没有打卡】且【傍晚(18:00后)有打卡】的情况下，才判定为晚班 (ShiftNight)
	// 若当日全天无打卡但次日凌晨(00:00~05:30)有打卡，或延续夜班排班且次日仅早间出厂+傍晚继续进厂，则判定为当日晚班(缺上班卡)，防止次日下班卡误算成次日白班引发连续班次错乱！
	shiftCode := ShiftDay
	shiftRule := c.DayRule

	if len(daytimePunches) == 0 && len(eveningPunches) > 0 {
		shiftCode = ShiftNight
		shiftRule = c.NightRule
	} else if len(daytimePunches) == 0 && len(eveningPunches) == 0 && len(nextMorningPunches) > 0 {
		hasPredawn := false
		predawnEnd := time.Date(nextYear, nextMonth, nextDayNum, 5, 30, 0, 0, loc)
		for _, p := range nextMorningPunches {
			if p.PunchTime.Before(predawnEnd) {
				hasPredawn = true
				break
			}
		}
		hasNextDayMidday := false
		hasNextDayEvening := false
		nextDayMidStart := time.Date(nextYear, nextMonth, nextDayNum, 10, 30, 0, 0, loc)
		nextDayMidEnd := time.Date(nextYear, nextMonth, nextDayNum, 16, 0, 0, 0, loc)
		nextDayEveStart := time.Date(nextYear, nextMonth, nextDayNum, 18, 0, 0, 0, loc)
		for _, p := range validPunches {
			pt := p.PunchTime
			if (pt.After(nextDayMidStart) || pt.Equal(nextDayMidStart)) && pt.Before(nextDayMidEnd) {
				hasNextDayMidday = true
			}
			if (pt.After(nextDayEveStart) || pt.Equal(nextDayEveStart)) && (pt.Before(nextDayEnd) || pt.Equal(nextDayEnd)) {
				hasNextDayEvening = true
			}
		}
		if hasPredawn || (prevIsNight && hasNextDayEvening && !hasNextDayMidday) {
			shiftCode = ShiftNight
			shiftRule = c.NightRule
		}
	}

	// 5. 寻找上班卡 (ClockIn) 与下班卡 (ClockOut)
	var clockIn *RawPunch
	var clockOut *RawPunch

	if shiftCode == ShiftDay {
		// 白班逻辑：
		// 上班卡：06:00 ~ 13:00 取最早打卡
		inWindowStart := time.Date(year, month, day, 6, 0, 0, 0, loc)
		inWindowEnd := time.Date(year, month, day, 13, 0, 0, 0, loc)
		// 下班卡：16:00 ~ 23:59:59 取最晚打卡
		outWindowStart := time.Date(year, month, day, 16, 0, 0, 0, loc)
		outWindowEnd := dayEnd

		for _, p := range targetDatePunches {
			pt := p.PunchTime
			if (pt.After(inWindowStart) || pt.Equal(inWindowStart)) && (pt.Before(inWindowEnd) || pt.Equal(inWindowEnd)) {
				if clockIn == nil || pt.Before(clockIn.PunchTime) {
					pCopy := p
					clockIn = &pCopy
				}
			}
			if (pt.After(outWindowStart) || pt.Equal(outWindowStart)) && (pt.Before(outWindowEnd) || pt.Equal(outWindowEnd)) {
				if clockOut == nil || pt.After(clockOut.PunchTime) {
					pCopy := p
					clockOut = &pCopy
				}
			}
		}
		// 兼容 16:00 前提前离厂的白班早退场景 (例如 12:10:20)，至少与上班卡间隔 30 分钟以防误判门禁连刷
		if clockOut == nil && clockIn != nil {
			for _, p := range targetDatePunches {
				pt := p.PunchTime
				if pt.Sub(clockIn.PunchTime) >= 30*time.Minute {
					if clockOut == nil || pt.After(clockOut.PunchTime) {
						pCopy := p
						clockOut = &pCopy
					}
				}
			}
		}
	} else {
		// 晚班跨天逻辑：
		// 上班卡：当日 18:00 ~ 23:59:59 取最早
		inWindowStart := time.Date(year, month, day, 18, 0, 0, 0, loc)
		inWindowEnd := dayEnd
		// 下班卡：次日 00:00 ~ 10:30 取最晚
		outWindowStart := time.Date(nextYear, nextMonth, nextDayNum, 0, 0, 0, 0, loc)
		outWindowEnd := nextMorningCutoff

		for _, p := range validPunches {
			pt := p.PunchTime
			if (pt.After(inWindowStart) || pt.Equal(inWindowStart)) && (pt.Before(inWindowEnd) || pt.Equal(inWindowEnd)) {
				if clockIn == nil || pt.Before(clockIn.PunchTime) {
					pCopy := p
					clockIn = &pCopy
				}
			}
			if (pt.After(outWindowStart) || pt.Equal(outWindowStart)) && (pt.Before(outWindowEnd) || pt.Equal(outWindowEnd)) {
				if clockOut == nil || pt.After(clockOut.PunchTime) {
					pCopy := p
					clockOut = &pCopy
				}
			}
		}
		// 兼容当日 22:30 后提前离厂且次日凌晨无卡的晚班早退场景 (至少与上班卡间隔 30 分钟以防门禁连刷)
		if clockOut == nil && clockIn != nil {
			lateNightOutStart := time.Date(year, month, day, 22, 30, 0, 0, loc)
			for _, p := range targetDatePunches {
				pt := p.PunchTime
				if (pt.After(lateNightOutStart) || pt.Equal(lateNightOutStart)) && pt.Sub(clockIn.PunchTime) >= 30*time.Minute {
					if clockOut == nil || pt.After(clockOut.PunchTime) {
						pCopy := p
						clockOut = &pCopy
					}
				}
			}
		}
	}

	summary := DailySummary{
		TenantID:       emp.TenantID,
		AttendanceDate: dateStr,
		EmployeeNo:     emp.EmployeeNo,
		EmployeeName:   emp.Name,
		FactoryName:    emp.FactoryName,
		DeptID:         emp.DeptID,
		DeptName:       emp.DeptName,
		ShiftCode:      string(shiftCode),
	}

	if clockIn != nil {
		summary.ClockInTime = &clockIn.PunchTime
		summary.ClockInDevice = clockIn.DeviceSN
	}
	if clockOut != nil {
		summary.ClockOutTime = &clockOut.PunchTime
		summary.ClockOutDevice = clockOut.DeviceSN
	}

	// 6. 核算工时与出勤状态
	c.evaluateStatusAndHours(&summary, shiftRule, targetDate, loc)

	return summary
}

// evaluateStatusAndHours 核算工时、迟到、早退与出勤状态
func (c *Calculator) evaluateStatusAndHours(
	s *DailySummary,
	rule ShiftRule,
	targetDate time.Time,
	loc *time.Location,
) {
	// 解析标准起止时间
	var stdStartTime time.Time
	var stdEndTime time.Time

	if rule.IsCrossDay {
		stdStartTime = parseTimeToDate(targetDate, rule.StartTime, loc)
		stdEndTime = parseTimeToDate(targetDate.AddDate(0, 0, 1), rule.EndTime, loc)
	} else {
		stdStartTime = parseTimeToDate(targetDate, rule.StartTime, loc)
		stdEndTime = parseTimeToDate(targetDate, rule.EndTime, loc)
	}

	s.LateMinutes = 0
	s.EarlyMinutes = 0

	if s.ClockInTime == nil && s.ClockOutTime == nil {
		s.Status = StatusAbsent // 6: 旷工/无打卡
		s.ActualWorkHours = 0.0
		return
	}

	if s.ClockInTime == nil && s.ClockOutTime != nil {
		s.Status = StatusMissingIn // 4: 缺上班卡
		s.ActualWorkHours = 0.0
		return
	}

	if s.ClockInTime != nil && s.ClockOutTime == nil {
		s.Status = StatusMissingOut // 5: 缺下班卡
		s.ActualWorkHours = 0.0
		return
	}

	// 计算迟到 (精确到分钟且满1分钟起算，按 ceil 向上取整至分钟)
	if secLate := int(s.ClockInTime.Sub(stdStartTime).Seconds()); secLate >= 60 {
		lateMin := int(math.Ceil(float64(secLate) / 60.0))
		if lateMin > rule.LateTolerance {
			s.LateMinutes = lateMin
		}
	}

	// 计算早退 (早于标准下班时间即向上取整至分钟，早退1秒也算1分钟)
	if secEarly := int(stdEndTime.Sub(*s.ClockOutTime).Seconds()); secEarly > 0 {
		earlyMin := int(math.Ceil(float64(secEarly) / 60.0))
		if earlyMin > rule.EarlyTolerance {
			s.EarlyMinutes = earlyMin
		}
	}

	// 双卡均存在，计算实际工时：
	// 1) 迟到、早退 1 分钟也按半小时向上取整扣减 (收敛有效出勤区间 [effStart, effEnd])
	effStart := stdStartTime
	if s.LateMinutes > 0 {
		penaltySteps := (s.LateMinutes + 29) / 30
		effStart = stdStartTime.Add(time.Duration(penaltySteps*30) * time.Minute)
	}
	effEnd := stdEndTime
	if s.EarlyMinutes > 0 {
		penaltySteps := (s.EarlyMinutes + 29) / 30
		effEnd = stdEndTime.Add(-time.Duration(penaltySteps*30) * time.Minute)
	}

	var hours float64
	if effEnd.After(effStart) {
		workDur := effEnd.Sub(effStart)
		// 2) 扣除与有效出勤区间重叠的就餐时间 (白班 12:00-12:30 + 18:00-18:30 共1h -> 11h; 晚班 00:00-00:30 0.5h -> 11.5h)
		mealBreaks := rule.MealBreaks
		if len(mealBreaks) == 0 {
			if rule.ShiftCode == ShiftNight {
				mealBreaks = DefaultNightShiftRule.MealBreaks
			} else {
				mealBreaks = DefaultDayShiftRule.MealBreaks
			}
		}
		for _, mb := range mealBreaks {
			mBase := targetDate
			if mb.IsNextDay {
				mBase = targetDate.AddDate(0, 0, 1)
			}
			mStart := parseTimeToDate(mBase, mb.StartTime, loc)
			mEnd := parseTimeToDate(mBase, mb.EndTime, loc)
			ovStart := effStart
			if mStart.After(ovStart) {
				ovStart = mStart
			}
			ovEnd := effEnd
			if mEnd.Before(ovEnd) {
				ovEnd = mEnd
			}
			if ovEnd.After(ovStart) {
				workDur -= ovEnd.Sub(ovStart)
			}
		}
		hours = math.Round(workDur.Hours()*10) / 10
		if hours < 0 {
			hours = 0
		}
	}
	s.ActualWorkHours = hours

	if s.LateMinutes > 0 && s.EarlyMinutes > 0 {
		s.Status = StatusLateAndEarly // 3
	} else if s.LateMinutes > 0 {
		s.Status = StatusLate // 1
	} else if s.EarlyMinutes > 0 {
		s.Status = StatusEarly // 2
	} else {
		s.Status = StatusNormal // 0
	}
}

func parseTimeToDate(date time.Time, timeStr string, loc *time.Location) time.Time {
	t, err := time.ParseInLocation("15:04:05", timeStr, loc)
	if err != nil {
		t, _ = time.ParseInLocation("15:04", timeStr, loc)
	}
	y, m, d := date.In(loc).Date()
	return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), 0, loc)
}
