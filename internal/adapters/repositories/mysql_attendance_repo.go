package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"yw-attendance-engine/internal/domain/attendance"
)

// MySQLAttendanceRepo MySQL/MariaDB 仓储适配器实现
type MySQLAttendanceRepo struct {
	db *sql.DB
}

// NewMySQLAttendanceRepo 创建 MySQL 仓储适配器
func NewMySQLAttendanceRepo(db *sql.DB) *MySQLAttendanceRepo {
	return &MySQLAttendanceRepo{db: db}
}

// GetActiveEmployees 查询在职员工清单
func (r *MySQLAttendanceRepo) GetActiveEmployees(ctx context.Context, tenantID int64, factoryName string) ([]attendance.Employee, error) {
	query := `SELECT id, tenant_id, employee_no, name, factory_name, dept_id, dept_name, card_number, status, entry_date
              FROM attendance_employee 
              WHERE tenant_id = ? AND deleted = 0 AND status = 0`
	var args []interface{}
	args = append(args, tenantID)

	if factoryName != "" {
		query += " AND factory_name = ?"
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
func (r *MySQLAttendanceRepo) GetEmployeeByNo(ctx context.Context, tenantID int64, employeeNo, factoryName string) (*attendance.Employee, error) {
	query := `SELECT id, tenant_id, employee_no, name, factory_name, dept_id, dept_name, card_number, status, entry_date
              FROM attendance_employee 
              WHERE tenant_id = ? AND deleted = 0 AND employee_no = ?`
	var args = []interface{}{tenantID, employeeNo}
	if factoryName != "" {
		query += " AND factory_name = ?"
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
func (r *MySQLAttendanceRepo) GetPunchesByEmployeeAndRange(ctx context.Context, tenantID int64, employeeNo, factoryName string, start, end time.Time) ([]attendance.RawPunch, error) {
	query := `SELECT id, tenant_id, employee_no, employee_name, factory_name, card_number, punch_time, device_sn
              FROM attendance_raw_record
              WHERE tenant_id = ? AND deleted = 0 AND employee_no = ? AND factory_name = ?
                AND punch_time >= ? AND punch_time <= ?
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

// BatchGetPunchesByRange 高吞吐单次批量获取全厂打卡记录 (过滤无工号异常打卡)
func (r *MySQLAttendanceRepo) BatchGetPunchesByRange(ctx context.Context, tenantID int64, start, end time.Time) ([]attendance.RawPunch, error) {
	query := `SELECT id, tenant_id, employee_no, employee_name, factory_name, card_number, punch_time, device_sn
              FROM attendance_raw_record
              WHERE tenant_id = ? AND deleted = 0 
                AND employee_no IS NOT NULL AND employee_no != ''
                AND punch_time >= ? AND punch_time <= ?
              ORDER BY punch_time ASC`
	rows, err := r.db.QueryContext(ctx, query, tenantID, start, end)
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

// GetSummary 获取单日汇总
func (r *MySQLAttendanceRepo) GetSummary(ctx context.Context, tenantID int64, date time.Time, employeeNo, factoryName string) (*attendance.DailySummary, error) {
	dateStr := date.Format("2006-01-02")
	query := `SELECT id, tenant_id, attendance_date, employee_no, employee_name, factory_name, dept_id, dept_name,
                     shift_code, clock_in_time, clock_out_time, clock_in_device, clock_out_device,
                     actual_work_hours, status, late_minutes, early_minutes, is_manual_modified
              FROM attendance_daily_summary
              WHERE tenant_id = ? AND deleted = 0 AND attendance_date = ? AND employee_no = ? AND factory_name = ?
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

// BatchSaveSummaries 批量 Upsert 写入汇总表 (严格匹配实际表结构)
func (r *MySQLAttendanceRepo) BatchSaveSummaries(ctx context.Context, summaries []attendance.DailySummary) error {
	if len(summaries) == 0 {
		return nil
	}

	// 分批写入，每批 200 条
	batchSize := 200
	for i := 0; i < len(summaries); i += batchSize {
		end := i + batchSize
		if end > len(summaries) {
			end = len(summaries)
		}
		batch := summaries[i:end]

		var valueStrings []string
		var valueArgs []interface{}

		for _, s := range batch {
			valueStrings = append(valueStrings, "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)")
			valueArgs = append(valueArgs,
				s.TenantID, s.AttendanceDate, s.EmployeeNo, s.EmployeeName, s.FactoryName, s.DeptID, s.DeptName,
				s.ShiftCode, s.ClockInTime, s.ClockOutTime, s.ClockInDevice, s.ClockOutDevice,
				s.ActualWorkHours, s.Status, s.LateMinutes, s.EarlyMinutes, s.IsManualModified,
			)
		}

		query := fmt.Sprintf(`INSERT INTO attendance_daily_summary 
            (tenant_id, attendance_date, employee_no, employee_name, factory_name, dept_id, dept_name,
             shift_code, clock_in_time, clock_out_time, clock_in_device, clock_out_device,
             actual_work_hours, status, late_minutes, early_minutes, is_manual_modified, deleted)
            VALUES %s
            ON DUPLICATE KEY UPDATE
             shift_code = VALUES(shift_code),
             clock_in_time = VALUES(clock_in_time),
             clock_out_time = VALUES(clock_out_time),
             clock_in_device = VALUES(clock_in_device),
             clock_out_device = VALUES(clock_out_device),
             actual_work_hours = VALUES(actual_work_hours),
             status = VALUES(status),
             late_minutes = VALUES(late_minutes),
             early_minutes = VALUES(early_minutes),
             update_time = NOW()`, strings.Join(valueStrings, ","))

		if _, err := r.db.ExecContext(ctx, query, valueArgs...); err != nil {
			return err
		}
	}
	return nil
}

// GetRules 获取班次配置规则
func (r *MySQLAttendanceRepo) GetRules(ctx context.Context, tenantID int64) (attendance.ShiftRule, attendance.ShiftRule, error) {
	dayRule := attendance.DefaultDayShiftRule
	nightRule := attendance.DefaultNightShiftRule

	rows, err := r.db.QueryContext(ctx, `SELECT shift_code, shift_name, start_time, end_time, is_cross_day, 
                                                 late_tolerance_minutes, early_tolerance_minutes, standard_work_hours
                                          FROM attendance_shift_rule WHERE tenant_id = ? AND deleted = 0`, tenantID)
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
