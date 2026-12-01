package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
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

// GetTenantAccessToken 导出获取并缓存 tenant_access_token
func (c *Client) GetTenantAccessToken(ctx context.Context) (string, error) {
	return c.getTenantAccessToken(ctx)
}

// TestConnection 测试飞书开放平台凭证连通性
func (c *Client) TestConnection(ctx context.Context) (latencyMs int64, ok bool, message string) {
	start := time.Now()
	c.mu.Lock()
	c.token = ""
	c.expiresAt = time.Time{}
	c.mu.Unlock()

	_, err := c.getTenantAccessToken(ctx)
	latencyMs = time.Since(start).Milliseconds()
	if err != nil {
		return latencyMs, false, fmt.Sprintf("飞书鉴权失败 (%dms): %s", latencyMs, err.Error())
	}
	return latencyMs, true, fmt.Sprintf("飞书开放平台连通成功！耗时: %dms", latencyMs)
}

// ApprovalWidget 飞书审批模板表单控件定义
type ApprovalWidget struct {
	ID             string `json:"id"`
	CustomID       string `json:"customId"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	Scope          string `json:"scope"`
	ParentWidgetID string `json:"parentWidgetId,omitempty"`
}

// GetApprovalSchema 只读拉取管理后台已配置的飞书审批模板表单控件定义 (不调用创建接口)
func (c *Client) GetApprovalSchema(ctx context.Context, approvalCode string) ([]ApprovalWidget, error) {
	if strings.TrimSpace(approvalCode) == "" {
		return []ApprovalWidget{}, nil
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint := "https://open.feishu.cn/open-apis/approval/v4/approvals/" + url.PathEscape(strings.TrimSpace(approvalCode))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	var res struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Form string `json:"form"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.Code != 0 {
		return []ApprovalWidget{}, nil
	}
	if strings.TrimSpace(res.Data.Form) == "" {
		return []ApprovalWidget{}, nil
	}

	var rawWidgets []struct {
		ID       string `json:"id"`
		CustomID string `json:"custom_id"`
		Name     string `json:"name"`
		Type     string `json:"type"`
		Children []struct {
			ID       string `json:"id"`
			CustomID string `json:"custom_id"`
			Name     string `json:"name"`
			Type     string `json:"type"`
		} `json:"children"`
	}
	if err := json.Unmarshal([]byte(res.Data.Form), &rawWidgets); err != nil {
		return []ApprovalWidget{}, nil
	}

	out := make([]ApprovalWidget, 0, len(rawWidgets))
	for _, w := range rawWidgets {
		if strings.EqualFold(w.Type, "fieldList") {
			for _, ch := range w.Children {
				out = append(out, ApprovalWidget{
					ID:             ch.ID,
					CustomID:       ch.CustomID,
					Name:           ch.Name,
					Type:           ch.Type,
					Scope:          "detail",
					ParentWidgetID: w.ID,
				})
			}
		} else {
			out = append(out, ApprovalWidget{
				ID:       w.ID,
				CustomID: w.CustomID,
				Name:     w.Name,
				Type:     w.Type,
				Scope:    "master",
			})
		}
	}
	return out, nil
}

// DeptRecord 飞书部门镜像记录
type DeptRecord struct {
	DeptID       string
	Name         string
	ParentID     string
	OrderNo      int
	LeaderUserID string
}

// UserRecord 飞书员工镜像记录
type UserRecord struct {
	UserID        string
	UnionID       string
	Name          string
	EnName        string
	Mobile        string
	Email         string
	DepartmentIDs string
	LeaderUserID  string
	Title         string
	EmployeeNo    string
	Avatar        string
}

