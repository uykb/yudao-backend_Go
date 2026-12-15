package hikvision

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const redisKeyUserTokenPrefix = "attendance:hik:user_token:"

// decryptHikData decrypts RSA-encrypted string `data` when privKey != nil, or returns raw JSON untouched.
func decryptHikData(raw json.RawMessage, privKey *rsa.PrivateKey) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return raw
	}
	if strings.HasPrefix(trimmed, "\"") && privKey != nil {
		var cipherStr string
		if err := json.Unmarshal(raw, &cipherStr); err == nil && strings.TrimSpace(cipherStr) != "" {
			if decoded, decErr := RSADecryptPrivateBase64AndDecode(privKey, cipherStr); decErr == nil {
				dTrimmed := strings.TrimSpace(decoded)
				if json.Valid([]byte(dTrimmed)) {
					return json.RawMessage(dTrimmed)
				}
				quoted, _ := json.Marshal(decoded)
				return json.RawMessage(quoted)
			}
		}
	}
	return raw
}

func parseHikPrivateKey(cfg *ConfigDTO) *rsa.PrivateKey {
	if cfg == nil || strings.TrimSpace(cfg.AppSecret) == "" {
		return nil
	}
	k, err := ParsePKCS8PrivateKey(cfg.AppSecret)
	if err != nil {
		return nil
	}
	return k
}

