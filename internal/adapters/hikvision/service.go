package hikvision

import (
	"bytes"
	"context"
	"crypto/rsa"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/domain/attendance"
)

const (
	redisKeyTokenPrefix = "attendance:hik:app_token:"
	defaultAPIBaseURL   = "https://open-api.hikiot.com"
	defaultWebhookURL   = "https://crm.gzyaowei.cn/admin-api/attendance/device/hik-push"
)

var photoSecRegex = regexp.MustCompile(`T\d{2}:\d{2}:(\d{2})`)

// ConfigDTO represents attendance_hikvision_config row / API payload.
type ConfigDTO struct {
	ID                int64  `json:"id"`
	FactoryCode       string `json:"factoryCode"`
	FactoryName       string `json:"factoryName"`
	AppKey            string `json:"appKey"`
	AppSecret         string `json:"appSecret"`
	VerificationToken string `json:"verificationToken"`
	EncryptKey        string `json:"encryptKey"`
	TeamNo            string `json:"teamNo"`
	APIBaseURL        string `json:"apiBaseUrl"`
	AutoSyncEmployee  bool   `json:"autoSyncEmployee"`
	Enabled           bool   `json:"enabled"`
	Remark            string `json:"remark"`
	WebhookURL        string `json:"webhookUrl"`
	AuthUsername      string `json:"authUsername"`
	AuthPassword      string `json:"authPassword"`
	AuthRedirectURL   string `json:"authRedirectUrl"`
	RootDepartNo      string `json:"rootDepartNo"`
	RootDepartName    string `json:"rootDepartName"`
	HasUserAuth       bool   `json:"hasUserAuth"`
}

// Service handles Hikvision Open Platform auth, webhook ingestion, cloud pull & device/employee sync.
type Service struct {
	store       *db.Store
	cache       *db.HotCache
	useCase     attendance.UseCase
	httpClient  *http.Client
	loc         *time.Location
	syncMu      sync.Mutex
	tokenMu     sync.Mutex
	calibrator  *calibrationTracker
	debouncer   *recalcDebouncer
	queueCh         chan webhookQueueItem
	queueMu         sync.RWMutex
	queueClosed     bool
	workerWG        sync.WaitGroup
	debouncerCancel context.CancelFunc
	debouncerWG     sync.WaitGroup
}

// NewService constructs the Hikvision integration service.
func NewService(store *db.Store, cache *db.HotCache, useCase attendance.UseCase) *Service {
	loc := db.ShanghaiLoc()
	// Force IPv4 ("tcp4") so outbound Hikvision API calls always use the whitelisted EC2 IPv4 EIP.
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", addr)
		},
		MaxIdleConns:        20,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	svc := &Service{
		store:   store,
		cache:   cache,
		useCase: useCase,
		httpClient: &http.Client{
			Timeout:   12 * time.Second,
			Transport: transport,
		},
		loc:        loc,
		calibrator: newCalibrationTracker(),
		debouncer:  newRecalcDebouncer(recalcDebounceInterval),
		queueCh:    make(chan webhookQueueItem, webhookQueueCapacity),
	}
	svc.ensureCalibrationSchema()
	return svc
}

func normalizeFactoryCode(factoryCode string) string {
	f := strings.ToUpper(strings.TrimSpace(factoryCode))
	if f == "AOTOU" || strings.Contains(factoryCode, "鳌头") {
		return "AOTOU"
	}
	return "XINHE"
}

func factoryNameFromCode(factoryCode string) string {
	if normalizeFactoryCode(factoryCode) == "AOTOU" {
		return "鳌头厂区"
	}
	return "新和厂区"
}

func maskSecret(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	if len(raw) > 8 {
		return raw[:4] + "****" + raw[len(raw)-4:]
	}
	return "******"
}

// GetConfig loads factory config (masked secret) and auto-initializes a placeholder row if missing.
func (s *Service) GetConfig(ctx context.Context, tenantID int64, factoryCode string) (*ConfigDTO, error) {
	fCode := normalizeFactoryCode(factoryCode)
	cfg, err := s.getRawConfigByFactory(ctx, tenantID, fCode)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		fName := factoryNameFromCode(fCode)
		newID, err := s.store.WriteQueryRowInt64(ctx, `
			INSERT INTO attendance_hikvision_config
			(tenant_id, factory_code, factory_name, app_key, app_secret, api_base_url, auto_sync_employee, enabled, remark, deleted)
			VALUES (?, ?, ?, '', '', ?, 1, 1, ?, 0)
			RETURNING id`,
			tenantID, fCode, fName, defaultAPIBaseURL, "耀威"+fName+"海康互联门禁考勤")
		if err != nil {
			return nil, err
		}
		cfg = &ConfigDTO{
			ID:               newID,
			FactoryCode:      fCode,
			FactoryName:      fName,
			APIBaseURL:       defaultAPIBaseURL,
			AutoSyncEmployee: true,
			Enabled:          true,
			Remark:           "耀威" + fName + "海康互联门禁考勤",
		}
	}
	dec := DecryptSecretHex(cfg.AppSecret)
	cfg.AppSecret = maskSecret(dec)
	decVT := DecryptSecretHex(cfg.VerificationToken)
	cfg.VerificationToken = maskSecret(decVT)
	decEK := DecryptSecretHex(cfg.EncryptKey)
	cfg.EncryptKey = maskSecret(decEK)
	decAuthPwd := DecryptSecretHex(cfg.AuthPassword)
	cfg.HasUserAuth = strings.TrimSpace(cfg.AuthUsername) != "" && strings.TrimSpace(decAuthPwd) != "" && strings.TrimSpace(cfg.AuthRedirectURL) != ""
	cfg.AuthPassword = maskSecret(decAuthPwd)
	cfg.WebhookURL = defaultWebhookURL
	return cfg, nil
}

