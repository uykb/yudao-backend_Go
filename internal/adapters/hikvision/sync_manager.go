package hikvision

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"yw-attendance-engine/internal/domain/attendance"
)

// HikDepartDTO represents the department node returned by /team/v1/depart/getDepartDetail.
type HikDepartDTO struct {
	ID         int64  `json:"id"`
	DepartNo   string `json:"departNo"`
	DepartName string `json:"departName"`
	ParentID   int64  `json:"parentId"`
	Level      int    `json:"level"`
	Path       string `json:"path"`
}

// HikDeptMappingDTO represents a row in attendance_hik_dept_mapping.
type HikDeptMappingDTO struct {
	ID             int64  `json:"id"`
	FactoryCode    string `json:"factoryCode"`
	FactoryName    string `json:"factoryName"`
	LocalDeptName  string `json:"localDeptName"`
	HikDepartNo    string `json:"hikDepartNo"`
	HikDepartName  string `json:"hikDepartName"`
	ParentDepartNo string `json:"parentDepartNo"`
	IsRoot         bool   `json:"isRoot"`
	Remark         string `json:"remark"`
}

// PullPersonsResult summarizes reverse reconciliation from Hikvision cloud.
type PullPersonsResult struct {
	FactoryCode string `json:"factoryCode"`
	FactoryName string `json:"factoryName"`
	TotalPulled int    `json:"totalPulled"`
	Matched     int    `json:"matched"`
	Inserted    int    `json:"inserted"`
	Updated     int    `json:"updated"`
}

// ShouldAutoSyncEmployee checks whether the target factory has auto-sync + User-Access-Token credentials ready.
func (s *Service) ShouldAutoSyncEmployee(ctx context.Context, tenantID int64, factoryName string) bool {
	fCode := normalizeFactoryCode(factoryName)
	cfg, err := s.getDecryptedConfig(ctx, tenantID, fCode)
	if err != nil || cfg == nil || !cfg.Enabled || !cfg.AutoSyncEmployee {
		return false
	}
	return strings.TrimSpace(cfg.AuthUsername) != "" &&
		strings.TrimSpace(cfg.AuthPassword) != "" &&
		strings.TrimSpace(cfg.AuthRedirectURL) != ""
}

var hikPlaceholderDeptTokens = map[string]struct{}{
	"广州耀威塑胶有限公司": {},
	"耀威的互联":      {},
	"广州耀威":       {},
	"广州耀威包装有限公司": {},
	"排班打卡":       {},
	"耀威车间":       {},
	"飞书打卡":       {},
	"默认根组织":      {},
	"默认空间":       {},
	"未分组":        {},
	"全部人员":       {},
}

// IsPlaceholderHikDeptName reports whether a Hikvision department path consists solely of placeholder/root tokens.
func IsPlaceholderHikDeptName(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true
	}
	parts := strings.Split(trimmed, "/")
	hasNonEmpty := false
	for _, p := range parts {
		tok := strings.TrimSpace(p)
		if tok == "" {
			continue
		}
		hasNonEmpty = true
		if _, ok := hikPlaceholderDeptTokens[tok]; !ok {
			return false
		}
	}
	return hasNonEmpty
}

// ExtractMeaningfulHikDeptName strips Hikvision placeholder root segments and returns the meaningful sub-department name if any.
func ExtractMeaningfulHikDeptName(raw string) string {
	if IsPlaceholderHikDeptName(raw) {
		return ""
	}
	parts := strings.Split(strings.TrimSpace(raw), "/")
	meaningful := make([]string, 0, len(parts))
	for _, p := range parts {
		tok := strings.TrimSpace(p)
		if tok == "" {
			continue
		}
		if _, ok := hikPlaceholderDeptTokens[tok]; ok {
			continue
		}
		meaningful = append(meaningful, tok)
	}
	if len(meaningful) == 0 {
		return ""
	}
	return meaningful[len(meaningful)-1]
}

