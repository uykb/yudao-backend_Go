package http

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/feishu"
	"yw-attendance-engine/internal/adapters/hikvision"
	survAdapter "yw-attendance-engine/internal/adapters/surveillance"
	domain "yw-attendance-engine/internal/domain/surveillance"
)

const (
	survWebhookMaxBodyBytes = 64 << 10 // 64 KiB
	survISCEventMaxBody     = 128 << 10
	survAlertQueueCap       = 256
	survISCEventQueueCap    = 64
	survOnlineCacheTTL      = 10 * time.Minute
	survEdgeHeartbeatTTL    = 120 * time.Second
	survReplayNonceTTL      = 300 * time.Second
)

type aiAlertDispatchTask struct {
	TenantID   int64
	Alert      domain.AIAlert
	WebhookURL string
}

type cachedOnlineState struct {
	Status    int    `json:"status"`
	CheckedAt string `json:"checkedAt"`
}

type cachedEdgeHeartbeat struct {
	NodeID          string         `json:"nodeId"`
	LastHeartbeatAt string         `json:"lastHeartbeatAt"`
	Telemetry       map[string]any `json:"telemetry"`
}

type playbackSessionEntry struct {
	TenantID        int64
	ProviderID      int64
	CameraIndexCode string
	StreamName      string
	LastAccess      time.Time
}

// SurveillanceHandler manages video surveillance wall, provider/NVR/camera config,
// AI safety rules & alert closed-loop, and edge GPU webhooks.
type SurveillanceHandler struct {
	store      *db.Store
	cache      *db.HotCache
	wsHandler  *WebSocketHandler
	aiAlertCh  chan aiAlertDispatchTask
	iscEventCh chan iscEventTask
	vlmMu      sync.Mutex
	pbMu       sync.Mutex
	pbSessions map[string]playbackSessionEntry
	startOnce  sync.Once
}

func NewSurveillanceHandler(store *db.Store, cache *db.HotCache, wsHandler *WebSocketHandler) *SurveillanceHandler {
	return &SurveillanceHandler{
		store:      store,
		cache:      cache,
		wsHandler:  wsHandler,
		aiAlertCh:  make(chan aiAlertDispatchTask, survAlertQueueCap),
		iscEventCh: make(chan iscEventTask, survISCEventQueueCap),
		pbSessions: make(map[string]playbackSessionEntry),
	}
}

// Start runs the isolated async AI alert consumer (WS broadcast + Feishu red card),
// the bounded iSC event verification workers (cap=2), playback TTL reaper, and startup auto-sync.
func (h *SurveillanceHandler) Start(ctx context.Context) {
	h.startOnce.Do(func() {
		go h.bootstrapSyncEmptyRealProviders(ctx)
		go h.runPlaybackSessionReaper(ctx)
		for i := 0; i < 2; i++ {
			go h.runISCEventWorker(ctx)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case task := <-h.aiAlertCh:
				h.dispatchAIAlertTask(ctx, task)
			}
		}
	})
}

func (h *SurveillanceHandler) trackPlaybackSession(ctx context.Context, tenantID, providerID int64, camCode, streamName string) {
	sn := strings.TrimSpace(streamName)
	if sn == "" {
		return
	}
	var stale []playbackSessionEntry
	h.pbMu.Lock()
	if h.pbSessions == nil {
		h.pbSessions = make(map[string]playbackSessionEntry)
	}
	for k, e := range h.pbSessions {
		if k != sn && e.TenantID == tenantID && e.ProviderID == providerID && e.CameraIndexCode == camCode {
			stale = append(stale, e)
			delete(h.pbSessions, k)
		}
	}
	h.pbSessions[sn] = playbackSessionEntry{
		TenantID:        tenantID,
		ProviderID:      providerID,
		CameraIndexCode: camCode,
		StreamName:      sn,
		LastAccess:      time.Now(),
	}
	h.pbMu.Unlock()

	for _, e := range stale {
		go h.stopPlaybackSessionRemote(context.WithoutCancel(ctx), e)
	}
}

func (h *SurveillanceHandler) untrackPlaybackSession(streamName string) (playbackSessionEntry, bool) {
	sn := strings.TrimSpace(streamName)
	h.pbMu.Lock()
	defer h.pbMu.Unlock()
	e, ok := h.pbSessions[sn]
	if ok {
		delete(h.pbSessions, sn)
	}
	return e, ok
}

func (h *SurveillanceHandler) stopPlaybackSessionRemote(ctx context.Context, e playbackSessionEntry) {
	if h.store == nil || e.StreamName == "" {
		return
	}
	stopCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_, provider, err := h.buildProviderByID(stopCtx, e.TenantID, e.ProviderID)
	if err != nil {
		return
	}
	if ctrl, ok := provider.(domain.SurveillancePlaybackControlProvider); ok {
		if err := ctrl.StopPlayback(stopCtx, e.StreamName); err != nil {
			log.Printf("[WARN] stop playback stream failed (providerId=%d stream=%s): %v", e.ProviderID, e.StreamName, err)
		}
	}
}

func (h *SurveillanceHandler) runPlaybackSessionReaper(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cutoff := time.Now().Add(-30 * time.Minute)
			var expired []playbackSessionEntry
			h.pbMu.Lock()
			for k, e := range h.pbSessions {
				if e.LastAccess.Before(cutoff) {
					expired = append(expired, e)
					delete(h.pbSessions, k)
				}
			}
			h.pbMu.Unlock()
			for _, e := range expired {
				h.stopPlaybackSessionRemote(ctx, e)
			}
		}
	}
}

