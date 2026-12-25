package http

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/adapters/repositories"
	survAdapter "yw-attendance-engine/internal/adapters/surveillance"
	"yw-attendance-engine/internal/domain/system"
)

type survTestEnv struct {
	store   *db.Store
	cache   *db.HotCache
	ws      *WebSocketHandler
	handler *SurveillanceHandler
	router  *gin.Engine
	token   string
}

func setupSurveillanceTestEnv(t *testing.T) *survTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	dbPath := filepath.Join(t.TempDir(), "surv_test.db")
	store, err := db.OpenSQLite(dbPath, 4, db.DefaultMmapSize, db.DefaultCacheSizeKiB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.ApplyMigrations(ctx))

	cache := db.NewHotCache(store)
	sysRepo := repositories.NewSQLiteSystemRepo(store)
	wsHandler := NewWebSocketHandler(cache)
	survHandler := NewSurveillanceHandler(store, cache, wsHandler)
	go survHandler.Start(ctx)

	hash, err := bcrypt.GenerateFromPassword([]byte("Pass123!"), bcrypt.MinCost)
	require.NoError(t, err)
	res, err := store.ExecWrite(ctx, `
		INSERT INTO system_users (username, password, nickname, status, tenant_id, deleted)
		VALUES ('survadmin', ?, '监控管理员', 0, 1, 0)`, string(hash))
	require.NoError(t, err)
	userID, err := res.LastInsertId()
	require.NoError(t, err)

	token := "surv-test-token-2026"
	sessBytes, err := json.Marshal(system.SessionToken{
		UserID:   userID,
		Username: "survadmin",
		TenantID: 1,
	})
	require.NoError(t, err)
	require.NoError(t, cache.Set(ctx, "yw_go_token:"+token, string(sessBytes), time.Hour))

	router := gin.New()
	router.Use(CORSMiddleware())
	router.Use(TenantMiddleware())
	router.Use(AuthMiddleware(cache, sysRepo))
	wsHandler.RegisterRoutes(router)
	survHandler.RegisterRoutes(router)

	return &survTestEnv{
		store:   store,
		cache:   cache,
		ws:      wsHandler,
		handler: survHandler,
		router:  router,
		token:   token,
	}
}

func TestHotCache_MemoryOnlyZeroSQLiteWrites(t *testing.T) {
	env := setupSurveillanceTestEnv(t)

	var before int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM sys_kv_cache`).Scan(&before))

	env.cache.SetMemory("surv:cam_online:MOCK-01", `{"status":1}`, 2*time.Second)
	v, ok := env.cache.GetMemory("surv:cam_online:MOCK-01")
	require.True(t, ok)
	require.Equal(t, `{"status":1}`, v)

	// Confirm GetMemory does NOT touch SQLite and SetMemory does NOT insert into sys_kv_cache
	var after int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM sys_kv_cache`).Scan(&after))
	require.Equal(t, before, after)

	// Wait/simulate expired entry via direct expired key check
	env.cache.SetMemory("surv:expired_test", "x", 1*time.Second)
	time.Sleep(1100 * time.Millisecond)
	_, okExpired := env.cache.GetMemory("surv:expired_test")
	require.False(t, okExpired)
}

func TestSurveillanceMigrationSeedsAndOverview(t *testing.T) {
	env := setupSurveillanceTestEnv(t)

	// Verify menus 13070 and 13071 exist under parent_id=2
	var menuCnt int
	require.NoError(t, env.store.ReadDB.QueryRow(`
		SELECT COUNT(1) FROM system_menu WHERE id IN (13070, 13071) AND parent_id = 2 AND deleted = 0`).Scan(&menuCnt))
	require.Equal(t, 2, menuCnt)

	// Verify overview reflects seeded 1 provider, 6 NVRs (384 channels), 4 cameras, 1 edge node
	w := httptest.NewRecorder()
	env.router.ServeHTTP(w, authReq(http.MethodGet, "/admin-api/surveillance/overview", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Code int `json:"code"`
		Data struct {
			ProviderCount       int    `json:"providerCount"`
			DefaultProviderCode string `json:"defaultProviderCode"`
			NVRTotal            int    `json:"nvrTotal"`
			NVRCapacityTotal    int    `json:"nvrCapacityTotal"`
			CameraTotal         int    `json:"cameraTotal"`
			GPUNodeTotal        int    `json:"gpuNodeTotal"`
			GPUReady            bool   `json:"gpuReady"`
			GPUModelHint        string `json:"gpuModelHint"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Equal(t, 0, resp.Code)
	require.Equal(t, 1, resp.Data.ProviderCount)
	require.Equal(t, "mock", resp.Data.DefaultProviderCode)
	require.Equal(t, 6, resp.Data.NVRTotal)
	require.Equal(t, 384, resp.Data.NVRCapacityTotal)
	require.Equal(t, 4, resp.Data.CameraTotal)
	require.Equal(t, 1, resp.Data.GPUNodeTotal)
	require.False(t, resp.Data.GPUReady)
	require.Contains(t, resp.Data.GPUModelHint, "RTX 4060 Ti")
}

func TestSurveillanceProviderSecretMaskingAndPreservation(t *testing.T) {
	env := setupSurveillanceTestEnv(t)

	// 1. Create a new iSC provider with plaintext secret
	body := `{"providerCode":"isc","providerName":"新和iSC测试","factoryCode":"XINHE","apiBaseUrl":"https://192.168.10.10:443","publicWssUrl":"wss://media.gzyaowei.cn","appKey":"2900001","appSecret":"plain-isc-secret-123","webhookSecret":"plain-wh-secret-456","isDefault":false,"status":0}`
	req := authReq(http.MethodPost, "/admin-api/surveillance/provider/save", bytes.NewBufferString(body), env.token, "1")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	env.router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.NotContains(t, w.Body.String(), "plain-isc-secret-123")
	require.NotContains(t, w.Body.String(), "plain-wh-secret-456")

	var saveResp struct {
		Code int `json:"code"`
		Data struct {
			ID                  int64  `json:"id"`
			AppSecretMasked     string `json:"appSecretMasked"`
			HasAppSecret        bool   `json:"hasAppSecret"`
			WebhookSecretMasked string `json:"webhookSecretMasked"`
			HasWebhookSecret    bool   `json:"hasWebhookSecret"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &saveResp))
	require.Equal(t, 0, saveResp.Code)
	require.True(t, saveResp.Data.HasAppSecret)
	require.Contains(t, saveResp.Data.AppSecretMasked, "****")
	require.True(t, saveResp.Data.HasWebhookSecret)
	require.Contains(t, saveResp.Data.WebhookSecretMasked, "****")

	// 2. Update with empty/masked secret -> preserves encrypted secret in SQLite
	updBody := fmt.Sprintf(`{"id":%d,"providerCode":"isc","providerName":"新和iSC已更新","factoryCode":"XINHE","apiBaseUrl":"https://192.168.10.10:443","appKey":"2900001","appSecret":"%s","webhookSecret":""}`,
		saveResp.Data.ID, saveResp.Data.AppSecretMasked)
	updReq := authReq(http.MethodPost, "/admin-api/surveillance/provider/save", bytes.NewBufferString(updBody), env.token, "1")
	updReq.Header.Set("Content-Type", "application/json")
	wUpd := httptest.NewRecorder()
	env.router.ServeHTTP(wUpd, updReq)
	require.Equal(t, http.StatusOK, wUpd.Code)

	var encApp, encWh string
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT app_secret_enc, webhook_secret_enc FROM surveillance_provider_config WHERE id = ?`, saveResp.Data.ID).Scan(&encApp, &encWh))
	require.Equal(t, "plain-isc-secret-123", hikvision.DecryptSecretHex(encApp))
	require.Equal(t, "plain-wh-secret-456", hikvision.DecryptSecretHex(encWh))
}

func TestSurveillanceCameraTreeOnlineRefreshAndWSBroadcast(t *testing.T) {
	env := setupSurveillanceTestEnv(t)

	// Connect real WebSocket client over httptest.Server
	ts := httptest.NewServer(env.router)
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/infra/ws?token=" + env.token
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer conn.Close()

	// Verify ping -> pong with writeMu protection
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte("ping")))
	_, pongMsg, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, "pong", string(pongMsg))

	// Trigger refresh-online -> updates HotCache memory + broadcasts SURVEILLANCE_ONLINE_STATUS
	w := httptest.NewRecorder()
	env.router.ServeHTTP(w, authReq(http.MethodPost, "/admin-api/surveillance/camera/refresh-online", bytes.NewBufferString(`{}`), env.token, "1"))
	require.Equal(t, http.StatusOK, w.Code)

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, wsMsg, err := conn.ReadMessage()
	require.NoError(t, err)
	var envelope struct {
		Type    string `json:"type"`
		Content string `json:"content"`
	}
	require.NoError(t, json.Unmarshal(wsMsg, &envelope))
	require.Equal(t, "SURVEILLANCE_ONLINE_STATUS", envelope.Type)
	require.Contains(t, envelope.Content, "MOCK-XINHE-01")

	// Tree endpoint returns XINHE & AOTOU with hydrated onlineCount
	wTree := httptest.NewRecorder()
	env.router.ServeHTTP(wTree, authReq(http.MethodGet, "/admin-api/surveillance/camera/tree", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wTree.Code)
	var treeResp struct {
		Code int `json:"code"`
		Data []struct {
			FactoryCode string `json:"factoryCode"`
			TotalCount  int    `json:"totalCount"`
			OnlineCount int    `json:"onlineCount"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wTree.Body.Bytes(), &treeResp))
	require.Equal(t, 0, treeResp.Code)
	require.Len(t, treeResp.Data, 2)
	require.Equal(t, 2, treeResp.Data[0].OnlineCount)
	require.Equal(t, 2, treeResp.Data[1].OnlineCount)

	// Simulate AI alert -> broadcasts SURVEILLANCE_AI_ALERT asynchronously over WS
	simReq := authReq(http.MethodPost, "/admin-api/surveillance/ai/alert/simulate",
		bytes.NewBufferString(`{"cameraIndexCode":"MOCK-AOTOU-01","ruleType":"SMOKING","triggerFeishu":false}`), env.token, "1")
	simReq.Header.Set("Content-Type", "application/json")
	wSim := httptest.NewRecorder()
	env.router.ServeHTTP(wSim, simReq)
	require.Equal(t, http.StatusOK, wSim.Code)

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, wsAlertMsg, err := conn.ReadMessage()
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(wsAlertMsg, &envelope))
	require.Equal(t, "SURVEILLANCE_AI_ALERT", envelope.Type)
	require.Contains(t, envelope.Content, "MOCK-AOTOU-01")
}

