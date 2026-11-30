package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// Client 飞书开放平台客户端适配器
type Client struct {
	appID     string
	appSecret string
	client    *http.Client

	mu        sync.RWMutex
	token     string
	expiresAt time.Time
}

// NewClient 创建飞书客户端
func NewClient(appID, appSecret string) *Client {
	return &Client{
		appID:     appID,
		appSecret: appSecret,
		client:    &http.Client{Timeout: 30 * time.Second},
	}
}

// getTenantAccessToken 获取并缓存 tenant_access_token
func (c *Client) getTenantAccessToken(ctx context.Context) (string, error) {
	c.mu.RLock()
	if c.token != "" && time.Now().Before(c.expiresAt) {
		token := c.token
		c.mu.RUnlock()
		return token, nil
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()

	// Double check
	if c.token != "" && time.Now().Before(c.expiresAt) {
		return c.token, nil
	}

	url := "https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal"
	reqBody, _ := json.Marshal(map[string]string{
		"app_id":     c.appID,
		"app_secret": c.appSecret,
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("feishu auth request failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var res struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("parse feishu auth response failed: %w", err)
	}
	if res.Code != 0 {
		return "", fmt.Errorf("feishu auth error [%d]: %s", res.Code, res.Msg)
	}

	c.token = res.TenantAccessToken
	c.expiresAt = time.Now().Add(time.Duration(res.Expire-300) * time.Second) // 提前5分钟换期
	return c.token, nil
}

// CreateApprovalInstance 提交创建飞书审批实例
// 严格遵守红线：仅发起已在管理后台配置好的 approval_code 实例，绝不调用创建定义 API
func (c *Client) CreateApprovalInstance(ctx context.Context, approvalCode, applicantOpenID, formJSON string) (string, error) {
	if approvalCode == "" {
		return "", fmt.Errorf("approvalCode cannot be empty")
	}

	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return "", err
	}

	url := "https://open.feishu.cn/open-apis/approval/v4/instances"
	payload := map[string]interface{}{
		"approval_code": approvalCode,
		"open_id":       applicantOpenID,
	}
	if formJSON != "" {
		payload["form"] = formJSON
	}

	reqBytes, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("call feishu instance api failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var res struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			InstanceCode string `json:"instance_code"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("parse feishu instance response failed: %w", err)
	}
	if res.Code != 0 {
		return "", fmt.Errorf("feishu instance error [%d]: %s", res.Code, res.Msg)
	}

	return res.Data.InstanceCode, nil
}