// GetConfigList returns all configured factory entries (masked secrets).
func (s *Service) GetConfigList(ctx context.Context, tenantID int64) ([]ConfigDTO, error) {
	rows, err := s.store.ReadDB.QueryContext(ctx, `
		SELECT id, factory_code, factory_name, COALESCE(app_key,''), COALESCE(app_secret,''),
		       COALESCE(verification_token,''), COALESCE(encrypt_key,''), COALESCE(team_no,''),
		       COALESCE(api_base_url,''), auto_sync_employee, enabled, COALESCE(remark,''),
		       COALESCE(auth_username,''), COALESCE(auth_password,''), COALESCE(auth_redirect_url,''),
		       COALESCE(root_depart_no,''), COALESCE(root_depart_name,'')
		FROM attendance_hikvision_config
		WHERE tenant_id = ? AND deleted = 0
		ORDER BY id ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []ConfigDTO
	for rows.Next() {
		var c ConfigDTO
		var autoSyncInt, enabledInt int
		if err := rows.Scan(&c.ID, &c.FactoryCode, &c.FactoryName, &c.AppKey, &c.AppSecret,
			&c.VerificationToken, &c.EncryptKey, &c.TeamNo, &c.APIBaseURL, &autoSyncInt, &enabledInt, &c.Remark,
			&c.AuthUsername, &c.AuthPassword, &c.AuthRedirectURL, &c.RootDepartNo, &c.RootDepartName); err == nil {
			c.AutoSyncEmployee = autoSyncInt != 0
			c.Enabled = enabledInt != 0
			c.AppSecret = maskSecret(DecryptSecretHex(c.AppSecret))
			c.VerificationToken = maskSecret(DecryptSecretHex(c.VerificationToken))
			c.EncryptKey = maskSecret(DecryptSecretHex(c.EncryptKey))
			decAuthPwd := DecryptSecretHex(c.AuthPassword)
			c.HasUserAuth = strings.TrimSpace(c.AuthUsername) != "" && strings.TrimSpace(decAuthPwd) != "" && strings.TrimSpace(c.AuthRedirectURL) != ""
			c.AuthPassword = maskSecret(decAuthPwd)
			c.WebhookURL = defaultWebhookURL
			list = append(list, c)
		}
	}
	if list == nil {
		list = []ConfigDTO{}
	}
	return list, nil
}

func (s *Service) getRawConfigByFactory(ctx context.Context, tenantID int64, factoryCode string) (*ConfigDTO, error) {
	fCode := normalizeFactoryCode(factoryCode)
	var c ConfigDTO
	var autoSyncInt, enabledInt int
	err := s.store.ReadDB.QueryRowContext(ctx, `
		SELECT id, factory_code, factory_name, COALESCE(app_key,''), COALESCE(app_secret,''),
		       COALESCE(verification_token,''), COALESCE(encrypt_key,''), COALESCE(team_no,''),
		       COALESCE(api_base_url,''), auto_sync_employee, enabled, COALESCE(remark,''),
		       COALESCE(auth_username,''), COALESCE(auth_password,''), COALESCE(auth_redirect_url,''),
		       COALESCE(root_depart_no,''), COALESCE(root_depart_name,'')
		FROM attendance_hikvision_config
		WHERE tenant_id = ? AND factory_code = ? AND deleted = 0
		ORDER BY id DESC LIMIT 1`, tenantID, fCode).Scan(
		&c.ID, &c.FactoryCode, &c.FactoryName, &c.AppKey, &c.AppSecret,
		&c.VerificationToken, &c.EncryptKey, &c.TeamNo, &c.APIBaseURL, &autoSyncInt, &enabledInt, &c.Remark,
		&c.AuthUsername, &c.AuthPassword, &c.AuthRedirectURL, &c.RootDepartNo, &c.RootDepartName,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.AutoSyncEmployee = autoSyncInt != 0
	c.Enabled = enabledInt != 0
	return &c, nil
}

func (s *Service) getDecryptedConfig(ctx context.Context, tenantID int64, factoryCode string) (*ConfigDTO, error) {
	c, err := s.getRawConfigByFactory(ctx, tenantID, factoryCode)
	if err != nil || c == nil || !c.Enabled {
		return nil, err
	}
	c.AppSecret = DecryptSecretHex(c.AppSecret)
	c.VerificationToken = DecryptSecretHex(c.VerificationToken)
	c.EncryptKey = DecryptSecretHex(c.EncryptKey)
	c.AuthPassword = DecryptSecretHex(c.AuthPassword)
	c.HasUserAuth = strings.TrimSpace(c.AuthUsername) != "" && strings.TrimSpace(c.AuthPassword) != "" && strings.TrimSpace(c.AuthRedirectURL) != ""
	if strings.TrimSpace(c.APIBaseURL) == "" {
		c.APIBaseURL = defaultAPIBaseURL
	}
	return c, nil
}

func (s *Service) getDecryptedConfigByAppKey(ctx context.Context, tenantID int64, appKey string) (*ConfigDTO, error) {
	if strings.TrimSpace(appKey) == "" {
		return s.getDecryptedConfig(ctx, tenantID, "XINHE")
	}
	var c ConfigDTO
	var autoSyncInt, enabledInt int
	err := s.store.ReadDB.QueryRowContext(ctx, `
		SELECT id, factory_code, factory_name, COALESCE(app_key,''), COALESCE(app_secret,''),
		       COALESCE(verification_token,''), COALESCE(encrypt_key,''), COALESCE(team_no,''),
		       COALESCE(api_base_url,''), auto_sync_employee, enabled, COALESCE(remark,''),
		       COALESCE(auth_username,''), COALESCE(auth_password,''), COALESCE(auth_redirect_url,''),
		       COALESCE(root_depart_no,''), COALESCE(root_depart_name,'')
		FROM attendance_hikvision_config
		WHERE tenant_id = ? AND app_key = ? AND deleted = 0
		ORDER BY id DESC LIMIT 1`, tenantID, strings.TrimSpace(appKey)).Scan(
		&c.ID, &c.FactoryCode, &c.FactoryName, &c.AppKey, &c.AppSecret,
		&c.VerificationToken, &c.EncryptKey, &c.TeamNo, &c.APIBaseURL, &autoSyncInt, &enabledInt, &c.Remark,
		&c.AuthUsername, &c.AuthPassword, &c.AuthRedirectURL, &c.RootDepartNo, &c.RootDepartName,
	)
	if err == sql.ErrNoRows {
		return s.getDecryptedConfig(ctx, tenantID, "XINHE")
	}
	if err != nil {
		return nil, err
	}
	c.AutoSyncEmployee = autoSyncInt != 0
	c.Enabled = enabledInt != 0
	if !c.Enabled {
		return nil, nil
	}
	c.AppSecret = DecryptSecretHex(c.AppSecret)
	c.VerificationToken = DecryptSecretHex(c.VerificationToken)
	c.EncryptKey = DecryptSecretHex(c.EncryptKey)
	c.AuthPassword = DecryptSecretHex(c.AuthPassword)
	c.HasUserAuth = strings.TrimSpace(c.AuthUsername) != "" && strings.TrimSpace(c.AuthPassword) != "" && strings.TrimSpace(c.AuthRedirectURL) != ""
	if strings.TrimSpace(c.APIBaseURL) == "" {
		c.APIBaseURL = defaultAPIBaseURL
	}
	return &c, nil
}

// SaveConfig upserts factory Hikvision config with AES encryption of secrets.
func (s *Service) SaveConfig(ctx context.Context, tenantID int64, req ConfigDTO) error {
	fCode := normalizeFactoryCode(req.FactoryCode)
	fName := strings.TrimSpace(req.FactoryName)
	if fName == "" {
		fName = factoryNameFromCode(fCode)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(req.APIBaseURL), "/")
	if baseURL == "" {
		baseURL = defaultAPIBaseURL
	}
	if err := ValidateExternalURL(baseURL, false); err != nil {
		return fmt.Errorf("非法的 apiBaseUrl: %w", err)
	}

	existing, err := s.getRawConfigByFactory(ctx, tenantID, fCode)
	if err != nil {
		return err
	}

	resolveEncField := func(incoming, prev string) (string, error) {
		trimmed := strings.TrimSpace(incoming)
		if trimmed == "" || strings.Contains(trimmed, "****") {
			return prev, nil
		}
		return EncryptSecretHex(trimmed)
	}

	prevSecret, prevVT, prevEK, prevAuthPwd := "", "", "", ""
	prevRootNo, prevRootName := "", ""
	if existing != nil {
		prevSecret = existing.AppSecret
		prevVT = existing.VerificationToken
		prevEK = existing.EncryptKey
		prevAuthPwd = existing.AuthPassword
		prevRootNo = existing.RootDepartNo
		prevRootName = existing.RootDepartName
	}
	encSecret, err := resolveEncField(req.AppSecret, prevSecret)
	if err != nil {
		return err
	}
	encVT, err := resolveEncField(req.VerificationToken, prevVT)
	if err != nil {
		return err
	}
	encEK, err := resolveEncField(req.EncryptKey, prevEK)
	if err != nil {
		return err
	}
	encAuthPwd, err := resolveEncField(req.AuthPassword, prevAuthPwd)
	if err != nil {
		return err
	}
	rootNo := strings.TrimSpace(req.RootDepartNo)
	if rootNo == "" {
		rootNo = prevRootNo
	}
	rootName := strings.TrimSpace(req.RootDepartName)
	if rootName == "" {
		rootName = prevRootName
	}

	autoSyncInt, enabledInt := 0, 0
	if req.AutoSyncEmployee {
		autoSyncInt = 1
	}
	if req.Enabled {
		enabledInt = 1
	}

	if existing == nil {
		_, err = s.store.ExecWrite(ctx, `
			INSERT INTO attendance_hikvision_config
			(tenant_id, factory_code, factory_name, app_key, app_secret, verification_token, encrypt_key, team_no,
			 api_base_url, auto_sync_employee, enabled, remark, auth_username, auth_password, auth_redirect_url,
			 root_depart_no, root_depart_name, deleted)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0)`,
			tenantID, fCode, fName, strings.TrimSpace(req.AppKey), encSecret,
			encVT, encEK,
			strings.TrimSpace(req.TeamNo), baseURL, autoSyncInt, enabledInt, req.Remark,
			strings.TrimSpace(req.AuthUsername), encAuthPwd, strings.TrimSpace(req.AuthRedirectURL),
			rootNo, rootName)
	} else {
		_, err = s.store.ExecWrite(ctx, `
			UPDATE attendance_hikvision_config
			SET factory_name=?, app_key=?, app_secret=?, verification_token=?, encrypt_key=?,
			    team_no=?, api_base_url=?, auto_sync_employee=?, enabled=?, remark=?,
			    auth_username=?, auth_password=?, auth_redirect_url=?, root_depart_no=?, root_depart_name=?,
			    update_time=datetime('now', '+8 hours')
			WHERE id=?`,
			fName, strings.TrimSpace(req.AppKey), encSecret,
			encVT, encEK,
			strings.TrimSpace(req.TeamNo), baseURL, autoSyncInt, enabledInt, req.Remark,
			strings.TrimSpace(req.AuthUsername), encAuthPwd, strings.TrimSpace(req.AuthRedirectURL),
			rootNo, rootName, existing.ID)
	}
	if err == nil && s.cache != nil {
		_ = s.cache.Del(ctx, fmt.Sprintf("%s%d:%s", redisKeyTokenPrefix, tenantID, fCode))
		_ = s.cache.Del(ctx, fmt.Sprintf("%s%d:%s", redisKeyUserTokenPrefix, tenantID, fCode))
	}
	return err
}

// TestConnection verifies Hikvision Open API credentials via /auth/exchangeAppToken,
// probes root department metadata, and validates User-Access-Token if team admin credentials are provided.
func (s *Service) TestConnection(ctx context.Context, tenantID int64, req ConfigDTO) map[string]interface{} {
	start := time.Now()
	fCode := normalizeFactoryCode(req.FactoryCode)
	appKey := strings.TrimSpace(req.AppKey)
	appSecret := strings.TrimSpace(req.AppSecret)
	authUser := strings.TrimSpace(req.AuthUsername)
	authPwd := strings.TrimSpace(req.AuthPassword)
	authRedirect := strings.TrimSpace(req.AuthRedirectURL)
	baseURL := strings.TrimRight(strings.TrimSpace(req.APIBaseURL), "/")
	if baseURL == "" {
		baseURL = defaultAPIBaseURL
	}
	if err := ValidateExternalURL(baseURL, false); err != nil {
		return map[string]interface{}{
			"success":   false,
			"latencyMs": time.Since(start).Milliseconds(),
			"message":   "非法的海康网关地址: " + err.Error(),
		}
	}

	cfg, _ := s.getRawConfigByFactory(ctx, tenantID, fCode)
	if cfg != nil {
		if appKey == "" {
			appKey = strings.TrimSpace(cfg.AppKey)
		}
		if appSecret == "" || strings.Contains(appSecret, "****") {
			appSecret = DecryptSecretHex(cfg.AppSecret)
		}
		if authUser == "" {
			authUser = strings.TrimSpace(cfg.AuthUsername)
		}
		if authPwd == "" || strings.Contains(authPwd, "****") {
			authPwd = DecryptSecretHex(cfg.AuthPassword)
		}
		if authRedirect == "" {
			authRedirect = strings.TrimSpace(cfg.AuthRedirectURL)
		}
		if strings.TrimSpace(req.APIBaseURL) == "" && strings.TrimSpace(cfg.APIBaseURL) != "" {
			baseURL = strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
		}
	}
	if err := ValidateExternalURL(baseURL, false); err != nil {
		return map[string]interface{}{
			"success":   false,
			"latencyMs": time.Since(start).Milliseconds(),
			"message":   "非法的海康网关地址: " + err.Error(),
		}
	}

	if appKey == "" || appSecret == "" {
		return map[string]interface{}{
			"success":   false,
			"latencyMs": time.Since(start).Milliseconds(),
			"message":   "请先配置并输入海康互联 AppKey 与 AppSecret",
		}
	}

	appToken, expiresIn, errMsg := s.exchangeToken(ctx, baseURL, appKey, appSecret)
	cost := time.Since(start).Milliseconds()
	if errMsg != "" {
		return map[string]interface{}{
			"success":    false,
			"appTokenOk": false,
			"latencyMs":  cost,
			"message":    errMsg,
		}
	}

	privKey, _ := ParsePKCS8PrivateKey(appSecret)
	rootNo, rootName := "", ""
	if deptResp, dErr := s.doHikHTTP(ctx, http.MethodGet, baseURL+"/team/v1/depart/getDepartDetail", appToken, "", nil); dErr == nil {
		var deptEnv struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(deptResp, &deptEnv) == nil && deptEnv.Code == 0 {
			decData := decryptHikData(deptEnv.Data, privKey)
			var dept HikDepartDTO
			if json.Unmarshal(decData, &dept) == nil && strings.TrimSpace(dept.DepartNo) != "" {
				rootNo = strings.TrimSpace(dept.DepartNo)
				rootName = strings.TrimSpace(dept.DepartName)
				if cfg != nil {
					_, _ = s.store.ExecWrite(ctx, `
						UPDATE attendance_hikvision_config
						SET root_depart_no = ?, root_depart_name = ?, update_time = datetime('now', '+8 hours')
						WHERE id = ?`, rootNo, rootName, cfg.ID)
				}
			}
		}
	}

	userTokenOk := false
	userTokenMsg := "未配置团队管理员账号/回调地址，跳过 User-Access-Token 检测"
	if authUser != "" && authPwd != "" && authRedirect != "" {
		uTok, _, uErr := s.exchangeUserToken(ctx, baseURL, appToken, appKey, authUser, authPwd, authRedirect, fCode, privKey)
		if uErr == "" && uTok != "" {
			userTokenOk = true
			userTokenMsg = "User-Access-Token 授权成功（支持人员/组织/凭证同步）"
		} else {
			userTokenMsg = "User-Access-Token 授权失败: " + uErr
		}
	}

	cost = time.Since(start).Milliseconds()
	parts := []string{fmt.Sprintf("App-Access-Token 鉴权成功（耗时 %dms，有效期 %d 小时）", cost, expiresIn)}
	if rootNo != "" {
		parts = append(parts, fmt.Sprintf("根组织探测成功：%s (%s)", rootName, rootNo))
	}
	parts = append(parts, userTokenMsg)

	return map[string]interface{}{
		"success":        true,
		"appTokenOk":     true,
		"rootDepartNo":   rootNo,
		"rootDepartName": rootName,
		"userTokenOk":    userTokenOk,
		"userTokenMsg":   userTokenMsg,
		"latencyMs":      cost,
		"message":        strings.Join(parts, "；"),
	}
}

func (s *Service) exchangeToken(ctx context.Context, baseURL, appKey, appSecret string) (string, int, string) {
	bodyBytes, _ := json.Marshal(map[string]string{
		"appKey":    strings.TrimSpace(appKey),
		"appSecret": strings.TrimSpace(appSecret),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/auth/exchangeAppToken", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", 0, "构造海康鉴权请求失败: " + err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", 0, "无法连接海康互联开放平台: " + err.Error()
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, fmt.Sprintf("请求海康网关异常，HTTP状态码: %d", resp.StatusCode)
	}
	var parsed struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			AppAccessToken string `json:"appAccessToken"`
			ExpiresIn      int    `json:"expiresIn"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return "", 0, "海康鉴权响应解析失败"
	}
	if parsed.Code != 0 {
		return "", 0, fmt.Sprintf("海康鉴权失败: %s (code: %d)", parsed.Msg, parsed.Code)
	}
	expiresIn := parsed.Data.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 24
	}
	return parsed.Data.AppAccessToken, expiresIn, ""
}