func TestSurveillanceEdgeWebhooks_HMACReplayCooldownBackfillAndHeartbeat(t *testing.T) {
	env := setupSurveillanceTestEnv(t)

	// Set webhook secret on xinhe-gpu-01
	const edgeSecret = "edge-hmac-secret-2026"
	encSec, err := hikvision.EncryptSecretHex(edgeSecret)
	require.NoError(t, err)
	_, err = env.store.ExecWrite(context.Background(), `
		UPDATE surveillance_edge_node SET webhook_secret_enc = ? WHERE node_id = 'xinhe-gpu-01'`, encSec)
	require.NoError(t, err)

	// Connect WS listener to assert backfill does NOT push WS alerts
	ts := httptest.NewServer(env.router)
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/infra/ws?token=" + env.token
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer conn.Close()

	sendSigned := func(path string, body []byte, nonce string, overrideSig string) *httptest.ResponseRecorder {
		tsStr := strconv.FormatInt(time.Now().Unix(), 10)
		sig := overrideSig
		if sig == "" {
			sig = survAdapter.SignEdgeWebhookPayload(edgeSecret, tsStr, nonce, body)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-YW-Timestamp", tsStr)
		req.Header.Set("X-YW-Nonce", nonce)
		req.Header.Set("X-YW-Signature", sig)
		req.Header.Set("X-YW-Node-Id", "xinhe-gpu-01")
		w := httptest.NewRecorder()
		env.router.ServeHTTP(w, req)
		return w
	}

	alertBody := []byte(`{"event_id":"evt_xh_001","node_id":"xinhe-gpu-01","factory_code":"XINHE","camera_index_code":"MOCK-XINHE-01","camera_name":"新和一车间印刷机东侧","rule_type":"NO_HELMET","alert_level":"HIGH","yoloConfidence":0.88,"vlm_verify":{"verified":true,"model":"qwen25-vl-7b","confidence":0.95,"reason":"未佩戴安全帽"}}`)

	// 1. Invalid signature -> 401
	wBad := sendSigned("/webhook/surveillance/ai-alert", alertBody, "n-bad", "v1=deadbeef")
	require.Equal(t, http.StatusUnauthorized, wBad.Code)

	// 2. Oversized body (> 64KB) -> 413
	huge := append([]byte(`{"pad":"`), bytes.Repeat([]byte("a"), 70*1024)...)
	huge = append(huge, []byte(`"}`)...)
	wBig := sendSigned("/webhook/surveillance/ai-alert", huge, "n-big", "")
	require.Equal(t, http.StatusRequestEntityTooLarge, wBig.Code)

	// 3. First valid alert -> accepted + WS broadcast
	w1 := sendSigned("/webhook/surveillance/ai-alert", alertBody, "n-001", "")
	require.Equal(t, http.StatusOK, w1.Code)
	require.Contains(t, w1.Body.String(), `"status":"accepted"`)

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, wsMsg, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Contains(t, string(wsMsg), "SURVEILLANCE_AI_ALERT")

	// 4. Replay same nonce -> 401
	wReplay := sendSigned("/webhook/surveillance/ai-alert", alertBody, "n-001", "")
	require.Equal(t, http.StatusUnauthorized, wReplay.Code)

	// 5. Same external_event_id with fresh nonce -> duplicate
	wDup := sendSigned("/webhook/surveillance/ai-alert", alertBody, "n-002", "")
	require.Equal(t, http.StatusOK, wDup.Code)
	require.Contains(t, wDup.Body.String(), `"status":"duplicate"`)

	// 6. Different external_event_id on same camera+rule within cooldown -> cooldown_suppressed
	alertBody2 := []byte(`{"event_id":"evt_xh_002","node_id":"xinhe-gpu-01","factory_code":"XINHE","camera_index_code":"MOCK-XINHE-01","rule_type":"NO_HELMET","alert_level":"HIGH"}`)
	wCool := sendSigned("/webhook/surveillance/ai-alert", alertBody2, "n-003", "")
	require.Equal(t, http.StatusOK, wCool.Code)
	require.Contains(t, wCool.Body.String(), `"status":"cooldown_suppressed"`)

	// 7. Backfill alert -> accepted silently without WS broadcast
	backfillBody := []byte(`{"event_id":"evt_xh_backfill_1","node_id":"xinhe-gpu-01","factory_code":"XINHE","camera_index_code":"MOCK-XINHE-01","rule_type":"NO_HELMET","is_backfill":true,"alert_time":"2026-12-16 08:00:00"}`)
	wBackfill := sendSigned("/webhook/surveillance/ai-alert", backfillBody, "n-004", "")
	require.Equal(t, http.StatusOK, wBackfill.Code)
	require.Contains(t, wBackfill.Body.String(), `"status":"accepted"`)

	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	_, _, wsErr := conn.ReadMessage()
	require.Error(t, wsErr) // Expected timeout: backfill must NOT trigger WS broadcast

	// 8. Edge heartbeat -> writes HotCache memory only, reflected in /edge-node/list & /overview
	hbBody := []byte(`{"node_id":"xinhe-gpu-01","vram_used_mb":9800,"vram_total_mb":16384,"gpu_util_pct":64,"active_streams":32,"fps":28.5}`)
	wHB := sendSigned("/webhook/surveillance/edge-heartbeat", hbBody, "n-hb-1", "")
	require.Equal(t, http.StatusOK, wHB.Code)

	wNodes := httptest.NewRecorder()
	env.router.ServeHTTP(wNodes, authReq(http.MethodGet, "/admin-api/surveillance/edge-node/list", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wNodes.Code)
	require.NotContains(t, wNodes.Body.String(), edgeSecret)
	require.Contains(t, wNodes.Body.String(), `"online":true`)
	require.Contains(t, wNodes.Body.String(), `"active_streams":32`)

	// Review alert -> mark false positive (2) & export samples
	var alertID int64
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT id FROM surveillance_ai_alert WHERE external_event_id = 'evt_xh_001'`).Scan(&alertID))
	revReq := authReq(http.MethodPut, "/admin-api/surveillance/ai/alert/review",
		bytes.NewBufferString(fmt.Sprintf(`{"id":%d,"reviewStatus":2,"reviewNote":"喝水误报"}`, alertID)), env.token, "1")
	revReq.Header.Set("Content-Type", "application/json")
	wRev := httptest.NewRecorder()
	env.router.ServeHTTP(wRev, revReq)
	require.Equal(t, http.StatusOK, wRev.Code)
	require.Contains(t, wRev.Body.String(), `"data":true`)

	wExp := httptest.NewRecorder()
	env.router.ServeHTTP(wExp, authReq(http.MethodGet, "/admin-api/surveillance/ai/alert/export-samples?reviewStatus=2", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wExp.Code)
	require.Contains(t, wExp.Body.String(), "hard_negative_false_positive")

	// Deploy config check
	wDep := httptest.NewRecorder()
	env.router.ServeHTTP(wDep, authReq(http.MethodGet, "/admin-api/surveillance/edge-node/deploy-config?nodeId=xinhe-gpu-01", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wDep.Code)
	require.Contains(t, wDep.Body.String(), "/webhook/surveillance/ai-alert")
	require.Contains(t, wDep.Body.String(), "envTemplate")
}

func TestSurveillanceAIRuleFeishuSSRFAndMasking(t *testing.T) {
	env := setupSurveillanceTestEnv(t)

	// SSRF blocked for non-Feishu host
	badReq := authReq(http.MethodPost, "/admin-api/surveillance/ai/rule/save",
		bytes.NewBufferString(`{"ruleName":"测试规则","ruleType":"NO_HELMET","feishuWebhook":"http://127.0.0.1:8080/hook"}`), env.token, "1")
	badReq.Header.Set("Content-Type", "application/json")
	wBad := httptest.NewRecorder()
	env.router.ServeHTTP(wBad, badReq)
	require.Equal(t, http.StatusOK, wBad.Code)
	require.Contains(t, wBad.Body.String(), `"code":400`)

	// Valid Feishu webhook is encrypted in DB and masked in API response
	goodHook := "https://open.feishu.cn/open-apis/bot/v2/hook/test-surveillance-hook-12345"
	goodReq := authReq(http.MethodPost, "/admin-api/surveillance/ai/rule/save",
		bytes.NewBufferString(fmt.Sprintf(`{"ruleName":"高危禁烟","ruleType":"SMOKING","feishuWebhook":"%s","enabled":true}`, goodHook)), env.token, "1")
	goodReq.Header.Set("Content-Type", "application/json")
	wGood := httptest.NewRecorder()
	env.router.ServeHTTP(wGood, goodReq)
	require.Equal(t, http.StatusOK, wGood.Code)
	require.NotContains(t, wGood.Body.String(), goodHook)
	require.Contains(t, wGood.Body.String(), `"hasFeishuWebhook":true`)
	require.Contains(t, wGood.Body.String(), `"feishuWebhookMasked":"https://open.feish******`)
}

func TestSurveillanceISCProSyncTreeNVRAndSnapshotProxy(t *testing.T) {
	env := setupSurveillanceTestEnv(t)
	uploadDir := filepath.Join(t.TempDir(), "uploads")
	t.Setenv("UPLOAD_DIR", uploadDir)

	validJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	var iscURL string
	iscSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/pic/live1.jpg" {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPEG)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/pic/fail.jpg" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/artemis/api/resource/v1/regions":
			// Includes 3-level hierarchy, empty region R_EMPTY, and a cycle R_CYC_A <-> R_CYC_B
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":6,"list":[
				{"indexCode":"R_ROOT","name":"耀威总部","parentIndexCode":"-1","regionPath":"@R_ROOT@"},
				{"indexCode":"R_WORK","name":"新和车间","parentIndexCode":"R_ROOT","regionPath":"@R_ROOT@R_WORK@"},
				{"indexCode":"R_LINE","name":"印刷一线","parentIndexCode":"R_WORK","regionPath":"@R_ROOT@R_WORK@R_LINE@"},
				{"indexCode":"R_EMPTY","name":"空区域","parentIndexCode":"R_ROOT","regionPath":"@R_ROOT@R_EMPTY@"},
				{"indexCode":"R_CYC_A","name":"环A","parentIndexCode":"R_CYC_B","regionPath":""},
				{"indexCode":"R_CYC_B","name":"环B","parentIndexCode":"R_CYC_A","regionPath":""}
			]}}`))
		case "/artemis/api/resource/v1/encodeDevice/search":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":1,"list":[
				{"indexCode":"NVR-SYNC-01","name":"同步后NVR名称","devTypeCode":"iDS-8664NX-i9/X","ip":"192.168.10.21","port":8000,"treatyType":"hiksdk_net","chanNum":32,"regionPathName":"耀威总部/新和车间"}
			]}}`))
		case "/artemis/api/resource/v2/camera/search":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":3,"list":[
				{"cameraIndexCode":"CAM-LINE-1","cameraName":"一线机台1","cameraType":1,"channelNo":1,"encodeDevIndexCode":"NVR-SYNC-01","regionIndexCode":"R_LINE","regionPathName":"耀威总部/新和车间/印刷一线","capabilitySet":"video,ptz"},
				{"cameraIndexCode":"CAM-CYC-1","cameraName":"环测试1","cameraType":0,"channelNo":2,"encodeDevIndexCode":"NVR-SYNC-01","regionIndexCode":"R_CYC_A","regionPathName":"新和/环A","capabilitySet":"video"},
				{"cameraIndexCode":"CAM-FALLBACK-1","cameraName":"兜底通道","cameraType":0,"channelNo":3,"encodeDevIndexCode":"","regionIndexCode":"R_NOT_IN_DB","regionName":"未同步分组","regionPathName":"鳌头/未同步分组","capabilitySet":"video"}
			]}}`))
		case "/artemis/api/nms/v1/online/camera/get":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"list":[
				{"indexCode":"CAM-LINE-1","online":1},
				{"indexCode":"CAM-CYC-1","online":0},
				{"indexCode":"CAM-FALLBACK-1","online":1}
			]}}`))
		case "/artemis/api/nms/v1/online/encode_device/get":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"list":[{"indexCode":"NVR-SYNC-01","online":1}]}}`))
		case "/artemis/api/video/v1/manualCapture":
			_, _ = fmt.Fprintf(w, `{"code":"0","msg":"success","data":{"picUrl":"%s/pic/live1.jpg?token=signed"}}`, iscURL)
		case "/artemis/api/video/v2/cameras/previewURLs":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"url":"ws://10.0.0.9:559/media/cam1"}}`))
		case "/artemis/api/video/v2/cameras/playbackURLs":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"url":"ws://10.0.0.9:559/openUrl/pb1","list":[{"beginTime":"2026-12-18T11:00:00.000+08:00","endTime":"2026-12-18T11:05:00.000+08:00","size":999}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer iscSrv.Close()
	iscURL = iscSrv.URL

	// Save iSC provider
	saveProvBody := fmt.Sprintf(`{"providerCode":"isc","providerName":"iSC Pro测试","factoryCode":"ALL","apiBaseUrl":"%s","publicWssUrl":"wss://media.gzyaowei.cn:8443","appKey":"ak1","appSecret":"sk1","extraConfigJson":"{\"lanWssUrl\":\"ws://192.168.10.200:559\"}","isDefault":false,"status":0}`, iscURL)
	provReq := authReq(http.MethodPost, "/admin-api/surveillance/provider/save", bytes.NewBufferString(saveProvBody), env.token, "1")
	provReq.Header.Set("Content-Type", "application/json")
	wProv := httptest.NewRecorder()
	env.router.ServeHTTP(wProv, provReq)
	require.Equal(t, http.StatusOK, wProv.Code)
	var provResp struct {
		Code int `json:"code"`
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wProv.Body.Bytes(), &provResp))
	require.Equal(t, 0, provResp.Code)
	pid := provResp.Data.ID

	// Pre-insert manual NVR with custom remark & channel_capacity to verify preservation
	_, err := env.store.ExecWrite(context.Background(), `
		INSERT INTO surveillance_nvr (provider_id, nvr_code, nvr_name, factory_code, channel_capacity, remark, tenant_id, deleted)
		VALUES (?, 'NVR-SYNC-01', '手工旧名称', 'XINHE', 128, '手工备注必须保留', 1, 0)`, pid)
	require.NoError(t, err)

	var kvBefore int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM sys_kv_cache`).Scan(&kvBefore))

	// Sync cameras (also syncs regions, NVRs, camera/NVR online statuses into HotCache memory)
	syncReq := authReq(http.MethodPost, "/admin-api/surveillance/camera/sync", bytes.NewBufferString(fmt.Sprintf(`{"providerId":%d}`, pid)), env.token, "1")
	syncReq.Header.Set("Content-Type", "application/json")
	wSync := httptest.NewRecorder()
	env.router.ServeHTTP(wSync, syncReq)
	require.Equal(t, http.StatusOK, wSync.Code)
	require.Contains(t, wSync.Body.String(), `"syncedCount":3`)
	require.Contains(t, wSync.Body.String(), `"regionsSynced":6`)
	require.Contains(t, wSync.Body.String(), `"nvrsSynced":1`)

	// Zero SQLite writes to sys_kv_cache for online statuses
	var kvAfter int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM sys_kv_cache`).Scan(&kvAfter))
	require.Equal(t, kvBefore, kvAfter)

	// Verify NVR manual fields preserved & onlineStatus hydrated from memory
	wNVR := httptest.NewRecorder()
	env.router.ServeHTTP(wNVR, authReq(http.MethodGet, fmt.Sprintf("/admin-api/surveillance/nvr/list?providerId=%d", pid), nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wNVR.Code)
	require.Contains(t, wNVR.Body.String(), `"remark":"手工备注必须保留"`)
	require.Contains(t, wNVR.Body.String(), `"channelCapacity":128`)
	require.Contains(t, wNVR.Body.String(), `"nvrName":"同步后NVR名称"`)
	require.Contains(t, wNVR.Body.String(), `"onlineStatus":1`)

	// Verify camera nvr_id mapped from nvr_code
	var mappedNVRID, expectedNVRID int64
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT id FROM surveillance_nvr WHERE nvr_code = 'NVR-SYNC-01'`).Scan(&expectedNVRID))
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT nvr_id FROM surveillance_camera WHERE camera_index_code = 'CAM-LINE-1'`).Scan(&mappedNVRID))
	require.Equal(t, expectedNVRID, mappedNVRID)

	// Verify hierarchical GetCameraTree (omits empty region R_EMPTY, cycle-safe, bottom-up counts, fallback 2-level)
	wTree := httptest.NewRecorder()
	env.router.ServeHTTP(wTree, authReq(http.MethodGet, fmt.Sprintf("/admin-api/surveillance/camera/tree?providerId=%d", pid), nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wTree.Code)
	treeBody := wTree.Body.String()
	require.NotContains(t, treeBody, "R_EMPTY")
	require.Contains(t, treeBody, `"label":"耀威总部"`)
	require.Contains(t, treeBody, `"label":"新和车间"`)
	require.Contains(t, treeBody, `"label":"印刷一线"`)
	require.Contains(t, treeBody, `"label":"未同步分组"`)

	var treeResp struct {
		Code int `json:"code"`
		Data []struct {
			FactoryCode string `json:"factoryCode"`
			TotalCount  int    `json:"totalCount"`
			OnlineCount int    `json:"onlineCount"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wTree.Body.Bytes(), &treeResp))
	require.Len(t, treeResp.Data, 2)
	require.Equal(t, "XINHE", treeResp.Data[0].FactoryCode)
	require.Equal(t, 2, treeResp.Data[0].TotalCount)
	require.Equal(t, 1, treeResp.Data[0].OnlineCount)
	require.Equal(t, "AOTOU", treeResp.Data[1].FactoryCode)
	require.Equal(t, 1, treeResp.Data[1].TotalCount)
	require.Equal(t, 1, treeResp.Data[1].OnlineCount)

	// Verify /stream/preview with routeMode=lan & /stream/playback with options
	prevReq := authReq(http.MethodPost, "/admin-api/surveillance/stream/preview",
		bytes.NewBufferString(fmt.Sprintf(`{"providerId":%d,"cameraIndexCode":"CAM-LINE-1","streamType":1,"routeMode":"lan"}`, pid)), env.token, "1")
	prevReq.Header.Set("Content-Type", "application/json")
	wPrev := httptest.NewRecorder()
	env.router.ServeHTTP(wPrev, prevReq)
	require.Equal(t, http.StatusOK, wPrev.Code)
	require.Contains(t, wPrev.Body.String(), `"routeMode":"lan"`)
	require.Contains(t, wPrev.Body.String(), `"url":"ws://192.168.10.200:559/media/cam1"`)

	pbReq := authReq(http.MethodPost, "/admin-api/surveillance/stream/playback",
		bytes.NewBufferString(fmt.Sprintf(`{"providerId":%d,"cameraIndexCode":"CAM-LINE-1","beginTime":"2026-12-18 11:00:00","endTime":"2026-12-18 11:05:00","recordLocation":1,"lockType":0}`, pid)), env.token, "1")
	pbReq.Header.Set("Content-Type", "application/json")
	wPB := httptest.NewRecorder()
	env.router.ServeHTTP(wPB, pbReq)
	require.Equal(t, http.StatusOK, wPB.Code)
	require.Contains(t, wPB.Body.String(), `"recordLocation":1`)
	require.Contains(t, wPB.Body.String(), `"beginUtc":"2026-12-18T03:00:00Z"`)
	require.Contains(t, wPB.Body.String(), `"size":999`)

	// Verify CaptureSnapshot proxies JPEG to uploadDir + infra_file row (zero SQLite BLOB)
	snapReq := authReq(http.MethodPost, "/admin-api/surveillance/camera/snapshot",
		bytes.NewBufferString(fmt.Sprintf(`{"providerId":%d,"cameraIndexCode":"CAM-LINE-1"}`, pid)), env.token, "1")
	snapReq.Header.Set("Content-Type", "application/json")
	wSnap := httptest.NewRecorder()
	env.router.ServeHTTP(wSnap, snapReq)
	require.Equal(t, http.StatusOK, wSnap.Code)
	var snapResp struct {
		Code int `json:"code"`
		Data struct {
			ImageURL string `json:"imageUrl"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wSnap.Body.Bytes(), &snapResp))
	require.Contains(t, snapResp.Data.ImageURL, "/admin-api/infra/file/static/snap_")

	var fileCnt int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM infra_file WHERE url = ?`, snapResp.Data.ImageURL).Scan(&fileCnt))
	require.Equal(t, 1, fileCnt)
	entries, err := os.ReadDir(uploadDir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	savedBytes, err := os.ReadFile(filepath.Join(uploadDir, entries[0].Name()))
	require.NoError(t, err)
	require.Equal(t, validJPEG, savedBytes)
}

func TestSurveillanceCleanupMockMigrationConditional(t *testing.T) {
	env := setupSurveillanceTestEnv(t)

	// Fresh DB has no non-mock provider -> mock seed data remains active.
	var mockProviders, mockCams, mockNVRs int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_provider_config WHERE provider_code = 'mock' AND deleted = 0`).Scan(&mockProviders))
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_camera WHERE camera_index_code LIKE 'MOCK-%' AND deleted = 0`).Scan(&mockCams))
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_nvr WHERE deleted = 0`).Scan(&mockNVRs))
	require.Equal(t, 1, mockProviders)
	require.Equal(t, 4, mockCams)
	require.Equal(t, 6, mockNVRs)

	// Seed a mock region and mock AI alert to verify all mock tables are cleaned.
	_, err := env.store.ExecWrite(context.Background(), `
		INSERT INTO surveillance_region (provider_id, region_code, region_name, parent_code, factory_code, tenant_id, deleted)
		VALUES ((SELECT id FROM surveillance_provider_config WHERE provider_code = 'mock' LIMIT 1), 'MOCK_REG_1', '演示区域', '', 'XINHE', 1, 0)`)
	require.NoError(t, err)
	_, err = env.store.ExecWrite(context.Background(), `
		INSERT INTO surveillance_ai_alert (tenant_id, source_type, camera_index_code, camera_name, rule_type, alert_level, alert_time, deleted)
		VALUES (1, 'mock', 'MOCK-XINHE-01', '演示点位', 'NO_HELMET', 'HIGH', '2026-12-19 10:00:00', 0)`)
	require.NoError(t, err)

	// Add an enabled real iSC provider.
	_, err = env.store.ExecWrite(context.Background(), `
		INSERT INTO surveillance_provider_config (tenant_id, provider_code, provider_name, factory_code, api_base_url, public_wss_url, app_key, app_secret_enc, is_default, status, deleted)
		VALUES (1, 'isc', '新和海康isc', 'ALL', 'https://isc.gzyaowei.cn:18444', 'wss://isc.gzyaowei.cn:18443', 'ak', 'enc', 1, 0, 0)`)
	require.NoError(t, err)

	// Execute migration 015 SQL.
	migBytes, err := os.ReadFile("../../../../migrations/015_cleanup_surveillance_mock.sql")
	require.NoError(t, err)
	_, err = env.store.ExecWrite(context.Background(), string(migBytes))
	require.NoError(t, err)

	var activeMockProv, activeMockCam, activeMockReg, activeMockNVR, activeMockAlert, activeISC int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_provider_config WHERE provider_code = 'mock' AND deleted = 0`).Scan(&activeMockProv))
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_camera WHERE camera_index_code LIKE 'MOCK-%' AND deleted = 0`).Scan(&activeMockCam))
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_region WHERE deleted = 0`).Scan(&activeMockReg))
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_nvr WHERE deleted = 0`).Scan(&activeMockNVR))
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_ai_alert WHERE deleted = 0`).Scan(&activeMockAlert))
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_provider_config WHERE provider_code = 'isc' AND deleted = 0 AND is_default = 1`).Scan(&activeISC))
	require.Equal(t, 0, activeMockProv)
	require.Equal(t, 0, activeMockCam)
	require.Equal(t, 0, activeMockReg)
	require.Equal(t, 0, activeMockNVR)
	require.Equal(t, 0, activeMockAlert)
	require.Equal(t, 1, activeISC)
}

