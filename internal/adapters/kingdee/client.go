package kingdee

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync"
	"time"
)

// Client 金蝶云星空 WebAPI 客户端适配器
type Client struct {
	baseURL   string
	dbID      string
	user      string
	appID     string
	appSecret string
	client    *http.Client
	mu        sync.Mutex
	loggedIn  bool
}

// NewClient 创建金蝶客户端
func NewClient(baseURL, dbID, user, appID, appSecret string) *Client {
	jar, _ := cookiejar.New(nil)
	return &Client{
		baseURL:   strings.TrimRight(baseURL, "/"),
		dbID:      dbID,
		user:      user,
		appID:     appID,
		appSecret: appSecret,
		client: &http.Client{
			Jar:     jar,
			Timeout: 30 * time.Second,
		},
	}
}

// Login 登录金蝶并维持 Cookie 会话
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	url := c.baseURL + "/k3cloud/Kingdee.BOS.WebApi.ServicesStub.AuthService.ValidateUser.common.kdsvc"
	payload := map[string]interface{}{
		"acctID":    c.dbID,
		"username":  c.user,
		"appId":     c.appID,
		"appSecret": c.appSecret,
		"lcid":      2052,
	}

	bodyBytes, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("kingdee login request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	var res map[string]interface{}
	if err := json.Unmarshal(respBody, &res); err != nil {
		return fmt.Errorf("kingdee login response invalid json: %w", err)
	}

	// LoginResultType == 1 表示登录成功
	if val, ok := res["LoginResultType"].(float64); ok && int(val) == 1 {
		c.loggedIn = true
		return nil
	}

	return fmt.Errorf("kingdee login failed: %s", string(respBody))
}

// AuditDocument 审核金蝶单据
// 🔴 核心绝对红线：必须显式传递 "IsVerifyProcInst": "false"，以绕过金蝶内部工作流校验
func (c *Client) AuditDocument(ctx context.Context, formID, fid string) (bool, error) {
	if !c.loggedIn {
		if err := c.Login(ctx); err != nil {
			return false, err
		}
	}

	success, expired, err := c.auditOnce(ctx, formID, fid)
	if err != nil && expired {
		// 会话过期重连一次重试
		c.loggedIn = false
		if loginErr := c.Login(ctx); loginErr != nil {
			return false, fmt.Errorf("re-login kingdee failed: %w", loginErr)
		}
		success, _, err = c.auditOnce(ctx, formID, fid)
	}

	return success, err
}

func (c *Client) auditOnce(ctx context.Context, formID, fid string) (bool, bool, error) {
	url := c.baseURL + "/k3cloud/Kingdee.BOS.WebApi.ServicesStub.DynamicFormService.Audit.common.kdsvc"

	// 🔴 金蝶 Audit API 规范：Data 参数必须是严格 JSON 字符串，且必须带 IsVerifyProcInst="false"
	dataParams, _ := json.Marshal(map[string]string{
		"Ids":                  fid,
		"IgnoreInterationFlag": "true",
		"NetworkCtrl":          "false",
		"IsVerifyProcInst":     "false", // 🔴 核心约束红线
	})

	payload := map[string]interface{}{
		"parameters": []interface{}{
			formID,
			string(dataParams),
			"",
		},
	}

	payloadBytes, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payloadBytes))
	if err != nil {
		return false, false, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return false, false, fmt.Errorf("kingdee audit request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	respStr := string(respBytes)

	// 检查会话过期提示
	if strings.Contains(respStr, "会话") && (strings.Contains(respStr, "丢失") || strings.Contains(respStr, "过期") || strings.Contains(respStr, "重新登录")) {
		return false, true, fmt.Errorf("session expired")
	}

	var res struct {
		Result struct {
			ResponseStatus struct {
				IsSuccess bool `json:"IsSuccess"`
				Errors    []struct {
					Message string `json:"Message"`
				} `json:"Errors"`
			} `json:"ResponseStatus"`
		} `json:"Result"`
	}

	if err := json.Unmarshal(respBytes, &res); err != nil {
		return false, false, fmt.Errorf("parse audit response json failed: %w, raw: %s", err, respStr)
	}

	if res.Result.ResponseStatus.IsSuccess {
		return true, false, nil
	}

	errMsg := "audit rejected by kingdee"
	if len(res.Result.ResponseStatus.Errors) > 0 {
		errMsg = res.Result.ResponseStatus.Errors[0].Message
	}
	return false, false, fmt.Errorf("kingdee audit error: %s", errMsg)
}