func (s *Service) doHikHTTP(ctx context.Context, method, fullURL, appToken, userToken string, bodyBytes []byte) ([]byte, error) {
	var bodyReader io.Reader
	if len(bodyBytes) > 0 {
		bodyReader = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if appToken != "" {
		req.Header.Set("App-Access-Token", appToken)
	}
	if userToken != "" {
		req.Header.Set("User-Access-Token", userToken)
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

func (s *Service) exchangeUserToken(
	ctx context.Context,
	baseURL, appToken, appKey, userName, password, redirectURL, factoryCode string,
	privKey *rsa.PrivateKey,
) (string, time.Duration, string) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = defaultAPIBaseURL
	}
	if strings.TrimSpace(appKey) == "" || strings.TrimSpace(userName) == "" || strings.TrimSpace(password) == "" || strings.TrimSpace(redirectURL) == "" {
		return "", 0, "请完善团队管理员账号、密码及回调地址 (redirectUrl)"
	}

	applyPayload, _ := json.Marshal(map[string]string{
		"appKey":      strings.TrimSpace(appKey),
		"userName":    strings.TrimSpace(userName),
		"password":    password,
		"redirectUrl": strings.TrimSpace(redirectURL),
	})
	respBytes, err := s.doHikHTTP(ctx, http.MethodPost, baseURL+"/auth/third/applyAuthCode", appToken, "", applyPayload)
	if err != nil {
		return "", 0, "申请海康用户授权码失败: " + err.Error()
	}

	var applyEnv struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(respBytes, &applyEnv); err != nil {
		return "", 0, "海康授权码响应解析失败"
	}
	if applyEnv.Code != 0 {
		return "", 0, fmt.Sprintf("海康用户授权失败: %s (code: %d)", applyEnv.Msg, applyEnv.Code)
	}

	decApplyData := decryptHikData(applyEnv.Data, privKey)
	authCode := ""
	var strCode string
	if err := json.Unmarshal(decApplyData, &strCode); err == nil && strings.TrimSpace(strCode) != "" {
		authCode = strings.TrimSpace(strCode)
	} else {
		var codeMap map[string]interface{}
		if err := json.Unmarshal(decApplyData, &codeMap); err == nil {
			authCode = getString(codeMap, "authCode")
			if authCode == "" {
				authCode = getString(codeMap, "code")
			}
		}
	}
	if authCode == "" {
		return "", 0, "海康授权响应未返回有效授权码"
	}

	rawQuery := "authCode=" + url.QueryEscape(authCode)
	useEncQuery := strings.EqualFold(normalizeFactoryCode(factoryCode), "AOTOU") && privKey != nil
	var tokEnv struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	for attempt := 0; attempt < 2; attempt++ {
		code2TokenURL := baseURL + "/auth/third/code2Token?" + rawQuery
		if useEncQuery && privKey != nil {
			encQuery, encErr := RSAEncryptPrivateBase64(privKey, "authCode="+authCode)
			if encErr == nil {
				code2TokenURL = baseURL + "/auth/third/code2Token?querySecret=" + url.QueryEscape(encQuery)
			}
		}
		tokRespBytes, err := s.doHikHTTP(ctx, http.MethodGet, code2TokenURL, appToken, "", nil)
		if err != nil {
			return "", 0, "换取 User-Access-Token 失败: " + err.Error()
		}
		if err := json.Unmarshal(tokRespBytes, &tokEnv); err != nil {
			return "", 0, "海康 User-Access-Token 响应解析失败"
		}
		if tokEnv.Code == 400022 && privKey != nil && !useEncQuery {
			useEncQuery = true
			continue
		}
		break
	}
	if tokEnv.Code != 0 {
		return "", 0, fmt.Sprintf("换取 User-Access-Token 失败: %s (code: %d)", tokEnv.Msg, tokEnv.Code)
	}

	decTokData := decryptHikData(tokEnv.Data, privKey)
	var tokMap map[string]interface{}
	if err := json.Unmarshal(decTokData, &tokMap); err != nil {
		return "", 0, "海康 User-Access-Token 数据格式异常"
	}
	userToken := getString(tokMap, "userAccessToken")
	if userToken == "" {
		userToken = getString(tokMap, "accessToken")
	}
	if userToken == "" {
		return "", 0, "海康响应缺少 userAccessToken"
	}

	expiresIn := getInt(tokMap, "expiresIn", 0)
	ttl := 12 * time.Hour
	if expiresIn > 300 {
		ttl = time.Duration(expiresIn)*time.Second - 5*time.Minute
	} else if expiresIn >= 12 {
		ttl = 12 * time.Hour
	} else if expiresIn > 1 {
		ttl = time.Duration(expiresIn-1) * time.Hour
	}
	if ttl < 10*time.Minute {
		ttl = 10 * time.Minute
	}
	if ttl > 24*time.Hour {
		ttl = 24 * time.Hour
	}
	return userToken, ttl, ""
}

// GetUserAccessToken retrieves cached User-Access-Token from HotCache or exchanges via applyAuthCode -> code2Token.
func (s *Service) GetUserAccessToken(ctx context.Context, tenantID int64, factoryCode string) (string, *ConfigDTO, error) {
	fCode := normalizeFactoryCode(factoryCode)
	appToken, cfg := s.GetAppAccessToken(ctx, tenantID, fCode)
	if cfg == nil || appToken == "" {
		return "", cfg, errors.New("无法获取海康 App-Access-Token，请检查 AppKey/AppSecret 配置")
	}
	if strings.TrimSpace(cfg.AuthUsername) == "" || strings.TrimSpace(cfg.AuthPassword) == "" || strings.TrimSpace(cfg.AuthRedirectURL) == "" {
		return "", cfg, errors.New("未配置海康团队管理员授权账号/密码/回调地址，无法获取 User-Access-Token")
	}

	cacheKey := fmt.Sprintf("%s%d:%s", redisKeyUserTokenPrefix, tenantID, fCode)
	if s.cache != nil {
		if cached, ok := s.cache.Get(ctx, cacheKey); ok && strings.TrimSpace(cached) != "" {
			return cached, cfg, nil
		}
	}

	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()

	if s.cache != nil {
		if cached, ok := s.cache.Get(ctx, cacheKey); ok && strings.TrimSpace(cached) != "" {
			return cached, cfg, nil
		}
	}

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if baseURL == "" {
		baseURL = defaultAPIBaseURL
	}
	privKey := parseHikPrivateKey(cfg)
	userToken, ttl, errMsg := s.exchangeUserToken(
		ctx, baseURL, appToken, cfg.AppKey, cfg.AuthUsername, cfg.AuthPassword, cfg.AuthRedirectURL, fCode, privKey,
	)
	if errMsg != "" || userToken == "" {
		return "", cfg, errors.New(errMsg)
	}
	if s.cache != nil {
		_ = s.cache.Set(ctx, cacheKey, userToken, ttl)
	}
	return userToken, cfg, nil
}

func (s *Service) invalidateUserToken(ctx context.Context, tenantID int64, factoryCode string) {
	if s.cache != nil {
		_ = s.cache.Del(ctx, fmt.Sprintf("%s%d:%s", redisKeyUserTokenPrefix, tenantID, normalizeFactoryCode(factoryCode)))
	}
}

func isHikAuthExpiredCode(code int) bool {
	switch code {
	case 400018, 400019, 100901, 100902, 100904:
		return true
	default:
		return false
	}
}

// callHikAPI is the unified Hikvision Cloud API gateway handling App/User tokens,
// AOTOU RSA bodySecret encryption, response data decryption, and one-time auth/encryption retries.
func (s *Service) callHikAPI(
	ctx context.Context,
	tenantID int64,
	factoryCode, method, path string,
	payload interface{},
	requireUserToken bool,
) (json.RawMessage, error) {
	fCode := normalizeFactoryCode(factoryCode)
	var lastErr error
	forceEncrypt := false

	for attempt := 0; attempt < 2; attempt++ {
		appToken, cfg := s.GetAppAccessToken(ctx, tenantID, fCode)
		if cfg == nil || appToken == "" {
			return nil, errors.New("无法获取海康 App-Access-Token，请检查配置")
		}
		userToken := ""
		if requireUserToken {
			var uErr error
			userToken, cfg, uErr = s.GetUserAccessToken(ctx, tenantID, fCode)
			if uErr != nil {
				return nil, uErr
			}
		}

		baseURL := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
		if baseURL == "" {
			baseURL = defaultAPIBaseURL
		}
		fullURL := baseURL + path
		privKey := parseHikPrivateKey(cfg)
		useEncrypted := (strings.EqualFold(fCode, "AOTOU") || forceEncrypt) && privKey != nil
		if method == http.MethodGet && useEncrypted && privKey != nil {
			if idx := strings.Index(path, "?"); idx >= 0 {
				basePath := path[:idx]
				rawQuery := path[idx+1:]
				if rawQuery != "" {
					if encQuery, encErr := RSAEncryptPrivateBase64(privKey, rawQuery); encErr == nil {
						fullURL = baseURL + basePath + "?querySecret=" + url.QueryEscape(encQuery)
					}
				}
			}
		}

		var bodyBytes []byte
		if payload != nil && method != http.MethodGet {
			if useEncrypted {
				rawJSON, _ := json.Marshal(payload)
				if encStr, encErr := RSAEncryptPrivateBase64(privKey, string(rawJSON)); encErr == nil {
					bodyBytes, _ = json.Marshal(map[string]string{"bodySecret": encStr})
				} else {
					bodyBytes = rawJSON
				}
			} else {
				bodyBytes, _ = json.Marshal(payload)
			}
		}

		respBytes, err := s.doHikHTTP(ctx, method, fullURL, appToken, userToken, bodyBytes)
		if err != nil {
			if len(respBytes) > 0 {
				var errEnv struct {
					Code int    `json:"code"`
					Msg  string `json:"msg"`
				}
				if json.Unmarshal(respBytes, &errEnv) == nil && errEnv.Code != 0 {
					return nil, fmt.Errorf("%s (code: %d)", errEnv.Msg, errEnv.Code)
				}
			}
			return nil, err
		}

		var env struct {
			Code int             `json:"code"`
			Msg  string          `json:"msg"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(respBytes, &env); err != nil {
			return nil, errors.New("海康接口返回 JSON 解析失败")
		}
		if env.Code == 0 {
			return decryptHikData(env.Data, privKey), nil
		}

		lastErr = fmt.Errorf("%s (code: %d)", env.Msg, env.Code)
		if env.Code == 400022 && privKey != nil && !useEncrypted {
			forceEncrypt = true
			continue
		}
		if isHikAuthExpiredCode(env.Code) {
			s.invalidateToken(ctx, tenantID, fCode)
			if requireUserToken {
				s.invalidateUserToken(ctx, tenantID, fCode)
			}
			continue
		}
		return nil, lastErr
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("海康接口调用失败")
}