func TestSurveillanceHybridAI_MigrationSeedVLMConfigWebhookPatrolAndPrune(t *testing.T) {
	env := setupSurveillanceTestEnv(t)
	ctx := context.Background()

	// 1. Verify migration 016 seeded 2 disabled Gemini presets & 3 pilot rules.
	var vlmCount, pilotCount int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_vlm_config WHERE provider_code = 'gemini' AND enabled = 0 AND deleted = 0`).Scan(&vlmCount))
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_ai_rule WHERE rule_code LIKE 'PILOT_%' AND deleted = 0`).Scan(&pilotCount))
	require.Equal(t, 2, vlmCount)
	require.Equal(t, 3, pilotCount)

	// 2. Seed pilot cameras and a mock iSC + VLM server.
	validJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	var vlmCalls int32
	var nextViolation atomic.Bool
	nextViolation.Store(false)

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/pic") {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPEG)
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			atomic.AddInt32(&vlmCalls, 1)
			w.Header().Set("Content-Type", "application/json")
			if nextViolation.Load() {
				_, _ = w.Write([]byte(`{"model":"gemini-2.5-flash-lite","choices":[{"message":{"content":"{\"violation\":true,\"confidence\":0.92,\"reason\":\"卸货通道发现托盘占道\"}"}}],"usage":{"prompt_tokens":900,"completion_tokens":20}}`))
			} else {
				_, _ = w.Write([]byte(`{"model":"gemini-2.5-flash-lite","choices":[{"message":{"content":"{\"violation\":false,\"confidence\":0.95,\"reason\":\"画面正常无异常\"}"}}],"usage":{"prompt_tokens":900,"completion_tokens":18}}`))
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/artemis/api/video/v1/manualCapture":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"picUrl":"/pic?=snap1"}}`))
		case "/artemis/api/eventService/v1/eventSubscriptionByEventTypes":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":null}`))
		case "/artemis/api/eventService/v1/eventSubscriptionView":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"detail":[]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockSrv.Close()

	// Insert pilot iSC provider & dock camera.
	skEnc, encErr := hikvision.EncryptSecretHex("sk")
	require.NoError(t, encErr)
	pid, err := env.store.WriteQueryRowInt64(ctx, `
		INSERT INTO surveillance_provider_config (tenant_id, provider_code, provider_name, factory_code, api_base_url, public_wss_url, app_key, app_secret_enc, is_default, status, deleted)
		VALUES (1, 'isc', 'Test iSC', 'ALL', ?, 'wss://isc.gzyaowei.cn:18443', 'ak', ?, 1, 0, 0) RETURNING id`, mockSrv.URL, skEnc)
	require.NoError(t, err)
	_, err = env.store.ExecWrite(ctx, `
		INSERT INTO surveillance_camera (provider_id, factory_code, region_code, region_name, camera_index_code, camera_name, enabled, tenant_id, deleted)
		VALUES (?, 'XINHE', 'R1', '12-1F(车间)', '11c6437069c842fe8ab6f3eba89fce5f', '12栋卸货平台', 1, 1, 0)`, pid)
	require.NoError(t, err)

	// 3. Configure & enable PRIMARY VLM config via API, verifying key is masked on read.
	var primaryID int64
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT id FROM surveillance_vlm_config WHERE role = 'PRIMARY' LIMIT 1`).Scan(&primaryID))
	saveBody := fmt.Sprintf(`{"id":%d,"providerCode":"gemini","providerName":"Gemini Test","role":"PRIMARY","apiBaseUrl":"%s/v1","modelName":"gemini-2.5-flash-lite","apiKey":"secret-gemini-key-xyz","mediaResolution":"medium","disableThinking":true,"timeoutSec":10,"maxConcurrency":2,"maxSnapshotKb":1536,"dailyCallLimit":100,"enabled":true}`, primaryID, mockSrv.URL)
	reqSave := authReq(http.MethodPost, "/admin-api/surveillance/ai/vlm-config/save", bytes.NewBufferString(saveBody), env.token, "1")
	reqSave.Header.Set("Content-Type", "application/json")
	wSave := httptest.NewRecorder()
	env.router.ServeHTTP(wSave, reqSave)
	require.Equal(t, http.StatusOK, wSave.Code)
	require.NotContains(t, wSave.Body.String(), "secret-gemini-key-xyz")
	require.Contains(t, wSave.Body.String(), `"hasApiKey":true`)

	// 4. Subscribe iSC events via API.
	subBody := fmt.Sprintf(`{"providerId":%d,"eventDest":"http://192.168.8.111:18080/isc-event","subType":0,"eventTypes":[131585,131588,131591],"webhookToken":"isc-wh-token-999"}`, pid)
	reqSub := authReq(http.MethodPost, "/admin-api/surveillance/isc/subscription/sync", bytes.NewBufferString(subBody), env.token, "1")
	reqSub.Header.Set("Content-Type", "application/json")
	wSub := httptest.NewRecorder()
	env.router.ServeHTTP(wSub, reqSub)
	require.Equal(t, http.StatusOK, wSub.Code)
	require.Contains(t, wSub.Body.String(), `"code":0`)

	// 5. Webhook rejects bad token with 401.
	wBad := httptest.NewRecorder()
	badReq, _ := http.NewRequest(http.MethodPost, "/webhook/surveillance/isc-event?token=wrong", bytes.NewBufferString(`{"params":{"events":[]}}`))
	env.router.ServeHTTP(wBad, badReq)
	require.Equal(t, http.StatusUnauthorized, wBad.Code)

	// 6. Start workers briefly; test VLM-rejected event creates ZERO alert rows.
	workerCtx, cancelWorkers := context.WithCancel(ctx)
	go env.handler.Start(workerCtx)
	defer cancelWorkers()

	evPayload := `{"method":"OnEventNotify","params":{"sendTime":"2026-12-19T13:45:00+08:00","events":[{"eventId":"ev-fp-1","srcIndex":"11c6437069c842fe8ab6f3eba89fce5f","srcName":"12栋卸货平台","eventType":131588,"data":{"picUri":"/pic?=fp1"}}]}}`
	wOK := httptest.NewRecorder()
	okReq, _ := http.NewRequest(http.MethodPost, "/webhook/surveillance/isc-event?token=isc-wh-token-999", bytes.NewBufferString(evPayload))
	okReq.Header.Set("Content-Type", "application/json")
	env.router.ServeHTTP(wOK, okReq)
	require.Equal(t, http.StatusOK, wOK.Code)
	require.Contains(t, wOK.Body.String(), `"enqueued":1`)

	require.Eventually(t, func() bool {
		return atomic.LoadInt32(&vlmCalls) >= 1
	}, 3*time.Second, 50*time.Millisecond)
	time.Sleep(150 * time.Millisecond)

	var alertCnt int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_ai_alert WHERE source_type = 'ISC_VLM_HYBRID' AND deleted = 0`).Scan(&alertCnt))
	require.Equal(t, 0, alertCnt)

	// 7. Flip VLM verdict to violation=true -> RunVLMPatrolJob writes CLOUD_VLM_PATROL alert.
	nextViolation.Store(true)
	msg, err := env.handler.RunVLMPatrolJob(WithInfraJobManualTrigger(ctx), 1, "{}")
	require.NoError(t, err)
	require.Contains(t, msg, "触发告警 1 条")

	var patrolCnt int
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT COUNT(1) FROM surveillance_ai_alert WHERE source_type = 'CLOUD_VLM_PATROL' AND deleted = 0`).Scan(&patrolCnt))
	require.Equal(t, 1, patrolCnt)

	// 8. Overview exposes VLM + iSC subscription flags.
	wOv := httptest.NewRecorder()
	env.router.ServeHTTP(wOv, authReq(http.MethodGet, "/admin-api/surveillance/overview", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wOv.Code)
	require.Contains(t, wOv.Body.String(), `"vlmEnabled":true`)
	require.Contains(t, wOv.Body.String(), `"iscSubActive":true`)

	// 9. Prune job removes old unreviewed snap_* while keeping human-reviewed ones.
	uploadDir := env.handler.uploadBaseDir()
	require.NoError(t, os.MkdirAll(uploadDir, 0750))
	oldTime := time.Now().AddDate(0, 0, -40)
	unrevPath := filepath.Join(uploadDir, "snap_old_unrev.jpg")
	revPath := filepath.Join(uploadDir, "snap_old_rev.jpg")
	require.NoError(t, os.WriteFile(unrevPath, validJPEG, 0640))
	require.NoError(t, os.WriteFile(revPath, validJPEG, 0640))
	require.NoError(t, os.Chtimes(unrevPath, oldTime, oldTime))
	require.NoError(t, os.Chtimes(revPath, oldTime, oldTime))
	_, err = env.store.ExecWrite(ctx, `
		INSERT INTO surveillance_ai_alert (tenant_id, source_type, camera_index_code, rule_type, alert_level, snapshot_url, review_status, deleted)
		VALUES (1, 'CLOUD_VLM_PATROL', 'c1', 'VEHICLE_DOCK', 'HIGH', 'https://crm.gzyaowei.cn/admin-api/infra/file/static/snap_old_rev.jpg', 1, 0)`)
	require.NoError(t, err)

	pruneMsg, err := env.handler.RunSnapshotPruneJob(ctx, 1, `{"retainDays":30}`)
	require.NoError(t, err)
	require.Contains(t, pruneMsg, "1 张")
	_, errUnrev := os.Stat(unrevPath)
	require.True(t, os.IsNotExist(errUnrev))
	_, errRev := os.Stat(revPath)
	require.NoError(t, errRev)
}

func makeValidTestJPEG(size int) []byte {
	if size < 16 {
		size = 16
	}
	buf := bytes.Repeat([]byte{0x42}, size)
	buf[0] = 0xFF
	buf[1] = 0xD8
	buf[2] = 0xFF
	buf[3] = 0xE0
	buf[len(buf)-2] = 0xFF
	buf[len(buf)-1] = 0xD9
	return buf
}

type iscVLMPipelineFixture struct {
	env          *survTestEnv
	ctx          context.Context
	webhookToken string
	camCode      string
	ruleID       int64
	vlmCalls     *atomic.Int32
	snapCalls    *atomic.Int32
	picCalls     *atomic.Int32
	lastVLMBody  *atomic.Value
}

func setupISCVLMPipelineFixture(t *testing.T, dailyLimit int) *iscVLMPipelineFixture {
	t.Helper()
	env := setupSurveillanceTestEnv(t)
	ctx := context.Background()
	camCode := "11c6437069c842fe8ab6f3eba89fce5f"
	webhookToken := "isc-opt-token-2026"
	validJPEG := makeValidTestJPEG(8192)

	var vlmCalls, snapCalls, picCalls atomic.Int32
	var lastVLMBody atomic.Value
	lastVLMBody.Store("")

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/pic") {
			picCalls.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPEG)
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			vlmCalls.Add(1)
			body, _ := io.ReadAll(r.Body)
			lastVLMBody.Store(string(body))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"gemini-2.5-flash-lite","choices":[{"message":{"content":"{\"violation\":false,\"confidence\":0.95,\"reason\":\"画面正常无异常\"}"}}],"usage":{"prompt_tokens":900,"completion_tokens":18}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/artemis/api/video/v1/manualCapture":
			snapCalls.Add(1)
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"picUrl":"/pic?snap=1"}}`))
		case "/artemis/api/eventService/v1/eventSubscriptionByEventTypes":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":null}`))
		case "/artemis/api/eventService/v1/eventSubscriptionView":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"detail":[]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mockSrv.Close)

	skEnc, err := hikvision.EncryptSecretHex("sk")
	require.NoError(t, err)
	pid, err := env.store.WriteQueryRowInt64(ctx, `
		INSERT INTO surveillance_provider_config (tenant_id, provider_code, provider_name, factory_code, api_base_url, public_wss_url, app_key, app_secret_enc, is_default, status, deleted)
		VALUES (1, 'isc', 'Test iSC Opt', 'ALL', ?, 'wss://isc.gzyaowei.cn:18443', 'ak', ?, 1, 0, 0) RETURNING id`, mockSrv.URL, skEnc)
	require.NoError(t, err)
	_, err = env.store.ExecWrite(ctx, `
		INSERT INTO surveillance_camera (provider_id, factory_code, region_code, region_name, camera_index_code, camera_name, enabled, tenant_id, deleted)
		VALUES (?, 'XINHE', 'R1', '12-1F(车间)', ?, '12栋卸货平台', 1, 1, 0)`, pid, camCode)
	require.NoError(t, err)

	var primaryID int64
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT id FROM surveillance_vlm_config WHERE role = 'PRIMARY' LIMIT 1`).Scan(&primaryID))
	saveBody := fmt.Sprintf(`{"id":%d,"providerCode":"gemini","providerName":"Gemini Test","role":"PRIMARY","apiBaseUrl":"%s/v1","modelName":"gemini-2.5-flash-lite","apiKey":"secret-opt-key","mediaResolution":"medium","disableThinking":true,"timeoutSec":10,"maxConcurrency":2,"maxSnapshotKb":1536,"dailyCallLimit":%d,"enabled":true}`, primaryID, mockSrv.URL, dailyLimit)
	reqSave := authReq(http.MethodPost, "/admin-api/surveillance/ai/vlm-config/save", bytes.NewBufferString(saveBody), env.token, "1")
	reqSave.Header.Set("Content-Type", "application/json")
	wSave := httptest.NewRecorder()
	env.router.ServeHTTP(wSave, reqSave)
	require.Equal(t, http.StatusOK, wSave.Code)
	require.Contains(t, wSave.Body.String(), `"code":0`)

	subBody := fmt.Sprintf(`{"providerId":%d,"eventDest":"http://192.168.8.111:18080/isc-event","subType":0,"eventTypes":[131585,131588,131591],"webhookToken":"%s"}`, pid, webhookToken)
	reqSub := authReq(http.MethodPost, "/admin-api/surveillance/isc/subscription/sync", bytes.NewBufferString(subBody), env.token, "1")
	reqSub.Header.Set("Content-Type", "application/json")
	wSub := httptest.NewRecorder()
	env.router.ServeHTTP(wSub, reqSub)
	require.Equal(t, http.StatusOK, wSub.Code)
	require.Contains(t, wSub.Body.String(), `"code":0`)

	var ruleID int64
	require.NoError(t, env.store.ReadDB.QueryRow(`SELECT id FROM surveillance_ai_rule WHERE rule_code = 'PILOT_DOCK_SAFETY' LIMIT 1`).Scan(&ruleID))

	return &iscVLMPipelineFixture{
		env:          env,
		ctx:          ctx,
		webhookToken: webhookToken,
		camCode:      camCode,
		ruleID:       ruleID,
		vlmCalls:     &vlmCalls,
		snapCalls:    &snapCalls,
		picCalls:     &picCalls,
		lastVLMBody:  &lastVLMBody,
	}
}

func TestSurveillanceISCPipeline_NegativeCooldownSkipsSecondVLMCall(t *testing.T) {
	fx := setupISCVLMPipelineFixture(t, 100)

	postEvent := func(eventID string) {
		payload := fmt.Sprintf(`{"method":"OnEventNotify","params":{"sendTime":"2026-12-22T10:00:00+08:00","events":[{"eventId":"%s","srcIndex":"%s","srcName":"12栋卸货平台","eventType":131588,"data":{"picUri":"/pic?ev=%s"}}]}}`, eventID, fx.camCode, eventID)
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodPost, "/webhook/surveillance/isc-event?token="+fx.webhookToken, bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		fx.env.router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Body.String(), `"enqueued":1`)
	}

	// First event triggers snapshot + VLM (returns normal -> sets negative cooldown).
	postEvent("ev-neg-1")
	require.Eventually(t, func() bool {
		return fx.env.handler.isInVLMNegativeCooldown(1, fx.ruleID, fx.camCode)
	}, 3*time.Second, 30*time.Millisecond)
	require.Equal(t, int32(1), fx.vlmCalls.Load())
	require.Equal(t, int32(1), fx.picCalls.Load())

	// Second event for same rule+camera within negative cooldown must be skipped without snapshot or VLM call.
	postEvent("ev-neg-2")
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, int32(1), fx.vlmCalls.Load())
	require.Equal(t, int32(1), fx.picCalls.Load())
	require.Equal(t, int32(0), fx.snapCalls.Load())
}

func TestSurveillanceISCPipeline_ExhaustedVLMBudgetSkipsSnapshotCapture(t *testing.T) {
	fx := setupISCVLMPipelineFixture(t, 1)
	// Mark PRIMARY daily budget as exhausted (1/1) in HotCache memory.
	_, ok := fx.env.handler.tryConsumeVLMBudget(1, "PRIMARY", 1)
	require.True(t, ok)

	// Event with no inline snapshot and no picUri -> would call manualCapture if not short-circuited.
	payload := fmt.Sprintf(`{"method":"OnEventNotify","params":{"sendTime":"2026-12-22T10:05:00+08:00","events":[{"eventId":"ev-budget-1","srcIndex":"%s","srcName":"12栋卸货平台","eventType":131588,"data":{}}]}}`, fx.camCode)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, "/webhook/surveillance/isc-event?token="+fx.webhookToken, bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	fx.env.router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"enqueued":1`)

	require.Eventually(t, func() bool {
		_, warned := fx.env.cache.GetMemory("surv:vlm:budget_warn:1")
		return warned
	}, 3*time.Second, 30*time.Millisecond)
	time.Sleep(150 * time.Millisecond)

	require.Equal(t, int32(0), fx.snapCalls.Load())
	require.Equal(t, int32(0), fx.picCalls.Load())
	require.Equal(t, int32(0), fx.vlmCalls.Load())
}

