package attendance

import (
	"context"
	"time"
)

// RecalculateRequest 重算请求参数
type RecalculateRequest struct {
	TenantID    int64     `json:"tenant_id"`
	StartDate   time.Time `json:"start_date"`
	EndDate     time.Time `json:"end_date"`
	EmployeeNo  string    `json:"employee_no"`
	FactoryName string    `json:"factory_name"`
}

// RecalculateResult 重算执行结果
type RecalculateResult struct {
	ProcessedEmployees int           `json:"processed_employees"`
	CalculatedDays     int           `json:"calculated_days"`
	SavedRecords       int           `json:"saved_records"`
	ElapsedTime        time.Duration `json:"elapsed_time"`
	Message            string        `json:"message"`
}

// UseCase 考勤核心业务用例端口
type UseCase interface {
	Recalculate(ctx context.Context, req RecalculateRequest) (*RecalculateResult, error)
}

// EmployeeRepository 员工档案仓储端口
type EmployeeRepository interface {
	GetActiveEmployees(ctx context.Context, tenantID int64, factoryName string) ([]Employee, error)
	GetEmployeeByNo(ctx context.Context, tenantID int64, employeeNo, factoryName string) (*Employee, error)
}

// PunchRepository 原始打卡流水仓储端口
type PunchRepository interface {
	GetPunchesByEmployeeAndRange(ctx context.Context, tenantID int64, employeeNo, factoryName string, start, end time.Time) ([]RawPunch, error)
	BatchGetPunchesByRange(ctx context.Context, tenantID int64, start, end time.Time) ([]RawPunch, error)
}

// SummaryRepository 日汇总核算台账仓储端口
type SummaryRepository interface {
	GetSummary(ctx context.Context, tenantID int64, date time.Time, employeeNo, factoryName string) (*DailySummary, error)
	BatchSaveSummaries(ctx context.Context, summaries []DailySummary) error
}

// ShiftRuleRepository 班次规则仓储端口
type ShiftRuleRepository interface {
	GetRules(ctx context.Context, tenantID int64) (dayRule ShiftRule, nightRule ShiftRule, err error)
}

// LeaveRepository 已审批请假记录仓储端口
type LeaveRepository interface {
	BatchGetApprovedLeavesByRange(ctx context.Context, tenantID int64, start, end time.Time) ([]LeaveRecord, error)
}

// MonthCloseRepository 已封档月结记录仓储端口（用于领域层硬阻断已月结月份的重算覆写）
type MonthCloseRepository interface {
	ListClosedMonths(ctx context.Context, tenantID int64, startYM, endYM string) (map[string]bool, error)
}