func (h *SurveillanceHandler) bootstrapSyncEmptyRealProviders(ctx context.Context) {
	if h.store == nil || h.store.ReadDB == nil {
		return
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT p.tenant_id, p.id, p.provider_code
		FROM surveillance_provider_config p
		WHERE p.deleted = 0 AND p.status = 0 AND LOWER(p.provider_code) != 'mock'
		  AND NOT EXISTS (
		      SELECT 1 FROM surveillance_camera c
		      WHERE c.tenant_id = p.tenant_id AND c.provider_id = p.id AND c.deleted = 0
		  )`)
	if err != nil {
		log.Printf("[WARN] Surveillance startup auto-sync query failed: %v", err)
		return
	}
	type target struct {
		tenantID   int64
		providerID int64
		code       string
	}
	var targets []target
	for rows.Next() {
		var t target
		if rows.Scan(&t.tenantID, &t.providerID, &t.code) == nil {
			targets = append(targets, t)
		}
	}
	_ = rows.Close()

	for _, t := range targets {
		syncCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		res, _, syncErr := h.syncProviderResources(syncCtx, t.tenantID, t.providerID, "system-bootstrap")
		cancel()
		if syncErr != nil {
			log.Printf("[WARN] Surveillance startup auto-sync failed (tenant=%d providerId=%d code=%s): %v", t.tenantID, t.providerID, t.code, syncErr)
			continue
		}
		log.Printf("[INFO] Surveillance startup auto-sync succeeded (tenant=%d providerId=%d code=%s): regions=%d nvrs=%d cameras=%d online=%d offline=%d",
			t.tenantID, t.providerID, t.code, res.RegionsSynced, res.NVRsSynced, res.SyncedCount, res.OnlineCount, res.OfflineCount)
	}
}

func (h *SurveillanceHandler) dispatchAIAlertTask(parentCtx context.Context, task aiAlertDispatchTask) {
	if h.wsHandler != nil {
		h.wsHandler.Broadcast("SURVEILLANCE_AI_ALERT", task.Alert)
	}
	webhookURL := strings.TrimSpace(task.WebhookURL)
	if webhookURL == "" {
		return
	}
	if err := hikvision.ValidateExternalURL(webhookURL, true); err != nil {
		log.Printf("[WARN] Surveillance AI alert Feishu webhook skipped (invalid url): %v", err)
		return
	}

	sendCtx, cancel := context.WithTimeout(parentCtx, 8*time.Second)
	defer cancel()

	factoryLabel := "新和厂区"
	if strings.EqualFold(task.Alert.FactoryCode, "AOTOU") {
		factoryLabel = "鳌头厂区"
	}
	title := fmt.Sprintf("🚨 AI安全告警 · %s · %s", factoryLabel, firstNonEmptyStr(task.Alert.RuleName, task.Alert.RuleType))
	var md strings.Builder
	md.WriteString(fmt.Sprintf("**告警点位：** %s (`%s`)\n", firstNonEmptyStr(task.Alert.CameraName, task.Alert.CameraIndexCode), task.Alert.CameraIndexCode))
	md.WriteString(fmt.Sprintf("**告警类型：** %s（等级：%s）\n", firstNonEmptyStr(task.Alert.RuleName, task.Alert.RuleType), firstNonEmptyStr(task.Alert.AlertLevel, "HIGH")))
	md.WriteString(fmt.Sprintf("**发生时间：** %s\n", task.Alert.AlertTime))
	if task.Alert.YOLOConfidence > 0 || task.Alert.VLMConfidence > 0 {
		md.WriteString(fmt.Sprintf("**置信度：** YOLO %.0f%% / VLM %.0f%%\n", task.Alert.YOLOConfidence*100, task.Alert.VLMConfidence*100))
	}
	if strings.TrimSpace(task.Alert.VLMReason) != "" {
		md.WriteString(fmt.Sprintf("**AI 复核描述：** %s\n", task.Alert.VLMReason))
	}
	if strings.TrimSpace(task.Alert.SnapshotURL) != "" {
		md.WriteString(fmt.Sprintf("**抓拍证据：** %s\n", task.Alert.SnapshotURL))
	}

	if err := feishu.SendGroupWebhookCardWithColor(sendCtx, webhookURL, title, "red", md.String()); err != nil {
		log.Printf("[WARN] Surveillance AI alert Feishu push failed (alertId=%d): %v", task.Alert.ID, err)
		return
	}
	if h.store != nil && task.Alert.ID > 0 {
		_, _ = h.store.ExecWrite(sendCtx, `
			UPDATE surveillance_ai_alert SET feishu_notified = 1, update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ?`, task.Alert.ID, task.TenantID)
	}
}

func (h *SurveillanceHandler) RegisterRoutes(r *gin.Engine) {
	surv := r.Group("/admin-api/surveillance")
	{
		surv.GET("/overview", h.GetOverview)

		surv.GET("/provider/list", h.ListProviders)
		surv.POST("/provider/save", h.SaveProvider)
		surv.DELETE("/provider/delete", h.DeleteProvider)
		surv.POST("/provider/test", h.TestProvider)

		surv.GET("/nvr/list", h.ListNVRs)
		surv.POST("/nvr/save", h.SaveNVR)
		surv.DELETE("/nvr/delete", h.DeleteNVR)

		surv.GET("/camera/page", h.PageCameras)
		surv.GET("/camera/tree", h.GetCameraTree)
		surv.POST("/camera/save", h.SaveCamera)
		surv.DELETE("/camera/delete", h.DeleteCamera)
		surv.POST("/camera/sync", h.SyncCameras)
		surv.POST("/camera/refresh-online", h.RefreshCameraOnline)

		surv.POST("/stream/preview", h.GetPreviewStream)
		surv.POST("/stream/playback", h.GetPlaybackStream)
		surv.POST("/stream/playback/stop", h.StopPlaybackStream)
		surv.POST("/ptz/control", h.ControlPTZ)
		surv.POST("/camera/snapshot", h.CaptureSnapshot)

		surv.GET("/ai/rule/list", h.ListAIRules)
		surv.POST("/ai/rule/save", h.SaveAIRule)
		surv.DELETE("/ai/rule/delete", h.DeleteAIRule)
		surv.PUT("/ai/rule/toggle", h.ToggleAIRule)
		surv.POST("/ai/rule/test-run", h.TestRunAIRule)

		surv.GET("/ai/vlm-config/list", h.ListVLMConfigs)
		surv.POST("/ai/vlm-config/save", h.SaveVLMConfig)
		surv.POST("/ai/vlm-config/test", h.TestVLMConfig)

		surv.GET("/isc/subscription/status", h.GetISCSubscriptionStatus)
		surv.POST("/isc/subscription/sync", h.SyncISCSubscription)
		surv.POST("/isc/subscription/unsubscribe", h.UnsubscribeISCEvents)
		surv.POST("/provider/snapshot-self-test", h.SnapshotSelfTest)

		surv.GET("/ai/alert/page", h.PageAIAlerts)
		surv.GET("/ai/alert/stats", h.GetAIAlertStats)
		surv.PUT("/ai/alert/review", h.ReviewAIAlert)
		surv.GET("/ai/alert/playback", h.GetAIAlertPlayback)
		surv.GET("/ai/alert/export-samples", h.ExportAIAlertSamples)
		surv.POST("/ai/alert/simulate", h.SimulateAIAlert)

		surv.GET("/edge-node/list", h.ListEdgeNodes)
		surv.POST("/edge-node/save", h.SaveEdgeNode)
		surv.DELETE("/edge-node/delete", h.DeleteEdgeNode)
		surv.GET("/edge-node/deploy-config", h.GetEdgeNodeDeployConfig)
	}

	wh := r.Group("/webhook/surveillance")
	{
		wh.POST("/ai-alert", h.WebhookAIAlert)
		wh.POST("/edge-heartbeat", h.WebhookEdgeHeartbeat)
		wh.POST("/isc-event", h.WebhookISCEvent)
	}
}

// RunOnlineRefreshJob is registered on infra_job as "surveillanceOnlineRefreshJob".
func (h *SurveillanceHandler) RunOnlineRefreshJob(ctx context.Context, tenantID int64, param string) (string, error) {
	if tenantID <= 0 {
		tenantID = 1
	}
	var p struct {
		ProviderID int64 `json:"providerId"`
	}
	_ = json.Unmarshal([]byte(strings.TrimSpace(param)), &p)
	checked, online, offline, err := h.refreshCameraOnlineForTenant(ctx, tenantID, p.ProviderID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("刷新监控通道 %d 路（在线 %d，离线 %d）", checked, online, offline), nil
}

// --- Overview ---

func (h *SurveillanceHandler) GetOverview(c *gin.Context) {
	tenantID := getTenantID(c)
	ctx := c.Request.Context()
	var stats domain.OverviewStats
	stats.DefaultProviderCode = "mock"
	stats.GPUModelHint = "RTX 4060 Ti 16GB"

	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM surveillance_provider_config
		WHERE tenant_id = ? AND deleted = 0 AND status = 0`, tenantID).Scan(&stats.ProviderCount)

	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT provider_code FROM surveillance_provider_config
		WHERE tenant_id = ? AND deleted = 0 AND status = 0
		ORDER BY is_default DESC, id ASC LIMIT 1`, tenantID).Scan(&stats.DefaultProviderCode)

	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT COUNT(1), COALESCE(SUM(channel_capacity), 0)
		FROM surveillance_nvr WHERE tenant_id = ? AND deleted = 0`, tenantID).Scan(&stats.NVRTotal, &stats.NVRCapacityTotal)

	camRows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT camera_index_code FROM surveillance_camera
		WHERE tenant_id = ? AND deleted = 0`, tenantID)
	if err == nil {
		for camRows.Next() {
			var code string
			if camRows.Scan(&code) == nil {
				stats.CameraTotal++
				online, _ := h.readCameraOnlineFromCache(code)
				if online == 1 {
					stats.OnlineCameraCount++
				}
			}
		}
		_ = camRows.Close()
	}
	if stats.CameraTotal > 0 {
		stats.OnlineRate = math.Round(float64(stats.OnlineCameraCount)*10000/float64(stats.CameraTotal)) / 100
	}

	today := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02")
	var confirmedCount int
	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN substr(alert_time, 1, 10) = ? THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN review_status = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN review_status = 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN review_status = 2 THEN 1 ELSE 0 END), 0)
		FROM surveillance_ai_alert
		WHERE tenant_id = ? AND deleted = 0`, today, tenantID).Scan(
		&stats.TodayAlertCount, &stats.PendingReviewCount, &confirmedCount, &stats.FalsePositiveCount,
	)
	reviewedTotal := confirmedCount + stats.FalsePositiveCount
	if reviewedTotal > 0 {
		stats.FalsePositiveRate = math.Round(float64(stats.FalsePositiveCount)*10000/float64(reviewedTotal)) / 100
	}

	nodeRows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT node_id, gpu_model FROM surveillance_edge_node
		WHERE tenant_id = ? AND deleted = 0 ORDER BY id ASC`, tenantID)
	if err == nil {
		for nodeRows.Next() {
			var nodeID, gpuModel string
			if nodeRows.Scan(&nodeID, &gpuModel) == nil {
				stats.GPUNodeTotal++
				if strings.TrimSpace(gpuModel) != "" && stats.GPUNodeTotal == 1 {
					stats.GPUModelHint = gpuModel
				}
				if online, _, _ := h.readEdgeHeartbeatFromCache(nodeID); online {
					stats.GPUOnlineCount++
				}
			}
		}
		_ = nodeRows.Close()
	}
	stats.GPUReady = stats.GPUOnlineCount > 0
	h.hydrateHybridOverviewStats(ctx, tenantID, &stats)

	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": stats})
}

// --- Provider ---

func (h *SurveillanceHandler) ListProviders(c *gin.Context) {
	tenantID := getTenantID(c)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, provider_code, provider_name, factory_code, api_base_url, public_wss_url,
			app_key, app_secret_enc, webhook_secret_enc, extra_config_json, is_default, status, remark, create_time, update_time
		FROM surveillance_provider_config
		WHERE tenant_id = ? AND deleted = 0
		ORDER BY is_default DESC, id ASC`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]domain.ProviderConfig, 0)
	for rows.Next() {
		item, scanErr := scanProviderRow(rows)
		if scanErr == nil {
			list = append(list, item)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SurveillanceHandler) SaveProvider(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID              int64  `json:"id"`
		ProviderCode    string `json:"providerCode"`
		ProviderName    string `json:"providerName"`
		FactoryCode     string `json:"factoryCode"`
		APIBaseURL      string `json:"apiBaseUrl"`
		PublicWSSURL    string `json:"publicWssUrl"`
		AppKey          string `json:"appKey"`
		AppSecret       string `json:"appSecret"`
		WebhookSecret   string `json:"webhookSecret"`
		ExtraConfigJSON string `json:"extraConfigJson"`
		IsDefault       bool   `json:"isDefault"`
		Status          int    `json:"status"`
		Remark          string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}

	code := strings.ToLower(strings.TrimSpace(req.ProviderCode))
	if code == "" {
		code = "mock"
	}
	if code != "mock" && code != "isc" && code != "mediamtx" && code != "video_gateway" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "不支持的平台类型: " + code, "data": nil})
		return
	}
	name := strings.TrimSpace(req.ProviderName)
	if name == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "平台名称不能为空", "data": nil})
		return
	}
	factoryCode := normalizeSurvFactoryCode(req.FactoryCode, "ALL")

	apiBase := strings.TrimRight(strings.TrimSpace(req.APIBaseURL), "/")
	if apiBase != "" {
		if err := validateHTTPURL(apiBase); err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "apiBaseUrl 格式非法: " + err.Error(), "data": nil})
			return
		}
	}
	pubWSS := strings.TrimRight(strings.TrimSpace(req.PublicWSSURL), "/")
	if pubWSS != "" {
		if err := validateStreamBaseURL(pubWSS); err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "publicWssUrl 格式非法: " + err.Error(), "data": nil})
			return
		}
	}
	extraJSON := strings.TrimSpace(req.ExtraConfigJSON)
	if extraJSON == "" {
		extraJSON = "{}"
	} else if !json.Valid([]byte(extraJSON)) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "extraConfigJson 必须是合法 JSON", "data": nil})
		return
	}

	var existingAppEnc, existingWebhookEnc string
	if req.ID > 0 {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COALESCE(app_secret_enc,''), COALESCE(webhook_secret_enc,'')
			FROM surveillance_provider_config
			WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.ID, tenantID).Scan(&existingAppEnc, &existingWebhookEnc)
	}

	appSecretEnc, err := resolveEncryptedSecret(req.AppSecret, existingAppEnc, req.ID > 0)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	webhookSecretEnc, err := resolveEncryptedSecret(req.WebhookSecret, existingWebhookEnc, req.ID > 0)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	isDefInt := boolToInt(req.IsDefault)
	operator := getOperatorName(c)
	var savedID int64

	err = h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		if isDefInt == 1 {
			if _, txErr := tx.ExecContext(c.Request.Context(), `
				UPDATE surveillance_provider_config SET is_default = 0, update_time = datetime('now', '+8 hours')
				WHERE tenant_id = ? AND deleted = 0`, tenantID); txErr != nil {
				return txErr
			}
		}
		if req.ID > 0 {
			res, txErr := tx.ExecContext(c.Request.Context(), `
				UPDATE surveillance_provider_config
				SET provider_code = ?, provider_name = ?, factory_code = ?, api_base_url = ?, public_wss_url = ?,
					app_key = ?, app_secret_enc = ?, webhook_secret_enc = ?, extra_config_json = ?,
					is_default = ?, status = ?, remark = ?, updater = ?, update_time = datetime('now', '+8 hours')
				WHERE id = ? AND tenant_id = ? AND deleted = 0`,
				code, name, factoryCode, apiBase, pubWSS,
				strings.TrimSpace(req.AppKey), appSecretEnc, webhookSecretEnc, extraJSON,
				isDefInt, req.Status, strings.TrimSpace(req.Remark), operator,
				req.ID, tenantID)
			if txErr != nil {
				return txErr
			}
			if aff, _ := res.RowsAffected(); aff == 0 {
				return sql.ErrNoRows
			}
			savedID = req.ID
			return nil
		}
		res, txErr := tx.ExecContext(c.Request.Context(), `
			INSERT INTO surveillance_provider_config (
				provider_code, provider_name, factory_code, api_base_url, public_wss_url,
				app_key, app_secret_enc, webhook_secret_enc, extra_config_json,
				is_default, status, remark, tenant_id, creator, updater, deleted
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
			code, name, factoryCode, apiBase, pubWSS,
			strings.TrimSpace(req.AppKey), appSecretEnc, webhookSecretEnc, extraJSON,
			isDefInt, req.Status, strings.TrimSpace(req.Remark), tenantID, operator, operator)
		if txErr != nil {
			return txErr
		}
		savedID, txErr = res.LastInsertId()
		return txErr
	})
	if err != nil {
		statusCode := 500
		if errors.Is(err, sql.ErrNoRows) {
			statusCode = 404
		}
		c.JSON(http.StatusOK, gin.H{"code": statusCode, "msg": err.Error(), "data": nil})
		return
	}

	item, err := h.getProviderConfigByID(c.Request.Context(), tenantID, savedID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": item})
}

func (h *SurveillanceHandler) DeleteProvider(c *gin.Context) {
	tenantID := getTenantID(c)
	id, ok := parseIDParam(c)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少有效的 id", "data": false})
		return
	}
	var isDefault int
	if err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT is_default FROM surveillance_provider_config
		WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID).Scan(&isDefault); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "平台配置不存在", "data": false})
		return
	}
	if isDefault == 1 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "默认平台配置不可直接删除，请先将其他平台设为默认", "data": false})
		return
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE surveillance_provider_config SET deleted = 1, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SurveillanceHandler) TestProvider(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID              int64  `json:"id"`
		ProviderCode    string `json:"providerCode"`
		FactoryCode     string `json:"factoryCode"`
		APIBaseURL      string `json:"apiBaseUrl"`
		PublicWSSURL    string `json:"publicWssUrl"`
		AppKey          string `json:"appKey"`
		AppSecret       string `json:"appSecret"`
		ExtraConfigJSON string `json:"extraConfigJson"`
	}
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}

	var cfg domain.ProviderConfig
	var plainSecret string
	if req.ID > 0 {
		loaded, err := h.getProviderConfigByID(c.Request.Context(), tenantID, req.ID)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "平台配置不存在", "data": nil})
			return
		}
		cfg = loaded
		plainSecret = hikvision.DecryptSecretHex(loaded.AppSecretEnc)
	}
	if strings.TrimSpace(req.ProviderCode) != "" {
		cfg.ProviderCode = strings.TrimSpace(req.ProviderCode)
	}
	if strings.TrimSpace(req.FactoryCode) != "" {
		cfg.FactoryCode = strings.TrimSpace(req.FactoryCode)
	}
	if strings.TrimSpace(req.APIBaseURL) != "" {
		cfg.APIBaseURL = strings.TrimSpace(req.APIBaseURL)
	}
	if strings.TrimSpace(req.PublicWSSURL) != "" {
		cfg.PublicWSSURL = strings.TrimSpace(req.PublicWSSURL)
	}
	if strings.TrimSpace(req.AppKey) != "" {
		cfg.AppKey = strings.TrimSpace(req.AppKey)
	}
	if strings.TrimSpace(req.ExtraConfigJSON) != "" {
		cfg.ExtraConfigJSON = strings.TrimSpace(req.ExtraConfigJSON)
	}
	if sec := strings.TrimSpace(req.AppSecret); sec != "" && !strings.Contains(sec, "****") {
		plainSecret = sec
	}

	provider, err := survAdapter.NewProvider(cfg, plainSecret)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	testCtx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	if err := provider.TestConnection(testCtx); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "连通性测试失败: " + err.Error(), "data": gin.H{"ok": false, "providerCode": provider.Code()}})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{"ok": true, "providerCode": provider.Code(), "message": "连接测试通过"},
	})
}

// --- NVR ---

func (h *SurveillanceHandler) ListNVRs(c *gin.Context) {
	tenantID := getTenantID(c)
	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []any{tenantID}
	if fc := strings.TrimSpace(c.Query("factoryCode")); fc != "" && !strings.EqualFold(fc, "ALL") {
		where += " AND factory_code = ?"
		args = append(args, strings.ToUpper(fc))
	}
	if pidStr := strings.TrimSpace(c.Query("providerId")); pidStr != "" {
		if pid, err := strconv.ParseInt(pidStr, 10, 64); err == nil && pid > 0 {
			where += " AND provider_id = ?"
			args = append(args, pid)
		}
	}

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), fmt.Sprintf(`
		SELECT id, provider_id, nvr_code, nvr_name, factory_code, device_model, ip_address,
			port, access_protocol, channel_capacity, active_channels, status, remark, create_time, update_time
		FROM surveillance_nvr %s
		ORDER BY factory_code DESC, nvr_code ASC`, where), args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]domain.NVRDevice, 0)
	for rows.Next() {
		var item domain.NVRDevice
		if err := rows.Scan(
			&item.ID, &item.ProviderID, &item.NVRCode, &item.NVRName, &item.FactoryCode,
			&item.DeviceModel, &item.IPAddress, &item.Port, &item.AccessProtocol,
			&item.ChannelCapacity, &item.ActiveChannels, &item.Status, &item.Remark,
			&item.CreateTime, &item.UpdateTime,
		); err == nil {
			item.OnlineStatus, item.OnlineCheckedAt = h.readNVROnlineFromCache(item.NVRCode)
			list = append(list, item)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SurveillanceHandler) SaveNVR(c *gin.Context) {
	tenantID := getTenantID(c)
	var req domain.NVRDevice
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}
	req.NVRCode = strings.TrimSpace(req.NVRCode)
	req.NVRName = strings.TrimSpace(req.NVRName)
	if req.NVRCode == "" || req.NVRName == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "NVR 编码与名称不能为空", "data": nil})
		return
	}
	if req.ProviderID <= 0 {
		req.ProviderID = 1
	}
	req.FactoryCode = normalizeSurvFactoryCode(req.FactoryCode, "XINHE")
	if strings.TrimSpace(req.DeviceModel) == "" {
		req.DeviceModel = "iDS-8664NX-i9/X"
	}
	if req.Port <= 0 {
		req.Port = 8000
	}
	if strings.TrimSpace(req.AccessProtocol) == "" {
		req.AccessProtocol = "sdk8000"
	}
	if req.ChannelCapacity <= 0 {
		req.ChannelCapacity = 64
	}
	operator := getOperatorName(c)

	if req.ID > 0 {
		res, err := h.store.ExecWrite(c.Request.Context(), `
			UPDATE surveillance_nvr
			SET provider_id = ?, nvr_code = ?, nvr_name = ?, factory_code = ?, device_model = ?,
				ip_address = ?, port = ?, access_protocol = ?, channel_capacity = ?, active_channels = ?,
				status = ?, remark = ?, updater = ?, update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ? AND deleted = 0`,
			req.ProviderID, req.NVRCode, req.NVRName, req.FactoryCode, strings.TrimSpace(req.DeviceModel),
			strings.TrimSpace(req.IPAddress), req.Port, strings.TrimSpace(req.AccessProtocol), req.ChannelCapacity,
			req.ActiveChannels, req.Status, strings.TrimSpace(req.Remark), operator, req.ID, tenantID)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
			return
		}
		if aff, _ := res.RowsAffected(); aff == 0 {
			c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "NVR 设备不存在", "data": nil})
			return
		}
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": req})
		return
	}

	res, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO surveillance_nvr (
			provider_id, nvr_code, nvr_name, factory_code, device_model, ip_address, port,
			access_protocol, channel_capacity, active_channels, status, remark, tenant_id, creator, updater, deleted
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		req.ProviderID, req.NVRCode, req.NVRName, req.FactoryCode, strings.TrimSpace(req.DeviceModel),
		strings.TrimSpace(req.IPAddress), req.Port, strings.TrimSpace(req.AccessProtocol), req.ChannelCapacity,
		req.ActiveChannels, req.Status, strings.TrimSpace(req.Remark), tenantID, operator, operator)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	req.ID, _ = res.LastInsertId()
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": req})
}

func (h *SurveillanceHandler) DeleteNVR(c *gin.Context) {
	tenantID := getTenantID(c)
	id, ok := parseIDParam(c)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少有效的 id", "data": false})
		return
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE surveillance_nvr SET deleted = 1, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// --- Camera ---

func (h *SurveillanceHandler) PageCameras(c *gin.Context) {
	tenantID := getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "20"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 20
	}

	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []any{tenantID}
	if fc := strings.TrimSpace(c.Query("factoryCode")); fc != "" && !strings.EqualFold(fc, "ALL") {
		where += " AND factory_code = ?"
		args = append(args, strings.ToUpper(fc))
	}
	if pidStr := strings.TrimSpace(c.Query("providerId")); pidStr != "" {
		if pid, err := strconv.ParseInt(pidStr, 10, 64); err == nil && pid > 0 {
			where += " AND provider_id = ?"
			args = append(args, pid)
		}
	}
	if name := strings.TrimSpace(c.Query("cameraName")); name != "" {
		where += " AND (camera_name LIKE ? OR camera_index_code LIKE ?)"
		args = append(args, "%"+name+"%", "%"+name+"%")
	}
	if enabledStr := strings.TrimSpace(c.Query("enabled")); enabledStr != "" {
		if enabledStr == "true" || enabledStr == "1" {
			where += " AND enabled = 1"
		} else if enabledStr == "false" || enabledStr == "0" {
			where += " AND enabled = 0"
		}
	}

	var total int64
	if err := h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(1) FROM surveillance_camera "+where, args...).Scan(&total); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	queryArgs := append(append([]any{}, args...), pageSize, (pageNo-1)*pageSize)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), fmt.Sprintf(`
		SELECT id, provider_id, nvr_id, nvr_code, factory_code, region_code, region_name,
			camera_index_code, camera_name, channel_no, capability, ptz_supported,
			stream_url_override, install_location, enabled, sort, remark, create_time, update_time
		FROM surveillance_camera %s
		ORDER BY sort ASC, id ASC
		LIMIT ? OFFSET ?`, where), queryArgs...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]domain.Camera, 0)
	for rows.Next() {
		cam, scanErr := scanCameraRow(rows)
		if scanErr == nil {
			cam.OnlineStatus, cam.OnlineCheckedAt = h.readCameraOnlineFromCache(cam.CameraIndexCode)
			list = append(list, cam)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *SurveillanceHandler) GetCameraTree(c *gin.Context) {
	tenantID := getTenantID(c)
	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []any{tenantID}
	if fc := strings.TrimSpace(c.Query("factoryCode")); fc != "" && !strings.EqualFold(fc, "ALL") {
		where += " AND factory_code = ?"
		args = append(args, strings.ToUpper(fc))
	}
	if pidStr := strings.TrimSpace(c.Query("providerId")); pidStr != "" {
		if pid, err := strconv.ParseInt(pidStr, 10, 64); err == nil && pid > 0 {
			where += " AND provider_id = ?"
			args = append(args, pid)
		}
	}
	if enabledStr := strings.TrimSpace(c.Query("enabled")); enabledStr != "" {
		if enabledStr == "true" || enabledStr == "1" {
			where += " AND enabled = 1"
		} else if enabledStr == "false" || enabledStr == "0" {
			where += " AND enabled = 0"
		}
	}

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), fmt.Sprintf(`
		SELECT id, provider_id, nvr_id, nvr_code, factory_code, region_code, region_name,
			camera_index_code, camera_name, channel_no, capability, ptz_supported,
			stream_url_override, install_location, enabled, sort, remark, create_time, update_time
		FROM surveillance_camera %s
		ORDER BY factory_code DESC, sort ASC, id ASC`, where), args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	// Load hierarchical regions from surveillance_region (read-only).
	type dbRegion struct {
		ProviderID int64
		RegionCode string
		RegionName string
		ParentCode string
		RegionPath string
		Factory    string
		Sort       int
	}
	regionByProvider := make(map[string]dbRegion)
	regionByCode := make(map[string]dbRegion)
	regWhere := "WHERE tenant_id = ? AND deleted = 0"
	regArgs := []any{tenantID}
	if pidStr := strings.TrimSpace(c.Query("providerId")); pidStr != "" {
		if pid, err := strconv.ParseInt(pidStr, 10, 64); err == nil && pid > 0 {
			regWhere += " AND provider_id = ?"
			regArgs = append(regArgs, pid)
		}
	}
	if regRows, rErr := h.store.ReadDB.QueryContext(c.Request.Context(), fmt.Sprintf(`
		SELECT provider_id, region_code, region_name, parent_code, region_path, factory_code, sort
		FROM surveillance_region %s
		ORDER BY sort ASC, id ASC`, regWhere), regArgs...); rErr == nil {
		for regRows.Next() {
			var r dbRegion
			if regRows.Scan(&r.ProviderID, &r.RegionCode, &r.RegionName, &r.ParentCode, &r.RegionPath, &r.Factory, &r.Sort) == nil {
				r.RegionCode = strings.TrimSpace(r.RegionCode)
				r.RegionName = strings.TrimSpace(r.RegionName)
				r.ParentCode = strings.TrimSpace(r.ParentCode)
				if r.RegionCode == "" {
					continue
				}
				regionByProvider[fmt.Sprintf("%d::%s", r.ProviderID, r.RegionCode)] = r
				if _, exists := regionByCode[r.RegionCode]; !exists {
					regionByCode[r.RegionCode] = r
				}
			}
		}
		_ = regRows.Close()
	}

	lookupRegion := func(providerID int64, code string) (dbRegion, bool) {
		c := strings.TrimSpace(code)
		if c == "" {
			return dbRegion{}, false
		}
		if r, ok := regionByProvider[fmt.Sprintf("%d::%s", providerID, c)]; ok {
			return r, true
		}
		r, ok := regionByCode[c]
		return r, ok
	}

	factoryMap := make(map[string]*domain.CameraTreeNode)
	regionNodeMap := make(map[string]*domain.CameraTreeNode)
	factoryOrder := make([]string, 0)

	ensureFactoryNode := func(fc string) *domain.CameraTreeNode {
		if fNode, ok := factoryMap[fc]; ok {
			return fNode
		}
		fLabel := "新和厂区"
		if fc == "AOTOU" {
			fLabel = "鳌头厂区"
		}
		fNode := &domain.CameraTreeNode{
			Key:         "factory:" + fc,
			Label:       fLabel,
			NodeType:    "factory",
			FactoryCode: fc,
		}
		factoryMap[fc] = fNode
		factoryOrder = append(factoryOrder, fc)
		return fNode
	}

	for rows.Next() {
		cam, scanErr := scanCameraRow(rows)
		if scanErr != nil {
			continue
		}
		cam.OnlineStatus, cam.OnlineCheckedAt = h.readCameraOnlineFromCache(cam.CameraIndexCode)

		fc := normalizeSurvFactoryCode(cam.FactoryCode, "XINHE")
		fNode := ensureFactoryNode(fc)

		var targetRegionNode *domain.CameraTreeNode
		regName := strings.TrimSpace(cam.RegionName)

		if startReg, found := lookupRegion(cam.ProviderID, cam.RegionCode); found {
			// Walk parent chain upwards with cycle protection.
			var chain []dbRegion
			visited := make(map[string]bool)
			cur := startReg
			for {
				if cur.RegionCode == "" || visited[cur.RegionCode] {
					break
				}
				visited[cur.RegionCode] = true
				chain = append(chain, cur)
				pCode := strings.TrimSpace(cur.ParentCode)
				if pCode == "" || pCode == cur.RegionCode || pCode == "-1" {
					break
				}
				parent, ok := lookupRegion(cam.ProviderID, pCode)
				if !ok {
					break
				}
				cur = parent
			}
			// Build top-down from root-most region under factory node.
			parentNode := fNode
			for i := len(chain) - 1; i >= 0; i-- {
				r := chain[i]
				label := firstNonEmptyStr(r.RegionName, r.RegionCode)
				nKey := fc + "::code::" + r.RegionCode
				rNode, exists := regionNodeMap[nKey]
				if !exists {
					rNode = &domain.CameraTreeNode{
						Key:         "region:" + nKey,
						Label:       label,
						NodeType:    "region",
						FactoryCode: fc,
						RegionCode:  r.RegionCode,
						RegionName:  label,
					}
					regionNodeMap[nKey] = rNode
					parentNode.Children = append(parentNode.Children, rNode)
				}
				parentNode = rNode
			}
			targetRegionNode = parentNode
			if regName == "" {
				regName = targetRegionNode.RegionName
			}
		} else {
			// Fallback: 2-level grouping by regionName.
			if regName == "" {
				regName = "默认车间区域"
			}
			regKey := fc + "::" + regName
			rNode, ok := regionNodeMap[regKey]
			if !ok {
				rNode = &domain.CameraTreeNode{
					Key:         "region:" + regKey,
					Label:       regName,
					NodeType:    "region",
					FactoryCode: fc,
					RegionCode:  cam.RegionCode,
					RegionName:  regName,
				}
				regionNodeMap[regKey] = rNode
				fNode.Children = append(fNode.Children, rNode)
			}
			targetRegionNode = rNode
		}

		camCopy := cam
		cOnline := 0
		if cam.OnlineStatus == 1 {
			cOnline = 1
		}
		cNode := &domain.CameraTreeNode{
			Key:         "cam:" + cam.CameraIndexCode,
			Label:       cam.CameraName,
			NodeType:    "camera",
			FactoryCode: fc,
			RegionCode:  cam.RegionCode,
			RegionName:  regName,
			TotalCount:  1,
			OnlineCount: cOnline,
			Camera:      &camCopy,
		}
		targetRegionNode.Children = append(targetRegionNode.Children, cNode)
	}

	sort.SliceStable(factoryOrder, func(i, j int) bool {
		if factoryOrder[i] == "XINHE" && factoryOrder[j] != "XINHE" {
			return true
		}
		if factoryOrder[j] == "XINHE" && factoryOrder[i] != "XINHE" {
			return false
		}
		return factoryOrder[i] < factoryOrder[j]
	})
	tree := make([]*domain.CameraTreeNode, 0, len(factoryOrder))
	for _, fc := range factoryOrder {
		fNode := factoryMap[fc]
		rollupCameraTreeCounts(fNode)
		if fNode.TotalCount > 0 {
			tree = append(tree, fNode)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": tree})
}

func (h *SurveillanceHandler) SaveCamera(c *gin.Context) {
	tenantID := getTenantID(c)
	var req domain.Camera
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}
	req.CameraIndexCode = strings.TrimSpace(req.CameraIndexCode)
	req.CameraName = strings.TrimSpace(req.CameraName)
	if req.CameraIndexCode == "" || req.CameraName == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "通道编码与名称不能为空", "data": nil})
		return
	}
	if req.ProviderID <= 0 {
		req.ProviderID = h.resolveDefaultProviderID(c.Request.Context(), tenantID)
	}
	req.FactoryCode = normalizeSurvFactoryCode(req.FactoryCode, "XINHE")
	if req.ChannelNo <= 0 {
		req.ChannelNo = 1
	}
	if strings.TrimSpace(req.Capability) == "" {
		if req.PTZSupported {
			req.Capability = "video,ptz"
		} else {
			req.Capability = "video"
		}
	}
	operator := getOperatorName(c)

	if req.ID > 0 {
		res, err := h.store.ExecWrite(c.Request.Context(), `
			UPDATE surveillance_camera
			SET provider_id = ?, nvr_id = ?, nvr_code = ?, factory_code = ?, region_code = ?, region_name = ?,
				camera_index_code = ?, camera_name = ?, channel_no = ?, capability = ?, ptz_supported = ?,
				stream_url_override = ?, install_location = ?, enabled = ?, sort = ?, remark = ?,
				updater = ?, update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ? AND deleted = 0`,
			req.ProviderID, req.NVRID, strings.TrimSpace(req.NVRCode), req.FactoryCode,
			strings.TrimSpace(req.RegionCode), strings.TrimSpace(req.RegionName),
			req.CameraIndexCode, req.CameraName, req.ChannelNo, strings.TrimSpace(req.Capability),
			boolToInt(req.PTZSupported), strings.TrimSpace(req.StreamURLOverride), strings.TrimSpace(req.InstallLocation),
			boolToInt(req.Enabled), req.Sort, strings.TrimSpace(req.Remark), operator, req.ID, tenantID)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
			return
		}
		if aff, _ := res.RowsAffected(); aff == 0 {
			c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "摄像头记录不存在", "data": nil})
			return
		}
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": req})
		return
	}

	res, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO surveillance_camera (
			provider_id, nvr_id, nvr_code, factory_code, region_code, region_name,
			camera_index_code, camera_name, channel_no, capability, ptz_supported,
			stream_url_override, install_location, enabled, sort, remark, tenant_id, creator, updater, deleted
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		req.ProviderID, req.NVRID, strings.TrimSpace(req.NVRCode), req.FactoryCode,
		strings.TrimSpace(req.RegionCode), strings.TrimSpace(req.RegionName),
		req.CameraIndexCode, req.CameraName, req.ChannelNo, strings.TrimSpace(req.Capability),
		boolToInt(req.PTZSupported), strings.TrimSpace(req.StreamURLOverride), strings.TrimSpace(req.InstallLocation),
		boolToInt(req.Enabled), req.Sort, strings.TrimSpace(req.Remark), tenantID, operator, operator)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	req.ID, _ = res.LastInsertId()
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": req})
}

func (h *SurveillanceHandler) DeleteCamera(c *gin.Context) {
	tenantID := getTenantID(c)
	id, ok := parseIDParam(c)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少有效的 id", "data": false})
		return
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE surveillance_camera SET deleted = 1, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

type syncProviderResult struct {
	SyncedCount   int
	RegionsSynced int
	NVRsSynced    int
	ProviderID    int64
	ProviderCode  string
	CheckedCount  int
	OnlineCount   int
	OfflineCount  int
}

func (h *SurveillanceHandler) syncProviderResources(syncCtx context.Context, tenantID, providerID int64, operator string) (*syncProviderResult, int, error) {
	pid := providerID
	if pid <= 0 {
		pid = h.resolveDefaultProviderID(syncCtx, tenantID)
	}
	cfg, provider, err := h.buildProviderByID(syncCtx, tenantID, pid)
	if err != nil {
		return nil, 400, err
	}

	// 1. Best-effort sync hierarchical regions into surveillance_region.
	regionsSynced := 0
	if regions, regErr := provider.ListRegions(syncCtx); regErr == nil && len(regions) > 0 {
		if txErr := h.store.WithWriteTx(syncCtx, func(tx *sql.Tx) error {
			for idx, r := range regions {
				rCode := strings.TrimSpace(r.RegionCode)
				if rCode == "" {
					continue
				}
				_, execErr := tx.ExecContext(syncCtx, `
					INSERT INTO surveillance_region (
						provider_id, region_code, region_name, parent_code, region_path,
						factory_code, sort, tenant_id, creator, updater, deleted
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
					ON CONFLICT(tenant_id, provider_id, region_code) WHERE deleted = 0 DO UPDATE SET
						region_name = excluded.region_name,
						parent_code = excluded.parent_code,
						region_path = CASE WHEN excluded.region_path != '' THEN excluded.region_path ELSE surveillance_region.region_path END,
						factory_code = excluded.factory_code,
						sort = excluded.sort,
						updater = excluded.updater,
						update_time = datetime('now', '+8 hours')`,
					cfg.ID, rCode, firstNonEmptyStr(r.RegionName, rCode), strings.TrimSpace(r.ParentCode),
					strings.TrimSpace(r.RegionPath), normalizeSurvFactoryCode(r.FactoryCode, "XINHE"),
					idx+1, tenantID, operator, operator)
				if execErr != nil {
					return execErr
				}
				regionsSynced++
			}
			return nil
		}); txErr != nil {
			log.Printf("[WARN] surveillance region sync failed (providerId=%d): %v", cfg.ID, txErr)
		}
	}

	// 2. Best-effort sync encode devices (NVRs) preserving manual remark & channel_capacity.
	nvrsSynced := 0
	if ext, ok := provider.(domain.SurveillanceExtendedProvider); ok {
		if devs, devErr := ext.SyncEncodeDevices(syncCtx); devErr == nil && len(devs) > 0 {
			if txErr := h.store.WithWriteTx(syncCtx, func(tx *sql.Tx) error {
				for _, d := range devs {
					nvrCode := strings.TrimSpace(d.NVRCode)
					if nvrCode == "" {
						continue
					}
					port := d.Port
					if port <= 0 {
						port = 8000
					}
					proto := firstNonEmptyStr(d.AccessProtocol, "sdk8000")
					chCap := d.ChannelCapacity
					if chCap <= 0 {
						chCap = 64
					}
					model := firstNonEmptyStr(d.DeviceModel, "iDS-8664NX-i9/X")
					_, execErr := tx.ExecContext(syncCtx, `
						INSERT INTO surveillance_nvr (
							provider_id, nvr_code, nvr_name, factory_code, device_model,
							ip_address, port, access_protocol, channel_capacity, active_channels,
							status, remark, tenant_id, creator, updater, deleted
						) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', ?, ?, ?, 0)
						ON CONFLICT(tenant_id, nvr_code) WHERE deleted = 0 DO UPDATE SET
							provider_id = excluded.provider_id,
							nvr_name = excluded.nvr_name,
							factory_code = excluded.factory_code,
							device_model = CASE WHEN excluded.device_model != '' THEN excluded.device_model ELSE surveillance_nvr.device_model END,
							ip_address = CASE WHEN excluded.ip_address != '' THEN excluded.ip_address ELSE surveillance_nvr.ip_address END,
							port = CASE WHEN excluded.port > 0 THEN excluded.port ELSE surveillance_nvr.port END,
							access_protocol = CASE WHEN excluded.access_protocol != '' THEN excluded.access_protocol ELSE surveillance_nvr.access_protocol END,
							active_channels = CASE WHEN excluded.active_channels > 0 THEN excluded.active_channels ELSE surveillance_nvr.active_channels END,
							updater = excluded.updater,
							update_time = datetime('now', '+8 hours')`,
						cfg.ID, nvrCode, firstNonEmptyStr(d.NVRName, nvrCode),
						normalizeSurvFactoryCode(d.FactoryCode, "XINHE"), model,
						strings.TrimSpace(d.IPAddress), port, proto, chCap, d.ActiveChannels,
						tenantID, operator, operator)
					if execErr != nil {
						return execErr
					}
					nvrsSynced++
				}
				return nil
			}); txErr != nil {
				log.Printf("[WARN] surveillance NVR sync failed (providerId=%d): %v", cfg.ID, txErr)
			}
		}
	}

	// Build nvr_code -> nvr_id lookup from ReadDB after NVR sync commit.
	nvrIDByCode := make(map[string]int64)
	if nRows, nErr := h.store.ReadDB.QueryContext(syncCtx, `
		SELECT id, nvr_code FROM surveillance_nvr WHERE tenant_id = ? AND deleted = 0`, tenantID); nErr == nil {
		for nRows.Next() {
			var nid int64
			var ncode string
			if nRows.Scan(&nid, &ncode) == nil && strings.TrimSpace(ncode) != "" {
				nvrIDByCode[strings.TrimSpace(ncode)] = nid
			}
		}
		_ = nRows.Close()
	}

	cams, err := provider.SyncCameras(syncCtx)
	if err != nil {
		return nil, 500, fmt.Errorf("同步摄像头失败: %w", err)
	}

	upsertedCount := 0
	err = h.store.WithWriteTx(syncCtx, func(tx *sql.Tx) error {
		for _, cam := range cams {
			if strings.TrimSpace(cam.CameraIndexCode) == "" {
				continue
			}
			nvrCode := strings.TrimSpace(cam.NVRCode)
			nvrID := cam.NVRID
			if nvrID <= 0 && nvrCode != "" {
				nvrID = nvrIDByCode[nvrCode]
			}
			_, txErr := tx.ExecContext(syncCtx, `
				INSERT INTO surveillance_camera (
					provider_id, nvr_id, nvr_code, factory_code, region_code, region_name,
					camera_index_code, camera_name, channel_no, capability, ptz_supported,
					install_location, enabled, sort, remark, tenant_id, creator, updater, deleted
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
				ON CONFLICT(tenant_id, provider_id, camera_index_code) WHERE deleted = 0 DO UPDATE SET
					nvr_id = CASE WHEN excluded.nvr_id > 0 THEN excluded.nvr_id ELSE surveillance_camera.nvr_id END,
					nvr_code = CASE WHEN excluded.nvr_code != '' THEN excluded.nvr_code ELSE surveillance_camera.nvr_code END,
					factory_code = excluded.factory_code,
					region_code = excluded.region_code,
					region_name = excluded.region_name,
					camera_name = excluded.camera_name,
					channel_no = excluded.channel_no,
					capability = excluded.capability,
					ptz_supported = excluded.ptz_supported,
					install_location = CASE WHEN excluded.install_location != '' THEN excluded.install_location ELSE surveillance_camera.install_location END,
					sort = excluded.sort,
					updater = excluded.updater,
					update_time = datetime('now', '+8 hours')`,
				cfg.ID, nvrID, nvrCode, normalizeSurvFactoryCode(cam.FactoryCode, "XINHE"),
				cam.RegionCode, cam.RegionName, cam.CameraIndexCode, cam.CameraName,
				cam.ChannelNo, cam.Capability, boolToInt(cam.PTZSupported), cam.InstallLocation,
				boolToInt(cam.Enabled), cam.Sort, cam.Remark, tenantID, operator, operator)
			if txErr != nil {
				return txErr
			}
			upsertedCount++
		}
		return nil
	})
	if err != nil {
		return nil, 500, err
	}

	checked, online, offline, _ := h.refreshCameraOnlineForTenant(syncCtx, tenantID, cfg.ID)
	return &syncProviderResult{
		SyncedCount:   upsertedCount,
		RegionsSynced: regionsSynced,
		NVRsSynced:    nvrsSynced,
		ProviderID:    cfg.ID,
		ProviderCode:  cfg.ProviderCode,
		CheckedCount:  checked,
		OnlineCount:   online,
		OfflineCount:  offline,
	}, 0, nil
}

func (h *SurveillanceHandler) SyncCameras(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ProviderID int64 `json:"providerId"`
	}
	_ = c.ShouldBindJSON(&req)
	operator := getOperatorName(c)

	if req.ProviderID > 0 {
		syncCtx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
		defer cancel()
		res, errCode, err := h.syncProviderResources(syncCtx, tenantID, req.ProviderID, operator)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": errCode, "msg": err.Error(), "data": nil})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"code": 0,
			"msg":  "success",
			"data": gin.H{
				"syncedCount":   res.SyncedCount,
				"regionsSynced": res.RegionsSynced,
				"nvrsSynced":    res.NVRsSynced,
				"providerId":    res.ProviderID,
				"providerCode":  res.ProviderCode,
				"checkedCount":  res.CheckedCount,
				"onlineCount":   res.OnlineCount,
				"offlineCount":  res.OfflineCount,
			},
		})
		return
	}

	// providerId == 0: sync all enabled non-mock providers with per-provider error isolation.
	syncCtx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	defer cancel()
	rows, err := h.store.ReadDB.QueryContext(syncCtx, `
		SELECT id FROM surveillance_provider_config
		WHERE tenant_id = ? AND deleted = 0 AND status = 0 AND LOWER(provider_code) != 'mock'
		ORDER BY is_default DESC, id ASC`, tenantID)
	var pids []int64
	if err == nil {
		for rows.Next() {
			var pid int64
			if rows.Scan(&pid) == nil && pid > 0 {
				pids = append(pids, pid)
			}
		}
		_ = rows.Close()
	}
	if len(pids) == 0 {
		pids = []int64{h.resolveDefaultProviderID(syncCtx, tenantID)}
	}
	var totalSynced, totalRegions, totalNVRs, totalChecked, totalOnline, totalOffline int
	var lastErr error
	var lastCode int
	var firstPID int64
	var firstCode string
	var warnings []string
	for _, pid := range pids {
		res, errCode, sErr := h.syncProviderResources(syncCtx, tenantID, pid, operator)
		if sErr != nil {
			lastErr = sErr
			lastCode = errCode
			warnings = append(warnings, fmt.Sprintf("providerId=%d: %v", pid, sErr))
			log.Printf("[WARN] SyncCameras failed for providerId=%d: %v", pid, sErr)
			continue
		}
		if firstPID == 0 {
			firstPID = res.ProviderID
			firstCode = res.ProviderCode
		}
		totalSynced += res.SyncedCount
		totalRegions += res.RegionsSynced
		totalNVRs += res.NVRsSynced
		totalChecked += res.CheckedCount
		totalOnline += res.OnlineCount
		totalOffline += res.OfflineCount
	}
	if firstPID == 0 && lastErr != nil {
		c.JSON(http.StatusOK, gin.H{"code": lastCode, "msg": lastErr.Error(), "data": nil})
		return
	}
	msg := "success"
	if len(warnings) > 0 {
		msg = "部分平台同步失败: " + strings.Join(warnings, "; ")
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  msg,
		"data": gin.H{
			"syncedCount":   totalSynced,
			"regionsSynced": totalRegions,
			"nvrsSynced":    totalNVRs,
			"providerId":    firstPID,
			"providerCode":  firstCode,
			"checkedCount":  totalChecked,
			"onlineCount":   totalOnline,
			"offlineCount":  totalOffline,
		},
	})
}

func (h *SurveillanceHandler) RefreshCameraOnline(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ProviderID int64 `json:"providerId"`
	}
	_ = c.ShouldBindJSON(&req)
	checked, online, offline, err := h.refreshCameraOnlineForTenant(c.Request.Context(), tenantID, req.ProviderID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"checkedCount": checked,
			"onlineCount":  online,
			"offlineCount": offline,
			"updatedAt":    time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05"),
		},
	})
}

func (h *SurveillanceHandler) refreshCameraOnlineForTenant(ctx context.Context, tenantID, providerID int64) (int, int, int, error) {
	where := "WHERE tenant_id = ? AND deleted = 0 AND enabled = 1"
	args := []any{tenantID}
	if providerID > 0 {
		where += " AND provider_id = ?"
		args = append(args, providerID)
	}
	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT provider_id, camera_index_code FROM surveillance_camera `+where, args...)
	if err != nil {
		return 0, 0, 0, err
	}
	defer rows.Close()

	grouped := make(map[int64][]string)
	for rows.Next() {
		var pid int64
		var code string
		if rows.Scan(&pid, &code) == nil && strings.TrimSpace(code) != "" {
			grouped[pid] = append(grouped[pid], strings.TrimSpace(code))
		}
	}

	nowStr := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05")
	checked, online, offline := 0, 0, 0
	statusSnapshot := make(map[string]int)

	for pid, codes := range grouped {
		cfg, provider, buildErr := h.buildProviderByID(ctx, tenantID, pid)
		if buildErr != nil || cfg.Status != 0 {
			continue
		}
		resMap, statusErr := provider.GetOnlineStatus(ctx, codes)
		if statusErr != nil {
			log.Printf("[WARN] surveillance camera online refresh failed (providerId=%d code=%s): %v", pid, cfg.ProviderCode, statusErr)
			continue
		}
		for _, code := range codes {
			st := 0
			if v, ok := resMap[code]; ok && v == 1 {
				st = 1
				online++
			} else {
				offline++
			}
			checked++
			statusSnapshot[code] = st
			h.writeCameraOnlineToCache(code, st, nowStr)
		}
	}

	// Best-effort refresh NVR (encode device) online statuses into HotCache memory only.
	nvrWhere := "WHERE tenant_id = ? AND deleted = 0"
	nvrArgs := []any{tenantID}
	if providerID > 0 {
		nvrWhere += " AND provider_id = ?"
		nvrArgs = append(nvrArgs, providerID)
	}
	if nvrRows, nErr := h.store.ReadDB.QueryContext(ctx, `
		SELECT provider_id, nvr_code FROM surveillance_nvr `+nvrWhere, nvrArgs...); nErr == nil {
		nvrGrouped := make(map[int64][]string)
		for nvrRows.Next() {
			var pid int64
			var nCode string
			if nvrRows.Scan(&pid, &nCode) == nil && strings.TrimSpace(nCode) != "" {
				nvrGrouped[pid] = append(nvrGrouped[pid], strings.TrimSpace(nCode))
			}
		}
		_ = nvrRows.Close()
		for pid, nCodes := range nvrGrouped {
			_, provider, buildErr := h.buildProviderByID(ctx, tenantID, pid)
			if buildErr != nil {
				continue
			}
			ext, ok := provider.(domain.SurveillanceExtendedProvider)
			if !ok {
				continue
			}
			if nStatusMap, err := ext.GetEncodeDeviceOnlineStatus(ctx, nCodes); err == nil {
				for _, nCode := range nCodes {
					st := 0
					if v, found := nStatusMap[nCode]; found && v == 1 {
						st = 1
					}
					h.writeNVROnlineToCache(nCode, st, nowStr)
				}
			} else {
				log.Printf("[WARN] surveillance NVR online status refresh failed (providerId=%d): %v", pid, err)
			}
		}
	}

	if h.wsHandler != nil && checked > 0 {
		h.wsHandler.Broadcast("SURVEILLANCE_ONLINE_STATUS", gin.H{
			"checkedCount": checked,
			"onlineCount":  online,
			"offlineCount": offline,
			"updatedAt":    nowStr,
			"statuses":     statusSnapshot,
		})
	}
	return checked, online, offline, nil
}

// --- Stream / PTZ / Snapshot ---

func (h *SurveillanceHandler) GetPreviewStream(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ProviderID      int64  `json:"providerId"`
		CameraIndexCode string `json:"cameraIndexCode"`
		StreamType      int    `json:"streamType"`
		Protocol        string `json:"protocol"`
		RouteMode       string `json:"routeMode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}
	code := strings.TrimSpace(req.CameraIndexCode)
	if code == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "cameraIndexCode 不能为空", "data": nil})
		return
	}

	pid, camName, override := h.lookupCameraMeta(c.Request.Context(), tenantID, req.ProviderID, code)
	_, provider, err := h.buildProviderByID(c.Request.Context(), tenantID, pid)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	var streamRes *domain.StreamURLResult
	if ext, ok := provider.(domain.SurveillanceExtendedProvider); ok {
		streamRes, err = ext.GetPreviewStreamWithOptions(c.Request.Context(), code, domain.PreviewOptions{
			StreamType: req.StreamType,
			Protocol:   req.Protocol,
			RouteMode:  req.RouteMode,
		})
	} else {
		streamRes, err = provider.GetPreviewStream(c.Request.Context(), code, req.StreamType, req.Protocol)
	}
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	if camName != "" {
		streamRes.CameraName = camName
	}
	if override != "" && provider.Code() != "isc" && provider.Code() != "video_gateway" {
		streamRes.URL = override
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": streamRes})
}

func (h *SurveillanceHandler) GetPlaybackStream(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ProviderID        int64  `json:"providerId"`
		CameraIndexCode   string `json:"cameraIndexCode"`
		BeginTime         string `json:"beginTime"`
		EndTime           string `json:"endTime"`
		Protocol          string `json:"protocol"`
		RecordLocation    *int   `json:"recordLocation"`
		LockType          *int   `json:"lockType"`
		RouteMode         string `json:"routeMode"`
		SkipSegmentSearch bool   `json:"skipSegmentSearch"`
		SearchBeginTime   string  `json:"searchBeginTime"`
		SearchEndTime     string  `json:"searchEndTime"`
		Speed             float64 `json:"speed"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}
	code := strings.TrimSpace(req.CameraIndexCode)
	if code == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "cameraIndexCode 不能为空", "data": nil})
		return
	}
	begin, err := parseSurvTime(req.BeginTime)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "beginTime 格式非法", "data": nil})
		return
	}
	end, err := parseSurvTime(req.EndTime)
	if err != nil || !end.After(begin) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "endTime 必须晚于 beginTime", "data": nil})
		return
	}

	var searchBeginPtr, searchEndPtr *time.Time
	if strings.TrimSpace(req.SearchBeginTime) != "" || strings.TrimSpace(req.SearchEndTime) != "" {
		sb, sErr := parseSurvTime(req.SearchBeginTime)
		if sErr != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "searchBeginTime 格式非法", "data": nil})
			return
		}
		se, sErr := parseSurvTime(req.SearchEndTime)
		if sErr != nil || !se.After(sb) {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "searchEndTime 必须晚于 searchBeginTime", "data": nil})
			return
		}
		searchBeginPtr = &sb
		searchEndPtr = &se
	}

	pbCtx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()

	pid, camName, _ := h.lookupCameraMeta(pbCtx, tenantID, req.ProviderID, code)
	_, provider, err := h.buildProviderByID(pbCtx, tenantID, pid)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	var streamRes *domain.StreamURLResult
	if ext, ok := provider.(domain.SurveillanceExtendedProvider); ok {
		streamRes, err = ext.GetPlaybackStreamWithOptions(pbCtx, code, begin, end, domain.PlaybackOptions{
			Protocol:          req.Protocol,
			RecordLocation:    req.RecordLocation,
			LockType:          req.LockType,
			RouteMode:         req.RouteMode,
			SkipSegmentSearch: req.SkipSegmentSearch,
			SearchBeginTime:   searchBeginPtr,
			SearchEndTime:     searchEndPtr,
			Speed:             req.Speed,
		})
	} else {
		streamRes, err = provider.GetPlaybackStream(pbCtx, code, begin, end, req.Protocol)
	}
	if c.Request.Context().Err() != nil {
		if streamRes != nil && strings.TrimSpace(streamRes.StreamName) != "" {
			sn := strings.TrimSpace(streamRes.StreamName)
			go func(p domain.SurveillanceProvider, streamName string) {
				ctrl, ok := p.(domain.SurveillancePlaybackControlProvider)
				if !ok {
					return
				}
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer stopCancel()
				if stopErr := ctrl.StopPlayback(stopCtx, streamName); stopErr != nil {
					log.Printf("[WARN] orphan playback stop failed (providerId=%d stream=%s): %v", pid, streamName, stopErr)
				}
			}(provider, sn)
		}
		return
	}
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	if camName != "" {
		streamRes.CameraName = camName
	}
	if strings.TrimSpace(streamRes.StreamName) != "" {
		h.trackPlaybackSession(c.Request.Context(), tenantID, pid, code, streamRes.StreamName)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": streamRes})
}

