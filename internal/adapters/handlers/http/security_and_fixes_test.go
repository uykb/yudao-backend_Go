package http

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/adapters/repositories"
	"yw-attendance-engine/internal/domain/attendance"
	"yw-attendance-engine/internal/domain/system"
	"yw-attendance-engine/migrations"
)

type securityTestEnv struct {
	store     *db.Store
	cache     *db.HotCache
	service   *attendance.Service
	sysRepo   *repositories.SQLiteSystemRepo
	router    *gin.Engine
	token     string
	userID    int64
	uploadDir string
}

func setupSecurityTestEnv(t *testing.T) *securityTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "security_test.db")
	uploadDir := filepath.Join(tmpDir, "uploads")
	t.Setenv("UPLOAD_DIR", uploadDir)

	store, err := db.OpenSQLite(dbPath, 4, db.DefaultMmapSize, db.DefaultCacheSizeKiB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.ApplyMigrations(ctx))

	cache := db.NewHotCache(store)
	attRepo := repositories.NewSQLiteAttendanceRepo(store)
	service := attendance.NewService(attRepo, attRepo, attRepo, attRepo)
	service.SetLeaveRepo(attRepo)
	service.SetMonthCloseRepo(attRepo)

	hikSvc := hikvision.NewService(store, cache, service)
	t.Cleanup(func() { _ = hikSvc.Shutdown(context.Background()) })

	coreHandler := NewHandler(service, store)
	attUI := NewAttendanceUIHandler(store, service, hikSvc)
	sysRepo := repositories.NewSQLiteSystemRepo(store)
	sysHandler := NewSystemHandler(sysRepo, cache)
	bpmHandler := NewBPMHandler(store)
	infraHandler := NewInfraHandler(cache, store)

	// Seed active user for AuthMiddleware & Profile tests
	hash, err := bcrypt.GenerateFromPassword([]byte("OldPass123!"), bcrypt.MinCost)
	require.NoError(t, err)
	res, err := store.ExecWrite(ctx, `
		INSERT INTO system_users (username, password, nickname, status, tenant_id, deleted)
		VALUES ('testadmin', ?, '测试管理员', 0, 1, 0)`, string(hash))
	require.NoError(t, err)
	userID, err := res.LastInsertId()
	require.NoError(t, err)

	token := "test-bearer-token-2026"
	sessBytes, err := json.Marshal(system.SessionToken{
		UserID:   userID,
		Username: "testadmin",
		TenantID: 1,
	})
	require.NoError(t, err)
	require.NoError(t, cache.Set(ctx, "yw_go_token:"+token, string(sessBytes), time.Hour))

	router := gin.New()
	router.Use(CORSMiddleware())
	router.Use(TenantMiddleware())
	router.Use(AuthMiddleware(cache, sysRepo))

	coreHandler.RegisterRoutes(router)
	attUI.RegisterRoutes(router)
	sysHandler.RegisterRoutes(router)
	bpmHandler.RegisterRoutes(router)
	infraHandler.RegisterRoutes(router)

	return &securityTestEnv{
		store:     store,
		cache:     cache,
		service:   service,
		sysRepo:   sysRepo,
		router:    router,
		token:     token,
		userID:    userID,
		uploadDir: uploadDir,
	}
}

