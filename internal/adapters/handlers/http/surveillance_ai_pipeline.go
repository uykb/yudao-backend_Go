package http

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/hikvision"
	survAdapter "yw-attendance-engine/internal/adapters/surveillance"
	domain "yw-attendance-engine/internal/domain/surveillance"
)

const (
	defaultPublicBaseURL         = "https://crm.gzyaowei.cn"
	defaultISCRelayDest          = "http://192.168.8.111:18080/isc-event"
	survISCEventInlineMaxBody    = 1 << 20 // 1 MiB (allows optional base64-encoded JPEG <= 512 KiB raw)
	survVLMNegCooldownDefaultSec = 90
	survVLMNegCooldownMaxSec     = 120
	survInlineSnapMinBytes       = 4096
	survInlineSnapMaxBytes       = 512 << 10
	survVLMBudgetCacheTTL        = 36 * time.Hour
	survISCStatsCacheTTL         = 36 * time.Hour
	survPatrolLastTTL            = 7 * 24 * time.Hour
)

type iscEventTask struct {
	TenantID          int64
	ProviderID        int64
	EventID           string
	SrcIndex          string
	SrcName           string
	EventType         int
	HappenTime        string
	PicURI            string
	InlineSnapshot    []byte
	InlineContentType string
	RawJSON           string
}

type iscRuntimeCounters struct {
	ReceivedToday    int    `json:"receivedToday"`
	VLMFilteredToday int    `json:"vlmFilteredToday"`
	ConfirmedToday   int    `json:"confirmedToday"`
	LastEventAt      string `json:"lastEventAt"`
}

func (h *SurveillanceHandler) saveSnapshotBytes(ctx context.Context, cameraCode string, data []byte, contentType, operator, fallbackHost string) (string, error) {
	ext := snapshotExtFromContentType(contentType)
	if strings.TrimSpace(contentType) == "" {
		contentType = "image/jpeg"
	}
	storedName := fmt.Sprintf("snap_%s_%s%s", time.Now().In(db.ShanghaiLoc()).Format("20060102150405"), randomShortHex(8), ext)
	dir := h.uploadBaseDir()
	if err := os.MkdirAll(dir, 0750); err != nil {
		return "", err
	}
	dstPath := filepath.Join(dir, storedName)
	if err := os.WriteFile(dstPath, data, 0640); err != nil {
		return "", err
	}

	relPath := "/admin-api/infra/file/static/" + storedName
	fileURL := relPath
	if pub := strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")), "/"); pub != "" {
		fileURL = pub + relPath
	} else if strings.TrimSpace(fallbackHost) != "" {
		fileURL = strings.TrimRight(strings.TrimSpace(fallbackHost), "/") + relPath
	} else {
		fileURL = defaultPublicBaseURL + relPath
	}

	if h.store != nil {
		origName := fmt.Sprintf("snapshot_%s%s", cameraCode, ext)
		if _, err := h.store.ExecWrite(ctx, `
			INSERT INTO infra_file (config_id, name, path, url, type, size, creator, deleted)
			VALUES (0, ?, ?, ?, ?, ?, ?, 0)`,
			origName, storedName, fileURL, contentType, int64(len(data)), operator); err != nil {
			_ = os.Remove(dstPath)
			return "", err
		}
	}
	return fileURL, nil
}