// GetAppAccessToken retrieves cached token from HotCache or refreshes from Hikvision Open API.
func (s *Service) GetAppAccessToken(ctx context.Context, tenantID int64, factoryCode string) (string, *ConfigDTO) {
	fCode := normalizeFactoryCode(factoryCode)
	cfg, err := s.getDecryptedConfig(ctx, tenantID, fCode)
	if err != nil || cfg == nil || strings.TrimSpace(cfg.AppKey) == "" || strings.TrimSpace(cfg.AppSecret) == "" {
		return "", nil
	}

	cacheKey := fmt.Sprintf("%s%d:%s", redisKeyTokenPrefix, tenantID, fCode)
	if s.cache != nil {
		if cached, ok := s.cache.Get(ctx, cacheKey); ok && strings.TrimSpace(cached) != "" {
			return cached, cfg
		}
	}

	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()

	if s.cache != nil {
		if cached, ok := s.cache.Get(ctx, cacheKey); ok && strings.TrimSpace(cached) != "" {
			return cached, cfg
		}
	}

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if baseURL == "" {
		baseURL = defaultAPIBaseURL
	}
	token, expiresIn, errMsg := s.exchangeToken(ctx, baseURL, cfg.AppKey, cfg.AppSecret)
	if errMsg != "" || token == "" {
		log.Printf("[Hikvision][%s] Token exchange failed: %s", fCode, errMsg)
		return "", cfg
	}

	var ttl time.Duration
	if expiresIn > 72 {
		// Interpreted as seconds (e.g. 86400)
		ttl = time.Duration(expiresIn)*time.Second - 5*time.Minute
	} else {
		ttlHours := expiresIn - 1
		if ttlHours < 1 {
			ttlHours = 1
		}
		ttl = time.Duration(ttlHours) * time.Hour
	}
	if ttl < time.Minute {
		ttl = time.Hour
	}
	if s.cache != nil {
		_ = s.cache.Set(ctx, cacheKey, token, ttl)
	}
	return token, cfg
}