func (h *SurveillanceHandler) StopPlaybackStream(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ProviderID      int64  `json:"providerId"`
		CameraIndexCode string `json:"cameraIndexCode"`
		StreamName      string `json:"streamName"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": false})
		return
	}
	sn := strings.TrimSpace(req.StreamName)
	if sn == "" {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
		return
	}
	entry, found := h.untrackPlaybackSession(sn)
	pid := req.ProviderID
	if !found && pid <= 0 && strings.TrimSpace(req.CameraIndexCode) != "" {
		pid, _, _ = h.lookupCameraMeta(c.Request.Context(), tenantID, req.ProviderID, req.CameraIndexCode)
	}
	if found {
		pid = entry.ProviderID
	}
	_, provider, err := h.buildProviderByID(c.Request.Context(), tenantID, pid)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
		return
	}
	if ctrl, ok := provider.(domain.SurveillancePlaybackControlProvider); ok {
		stopCtx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
		defer cancel()
		if err := ctrl.StopPlayback(stopCtx, sn); err != nil {
			log.Printf("[WARN] StopPlaybackStream failed (providerId=%d stream=%s): %v", pid, sn, err)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SurveillanceHandler) ControlPTZ(c *gin.Context) {
	tenantID := getTenantID(c)
	var cmd domain.PTZCommand
	if err := c.ShouldBindJSON(&cmd); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": false})
		return
	}
	if strings.TrimSpace(cmd.CameraIndexCode) == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "cameraIndexCode 不能为空", "data": false})
		return
	}
	pid, _, _ := h.lookupCameraMeta(c.Request.Context(), tenantID, cmd.ProviderID, cmd.CameraIndexCode)
	_, provider, err := h.buildProviderByID(c.Request.Context(), tenantID, pid)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	if err := provider.PTZControl(c.Request.Context(), cmd); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SurveillanceHandler) CaptureSnapshot(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ProviderID      int64  `json:"providerId"`
		CameraIndexCode string `json:"cameraIndexCode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}
	code := strings.TrimSpace(req.CameraIndexCode)
	if code == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "cameraIndexCode 不能为空", "data": nil})
		return
	}
	pid, _, _ := h.lookupCameraMeta(c.Request.Context(), tenantID, req.ProviderID, code)
	_, provider, err := h.buildProviderByID(c.Request.Context(), tenantID, pid)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	if sp, ok := provider.(domain.SurveillanceSnapshotBytesProvider); ok {
		imgBytes, contentType, _, capErr := sp.CaptureSnapshotBytes(c.Request.Context(), code, -1)
		if capErr != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": capErr.Error(), "data": nil})
			return
		}
		proxiedURL, saveErr := h.saveSnapshotToInfraFile(c, code, imgBytes, contentType)
		if saveErr != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "抓拍保存失败: " + saveErr.Error(), "data": nil})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"code": 0,
			"msg":  "success",
			"data": &domain.SnapshotResult{
				CameraIndexCode: code,
				ProviderCode:    provider.Code(),
				ImageURL:        proxiedURL,
				CapturedAt:      time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05"),
				Message:         "抓拍成功",
			},
		})
		return
	}
	snap, err := provider.CaptureSnapshot(c.Request.Context(), code)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	// Proxy http/https snapshot into local upload dir + infra_file metadata row (zero SQLite BLOB).
	imgLower := strings.ToLower(strings.TrimSpace(snap.ImageURL))
	if strings.HasPrefix(imgLower, "http://") || strings.HasPrefix(imgLower, "https://") {
		if ext, ok := provider.(domain.SurveillanceExtendedProvider); ok {
			if imgBytes, contentType, dlErr := ext.DownloadSnapshotBytes(c.Request.Context(), snap.ImageURL); dlErr == nil && len(imgBytes) > 0 {
				if proxiedURL, saveErr := h.saveSnapshotToInfraFile(c, code, imgBytes, contentType); saveErr == nil && proxiedURL != "" {
					snap.ImageURL = proxiedURL
				} else if saveErr != nil {
					log.Printf("[WARN] surveillance snapshot save failed (camera=%s): %v", code, saveErr)
				}
			} else if dlErr != nil {
				log.Printf("[WARN] surveillance snapshot proxy download failed (camera=%s): %v", code, dlErr)
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": snap})
}

func (h *SurveillanceHandler) uploadBaseDir() string {
	if dir := strings.TrimSpace(os.Getenv("UPLOAD_DIR")); dir != "" {
		return dir
	}
	if h.store != nil && strings.TrimSpace(h.store.DBPath) != "" {
		return filepath.Join(filepath.Dir(h.store.DBPath), "uploads")
	}
	return filepath.Join(os.TempDir(), "yw-attendance-uploads")
}

func snapshotExtFromContentType(contentType string) string {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	switch {
	case strings.Contains(ct, "png"):
		return ".png"
	case strings.Contains(ct, "webp"):
		return ".webp"
	default:
		return ".jpg"
	}
}

func (h *SurveillanceHandler) saveSnapshotToInfraFile(c *gin.Context, cameraCode string, data []byte, contentType string) (string, error) {
	fallbackHost := ""
	if c != nil && c.Request != nil && c.Request.Host != "" {
		scheme := "http"
		if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		fallbackHost = scheme + "://" + c.Request.Host
	}
	return h.saveSnapshotBytes(c.Request.Context(), cameraCode, data, contentType, getOperatorName(c), fallbackHost)
}

// --- AI Rules ---

func (h *SurveillanceHandler) ListAIRules(c *gin.Context) {
	tenantID := getTenantID(c)
	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []any{tenantID}
	if fc := strings.TrimSpace(c.Query("factoryCode")); fc != "" && !strings.EqualFold(fc, "ALL") {
		where += " AND (factory_code = ? OR factory_code = 'ALL')"
		args = append(args, strings.ToUpper(fc))
	}
	if rt := strings.TrimSpace(c.Query("ruleType")); rt != "" {
		where += " AND rule_type = ?"
		args = append(args, strings.ToUpper(rt))
	}

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), fmt.Sprintf(`
		SELECT id, rule_code, rule_name, rule_type, alert_level, factory_code, camera_index_code,
			schedule_mode, cooldown_seconds, confidence_threshold, vlm_verify_enabled, vlm_prompt,
			roi_polygon_json, feishu_webhook_enc, trigger_mode, isc_event_types_json,
			patrol_interval_min, target_camera_codes_json, target_region_codes_json, custom_schedule_json,
			enabled, remark, create_time, update_time
		FROM surveillance_ai_rule %s
		ORDER BY id ASC`, where), args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]domain.AIRule, 0)
	for rows.Next() {
		rule, scanErr := scanAIRuleRow(rows)
		if scanErr == nil {
			list = append(list, rule)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SurveillanceHandler) SaveAIRule(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID                  int64   `json:"id"`
		RuleCode            string  `json:"ruleCode"`
		RuleName            string  `json:"ruleName"`
		RuleType            string  `json:"ruleType"`
		AlertLevel          string  `json:"alertLevel"`
		FactoryCode         string  `json:"factoryCode"`
		CameraIndexCode     string  `json:"cameraIndexCode"`
		ScheduleMode        string  `json:"scheduleMode"`
		CooldownSeconds     int     `json:"cooldownSeconds"`
		ConfidenceThreshold float64 `json:"confidenceThreshold"`
		VLMVerifyEnabled    bool    `json:"vlmVerifyEnabled"`
		VLMPrompt           string  `json:"vlmPrompt"`
		ROIPolygonJSON        string  `json:"roiPolygonJson"`
		FeishuWebhook         string  `json:"feishuWebhook"`
		TriggerMode           string  `json:"triggerMode"`
		ISCEventTypesJSON     string  `json:"iscEventTypesJson"`
		PatrolIntervalMin     int     `json:"patrolIntervalMin"`
		TargetCameraCodesJSON string  `json:"targetCameraCodesJson"`
		TargetRegionCodesJSON string  `json:"targetRegionCodesJson"`
		CustomScheduleJSON    string  `json:"customScheduleJson"`
		Enabled               bool    `json:"enabled"`
		Remark                string  `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}
	req.RuleName = strings.TrimSpace(req.RuleName)
	req.RuleType = strings.ToUpper(strings.TrimSpace(req.RuleType))
	if req.RuleName == "" || req.RuleType == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "规则名称与规则类型不能为空", "data": nil})
		return
	}
	req.RuleCode = strings.TrimSpace(req.RuleCode)
	if req.RuleCode == "" {
		req.RuleCode = "RULE_" + req.RuleType + "_" + randomShortHex(3)
	}
	alertLevel := strings.ToUpper(strings.TrimSpace(req.AlertLevel))
	if alertLevel == "" {
		alertLevel = "HIGH"
	}
	factoryCode := normalizeSurvFactoryCode(req.FactoryCode, "ALL")
	scheduleMode := strings.ToUpper(strings.TrimSpace(req.ScheduleMode))
	if scheduleMode == "" {
		scheduleMode = "ALL_DAY"
	}
	triggerMode := strings.ToUpper(strings.TrimSpace(req.TriggerMode))
	switch triggerMode {
	case "EDGE_GPU", "ISC_EVENT", "EVENT_VLM", "PATROL_VLM", "HYBRID":
	default:
		triggerMode = "EDGE_GPU"
	}
	iscEventsJSON := strings.TrimSpace(req.ISCEventTypesJSON)
	if iscEventsJSON == "" {
		iscEventsJSON = "[]"
	} else if !json.Valid([]byte(iscEventsJSON)) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "iscEventTypesJson 必须是合法 JSON", "data": nil})
		return
	}
	patrolInterval := req.PatrolIntervalMin
	if patrolInterval <= 0 {
		patrolInterval = 10
	} else if patrolInterval > 1440 {
		patrolInterval = 1440
	}
	targetCamsJSON := strings.TrimSpace(req.TargetCameraCodesJSON)
	if targetCamsJSON == "" {
		targetCamsJSON = "[]"
	} else if !json.Valid([]byte(targetCamsJSON)) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "targetCameraCodesJson 必须是合法 JSON", "data": nil})
		return
	}
	targetRegionsJSON := strings.TrimSpace(req.TargetRegionCodesJSON)
	if targetRegionsJSON == "" {
		targetRegionsJSON = "[]"
	} else if !json.Valid([]byte(targetRegionsJSON)) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "targetRegionCodesJson 必须是合法 JSON", "data": nil})
		return
	}
	customSchedJSON := strings.TrimSpace(req.CustomScheduleJSON)
	if customSchedJSON != "" && !json.Valid([]byte(customSchedJSON)) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "customScheduleJson 必须是合法 JSON", "data": nil})
		return
	}
	camCodeTrim := strings.TrimSpace(req.CameraIndexCode)
	if triggerMode == "PATROL_VLM" {
		hasTargets := camCodeTrim != "" || len(parseStringArrayJSON(targetCamsJSON)) > 0 || len(parseStringArrayJSON(targetRegionsJSON)) > 0
		if !hasTargets {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "云端定时巡检规则必须指定至少一个目标摄像头或区域（防误扫全厂）", "data": nil})
			return
		}
	}
	if req.CooldownSeconds <= 0 {
		req.CooldownSeconds = 300
	}
	if req.ConfidenceThreshold <= 0 || req.ConfidenceThreshold > 1 {
		req.ConfidenceThreshold = 0.65
	}
	roiJSON := strings.TrimSpace(req.ROIPolygonJSON)
	if roiJSON == "" {
		roiJSON = "[]"
	} else if !json.Valid([]byte(roiJSON)) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "roiPolygonJson 必须是合法 JSON", "data": nil})
		return
	}

	var webhookEnc string
	rawWebhook := strings.TrimSpace(req.FeishuWebhook)
	if req.ID > 0 && strings.Contains(rawWebhook, "****") {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COALESCE(feishu_webhook_enc, '') FROM surveillance_ai_rule
			WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.ID, tenantID).Scan(&webhookEnc)
	} else if rawWebhook != "" {
		if err := hikvision.ValidateExternalURL(rawWebhook, true); err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "非法的飞书 Webhook 地址: " + err.Error(), "data": nil})
			return
		}
		enc, encErr := hikvision.EncryptSecretHex(rawWebhook)
		if encErr != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": encErr.Error(), "data": nil})
			return
		}
		webhookEnc = enc
	}

	operator := getOperatorName(c)
	var savedID int64
	if req.ID > 0 {
		res, err := h.store.ExecWrite(c.Request.Context(), `
			UPDATE surveillance_ai_rule
			SET rule_code = ?, rule_name = ?, rule_type = ?, alert_level = ?, factory_code = ?,
				camera_index_code = ?, schedule_mode = ?, cooldown_seconds = ?, confidence_threshold = ?,
				vlm_verify_enabled = ?, vlm_prompt = ?, roi_polygon_json = ?, feishu_webhook_enc = ?,
				trigger_mode = ?, isc_event_types_json = ?, patrol_interval_min = ?,
				target_camera_codes_json = ?, target_region_codes_json = ?, custom_schedule_json = ?,
				enabled = ?, remark = ?, updater = ?, update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ? AND deleted = 0`,
			req.RuleCode, req.RuleName, req.RuleType, alertLevel, factoryCode,
			camCodeTrim, scheduleMode, req.CooldownSeconds, req.ConfidenceThreshold,
			boolToInt(req.VLMVerifyEnabled), strings.TrimSpace(req.VLMPrompt), roiJSON, webhookEnc,
			triggerMode, iscEventsJSON, patrolInterval,
			targetCamsJSON, targetRegionsJSON, customSchedJSON,
			boolToInt(req.Enabled), strings.TrimSpace(req.Remark), operator, req.ID, tenantID)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
			return
		}
		if aff, _ := res.RowsAffected(); aff == 0 {
			c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "AI 规则不存在", "data": nil})
			return
		}
		savedID = req.ID
	} else {
		res, err := h.store.ExecWrite(c.Request.Context(), `
			INSERT INTO surveillance_ai_rule (
				rule_code, rule_name, rule_type, alert_level, factory_code, camera_index_code,
				schedule_mode, cooldown_seconds, confidence_threshold, vlm_verify_enabled, vlm_prompt,
				roi_polygon_json, feishu_webhook_enc, trigger_mode, isc_event_types_json,
				patrol_interval_min, target_camera_codes_json, target_region_codes_json, custom_schedule_json,
				enabled, remark, tenant_id, creator, updater, deleted
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
			req.RuleCode, req.RuleName, req.RuleType, alertLevel, factoryCode, camCodeTrim,
			scheduleMode, req.CooldownSeconds, req.ConfidenceThreshold, boolToInt(req.VLMVerifyEnabled),
			strings.TrimSpace(req.VLMPrompt), roiJSON, webhookEnc,
			triggerMode, iscEventsJSON, patrolInterval,
			targetCamsJSON, targetRegionsJSON, customSchedJSON,
			boolToInt(req.Enabled), strings.TrimSpace(req.Remark), tenantID, operator, operator)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
			return
		}
		savedID, _ = res.LastInsertId()
	}

	row := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT id, rule_code, rule_name, rule_type, alert_level, factory_code, camera_index_code,
			schedule_mode, cooldown_seconds, confidence_threshold, vlm_verify_enabled, vlm_prompt,
			roi_polygon_json, feishu_webhook_enc, trigger_mode, isc_event_types_json,
			patrol_interval_min, target_camera_codes_json, target_region_codes_json, custom_schedule_json,
			enabled, remark, create_time, update_time
		FROM surveillance_ai_rule WHERE id = ? AND tenant_id = ? AND deleted = 0`, savedID, tenantID)
	saved, err := scanAIRuleRow(row)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": saved})
}

func (h *SurveillanceHandler) DeleteAIRule(c *gin.Context) {
	tenantID := getTenantID(c)
	id, ok := parseIDParam(c)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少有效的 id", "data": false})
		return
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE surveillance_ai_rule SET deleted = 1, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SurveillanceHandler) ToggleAIRule(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID      int64 `json:"id"`
		Enabled bool  `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		id, ok := parseIDParam(c)
		if !ok {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误", "data": false})
			return
		}
		req.ID = id
		req.Enabled = c.Query("enabled") == "true" || c.Query("enabled") == "1"
	}
	if req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少有效的规则 id", "data": false})
		return
	}
	res, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE surveillance_ai_rule
		SET enabled = ?, updater = ?, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ? AND deleted = 0`,
		boolToInt(req.Enabled), getOperatorName(c), req.ID, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "AI 规则不存在", "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// --- AI Alerts ---

func (h *SurveillanceHandler) PageAIAlerts(c *gin.Context) {
	tenantID := getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "20"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 20
	}

	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []any{tenantID}
	if fc := strings.TrimSpace(c.Query("factoryCode")); fc != "" && !strings.EqualFold(fc, "ALL") {
		where += " AND factory_code = ?"
		args = append(args, strings.ToUpper(fc))
	}
	if rt := strings.TrimSpace(c.Query("ruleType")); rt != "" {
		where += " AND rule_type = ?"
		args = append(args, strings.ToUpper(rt))
	}
	if lvl := strings.TrimSpace(c.Query("alertLevel")); lvl != "" {
		where += " AND alert_level = ?"
		args = append(args, strings.ToUpper(lvl))
	}
	if rs := strings.TrimSpace(c.Query("reviewStatus")); rs != "" {
		if v, err := strconv.Atoi(rs); err == nil {
			where += " AND review_status = ?"
			args = append(args, v)
		}
	}
	if cam := strings.TrimSpace(c.Query("cameraName")); cam != "" {
		where += " AND (camera_name LIKE ? OR camera_index_code LIKE ?)"
		args = append(args, "%"+cam+"%", "%"+cam+"%")
	}
	if st := strings.TrimSpace(c.Query("startTime")); st != "" {
		where += " AND alert_time >= ?"
		args = append(args, st)
	}
	if et := strings.TrimSpace(c.Query("endTime")); et != "" {
		where += " AND alert_time <= ?"
		args = append(args, et)
	}

	var total int64
	if err := h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(1) FROM surveillance_ai_alert "+where, args...).Scan(&total); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	queryArgs := append(append([]any{}, args...), pageSize, (pageNo-1)*pageSize)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), fmt.Sprintf(`
		SELECT id, source_type, external_event_id, factory_code, camera_index_code, camera_name,
			rule_id, rule_type, rule_name, alert_level, alert_time, is_backfill, stream_source,
			yolo_confidence, vlm_verified, vlm_model, vlm_confidence, vlm_reason,
			snapshot_url, thumb_url, clip_url, raw_payload_json, review_status, review_note,
			reviewed_by, reviewed_at, feishu_notified, create_time
		FROM surveillance_ai_alert %s
		ORDER BY alert_time DESC, id DESC
		LIMIT ? OFFSET ?`, where), queryArgs...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]domain.AIAlert, 0)
	for rows.Next() {
		item, scanErr := scanAIAlertRow(rows)
		if scanErr == nil {
			list = append(list, item)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *SurveillanceHandler) GetAIAlertStats(c *gin.Context) {
	tenantID := getTenantID(c)
	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []any{tenantID}
	if fc := strings.TrimSpace(c.Query("factoryCode")); fc != "" && !strings.EqualFold(fc, "ALL") {
		where += " AND factory_code = ?"
		args = append(args, strings.ToUpper(fc))
	}

	today := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02")
	var total, todayCount, pending, confirmed, falsePos int
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), fmt.Sprintf(`
		SELECT
			COUNT(1),
			COALESCE(SUM(CASE WHEN substr(alert_time, 1, 10) = ? THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN review_status = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN review_status = 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN review_status = 2 THEN 1 ELSE 0 END), 0)
		FROM surveillance_ai_alert %s`, where), append([]any{today}, args...)...).Scan(
		&total, &todayCount, &pending, &confirmed, &falsePos,
	)

	var fpRate float64
	if confirmed+falsePos > 0 {
		fpRate = math.Round(float64(falsePos)*10000/float64(confirmed+falsePos)) / 100
	}

	type groupStat struct {
		Key   string `json:"key"`
		Count int    `json:"count"`
	}
	byRule := make([]groupStat, 0)
	if rRows, err := h.store.ReadDB.QueryContext(c.Request.Context(), fmt.Sprintf(`
		SELECT rule_type, COUNT(1) FROM surveillance_ai_alert %s GROUP BY rule_type`, where), args...); err == nil {
		for rRows.Next() {
			var g groupStat
			if rRows.Scan(&g.Key, &g.Count) == nil {
				byRule = append(byRule, g)
			}
		}
		_ = rRows.Close()
	}

	byFactory := make([]groupStat, 0)
	if fRows, err := h.store.ReadDB.QueryContext(c.Request.Context(), fmt.Sprintf(`
		SELECT factory_code, COUNT(1) FROM surveillance_ai_alert %s GROUP BY factory_code`, where), args...); err == nil {
		for fRows.Next() {
			var g groupStat
			if fRows.Scan(&g.Key, &g.Count) == nil {
				byFactory = append(byFactory, g)
			}
		}
		_ = fRows.Close()
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"total":              total,
			"todayCount":         todayCount,
			"pendingCount":       pending,
			"confirmedCount":     confirmed,
			"falsePositiveCount": falsePos,
			"falsePositiveRate":  fpRate,
			"byRuleType":         byRule,
			"byFactory":          byFactory,
		},
	})
}

func (h *SurveillanceHandler) ReviewAIAlert(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID           int64  `json:"id"`
		ReviewStatus int    `json:"reviewStatus"`
		ReviewNote   string `json:"reviewNote"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": false})
		return
	}
	if req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少告警 id", "data": false})
		return
	}
	if req.ReviewStatus < 0 || req.ReviewStatus > 2 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "无效的复核状态 (0=待复核, 1=确认违规, 2=误报)", "data": false})
		return
	}

	reviewer := getOperatorName(c)
	res, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE surveillance_ai_alert
		SET review_status = ?, review_note = ?, reviewed_by = ?,
			reviewed_at = datetime('now', '+8 hours'),
			updater = ?, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ? AND deleted = 0`,
		req.ReviewStatus, strings.TrimSpace(req.ReviewNote), reviewer, reviewer, req.ID, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	if aff, _ := res.RowsAffected(); aff == 0 {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "告警记录不存在", "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SurveillanceHandler) GetAIAlertPlayback(c *gin.Context) {
	tenantID := getTenantID(c)
	id, ok := parseIDParam(c)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少有效的告警 id", "data": nil})
		return
	}

	row := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT id, source_type, external_event_id, factory_code, camera_index_code, camera_name,
			rule_id, rule_type, rule_name, alert_level, alert_time, is_backfill, stream_source,
			yolo_confidence, vlm_verified, vlm_model, vlm_confidence, vlm_reason,
			snapshot_url, thumb_url, clip_url, raw_payload_json, review_status, review_note,
			reviewed_by, reviewed_at, feishu_notified, create_time
		FROM surveillance_ai_alert
		WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID)
	alert, err := scanAIAlertRow(row)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "告警记录不存在", "data": nil})
		return
	}

	alertAt, parseErr := parseSurvTime(alert.AlertTime)
	if parseErr != nil {
		alertAt = time.Now().In(db.ShanghaiLoc())
	}
	begin := alertAt.Add(-7 * time.Second)
	end := alertAt.Add(8 * time.Second)

	var stream *domain.StreamURLResult
	pid, _, _ := h.lookupCameraMeta(c.Request.Context(), tenantID, 0, alert.CameraIndexCode)
	if _, provider, pErr := h.buildProviderByID(c.Request.Context(), tenantID, pid); pErr == nil {
		if s, sErr := provider.GetPlaybackStream(c.Request.Context(), alert.CameraIndexCode, begin, end, "wss"); sErr == nil && s != nil {
			s.CameraName = alert.CameraName
			stream = s
			if strings.TrimSpace(stream.StreamName) != "" {
				h.trackPlaybackSession(c.Request.Context(), tenantID, pid, alert.CameraIndexCode, stream.StreamName)
			}
		}
	}

	loc := db.ShanghaiLoc()
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"alertId":         alert.ID,
			"cameraIndexCode": alert.CameraIndexCode,
			"cameraName":      alert.CameraName,
			"alertTime":       alert.AlertTime,
			"beginTime":       begin.In(loc).Format("2006-01-02 15:04:05"),
			"endTime":         end.In(loc).Format("2006-01-02 15:04:05"),
			"clipUrl":         alert.ClipURL,
			"snapshotUrl":     alert.SnapshotURL,
			"stream":          stream,
		},
	})
}

func (h *SurveillanceHandler) ExportAIAlertSamples(c *gin.Context) {
	tenantID := getTenantID(c)
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "500"))
	if limit <= 0 || limit > 2000 {
		limit = 500
	}

	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []any{tenantID}
	if rs := strings.TrimSpace(c.Query("reviewStatus")); rs != "" {
		if v, err := strconv.Atoi(rs); err == nil {
			where += " AND review_status = ?"
			args = append(args, v)
		}
	}
	if fc := strings.TrimSpace(c.Query("factoryCode")); fc != "" && !strings.EqualFold(fc, "ALL") {
		where += " AND factory_code = ?"
		args = append(args, strings.ToUpper(fc))
	}
	if rt := strings.TrimSpace(c.Query("ruleType")); rt != "" {
		where += " AND rule_type = ?"
		args = append(args, strings.ToUpper(rt))
	}

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), fmt.Sprintf(`
		SELECT id, source_type, external_event_id, factory_code, camera_index_code, camera_name,
			rule_id, rule_type, rule_name, alert_level, alert_time, is_backfill, stream_source,
			yolo_confidence, vlm_verified, vlm_model, vlm_confidence, vlm_reason,
			snapshot_url, thumb_url, clip_url, raw_payload_json, review_status, review_note,
			reviewed_by, reviewed_at, feishu_notified, create_time
		FROM surveillance_ai_alert %s
		ORDER BY id DESC LIMIT ?`, where), append(args, limit)...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	type sampleItem struct {
		AlertID         int64   `json:"alertId"`
		FactoryCode     string  `json:"factoryCode"`
		CameraIndexCode string  `json:"cameraIndexCode"`
		RuleType        string  `json:"ruleType"`
		AlertTime       string  `json:"alertTime"`
		ReviewStatus    int     `json:"reviewStatus"`
		ReviewLabel     string  `json:"reviewLabel"`
		YOLOConfidence  float64 `json:"yoloConfidence"`
		VLMVerified     bool    `json:"vlmVerified"`
		VLMModel        string  `json:"vlmModel"`
		VLMConfidence   float64 `json:"vlmConfidence"`
		VLMReason       string  `json:"vlmReason"`
		SnapshotURL     string  `json:"snapshotUrl"`
		ClipURL         string  `json:"clipUrl"`
		RawPayloadJSON  string  `json:"rawPayloadJson"`
	}

	samples := make([]sampleItem, 0)
	for rows.Next() {
		a, scanErr := scanAIAlertRow(rows)
		if scanErr != nil {
			continue
		}
		label := "pending"
		if a.ReviewStatus == 1 {
			label = "confirmed_violation"
		} else if a.ReviewStatus == 2 {
			label = "hard_negative_false_positive"
		}
		samples = append(samples, sampleItem{
			AlertID:         a.ID,
			FactoryCode:     a.FactoryCode,
			CameraIndexCode: a.CameraIndexCode,
			RuleType:        a.RuleType,
			AlertTime:       a.AlertTime,
			ReviewStatus:    a.ReviewStatus,
			ReviewLabel:     label,
			YOLOConfidence:  a.YOLOConfidence,
			VLMVerified:     a.VLMVerified,
			VLMModel:        a.VLMModel,
			VLMConfidence:   a.VLMConfidence,
			VLMReason:       a.VLMReason,
			SnapshotURL:     a.SnapshotURL,
			ClipURL:         a.ClipURL,
			RawPayloadJSON:  a.RawPayloadJSON,
		})
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"total":      len(samples),
			"exportedAt": time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05"),
			"samples":    samples,
		},
	})
}

func (h *SurveillanceHandler) SimulateAIAlert(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		FactoryCode     string  `json:"factoryCode"`
		CameraIndexCode string  `json:"cameraIndexCode"`
		RuleID          int64   `json:"ruleId"`
		RuleType        string  `json:"ruleType"`
		AlertLevel      string  `json:"alertLevel"`
		YOLOConfidence  float64 `json:"yoloConfidence"`
		VLMConfidence   float64 `json:"vlmConfidence"`
		VLMReason       string  `json:"vlmReason"`
		TriggerFeishu   bool    `json:"triggerFeishu"`
	}
	_ = c.ShouldBindJSON(&req)

	camCode := strings.TrimSpace(req.CameraIndexCode)
	var camName, camFactory string
	if camCode != "" {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT camera_name, factory_code FROM surveillance_camera
			WHERE tenant_id = ? AND camera_index_code = ? AND deleted = 0 LIMIT 1`,
			tenantID, camCode).Scan(&camName, &camFactory)
	} else {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT camera_index_code, camera_name, factory_code FROM surveillance_camera
			WHERE tenant_id = ? AND deleted = 0 AND enabled = 1
			ORDER BY sort ASC, id ASC LIMIT 1`, tenantID).Scan(&camCode, &camName, &camFactory)
	}
	if camCode == "" {
		camCode = "MOCK-XINHE-01"
		camName = "新和一车间印刷机东侧"
		camFactory = "XINHE"
	}
	factoryCode := normalizeSurvFactoryCode(firstNonEmptyStr(req.FactoryCode, camFactory), "XINHE")

	ruleType := strings.ToUpper(strings.TrimSpace(req.RuleType))
	var ruleID int64
	var ruleName, ruleLevel, webhookEnc string
	if req.RuleID > 0 {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT id, rule_type, rule_name, alert_level, feishu_webhook_enc
			FROM surveillance_ai_rule WHERE id = ? AND tenant_id = ? AND deleted = 0`,
			req.RuleID, tenantID).Scan(&ruleID, &ruleType, &ruleName, &ruleLevel, &webhookEnc)
	} else {
		if ruleType == "" {
			ruleType = "NO_HELMET"
		}
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT id, rule_name, alert_level, feishu_webhook_enc
			FROM surveillance_ai_rule
			WHERE tenant_id = ? AND rule_type = ? AND deleted = 0
			ORDER BY enabled DESC, id ASC LIMIT 1`,
			tenantID, ruleType).Scan(&ruleID, &ruleName, &ruleLevel, &webhookEnc)
	}
	if ruleName == "" {
		if ruleType == "SMOKING" {
			ruleName = "车间禁烟识别"
		} else {
			ruleName = "未戴安全帽识别"
		}
	}
	alertLevel := firstNonEmptyStr(strings.ToUpper(strings.TrimSpace(req.AlertLevel)), ruleLevel, "HIGH")
	if req.YOLOConfidence <= 0 {
		req.YOLOConfidence = 0.86
	}
	if req.VLMConfidence <= 0 {
		req.VLMConfidence = 0.94
	}
	vlmReason := strings.TrimSpace(req.VLMReason)
	if vlmReason == "" {
		if ruleType == "SMOKING" {
			vlmReason = "[模拟联调] 人物右手持疑似白色烟支靠近嘴部并伴随微弱烟雾特征，已触发二级复核闭环。"
		} else {
			vlmReason = "[模拟联调] 车间作业人员进入安全帽准入区未规范佩戴安全帽，已触发二级复核闭环。"
		}
	}

	nowStr := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05")
	extID := "sim_" + randomShortHex(8)
	rawPayload, _ := json.Marshal(gin.H{
		"simulated":       true,
		"factoryCode":     factoryCode,
		"cameraIndexCode": camCode,
		"ruleType":        ruleType,
		"yoloConfidence":  req.YOLOConfidence,
		"vlmConfidence":   req.VLMConfidence,
		"vlmReason":       vlmReason,
	})
	operator := getOperatorName(c)

	res, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO surveillance_ai_alert (
			source_type, external_event_id, factory_code, camera_index_code, camera_name,
			rule_id, rule_type, rule_name, alert_level, alert_time, is_backfill, stream_source,
			yolo_confidence, vlm_verified, vlm_model, vlm_confidence, vlm_reason,
			snapshot_url, thumb_url, clip_url, raw_payload_json, review_status,
			tenant_id, creator, updater, deleted
		) VALUES ('MOCK_SIMULATE', ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 'MOCK_PREVIEW', ?, 1, 'qwen25-vl-7b-mock', ?, ?, ?, ?, '', ?, 0, ?, ?, ?, 0)`,
		extID, factoryCode, camCode, firstNonEmptyStr(camName, camCode),
		ruleID, ruleType, ruleName, alertLevel, nowStr,
		req.YOLOConfidence, req.VLMConfidence, vlmReason,
		fmt.Sprintf("mock://snapshot/%s/%s.jpg", camCode, extID),
		fmt.Sprintf("mock://thumb/%s/%s.jpg", camCode, extID),
		string(rawPayload), tenantID, operator, operator)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	alertID, _ := res.LastInsertId()

	row := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT id, source_type, external_event_id, factory_code, camera_index_code, camera_name,
			rule_id, rule_type, rule_name, alert_level, alert_time, is_backfill, stream_source,
			yolo_confidence, vlm_verified, vlm_model, vlm_confidence, vlm_reason,
			snapshot_url, thumb_url, clip_url, raw_payload_json, review_status, review_note,
			reviewed_by, reviewed_at, feishu_notified, create_time
		FROM surveillance_ai_alert WHERE id = ? AND tenant_id = ?`, alertID, tenantID)
	alert, _ := scanAIAlertRow(row)

	webhookPlain := ""
	if req.TriggerFeishu && strings.TrimSpace(webhookEnc) != "" {
		webhookPlain = hikvision.DecryptSecretHex(webhookEnc)
	}
	h.enqueueAIAlert(aiAlertDispatchTask{
		TenantID:   tenantID,
		Alert:      alert,
		WebhookURL: webhookPlain,
	})

	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": alert})
}

// --- Edge Nodes ---

func (h *SurveillanceHandler) ListEdgeNodes(c *gin.Context) {
	tenantID := getTenantID(c)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, node_id, node_name, factory_code, node_type, gpu_model, vram_gb,
			host_ip, webhook_secret_enc, status, remark, create_time, update_time
		FROM surveillance_edge_node
		WHERE tenant_id = ? AND deleted = 0
		ORDER BY id ASC`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]domain.EdgeNode, 0)
	for rows.Next() {
		node, scanErr := scanEdgeNodeRow(rows)
		if scanErr == nil {
			node.Online, node.LastHeartbeatAt, node.Telemetry = h.readEdgeHeartbeatFromCache(node.NodeID)
			list = append(list, node)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SurveillanceHandler) SaveEdgeNode(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID            int64  `json:"id"`
		NodeID        string `json:"nodeId"`
		NodeName      string `json:"nodeName"`
		FactoryCode   string `json:"factoryCode"`
		NodeType      string `json:"nodeType"`
		GPUModel      string `json:"gpuModel"`
		VRAMGB        int    `json:"vramGb"`
		HostIP        string `json:"hostIp"`
		WebhookSecret string `json:"webhookSecret"`
		Status        int    `json:"status"`
		Remark        string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}
	req.NodeID = strings.TrimSpace(req.NodeID)
	req.NodeName = strings.TrimSpace(req.NodeName)
	if req.NodeID == "" || req.NodeName == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "节点标识 nodeId 与名称不能为空", "data": nil})
		return
	}
	factoryCode := normalizeSurvFactoryCode(req.FactoryCode, "XINHE")
	nodeType := strings.ToUpper(strings.TrimSpace(req.NodeType))
	if nodeType == "" {
		nodeType = "GPU_EDGE"
	}
	if req.VRAMGB <= 0 {
		req.VRAMGB = 16
	}

	var existingEnc string
	if req.ID > 0 {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COALESCE(webhook_secret_enc, '') FROM surveillance_edge_node
			WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.ID, tenantID).Scan(&existingEnc)
	}
	rawSec := strings.TrimSpace(req.WebhookSecret)
	if req.ID == 0 && rawSec == "" {
		rawSec = "yw_edge_" + randomShortHex(12)
	}
	webhookEnc, err := resolveEncryptedSecret(rawSec, existingEnc, req.ID > 0)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	operator := getOperatorName(c)
	var savedID int64
	if req.ID > 0 {
		res, err := h.store.ExecWrite(c.Request.Context(), `
			UPDATE surveillance_edge_node
			SET node_id = ?, node_name = ?, factory_code = ?, node_type = ?, gpu_model = ?,
				vram_gb = ?, host_ip = ?, webhook_secret_enc = ?, status = ?, remark = ?,
				updater = ?, update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ? AND deleted = 0`,
			req.NodeID, req.NodeName, factoryCode, nodeType, strings.TrimSpace(req.GPUModel),
			req.VRAMGB, strings.TrimSpace(req.HostIP), webhookEnc, req.Status, strings.TrimSpace(req.Remark),
			operator, req.ID, tenantID)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
			return
		}
		if aff, _ := res.RowsAffected(); aff == 0 {
			c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "边缘节点不存在", "data": nil})
			return
		}
		savedID = req.ID
	} else {
		res, err := h.store.ExecWrite(c.Request.Context(), `
			INSERT INTO surveillance_edge_node (
				node_id, node_name, factory_code, node_type, gpu_model, vram_gb,
				host_ip, webhook_secret_enc, status, remark, tenant_id, creator, updater, deleted
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
			req.NodeID, req.NodeName, factoryCode, nodeType, strings.TrimSpace(req.GPUModel),
			req.VRAMGB, strings.TrimSpace(req.HostIP), webhookEnc, req.Status, strings.TrimSpace(req.Remark),
			tenantID, operator, operator)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
			return
		}
		savedID, _ = res.LastInsertId()
	}

	row := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT id, node_id, node_name, factory_code, node_type, gpu_model, vram_gb,
			host_ip, webhook_secret_enc, status, remark, create_time, update_time
		FROM surveillance_edge_node WHERE id = ? AND tenant_id = ?`, savedID, tenantID)
	node, err := scanEdgeNodeRow(row)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	node.Online, node.LastHeartbeatAt, node.Telemetry = h.readEdgeHeartbeatFromCache(node.NodeID)
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": node})
}

