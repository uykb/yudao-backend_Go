package http

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/domain/attendance"
)

func (h *AttendanceUIHandler) PageEmployee(c *gin.Context) {
	tenantID := getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	empNo := strings.TrimSpace(c.Query("employeeNo"))
	name := strings.TrimSpace(c.Query("name"))
	factory := strings.TrimSpace(c.Query("factoryName"))
	card := strings.TrimSpace(c.Query("cardNumber"))
	statusStr := strings.TrimSpace(c.Query("status"))

	where := "WHERE tenant_id = $1 AND deleted = false"
	args := []interface{}{tenantID}
	argIdx := 2

	if empNo != "" {
		where += fmt.Sprintf(" AND (employee_no = $%d OR employee_no = 'a' || $%d OR employee_no = 'x' || $%d)", argIdx, argIdx, argIdx)
		args = append(args, empNo)
		argIdx++
	}
	if name != "" {
		where += fmt.Sprintf(" AND name LIKE $%d", argIdx)
		args = append(args, "%"+name+"%")
		argIdx++
	}
	if factory != "" {
		if strings.Contains(factory, "鳌头") {
			where += fmt.Sprintf(" AND factory_name LIKE $%d", argIdx)
			args = append(args, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			where += fmt.Sprintf(" AND factory_name LIKE $%d", argIdx)
			args = append(args, "%新和%")
		} else {
			where += fmt.Sprintf(" AND factory_name = $%d", argIdx)
			args = append(args, factory)
		}
		argIdx++
	}
	if card != "" {
		where += fmt.Sprintf(" AND card_number LIKE $%d", argIdx)
		args = append(args, "%"+card+"%")
		argIdx++
	}
	if statusStr != "" {
		if st, err := strconv.Atoi(statusStr); err == nil {
			where += fmt.Sprintf(" AND status = $%d", argIdx)
			args = append(args, st)
			argIdx++
		}
	}

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM attendance_employee "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT id, employee_no, name, factory_name, COALESCE(dept_id,0), COALESCE(dept_name,''),
		       COALESCE(card_number,''), COALESCE(face_id,''), COALESCE(face_url,''), COALESCE(hik_person_no,''),
		       COALESCE(sync_status,0), COALESCE(sync_error,''), COALESCE(gender,1), COALESCE(mobile,''),
		       COALESCE(id_card,''), COALESCE(status,0), entry_date, COALESCE(remark,'')
		FROM attendance_employee %s
		ORDER BY id DESC
		LIMIT $%d OFFSET $%d`, where, argIdx, argIdx+1)
	args = append(args, pageSize, offset)

	rows, err := h.db.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id, deptID int64
		var eNo, empName, fName, dName, cardNo, faceID, faceURL, personNo, syncErr, mobile, idCard, remark string
		var syncStatus, gender, status int
		var entry sql.NullTime
		if err := rows.Scan(&id, &eNo, &empName, &fName, &deptID, &dName, &cardNo, &faceID, &faceURL,
			&personNo, &syncStatus, &syncErr, &gender, &mobile, &idCard, &status, &entry, &remark); err == nil {
			item := gin.H{
				"id":          id,
				"employeeNo":  eNo,
				"name":        empName,
				"factoryName": fName,
				"deptId":      deptID,
				"deptName":    dName,
				"cardNumber":  cardNo,
				"faceId":      faceID,
				"faceUrl":     faceURL,
				"hikPersonNo": personNo,
				"syncStatus":  syncStatus,
				"syncError":   syncErr,
				"gender":      gender,
				"mobile":      mobile,
				"idCard":      idCard,
				"status":      status,
				"remark":      remark,
			}
			if entry.Valid {
				item["entryDate"] = entry.Time.Format("2006-01-02")
			}
			list = append(list, item)
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *AttendanceUIHandler) ListActiveEmployees(c *gin.Context) {
	tenantID := getTenantID(c)
	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT id, employee_no, name, factory_name, COALESCE(dept_name,'') FROM attendance_employee
		WHERE tenant_id = $1 AND deleted = false AND status = 0 ORDER BY employee_no ASC`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()
	var list []gin.H
	for rows.Next() {
		var id int64
		var eNo, name, fName, dName string
		if err := rows.Scan(&id, &eNo, &name, &fName, &dName); err == nil {
			list = append(list, gin.H{
				"id": id, "employeeNo": eNo, "name": name, "factoryName": fName, "deptName": dName,
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *AttendanceUIHandler) GetEmployee(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	var eNo, name, fName, dName, card, faceID, faceURL, personNo, syncErr, mobile, idCard, remark string
	var syncStatus, gender, status int
	var entry sql.NullTime
	err := h.db.QueryRowContext(c.Request.Context(), `
		SELECT employee_no, name, factory_name, COALESCE(dept_name,''), COALESCE(card_number,''),
		       COALESCE(face_id,''), COALESCE(face_url,''), COALESCE(hik_person_no,''),
		       COALESCE(sync_status,0), COALESCE(sync_error,''), COALESCE(gender,1),
		       COALESCE(mobile,''), COALESCE(id_card,''), COALESCE(status,0), entry_date, COALESCE(remark,'')
		FROM attendance_employee WHERE id = $1 AND deleted = false`, id).Scan(
		&eNo, &name, &fName, &dName, &card, &faceID, &faceURL, &personNo,
		&syncStatus, &syncErr, &gender, &mobile, &idCard, &status, &entry, &remark)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": nil})
		return
	}
	item := gin.H{
		"id": id, "employeeNo": eNo, "name": name, "factoryName": fName, "deptName": dName,
		"cardNumber": card, "faceId": faceID, "faceUrl": faceURL, "hikPersonNo": personNo,
		"syncStatus": syncStatus, "syncError": syncErr, "gender": gender,
		"mobile": mobile, "idCard": idCard, "status": status, "remark": remark,
	}
	if entry.Valid {
		item["entryDate"] = entry.Time.Format("2006-01-02")
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": item})
}

func (h *AttendanceUIHandler) CreateEmployee(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		EmployeeNo  string `json:"employeeNo"`
		Name        string `json:"name"`
		FactoryName string `json:"factoryName"`
		DeptName    string `json:"deptName"`
		CardNumber  string `json:"cardNumber"`
		FaceID      string `json:"faceId"`
		FaceURL     string `json:"faceUrl"`
		Gender      int    `json:"gender"`
		Mobile      string `json:"mobile"`
		IDCard      string `json:"idCard"`
		Status      int    `json:"status"`
		EntryDate   string `json:"entryDate"`
		Remark      string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	if strings.TrimSpace(req.FactoryName) == "" {
		req.FactoryName = "新和厂区"
	}
	formattedEmpNo := attendance.FormatFactoryEmployeeNo(req.EmployeeNo, req.FactoryName)
	if formattedEmpNo != "" {
		var dupCnt int
		_ = h.db.QueryRowContext(c.Request.Context(), `
			SELECT COUNT(*) FROM attendance_employee
			WHERE tenant_id = $1 AND deleted = false AND employee_no = $2`,
			tenantID, formattedEmpNo).Scan(&dupCnt)
		if dupCnt > 0 {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": fmt.Sprintf("工号 %s 已存在，请勿重复创建", formattedEmpNo), "data": nil})
			return
		}
	}
	if req.Gender == 0 {
		req.Gender = 1
	}

	var entryVal interface{}
	if strings.TrimSpace(req.EntryDate) != "" {
		entryVal = strings.TrimSpace(req.EntryDate)
	}

	var newID int64
	err := h.db.QueryRowContext(c.Request.Context(), `
		INSERT INTO attendance_employee
		(tenant_id, employee_no, name, factory_name, dept_name, card_number, face_id, face_url,
		 gender, mobile, id_card, status, entry_date, remark, deleted)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::date,$14,false)
		RETURNING id`,
		tenantID, formattedEmpNo, strings.TrimSpace(req.Name), req.FactoryName,
		req.DeptName, req.CardNumber, req.FaceID, req.FaceURL, req.Gender, req.Mobile, req.IDCard, req.Status, entryVal, req.Remark,
	).Scan(&newID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	_, _ = h.syncSingleEmployeeToHrm(c.Request.Context(), tenantID, newID)
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *AttendanceUIHandler) UpdateEmployee(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID          int64  `json:"id"`
		EmployeeNo  string `json:"employeeNo"`
		Name        string `json:"name"`
		FactoryName string `json:"factoryName"`
		DeptName    string `json:"deptName"`
		CardNumber  string `json:"cardNumber"`
		FaceID      string `json:"faceId"`
		FaceURL     string `json:"faceUrl"`
		Gender      int    `json:"gender"`
		Mobile      string `json:"mobile"`
		IDCard      string `json:"idCard"`
		Status      int    `json:"status"`
		EntryDate   string `json:"entryDate"`
		Remark      string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数无效", "data": false})
		return
	}
	if strings.TrimSpace(req.FactoryName) == "" {
		req.FactoryName = "新和厂区"
	}
	var currentEmpNo string
	_ = h.db.QueryRowContext(c.Request.Context(), `
		SELECT employee_no FROM attendance_employee WHERE id = $1 AND tenant_id = $2 AND deleted = false`,
		req.ID, tenantID).Scan(&currentEmpNo)
	rawNo := strings.TrimSpace(req.EmployeeNo)
	if rawNo == "" {
		rawNo = currentEmpNo
	}
	formattedEmpNo := attendance.FormatFactoryEmployeeNo(attendance.StripFactoryPrefix(rawNo), req.FactoryName)
	var entryVal interface{}
	if strings.TrimSpace(req.EntryDate) != "" {
		entryVal = strings.TrimSpace(req.EntryDate)
	}
	_, err := h.db.ExecContext(c.Request.Context(), `
		UPDATE attendance_employee
		SET employee_no=$1, name=$2, factory_name=$3, dept_name=$4, card_number=$5, face_id=$6, face_url=$7,
		    gender=$8, mobile=$9, id_card=$10, status=$11, entry_date=$12::date, remark=$13, update_time=NOW()
		WHERE id=$14 AND tenant_id=$15 AND deleted=false`,
		formattedEmpNo, req.Name, req.FactoryName, req.DeptName, req.CardNumber, req.FaceID, req.FaceURL,
		req.Gender, req.Mobile, req.IDCard, req.Status, entryVal, req.Remark, req.ID, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}

	_, _ = h.syncSingleEmployeeToHrm(c.Request.Context(), tenantID, req.ID)
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) DeleteEmployee(c *gin.Context) {
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少 id", "data": false})
		return
	}
	_, err := h.db.ExecContext(c.Request.Context(), `
		UPDATE attendance_employee SET deleted = true, update_time = NOW() WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) SyncEmployeeToHikvision(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": false})
		return
	}
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	ok, err := h.hikService.SyncEmployeeToHikvision(c.Request.Context(), tenantID, id)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": ok})
}

func (h *AttendanceUIHandler) BatchSyncEmployeeToHikvision(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": 0})
		return
	}
	tenantID := getTenantID(c)
	var ids []int64
	if err := c.ShouldBindJSON(&ids); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": 0})
		return
	}
	cnt := 0
	for _, id := range ids {
		if ok, err := h.hikService.SyncEmployeeToHikvision(c.Request.Context(), tenantID, id); err == nil && ok {
			cnt++
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": cnt})
}

// SyncAllToHRM POST /admin-api/attendance/employee/sync-hrm
// 将所有车间考勤员工及请假记录同步至 HRM 正式员工档案表 (hrm_employee / hrm_attendance_leave)
func (h *AttendanceUIHandler) SyncAllToHRM(c *gin.Context) {
	tenantID := getTenantID(c)
	ctx := c.Request.Context()

	rows, err := h.db.QueryContext(ctx, `
		SELECT id FROM attendance_employee
		WHERE tenant_id = $1 AND deleted = false
		ORDER BY id ASC`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "读取车间员工清单失败: " + err.Error(), "data": 0})
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	synced := 0
	for _, id := range ids {
		hrmID, err := h.syncSingleEmployeeToHrm(ctx, tenantID, id)
		if err == nil && hrmID > 0 {
			synced++
		}
	}

	// 同步请假记录
	_ = h.syncAllLeavesToHrm(ctx, tenantID)

	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": synced})
}

func (h *AttendanceUIHandler) syncSingleEmployeeToHrm(ctx context.Context, tenantID, attEmpID int64) (int64, error) {
	var empNo, name, fName, dName, mobile, idCard, remark string
	var deptID sql.NullInt64
	var gender, status int
	var entryDate sql.NullTime

	err := h.db.QueryRowContext(ctx, `
		SELECT employee_no, name, factory_name, dept_id, COALESCE(dept_name,''), COALESCE(mobile,''),
		       COALESCE(id_card,''), COALESCE(gender,1), COALESCE(status,0), entry_date, COALESCE(remark,'')
		FROM attendance_employee WHERE id = $1 AND tenant_id = $2 AND deleted = false`, attEmpID, tenantID).Scan(
		&empNo, &name, &fName, &deptID, &dName, &mobile, &idCard, &gender, &status, &entryDate, &remark)
	if err != nil {
		return 0, err
	}

	var resolvedDeptID interface{}
	if deptID.Valid && deptID.Int64 > 0 {
		resolvedDeptID = deptID.Int64
	}
	postName := dName
	if strings.TrimSpace(postName) == "" {
		postName = fName
	}
	entryStatus := 1 // 在职
	if status == 1 {
		entryStatus = 4 // 离职
	}
	var idType interface{}
	var idNumber interface{}
	if strings.TrimSpace(idCard) != "" {
		idType = 1
		idNumber = strings.TrimSpace(idCard)
	}
	var entryTimeVal interface{}
	if entryDate.Valid {
		entryTimeVal = entryDate.Time.Format("2006-01-02 00:00:00")
	}

	// 按工号+厂区，或姓名+厂区查找已有 HRM 员工
	var existingID int64
	if strings.TrimSpace(empNo) != "" {
		err = h.db.QueryRowContext(ctx, `
			SELECT id FROM hrm_employee
			WHERE tenant_id = $1 AND deleted = false AND job_number = $2
			  AND ($3 = '' OR work_address = $3)
			ORDER BY id ASC LIMIT 1`, tenantID, strings.TrimSpace(empNo), fName).Scan(&existingID)
		if err != nil {
			existingID = 0
		}
	}
	if existingID == 0 {
		err = h.db.QueryRowContext(ctx, `
			SELECT id FROM hrm_employee
			WHERE tenant_id = $1 AND deleted = false AND name = $2
			  AND ($3 = '' OR work_address = $3)
			ORDER BY id ASC LIMIT 1`, tenantID, strings.TrimSpace(name), fName).Scan(&existingID)
		if err != nil {
			existingID = 0
		}
	}

	if existingID == 0 {
		err = h.db.QueryRowContext(ctx, `
			INSERT INTO hrm_employee
			(name, job_number, mobile, id_type, id_number, sex, dept_id, post_name,
			 work_city, work_address, entry_status, status, type, entry_time, remark, tenant_id, deleted)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'广州',$9,$10,1,1,$11::timestamp,$12,$13,false)
			RETURNING id`,
			strings.TrimSpace(name), nullIfBlank(empNo), nullIfBlank(mobile), idType, idNumber,
			gender, resolvedDeptID, postName, fName, entryStatus, entryTimeVal, remark, tenantID,
		).Scan(&existingID)
		return existingID, err
	}

	_, err = h.db.ExecContext(ctx, `
		UPDATE hrm_employee
		SET name=$1, job_number=$2, mobile=$3, id_type=$4, id_number=$5, sex=$6, dept_id=$7, post_name=$8,
		    work_city='广州', work_address=$9, entry_status=$10, status=1, type=1,
		    entry_time=$11::timestamp, remark=$12, update_time=NOW()
		WHERE id=$13`,
		strings.TrimSpace(name), nullIfBlank(empNo), nullIfBlank(mobile), idType, idNumber,
		gender, resolvedDeptID, postName, fName, entryStatus, entryTimeVal, remark, existingID)
	return existingID, err
}

func (h *AttendanceUIHandler) syncAllLeavesToHrm(ctx context.Context, tenantID int64) error {
	rows, err := h.db.QueryContext(ctx, `
		SELECT id, factory_name, COALESCE(employee_no,''), employee_name, COALESCE(leave_type,'请假'),
		       start_time, end_time, COALESCE(leave_hours,0), approval_status, COALESCE(feishu_instance_code,''), COALESCE(reason,'')
		FROM attendance_leave_record
		WHERE tenant_id = $1 AND deleted = false ORDER BY id ASC`, tenantID)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var id int64
		var fName, empNo, empName, lType, instCode, reason string
		var st, et time.Time
		var hrs float64
		var appSt int
		if err := rows.Scan(&id, &fName, &empNo, &empName, &lType, &st, &et, &hrs, &appSt, &instCode, &reason); err != nil {
			continue
		}
		var hrmEmpID int64
		if empNo != "" {
			_ = h.db.QueryRowContext(ctx, `SELECT id FROM hrm_employee WHERE tenant_id=$1 AND deleted=false AND job_number=$2 AND work_address=$3 ORDER BY id ASC LIMIT 1`,
				tenantID, empNo, fName).Scan(&hrmEmpID)
		}
		if hrmEmpID == 0 && empName != "" {
			_ = h.db.QueryRowContext(ctx, `SELECT id FROM hrm_employee WHERE tenant_id=$1 AND deleted=false AND name=$2 AND work_address=$3 ORDER BY id ASC LIMIT 1`,
				tenantID, empName, fName).Scan(&hrmEmpID)
		}
		if hrmEmpID == 0 {
			continue
		}
		procID := instCode
		if procID == "" {
			procID = fmt.Sprintf("ATT-%d", id)
		}
		days := hrs / 8.0
		if days <= 0 {
			days = 1.0
		}
		_, _ = h.db.ExecContext(ctx, `
			INSERT INTO hrm_attendance_leave
			(employee_id, type, start_time, end_time, day, reason, remark, approval_status, process_instance_id, tenant_id, deleted)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,false)
			ON CONFLICT (process_instance_id) DO UPDATE SET
			employee_id=EXCLUDED.employee_id, type=EXCLUDED.type, start_time=EXCLUDED.start_time,
			end_time=EXCLUDED.end_time, day=EXCLUDED.day, reason=EXCLUDED.reason,
			approval_status=EXCLUDED.approval_status, update_time=NOW()`,
			hrmEmpID, lType, st, et, days, reason, "车间考勤联动["+fName+"]", appSt, procID, tenantID)
	}
	return nil
}

// PageHrmEmployee GET /admin-api/hrm/employee/page
// 查询 hrm_employee，同时兼容返回 status(0在职/1离职) 与 entryStatus(1在职/4离职) 以保障新旧前端均正确展示在职状态
func (h *AttendanceUIHandler) PageHrmEmployee(c *gin.Context) {
	tenantID := getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "20"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	offset := (pageNo - 1) * pageSize

	name := strings.TrimSpace(c.Query("name"))
	empNo := strings.TrimSpace(c.Query("employeeNo"))
	if empNo == "" {
		empNo = strings.TrimSpace(c.Query("jobNumber"))
	}
	factory := strings.TrimSpace(c.Query("factoryName"))
	if factory == "" {
		factory = strings.TrimSpace(c.Query("workAddress"))
	}

	where := "WHERE h.tenant_id = $1 AND h.deleted = false"
	args := []interface{}{tenantID}
	argIdx := 2

	if name != "" {
		where += fmt.Sprintf(" AND h.name LIKE $%d", argIdx)
		args = append(args, "%"+name+"%")
		argIdx++
	}
	if empNo != "" {
		where += fmt.Sprintf(" AND (h.job_number = $%d OR h.job_number = 'a' || $%d OR h.job_number = 'x' || $%d)", argIdx, argIdx, argIdx)
		args = append(args, empNo)
		argIdx++
	}
	if factory != "" {
		if strings.Contains(factory, "鳌头") {
			where += fmt.Sprintf(" AND h.work_address LIKE $%d", argIdx)
			args = append(args, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			where += fmt.Sprintf(" AND h.work_address LIKE $%d", argIdx)
			args = append(args, "%新和%")
		} else {
			where += fmt.Sprintf(" AND h.work_address = $%d", argIdx)
			args = append(args, factory)
		}
		argIdx++
	}

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM hrm_employee h "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT h.id, h.name, COALESCE(h.job_number,''), COALESCE(h.dept_id,0),
		       COALESCE(d.name, h.post_name, ''), COALESCE(h.post_name,''),
		       COALESCE(h.mobile,''), COALESCE(h.sex,1), COALESCE(h.entry_status,1),
		       COALESCE(h.work_city,'广州'), COALESCE(h.work_address,''), h.entry_time, COALESCE(h.remark,'')
		FROM hrm_employee h
		LEFT JOIN system_dept d ON h.dept_id = d.id
		%s
		ORDER BY h.id DESC
		LIMIT $%d OFFSET $%d`, where, argIdx, argIdx+1)
	args = append(args, pageSize, offset)

	rows, err := h.db.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id, deptID int64
		var empName, jobNo, deptName, postName, mobile, workCity, workAddr, remark string
		var sex, entryStatus int
		var entryTime sql.NullTime
		if err := rows.Scan(&id, &empName, &jobNo, &deptID, &deptName, &postName, &mobile, &sex, &entryStatus,
			&workCity, &workAddr, &entryTime, &remark); err == nil {
			uiStatus := 0 // 0=在职
			if entryStatus == 4 {
				uiStatus = 1 // 1=离职
			}
			item := gin.H{
				"id":          id,
				"name":        empName,
				"employeeNo":  jobNo,
				"jobNumber":   jobNo,
				"deptId":      deptID,
				"deptName":    deptName,
				"postName":    postName,
				"mobile":      mobile,
				"gender":      sex,
				"sex":         sex,
				"status":      uiStatus,
				"entryStatus": entryStatus,
				"workCity":    workCity,
				"factoryName": workAddr,
				"workAddress": workAddr,
				"remark":      remark,
			}
			if entryTime.Valid {
				item["entryDate"] = entryTime.Time.Format("2006-01-02")
				item["entryTime"] = entryTime.Time.Format("2006-01-02 15:04:05")
			}
			list = append(list, item)
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func nullIfBlank(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return strings.TrimSpace(s)
}
