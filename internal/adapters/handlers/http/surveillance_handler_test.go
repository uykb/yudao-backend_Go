package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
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
