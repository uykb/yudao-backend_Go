package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"yw-attendance-engine/internal/domain/attendance"
)

// PGAttendanceRepo PostgreSQL (pgx) 高性能仓储适配器实现
type PGAttendanceRepo struct {
	db *sql.DB
}

// NewPGAttendanceRepo 创建 PostgreSQL 考勤仓储适配器
func NewPGAttendanceRepo(db *sql.DB) *PGAttendanceRepo {
	return &PGAttendanceRepo{db: db}
}

// GetActiveEmployees 查询在职员工清单
func (r *PGAttendanceRepo) GetActiveEmployees(ctx context.Context, tenantID int64, factoryName string) ([]attendance.Employee, error) {
	query := `SELECT id, tenant_id, employee_no, name, factory_name, dept_id, dept_name, card_number, status, entry_date
              FROM attendance_employee 
              WHERE tenant_id = $1 AND deleted = false AND status = 0`
	var args []interface{}
	args = append(args, tenantID)

	if factoryName != "" {
		query += " AND factory_name = $2"
		args = append(args, factoryName)
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var emps []attendance.Employee
	for rows.Next() {
		var e attendance.Employee
		var entryDate sql.NullTime
		var deptID sql.NullInt64
		var deptName, cardNo sql.NullString

		if err := rows.Scan(&e.ID, &e.TenantID, &e.EmployeeNo, &e.Name, &e.FactoryName, &deptID, &deptName, &cardNo, &e.Status, &entryDate); err != nil {
			return nil, err
		}
		if entryDate.Valid {
			e.EntryDate = &entryDate.Time
		}
		if deptID.Valid {
			e.DeptID = deptID.Int64
		}
		if deptName.Valid {
			e.DeptName = deptName.String
		}
		if cardNo.Valid {
			e.CardNumber = cardNo.String
		}
		emps = append(emps, e)
	}
	return emps, nil
}

// GetEmployeeByNo 按工号与厂区查询员工
func (r *PGAttendanceRepo) GetEmployeeByNo(ctx context.Context, tenantID int64, employeeNo, factoryName string) (*attendance.Employee, error) {
	query := `SELECT id, tenant_id, employee_no, name, factory_name, dept_id, dept_name, card_number, status, entry_date
              FROM attendance_employee 
              WHERE tenant_id = $1 AND deleted = false AND employee_no = $2`
	args := []interface{}{tenantID, employeeNo}
	if factoryName != "" {
		query += " AND factory_name = $3"
		args = append(args, factoryName)
	}
	query += " LIMIT 1"

	var e attendance.Employee
	var entryDate sql.NullTime
	var deptID sql.NullInt64
	var deptName, cardNo sql.NullString

	err := r.db.QueryRowContext(ctx, query, args...).Scan(
		&e.ID, &e.TenantID, &e.EmployeeNo, &e.Name, &e.FactoryName, &deptID, &deptName, &cardNo, &e.Status, &entryDate,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if entryDate.Valid {
		e.EntryDate = &entryDate.Time
	}
	if deptID.Valid {
		e.DeptID = deptID.Int64
	}
	if deptName.Valid {
		e.DeptName = deptName.String
	}
	if cardNo.Valid {
		e.CardNumber = cardNo.String
	}
	return &e, nil
}

// GetPunchesByEmployeeAndRange 获取单个员工在指定时段的打卡
func (r *PGAttendanceRepo) GetPunchesByEmployeeAndRange(ctx context.Context, tenantID int64, employeeNo, factoryName string, start, end time.Time) ([]attendance.RawPunch, error) {
	query := `SELECT id, tenant_id, employee_no, employee_name, factory_name, card_number, punch_time, device_sn
              FROM attendance_raw_record
              WHERE tenant_id = $1 AND deleted = false AND employee_no = $2 AND factory_name = $3
                AND punch_time >= $4 AND punch_time <= $5
              ORDER BY punch_time ASC`
	rows, err := r.db.QueryContext(ctx, query, tenantID, employeeNo, factoryName, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []attendance.RawPunch
	for rows.Next() {
		var p attendance.RawPunch
		var empNo, empName, cardNo sql.NullString
		if err := rows.Scan(&p.ID, &p.TenantID, &empNo, &empName, &p.FactoryName, &cardNo, &p.PunchTime, &p.DeviceSN); err != nil {
			return nil, err
		}
		if empNo.Valid {
			p.EmployeeNo = empNo.String
		}
		if empName.Valid {
			p.EmployeeName = empName.String
		}
		if cardNo.Valid {
			p.CardNumber = cardNo.String
		}
		list = append(list, p)
	}
	return list, nil
}

// BatchGetPunchesByRange 高吞吐单次批量获取全厂打卡记录
func (r *PGAttendanceRepo) BatchGetPunchesByRange(ctx context.Context, tenantID int64, start, end time.Time) ([]attendance.RawPunch, error) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	startStr := start.In(loc).Format("2006-01-02 15:04:05")
	endStr := end.In(loc).Format("2006-01-02 15:04:05")

	query := `SELECT id, tenant_id, employee_no, employee_name, factory_name, card_number, punch_time, device_sn
              FROM attendance_raw_record
              WHERE tenant_id = $1 AND deleted = false 
                AND employee_no IS NOT NULL AND employee_no != ''
                AND punch_time >= $2::timestamp AND punch_time <= $3::timestamp
              ORDER BY punch_time ASC`
	rows, err := r.db.QueryContext(ctx, query, tenantID, startStr, endStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []attendance.RawPunch
	for rows.Next() {
		var p attendance.RawPunch
		var empNo, empName, cardNo sql.NullString
		if err := rows.Scan(&p.ID, &p.TenantID, &empNo, &empName, &p.FactoryName, &cardNo, &p.PunchTime, &p.DeviceSN); err != nil {
			return nil, err
		}
		if empNo.Valid {
			p.EmployeeNo = empNo.String
		}
		if empName.Valid {
			p.EmployeeName = empName.String
		}
		if cardNo.Valid {
			p.CardNumber = cardNo.String
		}
		// 锚定打卡时间到 Asia/Shanghai 业务时区
		pt := p.PunchTime
		p.PunchTime = time.Date(pt.Year(), pt.Month(), pt.Day(), pt.Hour(), pt.Minute(), pt.Second(), pt.Nanosecond(), loc)
		list = append(list, p)
	}
	return list, nil
}

// GetSummary 获取单日汇总
func (r *PGAttendanceRepo) GetSummary(ctx context.Context, tenantID int64, date time.Time, employeeNo, factoryName string) (*attendance.DailySummary, error) {
	dateStr := date.Format("2006-01-02")
	query := `SELECT id, tenant_id, attendance_date::text, employee_no, employee_name, factory_name, dept_id, dept_name,
                     shift_code, clock_in_time, clock_out_time, clock_in_device, clock_out_device,
                     actual_work_hours, status, late_minutes, early_minutes, is_manual_modified
              FROM attendance_daily_summary
              WHERE tenant_id = $1 AND deleted = false AND attendance_date = $2::date AND employee_no = $3 AND factory_name = $4
              LIMIT 1`

	var s attendance.DailySummary
	var clockIn, clockOut sql.NullTime
	var inDev, outDev, deptName sql.NullString
	var deptID sql.NullInt64

	err := r.db.QueryRowContext(ctx, query, tenantID, dateStr, employeeNo, factoryName).Scan(
		&s.ID, &s.TenantID, &s.AttendanceDate, &s.EmployeeNo, &s.EmployeeName, &s.FactoryName, &deptID, &deptName,
		&s.ShiftCode, &clockIn, &clockOut, &inDev, &outDev,
		&s.ActualWorkHours, &s.Status, &s.LateMinutes, &s.EarlyMinutes, &s.IsManualModified,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if clockIn.Valid {
		s.ClockInTime = &clockIn.Time
	}
	if clockOut.Valid {
		s.ClockOutTime = &clockOut.Time
	}
	if inDev.Valid {
		s.ClockInDevice = inDev.String
	}
	if outDev.Valid {
		s.ClockOutDevice = outDev.String
	}
	if deptID.Valid {
		s.DeptID = deptID.Int64
	}
	if deptName.Valid {
		s.DeptName = deptName.String
	}
	return &s, nil
}

// BatchSaveSummaries 批量 ON CONFLICT DO UPDATE 写入汇总表
func (r *PGAttendanceRepo) BatchSaveSummaries(ctx context.Context, summaries []attendance.DailySummary) error {
	if len(summaries) == 0 {
		return nil
	}

	batchSize := 200
	for i := 0; i < len(summaries); i += batchSize {
		end := i + batchSize
		if end > len(summaries) {
			end = len(summaries)
		}
		batch := summaries[i:end]

		var valueStrings []string
		var valueArgs []interface{}
		argIdx := 1

		loc, _ := time.LoadLocation("Asia/Shanghai")
		if loc == nil {
			loc = time.FixedZone("CST", 8*3600)
		}

		for _, s := range batch {
			valueStrings = append(valueStrings, fmt.Sprintf(
				"($%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, false)",
				argIdx, argIdx+1, argIdx+2, argIdx+3, argIdx+4, argIdx+5, argIdx+6, argIdx+7, argIdx+8,
				argIdx+9, argIdx+10, argIdx+11, argIdx+12, argIdx+13, argIdx+14, argIdx+15, argIdx+16,
			))
			argIdx += 17

			var clockInVal, clockOutVal interface{}
			if s.ClockInTime != nil {
				clockInVal = s.ClockInTime.In(loc).Format("2006-01-02 15:04:05")
			}
			if s.ClockOutTime != nil {
				clockOutVal = s.ClockOutTime.In(loc).Format("2006-01-02 15:04:05")
			}

			valueArgs = append(valueArgs,
				s.TenantID, s.AttendanceDate, s.EmployeeNo, s.EmployeeName, s.FactoryName, s.DeptID, s.DeptName,
				s.ShiftCode, clockInVal, clockOutVal, s.ClockInDevice, s.ClockOutDevice,
				s.ActualWorkHours, s.Status, s.LateMinutes, s.EarlyMinutes, s.IsManualModified,
			)
		}

		query := fmt.Sprintf(`INSERT INTO attendance_daily_summary 
            (tenant_id, attendance_date, employee_no, employee_name, factory_name, dept_id, dept_name,
             shift_code, clock_in_time, clock_out_time, clock_in_device, clock_out_device,
             actual_work_hours, status, late_minutes, early_minutes, is_manual_modified, deleted)
            VALUES %s
            ON CONFLICT (tenant_id, attendance_date, employee_no, factory_name) DO UPDATE SET
             shift_code = EXCLUDED.shift_code,
             clock_in_time = EXCLUDED.clock_in_time,
             clock_out_time = EXCLUDED.clock_out_time,
             clock_in_device = EXCLUDED.clock_in_device,
             clock_out_device = EXCLUDED.clock_out_device,
             actual_work_hours = EXCLUDED.actual_work_hours,
             status = EXCLUDED.status,
             late_minutes = EXCLUDED.late_minutes,
             early_minutes = EXCLUDED.early_minutes,
             update_time = NOW()
            WHERE attendance_daily_summary.is_manual_modified = false`, strings.Join(valueStrings, ","))

		if _, err := r.db.ExecContext(ctx, query, valueArgs...); err != nil {
			return err
		}
	}
	return nil
}

// GetRules 获取班次配置规则
func (r *PGAttendanceRepo) GetRules(ctx context.Context, tenantID int64) (attendance.ShiftRule, attendance.ShiftRule, error) {
	dayRule := attendance.DefaultDayShiftRule
	nightRule := attendance.DefaultNightShiftRule

	rows, err := r.db.QueryContext(ctx, `SELECT shift_code, shift_name, start_time::text, end_time::text, is_cross_day, 
                                                 late_tolerance_minutes, early_tolerance_minutes, standard_work_hours
                                          FROM attendance_shift_rule WHERE tenant_id = $1 AND deleted = false`, tenantID)
	if err != nil {
		return dayRule, nightRule, err
	}
	defer rows.Close()

	for rows.Next() {
		var code, name, start, end string
		var crossDay bool
		var lateTol, earlyTol int
		var stdHours float64
		if err := rows.Scan(&code, &name, &start, &end, &crossDay, &lateTol, &earlyTol, &stdHours); err == nil {
			if code == string(attendance.ShiftDay) {
				dayRule.ShiftName = name
				dayRule.StartTime = start
				dayRule.EndTime = end
				dayRule.IsCrossDay = crossDay
				dayRule.LateTolerance = lateTol
				dayRule.EarlyTolerance = earlyTol
				dayRule.StandardWorkHours = stdHours
			} else if code == string(attendance.ShiftNight) {
				nightRule.ShiftName = name
				nightRule.StartTime = start
				nightRule.EndTime = end
				nightRule.IsCrossDay = crossDay
				nightRule.LateTolerance = lateTol
				nightRule.EarlyTolerance = earlyTol
				nightRule.StandardWorkHours = stdHours
			}
		}
	}
	return dayRule, nightRule, nil
}