func (h *SurveillanceHandler) DeleteEdgeNode(c *gin.Context) {
	tenantID := getTenantID(c)
	id, ok := parseIDParam(c)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "缺少有效的 id", "data": false})
		return
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE surveillance_edge_node SET deleted = 1, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *SurveillanceHandler) GetEdgeNodeDeployConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	nodeIDParam := strings.TrimSpace(c.Query("nodeId"))
	idParam, _ := strconv.ParseInt(strings.TrimSpace(c.Query("id")), 10, 64)

	var query string
	var args []any
	if idParam > 0 {
		query = `SELECT id, node_id, node_name, factory_code, node_type, gpu_model, vram_gb, host_ip, webhook_secret_enc, status, remark, create_time, update_time
			FROM surveillance_edge_node WHERE id = ? AND tenant_id = ? AND deleted = 0`
		args = []any{idParam, tenantID}
	} else if nodeIDParam != "" {
		query = `SELECT id, node_id, node_name, factory_code, node_type, gpu_model, vram_gb, host_ip, webhook_secret_enc, status, remark, create_time, update_time
			FROM surveillance_edge_node WHERE node_id = ? AND tenant_id = ? AND deleted = 0`
		args = []any{nodeIDParam, tenantID}
	} else {
		query = `SELECT id, node_id, node_name, factory_code, node_type, gpu_model, vram_gb, host_ip, webhook_secret_enc, status, remark, create_time, update_time
			FROM surveillance_edge_node WHERE tenant_id = ? AND deleted = 0 ORDER BY id ASC LIMIT 1`
		args = []any{tenantID}
	}

	node, err := scanEdgeNodeRow(h.store.ReadDB.QueryRowContext(c.Request.Context(), query, args...))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "未找到边缘节点配置", "data": nil})
		return
	}

	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_API_BASE_URL")), "/")
	if baseURL == "" {
		scheme := "https"
		if c.Request.TLS == nil && (strings.HasPrefix(strings.ToLower(c.Request.Host), "127.0.0.1") || strings.HasPrefix(strings.ToLower(c.Request.Host), "localhost")) {
			scheme = "http"
		}
		host := strings.TrimSpace(c.Request.Host)
		if host == "" {
			host = "crm.gzyaowei.cn"
		}
		baseURL = scheme + "://" + host
	}

	alertURL := baseURL + "/webhook/surveillance/ai-alert"
	hbURL := baseURL + "/webhook/surveillance/edge-heartbeat"
	secretPlaceholder := "<请先在边缘节点配置中设置 Webhook Secret>"
	if node.HasWebhookSecret {
		secretPlaceholder = "<使用当前节点已加密保存的 WEBHOOK_SECRET（如需更换请在编辑框重新输入）>"
	}

	envTemplate := fmt.Sprintf(`TZ=Asia/Shanghai
TENANT_ID=%d
NODE_ID=%s
FACTORY_CODE=%s
GPU_MODEL=%s
AWS_ALERT_WEBHOOK_URL=%s
AWS_HEARTBEAT_WEBHOOK_URL=%s
WEBHOOK_HMAC_SECRET=%s
VLM_MODEL=Qwen2.5-VL-7B-Instruct-AWQ
VLM_GPU_MEMORY_UTILIZATION=0.60
VLM_MAX_MODEL_LEN=4096
YOLO_ENGINE_PATH=/engines/yolo11s_fp16.engine
`, tenantID, node.NodeID, node.FactoryCode, node.GPUModel, alertURL, hbURL, secretPlaceholder)

	composeHint := "建议在新和内网 GPU 主机通过 nvidia-container-toolkit 部署四容器栈：local-db-minio -> vlm-inference (vLLM --gpu-memory-utilization 0.60 先行健康锁定显存) -> stream-yolo-engine (PyAV 12s 压缩 GOP RingBuffer + TensorRT FP16) -> alert-dispatcher (SQLite Outbox + HMAC-SHA256 签名上报)。"

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"nodeId":              node.NodeID,
			"nodeName":            node.NodeName,
			"hasWebhookSecret":    node.HasWebhookSecret,
			"webhookSecretMasked": node.WebhookSecretMasked,
			"webhookAlertUrl":     alertURL,
			"webhookHeartbeatUrl": hbURL,
			"envTemplate":         envTemplate,
			"composeHint":         composeHint,
		},
	})
}

