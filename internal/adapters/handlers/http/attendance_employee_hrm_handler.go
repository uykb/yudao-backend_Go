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

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/domain/attendance"
)

func normalizeRemarkPost(remark string) string {
	trimmed := strings.TrimSpace(remark)
	if trimmed == "" {
		return ""
	}
	normalized := strings.ReplaceAll(trimmed, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	parts := make([]string, 0, len(lines))
	for _, ln := range lines {
		if t := strings.TrimSpace(ln); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " / ")
}

func resolvePostNameFromRemark(remark string) string {
	p := normalizeRemarkPost(remark)
	if p == "" || hikvision.IsPlaceholderHikDeptName(p) {
		return "车间员工"
	}
	return p
}

func normalizeInputPostToRemark(postInput string) (remark string, postName string) {
	p := normalizeRemarkPost(postInput)
	if p == "" || p == "车间员工" {
		return "", "车间员工"
	}
	return p, p
}

func (h *AttendanceUIHandler) expandDeptDescendantIDs(ctx context.Context, tenantID, rootDeptID int64) []int64 {
	if rootDeptID <= 0 {
		return nil
	}
	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT id, parent_id FROM system_dept
		WHERE tenant_id = ? AND deleted = 0`, tenantID)
	if err != nil {
		return []int64{rootDeptID}
	}
	defer rows.Close()

	children := make(map[int64][]int64)
	for rows.Next() {
		var id, parentID int64
		if scanErr := rows.Scan(&id, &parentID); scanErr == nil {
			children[parentID] = append(children[parentID], id)
		}
	}

	seen := map[int64]bool{rootDeptID: true}
	queue := []int64{rootDeptID}
	res := []int64{rootDeptID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if !seen[ch] {
				seen[ch] = true
				res = append(res, ch)
				queue = append(queue, ch)
			}
		}
	}
	return res
}

func (h *AttendanceUIHandler) resolveDeptByIDOrFactory(ctx context.Context, tenantID, deptID int64, deptName, factoryName string) (int64, string) {
	if deptID > 0 {
		var name string
		err := h.store.ReadDB.QueryRowContext(ctx, `
			SELECT name FROM system_dept
			WHERE id = ? AND tenant_id = ? AND deleted = 0
			LIMIT 1`, deptID, tenantID).Scan(&name)
		if err == nil && strings.TrimSpace(name) != "" {
			return deptID, strings.TrimSpace(name)
		}
	}

	cleanName := strings.TrimSpace(deptName)
	if cleanName != "" && !hikvision.IsPlaceholderHikDeptName(cleanName) {
		var foundID int64
		var foundName string
		err := h.store.ReadDB.QueryRowContext(ctx, `
			SELECT id, name FROM system_dept
			WHERE tenant_id = ? AND deleted = 0 AND name = ?
			LIMIT 1`, tenantID, cleanName).Scan(&foundID, &foundName)
		if err == nil && foundID > 0 {
			return foundID, strings.TrimSpace(foundName)
		}
		return 0, cleanName
	}

	targetName := "新和生产部"
	if strings.Contains(factoryName, "鳌头") {
		targetName = "鳌头生产部"
	}
	var fallbackID int64
	var fallbackName string
	err := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT id, name FROM system_dept
		WHERE tenant_id = ? AND deleted = 0 AND name = ?
		LIMIT 1`, tenantID, targetName).Scan(&fallbackID, &fallbackName)
	if err == nil && fallbackID > 0 {
		return fallbackID, strings.TrimSpace(fallbackName)
	}
	return 0, targetName
}

func appendDeptIDInClause(where string, args []interface{}, col string, deptIDs []int64) (string, []interface{}) {
	if len(deptIDs) == 0 {
		return where, args
	}
	placeholders := strings.Repeat("?,", len(deptIDs))
	placeholders = placeholders[:len(placeholders)-1]
	where += fmt.Sprintf(" AND %s IN (%s)", col, placeholders)
	for _, id := range deptIDs {
		args = append(args, id)
	}
	return where, args
}

func dedupePositiveIDs(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
		if len(out) >= 500 {
			break
		}
	}
	return out
}