func parseStringArrayJSON(raw string) []string {
	var list []string
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	seen := make(map[string]struct{}, len(list))
	for _, s := range list {
		c := strings.TrimSpace(s)
		if c == "" {
			continue
		}
		if _, dup := seen[c]; !dup {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	return out
}

func parseIntArrayJSON(raw string) []int {
	var list []int
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	out := make([]int, 0, len(list))
	seen := make(map[int]struct{}, len(list))
	for _, v := range list {
		if _, dup := seen[v]; !dup {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

func containsInt(list []int, target int) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

func parseHHMMMinutes(s string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 2 {
		return 0, false
	}
	hh, err1 := strconv.Atoi(parts[0])
	mm, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

func isRuleActiveAt(rule domain.AIRule, shNow time.Time) bool {
	if !rule.Enabled {
		return false
	}
	mins := shNow.Hour()*60 + shNow.Minute()
	switch strings.ToUpper(strings.TrimSpace(rule.ScheduleMode)) {
	case "", "ALL_DAY":
		return true
	case "DAY_SHIFT":
		return mins >= 8*60 && mins < 20*60
	case "NIGHT_SHIFT":
		return mins >= 20*60 || mins < 8*60
	case "CUSTOM":
		if strings.TrimSpace(rule.CustomScheduleJSON) == "" {
			return true
		}
		var cfg struct {
			Start    string `json:"start"`
			End      string `json:"end"`
			Weekdays []int  `json:"weekdays"`
		}
		if err := json.Unmarshal([]byte(rule.CustomScheduleJSON), &cfg); err != nil {
			return true
		}
		if len(cfg.Weekdays) > 0 {
			wd := int(shNow.Weekday())
			if wd == 0 {
				wd = 7 // ISO 1=Mon..7=Sun
			}
			if !containsInt(cfg.Weekdays, wd) {
				return false
			}
		}
		startMin, ok1 := parseHHMMMinutes(cfg.Start)
		endMin, ok2 := parseHHMMMinutes(cfg.End)
		if !ok1 || !ok2 || startMin == endMin {
			return true
		}
		if startMin < endMin {
			return mins >= startMin && mins < endMin
		}
		return mins >= startMin || mins < endMin
	default:
		return true
	}
}

func (h *SurveillanceHandler) vlmBudgetKey(tenantID int64, role string) string {
	day := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02")
	r := strings.ToUpper(strings.TrimSpace(role))
	if r == "" {
		r = "PRIMARY"
	}
	return fmt.Sprintf("surv:vlm:calls:%d:%s:%s", tenantID, r, day)
}

func (h *SurveillanceHandler) getVLMTodayCalls(tenantID int64, role string) int {
	if h.cache == nil {
		return 0
	}
	raw, ok := h.cache.GetMemory(h.vlmBudgetKey(tenantID, role))
	if !ok {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(raw))
	return n
}

func (h *SurveillanceHandler) hasRemainingVLMBudget(tenantID int64, role string, limit int) bool {
	return limit <= 0 || h.getVLMTodayCalls(tenantID, role) < limit
}

func (h *SurveillanceHandler) vlmNegCooldownKey(tenantID, ruleID int64, camCode string) string {
	return fmt.Sprintf("surv:vlm:neg_cool:%d:%d:%s", tenantID, ruleID, camCode)
}

func (h *SurveillanceHandler) isInVLMNegativeCooldown(tenantID, ruleID int64, camCode string) bool {
	if h.cache == nil {
		return false
	}
	_, exists := h.cache.GetMemory(h.vlmNegCooldownKey(tenantID, ruleID, camCode))
	return exists
}

func (h *SurveillanceHandler) claimVLMNegativeCooldown(tenantID, ruleID int64, camCode string, ruleCooldownSec int) {
	if h.cache == nil {
		return
	}
	sec := survVLMNegCooldownDefaultSec
	if ruleCooldownSec > 0 && ruleCooldownSec < survVLMNegCooldownDefaultSec {
		sec = ruleCooldownSec
	}
	if sec > survVLMNegCooldownMaxSec {
		sec = survVLMNegCooldownMaxSec
	}
	h.cache.SetMemory(h.vlmNegCooldownKey(tenantID, ruleID, camCode), "1", time.Duration(sec)*time.Second)
}

func (h *SurveillanceHandler) tryConsumeVLMBudget(tenantID int64, role string, limit int) (int, bool) {
	if h.cache == nil {
		return 0, true
	}
	h.vlmMu.Lock()
	defer h.vlmMu.Unlock()
	key := h.vlmBudgetKey(tenantID, role)
	cur := 0
	if raw, ok := h.cache.GetMemory(key); ok {
		cur, _ = strconv.Atoi(strings.TrimSpace(raw))
	}
	if limit > 0 && cur >= limit {
		return cur, false
	}
	next := cur + 1
	h.cache.SetMemory(key, strconv.Itoa(next), survVLMBudgetCacheTTL)
	return next, true
}

func (h *SurveillanceHandler) iscStatsKey(tenantID, providerID int64) string {
	day := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02")
	return fmt.Sprintf("surv:isc:stats:%d:%d:%s", tenantID, providerID, day)
}

func (h *SurveillanceHandler) getISCRuntimeCounters(tenantID, providerID int64) iscRuntimeCounters {
	var c iscRuntimeCounters
	if h.cache == nil {
		return c
	}
	if raw, ok := h.cache.GetMemory(h.iscStatsKey(tenantID, providerID)); ok {
		_ = json.Unmarshal([]byte(raw), &c)
	}
	return c
}

func (h *SurveillanceHandler) bumpISCRuntimeCounters(tenantID, providerID int64, receivedDelta, filteredDelta, confirmedDelta int, lastEventAt string) {
	if h.cache == nil {
		return
	}
	h.vlmMu.Lock()
	defer h.vlmMu.Unlock()
	key := h.iscStatsKey(tenantID, providerID)
	var c iscRuntimeCounters
	if raw, ok := h.cache.GetMemory(key); ok {
		_ = json.Unmarshal([]byte(raw), &c)
	}
	c.ReceivedToday += receivedDelta
	c.VLMFilteredToday += filteredDelta
	c.ConfirmedToday += confirmedDelta
	if lastEventAt != "" {
		c.LastEventAt = lastEventAt
	}
	if b, err := json.Marshal(c); err == nil {
		h.cache.SetMemory(key, string(b), survISCStatsCacheTTL)
	}
}

func (h *SurveillanceHandler) hydrateHybridOverviewStats(ctx context.Context, tenantID int64, stats *domain.OverviewStats) {
	if h.store == nil || h.store.ReadDB == nil {
		return
	}
	var model string
	var dailyLimit int
	err := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT model_name, daily_call_limit
		FROM surveillance_vlm_config
		WHERE tenant_id = ? AND deleted = 0 AND enabled = 1 AND role = 'PRIMARY' AND api_key_enc != ''
		ORDER BY id ASC LIMIT 1`, tenantID).Scan(&model, &dailyLimit)
	if err == nil && strings.TrimSpace(model) != "" {
		stats.VLMEnabled = true
		stats.VLMModel = model
		stats.VLMDailyLimit = dailyLimit
		stats.VLMTodayCalls = h.getVLMTodayCalls(tenantID, "PRIMARY")
	}

	var activeSubs int
	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM surveillance_isc_subscription
		WHERE tenant_id = ? AND deleted = 0 AND status = 1`, tenantID).Scan(&activeSubs)
	stats.ISCSubActive = activeSubs > 0
}

func scanVLMConfigRow(row rowScanner) (domain.VLMConfig, error) {
	var item domain.VLMConfig
	var disableThinkInt, enabledInt int
	err := row.Scan(
		&item.ID, &item.ProviderCode, &item.ProviderName, &item.Role,
		&item.APIBaseURL, &item.ModelName, &item.APIKeyEnc,
		&item.MediaResolution, &disableThinkInt, &item.TimeoutSec,
		&item.MaxConcurrency, &item.MaxSnapshotKB, &item.DailyCallLimit,
		&enabledInt, &item.Remark, &item.CreateTime, &item.UpdateTime,
	)
	if err != nil {
		return item, err
	}
	item.DisableThinking = disableThinkInt == 1
	item.Enabled = enabledInt == 1
	if plain := hikvision.DecryptSecretHex(item.APIKeyEnc); plain != "" {
		item.HasAPIKey = true
		item.APIKeyMasked = maskSecretValue(plain)
	}
	return item, nil
}

func (h *SurveillanceHandler) loadActiveVLMConfig(ctx context.Context, tenantID int64, role string) (domain.VLMConfig, string, error) {
	row := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT id, provider_code, provider_name, role, api_base_url, model_name, api_key_enc,
			media_resolution, disable_thinking, timeout_sec, max_concurrency, max_snapshot_kb,
			daily_call_limit, enabled, remark, create_time, update_time
		FROM surveillance_vlm_config
		WHERE tenant_id = ? AND deleted = 0 AND enabled = 1 AND role = ?
		ORDER BY id ASC LIMIT 1`, tenantID, role)
	cfg, err := scanVLMConfigRow(row)
	if err != nil {
		return cfg, "", err
	}
	plain := hikvision.DecryptSecretHex(cfg.APIKeyEnc)
	if strings.TrimSpace(plain) == "" {
		return cfg, "", errors.New("VLM API key is empty")
	}
	return cfg, plain, nil
}

func (h *SurveillanceHandler) loadEnabledAIRules(ctx context.Context, tenantID int64) ([]domain.AIRule, error) {
	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT id, rule_code, rule_name, rule_type, alert_level, factory_code, camera_index_code,
			schedule_mode, cooldown_seconds, confidence_threshold, vlm_verify_enabled, vlm_prompt,
			roi_polygon_json, feishu_webhook_enc, trigger_mode, isc_event_types_json,
			patrol_interval_min, target_camera_codes_json, target_region_codes_json, custom_schedule_json,
			enabled, remark, create_time, update_time
		FROM surveillance_ai_rule
		WHERE tenant_id = ? AND deleted = 0 AND enabled = 1
		ORDER BY id ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []domain.AIRule
	for rows.Next() {
		r, scanErr := scanAIRuleRow(rows)
		if scanErr == nil {
			list = append(list, r)
		}
	}
	return list, nil
}

type targetCameraMeta struct {
	ProviderID      int64
	CameraIndexCode string
	CameraName      string
	FactoryCode     string
	RegionCode      string
}

func (h *SurveillanceHandler) resolveRuleTargetCameras(ctx context.Context, tenantID int64, rule domain.AIRule) []targetCameraMeta {
	camCodes := parseStringArrayJSON(rule.TargetCameraCodesJSON)
	if single := strings.TrimSpace(rule.CameraIndexCode); single != "" {
		found := false
		for _, c := range camCodes {
			if c == single {
				found = true
				break
			}
		}
		if !found {
			camCodes = append(camCodes, single)
		}
	}
	regionCodes := parseStringArrayJSON(rule.TargetRegionCodesJSON)
	if len(camCodes) == 0 && len(regionCodes) == 0 {
		return nil
	}

	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT provider_id, camera_index_code, camera_name, factory_code, region_code
		FROM surveillance_camera
		WHERE tenant_id = ? AND deleted = 0 AND enabled = 1`, tenantID)
	if err != nil {
		return nil
	}
	defer rows.Close()

	camSet := make(map[string]struct{}, len(camCodes))
	for _, c := range camCodes {
		camSet[c] = struct{}{}
	}
	regSet := make(map[string]struct{}, len(regionCodes))
	for _, rc := range regionCodes {
		regSet[rc] = struct{}{}
	}

	var out []targetCameraMeta
	seen := make(map[string]struct{})
	for rows.Next() {
		var m targetCameraMeta
		if rows.Scan(&m.ProviderID, &m.CameraIndexCode, &m.CameraName, &m.FactoryCode, &m.RegionCode) != nil {
			continue
		}
		_, hitCam := camSet[m.CameraIndexCode]
		_, hitReg := regSet[m.RegionCode]
		if !hitCam && !hitReg {
			continue
		}
		if _, dup := seen[m.CameraIndexCode]; !dup {
			seen[m.CameraIndexCode] = struct{}{}
			out = append(out, m)
		}
	}
	return out
}

func (h *SurveillanceHandler) runVLMWithOptionalTier2(ctx context.Context, tenantID int64, primaryCfg domain.VLMConfig, primaryKey string, imgBytes []byte, contentType, prompt string) (*domain.VLMVerdict, *domain.VLMVerdict, error) {
	if _, ok := h.tryConsumeVLMBudget(tenantID, "PRIMARY", primaryCfg.DailyCallLimit); !ok {
		return nil, nil, fmt.Errorf("今日主 VLM 调用已达上限 (%d)", primaryCfg.DailyCallLimit)
	}
	cli, err := survAdapter.NewVLMClient(primaryCfg, primaryKey)
	if err != nil {
		return nil, nil, err
	}
	verdict, err := cli.InspectImage(ctx, imgBytes, contentType, prompt)
	if err != nil {
		return nil, nil, err
	}
	if !verdict.Violation {
		return verdict, nil, nil
	}

	// Optional Tier-2 verifier runs ONLY on positive hits to minimize spend & eliminate false alarms.
	t2Cfg, t2Key, t2Err := h.loadActiveVLMConfig(ctx, tenantID, "TIER2_VERIFIER")
	if t2Err != nil {
		return verdict, nil, nil
	}
	if _, ok := h.tryConsumeVLMBudget(tenantID, "TIER2_VERIFIER", t2Cfg.DailyCallLimit); !ok {
		return verdict, nil, nil
	}
	t2Cli, err := survAdapter.NewVLMClient(t2Cfg, t2Key)
	if err != nil {
		return verdict, nil, nil
	}
	t2Verdict, err := t2Cli.InspectImage(ctx, imgBytes, contentType, prompt)
	if err != nil {
		log.Printf("[WARN] Surveillance Tier-2 VLM verify failed (falling back to primary): %v", err)
		return verdict, nil, nil
	}
	return verdict, t2Verdict, nil
}

func (h *SurveillanceHandler) isInCooldown(tenantID int64, ruleID int64, camCode string) bool {
	if h.cache == nil {
		return false
	}
	key := fmt.Sprintf("surv:cooldown:%d:%d:%s", tenantID, ruleID, camCode)
	_, exists := h.cache.GetMemory(key)
	return exists
}

func (h *SurveillanceHandler) resolveRuleFeishuWebhook(ctx context.Context, tenantID, ruleID int64) string {
	if h.store == nil || ruleID <= 0 {
		return ""
	}
	var enc string
	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT COALESCE(feishu_webhook_enc, '') FROM surveillance_ai_rule
		WHERE id = ? AND tenant_id = ? AND deleted = 0`, ruleID, tenantID).Scan(&enc)
	return hikvision.DecryptSecretHex(enc)
}

func (h *SurveillanceHandler) claimCooldown(tenantID int64, ruleID int64, camCode string, cooldownSec int) bool {
	if h.cache == nil {
		return true
	}
	if cooldownSec <= 0 {
		cooldownSec = 300
	}
	key := fmt.Sprintf("surv:cooldown:%d:%d:%s", tenantID, ruleID, camCode)
	return h.cache.SetNXMemory(key, "1", time.Duration(cooldownSec)*time.Second)
}

func (h *SurveillanceHandler) commitConfirmedAIAlert(
	ctx context.Context,
	tenantID int64,
	sourceType, externalEventID string,
	cam targetCameraMeta,
	rule domain.AIRule,
	alertTime string,
	vlmVerified bool,
	vlmModel string,
	vlmConfidence float64,
	vlmReason string,
	imgBytes []byte,
	contentType string,
	rawPayloadJSON string,
	operator string,
) (int64, bool, error) {
	if externalEventID != "" {
		var existing int64
		if err := h.store.ReadDB.QueryRowContext(ctx, `
			SELECT id FROM surveillance_ai_alert
			WHERE tenant_id = ? AND source_type = ? AND external_event_id = ? AND deleted = 0`,
			tenantID, sourceType, externalEventID).Scan(&existing); err == nil && existing > 0 {
			return existing, false, nil
		}
	}
	if !h.claimCooldown(tenantID, rule.ID, cam.CameraIndexCode, rule.CooldownSeconds) {
		return 0, false, nil
	}

	snapURL := ""
	if len(imgBytes) > 0 {
		saved, saveErr := h.saveSnapshotBytes(ctx, cam.CameraIndexCode, imgBytes, contentType, operator, "")
		if saveErr != nil {
			log.Printf("[WARN] surveillance alert snapshot save failed (cam=%s): %v", cam.CameraIndexCode, saveErr)
		} else {
			snapURL = saved
		}
	}

	factoryCode := firstNonEmptyStr(cam.FactoryCode, rule.FactoryCode)
	if factoryCode == "" || factoryCode == "ALL" {
		factoryCode = "XINHE"
	}
	if strings.TrimSpace(alertTime) == "" {
		alertTime = time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05")
	}
	if strings.TrimSpace(rawPayloadJSON) == "" {
		rawPayloadJSON = "{}"
	}
	if externalEventID == "" {
		externalEventID = fmt.Sprintf("%s_%d_%s_%d", sourceType, rule.ID, cam.CameraIndexCode, time.Now().UnixMilli())
	}

	alertID, err := h.store.WriteQueryRowInt64(ctx, `
		INSERT INTO surveillance_ai_alert (
			source_type, external_event_id, factory_code, camera_index_code, camera_name,
			rule_id, rule_type, rule_name, alert_level, alert_time, is_backfill, stream_source,
			yolo_confidence, vlm_verified, vlm_model, vlm_confidence, vlm_reason,
			snapshot_url, thumb_url, clip_url, raw_payload_json, review_status,
			feishu_notified, tenant_id, creator, updater, deleted
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 'SUB', 0, ?, ?, ?, ?, ?, ?, '', ?, 0, 0, ?, ?, ?, 0)
		RETURNING id`,
		sourceType, externalEventID, factoryCode, cam.CameraIndexCode, firstNonEmptyStr(cam.CameraName, cam.CameraIndexCode),
		rule.ID, rule.RuleType, rule.RuleName, firstNonEmptyStr(rule.AlertLevel, "HIGH"), alertTime,
		boolToInt(vlmVerified), vlmModel, vlmConfidence, vlmReason,
		snapURL, snapURL, rawPayloadJSON, tenantID, operator, operator,
	)
	if err != nil {
		return 0, false, err
	}

	alert := domain.AIAlert{
		ID:              alertID,
		SourceType:      sourceType,
		ExternalEventID: externalEventID,
		FactoryCode:     factoryCode,
		CameraIndexCode: cam.CameraIndexCode,
		CameraName:      firstNonEmptyStr(cam.CameraName, cam.CameraIndexCode),
		RuleID:          rule.ID,
		RuleType:        rule.RuleType,
		RuleName:        rule.RuleName,
		AlertLevel:      firstNonEmptyStr(rule.AlertLevel, "HIGH"),
		AlertTime:       alertTime,
		StreamSource:    "SUB",
		VLMVerified:     vlmVerified,
		VLMModel:        vlmModel,
		VLMConfidence:   vlmConfidence,
		VLMReason:       vlmReason,
		SnapshotURL:     snapURL,
		ThumbURL:        snapURL,
		CreateTime:      alertTime,
	}
	webhookURL := h.resolveRuleFeishuWebhook(ctx, tenantID, rule.ID)
	h.enqueueAIAlert(aiAlertDispatchTask{
		TenantID:   tenantID,
		Alert:      alert,
		WebhookURL: webhookURL,
	})
	return alertID, true, nil
}

// --- VLM Config Admin APIs ---

func (h *SurveillanceHandler) ListVLMConfigs(c *gin.Context) {
	tenantID := getTenantID(c)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, provider_code, provider_name, role, api_base_url, model_name, api_key_enc,
			media_resolution, disable_thinking, timeout_sec, max_concurrency, max_snapshot_kb,
			daily_call_limit, enabled, remark, create_time, update_time
		FROM surveillance_vlm_config
		WHERE tenant_id = ? AND deleted = 0
		ORDER BY CASE WHEN role = 'PRIMARY' THEN 0 ELSE 1 END, id ASC`, tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]domain.VLMConfig, 0)
	for rows.Next() {
		item, scanErr := scanVLMConfigRow(rows)
		if scanErr == nil {
			item.TodayCalls = h.getVLMTodayCalls(tenantID, item.Role)
			list = append(list, item)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

func (h *SurveillanceHandler) SaveVLMConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID              int64  `json:"id"`
		ProviderCode    string `json:"providerCode"`
		ProviderName    string `json:"providerName"`
		Role            string `json:"role"`
		APIBaseURL      string `json:"apiBaseUrl"`
		ModelName       string `json:"modelName"`
		APIKey          string `json:"apiKey"`
		MediaResolution string `json:"mediaResolution"`
		DisableThinking bool   `json:"disableThinking"`
		TimeoutSec      int    `json:"timeoutSec"`
		MaxConcurrency  int    `json:"maxConcurrency"`
		MaxSnapshotKB   int    `json:"maxSnapshotKb"`
		DailyCallLimit  int    `json:"dailyCallLimit"`
		Enabled         bool   `json:"enabled"`
		Remark          string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}
	providerCode := strings.ToLower(strings.TrimSpace(req.ProviderCode))
	if providerCode == "" {
		providerCode = "gemini"
	}
	role := strings.ToUpper(strings.TrimSpace(req.Role))
	if role != "TIER2_VERIFIER" {
		role = "PRIMARY"
	}
	apiBase := strings.TrimRight(strings.TrimSpace(req.APIBaseURL), "/")
	if err := validateHTTPURL(apiBase); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "apiBaseUrl 格式非法: " + err.Error(), "data": nil})
		return
	}
	modelName := strings.TrimSpace(req.ModelName)
	if modelName == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "模型名称不能为空", "data": nil})
		return
	}
	mediaRes := strings.ToLower(strings.TrimSpace(req.MediaResolution))
	if mediaRes != "low" && mediaRes != "medium" && mediaRes != "high" {
		mediaRes = "medium"
	}
	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 || timeoutSec > 60 {
		timeoutSec = 20
	}
	maxConc := req.MaxConcurrency
	if maxConc <= 0 {
		maxConc = 2
	} else if maxConc > 2 {
		maxConc = 2 // Protect GOMEMLIMIT on AWS EC2
	}
	maxSnapKB := req.MaxSnapshotKB
	if maxSnapKB <= 0 {
		maxSnapKB = 1536
	} else if maxSnapKB > 4096 {
		maxSnapKB = 4096
	}
	dailyLimit := req.DailyCallLimit
	if dailyLimit <= 0 {
		dailyLimit = 1000
	}

	var apiKeyEnc string
	rawKey := strings.TrimSpace(req.APIKey)
	if req.ID > 0 && (rawKey == "" || strings.Contains(rawKey, "****")) {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COALESCE(api_key_enc, '') FROM surveillance_vlm_config
			WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.ID, tenantID).Scan(&apiKeyEnc)
	} else if rawKey != "" {
		enc, encErr := hikvision.EncryptSecretHex(rawKey)
		if encErr != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": encErr.Error(), "data": nil})
			return
		}
		apiKeyEnc = enc
	}

	operator := getOperatorName(c)
	var savedID int64
	err := h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		if req.Enabled {
			if _, err := tx.ExecContext(c.Request.Context(), `
				UPDATE surveillance_vlm_config SET enabled = 0, update_time = datetime('now', '+8 hours')
				WHERE tenant_id = ? AND role = ? AND deleted = 0 AND id != ?`, tenantID, role, req.ID); err != nil {
				return err
			}
		}
		if req.ID > 0 {
			res, err := tx.ExecContext(c.Request.Context(), `
				UPDATE surveillance_vlm_config
				SET provider_code = ?, provider_name = ?, role = ?, api_base_url = ?, model_name = ?,
					api_key_enc = ?, media_resolution = ?, disable_thinking = ?, timeout_sec = ?,
					max_concurrency = ?, max_snapshot_kb = ?, daily_call_limit = ?, enabled = ?,
					remark = ?, updater = ?, update_time = datetime('now', '+8 hours')
				WHERE id = ? AND tenant_id = ? AND deleted = 0`,
				providerCode, firstNonEmptyStr(strings.TrimSpace(req.ProviderName), modelName), role, apiBase, modelName,
				apiKeyEnc, mediaRes, boolToInt(req.DisableThinking), timeoutSec,
				maxConc, maxSnapKB, dailyLimit, boolToInt(req.Enabled),
				strings.TrimSpace(req.Remark), operator, req.ID, tenantID)
			if err != nil {
				return err
			}
			if aff, _ := res.RowsAffected(); aff == 0 {
				return errors.New("VLM 配置不存在")
			}
			savedID = req.ID
			return nil
		}
		res, err := tx.ExecContext(c.Request.Context(), `
			INSERT INTO surveillance_vlm_config (
				provider_code, provider_name, role, api_base_url, model_name, api_key_enc,
				media_resolution, disable_thinking, timeout_sec, max_concurrency, max_snapshot_kb,
				daily_call_limit, enabled, remark, tenant_id, creator, updater, deleted
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
			providerCode, firstNonEmptyStr(strings.TrimSpace(req.ProviderName), modelName), role, apiBase, modelName, apiKeyEnc,
			mediaRes, boolToInt(req.DisableThinking), timeoutSec, maxConc, maxSnapKB,
			dailyLimit, boolToInt(req.Enabled), strings.TrimSpace(req.Remark), tenantID, operator, operator)
		if err != nil {
			return err
		}
		savedID, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	row := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT id, provider_code, provider_name, role, api_base_url, model_name, api_key_enc,
			media_resolution, disable_thinking, timeout_sec, max_concurrency, max_snapshot_kb,
			daily_call_limit, enabled, remark, create_time, update_time
		FROM surveillance_vlm_config WHERE id = ? AND tenant_id = ?`, savedID, tenantID)
	saved, scanErr := scanVLMConfigRow(row)
	if scanErr != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": scanErr.Error(), "data": nil})
		return
	}
	saved.TodayCalls = h.getVLMTodayCalls(tenantID, saved.Role)
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": saved})
}