// --- Public Webhooks (/webhook/surveillance/*) ---

func (h *SurveillanceHandler) WebhookAIAlert(c *gin.Context) {
	rawBody, err := readBoundedBody(c, survWebhookMaxBodyBytes)
	if err != nil {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"code": 413, "msg": "请求体超过 64KB 限制", "data": nil})
		return
	}

	var payload struct {
		EventID         string `json:"event_id"`
		EventIDCamel    string `json:"eventId"`
		SourceType      string `json:"source_type"`
		SourceTypeCamel string `json:"sourceType"`
		TenantID        int64  `json:"tenant_id"`
		TenantIDCamel   int64  `json:"tenantId"`
		NodeID          string `json:"node_id"`
		NodeIDCamel     string `json:"nodeId"`
		FactoryCode     string `json:"factory_code"`
		FactoryCamel    string `json:"factoryCode"`
		CameraCode      string `json:"camera_index_code"`
		CameraCodeCamel string `json:"cameraIndexCode"`
		CameraName      string `json:"camera_name"`
		CameraNameCamel string `json:"cameraName"`
		RuleID          int64  `json:"rule_id"`
		RuleIDCamel     int64  `json:"ruleId"`
		RuleType        string `json:"rule_type"`
		RuleTypeCamel   string `json:"ruleType"`
		RuleName        string `json:"rule_name"`
		RuleNameCamel   string `json:"ruleName"`
		AlertLevel      string `json:"alert_level"`
		AlertLevelCamel string `json:"alertLevel"`
		AlertTime       string `json:"alert_time"`
		AlertTimeCamel  string `json:"alertTime"`
		IsBackfill      bool   `json:"is_backfill"`
		IsBackfillCamel bool   `json:"isBackfill"`
		StreamSource    string `json:"stream_source"`
		StreamSrcCamel  string `json:"streamSource"`
		YOLOConfidence  float64 `json:"yoloConfidence"`
		Detection       *struct {
			YOLOConfidence float64 `json:"yolo_confidence"`
		} `json:"detection"`
		VLMVerified   *bool   `json:"vlmVerified"`
		VLMModel      string  `json:"vlmModel"`
		VLMConfidence float64 `json:"vlmConfidence"`
		VLMReason     string  `json:"vlmReason"`
		VLMVerify     *struct {
			Verified   bool    `json:"verified"`
			Model      string  `json:"model"`
			Confidence float64 `json:"confidence"`
			Reason     string  `json:"reason"`
		} `json:"vlm_verify"`
		SnapshotURL string `json:"snapshotUrl"`
		ThumbURL    string `json:"thumbUrl"`
		ClipURL     string `json:"clipUrl"`
		Evidence    *struct {
			SnapshotURL string `json:"snapshot_url"`
			SnapshotKey string `json:"snapshot_key"`
			ThumbURL    string `json:"thumb_url"`
			ThumbKey    string `json:"thumb_key"`
			ClipURL     string `json:"clip_url"`
			ClipKey     string `json:"clip_key"`
		} `json:"evidence"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "JSON 格式非法", "data": nil})
		return
	}

	tenantID := payload.TenantID
	if tenantID <= 0 {
		tenantID = payload.TenantIDCamel
	}
	if tenantID <= 0 {
		tenantID = 1
	}
	nodeID := firstNonEmptyStr(c.GetHeader("X-YW-Node-Id"), payload.NodeID, payload.NodeIDCamel)

	if err := h.verifyWebhookHMACAndReplay(c, tenantID, nodeID, rawBody); err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": err.Error(), "data": nil})
		return
	}

	extID := firstNonEmptyStr(payload.EventID, payload.EventIDCamel)
	sourceType := firstNonEmptyStr(payload.SourceType, payload.SourceTypeCamel, "EDGE_GPU")
	camCode := firstNonEmptyStr(payload.CameraCode, payload.CameraCodeCamel)
	camName := firstNonEmptyStr(payload.CameraName, payload.CameraNameCamel)
	if camCode == "" {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "camera_index_code 不能为空", "data": nil})
		return
	}
	factoryCode := normalizeSurvFactoryCode(firstNonEmptyStr(payload.FactoryCode, payload.FactoryCamel), "XINHE")
	ruleID := payload.RuleID
	if ruleID <= 0 {
		ruleID = payload.RuleIDCamel
	}
	ruleType := strings.ToUpper(firstNonEmptyStr(payload.RuleType, payload.RuleTypeCamel))
	ruleName := firstNonEmptyStr(payload.RuleName, payload.RuleNameCamel)
	alertLevel := strings.ToUpper(firstNonEmptyStr(payload.AlertLevel, payload.AlertLevelCamel, "HIGH"))
	alertTime := firstNonEmptyStr(payload.AlertTime, payload.AlertTimeCamel)
	if alertTime == "" {
		alertTime = time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05")
	}
	isBackfill := payload.IsBackfill || payload.IsBackfillCamel
	streamSource := firstNonEmptyStr(payload.StreamSource, payload.StreamSrcCamel)

	yoloConf := payload.YOLOConfidence
	if payload.Detection != nil && payload.Detection.YOLOConfidence > 0 {
		yoloConf = payload.Detection.YOLOConfidence
	}
	vlmVerified := false
	if payload.VLMVerified != nil {
		vlmVerified = *payload.VLMVerified
	}
	vlmModel := payload.VLMModel
	vlmConf := payload.VLMConfidence
	vlmReason := payload.VLMReason
	if payload.VLMVerify != nil {
		vlmVerified = payload.VLMVerify.Verified
		vlmModel = firstNonEmptyStr(payload.VLMVerify.Model, vlmModel)
		if payload.VLMVerify.Confidence > 0 {
			vlmConf = payload.VLMVerify.Confidence
		}
		vlmReason = firstNonEmptyStr(payload.VLMVerify.Reason, vlmReason)
	}

	snapURL := payload.SnapshotURL
	thumbURL := payload.ThumbURL
	clipURL := payload.ClipURL
	if payload.Evidence != nil {
		snapURL = firstNonEmptyStr(payload.Evidence.SnapshotURL, payload.Evidence.SnapshotKey, snapURL)
		thumbURL = firstNonEmptyStr(payload.Evidence.ThumbURL, payload.Evidence.ThumbKey, thumbURL)
		clipURL = firstNonEmptyStr(payload.Evidence.ClipURL, payload.Evidence.ClipKey, clipURL)
	}

	// 1. 优先幂等查重（命中 external_event_id 直接返回 duplicate，不被冷却误标）
	if extID != "" {
		var existingID int64
		if err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT id FROM surveillance_ai_alert
			WHERE tenant_id = ? AND source_type = ? AND external_event_id = ? AND deleted = 0 LIMIT 1`,
			tenantID, sourceType, extID).Scan(&existingID); err == nil && existingID > 0 {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"msg":  "success",
				"data": gin.H{"status": "duplicate", "alertId": existingID},
			})
			return
		}
	}

	// 2. 匹配 AI 规则（获取冷却时间、飞书群 Webhook 与默认规则名）
	cooldownSec := 300
	var feishuWebhookEnc string
	var matchedRuleName string
	if ruleID > 0 {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT rule_name, cooldown_seconds, feishu_webhook_enc
			FROM surveillance_ai_rule
			WHERE id = ? AND tenant_id = ? AND deleted = 0`, ruleID, tenantID).Scan(&matchedRuleName, &cooldownSec, &feishuWebhookEnc)
	} else if ruleType != "" {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT id, rule_name, cooldown_seconds, feishu_webhook_enc
			FROM surveillance_ai_rule
			WHERE tenant_id = ? AND rule_type = ? AND deleted = 0
				AND (camera_index_code = ? OR camera_index_code = '')
				AND (factory_code = ? OR factory_code = 'ALL')
			ORDER BY CASE WHEN camera_index_code = ? THEN 0 ELSE 1 END, enabled DESC, id ASC LIMIT 1`,
			tenantID, ruleType, camCode, factoryCode, camCode).Scan(&ruleID, &matchedRuleName, &cooldownSec, &feishuWebhookEnc)
	}
	ruleName = firstNonEmptyStr(ruleName, matchedRuleName, ruleType)

	// 3. 实时告警冷却抑制（断网补传 is_backfill=true 不走实时冷却直接留痕）
	if !isBackfill && cooldownSec > 0 && h.cache != nil {
		cooldownKey := fmt.Sprintf("surv:cooldown:%d:%s:%s", tenantID, camCode, firstNonEmptyStr(ruleType, strconv.FormatInt(ruleID, 10)))
		if !h.cache.SetNXMemory(cooldownKey, "1", time.Duration(cooldownSec)*time.Second) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"msg":  "success",
				"data": gin.H{"status": "cooldown_suppressed", "alertId": 0},
			})
			return
		}
	}

	// 4. 写入台账（防并发唯一索引冲突兜底返回 duplicate）
	res, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO surveillance_ai_alert (
			source_type, external_event_id, factory_code, camera_index_code, camera_name,
			rule_id, rule_type, rule_name, alert_level, alert_time, is_backfill, stream_source,
			yolo_confidence, vlm_verified, vlm_model, vlm_confidence, vlm_reason,
			snapshot_url, thumb_url, clip_url, raw_payload_json, review_status,
			tenant_id, creator, updater, deleted
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, 0)`,
		sourceType, extID, factoryCode, camCode, firstNonEmptyStr(camName, camCode),
		ruleID, ruleType, ruleName, alertLevel, alertTime, boolToInt(isBackfill), streamSource,
		yoloConf, boolToInt(vlmVerified), vlmModel, vlmConf, vlmReason,
		snapURL, thumbURL, clipURL, string(rawBody), tenantID, nodeID, nodeID)
	if err != nil {
		if extID != "" && strings.Contains(strings.ToLower(err.Error()), "unique") {
			var existingID int64
			_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
				SELECT id FROM surveillance_ai_alert
				WHERE tenant_id = ? AND source_type = ? AND external_event_id = ? AND deleted = 0 LIMIT 1`,
				tenantID, sourceType, extID).Scan(&existingID)
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"msg":  "success",
				"data": gin.H{"status": "duplicate", "alertId": existingID},
			})
			return
		}
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	alertID, _ := res.LastInsertId()

	// 5. 非补传实时推送 WS + 飞书红卡；补传仅静默入库
	if !isBackfill {
		row := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT id, source_type, external_event_id, factory_code, camera_index_code, camera_name,
				rule_id, rule_type, rule_name, alert_level, alert_time, is_backfill, stream_source,
				yolo_confidence, vlm_verified, vlm_model, vlm_confidence, vlm_reason,
				snapshot_url, thumb_url, clip_url, raw_payload_json, review_status, review_note,
				reviewed_by, reviewed_at, feishu_notified, create_time
			FROM surveillance_ai_alert WHERE id = ? AND tenant_id = ?`, alertID, tenantID)
		if alert, scanErr := scanAIAlertRow(row); scanErr == nil {
			h.enqueueAIAlert(aiAlertDispatchTask{
				TenantID:   tenantID,
				Alert:      alert,
				WebhookURL: hikvision.DecryptSecretHex(feishuWebhookEnc),
			})
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{"status": "accepted", "alertId": alertID},
	})
}

func (h *SurveillanceHandler) WebhookEdgeHeartbeat(c *gin.Context) {
	rawBody, err := readBoundedBody(c, survWebhookMaxBodyBytes)
	if err != nil {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"code": 413, "msg": "请求体超过 64KB 限制", "data": nil})
		return
	}

	var telemetry map[string]any
	if err := json.Unmarshal(rawBody, &telemetry); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "JSON 格式非法", "data": nil})
		return
	}

	tenantID := int64(1)
	if v, ok := telemetry["tenant_id"].(float64); ok && v > 0 {
		tenantID = int64(v)
	} else if v, ok := telemetry["tenantId"].(float64); ok && v > 0 {
		tenantID = int64(v)
	}

	nodeID := firstNonEmptyStr(c.GetHeader("X-YW-Node-Id"), strFromAny(telemetry["node_id"]), strFromAny(telemetry["nodeId"]))
	if nodeID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "node_id 不能为空", "data": nil})
		return
	}

	if err := h.verifyWebhookHMACAndReplay(c, tenantID, nodeID, rawBody); err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": err.Error(), "data": nil})
		return
	}

	nowStr := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05")
	hb := cachedEdgeHeartbeat{
		NodeID:          nodeID,
		LastHeartbeatAt: nowStr,
		Telemetry:       telemetry,
	}
	if b, err := json.Marshal(hb); err == nil && h.cache != nil {
		h.cache.SetMemory("surv:edge_hb:"+nodeID, string(b), survEdgeHeartbeatTTL)
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"ok":              true,
			"nodeId":          nodeID,
			"lastHeartbeatAt": nowStr,
			"ttlSeconds":      int(survEdgeHeartbeatTTL.Seconds()),
		},
	})
}

// --- Internal Helpers ---

func (h *SurveillanceHandler) verifyWebhookHMACAndReplay(c *gin.Context, tenantID int64, nodeID string, rawBody []byte) error {
	tsStr := strings.TrimSpace(c.GetHeader("X-YW-Timestamp"))
	nonce := strings.TrimSpace(c.GetHeader("X-YW-Nonce"))
	sig := strings.TrimSpace(c.GetHeader("X-YW-Signature"))

	secret := h.resolveWebhookSecret(c.Request.Context(), tenantID, nodeID)
	if err := survAdapter.VerifyEdgeWebhookSignature(secret, tsStr, nonce, rawBody, sig, time.Now()); err != nil {
		return err
	}
	if h.cache != nil {
		replayKey := fmt.Sprintf("surv:wh_nonce:%d:%s:%s", tenantID, nodeID, nonce)
		if !h.cache.SetNXMemory(replayKey, "1", survReplayNonceTTL) {
			return errors.New("webhook replay nonce rejected")
		}
	}
	return nil
}

func (h *SurveillanceHandler) resolveWebhookSecret(ctx context.Context, tenantID int64, nodeID string) string {
	var enc string
	if strings.TrimSpace(nodeID) != "" {
		_ = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT COALESCE(webhook_secret_enc, '') FROM surveillance_edge_node
			WHERE tenant_id = ? AND node_id = ? AND deleted = 0 LIMIT 1`, tenantID, strings.TrimSpace(nodeID)).Scan(&enc)
		if plain := hikvision.DecryptSecretHex(enc); plain != "" {
			return plain
		}
	}
	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT COALESCE(webhook_secret_enc, '') FROM surveillance_provider_config
		WHERE tenant_id = ? AND deleted = 0 AND status = 0 AND webhook_secret_enc != ''
		ORDER BY is_default DESC, id ASC LIMIT 1`, tenantID).Scan(&enc)
	return hikvision.DecryptSecretHex(enc)
}

func (h *SurveillanceHandler) enqueueAIAlert(task aiAlertDispatchTask) {
	select {
	case h.aiAlertCh <- task:
	default:
		log.Printf("[WARN] Surveillance AI alert channel full (cap=%d), dropping async dispatch for alertId=%d", survAlertQueueCap, task.Alert.ID)
	}
}

func (h *SurveillanceHandler) readCameraOnlineFromCache(cameraIndexCode string) (int, string) {
	if h.cache == nil || strings.TrimSpace(cameraIndexCode) == "" {
		return -1, ""
	}
	raw, ok := h.cache.GetMemory("surv:cam_online:" + strings.TrimSpace(cameraIndexCode))
	if !ok {
		return -1, ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "1" {
		return 1, ""
	}
	if trimmed == "0" {
		return 0, ""
	}
	var st cachedOnlineState
	if err := json.Unmarshal([]byte(trimmed), &st); err == nil {
		return st.Status, st.CheckedAt
	}
	return -1, ""
}

func (h *SurveillanceHandler) writeCameraOnlineToCache(cameraIndexCode string, status int, checkedAt string) {
	if h.cache == nil || strings.TrimSpace(cameraIndexCode) == "" {
		return
	}
	b, err := json.Marshal(cachedOnlineState{Status: status, CheckedAt: checkedAt})
	if err != nil {
		return
	}
	h.cache.SetMemory("surv:cam_online:"+strings.TrimSpace(cameraIndexCode), string(b), survOnlineCacheTTL)
}

func (h *SurveillanceHandler) readNVROnlineFromCache(nvrCode string) (int, string) {
	if h.cache == nil || strings.TrimSpace(nvrCode) == "" {
		return -1, ""
	}
	raw, ok := h.cache.GetMemory("surv:nvr_online:" + strings.TrimSpace(nvrCode))
	if !ok {
		return -1, ""
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "1" {
		return 1, ""
	}
	if trimmed == "0" {
		return 0, ""
	}
	var st cachedOnlineState
	if err := json.Unmarshal([]byte(trimmed), &st); err == nil {
		return st.Status, st.CheckedAt
	}
	return -1, ""
}

func (h *SurveillanceHandler) writeNVROnlineToCache(nvrCode string, status int, checkedAt string) {
	if h.cache == nil || strings.TrimSpace(nvrCode) == "" {
		return
	}
	b, err := json.Marshal(cachedOnlineState{Status: status, CheckedAt: checkedAt})
	if err != nil {
		return
	}
	h.cache.SetMemory("surv:nvr_online:"+strings.TrimSpace(nvrCode), string(b), survOnlineCacheTTL)
}

func rollupCameraTreeCounts(node *domain.CameraTreeNode) (int, int) {
	if node == nil {
		return 0, 0
	}
	if node.NodeType == "camera" {
		return node.TotalCount, node.OnlineCount
	}
	total, online := 0, 0
	kept := node.Children[:0]
	for _, child := range node.Children {
		ct, co := rollupCameraTreeCounts(child)
		if ct > 0 {
			kept = append(kept, child)
			total += ct
			online += co
		}
	}
	node.Children = kept
	node.TotalCount = total
	node.OnlineCount = online
	return total, online
}

func (h *SurveillanceHandler) readEdgeHeartbeatFromCache(nodeID string) (bool, string, map[string]any) {
	if h.cache == nil || strings.TrimSpace(nodeID) == "" {
		return false, "", nil
	}
	raw, ok := h.cache.GetMemory("surv:edge_hb:" + strings.TrimSpace(nodeID))
	if !ok {
		return false, "", nil
	}
	var hb cachedEdgeHeartbeat
	if err := json.Unmarshal([]byte(raw), &hb); err != nil {
		return true, "", nil
	}
	return true, hb.LastHeartbeatAt, hb.Telemetry
}

func (h *SurveillanceHandler) resolveDefaultProviderID(ctx context.Context, tenantID int64) int64 {
	var id int64
	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT id FROM surveillance_provider_config
		WHERE tenant_id = ? AND deleted = 0 AND status = 0
		ORDER BY is_default DESC, id ASC LIMIT 1`, tenantID).Scan(&id)
	if id <= 0 {
		id = 1
	}
	return id
}