func (s *Service) invalidateToken(ctx context.Context, tenantID int64, factoryCode string) {
	if s.cache != nil {
		_ = s.cache.Del(ctx, fmt.Sprintf("%s%d:%s", redisKeyTokenPrefix, tenantID, normalizeFactoryCode(factoryCode)))
	}
}



func (s *Service) postHikJSON(ctx context.Context, endpoint, token string, payload interface{}) ([]byte, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("App-Access-Token", token)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return data, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return data, nil
}

// PullAndCompensateRawRecords pulls missing clock records from Hikvision cloud for [startDate..endDate]
// and recalculates affected attendance summaries.
func (s *Service) PullAndCompensateRawRecords(
	ctx context.Context,
	tenantID int64,
	startDate, endDate time.Time,
	employeeNo, employeeName, factoryCode string,
) (int, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	if startDate.IsZero() {
		startDate = time.Now().In(s.loc)
	}
	if endDate.IsZero() {
		endDate = startDate
	}
	startDate = time.Date(startDate.Year(), startDate.Month(), startDate.Day(), 0, 0, 0, 0, s.loc)
	endDate = time.Date(endDate.Year(), endDate.Month(), endDate.Day(), 0, 0, 0, 0, s.loc)
	if startDate.After(endDate) {
		startDate, endDate = endDate, startDate
	}

	var factories []string
	if strings.TrimSpace(factoryCode) == "" {
		factories = []string{"XINHE", "AOTOU"}
	} else {
		factories = []string{normalizeFactoryCode(factoryCode)}
	}

	totalSaved := 0
	affectedByFactory := make(map[string]map[string]time.Time)

	for _, fCode := range factories {
		saved, dates := s.pullFactoryRawRecords(ctx, tenantID, startDate, endDate, employeeNo, employeeName, fCode)
		totalSaved += saved
		if len(dates) > 0 {
			affectedByFactory[fCode] = dates
		}
	}

	// Recalculate attendance summaries per factory so shared raw jobNumbers/prefixes stay isolated cleanly.
	if s.useCase != nil {
		for fCode, dates := range affectedByFactory {
			var minD, maxD time.Time
			for _, d := range dates {
				if minD.IsZero() || d.Before(minD) {
					minD = d
				}
				if maxD.IsZero() || d.After(maxD) {
					maxD = d
				}
			}
			// Include prev day for overnight night shifts completed before 10:30
			calcStart := minD.AddDate(0, 0, -1)
			fName := factoryNameFromCode(fCode)
			reqEmpNo := ""
			if strings.TrimSpace(employeeNo) != "" {
				reqEmpNo = attendance.FormatFactoryEmployeeNo(employeeNo, fName)
			}
			if _, err := s.useCase.Recalculate(ctx, attendance.RecalculateRequest{
				TenantID:    tenantID,
				StartDate:   calcStart,
				EndDate:     maxD,
				EmployeeNo:  reqEmpNo,
				FactoryName: fName,
			}); err != nil {
				log.Printf("[Hikvision][%s][Pull] Recalculate error (%s..%s): %v", fCode, calcStart.Format("2006-01-02"), maxD.Format("2006-01-02"), err)
			} else {
				s.markRawProcessed(ctx, tenantID, calcStart, maxD.AddDate(0, 0, 1), reqEmpNo, fName)
			}
		}
	}

	return totalSaved, nil
}

