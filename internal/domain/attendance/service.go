package attendance

import (
	"context"
	"fmt"
	"time"
)

// Service 考勤应用服务
type Service struct {
	empRepo   EmployeeRepository
	punchRepo PunchRepository
	sumRepo   SummaryRepository
	ruleRepo  ShiftRuleRepository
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

	// 3. 内存聚合加速：单次全量拉取全时间段流水 (startDate 00:00 至 endDate+1 23:59:59)
	fetchStart := req.StartDate
	fetchEnd := req.EndDate.Add(48 * time.Hour) // 包含跨天打卡缓冲
	allPunches, err := s.punchRepo.BatchGetPunchesByRange(ctx, req.TenantID, fetchStart, fetchEnd)
	if err != nil {
		return nil, fmt.Errorf("failed to batch get punches: %w", err)
	}

	// 按 key: "factoryName:employeeNo" 组织在内存 map 中
	punchMap := make(map[string][]RawPunch)
	for _, p := range allPunches {
		key := fmt.Sprintf("%s:%s", p.FactoryName, p.EmployeeNo)
		punchMap[key] = append(punchMap[key], p)
	}

	// 4. 执行状态机跑批计算
	var calculatedSummaries []DailySummary
	summaryMap := make(map[string]*DailySummary, len(employees))
	daysCount := 0

	for cur := req.StartDate; !cur.After(req.EndDate); cur = cur.AddDate(0, 0, 1) {
		daysCount++
		prevDate := cur.AddDate(0, 0, -1)
		prevDateStr := prevDate.Format("2006-01-02")
		curDateStr := cur.Format("2006-01-02")

		for _, emp := range employees {
			key := fmt.Sprintf("%s:%s", emp.FactoryName, emp.EmployeeNo)
			empPunches := punchMap[key]

			// 优先取本次循环前一日刚算出的汇总，首日才回表查 prevDate
			prevKey := fmt.Sprintf("%s:%s", key, prevDateStr)
			prevSummary, ok := summaryMap[prevKey]
			if !ok {
				prevSummary, _ = s.sumRepo.GetSummary(ctx, req.TenantID, prevDate, emp.EmployeeNo, emp.FactoryName)
			}

			// 执行领域状态机运算 (纯内存，微秒级)
			summary := calc.CalculateEmployeeDay(emp, cur, empPunches, prevSummary)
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