func (h *SurveillanceHandler) getProviderConfigByID(ctx context.Context, tenantID, id int64) (domain.ProviderConfig, error) {
	row := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT id, provider_code, provider_name, factory_code, api_base_url, public_wss_url,
			app_key, app_secret_enc, webhook_secret_enc, extra_config_json, is_default, status, remark, create_time, update_time
		FROM surveillance_provider_config
		WHERE id = ? AND tenant_id = ? AND deleted = 0`, id, tenantID)
	return scanProviderRow(row)
}

func (h *SurveillanceHandler) buildProviderByID(ctx context.Context, tenantID, id int64) (domain.ProviderConfig, domain.SurveillanceProvider, error) {
	if id <= 0 {
		id = h.resolveDefaultProviderID(ctx, tenantID)
	}
	cfg, err := h.getProviderConfigByID(ctx, tenantID, id)
	if err != nil {
		return domain.ProviderConfig{}, nil, errors.New("未找到可用的视频平台配置")
	}
	plainSecret := hikvision.DecryptSecretHex(cfg.AppSecretEnc)
	plainWebhookSecret := hikvision.DecryptSecretHex(cfg.WebhookSecretEnc)
	provider, err := survAdapter.NewProviderWithSecrets(cfg, plainSecret, plainWebhookSecret)
	if err != nil {
		return cfg, nil, err
	}
	return cfg, provider, nil
}

func (h *SurveillanceHandler) lookupCameraMeta(ctx context.Context, tenantID, reqProviderID int64, camCode string) (int64, string, string) {
	var dbPID int64
	var camName, override string
	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT provider_id, camera_name, stream_url_override
		FROM surveillance_camera
		WHERE tenant_id = ? AND camera_index_code = ? AND deleted = 0
		ORDER BY id ASC LIMIT 1`, tenantID, strings.TrimSpace(camCode)).Scan(&dbPID, &camName, &override)
	pid := reqProviderID
	if pid <= 0 {
		pid = dbPID
	}
	if pid <= 0 {
		pid = h.resolveDefaultProviderID(ctx, tenantID)
	}
	return pid, camName, override
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProviderRow(row rowScanner) (domain.ProviderConfig, error) {
	var item domain.ProviderConfig
	var isDef int
	err := row.Scan(
		&item.ID, &item.ProviderCode, &item.ProviderName, &item.FactoryCode,
		&item.APIBaseURL, &item.PublicWSSURL, &item.AppKey, &item.AppSecretEnc,
		&item.WebhookSecretEnc, &item.ExtraConfigJSON, &isDef, &item.Status,
		&item.Remark, &item.CreateTime, &item.UpdateTime,
	)
	if err != nil {
		return item, err
	}
	item.IsDefault = isDef == 1
	if plain := hikvision.DecryptSecretHex(item.AppSecretEnc); plain != "" {
		item.HasAppSecret = true
		item.AppSecretMasked = maskSecretValue(plain)
	}
	if plain := hikvision.DecryptSecretHex(item.WebhookSecretEnc); plain != "" {
		item.HasWebhookSecret = true
		item.WebhookSecretMasked = maskSecretValue(plain)
	}
	return item, nil
}

