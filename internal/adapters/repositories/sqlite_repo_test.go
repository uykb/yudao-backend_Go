package repositories_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/repositories"
	"yw-attendance-engine/internal/domain/attendance"
	"yw-attendance-engine/internal/domain/system"
)

func openTestStore(t *testing.T) *db.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "repo.db")
	store, err := db.OpenSQLite(dbPath, 4, db.DefaultMmapSize, db.DefaultCacheSizeKiB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.ApplyMigrations(context.Background()))
	return store
}

func TestSQLiteAttendanceRepo_BatchSaveAndManualProtection(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	repo := repositories.NewSQLiteAttendanceRepo(store)

	// Seed employee, raw punch, leave
	_, err := store.ExecWrite(ctx, `
		INSERT INTO attendance_employee (tenant_id, employee_no, name, factory_name, dept_id, dept_name, card_number, status, deleted)
		VALUES (1, '1001', '张三', '新和厂区', 10, '注塑车间', 'C1001', 0, 0)`)
	require.NoError(t, err)

	_, err = store.ExecWrite(ctx, `
		INSERT INTO attendance_raw_record (tenant_id, employee_no, employee_name, factory_name, card_number, punch_time, device_sn, deleted)
		VALUES (1, '1001', '张三', '新和厂区', 'C1001', '2026-04-10 08:01:00', 'SN01', 0)`)
	require.NoError(t, err)

	_, err = store.ExecWrite(ctx, `
		INSERT INTO attendance_leave_record (tenant_id, employee_no, employee_name, factory_name, leave_type, start_time, end_time, leave_hours, approval_status, deleted)
		VALUES (1, '1001', '张三', '新和厂区', '事假', '2026-04-11 08:00:00', '2026-04-11 12:00:00', 4.0, 1, 0)`)
	require.NoError(t, err)

	// Check seeded shift rules
	dayRule, nightRule, err := repo.GetRules(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, attendance.ShiftDay, dayRule.ShiftCode)
	require.Equal(t, attendance.ShiftNight, nightRule.ShiftCode)

	emps, err := repo.GetActiveEmployees(ctx, 1, "")
	require.NoError(t, err)
	require.Len(t, emps, 1)
	require.Equal(t, "张三", emps[0].Name)

	loc := db.ShanghaiLoc()
	punches, err := repo.GetPunchesByEmployeeAndRange(ctx, 1, "1001", "新和厂区",
		time.Date(2026, 4, 10, 0, 0, 0, 0, loc),
		time.Date(2026, 4, 10, 23, 59, 59, 0, loc))
	require.NoError(t, err)
	require.Len(t, punches, 1)

	leaves, err := repo.BatchGetApprovedLeavesByRange(ctx, 1,
		time.Date(2026, 4, 10, 0, 0, 0, 0, loc),
		time.Date(2026, 4, 12, 23, 59, 59, 0, loc))
	require.NoError(t, err)
	require.Len(t, leaves, 1)

	// Insert auto-calculated summary
	inTime := time.Date(2026, 4, 10, 8, 1, 0, 0, loc)
	err = repo.BatchSaveSummaries(ctx, []attendance.DailySummary{{
		TenantID:        1,
		AttendanceDate:  "2026-04-10",
		EmployeeNo:      "1001",
		EmployeeName:    "张三",
		FactoryName:     "新和厂区",
		ShiftCode:       "DAY_SHIFT",
		ClockInTime:     &inTime,
		ActualWorkHours: 10.5,
		Status:          attendance.StatusNormal,
	}})
	require.NoError(t, err)

	// Mark row as manually modified (= 1)
	_, err = store.ExecWrite(ctx, `
		UPDATE attendance_daily_summary SET is_manual_modified = 1, actual_work_hours = 11.0
		WHERE tenant_id = 1 AND attendance_date = '2026-04-10' AND employee_no = '1001'`)
	require.NoError(t, err)

	// Re-run BatchSaveSummaries with changed value: manual row MUST NOT be overwritten
	err = repo.BatchSaveSummaries(ctx, []attendance.DailySummary{{
		TenantID:        1,
		AttendanceDate:  "2026-04-10",
		EmployeeNo:      "1001",
		EmployeeName:    "张三",
		FactoryName:     "新和厂区",
		ShiftCode:       "DAY_SHIFT",
		ClockInTime:     &inTime,
		ActualWorkHours: 2.0,
		Status:          attendance.StatusLate,
	}})
	require.NoError(t, err)

	sum, err := repo.GetSummary(ctx, 1, time.Date(2026, 4, 10, 0, 0, 0, 0, loc), "1001", "新和厂区")
	require.NoError(t, err)
	require.NotNil(t, sum)
	require.True(t, sum.IsManualModified)
	require.Equal(t, 11.0, sum.ActualWorkHours)
	require.Equal(t, attendance.StatusNormal, sum.Status)
}

func TestSQLiteSystemRepo_UsersRolesMenusDepts(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	sysRepo := repositories.NewSQLiteSystemRepo(store)

	deptID, err := sysRepo.CreateDept(ctx, 1, &system.Dept{
		Name:   "新和生产部",
		Sort:   1,
		Status: 0,
	})
	require.NoError(t, err)

	depts, err := sysRepo.GetDeptList(ctx, 1, "生产", nil)
	require.NoError(t, err)
	require.Len(t, depts, 1)
	require.Equal(t, deptID, depts[0].ID)

	roleID, err := sysRepo.CreateRole(ctx, 1, &system.Role{
		Name:   "考勤专员",
		Code:   "att_admin",
		Sort:   1,
		Status: 0,
	})
	require.NoError(t, err)

	menuID, err := sysRepo.CreateMenu(ctx, &system.Menu{
		Name:       "智能考勤",
		Permission: "attendance:daily:query",
		Type:       2,
		Path:       "/attendance",
		Visible:    true,
		KeepAlive:  true,
	})
	require.NoError(t, err)
	require.NoError(t, sysRepo.AssignRoleMenus(ctx, 1, roleID, []int64{menuID}))

	uid, err := sysRepo.CreateUser(ctx, 1, &system.UserVO{
		Username: "hr_test",
		Nickname: "HR专员",
		DeptID:   deptID,
		Status:   0,
	}, "hashed_pw", []int64{roleID})
	require.NoError(t, err)

	u, err := sysRepo.GetUserByUsername(ctx, 1, "hr_test")
	require.NoError(t, err)
	require.Equal(t, uid, u.ID)

	roles, err := sysRepo.GetRolesByUserID(ctx, 1, uid)
	require.NoError(t, err)
	require.Len(t, roles, 1)
	require.Equal(t, "att_admin", roles[0].Code)

	menus, err := sysRepo.GetMenusByRoleIDs(ctx, []int64{roleID}, false)
	require.NoError(t, err)
	require.Len(t, menus, 1)
	require.Equal(t, "智能考勤", menus[0].Name)

	// 验证重复传入相同角色 ID 时 AssignUserRoles 会去重，且查询仅返回 1 条角色
	require.NoError(t, sysRepo.AssignUserRoles(ctx, 1, uid, []int64{roleID, roleID}))
	roleIDs, err := sysRepo.GetUserRoleIDs(ctx, 1, uid)
	require.NoError(t, err)
	require.Len(t, roleIDs, 1)
	rolesAfterDedup, err := sysRepo.GetRolesByUserID(ctx, 1, uid)
	require.NoError(t, err)
	require.Len(t, rolesAfterDedup, 1)
}