func (s *Service) resolveSystemDeptForEmployee(ctx context.Context, tenantID int64, empName, factoryName, rawHikDept string) (int64, string) {
	if s != nil && s.store != nil && s.store.ReadDB != nil {
		// 1. 优先匹配飞书已同步用户的真实职能部门（排除两厂生产部避免跨厂区误匹配）
		if nameTrim := strings.TrimSpace(empName); nameTrim != "" {
			var deptID int64
			var deptName string
			err := s.store.ReadDB.QueryRowContext(ctx, `
				SELECT d.id, d.name
				FROM system_users u
				JOIN system_dept d ON d.id = u.dept_id AND d.deleted = 0
				WHERE u.tenant_id = ? AND u.deleted = 0
				  AND TRIM(u.nickname) = TRIM(?)
				  AND u.dept_id > 0
				  AND d.name NOT IN ('新和生产部', '鳌头生产部')
				ORDER BY u.id ASC LIMIT 1`, tenantID, nameTrim).Scan(&deptID, &deptName)
			if err == nil && deptID > 0 && strings.TrimSpace(deptName) != "" {
				return deptID, strings.TrimSpace(deptName)
			}
		}

		// 2. 其次解析海康真实子部门名（非占位词）
		if subName := ExtractMeaningfulHikDeptName(rawHikDept); subName != "" {
			var deptID int64
			var deptName string
			err := s.store.ReadDB.QueryRowContext(ctx, `
				SELECT id, name FROM system_dept
				WHERE tenant_id = ? AND deleted = 0 AND name = ?
				LIMIT 1`, tenantID, subName).Scan(&deptID, &deptName)
			if err == nil && deptID > 0 {
				return deptID, strings.TrimSpace(deptName)
			}
			return 0, subName
		}
	}

	// 3. 默认按厂区归入「鳌头生产部」/「新和生产部」
	targetName := "新和生产部"
	if strings.Contains(factoryName, "鳌头") {
		targetName = "鳌头生产部"
	}
	if s != nil && s.store != nil && s.store.ReadDB != nil {
		var deptID int64
		var deptName string
		err := s.store.ReadDB.QueryRowContext(ctx, `
			SELECT id, name FROM system_dept
			WHERE tenant_id = ? AND deleted = 0 AND name = ?
			LIMIT 1`, tenantID, targetName).Scan(&deptID, &deptName)
		if err == nil && deptID > 0 {
			return deptID, strings.TrimSpace(deptName)
		}
	}
	return 0, targetName
}

// DiscoverRootDepart fetches root department metadata via GET /team/v1/depart/getDepartDetail
// and saves root_depart_no / root_depart_name onto attendance_hikvision_config & attendance_hik_dept_mapping.
func (s *Service) DiscoverRootDepart(ctx context.Context, tenantID int64, factoryCode string) (*HikDepartDTO, error) {
	fCode := normalizeFactoryCode(factoryCode)
	fName := factoryNameFromCode(fCode)
	rawData, err := s.callHikAPI(ctx, tenantID, fCode, "GET", "/team/v1/depart/getDepartDetail", nil, false)
	if err != nil {
		return nil, err
	}
	var dept HikDepartDTO
	if err := json.Unmarshal(rawData, &dept); err != nil {
		return nil, fmt.Errorf("解析海康根组织失败: %w", err)
	}
	if strings.TrimSpace(dept.DepartNo) == "" {
		return nil, errors.New("海康未返回有效 root departNo")
	}

	_, _ = s.store.ExecWrite(ctx, `
		UPDATE attendance_hikvision_config
		SET root_depart_no = ?, root_depart_name = ?, update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND factory_code = ? AND deleted = 0`,
		strings.TrimSpace(dept.DepartNo), strings.TrimSpace(dept.DepartName), tenantID, fCode)

	_, _ = s.store.ExecWrite(ctx, `
		INSERT INTO attendance_hik_dept_mapping
		(tenant_id, factory_code, factory_name, local_dept_name, hik_depart_no, hik_depart_name, parent_depart_no, is_root, remark, deleted)
		VALUES (?, ?, ?, '默认根组织', ?, ?, '', 1, '自动探测海康根组织', 0)
		ON CONFLICT (tenant_id, factory_code, local_dept_name) DO UPDATE SET
			hik_depart_no = excluded.hik_depart_no,
			hik_depart_name = excluded.hik_depart_name,
			is_root = 1,
			deleted = 0,
			update_time = datetime('now', '+8 hours')`,
		tenantID, fCode, fName, strings.TrimSpace(dept.DepartNo), strings.TrimSpace(dept.DepartName))

	return &dept, nil
}