func scanCameraRow(row rowScanner) (domain.Camera, error) {
	var cam domain.Camera
	var ptzInt, enabledInt int
	err := row.Scan(
		&cam.ID, &cam.ProviderID, &cam.NVRID, &cam.NVRCode, &cam.FactoryCode,
		&cam.RegionCode, &cam.RegionName, &cam.CameraIndexCode, &cam.CameraName,
		&cam.ChannelNo, &cam.Capability, &ptzInt, &cam.StreamURLOverride,
		&cam.InstallLocation, &enabledInt, &cam.Sort, &cam.Remark,
		&cam.CreateTime, &cam.UpdateTime,
	)
	if err != nil {
		return cam, err
	}
	cam.PTZSupported = ptzInt == 1
	cam.Enabled = enabledInt == 1
	return cam, nil
}

func scanAIRuleRow(row rowScanner) (domain.AIRule, error) {
	var r domain.AIRule
	var vlmInt, enabledInt int
	err := row.Scan(
		&r.ID, &r.RuleCode, &r.RuleName, &r.RuleType, &r.AlertLevel, &r.FactoryCode,
		&r.CameraIndexCode, &r.ScheduleMode, &r.CooldownSeconds, &r.ConfidenceThreshold,
		&vlmInt, &r.VLMPrompt, &r.ROIPolygonJSON, &r.FeishuWebhookEnc,
		&r.TriggerMode, &r.ISCEventTypesJSON, &r.PatrolIntervalMin,
		&r.TargetCameraCodesJSON, &r.TargetRegionCodesJSON, &r.CustomScheduleJSON,
		&enabledInt, &r.Remark, &r.CreateTime, &r.UpdateTime,
	)
	if err != nil {
		return r, err
	}
	r.VLMVerifyEnabled = vlmInt == 1
	r.Enabled = enabledInt == 1
	if r.TriggerMode == "" {
		r.TriggerMode = "EDGE_GPU"
	}
	if r.ISCEventTypesJSON == "" {
		r.ISCEventTypesJSON = "[]"
	}
	if r.TargetCameraCodesJSON == "" {
		r.TargetCameraCodesJSON = "[]"
	}
	if r.TargetRegionCodesJSON == "" {
		r.TargetRegionCodesJSON = "[]"
	}
	if r.PatrolIntervalMin <= 0 {
		r.PatrolIntervalMin = 10
	}
	if plain := hikvision.DecryptSecretHex(r.FeishuWebhookEnc); plain != "" {
		r.HasFeishuWebhook = true
		r.FeishuWebhookMasked = maskWebhookURL(plain)
	}
	return r, nil
}

