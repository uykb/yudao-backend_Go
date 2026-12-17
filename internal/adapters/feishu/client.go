package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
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
	Required       bool                   `json:"required"`
	ParentWidgetID string                 `json:"parentWidgetId,omitempty"`
	ParentCustomID string                 `json:"parentCustomId,omitempty"`
	ParentName     string                 `json:"parentName,omitempty"`
	Options        []ApprovalWidgetOption `json:"options,omitempty"`
}

// ApprovalNodeSummary 飞书审批模板流程节点摘要
type ApprovalNodeSummary struct {
	NodeID       string `json:"nodeId"`
	CustomNodeID string `json:"customNodeId,omitempty"`
	Name         string `json:"name"`
	NodeType     string `json:"nodeType"`
	NeedApprover bool   `json:"needApprover"`
}

// ApprovalDefinitionDetail 飞书审批模板完整信息（名称、状态、节点与表单控件）
type ApprovalDefinitionDetail struct {
	ApprovalCode string                `json:"approvalCode"`
	ApprovalName string                `json:"approvalName"`
	Status       string                `json:"status"`
	Widgets      []ApprovalWidget      `json:"widgets"`
	Nodes        []ApprovalNodeSummary `json:"nodes"`
}

func parseWidgetOptions(raw json.RawMessage) []ApprovalWidgetOption {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil
	}
	var rawOpts []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
		Text  string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &rawOpts); err != nil {
		return nil
	}
	opts := make([]ApprovalWidgetOption, 0, len(rawOpts))
	for _, ro := range rawOpts {
		k := strings.TrimSpace(ro.Key)
		if k == "" {
			k = strings.TrimSpace(ro.Value)
		}
		opts = append(opts, ApprovalWidgetOption{
			Key:  k,
			Text: strings.TrimSpace(ro.Text),
		})
	}
	return opts
}