func authReq(method, target string, body io.Reader, token string, tenantID string) *http.Request {
	req := httptest.NewRequest(method, target, body)
	if tenantID != "" {
		req.Header.Set("tenant-id", tenantID)
	} else {
		req.Header.Set("tenant-id", "1")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func TestAuthAndCORSMiddleware(t *testing.T) {
	env := setupSecurityTestEnv(t)
	ctx := context.Background()

	// Seed one employee under tenant_id = 1
	_, err := env.store.ExecWrite(ctx, `
		INSERT INTO attendance_employee (tenant_id, employee_no, name, factory_name, status, deleted)
		VALUES (1, 'a1001', '张三', '鳌头厂区', 0, 0)`)
	require.NoError(t, err)

	// 1. Unauthenticated private route WITHOUT tenant-id header returns HTTP 200, code 401 (not 400)
	wUnauthNoTenant := httptest.NewRecorder()
	env.router.ServeHTTP(wUnauthNoTenant, httptest.NewRequest(http.MethodGet, "/admin-api/attendance/employee/page", nil))
	require.Equal(t, http.StatusOK, wUnauthNoTenant.Code)
	var unauthResp struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(wUnauthNoTenant.Body.Bytes(), &unauthResp))
	require.Equal(t, 401, unauthResp.Code)

	// 2. Public /health and GET /hik-push work without token
	wHealth := httptest.NewRecorder()
	env.router.ServeHTTP(wHealth, httptest.NewRequest(http.MethodGet, "/health", nil))
	require.Equal(t, http.StatusOK, wHealth.Code)

	wHik := httptest.NewRecorder()
	env.router.ServeHTTP(wHik, httptest.NewRequest(http.MethodGet, "/hik-push?echostr=ok", nil))
	require.Equal(t, http.StatusOK, wHik.Code)

	// 3. Authenticated request WITHOUT tenant-id header succeeds and returns tenant 1 data
	authNoTenantReq := httptest.NewRequest(http.MethodGet, "/admin-api/attendance/employee/page", nil)
	authNoTenantReq.Header.Set("Authorization", "Bearer "+env.token)
	wAuthNoTenant := httptest.NewRecorder()
	env.router.ServeHTTP(wAuthNoTenant, authNoTenantReq)
	require.Equal(t, http.StatusOK, wAuthNoTenant.Code)
	var noTenantPageResp struct {
		Code int `json:"code"`
		Data struct {
			Total int64 `json:"total"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wAuthNoTenant.Body.Bytes(), &noTenantPageResp))
	require.Equal(t, 0, noTenantPageResp.Code)
	require.Equal(t, int64(1), noTenantPageResp.Data.Total)

	// 4. Valid Bearer token overrides spoofed tenant-id: 999 with tenant_id: 1
	wSpoof := httptest.NewRecorder()
	env.router.ServeHTTP(wSpoof, authReq(http.MethodGet, "/admin-api/attendance/employee/page", nil, env.token, "999"))
	require.Equal(t, http.StatusOK, wSpoof.Code)
	var pageResp struct {
		Code int `json:"code"`
		Data struct {
			Total int64 `json:"total"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wSpoof.Body.Bytes(), &pageResp))
	require.Equal(t, 0, pageResp.Code)
	require.Equal(t, int64(1), pageResp.Data.Total)

	// 5. Removed SaaS tenant endpoint returns 404
	wTenantRemoved := httptest.NewRecorder()
	env.router.ServeHTTP(wTenantRemoved, authReq(http.MethodGet, "/admin-api/system/tenant/simple-list", nil, env.token, "1"))
	require.Equal(t, http.StatusNotFound, wTenantRemoved.Code)

	// 6. CORS allowlist blocks evil Origin and allows crm.gzyaowei.cn
	evilOpt := httptest.NewRequest(http.MethodOptions, "/admin-api/attendance/employee/page", nil)
	evilOpt.Header.Set("Origin", "https://evil.example")
	wEvil := httptest.NewRecorder()
	env.router.ServeHTTP(wEvil, evilOpt)
	require.Equal(t, http.StatusForbidden, wEvil.Code)
	require.Empty(t, wEvil.Header().Get("Access-Control-Allow-Origin"))

	goodOpt := httptest.NewRequest(http.MethodOptions, "/admin-api/attendance/employee/page", nil)
	goodOpt.Header.Set("Origin", "https://crm.gzyaowei.cn")
	wGood := httptest.NewRecorder()
	env.router.ServeHTTP(wGood, goodOpt)
	require.Equal(t, http.StatusNoContent, wGood.Code)
	require.Equal(t, "https://crm.gzyaowei.cn", wGood.Header().Get("Access-Control-Allow-Origin"))
	require.Contains(t, wGood.Header().Get("Vary"), "Origin")
}

func TestClosedMonthProtectsRecalculateAndExportYearMonth(t *testing.T) {
	env := setupSecurityTestEnv(t)
	ctx := context.Background()

	_, err := env.store.ExecWrite(ctx, `
		INSERT INTO attendance_employee (tenant_id, employee_no, name, factory_name, dept_name, status, deleted)
		VALUES (1, '2001', '李四', '新和厂区', '生产一部', 0, 0)`)
	require.NoError(t, err)

	_, err = env.store.ExecWrite(ctx, `
		INSERT INTO attendance_daily_summary (tenant_id, attendance_date, employee_no, employee_name, factory_name, dept_name, shift_code, actual_work_hours, status, is_manual_modified, deleted)
		VALUES (1, '2025-11-10', '2001', '李四', '新和厂区', '生产一部', 'DAY_SHIFT', 11.0, 0, 0, 0)`)
	require.NoError(t, err)

	_, err = env.store.ExecWrite(ctx, `
		INSERT INTO attendance_raw_record (tenant_id, employee_no, employee_name, factory_name, punch_time, device_sn, deleted)
		VALUES (1, '2001', '李四', '新和厂区', '2025-11-10 08:00:00', 'DEV1', 0)`)
	require.NoError(t, err)

	// 1. CloseMonth 2025-11 succeeds once
	closeBody := []byte(`{"yearMonth":"2025-11","factoryName":"新和厂区","remark":"封档锁定"}`)
	req1 := authReq(http.MethodPost, "/admin-api/attendance/month-close/close", bytes.NewReader(closeBody), env.token, "1")
	req1.Header.Set("Content-Type", "application/json")
	w1 := httptest.NewRecorder()
	env.router.ServeHTTP(w1, req1)
	require.Equal(t, http.StatusOK, w1.Code)
	var resp1 struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w1.Body.Bytes(), &resp1))
	require.Equal(t, 0, resp1.Code)

	// 2. Duplicate CloseMonth must be rejected
	req2 := authReq(http.MethodPost, "/admin-api/attendance/month-close/close", bytes.NewReader(closeBody), env.token, "1")
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	env.router.ServeHTTP(w2, req2)
	var resp2 struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &resp2))
	require.NotEqual(t, 0, resp2.Code)

	// 3. Add a late punch on closed month 2025-11-10 and invoke Service.Recalculate -> summary must stay 11.0h
	_, err = env.store.ExecWrite(ctx, `
		INSERT INTO attendance_raw_record (tenant_id, employee_no, employee_name, factory_name, punch_time, device_sn, deleted)
		VALUES (1, '2001', '李四', '新和厂区', '2025-11-10 12:00:00', 'DEV1', 0)`)
	require.NoError(t, err)

	loc := db.ShanghaiLoc()
	d := time.Date(2025, 11, 10, 0, 0, 0, 0, loc)
	_, err = env.service.Recalculate(ctx, attendance.RecalculateRequest{
		TenantID:    1,
		StartDate:   d,
		EndDate:     d,
		EmployeeNo:  "2001",
		FactoryName: "新和厂区",
	})
	require.NoError(t, err)

	var hours float64
	err = env.store.ReadDB.QueryRowContext(ctx, `
		SELECT actual_work_hours FROM attendance_daily_summary
		WHERE tenant_id=1 AND employee_no='2001' AND attendance_date='2025-11-10' AND deleted=0`).Scan(&hours)
	require.NoError(t, err)
	require.Equal(t, 11.0, hours)

	// 4. ExportExcel with ?year=2025&month=11 returns valid XLSX stream
	wExp := httptest.NewRecorder()
	env.router.ServeHTTP(wExp, authReq(http.MethodGet, "/admin-api/attendance/daily-summary/export-excel?year=2025&month=11&factoryName=%E6%96%B0%E5%92%8C%E5%8E%82%E5%8C%BA", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wExp.Code)
	require.Contains(t, wExp.Header().Get("Content-Type"), "spreadsheetml")
	require.Greater(t, wExp.Body.Len(), 100)
	require.True(t, bytes.HasPrefix(wExp.Body.Bytes(), []byte("PK")))
}