func TestSurveillanceISCPipeline_InlineSnapshotSkipsRTSPCapture(t *testing.T) {
	fx := setupISCVLMPipelineFixture(t, 100)
	inlineJPEG := makeValidTestJPEG(8192)
	inlineB64 := base64.StdEncoding.EncodeToString(inlineJPEG)

	payload := fmt.Sprintf(`{"method":"OnEventNotify","params":{"sendTime":"2026-12-22T10:10:00+08:00","events":[{"eventId":"ev-inline-1","srcIndex":"%s","srcName":"12栋卸货平台","eventType":131588,"data":{"snapshotBase64":"%s","snapshotContentType":"image/jpeg"}}]}}`, fx.camCode, inlineB64)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, "/webhook/surveillance/isc-event?token="+fx.webhookToken, bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	fx.env.router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"enqueued":1`)

	require.Eventually(t, func() bool {
		return fx.vlmCalls.Load() >= 1
	}, 3*time.Second, 30*time.Millisecond)
	time.Sleep(100 * time.Millisecond)

	require.Equal(t, int32(0), fx.snapCalls.Load())
	require.Equal(t, int32(0), fx.picCalls.Load())
	require.Contains(t, fx.lastVLMBody.Load().(string), inlineB64)
}

func TestSurveillancePlaybackSkipSearchAndAIAlertTracking(t *testing.T) {
	env := setupSurveillanceTestEnv(t)
	ctx := context.Background()

	var searchCalls, playbackCalls atomic.Int32
	var lastStreamIdx atomic.Int32
	vgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/recordings/search":
			searchCalls.Add(1)
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"count":1,"items":[{"track_id":"101","start_time":"2026-12-21T01:00:00Z","end_time":"2026-12-21T02:00:00Z"}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/playback":
			playbackCalls.Add(1)
			idx := lastStreamIdx.Add(1)
			sn := fmt.Sprintf("pb_vg1_%d", idx)
			_, _ = fmt.Fprintf(w, `{"code":200,"msg":"success","data":{"channel_id":1,"channel_name":"鳌头大门口","stream_name":"%s","ws":"ws://100.97.60.100:1984/api/ws?src=%s","ws_flv":"ws://100.97.60.100:8080/api/v1/stream/ws-flv?src=%s","mp4":"http://100.97.60.100:1984/api/stream.mp4?src=%s"}}`, sn, sn, sn, sn)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/playback/"):
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"stopped":true}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer vgSrv.Close()

	skEnc, err := hikvision.EncryptSecretHex("vg-secret")
	require.NoError(t, err)
	pid, err := env.store.WriteQueryRowInt64(ctx, `
		INSERT INTO surveillance_provider_config (tenant_id, provider_code, provider_name, factory_code, api_base_url, public_wss_url, app_key, app_secret_enc, extra_config_json, is_default, status, deleted)
		VALUES (1, 'video_gateway', '鳌头VG测试', 'AOTOU', ?, 'https://isc.gzyaowei.cn:18443/at-media', '', ?, '{"preferredPlayerMode":"jessibuca"}', 0, 0, 0) RETURNING id`, vgSrv.URL, skEnc)
	require.NoError(t, err)
	_, err = env.store.ExecWrite(ctx, `
		INSERT INTO surveillance_camera (provider_id, factory_code, region_code, region_name, camera_index_code, camera_name, enabled, tenant_id, deleted)
		VALUES (?, 'AOTOU', 'AOTOU_NVR_1', '鳌头NVR1', 'vg-1', '鳌头大门口', 1, 1, 0)`, pid)
	require.NoError(t, err)

	// 1. POST /stream/playback with skipSegmentSearch: true skips recordings/search and tracks session
	pbBody := fmt.Sprintf(`{"providerId":%d,"cameraIndexCode":"vg-1","beginTime":"2026-12-21 09:00:00","endTime":"2026-12-21 10:00:00","skipSegmentSearch":true}`, pid)
	pbReq := authReq(http.MethodPost, "/admin-api/surveillance/stream/playback", bytes.NewBufferString(pbBody), env.token, "1")
	pbReq.Header.Set("Content-Type", "application/json")
	wPB := httptest.NewRecorder()
	env.router.ServeHTTP(wPB, pbReq)
	require.Equal(t, http.StatusOK, wPB.Code)
	require.Contains(t, wPB.Body.String(), `"streamName":"pb_vg1_1"`)
	require.Equal(t, int32(0), searchCalls.Load())
	require.Equal(t, int32(1), playbackCalls.Load())

	env.handler.pbMu.Lock()
	entry, tracked := env.handler.pbSessions["pb_vg1_1"]
	env.handler.pbMu.Unlock()
	require.True(t, tracked)
	require.Equal(t, pid, entry.ProviderID)
	require.Equal(t, "vg-1", entry.CameraIndexCode)

	// 2. GET /ai/alert/playback tracks the alert playback session (replacing previous stream for same cam)
	alertID, err := env.store.WriteQueryRowInt64(ctx, `
		INSERT INTO surveillance_ai_alert (tenant_id, source_type, factory_code, camera_index_code, camera_name, rule_type, rule_name, alert_level, alert_time, deleted)
		VALUES (1, 'CLOUD_VLM_PATROL', 'AOTOU', 'vg-1', '鳌头大门口', 'SMOKING', '禁烟', 'HIGH', '2026-12-21 09:30:00', 0) RETURNING id`)
	require.NoError(t, err)

	wAlertPB := httptest.NewRecorder()
	env.router.ServeHTTP(wAlertPB, authReq(http.MethodGet, fmt.Sprintf("/admin-api/surveillance/ai/alert/playback?id=%d", alertID), nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wAlertPB.Code)
	require.Contains(t, wAlertPB.Body.String(), `"streamName":"pb_vg1_2"`)

	env.handler.pbMu.Lock()
	alertEntry, alertTracked := env.handler.pbSessions["pb_vg1_2"]
	_, oldStillTracked := env.handler.pbSessions["pb_vg1_1"]
	env.handler.pbMu.Unlock()
	require.True(t, alertTracked, "expected GetAIAlertPlayback to track pb_vg1_2")
	require.False(t, oldStillTracked, "expected previous stream pb_vg1_1 for same camera to be evicted")
	require.Equal(t, int64(1), alertEntry.TenantID)
	require.Equal(t, pid, alertEntry.ProviderID)
	require.Equal(t, "vg-1", alertEntry.CameraIndexCode)
	require.Equal(t, "pb_vg1_2", alertEntry.StreamName)
}
