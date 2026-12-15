package http

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"yw-attendance-engine/internal/adapters/feishu"
	"yw-attendance-engine/internal/domain/attendance"
)

func TestApprovalCodeMatches(t *testing.T) {
	if !approvalCodeMatches("CODE_A, CODE_B", "code_b") {
		t.Fatal("expected case-insensitive comma-separated match")
	}
	if approvalCodeMatches("CODE_A,CODE_B", "CODE_C") {
		t.Fatal("expected non-matching code to return false")
	}
}

func TestParseFeishuProxyForm(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	formJSON := `[
		{"id":"apply_type","name":"申请类型","value":"补卡"},
		{"id":"factory_name","name":"所属厂区","value":"新和厂区"},
		{"id":"employee_no","name":"员工工号","value":"10035"},
		{"id":"employee_name","name":"员工姓名","value":"张三"},
		{"id":"start_time","name":"补卡时间","value":"2026-12-12 08:00:00"},
		{"id":"reason","name":"申请事由","value":"人脸机识别失败领班代补"}
	]`

	parsed := parseFeishuProxyForm(formJSON, loc)
	if parsed.ApplyType != ProxyApplyMakeup {
		t.Fatalf("expected MAKEUP, got %s", parsed.ApplyType)
	}
	if parsed.FactoryName != "新和厂区" || parsed.EmployeeNo != "10035" || parsed.EmployeeName != "张三" {
		t.Fatalf("unexpected employee fields: %+v", parsed)
	}
	if parsed.StartTime.Format("2006-01-02 15:04:05") != "2026-12-12 08:00:00" {
		t.Fatalf("unexpected startTime: %v", parsed.StartTime)
	}
}

func TestBuildAnomalySummaryMarkdown(t *testing.T) {
	stats := anomalyStats{Total: 50, Normal: 47, Late: 1, Missing: 1, Absent: 1}
	items := []anomalyItem{
		{EmployeeNo: "x1001", EmployeeName: "李四", ShiftCode: string(attendance.ShiftDay), Status: attendance.StatusMissingOut},
		{EmployeeNo: "x1002", EmployeeName: "王五", ShiftCode: string(attendance.ShiftNight), Status: attendance.StatusLate, LateMinutes: 5},
	}
	title, md := buildAnomalySummaryMarkdown("新和厂区", "2026-12-11", stats, items)
	if !strings.Contains(title, "新和厂区") || !strings.Contains(title, "2026-12-11") {
		t.Fatalf("unexpected title: %s", title)
	}
	if !strings.Contains(md, "李四") || !strings.Contains(md, "缺下班卡") || !strings.Contains(md, "迟到 5 分钟") {
		t.Fatalf("missing expected details in markdown:\n%s", md)
	}
}

func TestParseFeishuProxyForms_LeaveAndBatchDetails(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)

	// 1. Dedicated leave template auto-detects LEAVE via leave_type / approvalName + dateInterval
	singleLeave := `[
		{"id":"w1","name":"请假类型","type":"radioV2","value":{"key":"opt1","text":"病假"}},
		{"id":"w2","name":"所属厂区","type":"radioV2","value":"鳌头厂区"},
		{"id":"w3","name":"被代请假人","type":"input","value":"王五"},
		{"id":"w4","name":"工号","type":"input","value":"10088"},
		{"id":"w5","name":"请假时间","type":"dateInterval","value":{"start":"2026-12-10T08:00:00+08:00","end":"2026-12-10T20:00:00+08:00","interval":11.0}},
		{"id":"w6","name":"请假事由","type":"textarea","value":"领班代员工病假"}
	]`
	forms := parseFeishuProxyForms(singleLeave, "车间代员工请假", loc)
	require.Len(t, forms, 1)
	require.Equal(t, ProxyApplyLeave, forms[0].ApplyType)
	require.Equal(t, "病假", forms[0].LeaveType)
	require.Equal(t, "鳌头厂区", forms[0].FactoryName)
	require.Equal(t, "10088", forms[0].EmployeeNo)
	require.Equal(t, "王五", forms[0].EmployeeName)
	require.Equal(t, 11.0, forms[0].Hours)

	// 2. Multi-employee fieldList batch leave
	batchLeave := `[
		{"id":"m1","name":"请假类型","type":"radioV2","value":"事假"},
		{"id":"m2","name":"开始时间","type":"date","value":"2026-12-11 08:00:00"},
		{"id":"m3","name":"结束时间","type":"date","value":"2026-12-11 20:00:00"},
		{"id":"d1","name":"代请假明细","type":"fieldList","value":[
			[
				{"id":"e1","name":"员工姓名","type":"input","value":"赵六"},
				{"id":"no1","name":"工号","type":"input","value":"10091"}
			],
			[
				{"id":"e2","name":"员工姓名","type":"input","value":"钱七"},
				{"id":"no2","name":"工号","type":"input","value":"10092"}
			]
		]}
	]`
	batch := parseFeishuProxyForms(batchLeave, "车间领班代请假", loc)
	require.Len(t, batch, 2)
	require.Equal(t, ProxyApplyLeave, batch[0].ApplyType)
	require.Equal(t, "赵六", batch[0].EmployeeName)
	require.Equal(t, "钱七", batch[1].EmployeeName)
	require.Equal(t, "事假", batch[1].LeaveType)
}

