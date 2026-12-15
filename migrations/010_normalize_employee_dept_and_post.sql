-- 010_normalize_employee_dept_and_post.sql
-- 1) 优先按飞书已同步用户的真实职能部门对齐 attendance_employee.dept_id / dept_name（排除两厂生产部避免调厂错配）
UPDATE attendance_employee
SET dept_id = (
      SELECT d.id
      FROM system_users u
      JOIN system_dept d ON d.id = u.dept_id AND d.deleted = 0
      WHERE u.tenant_id = attendance_employee.tenant_id
        AND u.deleted = 0
        AND TRIM(u.nickname) = TRIM(attendance_employee.name)
        AND u.dept_id > 0
        AND d.name NOT IN ('新和生产部', '鳌头生产部')
      ORDER BY u.id ASC
      LIMIT 1
    ),
    dept_name = (
      SELECT d.name
      FROM system_users u
      JOIN system_dept d ON d.id = u.dept_id AND d.deleted = 0
      WHERE u.tenant_id = attendance_employee.tenant_id
        AND u.deleted = 0
        AND TRIM(u.nickname) = TRIM(attendance_employee.name)
        AND u.dept_id > 0
        AND d.name NOT IN ('新和生产部', '鳌头生产部')
      ORDER BY u.id ASC
      LIMIT 1
    ),
    update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND COALESCE(dept_id, 0) = 0
  AND EXISTS (
      SELECT 1
      FROM system_users u
      JOIN system_dept d ON d.id = u.dept_id AND d.deleted = 0
      WHERE u.tenant_id = attendance_employee.tenant_id
        AND u.deleted = 0
        AND TRIM(u.nickname) = TRIM(attendance_employee.name)
        AND u.dept_id > 0
        AND d.name NOT IN ('新和生产部', '鳌头生产部')
  );

-- 2) 其余未绑定真实部门的车间员工按厂区归入「鳌头生产部」/「新和生产部」
UPDATE attendance_employee
SET dept_id = COALESCE((
      SELECT d.id FROM system_dept d
      WHERE d.tenant_id = attendance_employee.tenant_id
        AND d.deleted = 0
        AND d.name = CASE WHEN attendance_employee.factory_name LIKE '%鳌头%' THEN '鳌头生产部' ELSE '新和生产部' END
      LIMIT 1
    ), 0),
    dept_name = CASE WHEN attendance_employee.factory_name LIKE '%鳌头%' THEN '鳌头生产部' ELSE '新和生产部' END,
    update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND COALESCE(dept_id, 0) = 0;

-- 3) 将 attendance_employee 的真实 dept_id 与 remark 同步至 hrm_employee，并清洗 post_name（无备注统一为「车间员工」）
UPDATE hrm_employee
SET dept_id = COALESCE(
      (
        SELECT ae.dept_id FROM attendance_employee ae
        WHERE ae.tenant_id = hrm_employee.tenant_id AND ae.deleted = 0
          AND ae.employee_no = hrm_employee.job_number
        LIMIT 1
      ),
      (
        SELECT d.id FROM system_dept d
        WHERE d.tenant_id = hrm_employee.tenant_id AND d.deleted = 0
          AND d.name = CASE WHEN hrm_employee.work_address LIKE '%鳌头%' THEN '鳌头生产部' ELSE '新和生产部' END
        LIMIT 1
      ),
      dept_id
    ),
    remark = COALESCE(
      (
        SELECT TRIM(COALESCE(ae.remark, '')) FROM attendance_employee ae
        WHERE ae.tenant_id = hrm_employee.tenant_id AND ae.deleted = 0
          AND ae.employee_no = hrm_employee.job_number
        LIMIT 1
      ),
      TRIM(COALESCE(remark, ''))
    ),
    post_name = CASE
      WHEN TRIM(REPLACE(REPLACE(COALESCE(
        (
          SELECT ae.remark FROM attendance_employee ae
          WHERE ae.tenant_id = hrm_employee.tenant_id AND ae.deleted = 0
            AND ae.employee_no = hrm_employee.job_number
          LIMIT 1
        ),
        remark,
        ''
      ), char(13) || char(10), ' / '), char(10), ' / ')) != ''
      THEN TRIM(REPLACE(REPLACE(COALESCE(
        (
          SELECT ae.remark FROM attendance_employee ae
          WHERE ae.tenant_id = hrm_employee.tenant_id AND ae.deleted = 0
            AND ae.employee_no = hrm_employee.job_number
          LIMIT 1
        ),
        remark,
        ''
      ), char(13) || char(10), ' / '), char(10), ' / '))
      ELSE '车间员工'
    END,
    update_time = datetime('now', '+8 hours')
WHERE deleted = 0;