func (h *SurveillanceHandler) TestVLMConfig(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID int64 `json:"id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请指定有效的 VLM 配置 ID", "data": nil})
		return
	}
	row := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT id, provider_code, provider_name, role, api_base_url, model_name, api_key_enc,
			media_resolution, disable_thinking, timeout_sec, max_concurrency, max_snapshot_kb,
			daily_call_limit, enabled, remark, create_time, update_time
		FROM surveillance_vlm_config WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.ID, tenantID)
	cfg, err := scanVLMConfigRow(row)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "VLM 配置不存在", "data": nil})
		return
	}
	plain := hikvision.DecryptSecretHex(cfg.APIKeyEnc)
	if plain == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "尚未配置 API Key，请先填入并保存", "data": nil})
		return
	}
	cli, err := survAdapter.NewVLMClient(cfg, plain)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	verdict, err := cli.TestConnection(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": verdict})
}

// --- Live Rule Test-Run & Snapshot Self-Test ---

func (h *SurveillanceHandler) captureCameraBytes(ctx context.Context, tenantID int64, reqProviderID int64, camCode string) ([]byte, string, string, error) {
	return h.captureCameraBytesWithStream(ctx, tenantID, reqProviderID, camCode, -1)
}

func (h *SurveillanceHandler) captureCameraBytesWithStream(ctx context.Context, tenantID int64, reqProviderID int64, camCode string, streamType int) ([]byte, string, string, error) {
	pid, _, _ := h.lookupCameraMeta(ctx, tenantID, reqProviderID, camCode)
	_, provider, err := h.buildProviderByID(ctx, tenantID, pid)
	if err != nil {
		return nil, "", "", err
	}
	if sp, ok := provider.(domain.SurveillanceSnapshotBytesProvider); ok {
		return sp.CaptureSnapshotBytes(ctx, camCode, streamType)
	}
	snap, err := provider.CaptureSnapshot(ctx, camCode)
	if err != nil {
		return nil, "", "", err
	}
	ext, ok := provider.(domain.SurveillanceExtendedProvider)
	if !ok {
		return nil, "", snap.ImageURL, errors.New("当前平台不支持服务端抓拍下载代理")
	}
	data, ct, err := ext.DownloadSnapshotBytes(ctx, snap.ImageURL)
	if err != nil {
		return nil, "", snap.ImageURL, err
	}
	return data, ct, snap.ImageURL, nil
}

func (h *SurveillanceHandler) SnapshotSelfTest(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ProviderID      int64  `json:"providerId"`
		CameraIndexCode string `json:"cameraIndexCode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误", "data": nil})
		return
	}
	camCode := strings.TrimSpace(req.CameraIndexCode)
	if camCode == "" && req.ProviderID > 0 && h.store != nil {
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT camera_index_code FROM surveillance_camera
			WHERE tenant_id = ? AND provider_id = ? AND deleted = 0 AND enabled = 1
			ORDER BY sort ASC, id ASC LIMIT 1`, tenantID, req.ProviderID).Scan(&camCode)
	}
	if camCode == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请选择测试摄像头", "data": nil})
		return
	}
	pid, camName, _ := h.lookupCameraMeta(c.Request.Context(), tenantID, req.ProviderID, camCode)
	start := time.Now()
	imgBytes, ct, rawURL, err := h.captureCameraBytes(c.Request.Context(), tenantID, pid, camCode)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "抓图自检失败: " + err.Error(), "data": nil})
		return
	}
	fallbackHost := ""
	if c.Request.Host != "" {
		scheme := "http"
		if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		fallbackHost = scheme + "://" + c.Request.Host
	}
	proxiedURL, err := h.saveSnapshotBytes(c.Request.Context(), camCode, imgBytes, ct, getOperatorName(c), fallbackHost)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "抓图落盘失败: " + err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": domain.SnapshotSelfTestResult{
			ProviderID:      pid,
			CameraIndexCode: camCode,
			CameraName:      firstNonEmptyStr(camName, camCode),
			RawPicURL:       rawURL,
			ImageURL:        proxiedURL,
			Bytes:           len(imgBytes),
			ContentType:     ct,
			ElapsedMs:       time.Since(start).Milliseconds(),
		},
	})
}

func (h *SurveillanceHandler) TestRunAIRule(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		RuleID          int64  `json:"ruleId"`
		CameraIndexCode string `json:"cameraIndexCode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.RuleID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请指定有效的规则 ID", "data": nil})
		return
	}
	row := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT id, rule_code, rule_name, rule_type, alert_level, factory_code, camera_index_code,
			schedule_mode, cooldown_seconds, confidence_threshold, vlm_verify_enabled, vlm_prompt,
			roi_polygon_json, feishu_webhook_enc, trigger_mode, isc_event_types_json,
			patrol_interval_min, target_camera_codes_json, target_region_codes_json, custom_schedule_json,
			enabled, remark, create_time, update_time
		FROM surveillance_ai_rule WHERE id = ? AND tenant_id = ? AND deleted = 0`, req.RuleID, tenantID)
	rule, err := scanAIRuleRow(row)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "AI 规则不存在", "data": nil})
		return
	}
	camCode := strings.TrimSpace(req.CameraIndexCode)
	if camCode == "" {
		if cams := h.resolveRuleTargetCameras(c.Request.Context(), tenantID, rule); len(cams) > 0 {
			camCode = cams[0].CameraIndexCode
		}
	}
	if camCode == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请选择试跑摄像头", "data": nil})
		return
	}
	primaryCfg, primaryKey, err := h.loadActiveVLMConfig(c.Request.Context(), tenantID, "PRIMARY")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请先在「云端 VLM 配置」填入 API Key 并启用主模型", "data": nil})
		return
	}

	pid, camName, _ := h.lookupCameraMeta(c.Request.Context(), tenantID, 0, camCode)
	streamType := 1
	if strings.EqualFold(primaryCfg.MediaResolution, "high") {
		streamType = 0
	}
	capStart := time.Now()
	imgBytes, ct, _, err := h.captureCameraBytesWithStream(c.Request.Context(), tenantID, pid, camCode, streamType)
	capMs := time.Since(capStart).Milliseconds()
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "实时抓拍失败: " + err.Error(), "data": nil})
		return
	}

	fallbackHost := ""
	if c.Request.Host != "" {
		scheme := "http"
		if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		fallbackHost = scheme + "://" + c.Request.Host
	}
	snapURL, _ := h.saveSnapshotBytes(c.Request.Context(), camCode, imgBytes, ct, "test-run", fallbackHost)

	verdict, t2Verdict, err := h.runVLMWithOptionalTier2(c.Request.Context(), tenantID, primaryCfg, primaryKey, imgBytes, ct, rule.VLMPrompt)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "VLM 识别失败: " + err.Error(), "data": nil})
		return
	}
	finalVerdict := verdict
	if t2Verdict != nil {
		finalVerdict = t2Verdict
	}
	wouldTrigger := finalVerdict.Violation && finalVerdict.Confidence >= rule.ConfidenceThreshold
	msg := "试跑完成：未触发告警"
	if wouldTrigger {
		msg = "试跑完成：满足告警条件（试跑模式不推送飞书）"
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": domain.RuleTestRunResult{
			RuleID:          rule.ID,
			CameraIndexCode: camCode,
			CameraName:      firstNonEmptyStr(camName, camCode),
			SnapshotURL:     snapURL,
			SnapshotBytes:   len(imgBytes),
			ContentType:     ct,
			CaptureMs:       capMs,
			Verdict:         verdict,
			Tier2Verdict:    t2Verdict,
			WouldTrigger:    wouldTrigger,
			Threshold:       rule.ConfidenceThreshold,
			Message:         msg,
		},
	})
}

// --- iSC Event Subscription APIs & Webhook ---

func scanISCSubscriptionRow(row rowScanner) (domain.ISCSubscription, error) {
	var s domain.ISCSubscription
	err := row.Scan(
		&s.ID, &s.ProviderID, &s.EventDest, &s.SubType, &s.EventTypesJSON,
		&s.EventLvlJSON, &s.WebhookTokenEnc, &s.Status, &s.LastSyncAt, &s.LastError,
		&s.CreateTime, &s.UpdateTime,
	)
	if err != nil {
		return s, err
	}
	if plain := hikvision.DecryptSecretHex(s.WebhookTokenEnc); plain != "" {
		s.HasWebhookToken = true
		s.WebhookTokenMask = maskSecretValue(plain)
	}
	return s, nil
}

func (h *SurveillanceHandler) GetISCSubscriptionStatus(c *gin.Context) {
	tenantID := getTenantID(c)
	pid, _ := strconv.ParseInt(strings.TrimSpace(c.Query("providerId")), 10, 64)
	if pid <= 0 {
		pid = h.resolveDefaultProviderID(c.Request.Context(), tenantID)
	}

	var local domain.ISCSubscription
	local.ProviderID = pid
	local.EventDest = defaultISCRelayDest
	local.SubType = 0
	local.EventTypesJSON = "[131585,131588,131591,131603]"
	local.EventLvlJSON = "[1,2,3]"

	row := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT id, provider_id, event_dest, sub_type, event_types_json, event_lvl_json,
			webhook_token_enc, status, last_sync_at, last_error, create_time, update_time
		FROM surveillance_isc_subscription
		WHERE tenant_id = ? AND provider_id = ? AND deleted = 0`, tenantID, pid)
	if scanned, err := scanISCSubscriptionRow(row); err == nil {
		local = scanned
	}
	rt := h.getISCRuntimeCounters(tenantID, pid)
	local.ReceivedToday = rt.ReceivedToday
	local.VLMFilteredToday = rt.VLMFilteredToday
	local.ConfirmedToday = rt.ConfirmedToday
	local.LastEventAt = rt.LastEventAt

	var remote []domain.ISCEventSubscriptionItem
	var remoteErr string
	if _, provider, err := h.buildProviderByID(c.Request.Context(), tenantID, pid); err == nil {
		if ep, ok := provider.(domain.SurveillanceEventProvider); ok {
			if items, gErr := ep.GetEventSubscriptions(c.Request.Context()); gErr == nil {
				remote = items
			} else {
				remoteErr = gErr.Error()
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"subscription": local,
			"remote":       remote,
			"remoteError":  remoteErr,
		},
	})
}