// GetApprovalDetail 只读拉取飞书已有审批模板的名称、状态、流程节点与表单控件定义 (不调用创建接口)
func (c *Client) GetApprovalDetail(ctx context.Context, approvalCode string) (*ApprovalDefinitionDetail, error) {
	code := strings.TrimSpace(approvalCode)
	if code == "" {
		return nil, fmt.Errorf("approvalCode cannot be empty")
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint := "https://open.feishu.cn/open-apis/approval/v4/approvals/" + url.PathEscape(code) + "?locale=zh-CN"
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
			ApprovalName string `json:"approval_name"`
			Status       string `json:"status"`
			Form         string `json:"form"`
			NodeList     []struct {
				NodeID       string `json:"node_id"`
				CustomNodeID string `json:"custom_node_id"`
				Name         string `json:"name"`
				NodeType     string `json:"node_type"`
				NeedApprover bool   `json:"need_approver"`
			} `json:"node_list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("parse feishu schema response failed: %w", err)
	}
	if res.Code != 0 {
		return nil, fmt.Errorf("feishu approval schema error [%d]: %s", res.Code, res.Msg)
	}

	detail := &ApprovalDefinitionDetail{
		ApprovalCode: code,
		ApprovalName: res.Data.ApprovalName,
		Status:       res.Data.Status,
		Widgets:      []ApprovalWidget{},
		Nodes:        make([]ApprovalNodeSummary, 0, len(res.Data.NodeList)),
	}
	for _, n := range res.Data.NodeList {
		detail.Nodes = append(detail.Nodes, ApprovalNodeSummary{
			NodeID:       n.NodeID,
			CustomNodeID: n.CustomNodeID,
			Name:         n.Name,
			NodeType:     n.NodeType,
			NeedApprover: n.NeedApprover,
		})
	}
	if strings.TrimSpace(res.Data.Form) == "" {
		return detail, nil
	}

	var rawWidgets []struct {
		ID       string          `json:"id"`
		CustomID string          `json:"custom_id"`
		Name     string          `json:"name"`
		Type     string          `json:"type"`
		Required bool            `json:"required"`
		Option   json.RawMessage `json:"option"`
		Children []struct {
			ID       string          `json:"id"`
			CustomID string          `json:"custom_id"`
			Name     string          `json:"name"`
			Type     string          `json:"type"`
			Required bool            `json:"required"`
			Option   json.RawMessage `json:"option"`
		} `json:"children"`
	}
	if err := json.Unmarshal([]byte(res.Data.Form), &rawWidgets); err != nil {
		return detail, nil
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
					Required:       ch.Required,
					ParentWidgetID: w.ID,
					ParentCustomID: w.CustomID,
					ParentName:     w.Name,
					Options:        parseWidgetOptions(ch.Option),
				})
			}
		} else {
			out = append(out, ApprovalWidget{
				ID:       w.ID,
				CustomID: w.CustomID,
				Name:     w.Name,
				Type:     w.Type,
				Scope:    "master",
				Required: w.Required,
				Options:  parseWidgetOptions(w.Option),
			})
		}
	}
	detail.Widgets = out
	return detail, nil
}

// GetApprovalSchema 只读拉取管理后台已配置的飞书审批模板表单控件定义 (不调用创建接口)
func (c *Client) GetApprovalSchema(ctx context.Context, approvalCode string) ([]ApprovalWidget, error) {
	detail, err := c.GetApprovalDetail(ctx, approvalCode)
	if err != nil {
		return nil, err
	}
	return detail.Widgets, nil
}

// OverwriteApprovalNode 多级审批节点配置
type OverwriteApprovalNode struct {
	ID               string   `json:"id"`               // 可选，默认 node_approver_1..N
	Name             string   `json:"name"`             // 节点名称，例如 "车间主管初审"
	ApproverStrategy string   `json:"approverStrategy"` // "Personal" | "Supervisor" | "Free"
	NodeType         string   `json:"nodeType"`         // "OR" | "AND" | "SEQUENTIAL"
	ApproverIDs      []string `json:"approverIds"`      // 飞书 open_id (ou_...) 或 user_id
	SupervisorLevel  string   `json:"supervisorLevel"`  // "1".."5"
	CCerIDs          []string `json:"ccerIds"`          // 抄送人 open_id 或 user_id
}

// OverwriteApprovalReq 覆写飞书已有 API 审批定义请求（严禁新建审批定义）
type OverwriteApprovalReq struct {
	ApprovalCode     string                  `json:"approvalCode"`     // 必填：目标已存在的飞书 approval_code
	ApprovalName     string                  `json:"approvalName"`     // 默认："车间代员工请假/补卡申请"
	Description      string                  `json:"description"`      // 审批说明
	FormMode         string                  `json:"formMode"`         // "batch"(默认明细批量) | "simple"(单人简洁)
	ViewerType       string                  `json:"viewerType"`       // "TENANT"(全员, 默认) | "USER"(指定发起人)
	ViewerUserIDs    []string                `json:"viewerUserIds"`    // ViewerType=="USER" 时指定可发起人 ID
	LeaveTypes       []string                `json:"leaveTypes"`       // 可选自定义假别列表
	Nodes            []OverwriteApprovalNode `json:"nodes"`            // 多级可视化审批节点链；为空时回退单节点字段
	ApproverStrategy string                  `json:"approverStrategy"` // "Supervisor"(默认直属主管) | "Personal"(固定审批人) | "Free"(发起人自选)
	ApproverNodeType string                  `json:"approverNodeType"` // "OR"(或签) | "AND"(会签) | "SEQUENTIAL"(依次)
	ApproverIDs      []string                `json:"approverIds"`      // ApproverStrategy=="Personal" 时必填
	SupervisorLevel  string                  `json:"supervisorLevel"`  // ApproverStrategy=="Supervisor" 时默认 "1"
	CCerIDs          []string                `json:"ccerIds"`          // 可选抄送人 user_id / open_id
}

// OverwriteApprovalResult 覆写飞书审批定义返回结果
type OverwriteApprovalResult struct {
	ApprovalCode     string `json:"approvalCode"`
	ApprovalID       string `json:"approvalId,omitempty"`
	ApprovalName     string `json:"approvalName"`
	FormMode         string `json:"formMode"`
	ApproverStrategy string `json:"approverStrategy"`
	WidgetCount      int    `json:"widgetCount"`
}

func cleanIDList(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool)
	for _, raw := range ids {
		for _, part := range strings.Split(raw, ",") {
			id := strings.TrimSpace(part)
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

// BuildProxyLeaveApprovalPayload 构建覆写车间代员工请假/补卡审批定义的请求体（强制要求非空 approval_code）。
func BuildProxyLeaveApprovalPayload(req OverwriteApprovalReq) (map[string]interface{}, string, int, error) {
	code := strings.TrimSpace(req.ApprovalCode)
	if code == "" {
		return nil, "", 0, fmt.Errorf("approvalCode 不能为空：严禁无目标 Code 创建新飞书审批定义")
	}

	approvalName := strings.TrimSpace(req.ApprovalName)
	if approvalName == "" {
		approvalName = "车间代员工请假/补卡申请"
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = "车间经理/主管/领班代一线员工提交请假、补卡、加班及调班申请，审批通过后自动回写考勤系统并重算。"
	}

	formMode := strings.ToLower(strings.TrimSpace(req.FormMode))
	if formMode != "simple" {
		formMode = "batch"
	}

	normalizeStrategy := func(raw string) string {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "personal":
			return "Personal"
		case "free":
			return "Free"
		default:
			return "Supervisor"
		}
	}

	effectiveNodes := make([]OverwriteApprovalNode, 0, len(req.Nodes)+1)
	if len(req.Nodes) > 0 {
		for idx, n := range req.Nodes {
			st := normalizeStrategy(n.ApproverStrategy)
			nName := strings.TrimSpace(n.Name)
			if nName == "" {
				nName = fmt.Sprintf("第%d级审批", idx+1)
			}
			effectiveNodes = append(effectiveNodes, OverwriteApprovalNode{
				ID:               strings.TrimSpace(n.ID),
				Name:             nName,
				ApproverStrategy: st,
				NodeType:         strings.ToUpper(strings.TrimSpace(n.NodeType)),
				ApproverIDs:      cleanIDList(n.ApproverIDs),
				SupervisorLevel:  strings.TrimSpace(n.SupervisorLevel),
				CCerIDs:          cleanIDList(n.CCerIDs),
			})
		}
	} else {
		effectiveNodes = append(effectiveNodes, OverwriteApprovalNode{
			ID:               "node_approver_1",
			Name:             "主管/经理审批",
			ApproverStrategy: normalizeStrategy(req.ApproverStrategy),
			NodeType:         strings.ToUpper(strings.TrimSpace(req.ApproverNodeType)),
			ApproverIDs:      cleanIDList(req.ApproverIDs),
			SupervisorLevel:  strings.TrimSpace(req.SupervisorLevel),
			CCerIDs:          cleanIDList(req.CCerIDs),
		})
	}

	viewerType := strings.ToUpper(strings.TrimSpace(req.ViewerType))
	if viewerType != "USER" {
		viewerType = "TENANT"
	}
	viewerUserIDs := cleanIDList(req.ViewerUserIDs)
	if viewerType == "USER" && len(viewerUserIDs) == 0 {
		return nil, "", 0, fmt.Errorf("可发起人范围为指定成员 (USER) 时请至少选择一名飞书成员")
	}

	var allUserIDs []string
	if viewerType == "USER" {
		allUserIDs = append(allUserIDs, viewerUserIDs...)
	}
	for idx, n := range effectiveNodes {
		if n.ApproverStrategy == "Personal" && len(n.ApproverIDs) == 0 {
			return nil, "", 0, fmt.Errorf("节点「%s」(第%d级) 策略为固定审批人时必须至少选择一名审批人", n.Name, idx+1)
		}
		allUserIDs = append(allUserIDs, n.ApproverIDs...)
		allUserIDs = append(allUserIDs, n.CCerIDs...)
	}

	hasOpenID, hasUserID := false, false
	for _, id := range allUserIDs {
		if strings.HasPrefix(id, "ou_") {
			hasOpenID = true
		} else if id != "" {
			hasUserID = true
		}
	}
	if hasOpenID && hasUserID {
		return nil, "", 0, fmt.Errorf("审批人、抄送人或可发起人 ID 不能混用 open_id (ou_...) 与 user_id，请统一使用同一种 ID 格式")
	}
	userIDType := "user_id"
	if hasOpenID {
		userIDType = "open_id"
	}

	texts := []map[string]string{
		{"key": "@i18n@approval_name", "value": approvalName},
		{"key": "@i18n@approval_desc", "value": desc},
		{"key": "@i18n@w_factory", "value": "所属厂区"},
		{"key": "@i18n@opt_xinhe", "value": "新和厂区"},
		{"key": "@i18n@opt_aotou", "value": "鳌头厂区"},
		{"key": "@i18n@w_apply_type", "value": "申请类型"},
		{"key": "@i18n@opt_leave", "value": "请假"},
		{"key": "@i18n@opt_makeup", "value": "补卡"},
		{"key": "@i18n@opt_overtime", "value": "加班"},
		{"key": "@i18n@opt_shift", "value": "调班"},
		{"key": "@i18n@w_leave_type", "value": "请假类型"},
		{"key": "@i18n@w_proxy_details", "value": "代申请明细"},
		{"key": "@i18n@w_emp_name", "value": "员工姓名"},
		{"key": "@i18n@w_emp_no", "value": "员工工号"},
		{"key": "@i18n@w_date_range", "value": "起止时间"},
		{"key": "@i18n@w_reason", "value": "申请事由"},
	}

	leaveOptions := []map[string]string{
		{"key": "personal", "text": "@i18n@opt_personal"},
		{"key": "sick", "text": "@i18n@opt_sick"},
		{"key": "annual", "text": "@i18n@opt_annual"},
		{"key": "comp", "text": "@i18n@opt_comp"},
		{"key": "bereavement", "text": "@i18n@opt_bereave"},
		{"key": "injury", "text": "@i18n@opt_injury"},
		{"key": "maternity", "text": "@i18n@opt_maternity"},
	}
	defaultLeaveTexts := []map[string]string{
		{"key": "@i18n@opt_personal", "value": "事假"},
		{"key": "@i18n@opt_sick", "value": "病假"},
		{"key": "@i18n@opt_annual", "value": "年假"},
		{"key": "@i18n@opt_comp", "value": "调休"},
		{"key": "@i18n@opt_bereave", "value": "婚丧假"},
		{"key": "@i18n@opt_injury", "value": "工伤"},
		{"key": "@i18n@opt_maternity", "value": "产假"},
	}
	customLeaves := cleanIDList(req.LeaveTypes)
	if len(customLeaves) > 0 {
		leaveOptions = make([]map[string]string, 0, len(customLeaves))
		for idx, lv := range customLeaves {
			i18nKey := fmt.Sprintf("@i18n@opt_lv_%d", idx+1)
			leaveKey := mapLeaveOptionKey(lv, idx+1)
			leaveOptions = append(leaveOptions, map[string]string{"key": leaveKey, "text": i18nKey})
			texts = append(texts, map[string]string{"key": i18nKey, "value": lv})
		}
	} else {
		texts = append(texts, defaultLeaveTexts...)
	}

	detailChildren := []map[string]interface{}{
		{
			"id":        "employee_name",
			"custom_id": "employee_name",
			"name":      "@i18n@w_emp_name",
			"type":      "input",
			"required":  true,
		},
		{
			"id":        "employee_no",
			"custom_id": "employee_no",
			"name":      "@i18n@w_emp_no",
			"type":      "input",
			"required":  false,
		},
		{
			"id":        "date_range",
			"custom_id": "date_range",
			"name":      "@i18n@w_date_range",
			"type":      "dateInterval",
			"required":  true,
			"value": map[string]interface{}{
				"format":              "YYYY-MM-DD hh:mm",
				"intervalAllowModify": false,
			},
		},
		{
			"id":        "reason",
			"custom_id": "reason",
			"name":      "@i18n@w_reason",
			"type":      "textarea",
			"required":  true,
		},
	}

	formWidgets := []map[string]interface{}{
		{
			"id":        "factory_name",
			"custom_id": "factory_name",
			"name":      "@i18n@w_factory",
			"type":      "radioV2",
			"required":  true,
			"value": []map[string]string{
				{"key": "xinhe", "text": "@i18n@opt_xinhe"},
				{"key": "aotou", "text": "@i18n@opt_aotou"},
			},
		},
		{
			"id":        "apply_type",
			"custom_id": "apply_type",
			"name":      "@i18n@w_apply_type",
			"type":      "radioV2",
			"required":  true,
			"value": []map[string]string{
				{"key": "LEAVE", "text": "@i18n@opt_leave"},
				{"key": "MAKEUP", "text": "@i18n@opt_makeup"},
				{"key": "OVERTIME", "text": "@i18n@opt_overtime"},
				{"key": "SHIFT_CHANGE", "text": "@i18n@opt_shift"},
			},
		},
		{
			"id":        "leave_type",
			"custom_id": "leave_type",
			"name":      "@i18n@w_leave_type",
			"type":      "radioV2",
			"required":  false,
			"value":     leaveOptions,
		},
	}

	widgetCount := len(formWidgets)
	if formMode == "batch" {
		formWidgets = append(formWidgets, map[string]interface{}{
			"id":        "proxy_details",
			"custom_id": "proxy_details",
			"name":      "@i18n@w_proxy_details",
			"type":      "fieldList",
			"required":  true,
			"value":     detailChildren,
		})
		widgetCount += len(detailChildren)
	} else {
		formWidgets = append(formWidgets, detailChildren...)
		widgetCount += len(detailChildren)
	}

	formBytes, err := json.Marshal(formWidgets)
	if err != nil {
		return nil, "", 0, fmt.Errorf("marshal form_content failed: %w", err)
	}

	nodeList := make([]map[string]interface{}, 0, len(effectiveNodes)+2)
	nodeList = append(nodeList, map[string]interface{}{"id": "START"})
	for idx, n := range effectiveNodes {
		nodeID := n.ID
		if nodeID == "" {
			nodeID = fmt.Sprintf("node_approver_%d", idx+1)
		}
		i18nKey := fmt.Sprintf("@i18n@node_approver_%d", idx+1)
		texts = append(texts, map[string]string{"key": i18nKey, "value": n.Name})

		nodeType := n.NodeType
		if nodeType != "AND" && nodeType != "OR" && nodeType != "SEQUENTIAL" {
			if n.ApproverStrategy == "Personal" {
				nodeType = "OR"
			} else {
				nodeType = "AND"
			}
		}

		var approvers []map[string]interface{}
		switch n.ApproverStrategy {
		case "Personal":
			for _, id := range n.ApproverIDs {
				approvers = append(approvers, map[string]interface{}{
					"type":    "Personal",
					"user_id": id,
				})
			}
		case "Free":
			approvers = append(approvers, map[string]interface{}{
				"type": "Free",
			})
		default:
			lvl := n.SupervisorLevel
			if lvl == "" {
				lvl = "1"
			}
			approvers = append(approvers, map[string]interface{}{
				"type":  "Supervisor",
				"level": lvl,
			})
		}

		nodeObj := map[string]interface{}{
			"id":        nodeID,
			"name":      i18nKey,
			"node_type": nodeType,
			"approver":  approvers,
		}
		if len(n.CCerIDs) > 0 {
			var ccers []map[string]interface{}
			for _, id := range n.CCerIDs {
				ccers = append(ccers, map[string]interface{}{
					"type":    "Personal",
					"user_id": id,
				})
			}
			nodeObj["ccer"] = ccers
		}
		nodeList = append(nodeList, nodeObj)
	}
	nodeList = append(nodeList, map[string]interface{}{"id": "END"})

	viewers := make([]map[string]string, 0, len(viewerUserIDs)+1)
	if viewerType == "USER" {
		for _, uid := range viewerUserIDs {
			viewers = append(viewers, map[string]string{
				"viewer_type":    "USER",
				"viewer_user_id": uid,
			})
		}
	} else {
		viewers = append(viewers, map[string]string{"viewer_type": "TENANT"})
	}

	payload := map[string]interface{}{
		"approval_code": code,
		"approval_name": "@i18n@approval_name",
		"description":   "@i18n@approval_desc",
		"icon":          1,
		"viewers":       viewers,
		"form": map[string]string{
			"form_content": string(formBytes),
		},
		"node_list": nodeList,
		"settings": map[string]int{
			"revert_interval":       0,
			"revert_option":         0,
			"reject_option":         0,
			"quick_approval_option": 1,
		},
		"config": map[string]bool{
			"can_update_viewer":  true,
			"can_update_form":    true,
			"can_update_process": true,
			"can_update_revert":  true,
		},
		"i18n_resources": []map[string]interface{}{
			{
				"locale":     "zh-CN",
				"is_default": true,
				"texts":      texts,
			},
		},
	}

	return payload, userIDType, widgetCount, nil
}

// OverwriteApprovalDefinition 安全覆写飞书已存在的 API 审批定义。
// 严格遵守红线：执行前必须先 GET 验证目标 approval_code 已存在，绝不允许无目标 Code 新建模板。
func (c *Client) OverwriteApprovalDefinition(ctx context.Context, req OverwriteApprovalReq) (*OverwriteApprovalResult, error) {
	targetCode := strings.TrimSpace(req.ApprovalCode)
	if targetCode == "" {
		return nil, fmt.Errorf("approvalCode 不能为空：严禁新建飞书审批定义")
	}

	payload, userIDType, widgetCount, err := BuildProxyLeaveApprovalPayload(req)
	if err != nil {
		return nil, err
	}

	approvalID, err := c.postOverwriteApprovalPayload(ctx, targetCode, payload, userIDType)
	if err != nil {
		return nil, err
	}

	approvalName := strings.TrimSpace(req.ApprovalName)
	if approvalName == "" {
		approvalName = "车间代员工请假/补卡申请"
	}
	formMode := strings.ToLower(strings.TrimSpace(req.FormMode))
	if formMode != "simple" {
		formMode = "batch"
	}
	strategy := strings.TrimSpace(req.ApproverStrategy)
	if len(req.Nodes) > 0 {
		strategy = strings.TrimSpace(req.Nodes[0].ApproverStrategy)
	}
	switch strings.ToLower(strategy) {
	case "personal":
		strategy = "Personal"
	case "free":
		strategy = "Free"
	default:
		strategy = "Supervisor"
	}

	return &OverwriteApprovalResult{
		ApprovalCode:     targetCode,
		ApprovalID:       approvalID,
		ApprovalName:     approvalName,
		FormMode:         formMode,
		ApproverStrategy: strategy,
		WidgetCount:      widgetCount,
	}, nil
}

func mapLeaveOptionKey(label string, idx int) string {
	switch strings.TrimSpace(label) {
	case "事假":
		return "personal"
	case "病假":
		return "sick"
	case "年假":
		return "annual"
	case "调休":
		return "comp"
	case "婚丧假", "婚假", "丧假":
		return "bereavement"
	case "工伤", "工伤假":
		return "injury"
	case "产假", "陪产假":
		return "maternity"
	default:
		return fmt.Sprintf("leave_%d", idx)
	}
}

// ApprovalFormFieldSpec 通用飞书审批表单控件定义（支持任意模块场景及 fieldList 子表）
type ApprovalFormFieldSpec struct {
	ID         string                  `json:"id"`
	CustomID   string                  `json:"customId"`
	Name       string                  `json:"name"`
	Type       string                  `json:"type"` // input|textarea|number|amount|date|dateInterval|radioV2|checkboxV2|fieldList
	Required   bool                    `json:"required"`
	DateFormat string                  `json:"dateFormat,omitempty"`
	Options    []ApprovalWidgetOption  `json:"options,omitempty"`
	Children   []ApprovalFormFieldSpec `json:"children,omitempty"`
}

// GenericApprovalOverwriteReq 通用模块覆写飞书已有审批定义请求
type GenericApprovalOverwriteReq struct {
	ApprovalCode  string                  `json:"approvalCode"` // 必填：目标已存在的飞书 approval_code
	ApprovalName  string                  `json:"approvalName"`
	Description   string                  `json:"description"`
	Icon          int                     `json:"icon"`
	ViewerType    string                  `json:"viewerType"` // "TENANT" | "USER"
	ViewerUserIDs []string                `json:"viewerUserIds"`
	FormFields    []ApprovalFormFieldSpec `json:"formFields"`
	Nodes         []OverwriteApprovalNode `json:"nodes"`
}

func resolveNodesAndViewers(
	rawNodes []OverwriteApprovalNode,
	viewerTypeRaw string,
	rawViewerUserIDs []string,
) (nodeList []map[string]interface{}, viewers []map[string]string, texts []map[string]string, userIDType string, firstStrategy string, err error) {
	normalizeStrategy := func(raw string) string {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "personal":
			return "Personal"
		case "free":
			return "Free"
		default:
			return "Supervisor"
		}
	}

	effectiveNodes := make([]OverwriteApprovalNode, 0, len(rawNodes))
	for idx, n := range rawNodes {
		nName := strings.TrimSpace(n.Name)
		if nName == "" {
			nName = fmt.Sprintf("第%d级审批", idx+1)
		}
		effectiveNodes = append(effectiveNodes, OverwriteApprovalNode{
			ID:               strings.TrimSpace(n.ID),
			Name:             nName,
			ApproverStrategy: normalizeStrategy(n.ApproverStrategy),
			NodeType:         strings.ToUpper(strings.TrimSpace(n.NodeType)),
			ApproverIDs:      cleanIDList(n.ApproverIDs),
			SupervisorLevel:  strings.TrimSpace(n.SupervisorLevel),
			CCerIDs:          cleanIDList(n.CCerIDs),
		})
	}
	if len(effectiveNodes) == 0 {
		return nil, nil, nil, "", "", fmt.Errorf("审批流程至少需要配置 1 个审批节点")
	}
	firstStrategy = effectiveNodes[0].ApproverStrategy

	viewerType := strings.ToUpper(strings.TrimSpace(viewerTypeRaw))
	if viewerType != "USER" {
		viewerType = "TENANT"
	}
	viewerUserIDs := cleanIDList(rawViewerUserIDs)
	if viewerType == "USER" && len(viewerUserIDs) == 0 {
		return nil, nil, nil, "", "", fmt.Errorf("可发起人范围为指定成员 (USER) 时请至少选择一名飞书成员")
	}

	var allUserIDs []string
	if viewerType == "USER" {
		allUserIDs = append(allUserIDs, viewerUserIDs...)
	}
	for idx, n := range effectiveNodes {
		if n.ApproverStrategy == "Personal" && len(n.ApproverIDs) == 0 {
			return nil, nil, nil, "", "", fmt.Errorf("节点「%s」(第%d级) 策略为固定审批人时必须至少选择一名审批人", n.Name, idx+1)
		}
		allUserIDs = append(allUserIDs, n.ApproverIDs...)
		allUserIDs = append(allUserIDs, n.CCerIDs...)
	}

	hasOpenID, hasUserID := false, false
	for _, id := range allUserIDs {
		if strings.HasPrefix(id, "ou_") {
			hasOpenID = true
		} else if id != "" {
			hasUserID = true
		}
	}
	if hasOpenID && hasUserID {
		return nil, nil, nil, "", "", fmt.Errorf("审批人、抄送人或可发起人 ID 不能混用 open_id (ou_...) 与 user_id，请统一使用同一种 ID 格式")
	}
	userIDType = "user_id"
	if hasOpenID {
		userIDType = "open_id"
	}

	nodeList = make([]map[string]interface{}, 0, len(effectiveNodes)+2)
	nodeList = append(nodeList, map[string]interface{}{"id": "START"})
	for idx, n := range effectiveNodes {
		nodeID := n.ID
		if nodeID == "" {
			nodeID = fmt.Sprintf("node_approver_%d", idx+1)
		}
		i18nKey := fmt.Sprintf("@i18n@node_approver_%d", idx+1)
		texts = append(texts, map[string]string{"key": i18nKey, "value": n.Name})

		nodeType := n.NodeType
		if nodeType != "AND" && nodeType != "OR" && nodeType != "SEQUENTIAL" {
			if n.ApproverStrategy == "Personal" {
				nodeType = "OR"
			} else {
				nodeType = "AND"
			}
		}

		var approvers []map[string]interface{}
		switch n.ApproverStrategy {
		case "Personal":
			for _, id := range n.ApproverIDs {
				approvers = append(approvers, map[string]interface{}{
					"type":    "Personal",
					"user_id": id,
				})
			}
		case "Free":
			approvers = append(approvers, map[string]interface{}{
				"type": "Free",
			})
		default:
			lvl := n.SupervisorLevel
			if lvl == "" {
				lvl = "1"
			}
			approvers = append(approvers, map[string]interface{}{
				"type":  "Supervisor",
				"level": lvl,
			})
		}

		nodeObj := map[string]interface{}{
			"id":        nodeID,
			"name":      i18nKey,
			"node_type": nodeType,
			"approver":  approvers,
		}
		if len(n.CCerIDs) > 0 {
			var ccers []map[string]interface{}
			for _, id := range n.CCerIDs {
				ccers = append(ccers, map[string]interface{}{
					"type":    "Personal",
					"user_id": id,
				})
			}
			nodeObj["ccer"] = ccers
		}
		nodeList = append(nodeList, nodeObj)
	}
	nodeList = append(nodeList, map[string]interface{}{"id": "END"})

	viewers = make([]map[string]string, 0, len(viewerUserIDs)+1)
	if viewerType == "USER" {
		for _, uid := range viewerUserIDs {
			viewers = append(viewers, map[string]string{
				"viewer_type":    "USER",
				"viewer_user_id": uid,
			})
		}
	} else {
		viewers = append(viewers, map[string]string{"viewer_type": "TENANT"})
	}
	return nodeList, viewers, texts, userIDType, firstStrategy, nil
}

// BuildGenericApprovalPayload 根据通用表单控件与多级节点构建飞书覆写审批定义请求体（强制要求非空 approval_code）。
func BuildGenericApprovalPayload(req GenericApprovalOverwriteReq) (map[string]interface{}, string, int, string, error) {
	code := strings.TrimSpace(req.ApprovalCode)
	if code == "" {
		return nil, "", 0, "", fmt.Errorf("approvalCode 不能为空：严禁无目标 Code 创建新飞书审批定义")
	}
	if len(req.FormFields) == 0 {
		return nil, "", 0, "", fmt.Errorf("formFields 不能为空：请至少配置 1 个表单控件")
	}

	approvalName := strings.TrimSpace(req.ApprovalName)
	if approvalName == "" {
		approvalName = "通用业务审批"
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = approvalName
	}

	nodeList, viewers, nodeTexts, userIDType, firstStrategy, err := resolveNodesAndViewers(req.Nodes, req.ViewerType, req.ViewerUserIDs)
	if err != nil {
		return nil, "", 0, "", err
	}

	texts := []map[string]string{
		{"key": "@i18n@approval_name", "value": approvalName},
		{"key": "@i18n@approval_desc", "value": desc},
	}
	texts = append(texts, nodeTexts...)

	fieldSeq := 0
	widgetCount := 0
	var buildField func(f ApprovalFormFieldSpec, isChild bool) (map[string]interface{}, error)
	buildField = func(f ApprovalFormFieldSpec, isChild bool) (map[string]interface{}, error) {
		fieldSeq++
		fName := strings.TrimSpace(f.Name)
		if fName == "" {
			return nil, fmt.Errorf("第 %d 个表单控件名称不能为空", fieldSeq)
		}
		customID := strings.TrimSpace(f.CustomID)
		if customID == "" {
			customID = strings.TrimSpace(f.ID)
		}
		if customID == "" {
			customID = fmt.Sprintf("field_%d", fieldSeq)
		}
		wid := strings.TrimSpace(f.ID)
		if wid == "" {
			wid = customID
		}
		fType := strings.TrimSpace(f.Type)
		if fType == "" {
			fType = "input"
		}

		i18nNameKey := fmt.Sprintf("@i18n@w_fld_%d", fieldSeq)
		texts = append(texts, map[string]string{"key": i18nNameKey, "value": fName})

		entry := map[string]interface{}{
			"id":        wid,
			"custom_id": customID,
			"name":      i18nNameKey,
			"type":      fType,
			"required":  f.Required,
		}

		switch fType {
		case "radioV2", "checkboxV2":
			if len(f.Options) == 0 {
				return nil, fmt.Errorf("控件「%s」(%s) 至少需要 1 个选项", fName, fType)
			}
			opts := make([]map[string]string, 0, len(f.Options))
			for oi, opt := range f.Options {
				optText := strings.TrimSpace(opt.Text)
				if optText == "" {
					optText = strings.TrimSpace(opt.Key)
				}
				if optText == "" {
					return nil, fmt.Errorf("控件「%s」存在空白选项", fName)
				}
				optKey := strings.TrimSpace(opt.Key)
				if optKey == "" {
					optKey = fmt.Sprintf("opt_%d_%d", fieldSeq, oi+1)
				}
				optI18n := fmt.Sprintf("@i18n@opt_f_%d_%d", fieldSeq, oi+1)
				texts = append(texts, map[string]string{"key": optI18n, "value": optText})
				opts = append(opts, map[string]string{"key": optKey, "text": optI18n})
			}
			entry["value"] = opts
			widgetCount++
		case "dateInterval":
			df := strings.TrimSpace(f.DateFormat)
			if df == "" {
				df = "YYYY-MM-DD hh:mm"
			}
			entry["value"] = map[string]interface{}{
				"format":              df,
				"intervalAllowModify": false,
			}
			widgetCount++
		case "date":
			df := strings.TrimSpace(f.DateFormat)
			if df == "" {
				df = "YYYY-MM-DD hh:mm"
			}
			entry["value"] = df
			widgetCount++
		case "amount":
			entry["currency"] = "CNY"
			widgetCount++
		case "fieldList":
			if isChild {
				return nil, fmt.Errorf("明细控件「%s」不能嵌套子明细", fName)
			}
			if len(f.Children) == 0 {
				return nil, fmt.Errorf("明细控件「%s」(fieldList) 至少需要 1 个子控件", fName)
			}
			children := make([]map[string]interface{}, 0, len(f.Children))
			for _, ch := range f.Children {
				cObj, cErr := buildField(ch, true)
				if cErr != nil {
					return nil, cErr
				}
				children = append(children, cObj)
			}
			entry["value"] = children
		default:
			widgetCount++
		}
		return entry, nil
	}

	formWidgets := make([]map[string]interface{}, 0, len(req.FormFields))
	for _, f := range req.FormFields {
		wObj, fErr := buildField(f, false)
		if fErr != nil {
			return nil, "", 0, "", fErr
		}
		formWidgets = append(formWidgets, wObj)
	}

	formBytes, err := json.Marshal(formWidgets)
	if err != nil {
		return nil, "", 0, "", fmt.Errorf("marshal form_content failed: %w", err)
	}

	icon := req.Icon
	if icon <= 0 {
		icon = 1
	}

	payload := map[string]interface{}{
		"approval_code": code,
		"approval_name": "@i18n@approval_name",
		"description":   "@i18n@approval_desc",
		"icon":          icon,
		"viewers":       viewers,
		"form": map[string]string{
			"form_content": string(formBytes),
		},
		"node_list": nodeList,
		"settings": map[string]int{
			"revert_interval":       0,
			"revert_option":         0,
			"reject_option":         0,
			"quick_approval_option": 1,
		},
		"config": map[string]bool{
			"can_update_viewer":  true,
			"can_update_form":    true,
			"can_update_process": true,
			"can_update_revert":  true,
		},
		"i18n_resources": []map[string]interface{}{
			{
				"locale":     "zh-CN",
				"is_default": true,
				"texts":      texts,
			},
		},
	}

	return payload, userIDType, widgetCount, firstStrategy, nil
}

func (c *Client) postOverwriteApprovalPayload(ctx context.Context, targetCode string, payload map[string]interface{}, userIDType string) (string, error) {
	if _, err := c.GetApprovalDetail(ctx, targetCode); err != nil {
		return "", fmt.Errorf("目标审批定义 %s 不存在或无法读取，已中止覆盖操作（严禁新建审批定义）: %w", targetCode, err)
	}

	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return "", err
	}

	endpoint := "https://open.feishu.cn/open-apis/approval/v4/approvals?user_id_type=" + url.QueryEscape(userIDType)
	reqBytes, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBytes))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("call feishu overwrite approval api failed: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	var res struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			ApprovalCode string `json:"approval_code"`
			ApprovalID   string `json:"approval_id"`
		} `json:"data"`
		Error struct {
			FieldViolations []struct {
				Field       string `json:"field"`
				Description string `json:"description"`
			} `json:"field_violations"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("parse feishu overwrite approval response failed: %w", err)
	}
	if res.Code != 0 {
		var details []string
		for _, fv := range res.Error.FieldViolations {
			details = append(details, fmt.Sprintf("%s: %s", fv.Field, fv.Description))
		}
		if len(details) > 0 {
			return "", fmt.Errorf("feishu overwrite approval error [%d]: %s (%s)", res.Code, res.Msg, strings.Join(details, "; "))
		}
		return "", fmt.Errorf("feishu overwrite approval error [%d]: %s", res.Code, res.Msg)
	}
	if strings.TrimSpace(res.Data.ApprovalCode) == "" || !strings.EqualFold(strings.TrimSpace(res.Data.ApprovalCode), targetCode) {
		return "", fmt.Errorf("异常警告：飞书返回的 approval_code (%s) 与目标 (%s) 不一致", res.Data.ApprovalCode, targetCode)
	}
	return res.Data.ApprovalID, nil
}

