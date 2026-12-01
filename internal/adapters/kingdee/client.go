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

// KingdeeEmployee 金蝶员工简明信息
type KingdeeEmployee struct {
	UserID   string `json:"userId"`
	Name     string `json:"name"`
	DeptName string `json:"deptName"`
	FID      string `json:"fid"`
}

// Login 登录金蝶并维持 Cookie 会话 (使用 LoginByAppSecret.common.kdsvc)
func (c *Client) Login(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	endpoint := c.baseURL + "/k3cloud/Kingdee.BOS.WebApi.ServicesStub.AuthService.LoginByAppSecret.common.kdsvc"
	payload := map[string]interface{}{
		"acctID":    c.dbID,
		"username":  c.user,
		"appId":     c.appID,
		"appSecret": c.appSecret,
		"lcid":      2052,
	}

	bodyBytes, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("kingdee login request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("kingdee HTTP %d", resp.StatusCode)
	}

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

	msg := "认证未通过"
	if m, ok := res["Message"].(string); ok && m != "" {
		msg = m
	}
	return fmt.Errorf("kingdee login failed: %s", msg)
}

// TestConnection 执行金蝶真实 WebAPI 登录连通性测试
func (c *Client) TestConnection(ctx context.Context) (latencyMs int64, ok bool, message string) {
	start := time.Now()
	err := c.Login(ctx)
	latencyMs = time.Since(start).Milliseconds()
	if err != nil {
		return latencyMs, false, fmt.Sprintf("金蝶连接测试失败 (%dms): %s", latencyMs, err.Error())
	}
	return latencyMs, true, fmt.Sprintf("金蝶 WebAPI 认证连通成功！耗时: %dms (账套: %s)", latencyMs, c.dbID)
}

// QueryEmployees 调用 ExecuteBillQuery 查询金蝶 BD_Empinfo 员工清单
func (c *Client) QueryEmployees(ctx context.Context) ([]KingdeeEmployee, error) {
	if !c.loggedIn {
		if err := c.Login(ctx); err != nil {
			return nil, err
		}
	}

	endpoint := c.baseURL + "/k3cloud/Kingdee.BOS.WebApi.ServicesStub.DynamicFormService.ExecuteBillQuery.common.kdsvc"
	queryParam := map[string]interface{}{
		"FormId":       "BD_Empinfo",
		"FieldKeys":    "FID,FNumber,FName,FPostDept.FName",
		"FilterString": "",
		"TopRowCount":  0,
		"Limit":        500,
	}
	payloadBytes, _ := json.Marshal(map[string]interface{}{
		"parameters": []interface{}{queryParam},
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	var rows [][]interface{}
	if err := json.Unmarshal(respBytes, &rows); err != nil {
		return nil, fmt.Errorf("parse kingdee employee rows failed: %w", err)
	}

	unique := make(map[string]int)
	var out []KingdeeEmployee
	for _, r := range rows {
		if len(r) < 3 {
			continue
		}
		fid := strings.TrimSpace(fmt.Sprintf("%v", r[0]))
		fNumber := strings.TrimSpace(fmt.Sprintf("%v", r[1]))
		fName := strings.TrimSpace(fmt.Sprintf("%v", r[2]))
		deptName := ""
		if len(r) > 3 && r[3] != nil {
			deptName = strings.TrimSpace(fmt.Sprintf("%v", r[3]))
		}
		if fNumber == "" || fNumber == "<nil>" || fName == "" || fName == "<nil>" {
			continue
		}
		if idx, exists := unique[fNumber]; exists {
			if out[idx].DeptName == "" && deptName != "" {
				out[idx].DeptName = deptName
			}
			continue
		}
		unique[fNumber] = len(out)
		out = append(out, KingdeeEmployee{
			UserID:   fNumber,
			Name:     fName,
			DeptName: deptName,
			FID:      fid,
		})
	}
	return out, nil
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