func (h *SurveillanceHandler) SyncISCSubscription(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ProviderID   int64  `json:"providerId"`
		EventDest    string `json:"eventDest"`
		SubType      int    `json:"subType"`
		EventTypes   []int  `json:"eventTypes"`
		EventLvl     []int  `json:"eventLvl"`
		WebhookToken string `json:"webhookToken"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}
	pid := req.ProviderID
	if pid <= 0 {
		pid = h.resolveDefaultProviderID(c.Request.Context(), tenantID)
	}
	if len(req.EventTypes) == 0 {
		req.EventTypes = []int{131585, 131588, 131591, 131603}
	}
	if req.SubType != 0 && len(req.EventLvl) == 0 {
		req.EventLvl = []int{1, 2, 3}
	}

	var existingTokenEnc string
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT COALESCE(webhook_token_enc, '') FROM surveillance_isc_subscription
		WHERE tenant_id = ? AND provider_id = ? AND deleted = 0`, tenantID, pid).Scan(&existingTokenEnc)

	plainToken := strings.TrimSpace(req.WebhookToken)
	var tokenEnc string
	if plainToken == "" || strings.Contains(plainToken, "****") {
		if existingTokenEnc != "" {
			tokenEnc = existingTokenEnc
			plainToken = hikvision.DecryptSecretHex(existingTokenEnc)
		} else {
			plainToken = randomShortHex(16)
			tokenEnc, _ = hikvision.EncryptSecretHex(plainToken)
		}
	} else {
		enc, encErr := hikvision.EncryptSecretHex(plainToken)
		if encErr != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": encErr.Error(), "data": nil})
			return
		}
		tokenEnc = enc
	}

	baseDest := strings.TrimSpace(req.EventDest)
	if baseDest == "" {
		baseDest = defaultISCRelayDest
	}
	destWithToken := baseDest
	if !strings.Contains(destWithToken, "token=") {
		sep := "?"
		if strings.Contains(destWithToken, "?") {
			sep = "&"
		}
		destWithToken = destWithToken + sep + "token=" + plainToken
	}

	_, provider, err := h.buildProviderByID(c.Request.Context(), tenantID, pid)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	ep, ok := provider.(domain.SurveillanceEventProvider)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "当前平台不支持 iSC 事件订阅", "data": nil})
		return
	}

	nowStr := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05")
	typesBytes, _ := json.Marshal(req.EventTypes)
	lvlsBytes, _ := json.Marshal(req.EventLvl)
	status := 1
	lastErr := ""
	if subErr := ep.SubscribeEvents(c.Request.Context(), domain.ISCEventSubscriptionSpec{
		EventTypes: req.EventTypes,
		EventDest:  destWithToken,
		SubType:    req.SubType,
		EventLvl:   req.EventLvl,
	}); subErr != nil {
		status = 2
		lastErr = subErr.Error()
	}

	operator := getOperatorName(c)
	_, dbErr := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO surveillance_isc_subscription (
			provider_id, event_dest, sub_type, event_types_json, event_lvl_json,
			webhook_token_enc, status, last_sync_at, last_error, tenant_id, creator, updater, deleted
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT(tenant_id, provider_id) WHERE deleted = 0 DO UPDATE SET
			event_dest = excluded.event_dest,
			sub_type = excluded.sub_type,
			event_types_json = excluded.event_types_json,
			event_lvl_json = excluded.event_lvl_json,
			webhook_token_enc = excluded.webhook_token_enc,
			status = excluded.status,
			last_sync_at = excluded.last_sync_at,
			last_error = excluded.last_error,
			updater = excluded.updater,
			update_time = datetime('now', '+8 hours')`,
		pid, baseDest, req.SubType, string(typesBytes), string(lvlsBytes),
		tokenEnc, status, nowStr, lastErr, tenantID, operator, operator)
	if dbErr != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": dbErr.Error(), "data": nil})
		return
	}
	if status == 2 {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "iSC 事件订阅失败: " + lastErr, "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "事件订阅已下发", "data": true})
}

func (h *SurveillanceHandler) UnsubscribeISCEvents(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ProviderID int64 `json:"providerId"`
		EventTypes []int `json:"eventTypes"`
	}
	_ = c.ShouldBindJSON(&req)
	pid := req.ProviderID
	if pid <= 0 {
		pid = h.resolveDefaultProviderID(c.Request.Context(), tenantID)
	}
	if len(req.EventTypes) == 0 {
		var raw string
		_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT COALESCE(event_types_json, '[]') FROM surveillance_isc_subscription
			WHERE tenant_id = ? AND provider_id = ? AND deleted = 0`, tenantID, pid).Scan(&raw)
		req.EventTypes = parseIntArrayJSON(raw)
	}
	if len(req.EventTypes) > 0 {
		if _, provider, err := h.buildProviderByID(c.Request.Context(), tenantID, pid); err == nil {
			if ep, ok := provider.(domain.SurveillanceEventProvider); ok {
				if unsubErr := ep.UnsubscribeEvents(c.Request.Context(), req.EventTypes); unsubErr != nil {
					c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "取消订阅失败: " + unsubErr.Error(), "data": false})
					return
				}
			}
		}
	}
	nowStr := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05")
	_, _ = h.store.ExecWrite(c.Request.Context(), `
		UPDATE surveillance_isc_subscription
		SET status = 0, last_sync_at = ?, last_error = '', update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND provider_id = ? AND deleted = 0`, nowStr, tenantID, pid)
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "已取消订阅", "data": true})
}