func TestBuildFeishuProxyFormJSON(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	widgets := []feishu.ApprovalWidget{
		{ID: "wid_type", CustomID: "leave_type", Name: "请假类型", Type: "radioV2", Scope: "master", Options: []feishu.ApprovalWidgetOption{{Key: "k_sick", Text: "病假"}, {Key: "k_priv", Text: "事假"}}},
		{ID: "wid_emp", CustomID: "employee_name", Name: "员工姓名", Type: "input", Scope: "master"},
		{ID: "wid_no", CustomID: "employee_no", Name: "员工工号", Type: "input", Scope: "master"},
		{ID: "wid_range", CustomID: "leave_time", Name: "请假时间", Type: "dateInterval", Scope: "master"},
		{ID: "wid_reason", CustomID: "reason", Name: "事由", Type: "textarea", Scope: "master"},
	}
	st := time.Date(2026, 12, 12, 8, 0, 0, 0, loc)
	et := time.Date(2026, 12, 12, 20, 0, 0, 0, loc)
	raw := buildFeishuProxyFormJSON(widgets, ProxyApplyLeave, "病假", "新和厂区", "x10035", "张三", st, et, 11.0, "发烧休息")

	var decoded []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(raw), &decoded))
	require.Len(t, decoded, 5)
	require.Equal(t, "k_sick", decoded[0]["value"])
	require.Equal(t, "张三", decoded[1]["value"])
}

