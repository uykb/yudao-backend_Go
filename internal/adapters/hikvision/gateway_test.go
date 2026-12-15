package hikvision

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"yw-attendance-engine/internal/adapters/db"
)

func openHikTestService(t *testing.T) (*Service, *db.Store) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "hik_test.db")
	store, err := db.OpenSQLite(dbPath, 4, 0, 0)
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.ApplyMigrations(context.Background()); err != nil {
		t.Fatalf("ApplyMigrations failed: %v", err)
	}
	cache := db.NewHotCache(store)
	svc := NewService(store, cache, nil)
	return svc, store
}

func encryptWithPubBase64(t *testing.T, pub *rsa.PublicKey, plaintext string) string {
	t.Helper()
	encoded := url.QueryEscape(plaintext)
	data := []byte(encoded)
	maxBlock := pub.Size() - 11
	var out []byte
	for off := 0; off < len(data); off += maxBlock {
		end := off + maxBlock
		if end > len(data) {
			end = len(data)
		}
		blk, err := rsa.EncryptPKCS1v15(rand.Reader, pub, data[off:end])
		if err != nil {
			t.Fatalf("EncryptPKCS1v15 failed: %v", err)
		}
		out = append(out, blk...)
	}
	return base64.StdEncoding.EncodeToString(out)
}

func insertHikConfigRow(t *testing.T, store *db.Store, factoryCode, factoryName, appKey, appSecretPlain, baseURL, authUser, authPwdPlain, redirectURL string) {
	t.Helper()
	encSecret, err := EncryptSecretHex(appSecretPlain)
	if err != nil {
		t.Fatalf("EncryptSecretHex appSecret failed: %v", err)
	}
	encPwd, err := EncryptSecretHex(authPwdPlain)
	if err != nil {
		t.Fatalf("EncryptSecretHex authPwd failed: %v", err)
	}
	_, err = store.ExecWrite(context.Background(), `
		INSERT INTO attendance_hikvision_config
		(tenant_id, factory_code, factory_name, app_key, app_secret, api_base_url, auto_sync_employee, enabled,
		 auth_username, auth_password, auth_redirect_url, deleted)
		VALUES (1, ?, ?, ?, ?, ?, 1, 1, ?, ?, ?, 0)`,
		factoryCode, factoryName, appKey, encSecret, baseURL, authUser, encPwd, redirectURL)
	if err != nil {
		t.Fatalf("insert config row failed: %v", err)
	}
}

func TestHikGateway_UserTokenCacheRetryAndAOTOURSA(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(priv)
	privB64 := base64.StdEncoding.EncodeToString(der)

	var tokenCalls atomic.Int32
	var userAuthCalls atomic.Int32
	var forceExpiredOnce atomic.Bool
	forceExpiredOnce.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/exchangeAppToken":
			tokenCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": map[string]interface{}{
					"appAccessToken": "at-test-1",
					"expiresIn":      7200,
				},
			})
		case "/auth/third/applyAuthCode":
			n := userAuthCalls.Add(1)
			var reqBody map[string]string
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			if reqBody["userName"] != "admin_hik" || reqBody["redirectUrl"] == "" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 400014, "msg": "missing fields"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": encryptWithPubBase64(t, &priv.PublicKey, `{"authCode":"code-`+string(rune('0'+n))+`"}`),
			})
		case "/auth/third/code2Token":
			if r.URL.Query().Get("querySecret") == "" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 400022, "msg": "require querySecret"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": encryptWithPubBase64(t, &priv.PublicKey, `{"userAccessToken":"ut-fresh-1","expiresIn":30}`),
			})
		case "/team/v1/depart/getDepartDetail":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": encryptWithPubBase64(t, &priv.PublicKey, `{"id":100,"departNo":"BM_AOTOU_ROOT","departName":"鳌头分厂"}`),
			})
		case "/team/v1/depart/add":
			rawBody, _ := io.ReadAll(r.Body)
			var bodyMap map[string]string
			_ = json.Unmarshal(rawBody, &bodyMap)
			if bodyMap["bodySecret"] == "" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 400022, "msg": "require bodySecret"})
				return
			}
			if forceExpiredOnce.Swap(false) {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 400018, "msg": "User-Access-Token expired"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": encryptWithPubBase64(t, &priv.PublicKey, `{"departNo":"BM_AOTOU_SUB_1"}`),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc, store := openHikTestService(t)
	insertHikConfigRow(t, store, "AOTOU", "鳌头厂区", "ak-aotou", privB64, srv.URL, "admin_hik", "pwd123", "https://crm.gzyaowei.cn")

	ctx := context.Background()
	root, err := svc.DiscoverRootDepart(ctx, 1, "AOTOU")
	if err != nil {
		t.Fatalf("DiscoverRootDepart failed: %v", err)
	}
	if root.DepartNo != "BM_AOTOU_ROOT" || root.DepartName != "鳌头分厂" {
		t.Fatalf("unexpected root depart: %+v", root)
	}

	// CreateHikDepartment should hit 400018 once, invalidate cached tokens, re-exchange User-Access-Token, and succeed
	mapping, err := svc.CreateHikDepartment(ctx, 1, "AOTOU", "鳌头一车间", "")
	if err != nil {
		t.Fatalf("CreateHikDepartment failed: %v", err)
	}
	if mapping.HikDepartNo != "BM_AOTOU_SUB_1" || mapping.ParentDepartNo != "BM_AOTOU_ROOT" {
		t.Fatalf("unexpected created mapping: %+v", mapping)
	}
	if userAuthCalls.Load() != 2 {
		t.Fatalf("expected 2 userAuthCalls after token-expiry retry, got %d", userAuthCalls.Load())
	}
}