// FetchOrgSnapshot 拉取飞书全量部门与在职人员快照
func (c *Client) FetchOrgSnapshot(ctx context.Context) ([]DeptRecord, []UserRecord, error) {
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, nil, err
	}

	var depts []DeptRecord
	queue := []string{"0"}
	visitedDepts := map[string]bool{"0": true}

	for len(queue) > 0 {
		parentID := queue[0]
		queue = queue[1:]
		pageToken := ""
		for {
			endpoint := fmt.Sprintf("https://open.feishu.cn/open-apis/contact/v3/departments/%s/children?department_id_type=open_department_id&page_size=50", url.PathEscape(parentID))
			if pageToken != "" {
				endpoint += "&page_token=" + url.QueryEscape(pageToken)
			}
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := c.client.Do(req)
			if err != nil {
				return nil, nil, err
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			var parsed struct {
				Code int    `json:"code"`
				Msg  string `json:"msg"`
				Data struct {
					HasMore   bool   `json:"has_more"`
					PageToken string `json:"page_token"`
					Items     []struct {
						OpenDepartmentID string `json:"open_department_id"`
						Name             string `json:"name"`
						ParentDeptID     string `json:"parent_department_id"`
						Order            string `json:"order"`
						LeaderUserID     string `json:"leader_user_id"`
					} `json:"items"`
				} `json:"data"`
			}
			if err := json.Unmarshal(body, &parsed); err != nil {
				return nil, nil, err
			}
			if parsed.Code != 0 {
				return nil, nil, fmt.Errorf("feishu dept api error [%d]: %s", parsed.Code, parsed.Msg)
			}
			for _, item := range parsed.Data.Items {
				if item.OpenDepartmentID == "" {
					continue
				}
				pID := item.ParentDeptID
				if pID == "" {
					pID = parentID
				}
				depts = append(depts, DeptRecord{
					DeptID:       item.OpenDepartmentID,
					Name:         item.Name,
					ParentID:     pID,
					LeaderUserID: item.LeaderUserID,
				})
				if !visitedDepts[item.OpenDepartmentID] {
					visitedDepts[item.OpenDepartmentID] = true
					queue = append(queue, item.OpenDepartmentID)
				}
			}
			if !parsed.Data.HasMore || parsed.Data.PageToken == "" {
				break
			}
			pageToken = parsed.Data.PageToken
		}
	}

	deptIDs := []string{"0"}
	for _, d := range depts {
		deptIDs = append(deptIDs, d.DeptID)
	}

	userMap := make(map[string]UserRecord)
	for _, dID := range deptIDs {
		pageToken := ""
		for {
			endpoint := fmt.Sprintf("https://open.feishu.cn/open-apis/contact/v3/users/find_by_department?department_id=%s&department_id_type=open_department_id&page_size=50", url.QueryEscape(dID))
			if pageToken != "" {
				endpoint += "&page_token=" + url.QueryEscape(pageToken)
			}
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := c.client.Do(req)
			if err != nil {
				return nil, nil, err
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			var parsed struct {
				Code int    `json:"code"`
				Msg  string `json:"msg"`
				Data struct {
					HasMore   bool   `json:"has_more"`
					PageToken string `json:"page_token"`
					Items     []struct {
						OpenID        string   `json:"open_id"`
						UnionID       string   `json:"union_id"`
						Name          string   `json:"name"`
						EnName        string   `json:"en_name"`
						Mobile        string   `json:"mobile"`
						Email         string   `json:"email"`
						DepartmentIDs []string `json:"department_ids"`
						LeaderUserID  string   `json:"leader_user_id"`
						JobTitle      string   `json:"job_title"`
						EmployeeNo    string   `json:"employee_no"`
						Avatar        struct {
							Avatar72 string `json:"avatar_72"`
						} `json:"avatar"`
					} `json:"items"`
				} `json:"data"`
			}
			if err := json.Unmarshal(body, &parsed); err != nil {
				return nil, nil, err
			}
			if parsed.Code != 0 {
				return nil, nil, fmt.Errorf("feishu users api error [%d]: %s", parsed.Code, parsed.Msg)
			}
			for _, u := range parsed.Data.Items {
				if u.OpenID == "" || u.Name == "" {
					continue
				}
				userMap[u.OpenID] = UserRecord{
					UserID:        u.OpenID,
					UnionID:       u.UnionID,
					Name:          u.Name,
					EnName:        u.EnName,
					Mobile:        u.Mobile,
					Email:         u.Email,
					DepartmentIDs: strings.Join(u.DepartmentIDs, ","),
					LeaderUserID:  u.LeaderUserID,
					Title:         u.JobTitle,
					EmployeeNo:    u.EmployeeNo,
					Avatar:        u.Avatar.Avatar72,
				}
			}
			if !parsed.Data.HasMore || parsed.Data.PageToken == "" {
				break
			}
			pageToken = parsed.Data.PageToken
		}
	}

	users := make([]UserRecord, 0, len(userMap))
	for _, u := range userMap {
		users = append(users, u)
	}
	return depts, users, nil
}