func encryptTestFeishuPayload(t *testing.T, plain []byte, key string) string {
	t.Helper()
	keyHash := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(keyHash[:])
	require.NoError(t, err)
	pad := aes.BlockSize - (len(plain) % aes.BlockSize)
	padded := append(append([]byte{}, plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	iv := bytes.Repeat([]byte{0x12}, aes.BlockSize)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	return base64.StdEncoding.EncodeToString(append(iv, ct...))
}

func TestFeishuWebhookHandler_V1StringOperateTimeAndEncryptedAES(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewFeishuWebhookHandler()
	ch := make(chan string, 2)
	h.SetAttendanceApprovalHook(func(ctx context.Context, approvalCode, instanceCode, status, operator string) {
		ch <- approvalCode + "|" + instanceCode + "|" + status + "|" + operator
	})

	r := gin.New()
	h.RegisterRoutes(r)

	// 1. Feishu 1.0 payload where operate_time is a JSON string
	v1Body := []byte(`{"type":"event_callback","event":{"type":"approval_instance","approval_code":"APP_1","instance_code":"INST_V1","status":"APPROVED","operator":"emp_mgr","operate_time":"1666079207003"}}`)
	req := httptest.NewRequest(http.MethodPost, "/admin-api/attendance/feishu/webhook", bytes.NewReader(v1Body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	select {
	case got := <-ch:
		require.Equal(t, "APP_1|INST_V1|APPROVED|emp_mgr", got)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for V1 approval hook")
	}

	// 2. AES-256-CBC encrypted event payload
	t.Setenv("FEISHU_ENCRYPT_KEY", "test_feishu_encrypt_key_123")
	plainEvent := []byte(`{"schema":"2.0","header":{"event_type":"approval_instance"},"event":{"approval_code":"APP_2","instance_code":"INST_ENC","status":"CANCELED","operator":"mgr2"}}`)
	enc := encryptTestFeishuPayload(t, plainEvent, "test_feishu_encrypt_key_123")
	encBody, _ := json.Marshal(map[string]string{"encrypt": enc})
	req2 := httptest.NewRequest(http.MethodPost, "/webhook/feishu", bytes.NewReader(encBody))
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	require.Equal(t, http.StatusOK, w2.Code)

	select {
	case got := <-ch:
		require.Equal(t, "APP_2|INST_ENC|CANCELED|mgr2", got)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for encrypted approval hook")
	}
}

func TestProxyLeaveSQLiteLifecycle_ApplyAndRevoke(t *testing.T) {
	store, _, router, attUI, _, _ := setupHTTPTestEnv(t)
	ctx := context.Background()

	// Seed active attendance employee & matching HRM employee (for StatusLeave + HRM leave sync verification)
	_, err := store.ExecWrite(ctx, `
		INSERT INTO attendance_employee (tenant_id, employee_no, name, factory_name, dept_id, dept_name, status, deleted)
		VALUES (1, 'x10050', '陈工', '新和厂区', 10, '注塑车间', 0, 0)`)
	require.NoError(t, err)
	_, err = store.ExecWrite(ctx, `
		INSERT INTO hrm_employee (tenant_id, name, job_number, work_address, entry_status, status, deleted)
		VALUES (1, '陈工', 'x10050', '新和厂区', 1, 1, 0)`)
	require.NoError(t, err)

	// Initial day summary is Absent (6) on 2026-12-08
	_, err = store.ExecWrite(ctx, `
		INSERT INTO attendance_daily_summary (tenant_id, attendance_date, employee_no, employee_name, factory_name, shift_code, actual_work_hours, status, deleted)
		VALUES (1, '2026-12-08', 'x10050', '陈工', '新和厂区', 'DAY_SHIFT', 0, 6, 0)`)
	require.NoError(t, err)

	// 1. Apply proxy leave via POST /admin-api/attendance/proxy-apply/create
	createBody := []byte(`{
		"applyType":"LEAVE",
		"leaveType":"病假",
		"factoryName":"新和厂区",
		"employeeNo":"10050",
		"employeeName":"陈工",
		"startTime":"2026-12-08 08:00:00",
		"endTime":"2026-12-08 20:00:00",
		"hours":11,
		"reason":"领班代员工请病假",
		"applicantName":"张领班",
		"notifyGroup":false
	}`)
	req := httptest.NewRequest(http.MethodPost, "/admin-api/attendance/proxy-apply/create", bytes.NewReader(createBody))
	req.Header.Set("tenant-id", "1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"code":0`)

	// Daily summary must now be StatusLeave (7)
	var status int
	err = store.ReadDB.QueryRowContext(ctx, `
		SELECT status FROM attendance_daily_summary
		WHERE tenant_id=1 AND attendance_date='2026-12-08' AND employee_no='x10050'`).Scan(&status)
	require.NoError(t, err)
	require.Equal(t, attendance.StatusLeave, status)

	// Verify HRM leave synced with approval_status=2 (已通过) & type='病假'
	var hrmStatus int
	var hrmType string
	err = store.ReadDB.QueryRowContext(ctx, `
		SELECT approval_status, type FROM hrm_attendance_leave WHERE tenant_id=1 AND deleted=0 LIMIT 1`).Scan(&hrmStatus, &hrmType)
	require.NoError(t, err)
	require.Equal(t, 2, hrmStatus)
	require.Equal(t, "病假", hrmType)

	// Check proxy application row id
	var proxyID int64
	err = store.ReadDB.QueryRowContext(ctx, `
		SELECT id FROM attendance_proxy_application WHERE tenant_id=1 AND deleted=0 LIMIT 1`).Scan(&proxyID)
	require.NoError(t, err)

	// 2. Revoke/cancel the proxy leave and confirm rollback back to StatusAbsent (6)
	delReq := httptest.NewRequest(http.MethodDelete, "/admin-api/attendance/proxy-apply/cancel?id="+func() string {
		b, _ := json.Marshal(proxyID)
		return string(b)
	}(), nil)
	delReq.Header.Set("tenant-id", "1")
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, delReq)
	require.Equal(t, http.StatusOK, w2.Code)
	require.Contains(t, w2.Body.String(), `"code":0`)

	// Wait any async work (none here since notifyGroup=false/unconfigured)
	_ = attUI
	err = store.ReadDB.QueryRowContext(ctx, `
		SELECT status FROM attendance_daily_summary
		WHERE tenant_id=1 AND attendance_date='2026-12-08' AND employee_no='x10050'`).Scan(&status)
	require.NoError(t, err)
	require.Equal(t, attendance.StatusAbsent, status)

	var activeLeaveCnt int
	err = store.ReadDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM attendance_leave_record WHERE tenant_id=1 AND deleted=0`).Scan(&activeLeaveCnt)
	require.NoError(t, err)
	require.Equal(t, 0, activeLeaveCnt)

	// Verify HRM leave record remains visible with status=4 (已取消) and deleted=0
	err = store.ReadDB.QueryRowContext(ctx, `
		SELECT approval_status FROM hrm_attendance_leave WHERE tenant_id=1 AND deleted=0 LIMIT 1`).Scan(&hrmStatus)
	require.NoError(t, err)
	require.Equal(t, 4, hrmStatus)
}

func TestCancelHrmLeave_DirectWithdrawAndMonthCloseGuard(t *testing.T) {
	store, _, router, _, _, _ := setupHTTPTestEnv(t)
	ctx := context.Background()

	_, err := store.ExecWrite(ctx, `
		INSERT INTO attendance_employee (tenant_id, employee_no, name, factory_name, dept_id, dept_name, status, deleted)
		VALUES (1, 'x10051', '周工', '新和厂区', 10, '注塑车间', 0, 0)`)
	require.NoError(t, err)
	_, err = store.ExecWrite(ctx, `
		INSERT INTO hrm_employee (tenant_id, name, job_number, work_address, entry_status, status, deleted)
		VALUES (1, '周工', 'x10051', '新和厂区', 1, 1, 0)`)
	require.NoError(t, err)
	_, err = store.ExecWrite(ctx, `
		INSERT INTO attendance_daily_summary (tenant_id, attendance_date, employee_no, employee_name, factory_name, shift_code, actual_work_hours, status, deleted)
		VALUES (1, '2026-12-09', 'x10051', '周工', '新和厂区', 'DAY_SHIFT', 0, 6, 0)`)
	require.NoError(t, err)

	// 1. Create proxy leave
	createBody := []byte(`{
		"applyType":"LEAVE",
		"leaveType":"事假",
		"factoryName":"新和厂区",
		"employeeNo":"x10051",
		"employeeName":"周工",
		"startTime":"2026-12-09 08:00:00",
		"endTime":"2026-12-09 20:00:00",
		"hours":11,
		"reason":"领班代员工请假",
		"applicantName":"张领班",
		"notifyGroup":false
	}`)
	req := httptest.NewRequest(http.MethodPost, "/admin-api/attendance/proxy-apply/create", bytes.NewReader(createBody))
	req.Header.Set("tenant-id", "1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"code":0`)

	var hrmLeaveID int64
	require.NoError(t, store.ReadDB.QueryRowContext(ctx, `
		SELECT id FROM hrm_attendance_leave WHERE tenant_id=1 AND deleted=0 LIMIT 1`).Scan(&hrmLeaveID))

	// 2. Withdraw directly via POST /admin-api/hrm/attendance/leave/cancel with reason
	cancelBody := []byte(`{"id":` + func() string {
		b, _ := json.Marshal(hrmLeaveID)
		return string(b)
	}() + `,"reason":"日期填错"}`)
	cReq := httptest.NewRequest(http.MethodPost, "/admin-api/hrm/attendance/leave/cancel", bytes.NewReader(cancelBody))
	cReq.Header.Set("tenant-id", "1")
	cReq.Header.Set("Content-Type", "application/json")
	cw := httptest.NewRecorder()
	router.ServeHTTP(cw, cReq)
	require.Equal(t, http.StatusOK, cw.Code)
	require.Contains(t, cw.Body.String(), `"code":0`)

	var hrmStatus int
	var hrmRemark string
	require.NoError(t, store.ReadDB.QueryRowContext(ctx, `
		SELECT approval_status, remark FROM hrm_attendance_leave WHERE id=?`, hrmLeaveID).Scan(&hrmStatus, &hrmRemark))
	require.Equal(t, 4, hrmStatus)
	require.Contains(t, hrmRemark, "日期填错")

	var activeLeaveCnt int
	require.NoError(t, store.ReadDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM attendance_leave_record WHERE tenant_id=1 AND deleted=0`).Scan(&activeLeaveCnt))
	require.Equal(t, 0, activeLeaveCnt)

	var proxyStatus int
	require.NoError(t, store.ReadDB.QueryRowContext(ctx, `
		SELECT approval_status FROM attendance_proxy_application WHERE tenant_id=1 AND deleted=0 LIMIT 1`).Scan(&proxyStatus))
	require.Equal(t, 3, proxyStatus)

	var attStatus int
	require.NoError(t, store.ReadDB.QueryRowContext(ctx, `
		SELECT status FROM attendance_daily_summary
		WHERE tenant_id=1 AND attendance_date='2026-12-09' AND employee_no='x10051'`).Scan(&attStatus))
	require.Equal(t, attendance.StatusAbsent, attStatus)

	// 3. Verify month-close lock rejects withdrawal for locked month
	_, err = store.ExecWrite(ctx, `
		INSERT INTO attendance_month_close (tenant_id, factory_name, year_month, status, deleted)
		VALUES (1, '新和厂区', '2026-11', 1, 0)`)
	require.NoError(t, err)
	_, err = store.ExecWrite(ctx, `
		INSERT INTO hrm_attendance_leave (employee_id, type, start_time, end_time, day, reason, remark, approval_status, process_instance_id, tenant_id, deleted)
		SELECT id, '事假', '2026-11-10 08:00:00', '2026-11-10 20:00:00', 1, '已封档月份请假', '', 2, 'ATT-LOCKED-1', 1, 0
		FROM hrm_employee WHERE job_number='x10051' LIMIT 1`)
	require.NoError(t, err)
	var lockedLeaveID int64
	require.NoError(t, store.ReadDB.QueryRowContext(ctx, `
		SELECT id FROM hrm_attendance_leave WHERE process_instance_id='ATT-LOCKED-1'`).Scan(&lockedLeaveID))
	lBody := []byte(`{"id":` + func() string {
		b, _ := json.Marshal(lockedLeaveID)
		return string(b)
	}() + `,"reason":"尝试撤回封档月份"}`)
	lReq := httptest.NewRequest(http.MethodPost, "/admin-api/hrm/attendance/leave/cancel", bytes.NewReader(lBody))
	lReq.Header.Set("tenant-id", "1")
	lReq.Header.Set("Content-Type", "application/json")
	lw := httptest.NewRecorder()
	router.ServeHTTP(lw, lReq)
	require.Equal(t, http.StatusOK, lw.Code)
	require.Contains(t, lw.Body.String(), `"code":400`)
	require.Contains(t, lw.Body.String(), "月结封档锁账")
}

func TestParseFeishuProxyForms_ASCIIOptionKeysAndCustomID(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	formJSON := `[
		{"id":"wid_1","custom_id":"factory_name","type":"radioV2","value":"aotou"},
		{"id":"wid_2","custom_id":"apply_type","type":"radioV2","value":"LEAVE"},
		{"id":"wid_3","custom_id":"leave_type","type":"radioV2","value":"sick"},
		{"id":"wid_4","custom_id":"proxy_details","type":"fieldList","value":[
			[
				{"id":"c1","custom_id":"employee_name","type":"input","value":"王小明"},
				{"id":"c2","custom_id":"employee_no","type":"input","value":"20018"},
				{"id":"c3","custom_id":"date_range","type":"dateInterval","value":{"start":"2026-12-13T08:00:00+08:00","end":"2026-12-13T20:00:00+08:00","interval":11.0}},
				{"id":"c4","custom_id":"reason","type":"textarea","value":"代请病假休息"}
			]
		]}
	]`

	items := parseFeishuProxyForms(formJSON, "车间代员工请假/补卡申请", loc)
	require.Len(t, items, 1)
	require.Equal(t, "鳌头厂区", items[0].FactoryName)
	require.Equal(t, ProxyApplyLeave, items[0].ApplyType)
	require.Equal(t, "病假", items[0].LeaveType)
	require.Equal(t, "王小明", items[0].EmployeeName)
	require.Equal(t, "20018", items[0].EmployeeNo)
	require.Equal(t, 11.0, items[0].Hours)
	require.Equal(t, "代请病假休息", items[0].Reason)
}

func TestBPMDetailAndWithdrawEndpoints(t *testing.T) {
	store, _, router, _, _, _ := setupHTTPTestEnv(t)
	NewBPMHandler(store).RegisterRoutes(router)
	ctx := context.Background()

	_, err := store.ExecWrite(ctx, `
		INSERT INTO system_users (id, username, password, nickname, dept_id, status, tenant_id, deleted)
		VALUES (1, 'admin', 'x', '涂贞强', 204, 0, 1, 0)`)
	require.NoError(t, err)
	_, err = store.ExecWrite(ctx, `
		INSERT INTO bpm_process_instance (id, tenant_id, name, process_definition_id, category, status, result, start_user_id, start_user_name, business_key, deleted)
		VALUES (9, 1, '测试审批流', 'proxy_leave', 'attendance', 1, 1, 1, '涂贞强', 'YW-TEST-9', 0)`)
	require.NoError(t, err)
	_, err = store.ExecWrite(ctx, `
		INSERT INTO bpm_task (id, tenant_id, process_instance_id, process_instance_name, name, assignee_user_id, assignee_user_name, status, deleted)
		VALUES (99, 1, 9, '测试审批流', '车间主管审批', 1, '涂贞强', 0, 0)`)
	require.NoError(t, err)

	for _, urlPath := range []string{
		"/admin-api/bpm/process-instance/get-approval-detail?processInstanceId=9",
		"/admin-api/bpm/process-instance/get-bpmn-model-view?id=9",
		"/admin-api/bpm/task/list-by-process-instance-id?processInstanceId=9",
		"/admin-api/bpm/process-instance/get-print-data?processInstanceId=9",
	} {
		req := httptest.NewRequest(http.MethodGet, urlPath, nil)
		req.Header.Set("tenant-id", "1")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, urlPath)
		require.Contains(t, w.Body.String(), `"code":0`, urlPath)
	}

	withdrawReq := httptest.NewRequest(http.MethodPut, "/admin-api/bpm/task/withdraw?taskId=99", nil)
	withdrawReq.Header.Set("tenant-id", "1")
	ww := httptest.NewRecorder()
	router.ServeHTTP(ww, withdrawReq)
	require.Equal(t, http.StatusOK, ww.Code)
	require.Contains(t, ww.Body.String(), `"code":0`)

	var procStatus int
	require.NoError(t, store.ReadDB.QueryRowContext(ctx, `SELECT status FROM bpm_process_instance WHERE id=9`).Scan(&procStatus))
	require.Equal(t, 4, procStatus)
}

func TestFeishuOrgOptionsAndFlowConfigSQLite(t *testing.T) {
	store, _, router, _, _, _ := setupHTTPTestEnv(t)
	ctx := context.Background()

	_, err := store.ExecWrite(ctx, `
		INSERT INTO system_dept (id, name, parent_id, sort, leader_user_id, status, tenant_id, deleted)
		VALUES (204, '新和生产部', 100, 1, 1031, 0, 1, 0)`)
	require.NoError(t, err)
	_, err = store.ExecWrite(ctx, `
		INSERT INTO system_users (id, username, password, nickname, dept_id, status, feishu_open_id, tenant_id, deleted)
		VALUES (1031, 'mgr1', 'x', '王车间', 204, 0, 'ou_workshop_mgr_1', 1, 0)`)
	require.NoError(t, err)
	_, err = store.ExecWrite(ctx, `
		INSERT INTO attendance_employee (tenant_id, employee_no, name, factory_name, dept_id, dept_name, status, deleted)
		VALUES (1, 'x10088', '李一线', '新和厂区', 204, '注塑车间', 0, 0)`)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/admin-api/attendance/feishu/org-options", nil)
	req.Header.Set("tenant-id", "1")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"ou_workshop_mgr_1"`)
	require.Contains(t, w.Body.String(), `"注塑车间"`)

	cfgBody := []byte(`{"approvalCode":"FC604070-4F34-4EC3-AEED-936D3BE3ACE1","approvalName":"测试模板","nodes":[{"name":"车间主管","approverStrategy":"Personal","nodeType":"OR","approverIds":["ou_workshop_mgr_1"]}]}`)
	saveReq := httptest.NewRequest(http.MethodPut, "/admin-api/attendance/feishu/approval-flow-config", bytes.NewReader(cfgBody))
	saveReq.Header.Set("tenant-id", "1")
	saveReq.Header.Set("Content-Type", "application/json")
	sw := httptest.NewRecorder()
	router.ServeHTTP(sw, saveReq)
	require.Equal(t, http.StatusOK, sw.Code)
	require.Contains(t, sw.Body.String(), `"code":0`)

	getReq := httptest.NewRequest(http.MethodGet, "/admin-api/attendance/feishu/approval-flow-config?approvalCode=FC604070-4F34-4EC3-AEED-936D3BE3ACE1", nil)
	getReq.Header.Set("tenant-id", "1")
	gw := httptest.NewRecorder()
	router.ServeHTTP(gw, getReq)
	require.Equal(t, http.StatusOK, gw.Code)
	require.Contains(t, gw.Body.String(), `"车间主管"`)
}