func (h *SurveillanceHandler) matchISCToken(ctx context.Context, provided string) (int64, int64, bool) {
	if strings.TrimSpace(provided) == "" || h.store == nil {
		return 0, 0, false
	}
	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT tenant_id, provider_id, webhook_token_enc
		FROM surveillance_isc_subscription
		WHERE deleted = 0 AND webhook_token_enc != ''`)
	if err != nil {
		return 0, 0, false
	}
	defer rows.Close()
	provBytes := []byte(strings.TrimSpace(provided))
	for rows.Next() {
		var tid, pid int64
		var enc string
		if rows.Scan(&tid, &pid, &enc) != nil {
			continue
		}
		plain := hikvision.DecryptSecretHex(enc)
		if plain != "" && len(plain) == len(provBytes) && subtle.ConstantTimeCompare([]byte(plain), provBytes) == 1 {
			return tid, pid, true
		}
	}
	return 0, 0, false
}

// WebhookISCEvent receives Hikvision iSC els/esc event callbacks (<50ms ACK, async VLM verify).
func (h *SurveillanceHandler) WebhookISCEvent(c *gin.Context) {
	token := strings.TrimSpace(firstNonEmptyStr(c.Query("token"), c.GetHeader("X-YW-ISC-Token")))
	tenantID, providerID, ok := h.matchISCToken(c.Request.Context(), token)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"code": 401, "msg": "invalid isc webhook token"})
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(c.Request.Body, survISCEventInlineMaxBody+1))
	if err != nil || len(rawBody) > survISCEventInlineMaxBody {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "invalid event payload size"})
		return
	}

	var env struct {
		Method string `json:"method"`
		Params struct {
			SendTime string `json:"sendTime"`
			Events   []struct {
				EventID    string          `json:"eventId"`
				SrcIndex   string          `json:"srcIndex"`
				SrcName    string          `json:"srcName"`
				EventType  int             `json:"eventType"`
				HappenTime string          `json:"happenTime"`
				Data       json.RawMessage `json:"data"`
			} `json:"events"`
		} `json:"params"`
	}
	if err := json.Unmarshal(rawBody, &env); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "invalid json payload"})
		return
	}

	nowStr := time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05")
	enqueued := 0
	for _, ev := range env.Params.Events {
		picURI := ""
		var inlineSnap []byte
		inlineCT := ""
		if len(ev.Data) > 0 {
			var d struct {
				PicURI              string `json:"picUri"`
				PicURL              string `json:"picUrl"`
				SnapshotBase64      string `json:"snapshotBase64"`
				SnapshotContentType string `json:"snapshotContentType"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			picURI = firstNonEmptyStr(d.PicURI, d.PicURL)
			if rawB64 := strings.TrimSpace(d.SnapshotBase64); rawB64 != "" {
				if decoded, decErr := base64.StdEncoding.DecodeString(rawB64); decErr == nil &&
					len(decoded) >= survInlineSnapMinBytes && len(decoded) <= survInlineSnapMaxBytes &&
					decoded[0] == 0xFF && decoded[1] == 0xD8 {
					inlineSnap = decoded
					inlineCT = strings.TrimSpace(d.SnapshotContentType)
					if inlineCT == "" {
						inlineCT = "image/jpeg"
					}
				}
			}
		}
		task := iscEventTask{
			TenantID:          tenantID,
			ProviderID:        providerID,
			EventID:           strings.TrimSpace(ev.EventID),
			SrcIndex:          strings.TrimSpace(ev.SrcIndex),
			SrcName:           strings.TrimSpace(ev.SrcName),
			EventType:         ev.EventType,
			HappenTime:        strings.TrimSpace(ev.HappenTime),
			PicURI:            strings.TrimSpace(picURI),
			InlineSnapshot:    inlineSnap,
			InlineContentType: inlineCT,
			RawJSON:           string(ev.Data),
		}
		select {
		case h.iscEventCh <- task:
			enqueued++
		default:
			log.Printf("[WARN] Surveillance iSC event queue full (cap=%d), dropping eventId=%s", survISCEventQueueCap, task.EventID)
		}
	}
	if len(env.Params.Events) > 0 {
		firstEv := env.Params.Events[0]
		log.Printf("[INFO] Surveillance iSC event received: providerId=%d events=%d enqueued=%d firstType=%d firstSrc=%s firstName=%s",
			providerID, len(env.Params.Events), enqueued, firstEv.EventType, strings.TrimSpace(firstEv.SrcIndex), strings.TrimSpace(firstEv.SrcName))
		h.bumpISCRuntimeCounters(tenantID, providerID, len(env.Params.Events), 0, 0, nowStr)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "ok", "enqueued": enqueued})
}