// OverwriteGenericApprovalDefinition 安全覆写飞书已有审批定义（支持任意模块表单控件与多级节点）。
func (c *Client) OverwriteGenericApprovalDefinition(ctx context.Context, req GenericApprovalOverwriteReq) (*OverwriteApprovalResult, error) {
	targetCode := strings.TrimSpace(req.ApprovalCode)
	if targetCode == "" {
		return nil, fmt.Errorf("approvalCode 不能为空：严禁新建飞书审批定义")
	}
	payload, userIDType, widgetCount, firstStrategy, err := BuildGenericApprovalPayload(req)
	if err != nil {
		return nil, err
	}
	approvalID, err := c.postOverwriteApprovalPayload(ctx, targetCode, payload, userIDType)
	if err != nil {
		return nil, err
	}
	approvalName := strings.TrimSpace(req.ApprovalName)
	if approvalName == "" {
		approvalName = "通用业务审批"
	}
	return &OverwriteApprovalResult{
		ApprovalCode:     targetCode,
		ApprovalID:       approvalID,
		ApprovalName:     approvalName,
		FormMode:         "custom",
		ApproverStrategy: firstStrategy,
		WidgetCount:      widgetCount,
	}, nil
}

// ConvertDetailToFormFields 将 GetApprovalDetail 拉取的扁平控件列表还原为嵌套 fieldList 的可编辑表单定义。
func ConvertDetailToFormFields(widgets []ApprovalWidget) []ApprovalFormFieldSpec {
	var fields []ApprovalFormFieldSpec
	detailGroups := make(map[string]*ApprovalFormFieldSpec)
	var detailOrder []string

	for _, w := range widgets {
		cid := strings.TrimSpace(w.CustomID)
		if cid == "" {
			cid = strings.TrimSpace(w.ID)
		}
		spec := ApprovalFormFieldSpec{
			ID:       cid,
			CustomID: cid,
			Name:     strings.TrimSpace(w.Name),
			Type:     strings.TrimSpace(w.Type),
			Required: w.Required,
			Options:  w.Options,
		}
		if spec.Type == "dateInterval" || spec.Type == "date" {
			spec.DateFormat = "YYYY-MM-DD hh:mm"
		}
		if strings.EqualFold(w.Scope, "detail") && strings.TrimSpace(w.ParentWidgetID) != "" {
			pid := strings.TrimSpace(w.ParentWidgetID)
			grp, exists := detailGroups[pid]
			if !exists {
				grpID := strings.TrimSpace(w.ParentCustomID)
				if grpID == "" {
					grpID = "detail_list"
				}
				grpName := strings.TrimSpace(w.ParentName)
				if grpName == "" {
					grpName = "明细清单"
				}
				grp = &ApprovalFormFieldSpec{
					ID:       grpID,
					CustomID: grpID,
					Name:     grpName,
					Type:     "fieldList",
					Required: false,
				}
				detailGroups[pid] = grp
				detailOrder = append(detailOrder, pid)
			}
			grp.Children = append(grp.Children, spec)
		} else {
			fields = append(fields, spec)
		}
	}
	for idx, pid := range detailOrder {
		grp := detailGroups[pid]
		if idx > 0 && grp.ID == "detail_list" {
			grp.ID = fmt.Sprintf("detail_list_%d", idx+1)
			grp.CustomID = grp.ID
		}
		fields = append(fields, *grp)
	}
	return fields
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
		fmt.Sprintf("https://open.feishu.cn/open-apis/approval/v4/instances/%s", url.PathEscape(strings.TrimSpace(instanceCode))), nil)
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

