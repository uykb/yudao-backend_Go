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
	}
	trimmedID := strings.TrimSpace(applicantOpenID)
	if strings.HasPrefix(trimmedID, "ou_") {
		payload["open_id"] = trimmedID
	} else if trimmedID != "" {
		payload["user_id"] = trimmedID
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

// ApprovalWidgetOption 单选/多选控件选项
type ApprovalWidgetOption struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

// ApprovalWidget 飞书审批模板表单控件定义
type ApprovalWidget struct {
	ID             string                 `json:"id"`
	CustomID       string                 `json:"customId"`
	Name           string                 `json:"name"`
	Type           string                 `json:"type"`
	Scope          string                 `json:"scope"`
	ParentWidgetID string                 `json:"parentWidgetId,omitempty"`
	Options        []ApprovalWidgetOption `json:"options,omitempty"`
}

// GetApprovalSchema 只读拉取管理后台已配置的飞书审批模板表单控件定义 (不调用创建接口)
func (c *Client) GetApprovalSchema(ctx context.Context, approvalCode string) ([]ApprovalWidget, error) {
	if strings.TrimSpace(approvalCode) == "" {
		return []ApprovalWidget{}, fmt.Errorf("approvalCode cannot be empty")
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
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("parse feishu schema response failed: %w", err)
	}
	if res.Code != 0 {
		return nil, fmt.Errorf("feishu approval schema error [%d]: %s", res.Code, res.Msg)
	}
	if strings.TrimSpace(res.Data.Form) == "" {
		return []ApprovalWidget{}, nil
	}

	var rawWidgets []struct {
		ID       string                 `json:"id"`
		CustomID string                 `json:"custom_id"`
		Name     string                 `json:"name"`
		Type     string                 `json:"type"`
		Option   []ApprovalWidgetOption `json:"option"`
		Children []struct {
			ID       string                 `json:"id"`
			CustomID string                 `json:"custom_id"`
			Name     string                 `json:"name"`
			Type     string                 `json:"type"`
			Option   []ApprovalWidgetOption `json:"option"`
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
					Options:        ch.Option,
				})
			}
		} else {
			out = append(out, ApprovalWidget{
				ID:       w.ID,
				CustomID: w.CustomID,
				Name:     w.Name,
				Type:     w.Type,
				Scope:    "master",
				Options:  w.Option,
			})
		}
	}
	return out, nil
}

// SubscribeApproval 订阅飞书已有审批定义的事件回调 (POST /open-apis/approval/v4/approvals/{approval_code}/subscribe)
func (c *Client) SubscribeApproval(ctx context.Context, approvalCode string) error {
	code := strings.TrimSpace(approvalCode)
	if code == "" {
		return fmt.Errorf("approvalCode cannot be empty")
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return err
	}
	endpoint := "https://open.feishu.cn/open-apis/approval/v4/approvals/" + url.PathEscape(code) + "/subscribe"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte("{}")))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var res struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return fmt.Errorf("parse subscribe approval response failed: %w", err)
	}
	if res.Code == 0 || res.Code == 1390007 ||
		strings.Contains(strings.ToLower(res.Msg), "already") ||
		strings.Contains(res.Msg, "已订阅") {
		return nil
	}
	return fmt.Errorf("feishu subscribe approval error [%d]: %s", res.Code, res.Msg)
}

