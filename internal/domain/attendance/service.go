package attendance

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Service 考勤应用服务
type Service struct {
	empRepo        EmployeeRepository
	punchRepo      PunchRepository
	sumRepo        SummaryRepository
	ruleRepo       ShiftRuleRepository
	leaveRepo      LeaveRepository
	monthCloseRepo MonthCloseRepository
}

// NewService 创建考勤应用服务
func NewService(
	empRepo EmployeeRepository,
	punchRepo PunchRepository,
	sumRepo SummaryRepository,
	ruleRepo ShiftRuleRepository,
) *Service {
	return &Service{
		empRepo:   empRepo,
		punchRepo: punchRepo,
		sumRepo:   sumRepo,
		ruleRepo:  ruleRepo,
	}
}

// SetLeaveRepo 注入已审批请假记录仓储（用于无打卡请假日自动消旷工）
func (s *Service) SetLeaveRepo(repo LeaveRepository) {
	s.leaveRepo = repo
}

// SetMonthCloseRepo 注入月结封档仓储（在重算阶段强制保护已月结数据不被覆盖）
func (s *Service) SetMonthCloseRepo(repo MonthCloseRepository) {
	s.monthCloseRepo = repo
}

func normalizeFactoryKey(factoryName string) string {
	f := strings.TrimSpace(factoryName)
	if strings.Contains(f, "鳌头") || strings.EqualFold(f, "AOTOU") {
		return "鳌头厂区"
	}
	if strings.Contains(f, "新和") || strings.EqualFold(f, "XINHE") {
		return "新和厂区"
	}
	return f
}

