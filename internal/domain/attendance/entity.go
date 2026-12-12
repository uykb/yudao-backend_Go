package attendance

import (
	"time"
)

// ShiftCode 班次编码
type ShiftCode string

const (
	ShiftDay   ShiftCode = "DAY_SHIFT"
	ShiftNight ShiftCode = "NIGHT_SHIFT"
)

// 考勤状态定义 (与原 Yudao 状态字典及前端 index.vue 对齐)
const (
	StatusNormal       = 0 // 正常出勤
	StatusLate         = 1 // 迟到
	StatusEarly        = 2 // 早退
	StatusLateAndEarly = 3 // 迟到且早退
	StatusMissingIn    = 4 // 缺上班卡
	StatusMissingOut   = 5 // 缺下班卡
	StatusAbsent       = 6 // 旷工/无打卡
	StatusLeave        = 7 // 请假
	StatusRest         = 8 // 休息日
)

// Employee 员工考勤档案
type Employee struct {
	ID          int64      `json:"id"`
	TenantID    int64      `json:"tenant_id"`
	EmployeeNo  string     `json:"employee_no"`
	Name        string     `json:"name"`
	FactoryName string     `json:"factory_name"`
	DeptID      int64      `json:"dept_id"`
	DeptName    string     `json:"dept_name"`
	CardNumber  string     `json:"card_number"`
	Status      int        `json:"status"` // 0在职 1离职
	EntryDate   *time.Time `json:"entry_date"`
}

// MealBreak 就餐扣除时段
type MealBreak struct {
	StartTime string `json:"start_time"` // "12:00:00"
	EndTime   string `json:"end_time"`   // "12:30:00"
	IsNextDay bool   `json:"is_next_day"`
}

// ShiftRule 班次规则定义
type ShiftRule struct {
	ShiftCode           ShiftCode   `json:"shift_code"`
	ShiftName           string      `json:"shift_name"`
	StartTime           string      `json:"start_time"`              // "08:00:00"
	EndTime             string      `json:"end_time"`                // "20:00:00"
	IsCrossDay          bool        `json:"is_cross_day"`            // 是否跨天
	ClockInWindowStart  string      `json:"clock_in_window_start"`   // "06:30:00"
	ClockInWindowEnd    string      `json:"clock_in_window_end"`     // "10:00:00"
	ClockOutWindowStart string      `json:"clock_out_window_start"`  // "19:30:00"
	ClockOutWindowEnd   string      `json:"clock_out_window_end"`    // "22:30:00"
	LateTolerance       int         `json:"late_tolerance_minutes"`  // 迟到容差(分)
	EarlyTolerance      int         `json:"early_tolerance_minutes"` // 早退容差(分)
	StandardWorkHours   float64     `json:"standard_work_hours"`     // 白班11.0 / 晚班11.5
	MealBreaks          []MealBreak `json:"meal_breaks"`             // 就餐扣除时段
}

// RawPunch 海康原始打卡记录 (严格匹配 attendance_raw_record 表结构)
type RawPunch struct {
	ID                       int64      `json:"id"`
	TenantID                 int64      `json:"tenant_id"`
	EmployeeNo               string     `json:"employee_no"`
	EmployeeName             string     `json:"employee_name"`
	FactoryName              string     `json:"factory_name"`
	CardNumber               string     `json:"card_number"`
	PunchTime                time.Time  `json:"punch_time"`
	RawPunchTime             *time.Time `json:"raw_punch_time,omitempty"`
	CalibrationOffsetSeconds int        `json:"calibration_offset_seconds"`
	DeviceSN                 string     `json:"device_sn"`
}

// DailySummary 日考勤核算结果 (严格匹配 attendance_daily_summary 表结构)
type DailySummary struct {
	ID               int64      `json:"id"`
	TenantID         int64      `json:"tenant_id"`
	AttendanceDate   string     `json:"attendance_date"` // YYYY-MM-DD
	EmployeeNo       string     `json:"employee_no"`
	EmployeeName     string     `json:"employee_name"`
	FactoryName      string     `json:"factory_name"`
	DeptID           int64      `json:"dept_id"`
	DeptName         string     `json:"dept_name"`
	ShiftCode        string     `json:"shift_code"`
	ClockInTime      *time.Time `json:"clock_in_time"`
	ClockOutTime     *time.Time `json:"clock_out_time"`
	ClockInDevice    string     `json:"clock_in_device"`
	ClockOutDevice   string     `json:"clock_out_device"`
	ActualWorkHours  float64    `json:"actual_work_hours"`
	Status           int        `json:"status"`
	LateMinutes      int        `json:"late_minutes"`
	EarlyMinutes     int        `json:"early_minutes"`
	IsManualModified bool       `json:"is_manual_modified"`
}

// LeaveRecord 已审批通过的考勤请假记录
type LeaveRecord struct {
	EmployeeNo  string    `json:"employee_no"`
	FactoryName string    `json:"factory_name"`
	StartTime   time.Time `json:"start_time"`
	EndTime     time.Time `json:"end_time"`
	LeaveHours  float64   `json:"leave_hours"`
}
