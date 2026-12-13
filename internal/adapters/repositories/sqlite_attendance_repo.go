package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/domain/attendance"
)

// SQLiteAttendanceRepo SQLite (WAL) 读写分离考勤仓储适配器实现
type SQLiteAttendanceRepo struct {
	store *db.Store
}

// NewSQLiteAttendanceRepo 创建 SQLite 考勤仓储适配器
func NewSQLiteAttendanceRepo(store *db.Store) *SQLiteAttendanceRepo {
	return &SQLiteAttendanceRepo{store: store}
}

// GetActiveEmployees 查询在职员工清单 (ReadDB)
func (r *SQLiteAttendanceRepo) GetActiveEmployees(ctx context.Context, tenantID int64, factoryName string) ([]attendance.Employee, error) {
	query := `SELECT id, tenant_id, employee_no, name, factory_name, dept_id, dept_name, card_number, status, entry_date
              FROM attendance_employee
              WHERE tenant_id = ? AND deleted = 0 AND status = 0`
	args := []interface{}{tenantID}

	if factoryName != "" {
		query += " AND factory_name = ?"
		args = append(args, factoryName)
	}

	rows, err := r.store.ReadDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var emps []attendance.Employee
	for rows.Next() {
		var e attendance.Employee
		var entryDate db.NullLocalTime
		var deptID sql.NullInt64
		var deptName, cardNo sql.NullString

		if err := rows.Scan(&e.ID, &e.TenantID, &e.EmployeeNo, &e.Name, &e.FactoryName, &deptID, &deptName, &cardNo, &e.Status, &entryDate); err != nil {
			return nil, err
		}
		if entryDate.Valid {
			t := entryDate.Time
			e.EntryDate = &t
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

// GetEmployeeByNo 按工号与厂区查询员工 (ReadDB)
func (r *SQLiteAttendanceRepo) GetEmployeeByNo(ctx context.Context, tenantID int64, employeeNo, factoryName string) (*attendance.Employee, error) {
	query := `SELECT id, tenant_id, employee_no, name, factory_name, dept_id, dept_name, card_number, status, entry_date
              FROM attendance_employee
              WHERE tenant_id = ? AND deleted = 0 AND employee_no = ?`
	args := []interface{}{tenantID, employeeNo}
	if factoryName != "" {
		query += " AND factory_name = ?"
		args = append(args, factoryName)
	}
	query += " LIMIT 1"

	var e attendance.Employee
	var entryDate db.NullLocalTime
	var deptID sql.NullInt64
	var deptName, cardNo sql.NullString

	err := r.store.ReadDB.QueryRowContext(ctx, query, args...).Scan(
		&e.ID, &e.TenantID, &e.EmployeeNo, &e.Name, &e.FactoryName, &deptID, &deptName, &cardNo, &e.Status, &entryDate,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if entryDate.Valid {
		t := entryDate.Time
		e.EntryDate = &t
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

// GetPunchesByEmployeeAndRange 获取单个员工在指定时段的打卡 (ReadDB)
func (r *SQLiteAttendanceRepo) GetPunchesByEmployeeAndRange(ctx context.Context, tenantID int64, employeeNo, factoryName string, start, end time.Time) ([]attendance.RawPunch, error) {
	startStr := db.FormatDateTime(start)
	endStr := db.FormatDateTime(end)

	query := `SELECT id, tenant_id, employee_no, employee_name, factory_name, card_number, punch_time, device_sn
              FROM attendance_raw_record
              WHERE tenant_id = ? AND deleted = 0 AND employee_no = ? AND factory_name = ?
                AND punch_time >= ? AND punch_time <= ?
              ORDER BY punch_time ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, tenantID, employeeNo, factoryName, startStr, endStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []attendance.RawPunch
	for rows.Next() {
		var p attendance.RawPunch
		var empNo, empName, cardNo sql.NullString
		var pt db.LocalTime
		if err := rows.Scan(&p.ID, &p.TenantID, &empNo, &empName, &p.FactoryName, &cardNo, &pt, &p.DeviceSN); err != nil {
			return nil, err
		}
		p.PunchTime = pt.Time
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

// BatchGetPunchesByRange 高吞吐单次批量获取全厂打卡记录 (ReadDB)
func (r *SQLiteAttendanceRepo) BatchGetPunchesByRange(ctx context.Context, tenantID int64, start, end time.Time) ([]attendance.RawPunch, error) {
	startStr := db.FormatDateTime(start)
	endStr := db.FormatDateTime(end)

	query := `SELECT id, tenant_id, employee_no, employee_name, factory_name, card_number, punch_time, device_sn
              FROM attendance_raw_record
              WHERE tenant_id = ? AND deleted = 0
                AND employee_no IS NOT NULL AND employee_no != ''
                AND punch_time >= ? AND punch_time <= ?
              ORDER BY punch_time ASC`
	rows, err := r.store.ReadDB.QueryContext(ctx, query, tenantID, startStr, endStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []attendance.RawPunch
	for rows.Next() {
		var p attendance.RawPunch
		var empNo, empName, cardNo sql.NullString
		var pt db.LocalTime
		if err := rows.Scan(&p.ID, &p.TenantID, &empNo, &empName, &p.FactoryName, &cardNo, &pt, &p.DeviceSN); err != nil {
			return nil, err
		}
		p.PunchTime = pt.Time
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

// GetSummary 获取单日汇总 (ReadDB)
func (r *SQLiteAttendanceRepo) GetSummary(ctx context.Context, tenantID int64, date time.Time, employeeNo, factoryName string) (*attendance.DailySummary, error) {
	dateStr := db.FormatDate(date)
	query := `SELECT id, tenant_id, attendance_date, employee_no, employee_name, factory_name, dept_id, dept_name,
                     shift_code, clock_in_time, clock_out_time, clock_in_device, clock_out_device,
                     actual_work_hours, status, late_minutes, early_minutes, is_manual_modified
              FROM attendance_daily_summary
              WHERE tenant_id = ? AND deleted = 0 AND attendance_date = ? AND employee_no = ? AND factory_name = ?
              LIMIT 1`

	var s attendance.DailySummary
	var clockIn, clockOut db.NullLocalTime
	var inDev, outDev, deptName sql.NullString
	var deptID sql.NullInt64
	var manualInt int

	err := r.store.ReadDB.QueryRowContext(ctx, query, tenantID, dateStr, employeeNo, factoryName).Scan(
		&s.ID, &s.TenantID, &s.AttendanceDate, &s.EmployeeNo, &s.EmployeeName, &s.FactoryName, &deptID, &deptName,
		&s.ShiftCode, &clockIn, &clockOut, &inDev, &outDev,
		&s.ActualWorkHours, &s.Status, &s.LateMinutes, &s.EarlyMinutes, &manualInt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.IsManualModified = manualInt != 0
	if clockIn.Valid {
		t := clockIn.Time
		s.ClockInTime = &t
	}
	if clockOut.Valid {
		t := clockOut.Time
		s.ClockOutTime = &t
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

// BatchSaveSummaries 单写事务内批量 ON CONFLICT DO UPDATE 写入汇总表（严格保护 is_manual_modified = 1）
func (r *SQLiteAttendanceRepo) BatchSaveSummaries(ctx context.Context, summaries []attendance.DailySummary) error {
	if len(summaries) == 0 {
		return nil
	}

	return r.store.WithWriteTx(ctx, func(tx *sql.Tx) error {
		batchSize := 200
		for i := 0; i < len(summaries); i += batchSize {
			end := i + batchSize
			if end > len(summaries) {
				end = len(summaries)
			}
			batch := summaries[i:end]

			valueStrings := make([]string, 0, len(batch))
			valueArgs := make([]interface{}, 0, len(batch)*17)

			for _, s := range batch {
				valueStrings = append(valueStrings, "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)")

				var clockInVal, clockOutVal interface{}
				if s.ClockInTime != nil {
					clockInVal = db.FormatDateTime(*s.ClockInTime)
				}
				if s.ClockOutTime != nil {
					clockOutVal = db.FormatDateTime(*s.ClockOutTime)
				}
				manualInt := 0
				if s.IsManualModified {
					manualInt = 1
				}

				valueArgs = append(valueArgs,
					s.TenantID, s.AttendanceDate, s.EmployeeNo, s.EmployeeName, s.FactoryName, s.DeptID, s.DeptName,
					s.ShiftCode, clockInVal, clockOutVal, s.ClockInDevice, s.ClockOutDevice,
					s.ActualWorkHours, s.Status, s.LateMinutes, s.EarlyMinutes, manualInt,
				)
			}

			query := fmt.Sprintf(`INSERT INTO attendance_daily_summary
                (tenant_id, attendance_date, employee_no, employee_name, factory_name, dept_id, dept_name,
                 shift_code, clock_in_time, clock_out_time, clock_in_device, clock_out_device,
                 actual_work_hours, status, late_minutes, early_minutes, is_manual_modified, deleted)
                VALUES %s
                ON CONFLICT (tenant_id, attendance_date, employee_no, factory_name) DO UPDATE SET
                 employee_name = excluded.employee_name,
                 dept_id = excluded.dept_id,
                 dept_name = excluded.dept_name,
                 deleted = 0,
                 shift_code = excluded.shift_code,
                 clock_in_time = excluded.clock_in_time,
                 clock_out_time = excluded.clock_out_time,
                 clock_in_device = excluded.clock_in_device,
                 clock_out_device = excluded.clock_out_device,
                 actual_work_hours = excluded.actual_work_hours,
                 status = excluded.status,
                 late_minutes = excluded.late_minutes,
                 early_minutes = excluded.early_minutes,
                 update_time = datetime('now', '+8 hours')
                WHERE attendance_daily_summary.is_manual_modified = 0`, strings.Join(valueStrings, ","))

			if _, err := tx.ExecContext(ctx, query, valueArgs...); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetRules 获取班次配置规则 (ReadDB)
func (r *SQLiteAttendanceRepo) GetRules(ctx context.Context, tenantID int64) (attendance.ShiftRule, attendance.ShiftRule, error) {
	dayRule := attendance.DefaultDayShiftRule
	nightRule := attendance.DefaultNightShiftRule

	rows, err := r.store.ReadDB.QueryContext(ctx, `SELECT shift_code, shift_name, start_time, end_time, is_cross_day,
                                                 late_tolerance_minutes, early_tolerance_minutes, standard_work_hours
                                          FROM attendance_shift_rule WHERE tenant_id = ? AND deleted = 0`, tenantID)
	if err != nil {
		return dayRule, nightRule, err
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
	return dayRule, nightRule, nil
}

// BatchGetApprovedLeavesByRange 批量查询区间内已审批通过的请假记录 (ReadDB)
func (r *SQLiteAttendanceRepo) BatchGetApprovedLeavesByRange(ctx context.Context, tenantID int64, start, end time.Time) ([]attendance.LeaveRecord, error) {
	loc := db.ShanghaiLoc()
	rows, err := r.store.ReadDB.QueryContext(ctx, `
		SELECT COALESCE(employee_no,''), COALESCE(factory_name,'新和厂区'), start_time, end_time, COALESCE(leave_hours,0)
		FROM attendance_leave_record
		WHERE tenant_id = ? AND deleted = 0 AND approval_status = 1
		  AND end_time >= ? AND start_time <= ?`,
		tenantID,
		start.In(loc).Format("2006-01-02 00:00:00"),
		end.In(loc).Format("2006-01-02 23:59:59"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []attendance.LeaveRecord
	for rows.Next() {
		var empNo, fName string
		var st, et db.LocalTime
		var hrs float64
		if err := rows.Scan(&empNo, &fName, &st, &et, &hrs); err == nil {
			result = append(result, attendance.LeaveRecord{
				EmployeeNo:  attendance.FormatFactoryEmployeeNo(empNo, fName),
				FactoryName: fName,
				StartTime:   st.Time,
				EndTime:     et.Time,
				LeaveHours:  hrs,
			})
		}
	}
	return result, nil
}

// ListClosedMonths 查询区间内已月结封档的 (标准化厂区|YYYY-MM) 集合 (ReadDB)
func (r *SQLiteAttendanceRepo) ListClosedMonths(ctx context.Context, tenantID int64, startYM, endYM string) (map[string]bool, error) {
	closed := make(map[string]bool)
	rows, err := r.store.ReadDB.QueryContext(ctx, `
		SELECT factory_name, year_month
		FROM attendance_month_close
		WHERE tenant_id = ? AND deleted = 0 AND status = 1
		  AND year_month >= ? AND year_month <= ?`,
		tenantID, startYM, endYM)
	if err != nil {
		return closed, err
	}
	defer rows.Close()
	for rows.Next() {
		var fac, ym string
		if err := rows.Scan(&fac, &ym); err == nil {
			normFac := fac
			if strings.Contains(fac, "鳌头") {
				normFac = "鳌头厂区"
			} else if strings.Contains(fac, "新和") {
				normFac = "新和厂区"
			}
			closed[normFac+"|"+ym] = true
		}
	}
	return closed, rows.Err()
}