func (h *AttendanceUIHandler) PageEmployee(c *gin.Context) {
	tenantID := getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	} else if pageSize > 200 {
		pageSize = 200
	}
	offset := (pageNo - 1) * pageSize

	empNo := strings.TrimSpace(c.Query("employeeNo"))
	name := strings.TrimSpace(c.Query("name"))
	factory := strings.TrimSpace(c.Query("factoryName"))
	card := strings.TrimSpace(c.Query("cardNumber"))
	statusStr := strings.TrimSpace(c.Query("status"))
	deptIDParam, _ := strconv.ParseInt(strings.TrimSpace(c.Query("deptId")), 10, 64)
	postQ := strings.TrimSpace(c.Query("postName"))
	if postQ == "" {
		postQ = strings.TrimSpace(c.Query("remark"))
	}

	where := "WHERE e.tenant_id = ? AND e.deleted = 0"
	args := []interface{}{tenantID}

	if empNo != "" {
		where += " AND (e.employee_no = ? OR e.employee_no = 'a' || ? OR e.employee_no = 'x' || ?)"
		args = append(args, empNo, empNo, empNo)
	}
	if name != "" {
		where += " AND e.name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if factory != "" {
		if strings.Contains(factory, "鳌头") {
			where += " AND e.factory_name LIKE ?"
			args = append(args, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			where += " AND e.factory_name LIKE ?"
			args = append(args, "%新和%")
		} else {
			where += " AND e.factory_name = ?"
			args = append(args, factory)
		}
	}
	if card != "" {
		where += " AND e.card_number LIKE ?"
		args = append(args, "%"+card+"%")
	}
	if statusStr != "" {
		if st, err := strconv.Atoi(statusStr); err == nil {
			where += " AND e.status = ?"
			args = append(args, st)
		}
	}
	if deptIDParam > 0 {
		deptIDs := h.expandDeptDescendantIDs(c.Request.Context(), tenantID, deptIDParam)
		where, args = appendDeptIDInClause(where, args, "COALESCE(e.dept_id,0)", deptIDs)
	}
	if postQ != "" {
		if postQ == "车间员工" {
			where += " AND (e.remark LIKE ? OR TRIM(COALESCE(e.remark,'')) = '')"
			args = append(args, "%"+postQ+"%")
		} else {
			where += " AND e.remark LIKE ?"
			args = append(args, "%"+postQ+"%")
		}
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM attendance_employee e "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT e.id, e.employee_no, e.name, e.factory_name, COALESCE(e.dept_id,0),
		       COALESCE(NULLIF(d.name,''), e.dept_name, ''),
		       COALESCE(e.card_number,''), COALESCE(e.face_id,''), COALESCE(e.face_url,''), COALESCE(e.hik_person_no,''),
		       COALESCE(e.hik_depart_no,''), COALESCE(e.hik_face_synced,0), COALESCE(e.hik_card_synced,0),
		       COALESCE(e.sync_status,0), COALESCE(e.sync_error,''), COALESCE(e.gender,1), COALESCE(e.mobile,''),
		       COALESCE(e.id_card,''), COALESCE(e.status,0), e.entry_date, COALESCE(e.remark,'')
		FROM attendance_employee e
		LEFT JOIN system_dept d ON e.dept_id = d.id AND d.deleted = 0
		%s
		ORDER BY e.id DESC
		LIMIT ? OFFSET ?`, where)
	args = append(args, pageSize, offset)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id, deptID int64
		var eNo, empName, fName, dName, cardNo, faceID, faceURL, personNo, hikDeptNo, syncErr, mobile, idCard, remark string
		var faceSynced, cardSynced, syncStatus, gender, status int
		var entry db.NullLocalTime
		if err := rows.Scan(&id, &eNo, &empName, &fName, &deptID, &dName, &cardNo, &faceID, &faceURL,
			&personNo, &hikDeptNo, &faceSynced, &cardSynced, &syncStatus, &syncErr, &gender, &mobile, &idCard, &status, &entry, &remark); err == nil {
			item := gin.H{
				"id":            id,
				"employeeNo":    eNo,
				"name":          empName,
				"factoryName":   fName,
				"deptId":        deptID,
				"deptName":      dName,
				"postName":      resolvePostNameFromRemark(remark),
				"cardNumber":    cardNo,
				"faceId":        faceID,
				"faceUrl":       faceURL,
				"hikPersonNo":   personNo,
				"hikDepartNo":   hikDeptNo,
				"hikFaceSynced": faceSynced != 0,
				"hikCardSynced": cardSynced != 0,
				"syncStatus":    syncStatus,
				"syncError":     syncErr,
				"gender":        gender,
				"mobile":        mobile,
				"idCard":        idCard,
				"status":        status,
				"remark":        remark,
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
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, employee_no, name, factory_name, COALESCE(dept_name,'') FROM attendance_employee
		WHERE tenant_id = ? AND deleted = 0 AND status = 0 ORDER BY employee_no ASC`, tenantID)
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
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	var deptID int64
	var eNo, name, fName, dName, card, faceID, faceURL, personNo, hikDeptNo, syncErr, mobile, idCard, remark string
	var faceSynced, cardSynced, syncStatus, gender, status int
	var entry db.NullLocalTime
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT e.employee_no, e.name, e.factory_name, COALESCE(e.dept_id,0), COALESCE(NULLIF(d.name,''), e.dept_name, ''), COALESCE(e.card_number,''),
		       COALESCE(e.face_id,''), COALESCE(e.face_url,''), COALESCE(e.hik_person_no,''),
		       COALESCE(e.hik_depart_no,''), COALESCE(e.hik_face_synced,0), COALESCE(e.hik_card_synced,0),
		       COALESCE(e.sync_status,0), COALESCE(e.sync_error,''), COALESCE(e.gender,1),
		       COALESCE(e.mobile,''), COALESCE(e.id_card,''), COALESCE(e.status,0), e.entry_date, COALESCE(e.remark,'')
		FROM attendance_employee e
		LEFT JOIN system_dept d ON e.dept_id = d.id AND d.deleted = 0
		WHERE e.id = ? AND e.tenant_id = ? AND e.deleted = 0`, id, tenantID).Scan(
		&eNo, &name, &fName, &deptID, &dName, &card, &faceID, &faceURL, &personNo,
		&hikDeptNo, &faceSynced, &cardSynced, &syncStatus, &syncErr, &gender, &mobile, &idCard, &status, &entry, &remark)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": nil})
		return
	}
	item := gin.H{
		"id": id, "employeeNo": eNo, "name": name, "factoryName": fName, "deptId": deptID, "deptName": dName,
		"postName": resolvePostNameFromRemark(remark),
		"cardNumber": card, "faceId": faceID, "faceUrl": faceURL, "hikPersonNo": personNo,
		"hikDepartNo": hikDeptNo, "hikFaceSynced": faceSynced != 0, "hikCardSynced": cardSynced != 0,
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
		DeptID      int64  `json:"deptId"`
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
	if strings.TrimSpace(req.EmployeeNo) == "" || strings.TrimSpace(req.Name) == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "工号和姓名不能为空", "data": nil})
		return
	}
	if strings.TrimSpace(req.FactoryName) == "" {
		req.FactoryName = "新和厂区"
	}
	formattedEmpNo := attendance.FormatFactoryEmployeeNo(attendance.StripFactoryPrefix(req.EmployeeNo), req.FactoryName)
	if formattedEmpNo != "" {
		var dupCnt int
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COUNT(*) FROM attendance_employee
			WHERE tenant_id = ? AND deleted = 0 AND employee_no = ?`,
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
	resolvedDeptID, resolvedDeptName := h.resolveDeptByIDOrFactory(c.Request.Context(), tenantID, req.DeptID, req.DeptName, req.FactoryName)

	newID, err := h.store.WriteQueryRowInt64(c.Request.Context(), `
		INSERT INTO attendance_employee
		(tenant_id, employee_no, name, factory_name, dept_id, dept_name, card_number, face_id, face_url,
		 gender, mobile, id_card, status, entry_date, remark, deleted)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0)
		RETURNING id`,
		tenantID, formattedEmpNo, strings.TrimSpace(req.Name), req.FactoryName,
		resolvedDeptID, resolvedDeptName, req.CardNumber, req.FaceID, req.FaceURL, req.Gender, req.Mobile, req.IDCard, req.Status, entryVal, strings.TrimSpace(req.Remark),
	)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	_, _ = h.syncSingleEmployeeToHrm(c.Request.Context(), tenantID, newID)
	if h.hikService != nil && h.hikService.ShouldAutoSyncEmployee(c.Request.Context(), tenantID, req.FactoryName) {
		go func(tid, eid int64) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _ = h.hikService.SyncEmployeeToHikvision(bgCtx, tid, eid)
		}(tenantID, newID)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *AttendanceUIHandler) UpdateEmployee(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID          int64  `json:"id"`
		EmployeeNo  string `json:"employeeNo"`
		Name        string `json:"name"`
		FactoryName string `json:"factoryName"`
		DeptID      int64  `json:"deptId"`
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
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT employee_no FROM attendance_employee WHERE id = ? AND tenant_id = ? AND deleted = 0`,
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
	resolvedDeptID, resolvedDeptName := h.resolveDeptByIDOrFactory(c.Request.Context(), tenantID, req.DeptID, req.DeptName, req.FactoryName)
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE attendance_employee
		SET employee_no=?, name=?, factory_name=?, dept_id=?, dept_name=?, card_number=?, face_id=?, face_url=?,
		    gender=?, mobile=?, id_card=?, status=?, entry_date=?, remark=?, update_time=datetime('now', '+8 hours')
		WHERE id=? AND tenant_id=? AND deleted=0`,
		formattedEmpNo, req.Name, req.FactoryName, resolvedDeptID, resolvedDeptName, req.CardNumber, req.FaceID, req.FaceURL,
		req.Gender, req.Mobile, req.IDCard, req.Status, entryVal, strings.TrimSpace(req.Remark), req.ID, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}

	_, _ = h.syncSingleEmployeeToHrm(c.Request.Context(), tenantID, req.ID)
	if h.hikService != nil && h.hikService.ShouldAutoSyncEmployee(c.Request.Context(), tenantID, req.FactoryName) {
		go func(tid, eid int64) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _ = h.hikService.SyncEmployeeToHikvision(bgCtx, tid, eid)
		}(tenantID, req.ID)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) DeleteEmployee(c *gin.Context) {
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少 id", "data": false})
		return
	}
	var fName, personNo string
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT COALESCE(factory_name,''), COALESCE(hik_person_no,'')
		FROM attendance_employee WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID).Scan(&fName, &personNo)
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE attendance_employee SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE id = ? AND tenant_id = ?`, id, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	if h.hikService != nil && strings.TrimSpace(personNo) != "" && h.hikService.ShouldAutoSyncEmployee(c.Request.Context(), tenantID, fName) {
		go func(tid, eid int64) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _ = h.hikService.RevokeEmployeeCredentials(bgCtx, tid, eid)
		}(tenantID, id)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *AttendanceUIHandler) RevokeEmployeeHikvision(c *gin.Context) {
	if h.hikService == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "Hikvision service unavailable", "data": false})
		return
	}
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少 id", "data": false})
		return
	}
	ok, err := h.hikService.RevokeEmployeeCredentials(c.Request.Context(), tenantID, id)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": ok})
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

	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT id FROM attendance_employee
		WHERE tenant_id = ? AND deleted = 0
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
	_ = rows.Close()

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
	var entryDate db.NullLocalTime

	err := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT employee_no, name, factory_name, dept_id, COALESCE(dept_name,''), COALESCE(mobile,''),
		       COALESCE(id_card,''), COALESCE(gender,1), COALESCE(status,0), entry_date, COALESCE(remark,'')
		FROM attendance_employee WHERE id = ? AND tenant_id = ? AND deleted = 0`, attEmpID, tenantID).Scan(
		&empNo, &name, &fName, &deptID, &dName, &mobile, &idCard, &gender, &status, &entryDate, &remark)
	if err != nil {
		return 0, err
	}

	var resolvedDeptID interface{}
	if deptID.Valid && deptID.Int64 > 0 {
		resolvedDeptID = deptID.Int64
	} else {
		fallbackDeptID, fallbackDeptName := h.resolveDeptByIDOrFactory(ctx, tenantID, 0, dName, fName)
		if fallbackDeptID > 0 {
			resolvedDeptID = fallbackDeptID
			_, _ = h.store.ExecWrite(ctx, `
				UPDATE attendance_employee SET dept_id = ?, dept_name = ?, update_time = datetime('now', '+8 hours')
				WHERE id = ? AND tenant_id = ? AND COALESCE(dept_id,0) = 0`,
				fallbackDeptID, fallbackDeptName, attEmpID, tenantID)
		}
	}
	postName := resolvePostNameFromRemark(remark)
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
		err = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT id FROM hrm_employee
			WHERE tenant_id = ? AND deleted = 0 AND job_number = ?
			  AND (? = '' OR work_address = ?)
			ORDER BY id ASC LIMIT 1`, tenantID, strings.TrimSpace(empNo), fName, fName).Scan(&existingID)
		if err != nil {
			existingID = 0
		}
	}
	if existingID == 0 {
		err = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT id FROM hrm_employee
			WHERE tenant_id = ? AND deleted = 0 AND name = ?
			  AND (? = '' OR work_address = ?)
			ORDER BY id ASC LIMIT 1`, tenantID, strings.TrimSpace(name), fName, fName).Scan(&existingID)
		if err != nil {
			existingID = 0
		}
	}

	if existingID == 0 {
		return h.store.WriteQueryRowInt64(ctx, `
			INSERT INTO hrm_employee
			(name, job_number, mobile, id_type, id_number, sex, dept_id, post_name,
			 work_city, work_address, entry_status, status, type, entry_time, remark, tenant_id, deleted)
			VALUES (?,?,?,?,?,?,?,?,'广州',?,?,1,1,?,?,?,0)
			RETURNING id`,
			strings.TrimSpace(name), nullIfBlank(empNo), nullIfBlank(mobile), idType, idNumber,
			gender, resolvedDeptID, postName, fName, entryStatus, entryTimeVal, remark, tenantID,
		)
	}

	_, err = h.store.ExecWrite(ctx, `
		UPDATE hrm_employee
		SET name=?, job_number=?, mobile=?, id_type=?, id_number=?, sex=?, dept_id=?, post_name=?,
		    work_city='广州', work_address=?, entry_status=?, status=1, type=1,
		    entry_time=?, remark=?, update_time=datetime('now', '+8 hours')
		WHERE id=?`,
		strings.TrimSpace(name), nullIfBlank(empNo), nullIfBlank(mobile), idType, idNumber,
		gender, resolvedDeptID, postName, fName, entryStatus, entryTimeVal, remark, existingID)
	return existingID, err
}