// CancelApprovalInstance 撤回飞书进行中的审批实例 (POST /open-apis/approval/v4/instances/cancel)
func (c *Client) CancelApprovalInstance(ctx context.Context, approvalCode, instanceCode, userID string) error {
	aCode := strings.TrimSpace(approvalCode)
	iCode := strings.TrimSpace(instanceCode)
	uid := strings.TrimSpace(userID)
	if aCode == "" || iCode == "" || uid == "" {
		return fmt.Errorf("approvalCode, instanceCode and userID are required to cancel feishu instance")
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return err
	}
	idType := "user_id"
	if strings.HasPrefix(uid, "ou_") {
		idType = "open_id"
	}
	payload := map[string]string{
		"approval_code": aCode,
		"instance_code": iCode,
		"user_id":       uid,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := "https://open.feishu.cn/open-apis/approval/v4/instances/cancel?user_id_type=" + url.QueryEscape(idType)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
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
		return fmt.Errorf("decode feishu cancel approval instance failed: %w", err)
	}
	if parsed.Code != 0 {
		return fmt.Errorf("feishu cancel approval instance error [%d]: %s", parsed.Code, parsed.Msg)
	}
	return nil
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
		endpoint := fmt.Sprintf("https://open.feishu.cn/open-apis/contact/v3/functional_roles/%s/members?user_id_type=user_id&page_size=50", url.PathEscape(strings.TrimSpace(roleID)))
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

// QueryAttendanceUserStats 调用飞书 /attendance/v1/user_stats_datas/query 查询区间考勤统计（按 200 人上限分片）
func (c *Client) QueryAttendanceUserStats(
	ctx context.Context,
	userIDs []string,
	startDate, endDate, operatorUserID string,
) ([]AttendanceUserStatData, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	var startDateVal interface{} = startDate
	if n, err := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(startDate), "-", "")); err == nil {
		startDateVal = n
	}
	var endDateVal interface{} = endDate
	if n, err := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(endDate), "-", "")); err == nil {
		endDateVal = n
	}

	const batchSize = 200
	var all []AttendanceUserStatData
	for i := 0; i < len(userIDs); i += batchSize {
		end := i + batchSize
		if end > len(userIDs) {
			end = len(userIDs)
		}
		payload := map[string]interface{}{
			"locale":             "zh",
			"stats_type":         "month",
			"start_date":         startDateVal,
			"end_date":           endDateVal,
			"user_ids":           userIDs[i:end],
			"need_history":       true,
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
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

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
		all = append(all, parsed.Data.UserDatas...)
	}
	return all, nil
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

const defaultReportQueryWindowSeconds int64 = 7 * 86400

// splitReportTimeWindows 将 [startUnix, endUnix] 拆分为连续不重叠的时间窗口，
// 每个窗口跨度不超过 maxWindowSeconds（下一窗口从 prevEnd + 1 开始）。
func splitReportTimeWindows(startUnix, endUnix int64, maxWindowSeconds int64) [][2]int64 {
	if endUnix < startUnix {
		return nil
	}
	if maxWindowSeconds <= 0 {
		maxWindowSeconds = defaultReportQueryWindowSeconds
	}
	var windows [][2]int64
	for cur := startUnix; cur <= endUnix; {
		winEnd := cur + maxWindowSeconds - 1
		if winEnd > endUnix || winEnd < cur {
			winEnd = endUnix
		}
		windows = append(windows, [2]int64{cur, winEnd})
		if winEnd == endUnix {
			break
		}
		cur = winEnd + 1
	}
	return windows
}

// dedupReportTasks 按 TaskID（非空优先）或 FromUserID|CommitTime 对汇报任务去重并保留原始顺序。
func dedupReportTasks(tasks []ReportTask) []ReportTask {
	if len(tasks) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tasks))
	out := make([]ReportTask, 0, len(tasks))
	for _, t := range tasks {
		key := strings.TrimSpace(t.TaskID)
		if key != "" {
			key = "id:" + key
		} else {
			key = fmt.Sprintf("u:%s|%d", strings.TrimSpace(t.FromUserID), t.CommitTime)
		}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, t)
	}
	return out
}

// QueryReportTasks 分页查询飞书汇报已提交任务 (POST /open-apis/report/v1/tasks/query)
// 按 7 天窗口切分时间范围并去重，支持跨周/跨月长周期查询。
func (c *Client) QueryReportTasks(ctx context.Context, ruleID string, commitStartUnix, commitEndUnix int64) ([]ReportTask, error) {
	windows := splitReportTimeWindows(commitStartUnix, commitEndUnix, defaultReportQueryWindowSeconds)
	if len(windows) == 0 {
		return nil, nil
	}
	token, err := c.getTenantAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	var allTasks []ReportTask
	trimmedRuleID := strings.TrimSpace(ruleID)

	for _, w := range windows {
		pageToken := ""
		for page := 0; page < 200; page++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			payload := map[string]interface{}{
				"commit_start_time": w[0],
				"commit_end_time":   w[1],
				"page_token":        pageToken,
				"page_size":         20,
			}
			if trimmedRuleID != "" {
				payload["rule_id"] = trimmedRuleID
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
	}
	return dedupReportTasks(allTasks), nil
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