func (h *SurveillanceHandler) runISCEventWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case task := <-h.iscEventCh:
			h.processISCEventTask(ctx, task)
		}
	}
}

func (h *SurveillanceHandler) processISCEventTask(parentCtx context.Context, task iscEventTask) {
	ctx, cancel := context.WithTimeout(parentCtx, 35*time.Second)
	defer cancel()

	rules, err := h.loadEnabledAIRules(ctx, task.TenantID)
	if err != nil {
		return
	}
	shNow := time.Now().In(db.ShanghaiLoc())
	var matched []domain.AIRule
	for _, r := range rules {
		switch r.TriggerMode {
		case "ISC_EVENT", "EVENT_VLM", "HYBRID":
		default:
			continue
		}
		if !isRuleActiveAt(r, shNow) {
			continue
		}
		evTypes := parseIntArrayJSON(r.ISCEventTypesJSON)
		if len(evTypes) > 0 && !containsInt(evTypes, task.EventType) {
			continue
		}
		targetCams := parseStringArrayJSON(r.TargetCameraCodesJSON)
		if r.CameraIndexCode != "" {
			targetCams = append(targetCams, r.CameraIndexCode)
		}
		if len(targetCams) > 0 {
			hit := false
			for _, tc := range targetCams {
				if tc == task.SrcIndex {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
		}
		if h.isInCooldown(task.TenantID, r.ID, task.SrcIndex) {
			continue
		}
		if r.TriggerMode != "ISC_EVENT" && r.VLMVerifyEnabled && h.isInVLMNegativeCooldown(task.TenantID, r.ID, task.SrcIndex) {
			continue
		}
		matched = append(matched, r)
	}
	if len(matched) == 0 {
		log.Printf("[INFO] Surveillance iSC event ignored (no active rule/cooldown): eventType=%d srcIndex=%s srcName=%s",
			task.EventType, task.SrcIndex, task.SrcName)
		return
	}

	primaryCfg, primaryKey, vlmCfgErr := h.loadActiveVLMConfig(ctx, task.TenantID, "PRIMARY")
	allNeedVLM := vlmCfgErr == nil
	for _, r := range matched {
		if r.TriggerMode == "ISC_EVENT" || !r.VLMVerifyEnabled {
			allNeedVLM = false
			break
		}
	}
	if allNeedVLM && !h.hasRemainingVLMBudget(task.TenantID, "PRIMARY", primaryCfg.DailyCallLimit) {
		if h.cache == nil || h.cache.SetNXMemory(fmt.Sprintf("surv:vlm:budget_warn:%d", task.TenantID), "1", 10*time.Minute) {
			log.Printf("[WARN] Surveillance VLM daily budget exhausted (tenant=%d limit=%d), skipping snapshot capture for cam=%s",
				task.TenantID, primaryCfg.DailyCallLimit, task.SrcIndex)
		}
		return
	}

	pid, camName, _ := h.lookupCameraMeta(ctx, task.TenantID, task.ProviderID, task.SrcIndex)
	camMeta := targetCameraMeta{
		ProviderID:      pid,
		CameraIndexCode: task.SrcIndex,
		CameraName:      firstNonEmptyStr(camName, task.SrcName, task.SrcIndex),
	}
	_ = h.store.ReadDB.QueryRowContext(ctx, `
		SELECT factory_code, region_code FROM surveillance_camera
		WHERE tenant_id = ? AND camera_index_code = ? AND deleted = 0 LIMIT 1`,
		task.TenantID, task.SrcIndex).Scan(&camMeta.FactoryCode, &camMeta.RegionCode)

	// Fetch snapshot once across all matched rules for this event.
	// Priority: 1) inline JPEG from edge relay -> 2) event PicURI download -> 3) live captureCameraBytes (RTSP /_snap).
	var imgBytes []byte
	contentType := "image/jpeg"
	if len(task.InlineSnapshot) >= survInlineSnapMinBytes {
		imgBytes = task.InlineSnapshot
		if strings.TrimSpace(task.InlineContentType) != "" {
			contentType = strings.TrimSpace(task.InlineContentType)
		}
	} else if _, provider, pErr := h.buildProviderByID(ctx, task.TenantID, pid); pErr == nil {
		if task.PicURI != "" {
			if ext, ok := provider.(domain.SurveillanceExtendedProvider); ok {
				if b, ct, dErr := ext.DownloadSnapshotBytes(ctx, task.PicURI); dErr == nil {
					imgBytes, contentType = b, ct
				}
			}
		}
		if len(imgBytes) == 0 {
			if b, ct, _, cErr := h.captureCameraBytes(ctx, task.TenantID, pid, task.SrcIndex); cErr == nil {
				imgBytes, contentType = b, ct
			}
		}
	}

	for _, r := range matched {
		if r.TriggerMode != "ISC_EVENT" && r.VLMVerifyEnabled && vlmCfgErr == nil && len(imgBytes) == 0 {
			log.Printf("[WARN] Surveillance iSC event snapshot empty, falling back to direct alert: rule=%s cam=%s eventType=%d",
				r.RuleCode, task.SrcIndex, task.EventType)
		}
		needsVLM := r.TriggerMode != "ISC_EVENT" && r.VLMVerifyEnabled && vlmCfgErr == nil && len(imgBytes) > 0
		if !needsVLM {
			reason := fmt.Sprintf("超脑事件直报 (eventType=%d)", task.EventType)
			if _, created, cErr := h.commitConfirmedAIAlert(ctx, task.TenantID, "ISC_EVENT", task.EventID, camMeta, r,
				shNow.Format("2006-01-02 15:04:05"), false, "", 0, reason, imgBytes, contentType, task.RawJSON, "isc-event"); cErr == nil && created {
				h.bumpISCRuntimeCounters(task.TenantID, task.ProviderID, 0, 0, 1, "")
			}
			continue
		}

		verdict, t2, vErr := h.runVLMWithOptionalTier2(ctx, task.TenantID, primaryCfg, primaryKey, imgBytes, contentType, r.VLMPrompt)
		if vErr != nil {
			log.Printf("[WARN] Surveillance iSC event VLM verify failed (rule=%s cam=%s): %v", r.RuleCode, task.SrcIndex, vErr)
			continue
		}
		finalV := verdict
		if t2 != nil {
			finalV = t2
		}
		if !finalV.Violation || finalV.Confidence < r.ConfidenceThreshold {
			h.claimVLMNegativeCooldown(task.TenantID, r.ID, task.SrcIndex, r.CooldownSeconds)
			log.Printf("[INFO] Surveillance iSC event VLM filtered normal: rule=%s cam=%s eventType=%d violation=%v conf=%.2f reason=%s",
				r.RuleCode, task.SrcIndex, task.EventType, finalV.Violation, finalV.Confidence, finalV.Reason)
			h.bumpISCRuntimeCounters(task.TenantID, task.ProviderID, 0, 1, 0, "")
			continue // Drop JPEG in RAM: 0 disk writes, 0 SQLite writes
		}
		_, created, cErr := h.commitConfirmedAIAlert(ctx, task.TenantID, "ISC_VLM_HYBRID", task.EventID, camMeta, r,
			shNow.Format("2006-01-02 15:04:05"), true, finalV.ModelName, finalV.Confidence, finalV.Reason, imgBytes, contentType, task.RawJSON, "isc-vlm-hybrid")
		if cErr != nil {
			log.Printf("[WARN] Surveillance iSC event commit alert failed (rule=%s cam=%s eventType=%d): %v",
				r.RuleCode, task.SrcIndex, task.EventType, cErr)
			continue
		}
		log.Printf("[INFO] Surveillance iSC event confirmed alert: rule=%s cam=%s eventType=%d conf=%.2f created=%v",
			r.RuleCode, task.SrcIndex, task.EventType, finalV.Confidence, created)
		if created {
			h.bumpISCRuntimeCounters(task.TenantID, task.ProviderID, 0, 0, 1, "")
		}
	}
}

// --- Scheduled VLM Patrol Job & Retention Prune Job ---

// RunVLMPatrolJob is registered on infra_job as "surveillanceVLMPatrolJob".
func (h *SurveillanceHandler) RunVLMPatrolJob(ctx context.Context, tenantID int64, param string) (string, error) {
	if tenantID <= 0 {
		tenantID = 1
	}
	primaryCfg, primaryKey, err := h.loadActiveVLMConfig(ctx, tenantID, "PRIMARY")
	if err != nil {
		return "未启用云端 VLM 主模型配置，跳过本轮巡检", nil
	}
	rules, err := h.loadEnabledAIRules(ctx, tenantID)
	if err != nil {
		return "", err
	}
	manual := IsInfraJobManualTrigger(ctx)
	shNow := time.Now().In(db.ShanghaiLoc())

	type patrolWork struct {
		rule domain.AIRule
		cam  targetCameraMeta
	}
	var queue []patrolWork
	for _, r := range rules {
		if r.TriggerMode != "PATROL_VLM" && r.TriggerMode != "HYBRID" {
			continue
		}
		if !manual && !isRuleActiveAt(r, shNow) {
			continue
		}
		interval := r.PatrolIntervalMin
		if interval <= 0 {
			interval = 10
		}
		lastKey := fmt.Sprintf("surv:patrol:last:%d:%d", tenantID, r.ID)
		if !manual && h.cache != nil {
			if raw, ok := h.cache.GetMemory(lastKey); ok {
				if ts, pErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); pErr == nil {
					if time.Since(time.Unix(ts, 0)) < time.Duration(interval)*time.Minute {
						continue
					}
				}
			}
		}
		cams := h.resolveRuleTargetCameras(ctx, tenantID, r)
		if len(cams) == 0 {
			continue // Never accidentally patrol all 100 cameras
		}
		if h.cache != nil {
			h.cache.SetMemory(lastKey, strconv.FormatInt(time.Now().Unix(), 10), survPatrolLastTTL)
		}
		for _, cam := range cams {
			if online, _ := h.readCameraOnlineFromCache(cam.CameraIndexCode); online == 0 {
				continue
			}
			if !manual && h.isInCooldown(tenantID, r.ID, cam.CameraIndexCode) {
				continue
			}
			queue = append(queue, patrolWork{rule: r, cam: cam})
		}
	}
	if len(queue) == 0 {
		return "本轮无到期巡检点位", nil
	}

	maxWorkers := primaryCfg.MaxConcurrency
	if maxWorkers <= 0 {
		maxWorkers = 1
	} else if maxWorkers > 2 {
		maxWorkers = 2
	}
	workCh := make(chan patrolWork, len(queue))
	for _, item := range queue {
		workCh <- item
	}
	close(workCh)

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		checked   int
		alerts    int
		failed    int
		budgetHit bool
	)
	for i := 0; i < maxWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range workCh {
				if ctx.Err() != nil {
					return
				}
				mu.Lock()
				stop := budgetHit
				mu.Unlock()
				if stop {
					return
				}
				streamType := 1
				if strings.EqualFold(primaryCfg.MediaResolution, "high") {
					streamType = 0
				}
				imgBytes, ct, _, capErr := h.captureCameraBytesWithStream(ctx, tenantID, item.cam.ProviderID, item.cam.CameraIndexCode, streamType)
				if capErr != nil {
					mu.Lock()
					failed++
					mu.Unlock()
					log.Printf("[WARN] VLM patrol capture failed (cam=%s): %v", item.cam.CameraIndexCode, capErr)
					continue
				}
				verdict, t2, vErr := h.runVLMWithOptionalTier2(ctx, tenantID, primaryCfg, primaryKey, imgBytes, ct, item.rule.VLMPrompt)
				if vErr != nil {
					mu.Lock()
					failed++
					if strings.Contains(vErr.Error(), "已达上限") {
						budgetHit = true
					}
					mu.Unlock()
					continue
				}
				mu.Lock()
				checked++
				mu.Unlock()

				finalV := verdict
				if t2 != nil {
					finalV = t2
				}
				if finalV.Violation && finalV.Confidence >= item.rule.ConfidenceThreshold {
					extID := fmt.Sprintf("patrol_%d_%s_%s", item.rule.ID, item.cam.CameraIndexCode, shNow.Format("200601021504"))
					if _, created, cErr := h.commitConfirmedAIAlert(ctx, tenantID, "CLOUD_VLM_PATROL", extID, item.cam, item.rule,
						shNow.Format("2006-01-02 15:04:05"), true, finalV.ModelName, finalV.Confidence, finalV.Reason, imgBytes, ct, "{}", "vlm-patrol"); cErr == nil && created {
						mu.Lock()
						alerts++
						mu.Unlock()
					}
				}
			}
		}()
	}
	wg.Wait()
	return fmt.Sprintf("VLM巡检完成：检查 %d 路，触发告警 %d 条，失败 %d 路", checked, alerts, failed), nil
}