func (h *AttendanceUIHandler) syncAllLeavesToHrm(ctx context.Context, tenantID int64) error {
	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT id, factory_name, COALESCE(employee_no,''), employee_name, COALESCE(leave_type,'请假'),
		       start_time, end_time, COALESCE(leave_hours,0), approval_status, COALESCE(feishu_instance_code,''), COALESCE(reason,'')
		FROM attendance_leave_record
		WHERE tenant_id = ? AND deleted = 0 ORDER BY id ASC`, tenantID)
	if err != nil {
		return err
	}

	type leaveRow struct {
		id       int64
		fName    string
		empNo    string
		empName  string
		lType    string
		st       string
		et       string
		hrs      float64
		appSt    int
		instCode string
		reason   string
	}
	var items []leaveRow
	for rows.Next() {
		var it leaveRow
		var st, et db.LocalTime
		if err := rows.Scan(&it.id, &it.fName, &it.empNo, &it.empName, &it.lType, &st, &et, &it.hrs, &it.appSt, &it.instCode, &it.reason); err == nil {
			it.st = db.FormatDateTime(st.Time)
			it.et = db.FormatDateTime(et.Time)
			items = append(items, it)
		}
	}
	_ = rows.Close()

	if len(items) == 0 {
		return nil
	}

	return h.store.WithWriteTx(ctx, func(tx *sql.Tx) error {
		for _, it := range items {
			var hrmEmpID int64
			if it.empNo != "" {
				_ = tx.QueryRowContext(ctx, `SELECT id FROM hrm_employee WHERE tenant_id=? AND deleted=0 AND job_number=? AND work_address=? ORDER BY id ASC LIMIT 1`,
					tenantID, it.empNo, it.fName).Scan(&hrmEmpID)
			}
			if hrmEmpID == 0 && it.empName != "" {
				_ = tx.QueryRowContext(ctx, `SELECT id FROM hrm_employee WHERE tenant_id=? AND deleted=0 AND name=? AND work_address=? ORDER BY id ASC LIMIT 1`,
					tenantID, it.empName, it.fName).Scan(&hrmEmpID)
			}
			if hrmEmpID == 0 {
				continue
			}
			procID := it.instCode
			if procID == "" {
				procID = fmt.Sprintf("ATT-%d", it.id)
			}
			days := it.hrs / 8.0
			if days <= 0 {
				days = 1.0
			}
			hrmAppSt := 2
			switch it.appSt {
			case 0:
				hrmAppSt = 1
			case 2:
				hrmAppSt = 3
			case 3:
				hrmAppSt = 4
			default:
				hrmAppSt = 2
			}
			_, _ = tx.ExecContext(ctx, `
				INSERT INTO hrm_attendance_leave
				(employee_id, type, start_time, end_time, day, reason, remark, approval_status, process_instance_id, tenant_id, deleted)
				VALUES (?,?,?,?,?,?,?,?,?,?,0)
				ON CONFLICT (process_instance_id) DO UPDATE SET
				employee_id=excluded.employee_id, type=excluded.type, start_time=excluded.start_time,
				end_time=excluded.end_time, day=excluded.day, reason=excluded.reason,
				approval_status=excluded.approval_status, update_time=datetime('now', '+8 hours')`,
				hrmEmpID, it.lType, it.st, it.et, days, it.reason, "车间考勤联动["+it.fName+"]", hrmAppSt, procID, tenantID)
		}
		return nil
	})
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
	deptIDParam, _ := strconv.ParseInt(strings.TrimSpace(c.Query("deptId")), 10, 64)
	postQ := strings.TrimSpace(c.Query("postName"))

	where := "WHERE h.tenant_id = ? AND h.deleted = 0"
	args := []interface{}{tenantID}

	if name != "" {
		where += " AND h.name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if empNo != "" {
		where += " AND (h.job_number = ? OR h.job_number = 'a' || ? OR h.job_number = 'x' || ?)"
		args = append(args, empNo, empNo, empNo)
	}
	if factory != "" {
		if strings.Contains(factory, "鳌头") {
			where += " AND h.work_address LIKE ?"
			args = append(args, "%鳌头%")
		} else if strings.Contains(factory, "新和") {
			where += " AND h.work_address LIKE ?"
			args = append(args, "%新和%")
		} else {
			where += " AND h.work_address = ?"
			args = append(args, factory)
		}
	}
	if deptIDParam > 0 {
		deptIDs := h.expandDeptDescendantIDs(c.Request.Context(), tenantID, deptIDParam)
		where, args = appendDeptIDInClause(where, args, "COALESCE(h.dept_id,0)", deptIDs)
	}
	if postQ != "" {
		if postQ == "车间员工" {
			where += " AND (h.post_name LIKE ? OR h.remark LIKE ? OR TRIM(COALESCE(h.post_name,'')) = '')"
			args = append(args, "%"+postQ+"%", "%"+postQ+"%")
		} else {
			where += " AND (h.post_name LIKE ? OR h.remark LIKE ?)"
			args = append(args, "%"+postQ+"%", "%"+postQ+"%")
		}
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM hrm_employee h "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT h.id, h.name, COALESCE(h.job_number,''), COALESCE(h.dept_id,0),
		       COALESCE(d.name, ''), COALESCE(h.post_name,''),
		       COALESCE(h.mobile,''), COALESCE(h.sex,1), COALESCE(h.entry_status,1),
		       COALESCE(h.work_city,'广州'), COALESCE(h.work_address,''), h.entry_time, COALESCE(h.remark,'')
		FROM hrm_employee h
		LEFT JOIN system_dept d ON h.dept_id = d.id AND d.deleted = 0
		%s
		ORDER BY h.id DESC
		LIMIT ? OFFSET ?`, where)
	args = append(args, pageSize, offset)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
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
		var entryTime db.NullLocalTime
		if err := rows.Scan(&id, &empName, &jobNo, &deptID, &deptName, &postName, &mobile, &sex, &entryStatus,
			&workCity, &workAddr, &entryTime, &remark); err == nil {
			uiStatus := 0 // 0=在职
			if entryStatus == 4 {
				uiStatus = 1 // 1=离职
			}
			resolvedPost := normalizeRemarkPost(postName)
			if resolvedPost == "" || hikvision.IsPlaceholderHikDeptName(resolvedPost) {
				resolvedPost = resolvePostNameFromRemark(remark)
			}
			item := gin.H{
				"id":          id,
				"name":        empName,
				"employeeNo":  jobNo,
				"jobNumber":   jobNo,
				"deptId":      deptID,
				"deptName":    deptName,
				"postName":    resolvedPost,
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

func (h *AttendanceUIHandler) lookupSystemDeptName(ctx context.Context, tenantID, deptID int64) (string, bool) {
	if deptID <= 0 {
		return "", false
	}
	var name string
	err := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT name FROM system_dept WHERE id = ? AND tenant_id = ? AND deleted = 0 LIMIT 1`,
		deptID, tenantID).Scan(&name)
	if err != nil || strings.TrimSpace(name) == "" {
		return "", false
	}
	return strings.TrimSpace(name), true
}

// BatchUpdateAttendanceEmployeeOrg PUT /admin-api/attendance/employee/batch-update-org
func (h *AttendanceUIHandler) BatchUpdateAttendanceEmployeeOrg(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		IDs        []int64 `json:"ids"`
		UpdateDept bool    `json:"updateDept"`
		DeptID     int64   `json:"deptId"`
		UpdatePost bool    `json:"updatePost"`
		PostName   string  `json:"postName"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误", "data": 0})
		return
	}
	validIDs := dedupePositiveIDs(req.IDs)
	if len(validIDs) == 0 || (!req.UpdateDept && !req.UpdatePost) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请选择员工并指定需要修改的部门或岗位", "data": 0})
		return
	}

	var deptName string
	if req.UpdateDept {
		var ok bool
		deptName, ok = h.lookupSystemDeptName(c.Request.Context(), tenantID, req.DeptID)
		if !ok {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "所选部门不存在", "data": 0})
			return
		}
	}
	remarkVal, resolvedPost := normalizeInputPostToRemark(req.PostName)

	var affected int64
	err := h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		for _, id := range validIDs {
			var empNo string
			if qErr := tx.QueryRowContext(c.Request.Context(), `
				SELECT COALESCE(employee_no,'') FROM attendance_employee
				WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID).Scan(&empNo); qErr != nil {
				continue
			}
			switch {
			case req.UpdateDept && req.UpdatePost:
				if _, e := tx.ExecContext(c.Request.Context(), `
					UPDATE attendance_employee
					SET dept_id = ?, dept_name = ?, remark = ?, update_time = datetime('now', '+8 hours')
					WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.DeptID, deptName, remarkVal, id, tenantID); e != nil {
					return e
				}
				if strings.TrimSpace(empNo) != "" {
					if _, e := tx.ExecContext(c.Request.Context(), `
						UPDATE hrm_employee
						SET dept_id = ?, post_name = ?, remark = ?, update_time = datetime('now', '+8 hours')
						WHERE tenant_id = ? AND deleted = 0 AND job_number = ?`, req.DeptID, resolvedPost, remarkVal, tenantID, empNo); e != nil {
						return e
					}
				}
			case req.UpdateDept:
				if _, e := tx.ExecContext(c.Request.Context(), `
					UPDATE attendance_employee
					SET dept_id = ?, dept_name = ?, update_time = datetime('now', '+8 hours')
					WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.DeptID, deptName, id, tenantID); e != nil {
					return e
				}
				if strings.TrimSpace(empNo) != "" {
					if _, e := tx.ExecContext(c.Request.Context(), `
						UPDATE hrm_employee
						SET dept_id = ?, update_time = datetime('now', '+8 hours')
						WHERE tenant_id = ? AND deleted = 0 AND job_number = ?`, req.DeptID, tenantID, empNo); e != nil {
						return e
					}
				}
			case req.UpdatePost:
				if _, e := tx.ExecContext(c.Request.Context(), `
					UPDATE attendance_employee
					SET remark = ?, update_time = datetime('now', '+8 hours')
					WHERE id = ? AND tenant_id = ? AND deleted = 0`, remarkVal, id, tenantID); e != nil {
					return e
				}
				if strings.TrimSpace(empNo) != "" {
					if _, e := tx.ExecContext(c.Request.Context(), `
						UPDATE hrm_employee
						SET post_name = ?, remark = ?, update_time = datetime('now', '+8 hours')
						WHERE tenant_id = ? AND deleted = 0 AND job_number = ?`, resolvedPost, remarkVal, tenantID, empNo); e != nil {
						return e
					}
				}
			}
			affected++
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": 0})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": affected})
}

// UpdateHrmEmployeeOrg PUT /admin-api/hrm/employee/update-org
func (h *AttendanceUIHandler) UpdateHrmEmployeeOrg(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID       int64  `json:"id"`
		DeptID   int64  `json:"deptId"`
		PostName string `json:"postName"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数 id 无效", "data": false})
		return
	}

	var jobNo, workAddr string
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT COALESCE(job_number,''), COALESCE(work_address,'')
		FROM hrm_employee WHERE id = ? AND tenant_id = ? AND deleted = 0`,
		req.ID, tenantID).Scan(&jobNo, &workAddr)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "员工档案不存在", "data": false})
		return
	}

	var resolvedDeptID int64
	var resolvedDeptName string
	if req.DeptID > 0 {
		var ok bool
		resolvedDeptName, ok = h.lookupSystemDeptName(c.Request.Context(), tenantID, req.DeptID)
		if !ok {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "所选部门不存在", "data": false})
			return
		}
		resolvedDeptID = req.DeptID
	} else {
		resolvedDeptID, resolvedDeptName = h.resolveDeptByIDOrFactory(c.Request.Context(), tenantID, 0, "", workAddr)
	}
	remarkVal, resolvedPost := normalizeInputPostToRemark(req.PostName)

	err = h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(c.Request.Context(), `
			UPDATE hrm_employee
			SET dept_id = ?, post_name = ?, remark = ?, update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ? AND deleted = 0`,
			resolvedDeptID, resolvedPost, remarkVal, req.ID, tenantID); e != nil {
			return e
		}
		if strings.TrimSpace(jobNo) != "" {
			if _, e := tx.ExecContext(c.Request.Context(), `
				UPDATE attendance_employee
				SET dept_id = ?, dept_name = ?, remark = ?, update_time = datetime('now', '+8 hours')
				WHERE tenant_id = ? AND deleted = 0 AND employee_no = ?`,
				resolvedDeptID, resolvedDeptName, remarkVal, tenantID, jobNo); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// BatchUpdateHrmEmployeeOrg PUT /admin-api/hrm/employee/batch-update-org
func (h *AttendanceUIHandler) BatchUpdateHrmEmployeeOrg(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		IDs        []int64 `json:"ids"`
		UpdateDept bool    `json:"updateDept"`
		DeptID     int64   `json:"deptId"`
		UpdatePost bool    `json:"updatePost"`
		PostName   string  `json:"postName"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误", "data": 0})
		return
	}
	validIDs := dedupePositiveIDs(req.IDs)
	if len(validIDs) == 0 || (!req.UpdateDept && !req.UpdatePost) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请选择员工并指定需要修改的部门或岗位", "data": 0})
		return
	}

	var deptName string
	if req.UpdateDept {
		var ok bool
		deptName, ok = h.lookupSystemDeptName(c.Request.Context(), tenantID, req.DeptID)
		if !ok {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "所选部门不存在", "data": 0})
			return
		}
	}
	remarkVal, resolvedPost := normalizeInputPostToRemark(req.PostName)

	var affected int64
	err := h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		for _, id := range validIDs {
			var jobNo string
			if qErr := tx.QueryRowContext(c.Request.Context(), `
				SELECT COALESCE(job_number,'') FROM hrm_employee
				WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID).Scan(&jobNo); qErr != nil {
				continue
			}
			switch {
			case req.UpdateDept && req.UpdatePost:
				if _, e := tx.ExecContext(c.Request.Context(), `
					UPDATE hrm_employee
					SET dept_id = ?, post_name = ?, remark = ?, update_time = datetime('now', '+8 hours')
					WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.DeptID, resolvedPost, remarkVal, id, tenantID); e != nil {
					return e
				}
				if strings.TrimSpace(jobNo) != "" {
					if _, e := tx.ExecContext(c.Request.Context(), `
						UPDATE attendance_employee
						SET dept_id = ?, dept_name = ?, remark = ?, update_time = datetime('now', '+8 hours')
						WHERE tenant_id = ? AND deleted = 0 AND employee_no = ?`, req.DeptID, deptName, remarkVal, tenantID, jobNo); e != nil {
						return e
					}
				}
			case req.UpdateDept:
				if _, e := tx.ExecContext(c.Request.Context(), `
					UPDATE hrm_employee
					SET dept_id = ?, update_time = datetime('now', '+8 hours')
					WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.DeptID, id, tenantID); e != nil {
					return e
				}
				if strings.TrimSpace(jobNo) != "" {
					if _, e := tx.ExecContext(c.Request.Context(), `
						UPDATE attendance_employee
						SET dept_id = ?, dept_name = ?, update_time = datetime('now', '+8 hours')
						WHERE tenant_id = ? AND deleted = 0 AND employee_no = ?`, req.DeptID, deptName, tenantID, jobNo); e != nil {
						return e
					}
				}
			case req.UpdatePost:
				if _, e := tx.ExecContext(c.Request.Context(), `
					UPDATE hrm_employee
					SET post_name = ?, remark = ?, update_time = datetime('now', '+8 hours')
					WHERE id = ? AND tenant_id = ? AND deleted = 0`, resolvedPost, remarkVal, id, tenantID); e != nil {
					return e
				}
				if strings.TrimSpace(jobNo) != "" {
					if _, e := tx.ExecContext(c.Request.Context(), `
						UPDATE attendance_employee
						SET remark = ?, update_time = datetime('now', '+8 hours')
						WHERE tenant_id = ? AND deleted = 0 AND employee_no = ?`, remarkVal, tenantID, jobNo); e != nil {
						return e
					}
				}
			}
			affected++
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": 0})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": affected})
}