func encryptFeishuTestPayload(t *testing.T, plain []byte, encryptKey string) string {
	t.Helper()
	keyHash := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(keyHash[:])
	require.NoError(t, err)

	bs := block.BlockSize()
	pad := bs - (len(plain) % bs)
	padded := append(append([]byte{}, plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)

	iv := make([]byte, bs)
	_, err = rand.Read(iv)
	require.NoError(t, err)

	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)
	return base64.StdEncoding.EncodeToString(append(iv, ciphertext...))
}

func TestFeishuWebhookSecurityAndDedup(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "feishu_webhook.db")
	store, err := db.OpenSQLite(dbPath, 4, db.DefaultMmapSize, db.DefaultCacheSizeKiB)
	require.NoError(t, err)
	defer store.Close()
	require.NoError(t, store.ApplyMigrations(ctx))

	cache := db.NewHotCache(store)
	wh := NewFeishuWebhookHandler()
	wh.SetCache(cache)

	called := make(chan string, 4)
	wh.SetAttendanceApprovalHook(func(ctx context.Context, approvalCode, instanceCode, status, operator string) {
		called <- instanceCode + ":" + status
	})

	gin.SetMode(gin.TestMode)
	r := gin.New()
	wh.RegisterRoutes(r)

	encKey := "feishu-test-encrypt-key-2026"
	verifyToken := "feishu-test-verify-token"
	t.Setenv("FEISHU_ENCRYPT_KEY", encKey)
	t.Setenv("FEISHU_VERIFICATION_TOKEN", verifyToken)

	// 1. Plaintext callback rejected with 403
	plainReq := httptest.NewRequest(http.MethodPost, "/webhook/feishu", bytes.NewBufferString(`{"type":"url_verification","challenge":"c1","token":"`+verifyToken+`"}`))
	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, plainReq)
	require.Equal(t, http.StatusForbidden, w1.Code)

	// 2. Encrypted payload with bad X-Lark-Signature rejected with 403
	innerEvent := []byte(fmt.Sprintf(`{
		"schema":"2.0",
		"header":{"event_id":"evt-dedup-001","event_type":"approval_instance","token":%q},
		"event":{"approval_code":"APP_1","instance_code":"INST_1","status":"APPROVED","operator":"op_1"}
	}`, verifyToken))
	encStr := encryptFeishuTestPayload(t, innerEvent, encKey)
	bodyBytes, _ := json.Marshal(map[string]string{"encrypt": encStr})

	badSigReq := httptest.NewRequest(http.MethodPost, "/webhook/feishu", bytes.NewReader(bodyBytes))
	badSigReq.Header.Set("X-Lark-Request-Timestamp", "1700000000")
	badSigReq.Header.Set("X-Lark-Request-Nonce", "nonce1")
	badSigReq.Header.Set("X-Lark-Signature", "0000deadbeef")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, badSigReq)
	require.Equal(t, http.StatusForbidden, w2.Code)

	// 3. Encrypted payload with wrong verification token rejected with 403
	badTokInner := []byte(`{"schema":"2.0","header":{"event_id":"evt-bad-tok","event_type":"approval_instance","token":"wrong-token"},"event":{"instance_code":"INST_X"}}`)
	badTokBody, _ := json.Marshal(map[string]string{"encrypt": encryptFeishuTestPayload(t, badTokInner, encKey)})
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, httptest.NewRequest(http.MethodPost, "/webhook/feishu", bytes.NewReader(badTokBody)))
	require.Equal(t, http.StatusForbidden, w3.Code)

	// 4. Valid encrypted + X-Lark-Signature triggers hook once; duplicate event_id is ignored
	ts, nonce := "1700000001", "nonce-ok"
	sigSum := sha256.Sum256([]byte(ts + nonce + encKey + string(bodyBytes)))
	validSig := hex.EncodeToString(sigSum[:])

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/webhook/feishu", bytes.NewReader(bodyBytes))
		req.Header.Set("X-Lark-Request-Timestamp", ts)
		req.Header.Set("X-Lark-Request-Nonce", nonce)
		req.Header.Set("X-Lark-Signature", validSig)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
	}

	select {
	case got := <-called:
		require.Equal(t, "INST_1:APPROVED", got)
	case <-time.After(2 * time.Second):
		t.Fatal("expected attendance approval hook to be called")
	}

	select {
	case dup := <-called:
		t.Fatalf("expected duplicate event_id to be deduplicated, got second call: %s", dup)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestBPMHandlerContracts(t *testing.T) {
	env := setupSecurityTestEnv(t)
	ctx := context.Background()

	// 1. Create process instance
	createReq := authReq(http.MethodPost, "/admin-api/bpm/process-instance/create",
		bytes.NewBufferString(`{"processDefinitionId":"workshop-proxy-leave","variables":{"days":1}}`), env.token, "1")
	createReq.Header.Set("Content-Type", "application/json")
	wCreate := httptest.NewRecorder()
	env.router.ServeHTTP(wCreate, createReq)
	require.Equal(t, http.StatusOK, wCreate.Code)

	var createResp struct {
		Code int    `json:"code"`
		Data string `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wCreate.Body.Bytes(), &createResp))
	require.Equal(t, 0, createResp.Code)
	require.NotEmpty(t, createResp.Data)

	// 2. todo-page returns nested processInstance & assigneeUser
	wTodo := httptest.NewRecorder()
	env.router.ServeHTTP(wTodo, authReq(http.MethodGet, "/admin-api/bpm/task/todo-page?pageNo=1&pageSize=10", nil, env.token, "1"))
	var todoResp struct {
		Code int `json:"code"`
		Data struct {
			Total int64 `json:"total"`
			List  []struct {
				ID              json.Number `json:"id"`
				ProcessInstance *struct {
					ID        string `json:"id"`
					Name      string `json:"name"`
					StartUser *struct {
						Nickname string `json:"nickname"`
					} `json:"startUser"`
				} `json:"processInstance"`
				AssigneeUser *struct {
					Nickname string `json:"nickname"`
				} `json:"assigneeUser"`
			} `json:"list"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wTodo.Body.Bytes(), &todoResp))
	require.Equal(t, 0, todoResp.Code)
	require.Equal(t, int64(1), todoResp.Data.Total)
	require.NotNil(t, todoResp.Data.List[0].ProcessInstance)
	require.Equal(t, createResp.Data, todoResp.Data.List[0].ProcessInstance.ID)
	require.NotNil(t, todoResp.Data.List[0].ProcessInstance.StartUser)
	require.NotEmpty(t, todoResp.Data.List[0].ProcessInstance.StartUser.Nickname)
	require.NotNil(t, todoResp.Data.List[0].AssigneeUser)

	// 3. Approve task using string ID
	approveBody, _ := json.Marshal(map[string]string{
		"id":     todoResp.Data.List[0].ID.String(),
		"reason": "同意",
	})
	approveReq := authReq(http.MethodPut, "/admin-api/bpm/task/approve", bytes.NewReader(approveBody), env.token, "1")
	approveReq.Header.Set("Content-Type", "application/json")
	wApprove := httptest.NewRecorder()
	env.router.ServeHTTP(wApprove, approveReq)
	var approveResp struct {
		Code int  `json:"code"`
		Data bool `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wApprove.Body.Bytes(), &approveResp))
	require.Equal(t, 0, approveResp.Code)
	require.True(t, approveResp.Data)

	// 4. Create second instance and cancel-by-start-user
	createReq2 := authReq(http.MethodPost, "/admin-api/bpm/process-instance/create",
		bytes.NewBufferString(`{"processDefinitionId":"workshop-proxy-leave"}`), env.token, "1")
	createReq2.Header.Set("Content-Type", "application/json")
	wCreate2 := httptest.NewRecorder()
	env.router.ServeHTTP(wCreate2, createReq2)
	var createResp2 struct {
		Code int    `json:"code"`
		Data string `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wCreate2.Body.Bytes(), &createResp2))
	require.Equal(t, 0, createResp2.Code)

	wCancel := httptest.NewRecorder()
	env.router.ServeHTTP(wCancel, authReq(http.MethodDelete, "/admin-api/bpm/process-instance/cancel-by-start-user?id="+createResp2.Data, nil, env.token, "1"))
	var cancelResp struct {
		Code int  `json:"code"`
		Data bool `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wCancel.Body.Bytes(), &cancelResp))
	require.Equal(t, 0, cancelResp.Code)
	require.True(t, cancelResp.Data)

	var procStatus int
	err := env.store.ReadDB.QueryRowContext(ctx, `SELECT status FROM bpm_process_instance WHERE id = ?`, createResp2.Data).Scan(&procStatus)
	require.NoError(t, err)
	require.Equal(t, 4, procStatus)
}

func makeMultipartReq(t *testing.T, urlPath, fieldName, filename string, content []byte, token string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile(fieldName, filename)
	require.NoError(t, err)
	_, err = fw.Write(content)
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := authReq(http.MethodPost, urlPath, &buf, token, "1")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestInfraFileUploadAndProfilePassword(t *testing.T) {
	env := setupSecurityTestEnv(t)
	ctx := context.Background()

	// 1. Valid .txt upload & static serve
	payload := []byte("hello yaowei attachment")
	wUp := httptest.NewRecorder()
	env.router.ServeHTTP(wUp, makeMultipartReq(t, "/admin-api/infra/file/upload", "file", "note.txt", payload, env.token))
	var upResp struct {
		Code int    `json:"code"`
		Data string `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wUp.Body.Bytes(), &upResp))
	require.Equal(t, 0, upResp.Code)
	require.Contains(t, upResp.Data, "/admin-api/infra/file/static/")

	idx := bytes.Index([]byte(upResp.Data), []byte("/admin-api/infra/file/static/"))
	require.GreaterOrEqual(t, idx, 0)
	staticPath := upResp.Data[idx:]
	wStatic := httptest.NewRecorder()
	env.router.ServeHTTP(wStatic, httptest.NewRequest(http.MethodGet, staticPath, nil))
	require.Equal(t, http.StatusOK, wStatic.Code)
	require.Equal(t, payload, wStatic.Body.Bytes())

	// 2. Disallowed extension (.exe) rejected
	wBadExt := httptest.NewRecorder()
	env.router.ServeHTTP(wBadExt, makeMultipartReq(t, "/admin-api/infra/file/upload", "file", "bad.exe", []byte("MZ"), env.token))
	var badExtResp struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(wBadExt.Body.Bytes(), &badExtResp))
	require.Equal(t, 400, badExtResp.Code)

	// 3. Profile password update rejects wrong old password
	badPwdReq := authReq(http.MethodPut, "/admin-api/system/user/profile/update-password",
		bytes.NewBufferString(`{"oldPassword":"WrongPassword","newPassword":"NewPass456!"}`), env.token, "1")
	badPwdReq.Header.Set("Content-Type", "application/json")
	wBadPwd := httptest.NewRecorder()
	env.router.ServeHTTP(wBadPwd, badPwdReq)
	var badPwdResp struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(wBadPwd.Body.Bytes(), &badPwdResp))
	require.NotEqual(t, 0, badPwdResp.Code)

	// 4. Profile password update with correct old password persists new bcrypt hash
	okPwdReq := authReq(http.MethodPut, "/admin-api/system/user/profile/update-password",
		bytes.NewBufferString(`{"oldPassword":"OldPass123!","newPassword":"NewPass456!"}`), env.token, "1")
	okPwdReq.Header.Set("Content-Type", "application/json")
	wOkPwd := httptest.NewRecorder()
	env.router.ServeHTTP(wOkPwd, okPwdReq)
	var okPwdResp struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(wOkPwd.Body.Bytes(), &okPwdResp))
	require.Equal(t, 0, okPwdResp.Code)

	var newHash string
	err := env.store.ReadDB.QueryRowContext(ctx, `SELECT password FROM system_users WHERE id = ?`, env.userID).Scan(&newHash)
	require.NoError(t, err)
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(newHash), []byte("NewPass456!")))
}