func scanAIAlertRow(row rowScanner) (domain.AIAlert, error) {
	var a domain.AIAlert
	var backfillInt, vlmInt, feishuInt int
	err := row.Scan(
		&a.ID, &a.SourceType, &a.ExternalEventID, &a.FactoryCode, &a.CameraIndexCode,
		&a.CameraName, &a.RuleID, &a.RuleType, &a.RuleName, &a.AlertLevel, &a.AlertTime,
		&backfillInt, &a.StreamSource, &a.YOLOConfidence, &vlmInt, &a.VLMModel,
		&a.VLMConfidence, &a.VLMReason, &a.SnapshotURL, &a.ThumbURL, &a.ClipURL,
		&a.RawPayloadJSON, &a.ReviewStatus, &a.ReviewNote, &a.ReviewedBy, &a.ReviewedAt,
		&feishuInt, &a.CreateTime,
	)
	if err != nil {
		return a, err
	}
	a.IsBackfill = backfillInt == 1
	a.VLMVerified = vlmInt == 1
	a.FeishuNotified = feishuInt == 1
	return a, nil
}

func scanEdgeNodeRow(row rowScanner) (domain.EdgeNode, error) {
	var n domain.EdgeNode
	err := row.Scan(
		&n.ID, &n.NodeID, &n.NodeName, &n.FactoryCode, &n.NodeType, &n.GPUModel,
		&n.VRAMGB, &n.HostIP, &n.WebhookSecretEnc, &n.Status, &n.Remark,
		&n.CreateTime, &n.UpdateTime,
	)
	if err != nil {
		return n, err
	}
	if plain := hikvision.DecryptSecretHex(n.WebhookSecretEnc); plain != "" {
		n.HasWebhookSecret = true
		n.WebhookSecretMasked = maskSecretValue(plain)
	}
	return n, nil
}

func resolveEncryptedSecret(incoming, existingEnc string, isUpdate bool) (string, error) {
	trimmed := strings.TrimSpace(incoming)
	if isUpdate && (trimmed == "" || strings.Contains(trimmed, "****")) {
		return existingEnc, nil
	}
	if trimmed == "" {
		return "", nil
	}
	return hikvision.EncryptSecretHex(trimmed)
}

func maskSecretValue(plain string) string {
	p := strings.TrimSpace(plain)
	if p == "" {
		return ""
	}
	if len(p) <= 6 {
		return "****"
	}
	return p[:3] + "****" + p[len(p)-3:]
}

func normalizeSurvFactoryCode(raw, fallback string) string {
	u := strings.ToUpper(strings.TrimSpace(raw))
	switch {
	case u == "ALL" || strings.Contains(raw, "全部"):
		return "ALL"
	case u == "AOTOU" || strings.Contains(raw, "鳌头"):
		return "AOTOU"
	case u == "XINHE" || strings.Contains(raw, "新和"):
		return "XINHE"
	case u != "":
		return u
	default:
		return fallback
	}
}

func validateHTTPURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	s := strings.ToLower(u.Scheme)
	if (s != "http" && s != "https") || strings.TrimSpace(u.Host) == "" {
		return errors.New("must use http or https with valid host")
	}
	return nil
}

func validateStreamBaseURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	s := strings.ToLower(u.Scheme)
	if (s != "ws" && s != "wss" && s != "http" && s != "https") || strings.TrimSpace(u.Host) == "" {
		return errors.New("must use ws/wss/http/https with valid host")
	}
	return nil
}

func parseIDParam(c *gin.Context) (int64, bool) {
	raw := strings.TrimSpace(c.Query("id"))
	if raw == "" {
		var body struct {
			ID int64 `json:"id"`
		}
		if err := c.ShouldBindJSON(&body); err == nil && body.ID > 0 {
			return body.ID, true
		}
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

func parseSurvTime(raw string) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, errors.New("empty time")
	}
	loc := db.ShanghaiLoc()
	layouts := []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
	}
	for _, layout := range layouts {
		if layout == time.RFC3339 {
			if t, err := time.Parse(layout, trimmed); err == nil {
				return t.In(loc), nil
			}
		} else {
			if t, err := time.ParseInLocation(layout, trimmed, loc); err == nil {
				return t, nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("unsupported time format: %s", trimmed)
}

func readBoundedBody(c *gin.Context, maxBytes int64) ([]byte, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
	return io.ReadAll(c.Request.Body)
}

func getOperatorName(c *gin.Context) string {
	if u := strings.TrimSpace(c.GetString("username")); u != "" {
		return u
	}
	return "admin"
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func strFromAny(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func randomShortHex(nBytes int) string {
	if nBytes <= 0 {
		nBytes = 4
	}
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}