func (s *Service) pullFactoryRawRecords(
	ctx context.Context,
	tenantID int64,
	startDate, endDate time.Time,
	employeeNo, employeeName, fCode string,
) (int, map[string]time.Time) {
	affectedDates := make(map[string]time.Time)
	token, cfg := s.GetAppAccessToken(ctx, tenantID, fCode)
	if cfg == nil || token == "" {
		log.Printf("[Hikvision][%s] Skip cloud pull: missing token/config", fCode)
		return 0, affectedDates
	}

	targetFactoryName := factoryNameFromCode(fCode)
	baseURL := strings.TrimRight(cfg.APIBaseURL, "/")
	if baseURL == "" {
		baseURL = defaultAPIBaseURL
	}

	var privKey *rsa.PrivateKey
	if strings.TrimSpace(cfg.AppSecret) != "" {
		if k, err := ParsePKCS8PrivateKey(cfg.AppSecret); err == nil {
			privKey = k
		}
	}

	var targetHikPersonNo string
	reqEmpTrimmed := strings.TrimSpace(employeeNo)
	prefixedTargetEmpNo := ""
	if reqEmpTrimmed != "" {
		prefixedTargetEmpNo = attendance.FormatFactoryEmployeeNo(reqEmpTrimmed, targetFactoryName)
		_ = s.store.ReadDB.QueryRowContext(ctx, `
			SELECT COALESCE(hik_person_no,'') FROM attendance_employee
			WHERE tenant_id = ? AND deleted = 0 AND (employee_no = ? OR employee_no = ?) AND factory_name = ?
			LIMIT 1`, tenantID, prefixedTargetEmpNo, reqEmpTrimmed, targetFactoryName).Scan(&targetHikPersonNo)
	}

	totalSaved := 0
	endpoint := baseURL + "/attendance/v1/origin-record/page"
	useEncrypted := strings.EqualFold(fCode, "AOTOU") && privKey != nil

	for cur := startDate; !cur.After(endDate); cur = cur.AddDate(0, 0, 1) {
		dateStr := cur.Format("2006-01-02")
		page := 1
		size := 100
		retries := 0

		for page <= 50 {
			queryObj := map[string]interface{}{
				"beginDate": dateStr,
				"endDate":   dateStr,
				"page":      page,
				"size":      size,
			}
			if targetHikPersonNo != "" {
				queryObj["personNos"] = []string{targetHikPersonNo}
			}

			var reqPayload interface{} = queryObj
			if useEncrypted && privKey != nil {
				rawJSON, _ := json.Marshal(queryObj)
				if encStr, err := RSAEncryptPrivateBase64(privKey, string(rawJSON)); err == nil {
					reqPayload = map[string]string{"bodySecret": encStr}
				}
			}

			var respBytes []byte
			var reqErr error
			for attempt := 0; attempt < 3; attempt++ {
				respBytes, reqErr = s.postHikJSON(ctx, endpoint, token, reqPayload)
				if reqErr == nil {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
			if reqErr != nil {
				log.Printf("[Hikvision][%s] Cloud pull HTTP failed date=%s page=%d: %v", fCode, dateStr, page, reqErr)
				break
			}

			var envelope struct {
				Code int             `json:"code"`
				Msg  string          `json:"msg"`
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(respBytes, &envelope); err != nil {
				log.Printf("[Hikvision][%s] JSON decode failed date=%s page=%d", fCode, dateStr, page)
				break
			}
			if envelope.Code != 0 {
				if retries < 3 {
					retries++
					if envelope.Code == 400022 && privKey != nil && !useEncrypted {
						useEncrypted = true
						continue
					}
					if envelope.Code == 400002 {
						time.Sleep(2 * time.Second)
						continue
					}
					if envelope.Code == 400013 || envelope.Code == 400014 || envelope.Code == 400015 {
						s.invalidateToken(ctx, tenantID, fCode)
						token, _ = s.GetAppAccessToken(ctx, tenantID, fCode)
						if token != "" {
							continue
						}
					}
				}
				log.Printf("[Hikvision][%s] Cloud API non-zero code=%d msg=%s date=%s", fCode, envelope.Code, envelope.Msg, dateStr)
				break
			}
			retries = 0

			items := s.extractOriginRecordItems(envelope.Data, privKey)
			if len(items) == 0 {
				break
			}

			for _, item := range items {
				clockTimeStr := getString(item, "clockTime")
				recordEmpNo := getString(item, "jobNumber")
				if recordEmpNo == "" {
					recordEmpNo = getString(item, "personNo")
				}
				personName := getString(item, "personName")
				personNo := getString(item, "personNo")
				deptName := getString(item, "departmentName")
				photo := getString(item, "photo")
				if photo == "-" {
					photo = ""
				}

				isSpecified := strings.TrimSpace(employeeNo) != "" || strings.TrimSpace(employeeName) != ""
				if !isSpecified && strings.Contains(deptName, "飞书") {
					continue
				}
				if reqEmpTrimmed != "" {
					prefixedRecordNo := attendance.FormatFactoryEmployeeNo(recordEmpNo, targetFactoryName)
					if !strings.EqualFold(prefixedTargetEmpNo, prefixedRecordNo) &&
						!strings.EqualFold(attendance.StripFactoryPrefix(reqEmpTrimmed), attendance.StripFactoryPrefix(recordEmpNo)) &&
						!(targetHikPersonNo != "" && targetHikPersonNo == personNo) {
						continue
					}
				}
				if strings.TrimSpace(employeeName) != "" && personName != "" {
					if !strings.Contains(personName, strings.TrimSpace(employeeName)) {
						continue
					}
				}

				if recordEmpNo != "" {
					recordEmpNo = attendance.FormatFactoryEmployeeNo(recordEmpNo, targetFactoryName)
				}
				if recordEmpNo != "" && personName != "" {
					recordEmpNo = s.ensureEmployee(ctx, tenantID, recordEmpNo, personName, targetFactoryName, deptName, photo, personNo, cur)
				}

				deviceSn := getString(item, "deviceSerial")
				if deviceSn == "" {
					deviceSn = "HIK_CLOUD_SYNC"
				}
				if clockTimeStr == "" {
					continue
				}
				if len(clockTimeStr) == 16 {
					sec := "00"
					if photo != "" {
						if m := photoSecRegex.FindStringSubmatch(photo); len(m) == 2 {
							sec = m[1]
						}
					}
					clockTimeStr = clockTimeStr + ":" + sec
				}
				rawPunchTime, err := time.ParseInLocation("2006-01-02 15:04:05", clockTimeStr, s.loc)
				if err != nil {
					continue
				}
				offsetSec := s.resolveStoredDeviceOffset(ctx, tenantID, deviceSn, 1)
				punchTime := rawPunchTime.Add(time.Duration(offsetSec) * time.Second)

				if s.isDuplicatePunch(ctx, tenantID, recordEmpNo, "", deviceSn, targetFactoryName, punchTime, rawPunchTime) {
					continue
				}

				rawBytes, _ := json.Marshal(item)
				_, insErr := s.store.ExecWrite(ctx, `
					INSERT INTO attendance_raw_record
					(tenant_id, device_sn, channel_no, direction, employee_no, employee_name, card_number,
					 punch_time, raw_punch_time, calibration_offset_seconds, verify_mode, source_type, process_status, raw_payload, access_type, auth_result, factory_name, deleted)
					VALUES (?,?,1,0,?,?,'',?,?,?,'FACE','HIKVISION_CLOUD',0,?,2,1,?,0)`,
					tenantID, deviceSn, recordEmpNo, personName,
					punchTime.Format("2006-01-02 15:04:05"),
					rawPunchTime.Format("2006-01-02 15:04:05"),
					offsetSec,
					string(rawBytes), targetFactoryName)
				if insErr == nil {
					totalSaved++
					dKey := punchTime.In(s.loc).Format("2006-01-02")
					affectedDates[dKey] = time.Date(punchTime.Year(), punchTime.Month(), punchTime.Day(), 0, 0, 0, 0, s.loc)
				}
			}

			if len(items) < size {
				break
			}
			time.Sleep(250 * time.Millisecond)
			page++
		}
	}

	if totalSaved > 0 {
		log.Printf("[Hikvision][%s] Cloud pull inserted %d raw records (%s..%s)",
			fCode, totalSaved, startDate.Format("2006-01-02"), endDate.Format("2006-01-02"))
	}
	return totalSaved, affectedDates
}

func (s *Service) extractOriginRecordItems(raw json.RawMessage, privKey *rsa.PrivateKey) []map[string]interface{} {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var cipherStr string
		if err := json.Unmarshal(raw, &cipherStr); err == nil && cipherStr != "" && privKey != nil {
			if decoded, err := RSADecryptPrivateBase64AndDecode(privKey, cipherStr); err == nil {
				var arr []map[string]interface{}
				if err := json.Unmarshal([]byte(decoded), &arr); err == nil {
					return arr
				}
			} else {
				log.Printf("[Hikvision] RSA decrypt origin-record data failed: %v", err)
			}
		}
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []map[string]interface{}
		if err := json.Unmarshal(raw, &arr); err == nil {
			return arr
		}
		return nil
	}
	var obj struct {
		List []map[string]interface{} `json:"list"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		return obj.List
	}
	return nil
}

// ReceiveHikPush processes real-time Hikvision Open Platform webhook callbacks.
func (s *Service) ReceiveHikPush(ctx context.Context, tenantID int64, verificationToken, rawBody string, receivedAt time.Time) {
	if receivedAt.IsZero() {
		receivedAt = time.Now().In(s.loc)
	} else {
		receivedAt = receivedAt.In(s.loc)
	}
	if strings.TrimSpace(rawBody) == "" {
		return
	}
	var root map[string]interface{}
	if err := json.Unmarshal([]byte(rawBody), &root); err != nil {
		log.Printf("[Hikvision][Webhook] Invalid JSON body: %v", err)
		return
	}

	appKey := ""
	if eb := parseJSONMap(root["eventBase"]); eb != nil {
		appKey = getString(eb, "appKey")
	}
	cfg, _ := s.getDecryptedConfigByAppKey(ctx, tenantID, appKey)
	if cfg == nil || !cfg.Enabled {
		log.Printf("[Hikvision][Security] No enabled Hikvision config for tenant=%d appKey=%s, rejected", tenantID, appKey)
		return
	}
	if !verifyWebhookToken(cfg, verificationToken) {
		log.Printf("[Hikvision][Security] Verification-Token missing or mismatch (appKey=%s), rejected", appKey)
		return
	}
	if !validateEventTimestamp(root, receivedAt) {
		log.Printf("[Hikvision][Security] Event timestamp outside valid replay window (appKey=%s), rejected", appKey)
		return
	}

	// Hikvision Open Platform sends eventInfo either as a JSON object or as a JSON-encoded string!
	eventInfo := parseJSONMap(root["eventInfo"])
	dedupKey := extractWebhookDedupKey(root, eventInfo, rawBody)
	if s.isReplayEvent(ctx, tenantID, dedupKey) {
		log.Printf("[Hikvision][Security] Replay/duplicate webhook dropped (key=%s)", dedupKey)
		return
	}

	if eventInfo != nil {
		s.processOfficialEvent(ctx, tenantID, root, eventInfo, rawBody, cfg, receivedAt)
		return
	}

	// Fallback: params.events, events, or flat event
	var items []map[string]interface{}
	if params, ok := root["params"].(map[string]interface{}); ok {
		items = asMapSlice(params["events"])
	}
	if len(items) == 0 {
		items = asMapSlice(root["events"])
	}
	if len(items) == 0 {
		items = []map[string]interface{}{root}
	}
	for _, it := range items {
		s.processSingleEvent(ctx, tenantID, it, rawBody, receivedAt)
	}
}

func (s *Service) processOfficialEvent(
	ctx context.Context,
	tenantID int64,
	root, eventInfo map[string]interface{},
	rawBody string,
	cfg *ConfigDTO,
	receivedAt time.Time,
) {
	factoryName := "新和厂区"
	if cfg != nil && strings.Contains(cfg.FactoryName, "鳌头") {
		factoryName = "鳌头厂区"
	}

	authResult := getInt(eventInfo, "authResult", 1)
	if authResult != 1 {
		return
	}

	deptName := getString(eventInfo, "departmentName")
	if strings.Contains(deptName, "飞书") {
		return
	}

	empNo := getString(eventInfo, "employeeNo")
	if empNo == "" {
		empNo = getString(eventInfo, "personNo")
	}
	empNo = attendance.FormatFactoryEmployeeNo(empNo, factoryName)
	personName := getString(eventInfo, "personName")
	personNo := getString(eventInfo, "personNo")
	picURL := getString(eventInfo, "picUrl")
	cardNo := getString(eventInfo, "cardNo")
	deviceSn := getString(eventInfo, "deviceSerial")
	if deviceSn == "" {
		deviceSn = "HIK_OPEN_API"
	}
	devName := getString(eventInfo, "deviceName")
	if devName == "" {
		devName = getString(eventInfo, "subTitle")
	}

	rawPunchTime := s.parseOfficialPunchTime(root, eventInfo)

	if empNo != "" && personName != "" {
		empNo = s.ensureEmployee(ctx, tenantID, empNo, personName, factoryName, deptName, picURL, personNo, rawPunchTime)
	}
	s.ensureDeviceAndHeartbeat(ctx, tenantID, deviceSn, 1, devName, factoryName, receivedAt)
	punchTime, offsetSec := s.resolveWebhookCalibration(ctx, tenantID, deviceSn, 1, rawPunchTime, receivedAt)

	accessType := getInt(eventInfo, "accessType", 2)
	verifyMode := "FACE"
	switch accessType {
	case 1:
		verifyMode = "REMOTE"
	case 2:
		verifyMode = "FACE"
	case 3:
		verifyMode = "FINGER"
	case 4:
		verifyMode = "CARD"
	}
	secMsgCode := getString(eventInfo, "secMsgCode")

	if s.isDuplicatePunch(ctx, tenantID, empNo, cardNo, deviceSn, factoryName, punchTime, rawPunchTime) {
		return
	}

	_, err := s.store.ExecWrite(ctx, `
		INSERT INTO attendance_raw_record
		(tenant_id, device_sn, channel_no, direction, employee_no, employee_name, card_number,
		 punch_time, raw_punch_time, calibration_offset_seconds, verify_mode, source_type, process_status, raw_payload, access_type, auth_result, sec_msg_code, factory_name, deleted)
		VALUES (?,?,1,0,?,?,?,?,?,?,?,'HIKVISION_OPEN',0,?,?,?,?,?,0)`,
		tenantID, deviceSn, empNo, personName, cardNo,
		punchTime.Format("2006-01-02 15:04:05"),
		rawPunchTime.Format("2006-01-02 15:04:05"),
		offsetSec,
		verifyMode, rawBody, accessType, authResult, secMsgCode, factoryName)
	if err != nil {
		log.Printf("[Hikvision][Webhook] Insert raw punch failed: %v", err)
		return
	}

	if empNo != "" && s.useCase != nil {
		s.scheduleEmployeeRecalc(tenantID, factoryName, empNo, punchTime)
	}
}

func (s *Service) processSingleEvent(ctx context.Context, tenantID int64, item map[string]interface{}, rawBody string, receivedAt time.Time) {
	data, _ := item["data"].(map[string]interface{})
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v := getString(item, k); v != "" {
				return v
			}
			if data != nil {
				if v := getString(data, k); v != "" {
					return v
				}
			}
		}
		return ""
	}

	deviceSn := pick("deviceSn", "deviceSerial", "srcIndex")
	if deviceSn == "" {
		deviceSn = "HIK_DEFAULT_GATE"
	}
	empNo := pick("employeeNo", "jobNo", "extEventCustomerNumByCard", "extEventPersonNo")
	cardNo := pick("cardNumber", "cardNo", "extEventCardNo")
	verifyMode := pick("verifyMode", "extEventVerifyID")
	if verifyMode == "" {
		verifyMode = "FACE"
	}
	timeStr := pick("punchTime", "eventTime", "extEventTime")
	rawPunchTime := receivedAt
	if len(timeStr) >= 19 {
		normalized := strings.ReplaceAll(timeStr[:19], "T", " ")
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", normalized, s.loc); err == nil {
			rawPunchTime = t
		}
	}

	factoryName := "新和厂区"
	var empName string
	_ = s.store.ReadDB.QueryRowContext(ctx, `SELECT factory_name FROM attendance_device WHERE tenant_id = ? AND device_sn = ? AND deleted = 0 LIMIT 1`,
		tenantID, deviceSn).Scan(&factoryName)
	if !strings.Contains(factoryName, "鳌头") {
		factoryName = "新和厂区"
	} else {
		factoryName = "鳌头厂区"
	}
	empNo = attendance.FormatFactoryEmployeeNo(empNo, factoryName)
	if empNo != "" {
		_ = s.store.ReadDB.QueryRowContext(ctx, `SELECT name FROM attendance_employee WHERE tenant_id = ? AND employee_no = ? AND factory_name = ? AND deleted = 0 LIMIT 1`,
			tenantID, empNo, factoryName).Scan(&empName)
	}

	s.ensureDeviceAndHeartbeat(ctx, tenantID, deviceSn, 1, deviceSn, factoryName, receivedAt)
	punchTime, offsetSec := s.resolveWebhookCalibration(ctx, tenantID, deviceSn, 1, rawPunchTime, receivedAt)

	if s.isDuplicatePunch(ctx, tenantID, empNo, cardNo, deviceSn, factoryName, punchTime, rawPunchTime) {
		return
	}
	_, _ = s.store.ExecWrite(ctx, `
		INSERT INTO attendance_raw_record
		(tenant_id, device_sn, channel_no, direction, employee_no, employee_name, card_number,
		 punch_time, raw_punch_time, calibration_offset_seconds, verify_mode, source_type, process_status, raw_payload, auth_result, factory_name, deleted)
		VALUES (?,?,1,0,?,?,?,?,?,?,?,'HIKVISION',0,?,1,?,0)`,
		tenantID, deviceSn, empNo, empName, cardNo,
		punchTime.Format("2006-01-02 15:04:05"),
		rawPunchTime.Format("2006-01-02 15:04:05"),
		offsetSec,
		verifyMode, rawBody, factoryName)
	if empNo != "" && s.useCase != nil {
		s.scheduleEmployeeRecalc(tenantID, factoryName, empNo, punchTime)
	}
}

func (s *Service) parseOfficialPunchTime(root, eventInfo map[string]interface{}) time.Time {
	if gmt := getString(eventInfo, "gmtCreate"); gmt != "" {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", gmt, s.loc); err == nil {
			return t
		}
	}
	if eb := parseJSONMap(root["eventBase"]); eb != nil {
		if ms := getInt64(eb, "createTime"); ms > 0 {
			return time.UnixMilli(ms).In(s.loc)
		}
	}
	if ms := getInt64(eventInfo, "createTime"); ms > 0 {
		return time.UnixMilli(ms).In(s.loc)
	}
	return time.Now().In(s.loc)
}

func parseJSONMap(v interface{}) map[string]interface{} {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case map[string]interface{}:
		return t
	case string:
		trimmed := strings.TrimSpace(t)
		if strings.HasPrefix(trimmed, "{") {
			var m map[string]interface{}
			if err := json.Unmarshal([]byte(trimmed), &m); err == nil {
				return m
			}
		}
	}
	return nil
}

func (s *Service) ensureEmployee(
	ctx context.Context,
	tenantID int64,
	empNo, name, factoryName, deptName, faceURL, personNo string,
	curDate time.Time,
) string {
	prefixedNo := attendance.FormatFactoryEmployeeNo(empNo, factoryName)
	var existingNo string
	if strings.TrimSpace(personNo) != "" {
		err := s.store.ReadDB.QueryRowContext(ctx, `
			SELECT employee_no FROM attendance_employee
			WHERE tenant_id = ? AND deleted = 0 AND hik_person_no = ? AND factory_name = ?
			LIMIT 1`, tenantID, strings.TrimSpace(personNo), factoryName).Scan(&existingNo)
		if err == nil && existingNo != "" {
			return existingNo
		}
	}

	err := s.store.ReadDB.QueryRowContext(ctx, `
		SELECT employee_no FROM attendance_employee
		WHERE tenant_id = ? AND deleted = 0 AND employee_no = ? AND factory_name = ?
		LIMIT 1`, tenantID, prefixedNo, factoryName).Scan(&existingNo)
	if err == nil && existingNo != "" {
		return existingNo
	}

	err = s.store.ReadDB.QueryRowContext(ctx, `
		SELECT employee_no FROM attendance_employee
		WHERE tenant_id = ? AND deleted = 0 AND name = ? AND factory_name = ?
		LIMIT 1`, tenantID, name, factoryName).Scan(&existingNo)
	if err == nil && existingNo != "" {
		return existingNo
	}

	resolvedDeptID, resolvedDeptName := s.resolveSystemDeptForEmployee(ctx, tenantID, name, factoryName, deptName)
	_, _ = s.store.ExecWrite(ctx, `
		INSERT INTO attendance_employee
		(tenant_id, employee_no, name, factory_name, dept_id, dept_name, face_url, hik_person_no, sync_status, gender, status, entry_date, deleted)
		VALUES (?,?,?,?,?,?,?,?,1,1,0,?,0)`,
		tenantID, prefixedNo, name, factoryName, resolvedDeptID, resolvedDeptName, faceURL, personNo, curDate.In(s.loc).Format("2006-01-02"))
	return prefixedNo
}

func (s *Service) ensureDeviceAndHeartbeat(ctx context.Context, tenantID int64, deviceSn string, channelNo int, name, factoryName string, punchTime time.Time) {
	if deviceSn == "" || deviceSn == "HIK_OPEN_API" || deviceSn == "HIK_CLOUD_SYNC" {
		return
	}
	ts := punchTime.In(s.loc).Format("2006-01-02 15:04:05")
	res, err := s.store.ExecWrite(ctx, `
		UPDATE attendance_device SET last_heartbeat_time = ?, update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND device_sn = ? AND channel_no = ? AND deleted = 0`,
		ts, tenantID, deviceSn, channelNo)
	if err == nil {
		if affected, _ := res.RowsAffected(); affected > 0 {
			return
		}
	}
	if name == "" {
		name = deviceSn
	}
	fCode := normalizeFactoryCode(factoryName)
	fShort := "新和"
	if fCode == "AOTOU" {
		fShort = "鳌头"
	}
	_, _ = s.store.ExecWrite(ctx, `
		INSERT INTO attendance_device
		(tenant_id, device_sn, name, channel_no, direction, location, status, last_heartbeat_time, factory_code, factory_name, deleted)
		VALUES (?,?,?, ?,0,?,0,?,?,?,0)
		ON CONFLICT (tenant_id, device_sn, channel_no, deleted) DO UPDATE SET last_heartbeat_time = excluded.last_heartbeat_time`,
		tenantID, deviceSn, name, channelNo, name, ts, fCode, fShort)
}

func (s *Service) isDuplicatePunch(ctx context.Context, tenantID int64, empNo, cardNo, deviceSn, factoryName string, punchTime, rawPunchTime time.Time) bool {
	var cnt int
	if strings.TrimSpace(empNo) != "" {
		wStart := punchTime.Add(-50 * time.Second).In(s.loc).Format("2006-01-02 15:04:05")
		wEnd := punchTime.Add(50 * time.Second).In(s.loc).Format("2006-01-02 15:04:05")
		rawStart := rawPunchTime.Add(-50 * time.Second).In(s.loc).Format("2006-01-02 15:04:05")
		rawEnd := rawPunchTime.Add(50 * time.Second).In(s.loc).Format("2006-01-02 15:04:05")
		_ = s.store.ReadDB.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM attendance_raw_record
			WHERE tenant_id = ? AND deleted = 0 AND employee_no = ? AND factory_name = ?
			  AND (
			    (punch_time >= ? AND punch_time <= ?)
			    OR (COALESCE(raw_punch_time, punch_time) >= ? AND COALESCE(raw_punch_time, punch_time) <= ?)
			  )`,
			tenantID, empNo, factoryName, wStart, wEnd, rawStart, rawEnd).Scan(&cnt)
		return cnt > 0
	}
	if strings.TrimSpace(cardNo) != "" {
		_ = s.store.ReadDB.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM attendance_raw_record
			WHERE tenant_id = ? AND deleted = 0 AND device_sn = ? AND card_number = ?
			  AND (punch_time = ? OR COALESCE(raw_punch_time, punch_time) = ?)`,
			tenantID, deviceSn, cardNo,
			punchTime.In(s.loc).Format("2006-01-02 15:04:05"),
			rawPunchTime.In(s.loc).Format("2006-01-02 15:04:05")).Scan(&cnt)
		return cnt > 0
	}
	return false
}

func (s *Service) markRawProcessed(ctx context.Context, tenantID int64, startDate, endDate time.Time, employeeNo, factoryName string) {
	startStr := startDate.In(s.loc).Format("2006-01-02 00:00:00")
	endStr := endDate.In(s.loc).Format("2006-01-02 23:59:59")
	query := `
		UPDATE attendance_raw_record
		SET process_status = 1, update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND deleted = 0 AND process_status = 0
		  AND employee_no IS NOT NULL AND employee_no != ''
		  AND punch_time >= ? AND punch_time <= ?`
	args := []interface{}{tenantID, startStr, endStr}
	if strings.TrimSpace(employeeNo) != "" {
		query += " AND employee_no = ?"
		args = append(args, strings.TrimSpace(employeeNo))
	}
	if strings.TrimSpace(factoryName) != "" {
		query += " AND factory_name = ?"
		args = append(args, strings.TrimSpace(factoryName))
	}
	_, _ = s.store.ExecWrite(ctx, query, args...)
}

// StartBackgroundScheduler periodically pulls Hikvision cloud punch records and recalculates attendance summaries.
func (s *Service) StartBackgroundScheduler(ctx context.Context) {
	// Start async Redis webhook workers and 3s recalculation debouncer immediately.
	s.startWebhookWorkers(ctx)

	// Initial catch-up 5s after startup (pulls last 3 days through today)
	select {
	case <-time.After(5 * time.Second):
		now := time.Now().In(s.loc)
		saved, err := s.PullAndCompensateRawRecords(ctx, 1, now.AddDate(0, 0, -3), now, "", "", "")
		log.Printf("[Hikvision][Scheduler] Startup catch-up finished: saved=%d err=%v", saved, err)
		if saved == 0 && s.useCase != nil {
			// Ensure today & yesterday daily summaries exist even if punches already existed
			_, _ = s.useCase.Recalculate(ctx, attendance.RecalculateRequest{
				TenantID:  1,
				StartDate: time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc).AddDate(0, 0, -1),
				EndDate:   time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc),
			})
		}
	case <-ctx.Done():
		return
	}

	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now().In(s.loc)
			yesterday := now.AddDate(0, 0, -1)
			saved, err := s.PullAndCompensateRawRecords(ctx, 1, yesterday, now, "", "", "")
			if err != nil {
				log.Printf("[Hikvision][Scheduler] Periodic pull error: %v", err)
			} else if saved > 0 {
				log.Printf("[Hikvision][Scheduler] Periodic pull inserted %d records", saved)
			} else if s.useCase != nil {
				_, _ = s.useCase.Recalculate(ctx, attendance.RecalculateRequest{
					TenantID:  1,
					StartDate: time.Date(yesterday.Year(), yesterday.Month(), yesterday.Day(), 0, 0, 0, 0, s.loc),
					EndDate:   time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc),
				})
			}
		}
	}
}

func getString(m map[string]interface{}, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return fmt.Sprintf("%.0f", t)
	case int64:
		return fmt.Sprintf("%d", t)
	case int:
		return fmt.Sprintf("%d", t)
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", t))
	}
}

func getInt(m map[string]interface{}, key string, def int) int {
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	default:
		return def
	}
}

func getInt64(m map[string]interface{}, key string) int64 {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	default:
		return 0
	}
}

func asMapSlice(v interface{}) []map[string]interface{} {
	arr, ok := v.([]interface{})
	if !ok {
		return nil
	}
	out := make([]map[string]interface{}, 0, len(arr))
	for _, el := range arr {
		if m, ok := el.(map[string]interface{}); ok {
			out = append(out, m)
		}
	}
	return out
}