func TestCron5FieldDOWAndSalesReportSchedule(t *testing.T) {
	loc := db.ShanghaiLoc()
	ref := time.Date(2026, 4, 15, 7, 0, 0, 0, loc) // Wednesday

	// 5-field DOW: 1 should map to Monday (NOT Sunday)
	monTimes := computeNextCronTimes("0 8 * * 1", ref, 3)
	require.Len(t, monTimes, 3)
	for _, tm := range monTimes {
		require.Equal(t, time.Monday, tm.Weekday())
	}

	// Sales report missing notify cron: TUE-SAT should skip Sunday & Monday
	salesTimes := computeNextCronTimes("0 0 8 ? * TUE-SAT", ref, 7)
	require.Len(t, salesTimes, 7)
	for _, tm := range salesTimes {
		require.NotEqual(t, time.Sunday, tm.Weekday())
		require.NotEqual(t, time.Monday, tm.Weekday())
	}
}

func TestFilterOutObsoleteMenus(t *testing.T) {
	menus := []system.Menu{
		{ID: 1, ParentID: 0, Name: "系统管理", Type: 1, Path: "/system"},
		{ID: 4, ParentID: 1, Name: "用户管理", Type: 2, Path: "user", Component: "system/user/index"},
		{ID: 181, ParentID: 1, Name: "租户管理", Type: 2, Path: "tenant"},
		{ID: 772, ParentID: 1, Name: "消息中心", Type: 1, Path: "messages"},
		{ID: 98, ParentID: 772, Name: "短信管理", Type: 1, Path: "sms"},
		{ID: 99, ParentID: 98, Name: "短信渠道", Type: 2, Path: "sms-channel", Component: "system/sms/channel/index"},
		{ID: 2800, ParentID: 1, Name: "映射管理", Type: 1, Path: "feishu-kingdee"},

		{ID: 2, ParentID: 0, Name: "基础设施", Type: 1, Path: "/infra"},
		{ID: 14, ParentID: 2, Name: "定时任务", Type: 2, Path: "job", Component: "infra/job/index"},
		{ID: 95, ParentID: 2, Name: "文件管理", Type: 2, Path: "file", Component: "infra/file/index"},
		{ID: 10, ParentID: 2, Name: "配置管理", Type: 2, Path: "config", Component: "infra/config/index"},
		{ID: 89, ParentID: 2, Name: "异常回调日志", Type: 2, Path: "api-error-log", Component: "infra/apiErrorLog/index"},
		{ID: 13060, ParentID: 2, Name: "系统运行状态", Type: 2, Path: "monitor", Component: "infra/monitor/index"},
		{ID: 13070, ParentID: 2, Name: "视频监控墙", Permission: "surveillance:camera:query", Type: 2, Path: "surveillance/wall", Component: "surveillance/wall/index"},
		{ID: 13071, ParentID: 2, Name: "AI告警配置", Permission: "surveillance:alert:query", Type: 2, Path: "surveillance/center", Component: "surveillance/center/index"},
		{ID: 773, ParentID: 2, Name: "监控中心", Type: 1, Path: "monitors"},
		{ID: 17, ParentID: 773, Name: "Redis 监控", Type: 2, Path: "redis", Component: "infra/redis/index"},
		{ID: 19, ParentID: 2, Name: "代码生成", Type: 2, Path: "codegen", Component: "infra/codegen/index"},
		{ID: 195, ParentID: 2, Name: "数据源配置", Type: 2, Path: "data-source-config", Component: "infra/dataSourceConfig/index"},
		{ID: 565, ParentID: 2, Name: "WebSocket", Type: 2, Path: "websocket", Component: "infra/webSocket/index"},

		{ID: 148, ParentID: 0, Name: "工作流程", Type: 1, Path: "/bpm"},
		{ID: 149, ParentID: 148, Name: "流程管理", Type: 1, Path: "manager"},
		{ID: 13050, ParentID: 149, Name: "飞书审批流", Type: 2, Path: "feishu-approval-flow", Component: "attendance/config/feishuFlow"},
		{ID: 168, ParentID: 149, Name: "用户分组", Type: 2, Path: "user-group", Component: "bpm/group/index"},
		{ID: 163, ParentID: 148, Name: "审批中心", Type: 2, Path: "task"},
		{ID: 166, ParentID: 163, Name: "待办任务", Type: 2, Path: "todo", Component: "bpm/task/todo/index"},
		{ID: 747, ParentID: 163, Name: "抄送我的", Type: 2, Path: "copy", Component: "bpm/task/copy/index"},

		{ID: 1476, ParentID: 0, Name: "HRM 人力资源", Type: 1, Path: "/hrm"},
		{ID: 1477, ParentID: 1476, Name: "员工管理", Type: 1, Path: "employee"},
		{ID: 1478, ParentID: 1477, Name: "员工档案", Type: 2, Path: "list", Component: "hrm/employee/index"},
		{ID: 1509, ParentID: 1476, Name: "考勤管理", Type: 1, Path: "attendance"},
		{ID: 1524, ParentID: 1509, Name: "月度汇总", Type: 2, Path: "month", Component: "hrm/attendance/month/index"},

		{ID: 13000, ParentID: 0, Name: "车间考勤", Type: 1, Path: "/attendance"},
		{ID: 13001, ParentID: 13000, Name: "出勤核算台账", Type: 2, Path: "daily-summary", Component: "attendance/dailySummary/index"},

		{ID: 99999, ParentID: 0, Name: "空历史目录", Type: 1, Path: "empty-legacy"},
	}

	filtered := filterOutCRMMenus(menus)
	kept := make(map[int64]bool, len(filtered))
	for _, m := range filtered {
		kept[m.ID] = true
	}

	// Must keep real production menus (including 4 enabled infra modules and surveillance menus)
	for _, id := range []int64{1, 4, 2, 10, 14, 89, 95, 13060, 13070, 13071, 148, 149, 13050, 163, 166, 1476, 1477, 1478, 1509, 1524, 13000, 13001} {
		require.True(t, kept[id], "expected production menu ID %d to be kept", id)
	}
	// Must remove obsolete and empty directory menus
	for _, id := range []int64{181, 772, 98, 99, 2800, 773, 17, 19, 195, 565, 168, 747, 99999} {
		require.False(t, kept[id], "expected obsolete menu ID %d to be removed", id)
	}
}