func TestHikSyncLifecycle_CreateUpdateFailAndRevokeAndPull(t *testing.T) {
	var failFace atomic.Bool
	var revokedTypes []int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/exchangeAppToken":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": map[string]interface{}{"appAccessToken": "at-xh", "expiresIn": 7200},
			})
		case "/auth/third/applyAuthCode":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": map[string]interface{}{"authCode": "xh-code"},
			})
		case "/auth/third/code2Token":
			if r.URL.Query().Get("authCode") != "xh-code" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 100903, "msg": "bad authCode"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": map[string]interface{}{"userAccessToken": "ut-xh", "expiresIn": 30},
			})
		case "/team/v1/depart/getDepartDetail":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": map[string]interface{}{"departNo": "BM_XH_ROOT", "departName": "广州耀威"},
			})
		case "/team/v1/person/add":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": map[string]interface{}{"personNo": "P_1001"},
			})
		case "/team/v1/person/update":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 0, "msg": "ok"})
		case "/team/v1/person/addIdentification":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if int(body["type"].(float64)) == 3 && failFace.Load() {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 150011, "msg": "人脸图像清晰度不足"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 0, "msg": "ok"})
		case "/team/v1/person/deleteIdentification":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			revokedTypes = append(revokedTypes, int(body["type"].(float64)))
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 0, "msg": "ok"})
		case "/team/v1/person/page":
			if r.Method != http.MethodGet || r.URL.Query().Get("departNo") != "BM_XH_ROOT" {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 400014, "msg": "missing departNo"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 0,
				"data": []map[string]interface{}{
					{"personNo": "P_1001", "personName": "张三", "jobNumber": "1001", "departNo": "BM_XH_WORK1", "pathName": "吹瓶车间", "cardNo": "C888999"},
					{"personNo": "P_2002", "personName": "李四", "jobNumber": "2002", "departNo": "BM_XH_ROOT", "pathName": "广州耀威", "phone": "13900001111"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc, store := openHikTestService(t)
	insertHikConfigRow(t, store, "XINHE", "新和厂区", "ak-xh", "secret-xh", srv.URL, "xh_mgr", "pwd123", "https://crm.gzyaowei.cn")

	ctx := context.Background()
	if err := svc.SaveDeptMapping(ctx, 1, HikDeptMappingDTO{
		FactoryCode:   "XINHE",
		LocalDeptName: "吹瓶车间",
		HikDepartNo:   "BM_XH_WORK1",
		HikDepartName: "吹瓶车间",
	}); err != nil {
		t.Fatalf("SaveDeptMapping failed: %v", err)
	}

	empID, err := store.WriteQueryRowInt64(ctx, `
		INSERT INTO attendance_employee (tenant_id, employee_no, name, factory_name, dept_name, card_number, face_url, gender, status, deleted)
		VALUES (1, 'x1001', '张三', '新和厂区', '吹瓶车间', 'C111', 'https://example.com/face.jpg', 1, 0, 0)
		RETURNING id`)
	if err != nil {
		t.Fatalf("insert emp failed: %v", err)
	}

	// 1. Face fails -> sync_status = 2, sync_error contains message, card still synced
	failFace.Store(true)
	ok, err := svc.SyncEmployeeToHikvision(ctx, 1, empID)
	if err != nil || ok {
		t.Fatalf("expected SyncEmployeeToHikvision false without err on credential fail, got ok=%v err=%v", ok, err)
	}
	var syncStatus, faceSynced, cardSynced int
	var personNo, hikDeptNo, syncErr string
	_ = store.ReadDB.QueryRowContext(ctx, `SELECT sync_status, hik_person_no, hik_depart_no, hik_face_synced, hik_card_synced, sync_error FROM attendance_employee WHERE id = ?`, empID).
		Scan(&syncStatus, &personNo, &hikDeptNo, &faceSynced, &cardSynced, &syncErr)
	if syncStatus != 2 || personNo != "P_1001" || hikDeptNo != "BM_XH_WORK1" || faceSynced != 0 || cardSynced != 1 || !strings.Contains(syncErr, "人脸图像清晰度不足") {
		t.Fatalf("unexpected sync failure state: status=%d p=%s d=%s face=%d card=%d err=%s", syncStatus, personNo, hikDeptNo, faceSynced, cardSynced, syncErr)
	}

	// 2. Fix face & update -> uses /person/update and succeeds (sync_status = 1)
	failFace.Store(false)
	ok, err = svc.SyncEmployeeToHikvision(ctx, 1, empID)
	if err != nil || !ok {
		t.Fatalf("expected SyncEmployeeToHikvision true on retry, got ok=%v err=%v", ok, err)
	}
	_ = store.ReadDB.QueryRowContext(ctx, `SELECT sync_status, hik_face_synced, hik_card_synced, sync_error FROM attendance_employee WHERE id = ?`, empID).
		Scan(&syncStatus, &faceSynced, &cardSynced, &syncErr)
	if syncStatus != 1 || faceSynced != 1 || cardSynced != 1 || syncErr != "" {
		t.Fatalf("unexpected sync success state: status=%d face=%d card=%d err=%s", syncStatus, faceSynced, cardSynced, syncErr)
	}

	// 3. Resigned status -> SyncEmployeeToHikvision delegates to RevokeEmployeeCredentials (sync_status = 3)
	_, _ = store.ExecWrite(ctx, `UPDATE attendance_employee SET status = 1 WHERE id = ?`, empID)
	ok, err = svc.SyncEmployeeToHikvision(ctx, 1, empID)
	if err != nil || !ok {
		t.Fatalf("expected revoke on resigned employee to succeed, got ok=%v err=%v", ok, err)
	}
	_ = store.ReadDB.QueryRowContext(ctx, `SELECT sync_status, hik_face_synced, hik_card_synced FROM attendance_employee WHERE id = ?`, empID).
		Scan(&syncStatus, &faceSynced, &cardSynced)
	if syncStatus != 3 || faceSynced != 0 || cardSynced != 0 || len(revokedTypes) != 2 {
		t.Fatalf("unexpected revoke state: status=%d face=%d card=%d revoked=%v", syncStatus, faceSynced, cardSynced, revokedTypes)
	}

	// 4. Reverse reconciliation pulls P_1001 (updates existing) & P_2002 (inserts a2002)
	pullRes, err := svc.PullPersonsFromHikvision(ctx, 1, "XINHE")
	if err != nil {
		t.Fatalf("PullPersonsFromHikvision failed: %v", err)
	}
	if pullRes.TotalPulled != 2 || pullRes.Updated != 1 || pullRes.Inserted != 1 {
		t.Fatalf("unexpected pull result: %+v", pullRes)
	}
	var newEmpNo string
	_ = store.ReadDB.QueryRowContext(ctx, `SELECT employee_no FROM attendance_employee WHERE hik_person_no = 'P_2002' AND deleted = 0`).Scan(&newEmpNo)
	if newEmpNo != "x2002" {
		t.Fatalf("expected pulled XINHE employee_no x2002, got %s", newEmpNo)
	}
	var lisiDept string
	_ = store.ReadDB.QueryRowContext(ctx, `SELECT COALESCE(dept_name,'') FROM attendance_employee WHERE employee_no = 'x2002' AND deleted = 0`).Scan(&lisiDept)
	if lisiDept != "新和生产部" {
		t.Fatalf("expected placeholder hik dept '广州耀威' to normalize to '新和生产部', got %q", lisiDept)
	}
	var zhangsanDept string
	_ = store.ReadDB.QueryRowContext(ctx, `SELECT COALESCE(dept_name,'') FROM attendance_employee WHERE employee_no = 'x1001' AND deleted = 0`).Scan(&zhangsanDept)
	if zhangsanDept != "吹瓶车间" {
		t.Fatalf("expected existing meaningful dept '吹瓶车间' preserved, got %q", zhangsanDept)
	}
}