// RunSnapshotPruneJob is registered on infra_job as "surveillanceSnapshotPruneJob".
// Deletes snap_* files older than retainDays (default 30), preserving human-reviewed alert samples.
func (h *SurveillanceHandler) RunSnapshotPruneJob(ctx context.Context, tenantID int64, param string) (string, error) {
	var p struct {
		RetainDays int `json:"retainDays"`
	}
	_ = json.Unmarshal([]byte(strings.TrimSpace(param)), &p)
	if p.RetainDays <= 0 {
		p.RetainDays = 30
	}
	cutoff := time.Now().AddDate(0, 0, -p.RetainDays)

	keep := make(map[string]struct{})
	if h.store != nil && h.store.ReadDB != nil {
		rows, err := h.store.ReadDB.QueryContext(ctx, `
			SELECT snapshot_url FROM surveillance_ai_alert
			WHERE deleted = 0 AND review_status IN (1, 2) AND snapshot_url != ''`)
		if err == nil {
			for rows.Next() {
				var u string
				if rows.Scan(&u) == nil {
					keep[filepath.Base(u)] = struct{}{}
				}
			}
			_ = rows.Close()
		}
	}

	dir := h.uploadBaseDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return "抓拍目录尚不存在，无需清理", nil
		}
		return "", err
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "snap_") {
			continue
		}
		if _, protected := keep[name]; protected {
			continue
		}
		info, iErr := entry.Info()
		if iErr != nil || info.ModTime().After(cutoff) {
			continue
		}
		if rmErr := os.Remove(filepath.Join(dir, name)); rmErr == nil {
			removed++
			if h.store != nil {
				_, _ = h.store.ExecWrite(ctx, `
					UPDATE infra_file SET deleted = 1, update_time = datetime('now', '+8 hours')
					WHERE path = ? AND deleted = 0`, name)
			}
		}
	}
	return fmt.Sprintf("已清理超过 %d 天未复核抓拍图 %d 张（已保留人工标注样本 %d 张）", p.RetainDays, removed, len(keep)), nil
}