func TestInfraModules_FileConfigErrorLogMonitor(t *testing.T) {
	env := setupSecurityTestEnv(t)

	// 1. File upload -> infra_file metadata -> page -> delete
	wUp := httptest.NewRecorder()
	env.router.ServeHTTP(wUp, makeMultipartReq(t, "/admin-api/infra/file/upload", "file", "bom_spec.pdf", []byte("%PDF-1.4 test"), env.token))
	require.Equal(t, http.StatusOK, wUp.Code)

	wFilePage := httptest.NewRecorder()
	env.router.ServeHTTP(wFilePage, authReq(http.MethodGet, "/admin-api/infra/file/page?pageNo=1&pageSize=10&path=bom_spec", nil, env.token, "1"))
	var filePageResp struct {
		Code int `json:"code"`
		Data struct {
			Total int64 `json:"total"`
			List  []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
				Type string `json:"type"`
			} `json:"list"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wFilePage.Body.Bytes(), &filePageResp))
	require.Equal(t, 0, filePageResp.Code)
	require.Equal(t, int64(1), filePageResp.Data.Total)
	require.Equal(t, "bom_spec.pdf", filePageResp.Data.List[0].Name)
	require.Contains(t, filePageResp.Data.List[0].Type, "pdf")

	wFileDel := httptest.NewRecorder()
	env.router.ServeHTTP(wFileDel, authReq(http.MethodDelete, fmt.Sprintf("/admin-api/infra/file/delete?id=%d", filePageResp.Data.List[0].ID), nil, env.token, "1"))
	var delResp struct {
		Code int  `json:"code"`
		Data bool `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wFileDel.Body.Bytes(), &delResp))
	require.Equal(t, 0, delResp.Code)
	require.True(t, delResp.Data)

	// 2. Config management: seeded built-in lookup, sensitive key rejection, CRUD, built-in delete guard, export
	wCfgVal := httptest.NewRecorder()
	env.router.ServeHTTP(wCfgVal, authReq(http.MethodGet, "/admin-api/infra/config/get-value-by-key?key=attendance.recalc.debounce.seconds", nil, env.token, "1"))
	var cfgValResp struct {
		Code int    `json:"code"`
		Data string `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wCfgVal.Body.Bytes(), &cfgValResp))
	require.Equal(t, 0, cfgValResp.Code)
	require.Equal(t, "3", cfgValResp.Data)

	// Reject sensitive key name
	badCfgReq := authReq(http.MethodPost, "/admin-api/infra/config/create",
		bytes.NewBufferString(`{"category":"feishu","name":"secret","key":"feishu.app_secret","value":"bad","visible":false}`), env.token, "1")
	badCfgReq.Header.Set("Content-Type", "application/json")
	wBadCfg := httptest.NewRecorder()
	env.router.ServeHTTP(wBadCfg, badCfgReq)
	var badCfgResp struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(wBadCfg.Body.Bytes(), &badCfgResp))
	require.Equal(t, 400, badCfgResp.Code)

	// Create custom key, verify cache invalidation & update
	okCfgReq := authReq(http.MethodPost, "/admin-api/infra/config/create",
		bytes.NewBufferString(`{"category":"mfg","name":"质检批次号","key":"mfg.qc.batch_size","value":"50","visible":true}`), env.token, "1")
	okCfgReq.Header.Set("Content-Type", "application/json")
	wOkCfg := httptest.NewRecorder()
	env.router.ServeHTTP(wOkCfg, okCfgReq)
	var okCfgResp struct {
		Code int   `json:"code"`
		Data int64 `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wOkCfg.Body.Bytes(), &okCfgResp))
	require.Equal(t, 0, okCfgResp.Code)
	require.Greater(t, okCfgResp.Data, int64(0))

	// Block deleting seeded built-in config (id=1, type=1)
	wDelBuiltIn := httptest.NewRecorder()
	env.router.ServeHTTP(wDelBuiltIn, authReq(http.MethodDelete, "/admin-api/infra/config/delete?id=1", nil, env.token, "1"))
	var delBuiltInResp struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(wDelBuiltIn.Body.Bytes(), &delBuiltInResp))
	require.Equal(t, 400, delBuiltInResp.Code)

	wCfgExp := httptest.NewRecorder()
	env.router.ServeHTTP(wCfgExp, authReq(http.MethodGet, "/admin-api/infra/config/export-excel", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wCfgExp.Code)
	require.True(t, bytes.HasPrefix(wCfgExp.Body.Bytes(), []byte("PK")))

	// 3. Lightweight error log record, page, update-status, export
	RecordAPIErrorLog(env.store, APIErrorLogEntry{
		UserID:           env.userID,
		RequestMethod:    http.MethodPost,
		RequestURL:       "/webhook/feishu",
		RequestParams:    "token=abc&foo=bar",
		ExceptionName:    "HTTP_500",
		ExceptionMessage: "simulated upstream error",
		ResultCode:       500,
		TenantID:         1,
	})
	wErrPage := httptest.NewRecorder()
	env.router.ServeHTTP(wErrPage, authReq(http.MethodGet, "/admin-api/infra/api-error-log/page?pageNo=1&pageSize=10&processStatus=0", nil, env.token, "1"))
	var errPageResp struct {
		Code int `json:"code"`
		Data struct {
			Total int64 `json:"total"`
			List  []struct {
				ID            int64  `json:"id"`
				RequestURL    string `json:"requestUrl"`
				ProcessStatus int    `json:"processStatus"`
			} `json:"list"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wErrPage.Body.Bytes(), &errPageResp))
	require.Equal(t, 0, errPageResp.Code)
	require.Equal(t, int64(1), errPageResp.Data.Total)
	require.Equal(t, "/webhook/feishu", errPageResp.Data.List[0].RequestURL)

	wErrUpd := httptest.NewRecorder()
	env.router.ServeHTTP(wErrUpd, authReq(http.MethodPut, fmt.Sprintf("/admin-api/infra/api-error-log/update-status?id=%d&processStatus=1", errPageResp.Data.List[0].ID), nil, env.token, "1"))
	var updErrResp struct {
		Code int  `json:"code"`
		Data bool `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wErrUpd.Body.Bytes(), &updErrResp))
	require.Equal(t, 0, updErrResp.Code)
	require.True(t, updErrResp.Data)

	wErrExp := httptest.NewRecorder()
	env.router.ServeHTTP(wErrExp, authReq(http.MethodGet, "/admin-api/infra/api-error-log/export-excel", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wErrExp.Code)
	require.True(t, bytes.HasPrefix(wErrExp.Body.Bytes(), []byte("PK")))

	// 4. Runtime system monitor endpoint
	wMon := httptest.NewRecorder()
	env.router.ServeHTTP(wMon, authReq(http.MethodGet, "/admin-api/infra/monitor/status", nil, env.token, "1"))
	var monResp struct {
		Code int `json:"code"`
		Data struct {
			Runtime struct {
				GoVersion  string `json:"goVersion"`
				Goroutines int    `json:"goroutines"`
			} `json:"runtime"`
			SQLite struct {
				JournalMode string `json:"journalMode"`
			} `json:"sqlite"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wMon.Body.Bytes(), &monResp))
	require.Equal(t, 0, monResp.Code)
	require.NotEmpty(t, monResp.Data.Runtime.GoVersion)
	require.Greater(t, monResp.Data.Runtime.Goroutines, 0)
	require.Equal(t, "wal", monResp.Data.SQLite.JournalMode)
}

func TestSimplifyMenuNamesMigrationAndSchema(t *testing.T) {
	env := setupSecurityTestEnv(t)
	ctx := context.Background()

	// Seed legacy menu rows that exist in production DB prior to 012 migration
	_, err := env.store.ExecWrite(ctx, `
		INSERT OR REPLACE INTO system_menu (id, name, permission, type, sort, parent_id, path, icon, component, component_name, status, visible, keep_alive, always_show, deleted)
		VALUES
			(148, '审批与协同', '', 1, 20, 0, '/bpm', 'ep:stamp', '', '', 0, 1, 1, 1, 0),
			(13050, '飞书审批流配置', 'attendance:feishu:config', 2, 5, 148, 'manager/feishu-approval-flow', 'ep:connection', 'attendance/config/feishuFlow', 'FeishuApprovalFlowConfig', 0, 1, 1, 1, 0),
			(1520, '班次与设备配置', 'attendance:config:query', 2, 5, 1476, 'attendance/config', 'ep:setting', 'attendance/config/index', 'AttendanceConfig', 0, 1, 1, 1, 0),
			(89, '异常与回调日志', 'infra:api-error-log:query', 2, 4, 2, 'api-error-log', 'ep:warning', 'infra/apiErrorLog/index', 'InfraApiErrorLog', 0, 1, 1, 1, 0)
	`)
	require.NoError(t, err)

	sqlBytes, err := fs.ReadFile(migrations.FS, "012_simplify_menu_names.sql")
	require.NoError(t, err)

	// Execute twice to verify idempotency
	for i := 0; i < 2; i++ {
		_, err = env.store.ExecWrite(ctx, string(sqlBytes))
		require.NoError(t, err)
	}

	// Verify startup schema ensure does not revert 13050 back to '飞书审批流配置'
	attUI := &AttendanceUIHandler{store: env.store}
	attUI.ensureAttendanceFeishuSchema()

	expected := map[int64]string{
		13050: "飞书审批流",
		1520:  "班次与设备",
		13071: "AI告警配置",
		89:    "异常回调日志",
	}
	for id, wantName := range expected {
		var gotName string
		err := env.store.ReadDB.QueryRowContext(ctx, `SELECT name FROM system_menu WHERE id = ?`, id).Scan(&gotName)
		require.NoError(t, err, "query menu id %d", id)
		require.Equal(t, wantName, gotName, "menu id %d name after migration", id)
	}
}