// Recalculate 批量执行考勤重算用例
func (s *Service) Recalculate(ctx context.Context, req RecalculateRequest) (*RecalculateResult, error) {
	startTime := time.Now()

	// 1. 获取班次规则
	dayRule, nightRule, err := s.ruleRepo.GetRules(ctx, req.TenantID)
	if err != nil {
		dayRule = DefaultDayShiftRule
		nightRule = DefaultNightShiftRule
	}
	calc := NewCalculator(dayRule, nightRule)

	// 2. 获取待计算员工清单
	var employees []Employee
	if req.EmployeeNo != "" {
		emp, err := s.empRepo.GetEmployeeByNo(ctx, req.TenantID, req.EmployeeNo, req.FactoryName)
		if err != nil {
			return nil, fmt.Errorf("failed to get employee %s: %w", req.EmployeeNo, err)
		}
		if emp != nil {
			employees = append(employees, *emp)
		}
	} else {
		emps, err := s.empRepo.GetActiveEmployees(ctx, req.TenantID, req.FactoryName)
		if err != nil {
			return nil, fmt.Errorf("failed to get active employees: %w", err)
		}
		employees = emps
	}

	if len(employees) == 0 {
		return &RecalculateResult{
			Message:     "No active employees found",
			ElapsedTime: time.Since(startTime),
		}, nil
	}

	// 3. 内存聚合加速：按范围拉取原始打卡流水
	fetchStart := req.StartDate
	fetchEnd := req.EndDate.Add(48 * time.Hour) // 包含跨天打卡缓冲
	var allPunches []RawPunch
	if req.EmployeeNo != "" {
		allPunches, err = s.punchRepo.GetPunchesByEmployeeAndRange(ctx, req.TenantID, req.EmployeeNo, req.FactoryName, fetchStart, fetchEnd)
	} else {
		allPunches, err = s.punchRepo.BatchGetPunchesByRange(ctx, req.TenantID, fetchStart, fetchEnd)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to batch get punches: %w", err)
	}

	// 按 key: "factoryName:employeeNo" 组织在内存 map 中
	punchMap := make(map[string][]RawPunch)
	for _, p := range allPunches {
		key := fmt.Sprintf("%s:%s", p.FactoryName, p.EmployeeNo)
		punchMap[key] = append(punchMap[key], p)
	}

	// 查询区间内已月结封档的 (factory|YYYY-MM) 集合，严禁后台补拉/防抖重算覆写已封档数据
	var closedMonths map[string]bool
	if s.monthCloseRepo != nil {
		startYM := req.StartDate.In(shanghaiLoc).Format("2006-01")
		endYM := req.EndDate.In(shanghaiLoc).Format("2006-01")
		if cm, cmErr := s.monthCloseRepo.ListClosedMonths(ctx, req.TenantID, startYM, endYM); cmErr == nil {
			closedMonths = cm
		}
	}

	// 可选加载已审批请假记录，用于无打卡请假日自动标记为请假（StatusLeave）而非旷工
	leaveMap := make(map[string][]LeaveRecord)
	if s.leaveRepo != nil {
		if leaves, lErr := s.leaveRepo.BatchGetApprovedLeavesByRange(ctx, req.TenantID, req.StartDate, req.EndDate.Add(24*time.Hour)); lErr == nil {
			for _, lv := range leaves {
				key := fmt.Sprintf("%s:%s", lv.FactoryName, lv.EmployeeNo)
				leaveMap[key] = append(leaveMap[key], lv)
			}
		}
	}

	// 4. 执行状态机跑批计算
	var calculatedSummaries []DailySummary
	summaryMap := make(map[string]*DailySummary, len(employees))
	daysCount := 0

	for cur := req.StartDate; !cur.After(req.EndDate); cur = cur.AddDate(0, 0, 1) {
		daysCount++
		curLocal := cur.In(shanghaiLoc)
		prevDate := curLocal.AddDate(0, 0, -1)
		prevDateStr := prevDate.Format("2006-01-02")
		curDateStr := curLocal.Format("2006-01-02")
		curYM := curLocal.Format("2006-01")

		for _, emp := range employees {
			key := fmt.Sprintf("%s:%s", emp.FactoryName, emp.EmployeeNo)

			// 保护已封档月份：跳过覆盖写入，并加载库内既有汇总供次日跨天夜班上下文参考
			if len(closedMonths) > 0 && closedMonths[normalizeFactoryKey(emp.FactoryName)+"|"+curYM] {
				if existingClosed, _ := s.sumRepo.GetSummary(ctx, req.TenantID, curLocal, emp.EmployeeNo, emp.FactoryName); existingClosed != nil {
					summaryMap[fmt.Sprintf("%s:%s", key, curDateStr)] = existingClosed
				}
				continue
			}

			empPunches := punchMap[key]

			// 优先取本次循环前一日刚算出的汇总，首日才回表查 prevDate
			prevKey := fmt.Sprintf("%s:%s", key, prevDateStr)
			prevSummary, ok := summaryMap[prevKey]
			if !ok {
				prevSummary, _ = s.sumRepo.GetSummary(ctx, req.TenantID, prevDate, emp.EmployeeNo, emp.FactoryName)
			}

			// 若当日在库中已被人工修正 (is_manual_modified = 1)，保留人工修正结果给次日上下文使用
			if curExisting, _ := s.sumRepo.GetSummary(ctx, req.TenantID, curLocal, emp.EmployeeNo, emp.FactoryName); curExisting != nil && curExisting.IsManualModified {
				summaryMap[fmt.Sprintf("%s:%s", key, curDateStr)] = curExisting
				continue
			}

			// 执行领域状态机运算 (纯内存，微秒级)
			summary := calc.CalculateEmployeeDay(emp, curLocal, empPunches, prevSummary)
			if summary.Status == StatusAbsent {
				if empLeaves := leaveMap[key]; len(empLeaves) > 0 {
					dayStart := time.Date(curLocal.Year(), curLocal.Month(), curLocal.Day(), 0, 0, 0, 0, shanghaiLoc)
					dayEnd := time.Date(curLocal.Year(), curLocal.Month(), curLocal.Day(), 23, 59, 59, 0, shanghaiLoc)
					for _, lv := range empLeaves {
						if !lv.EndTime.Before(dayStart) && !lv.StartTime.After(dayEnd) {
							summary.Status = StatusLeave
							break
						}
					}
				}
			}
			summaryCopy := summary
			summaryMap[fmt.Sprintf("%s:%s", key, curDateStr)] = &summaryCopy
			calculatedSummaries = append(calculatedSummaries, summary)
		}
	}

	// 5. 批量持久化 (Batch Upsert)
	if len(calculatedSummaries) > 0 {
		if err := s.sumRepo.BatchSaveSummaries(ctx, calculatedSummaries); err != nil {
			return nil, fmt.Errorf("failed to batch save summaries: %w", err)
		}
	}

	elapsed := time.Since(startTime)
	return &RecalculateResult{
		ProcessedEmployees: len(employees),
		CalculatedDays:     daysCount,
		SavedRecords:       len(calculatedSummaries),
		ElapsedTime:        elapsed,
		Message: fmt.Sprintf("Successfully processed %d employees across %d days (%d records) in %v",
			len(employees), daysCount, len(calculatedSummaries), elapsed),
	}, nil
}