// ListDeptMappings lists all active department mappings for a tenant (optionally filtered by factoryCode).
func (s *Service) ListDeptMappings(ctx context.Context, tenantID int64, factoryCode string) ([]HikDeptMappingDTO, error) {
	where := `WHERE tenant_id = ? AND deleted = 0`
	args := []interface{}{tenantID}
	if strings.TrimSpace(factoryCode) != "" {
		where += ` AND factory_code = ?`
		args = append(args, normalizeFactoryCode(factoryCode))
	}
	rows, err := s.store.ReadDB.QueryContext(ctx, `
		SELECT id, factory_code, factory_name, local_dept_name, hik_depart_no,
		       COALESCE(hik_depart_name,''), COALESCE(parent_depart_no,''), COALESCE(is_root,0), COALESCE(remark,'')
		FROM attendance_hik_dept_mapping `+where+` ORDER BY factory_code ASC, is_root DESC, id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []HikDeptMappingDTO
	for rows.Next() {
		var m HikDeptMappingDTO
		var isRoot int
		if err := rows.Scan(&m.ID, &m.FactoryCode, &m.FactoryName, &m.LocalDeptName, &m.HikDepartNo,
			&m.HikDepartName, &m.ParentDepartNo, &isRoot, &m.Remark); err == nil {
			m.IsRoot = isRoot != 0
			list = append(list, m)
		}
	}
	if list == nil {
		list = []HikDeptMappingDTO{}
	}
	return list, nil
}

// SaveDeptMapping upserts a local workshop department -> Hikvision departNo mapping.
func (s *Service) SaveDeptMapping(ctx context.Context, tenantID int64, req HikDeptMappingDTO) error {
	fCode := normalizeFactoryCode(req.FactoryCode)
	fName := factoryNameFromCode(fCode)
	localDept := strings.TrimSpace(req.LocalDeptName)
	hikNo := strings.TrimSpace(req.HikDepartNo)
	if localDept == "" || hikNo == "" {
		return errors.New("本地车间部门名称和海康部门编号均不能为空")
	}
	isRootInt := 0
	if req.IsRoot {
		isRootInt = 1
	}
	_, err := s.store.ExecWrite(ctx, `
		INSERT INTO attendance_hik_dept_mapping
		(tenant_id, factory_code, factory_name, local_dept_name, hik_depart_no, hik_depart_name, parent_depart_no, is_root, remark, deleted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT (tenant_id, factory_code, local_dept_name) DO UPDATE SET
			factory_name = excluded.factory_name,
			hik_depart_no = excluded.hik_depart_no,
			hik_depart_name = excluded.hik_depart_name,
			parent_depart_no = excluded.parent_depart_no,
			is_root = excluded.is_root,
			remark = excluded.remark,
			deleted = 0,
			update_time = datetime('now', '+8 hours')`,
		tenantID, fCode, fName, localDept, hikNo, strings.TrimSpace(req.HikDepartName),
		strings.TrimSpace(req.ParentDepartNo), isRootInt, strings.TrimSpace(req.Remark))
	return err
}

// CreateHikDepartment creates a sub-department under the factory's Hikvision root/parent department and binds it.
func (s *Service) CreateHikDepartment(ctx context.Context, tenantID int64, factoryCode, localDeptName, parentDepartNo string) (*HikDeptMappingDTO, error) {
	fCode := normalizeFactoryCode(factoryCode)
	fName := factoryNameFromCode(fCode)
	deptName := strings.TrimSpace(localDeptName)
	if deptName == "" {
		return nil, errors.New("部门名称不能为空")
	}
	parentNo := strings.TrimSpace(parentDepartNo)
	if parentNo == "" {
		cfg, _ := s.getRawConfigByFactory(ctx, tenantID, fCode)
		if cfg != nil {
			parentNo = strings.TrimSpace(cfg.RootDepartNo)
		}
		if parentNo == "" {
			if root, err := s.DiscoverRootDepart(ctx, tenantID, fCode); err == nil && root != nil {
				parentNo = root.DepartNo
			}
		}
	}
	if parentNo == "" {
		return nil, errors.New("未探测到海康根组织编号，请先执行根组织探测")
	}

	rawData, err := s.callHikAPI(ctx, tenantID, fCode, "POST", "/team/v1/depart/add", map[string]interface{}{
		"departName":     deptName,
		"parentDepartNo": parentNo,
	}, true)
	if err != nil {
		return nil, err
	}

	var respMap map[string]interface{}
	_ = json.Unmarshal(rawData, &respMap)
	hikNo := getString(respMap, "departNo")
	if hikNo == "" {
		var strVal string
		if json.Unmarshal(rawData, &strVal) == nil {
			hikNo = strings.TrimSpace(strVal)
		}
	}
	if hikNo == "" {
		return nil, errors.New("海康创建部门成功但未返回 departNo")
	}

	mapping := HikDeptMappingDTO{
		FactoryCode:    fCode,
		FactoryName:    fName,
		LocalDeptName:  deptName,
		HikDepartNo:    hikNo,
		HikDepartName:  deptName,
		ParentDepartNo: parentNo,
		Remark:         "集中平台自动创建并绑定",
	}
	if err := s.SaveDeptMapping(ctx, tenantID, mapping); err != nil {
		return nil, err
	}
	return &mapping, nil
}

func (s *Service) resolveEmployeeDepartNo(ctx context.Context, tenantID int64, factoryCode, localDeptName string) string {
	fCode := normalizeFactoryCode(factoryCode)
	deptTrim := strings.TrimSpace(localDeptName)
	if deptTrim != "" {
		var mappedNo string
		err := s.store.ReadDB.QueryRowContext(ctx, `
			SELECT hik_depart_no FROM attendance_hik_dept_mapping
			WHERE tenant_id = ? AND factory_code = ? AND local_dept_name = ? AND deleted = 0
			LIMIT 1`, tenantID, fCode, deptTrim).Scan(&mappedNo)
		if err == nil && strings.TrimSpace(mappedNo) != "" {
			return strings.TrimSpace(mappedNo)
		}
	}

	var rootNo string
	_ = s.store.ReadDB.QueryRowContext(ctx, `
		SELECT COALESCE(root_depart_no,'') FROM attendance_hikvision_config
		WHERE tenant_id = ? AND factory_code = ? AND deleted = 0
		LIMIT 1`, tenantID, fCode).Scan(&rootNo)
	if strings.TrimSpace(rootNo) != "" {
		return strings.TrimSpace(rootNo)
	}

	if root, err := s.DiscoverRootDepart(ctx, tenantID, fCode); err == nil && root != nil && strings.TrimSpace(root.DepartNo) != "" {
		return strings.TrimSpace(root.DepartNo)
	}
	return ""
}

func (s *Service) updateEmployeeSyncState(
	ctx context.Context,
	tenantID, empID int64,
	personNo, departNo string,
	faceSynced, cardSynced, syncStatus int,
	syncErr string,
) {
	_, _ = s.store.ExecWrite(ctx, `
		UPDATE attendance_employee
		SET hik_person_no = ?, hik_depart_no = ?, hik_face_synced = ?, hik_card_synced = ?,
		    sync_status = ?, sync_error = ?, sync_time = datetime('now', '+8 hours'),
		    update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ?`,
		strings.TrimSpace(personNo), strings.TrimSpace(departNo), faceSynced, cardSynced,
		syncStatus, strings.TrimSpace(syncErr), empID, tenantID)
}

// SyncEmployeeToHikvision synchronizes employee create/update, department binding,
// face/card credentials (with strict error reporting), or revokes credentials if resigned.
func (s *Service) SyncEmployeeToHikvision(ctx context.Context, tenantID, empID int64) (bool, error) {
	var empNo, name, fName, deptName, mobile, idCard, cardNo, faceURL, personNo, hikDeptNo string
	var gender, status int
	err := s.store.ReadDB.QueryRowContext(ctx, `
		SELECT employee_no, name, factory_name, COALESCE(dept_name,''), COALESCE(mobile,''), COALESCE(id_card,''),
		       COALESCE(card_number,''), COALESCE(face_url,''), COALESCE(hik_person_no,''), COALESCE(hik_depart_no,''),
		       COALESCE(gender, 1), COALESCE(status, 0)
		FROM attendance_employee WHERE id = ? AND tenant_id = ? AND deleted = 0`, empID, tenantID).Scan(
		&empNo, &name, &fName, &deptName, &mobile, &idCard, &cardNo, &faceURL, &personNo, &hikDeptNo, &gender, &status,
	)
	if err != nil {
		return false, err
	}

	if status == 1 {
		return s.RevokeEmployeeCredentials(ctx, tenantID, empID)
	}

	fCode := normalizeFactoryCode(fName)
	departNo := s.resolveEmployeeDepartNo(ctx, tenantID, fCode, deptName)
	if departNo == "" {
		departNo = strings.TrimSpace(hikDeptNo)
	}
	if departNo == "" {
		s.updateEmployeeSyncState(ctx, tenantID, empID, personNo, "", 0, 0, 2, "未能探测到海康组织编号，请先在配置中心测试连接或探测根组织")
		return false, nil
	}

	sex := 1
	if gender == 2 {
		sex = 2
	}
	jobNumber := attendance.StripFactoryPrefix(empNo)

	if strings.TrimSpace(personNo) == "" {
		body := map[string]interface{}{
			"personName": strings.TrimSpace(name),
			"jobNumber":  jobNumber,
			"departNo":   departNo,
			"sex":        sex,
		}
		if strings.TrimSpace(mobile) != "" {
			body["phone"] = strings.TrimSpace(mobile)
		}
		if strings.TrimSpace(idCard) != "" {
			body["idCard"] = strings.TrimSpace(idCard)
		}
		rawData, addErr := s.callHikAPI(ctx, tenantID, fCode, "POST", "/team/v1/person/add", body, true)
		if addErr != nil {
			s.updateEmployeeSyncState(ctx, tenantID, empID, "", departNo, 0, 0, 2, "创建海康人员失败: "+addErr.Error())
			return false, nil
		}
		var addMap map[string]interface{}
		_ = json.Unmarshal(rawData, &addMap)
		personNo = getString(addMap, "personNo")
		if personNo == "" {
			var strVal string
			if json.Unmarshal(rawData, &strVal) == nil {
				personNo = strings.TrimSpace(strVal)
			}
		}
		if personNo == "" {
			s.updateEmployeeSyncState(ctx, tenantID, empID, "", departNo, 0, 0, 2, "创建海康人员成功但未返回 personNo")
			return false, nil
		}
	} else {
		updBody := map[string]interface{}{
			"personNo":   strings.TrimSpace(personNo),
			"personName": strings.TrimSpace(name),
			"jobNumber":  jobNumber,
			"departNo":   departNo,
			"sex":        sex,
		}
		if strings.TrimSpace(mobile) != "" {
			updBody["phone"] = strings.TrimSpace(mobile)
		}
		if strings.TrimSpace(idCard) != "" {
			updBody["idCard"] = strings.TrimSpace(idCard)
		}
		if _, updErr := s.callHikAPI(ctx, tenantID, fCode, "POST", "/team/v1/person/update", updBody, true); updErr != nil {
			s.updateEmployeeSyncState(ctx, tenantID, empID, personNo, departNo, 0, 0, 2, "更新海康人员资料失败: "+updErr.Error())
			return false, nil
		}
	}

	var credErrors []string
	faceSynced := 0
	if strings.TrimSpace(faceURL) != "" {
		if _, fErr := s.callHikAPI(ctx, tenantID, fCode, "POST", "/team/v1/person/addIdentification", map[string]interface{}{
			"personNo": personNo,
			"type":     3,
			"content":  strings.TrimSpace(faceURL),
		}, true); fErr != nil {
			credErrors = append(credErrors, "人脸下发失败: "+fErr.Error())
		} else {
			faceSynced = 1
		}
	}

	cardSynced := 0
	if strings.TrimSpace(cardNo) != "" {
		if _, cErr := s.callHikAPI(ctx, tenantID, fCode, "POST", "/team/v1/person/addIdentification", map[string]interface{}{
			"personNo": personNo,
			"type":     1,
			"content":  strings.TrimSpace(cardNo),
		}, true); cErr != nil {
			credErrors = append(credErrors, "门禁卡下发失败: "+cErr.Error())
		} else {
			cardSynced = 1
		}
	}

	if len(credErrors) > 0 {
		s.updateEmployeeSyncState(ctx, tenantID, empID, personNo, departNo, faceSynced, cardSynced, 2, strings.Join(credErrors, "；"))
		return false, nil
	}

	s.updateEmployeeSyncState(ctx, tenantID, empID, personNo, departNo, faceSynced, cardSynced, 1, "")
	return true, nil
}

// RevokeEmployeeCredentials removes face & card credentials from Hikvision for resigned/deleted employees.
func (s *Service) RevokeEmployeeCredentials(ctx context.Context, tenantID, empID int64) (bool, error) {
	var fName, personNo, hikDeptNo, cardNo, faceURL string
	err := s.store.ReadDB.QueryRowContext(ctx, `
		SELECT factory_name, COALESCE(hik_person_no,''), COALESCE(hik_depart_no,''),
		       COALESCE(card_number,''), COALESCE(face_url,'')
		FROM attendance_employee WHERE id = ? AND tenant_id = ?`, empID, tenantID).Scan(
		&fName, &personNo, &hikDeptNo, &cardNo, &faceURL,
	)
	if err != nil {
		return false, err
	}
	personNo = strings.TrimSpace(personNo)
	if personNo == "" {
		s.updateEmployeeSyncState(ctx, tenantID, empID, "", hikDeptNo, 0, 0, 3, "")
		return true, nil
	}

	fCode := normalizeFactoryCode(fName)
	var revokeErrs []string
	deleteCredential := func(credType int, label string) {
		_, delErr := s.callHikAPI(ctx, tenantID, fCode, "POST", "/team/v1/person/deleteIdentification", map[string]interface{}{
			"personNo": personNo,
			"type":     credType,
		}, true)
		if delErr != nil {
			msg := delErr.Error()
			if strings.Contains(msg, "不存在") || strings.Contains(msg, "未绑定") || strings.Contains(msg, "not found") {
				return
			}
			revokeErrs = append(revokeErrs, label+"回收失败: "+msg)
		}
	}

	if strings.TrimSpace(faceURL) != "" {
		deleteCredential(3, "人脸")
	}
	if strings.TrimSpace(cardNo) != "" {
		deleteCredential(1, "门禁卡")
	}
	if strings.TrimSpace(faceURL) == "" && strings.TrimSpace(cardNo) == "" {
		deleteCredential(3, "人脸")
		deleteCredential(1, "门禁卡")
	}

	if len(revokeErrs) > 0 {
		s.updateEmployeeSyncState(ctx, tenantID, empID, personNo, hikDeptNo, 0, 0, 2, strings.Join(revokeErrs, "；"))
		return false, nil
	}
	s.updateEmployeeSyncState(ctx, tenantID, empID, personNo, hikDeptNo, 0, 0, 3, "")
	return true, nil
}

func extractPersonList(raw json.RawMessage) []map[string]interface{} {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []map[string]interface{}
		if json.Unmarshal(raw, &arr) == nil {
			return arr
		}
		return nil
	}
	var obj map[string]interface{}
	if json.Unmarshal(raw, &obj) == nil {
		for _, k := range []string{"list", "records", "rows", "data"} {
			if items := asMapSlice(obj[k]); len(items) > 0 {
				return items
			}
		}
	}
	return nil
}

// PullPersonsFromHikvision pulls personnel directory from Hikvision cloud and reconciles local attendance_employee.
func (s *Service) PullPersonsFromHikvision(ctx context.Context, tenantID int64, factoryCode string) (*PullPersonsResult, error) {
	fCode := normalizeFactoryCode(factoryCode)
	fName := factoryNameFromCode(fCode)
	res := &PullPersonsResult{
		FactoryCode: fCode,
		FactoryName: fName,
	}

	rootDepartNo := ""
	if cfg, _ := s.getRawConfigByFactory(ctx, tenantID, fCode); cfg != nil {
		rootDepartNo = strings.TrimSpace(cfg.RootDepartNo)
	}
	if rootDepartNo == "" {
		if root, dErr := s.DiscoverRootDepart(ctx, tenantID, fCode); dErr == nil && root != nil {
			rootDepartNo = strings.TrimSpace(root.DepartNo)
		}
	}
	if rootDepartNo == "" {
		return nil, errors.New("未探测到海康根组织编号，请先执行根组织探测")
	}

	size := 100
	for page := 1; page <= 50; page++ {
		qPath := "/team/v1/person/page?departNo=" + url.QueryEscape(rootDepartNo) +
			"&page=" + strconv.Itoa(page) +
			"&size=" + strconv.Itoa(size)
		rawData, err := s.callHikAPI(ctx, tenantID, fCode, "GET", qPath, nil, true)
		if err != nil {
			if page == 1 {
				return nil, err
			}
			break
		}

		items := extractPersonList(rawData)
		if len(items) == 0 {
			break
		}
		res.TotalPulled += len(items)

		for _, item := range items {
			personNo := getString(item, "personNo")
			if personNo == "" {
				personNo = getString(item, "personId")
			}
			name := getString(item, "personName")
			if name == "" {
				name = getString(item, "name")
			}
			jobNo := getString(item, "jobNumber")
			if jobNo == "" {
				jobNo = getString(item, "employeeNo")
			}
			if jobNo == "" && personNo != "" {
				jobNo = personNo
			}
			if name == "" || jobNo == "" {
				continue
			}

			departNo := getString(item, "departNo")
			deptName := getString(item, "departName")
			if deptName == "" {
				deptName = getString(item, "pathName")
			}
			phone := getString(item, "phone")
			if phone == "" {
				phone = getString(item, "mobile")
			}
			cardNo := getString(item, "cardNo")
			if cardNo == "" {
				cardNo = getString(item, "cardNumber")
			}
			faceURL := getString(item, "faceUrl")
			if faceURL == "" {
				faceURL = getString(item, "facePicUrl")
			}
			gender := getInt(item, "sex", getInt(item, "gender", 1))
			if gender != 2 {
				gender = 1
			}

			formattedEmpNo := attendance.FormatFactoryEmployeeNo(attendance.StripFactoryPrefix(jobNo), fName)
			var existingID, curDeptID int64
			var curCard, curFace, curMobile, curDept string
			errFind := s.store.ReadDB.QueryRowContext(ctx, `
				SELECT id, COALESCE(card_number,''), COALESCE(face_url,''), COALESCE(mobile,''), COALESCE(dept_id,0), COALESCE(dept_name,'')
				FROM attendance_employee
				WHERE tenant_id = ? AND deleted = 0
				  AND ((hik_person_no != '' AND hik_person_no = ?) OR employee_no = ?)
				LIMIT 1`, tenantID, personNo, formattedEmpNo).Scan(&existingID, &curCard, &curFace, &curMobile, &curDeptID, &curDept)

			if errFind == nil && existingID > 0 {
				res.Matched++
				newCard := curCard
				if newCard == "" && cardNo != "" {
					newCard = cardNo
				}
				newFace := curFace
				if newFace == "" && faceURL != "" {
					newFace = faceURL
				}
				newMobile := curMobile
				if newMobile == "" && phone != "" {
					newMobile = phone
				}
				newDeptID := curDeptID
				newDept := curDept
				if newDeptID == 0 && IsPlaceholderHikDeptName(newDept) {
					newDeptID, newDept = s.resolveSystemDeptForEmployee(ctx, tenantID, name, fName, deptName)
				}
				faceFlag := 0
				if newFace != "" {
					faceFlag = 1
				}
				cardFlag := 0
				if newCard != "" {
					cardFlag = 1
				}
				if _, uErr := s.store.ExecWrite(ctx, `
					UPDATE attendance_employee
					SET hik_person_no = ?, hik_depart_no = ?, card_number = ?, face_url = ?, mobile = ?, dept_id = ?, dept_name = ?,
					    hik_face_synced = ?, hik_card_synced = ?, sync_status = 1, sync_error = '',
					    sync_time = datetime('now', '+8 hours'), update_time = datetime('now', '+8 hours')
					WHERE id = ? AND tenant_id = ?`,
					personNo, departNo, newCard, newFace, newMobile, newDeptID, newDept, faceFlag, cardFlag, existingID, tenantID); uErr == nil {
					res.Updated++
				}
			} else if errFind == sql.ErrNoRows {
				resolvedDeptID, resolvedDeptName := s.resolveSystemDeptForEmployee(ctx, tenantID, name, fName, deptName)
				faceFlag := 0
				if faceURL != "" {
					faceFlag = 1
				}
				cardFlag := 0
				if cardNo != "" {
					cardFlag = 1
				}
				if _, insErr := s.store.ExecWrite(ctx, `
					INSERT INTO attendance_employee
					(tenant_id, employee_no, name, factory_name, dept_id, dept_name, card_number, face_url,
					 hik_person_no, hik_depart_no, hik_face_synced, hik_card_synced, sync_status, sync_time,
					 gender, mobile, status, deleted)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, datetime('now', '+8 hours'), ?, ?, 0, 0)`,
					tenantID, formattedEmpNo, name, fName, resolvedDeptID, resolvedDeptName, cardNo, faceURL,
					personNo, departNo, faceFlag, cardFlag, gender, phone); insErr == nil {
					res.Inserted++
				}
			}
		}

		if len(items) < size {
			break
		}
	}

	return res, nil
}