// ListApprovalInstanceCodes 分页查询时间窗内的飞书审批实例 Code 列表，用于回调漏失兜底对齐
func (c *Client) ListApprovalInstanceCodes(ctx context.Context, approvalCode string, startTimeMs, endTimeMs int64) ([]string, error) {
	code := strings.TrimSpace(approvalCode)
	if code == "" {
		return nil, fmt.Errorf("approvalCode cannot be empty")
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}

	var allCodes []string
	pageToken := ""
	for {
		endpoint := fmt.Sprintf(
			"https://open.feishu.cn/open-apis/approval/v4/instances?approval_code=%s&start_time=%d&end_time=%d&page_size=100",
			url.QueryEscape(code), startTimeMs, endTimeMs,
		)
		if pageToken != "" {
			endpoint += "&page_token=" + url.QueryEscape(pageToken)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := c.client.Do(req)
		if err != nil {
			return nil, err
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		var parsed struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				InstanceCodeList []string `json:"instance_code_list"`
				PageToken        string   `json:"page_token"`
				HasMore          bool     `json:"has_more"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, fmt.Errorf("decode list approval instances failed: %w", err)
		}
		if parsed.Code != 0 {
			return nil, fmt.Errorf("feishu list approval instances error [%d]: %s", parsed.Code, parsed.Msg)
		}
		allCodes = append(allCodes, parsed.Data.InstanceCodeList...)
		if !parsed.Data.HasMore || parsed.Data.PageToken == "" {
			break
		}
		pageToken = parsed.Data.PageToken
	}
	return allCodes, nil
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

// ApprovalInstanceDetail 飞书审批实例详情（只读查询，用于解析领班/经理代申请表单）
type ApprovalInstanceDetail struct {
	ApprovalCode string `json:"approval_code"`
	ApprovalName string `json:"approval_name"`
	InstanceCode string `json:"instance_code"`
	Status       string `json:"status"`
	UserID       string `json:"user_id"`
	OpenID       string `json:"open_id"`
	Form         string `json:"form"` // JSON 数组字符串
}

// GetApprovalInstance 查询飞书审批实例详情 (GET /open-apis/approval/v4/instances/{instanceCode})
func (c *Client) GetApprovalInstance(ctx context.Context, instanceCode string) (*ApprovalInstanceDetail, error) {
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("https://open.feishu.cn/open-apis/approval/v4/instances/%s", strings.TrimSpace(instanceCode)), nil)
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
	var parsed struct {
		Code int                    `json:"code"`
		Msg  string                 `json:"msg"`
		Data ApprovalInstanceDetail `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode feishu approval instance failed: %w", err)
	}
	if parsed.Code != 0 {
		return nil, fmt.Errorf("feishu approval instance api error [%d]: %s", parsed.Code, parsed.Msg)
	}
	return &parsed.Data, nil
}

// SendGroupWebhookCard 通过飞书群自定义机器人 Webhook 发送交互式 Markdown 卡片
func SendGroupWebhookCard(ctx context.Context, webhookURL, title, markdown string) error {
	return SendGroupWebhookCardWithColor(ctx, webhookURL, title, "orange", markdown)
}

// SendGroupWebhookCardWithColor 支持自定义标题模板色 (green/blue/orange/red/grey) 发送群卡片
func SendGroupWebhookCardWithColor(ctx context.Context, webhookURL, title, templateColor, markdown string) error {
	target := strings.TrimSpace(webhookURL)
	if target == "" {
		return fmt.Errorf("feishu group webhook url is empty")
	}
	color := strings.TrimSpace(templateColor)
	if color == "" {
		color = "orange"
	}
	payload := map[string]interface{}{
		"msg_type": "interactive",
		"card": map[string]interface{}{
			"config": map[string]interface{}{
				"wide_screen_mode": true,
			},
			"header": map[string]interface{}{
				"title": map[string]interface{}{
					"tag":     "plain_text",
					"content": title,
				},
				"template": color,
			},
			"elements": []map[string]interface{}{
				{
					"tag":     "markdown",
					"content": markdown,
				},
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	cli := &http.Client{Timeout: 10 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var res struct {
		Code          int    `json:"code"`
		StatusCode    int    `json:"StatusCode"`
		Msg           string `json:"msg"`
		StatusMessage string `json:"StatusMessage"`
	}
	_ = json.Unmarshal(body, &res)
	if resp.StatusCode >= 300 || res.Code != 0 || res.StatusCode != 0 {
		msg := res.Msg
		if msg == "" {
			msg = res.StatusMessage
		}
		return fmt.Errorf("feishu group webhook failed (http=%d, code=%d/%d): %s", resp.StatusCode, res.Code, res.StatusCode, msg)
	}
	return nil
}

// GetFunctionalRoleMembers 分页获取飞书功能角色成员 user_id 列表
func (c *Client) GetFunctionalRoleMembers(ctx context.Context, roleID string) ([]string, error) {
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	var allUserIDs []string
	pageToken := ""

	for {
		endpoint := fmt.Sprintf("https://open.feishu.cn/open-apis/contact/v3/functional_roles/%s/members?user_id_type=user_id&page_size=50", strings.TrimSpace(roleID))
		if pageToken != "" {
			endpoint += "&page_token=" + pageToken
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := c.client.Do(req)
		if err != nil {
			return nil, err
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		var parsed struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				Members []struct {
					UserID string `json:"user_id"`
				} `json:"members"`
				HasMore   bool   `json:"has_more"`
				PageToken string `json:"page_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, fmt.Errorf("decode role members failed: %w", err)
		}
		if parsed.Code != 0 {
			return nil, fmt.Errorf("feishu role members api error [%d]: %s", parsed.Code, parsed.Msg)
		}
		for _, m := range parsed.Data.Members {
			if strings.TrimSpace(m.UserID) != "" {
				allUserIDs = append(allUserIDs, strings.TrimSpace(m.UserID))
			}
		}
		if !parsed.Data.HasMore || parsed.Data.PageToken == "" {
			break
		}
		pageToken = parsed.Data.PageToken
	}
	return allUserIDs, nil
}

// AttendanceUserStatField 飞书考勤统计单字段
type AttendanceUserStatField struct {
	Code  string `json:"code"`
	Title string `json:"title"`
	Value string `json:"value"`
}

// AttendanceUserStatData 飞书考勤统计单人数据
type AttendanceUserStatData struct {
	Name   string                    `json:"name"`
	UserID string                    `json:"user_id"`
	Datas  []AttendanceUserStatField `json:"datas"`
}

// QueryAttendanceUserStats 调用飞书 /attendance/v1/user_stats_datas/query 查询区间考勤统计
func (c *Client) QueryAttendanceUserStats(
	ctx context.Context,
	userIDs []string,
	startDate, endDate, operatorUserID string,
) ([]AttendanceUserStatData, error) {
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	payload := map[string]interface{}{
		"locale":             "zh",
		"stats_type":         "month",
		"start_date":         startDate,
		"end_date":           endDate,
		"user_ids":           userIDs,
		"need_histor":        true,
		"current_group_only": true,
		"user_id":            strings.TrimSpace(operatorUserID),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://open.feishu.cn/open-apis/attendance/v1/user_stats_datas/query?employee_type=employee_id",
		bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var parsed struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			UserDatas []AttendanceUserStatData `json:"user_datas"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode attendance stats failed: %w", err)
	}
	if parsed.Code != 0 {
		return nil, fmt.Errorf("feishu attendance stats api error [%d]: %s", parsed.Code, parsed.Msg)
	}
	return parsed.Data.UserDatas, nil
}

// SendInteractiveCardToChat 通过飞书应用机器人向指定群聊发送交互式卡片 (/im/v1/messages)
func (c *Client) SendInteractiveCardToChat(ctx context.Context, chatID, cardJSON string) error {
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return err
	}
	payload := map[string]interface{}{
		"receive_id": strings.TrimSpace(chatID),
		"msg_type":   "interactive",
		"content":    cardJSON,
		"uuid":       fmt.Sprintf("rank-%d", time.Now().UnixNano()),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://open.feishu.cn/open-apis/im/v1/messages?receive_id_type=chat_id",
		bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var parsed struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fmt.Errorf("decode send message resp failed: %w", err)
	}
	if parsed.Code != 0 {
		return fmt.Errorf("feishu send interactive card failed [%d]: %s", parsed.Code, parsed.Msg)
	}
	return nil
}

// SendRawInteractiveCardToWebhook 通过飞书群自定义机器人 Webhook URL 发送原始交互式卡片 JSON
func SendRawInteractiveCardToWebhook(ctx context.Context, webhookURL, cardJSON string) error {
	target := strings.TrimSpace(webhookURL)
	if target == "" {
		return fmt.Errorf("feishu bot webhook url is empty")
	}
	payload := struct {
		MsgType string          `json:"msg_type"`
		Card    json.RawMessage `json:"card"`
	}{
		MsgType: "interactive",
		Card:    json.RawMessage(cardJSON),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	cli := &http.Client{Timeout: 10 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var res struct {
		Code          int    `json:"code"`
		StatusCode    int    `json:"StatusCode"`
		Msg           string `json:"msg"`
		StatusMessage string `json:"StatusMessage"`
	}
	_ = json.Unmarshal(body, &res)
	if resp.StatusCode >= 300 || res.Code != 0 || res.StatusCode != 0 {
		msg := res.Msg
		if msg == "" {
			msg = res.StatusMessage
		}
		return fmt.Errorf("feishu bot webhook failed (http=%d, code=%d/%d): %s", resp.StatusCode, res.Code, res.StatusCode, msg)
	}
	return nil
}

// ReportRule 飞书汇报规则定义
type ReportRule struct {
	RuleID            string   `json:"rule_id"`
	Name              string   `json:"name"`
	FromUserIDs       []string `json:"from_user_ids"`
	FromDepartmentIDs []string `json:"from_department_ids"`
	ToChatIDs         []string `json:"to_chat_ids"`
	IsDeleted         int      `json:"is_deleted"`
}

// QueryReportRules 查询飞书汇报规则 (GET /open-apis/report/v1/rules/query)
func (c *Client) QueryReportRules(ctx context.Context, ruleName string) ([]ReportRule, error) {
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint := "https://open.feishu.cn/open-apis/report/v1/rules/query?include_deleted=0&user_id_type=user_id"
	if rn := strings.TrimSpace(ruleName); rn != "" {
		endpoint += "&rule_name=" + urlQueryEscape(rn)
	}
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
	var parsed struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Rules []ReportRule `json:"rules"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode report rules failed: %w", err)
	}
	if parsed.Code != 0 {
		return nil, fmt.Errorf("feishu report rules api error [%d]: %s", parsed.Code, parsed.Msg)
	}
	return parsed.Data.Rules, nil
}

// ReportTaskContent 汇报表单单字段内容
type ReportTaskContent struct {
	FieldID    string `json:"field_id"`
	FieldName  string `json:"field_name"`
	FieldValue string `json:"field_value"`
}

// ReportTask 飞书汇报已提交任务明细
type ReportTask struct {
	TaskID         string              `json:"task_id"`
	RuleID         string              `json:"rule_id"`
	RuleName       string              `json:"rule_name"`
	FromUserID     string              `json:"from_user_id"`
	FromUserName   string              `json:"from_user_name"`
	DepartmentName string              `json:"department_name"`
	CommitTime     int64               `json:"commit_time"`
	Contents       []ReportTaskContent `json:"contents"`
}

// QueryReportTasks 分页查询飞书汇报已提交任务 (POST /open-apis/report/v1/tasks/query)
func (c *Client) QueryReportTasks(ctx context.Context, ruleID string, commitStartUnix, commitEndUnix int64) ([]ReportTask, error) {
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	var allTasks []ReportTask
	pageToken := ""

	for page := 0; page < 50; page++ {
		payload := map[string]interface{}{
			"commit_start_time": commitStartUnix,
			"commit_end_time":   commitEndUnix,
			"page_token":        pageToken,
			"page_size":         20,
		}
		if rid := strings.TrimSpace(ruleID); rid != "" {
			payload["rule_id"] = rid
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			"https://open.feishu.cn/open-apis/report/v1/tasks/query?user_id_type=user_id",
			bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")

		resp, err := c.client.Do(req)
		if err != nil {
			return nil, err
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		var parsed struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				Items     []ReportTask `json:"items"`
				HasMore   bool         `json:"has_more"`
				PageToken string       `json:"page_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, fmt.Errorf("decode report tasks failed: %w", err)
		}
		if parsed.Code != 0 {
			return nil, fmt.Errorf("feishu report tasks api error [%d]: %s", parsed.Code, parsed.Msg)
		}
		allTasks = append(allTasks, parsed.Data.Items...)
		if !parsed.Data.HasMore || parsed.Data.PageToken == "" {
			break
		}
		pageToken = parsed.Data.PageToken
	}
	return allTasks, nil
}

// SimpleUser 简化飞书用户（用于汇报应交人员展开）
type SimpleUser struct {
	UserID string
	Name   string
}

// GetDepartmentUsers 查询指定部门下的成员 (user_id + name)
func (c *Client) GetDepartmentUsers(ctx context.Context, deptID string) ([]SimpleUser, error) {
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	deptIDType := "department_id"
	if strings.HasPrefix(strings.TrimSpace(deptID), "od-") {
		deptIDType = "open_department_id"
	}
	var users []SimpleUser
	pageToken := ""
	for {
		endpoint := fmt.Sprintf("https://open.feishu.cn/open-apis/contact/v3/users/find_by_department?department_id=%s&department_id_type=%s&user_id_type=user_id&page_size=50",
			urlQueryEscape(strings.TrimSpace(deptID)), deptIDType)
		if pageToken != "" {
			endpoint += "&page_token=" + pageToken
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := c.client.Do(req)
		if err != nil {
			return nil, err
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		var parsed struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				Items []struct {
					UserID string `json:"user_id"`
					Name   string `json:"name"`
				} `json:"items"`
				HasMore   bool   `json:"has_more"`
				PageToken string `json:"page_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, err
		}
		if parsed.Code != 0 {
			return nil, fmt.Errorf("feishu dept users api error [%d]: %s", parsed.Code, parsed.Msg)
		}
		for _, u := range parsed.Data.Items {
			if u.UserID != "" {
				users = append(users, SimpleUser{UserID: u.UserID, Name: u.Name})
			}
		}
		if !parsed.Data.HasMore || parsed.Data.PageToken == "" {
			break
		}
		pageToken = parsed.Data.PageToken
	}
	return users, nil
}

// GetUserNameByID 通过 user_id 查询姓名
func (c *Client) GetUserNameByID(ctx context.Context, userID string) string {
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return userID
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("https://open.feishu.cn/open-apis/contact/v3/users/%s?user_id_type=user_id", urlQueryEscape(strings.TrimSpace(userID))), nil)
	if err != nil {
		return userID
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.client.Do(req)
	if err != nil {
		return userID
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var parsed struct {
		Code int `json:"code"`
		Data struct {
			User struct {
				Name string `json:"name"`
			} `json:"user"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.Code == 0 && strings.TrimSpace(parsed.Data.User.Name) != "" {
		return strings.TrimSpace(parsed.Data.User.Name)
	}
	return userID
}

func urlQueryEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
