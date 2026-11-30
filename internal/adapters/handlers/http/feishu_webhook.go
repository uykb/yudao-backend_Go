package http

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.temporal.io/sdk/client"

	"yw-attendance-engine/internal/domain/workflow"
)

// WorkflowManager 工作流与 Signal 调度管理器
type WorkflowManager struct {
	temporalClient client.Client
}

// NewWorkflowManager 创建工作流管理器
func NewWorkflowManager(tc client.Client) *WorkflowManager {
	return &WorkflowManager{temporalClient: tc}
}

// FeishuWebhookHandler 飞书回调 Webhook 处理器
type FeishuWebhookHandler struct {
	wfManager *WorkflowManager
}

// NewFeishuWebhookHandler 创建飞书回调处理器
func NewFeishuWebhookHandler(wm *WorkflowManager) *FeishuWebhookHandler {
	return &FeishuWebhookHandler{wfManager: wm}
}

// RegisterRoutes 注册飞书 Webhook 与流程触发路由
func (h *FeishuWebhookHandler) RegisterRoutes(r *gin.Engine) {
	// 飞书回调网关 (双路径兼容：新根路径与旧生产路径)
	webhookRoutes := []string{
		"/webhook/feishu",
		"/admin-api/crm/feishu/webhook",
	}

	for _, p := range webhookRoutes {
		r.GET(p, func(c *gin.Context) {
			c.String(http.StatusOK, "Feishu Webhook Gateway Online (Go DDD Engine)")
		})
		r.POST(p, h.HandleFeishuCallback)
	}

	// 工作流管理接口 (需携带 tenant-id)
	api := r.Group("/admin-api/workflow")
	{
		api.POST("/approval/start", h.StartApprovalWorkflow)
	}
}

// FeishuCallbackPayload 飞书回调结构
type FeishuCallbackPayload struct {
	// 验证 Challenge 报文
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Token     string `json:"token"`

	// 2.0 事件报文
	Schema string `json:"schema"`
	Header struct {
		EventID    string `json:"event_id"`
		EventType  string `json:"event_type"`
		CreateTime string `json:"create_time"`
		Token      string `json:"token"`
		AppID      string `json:"app_id"`
	} `json:"header"`
	Event struct {
		ApprovalCode string `json:"approval_code"`
		InstanceCode string `json:"instance_code"`
		Status       string `json:"status"` // APPROVED / REJECTED / CANCELED
		CustomKey    string `json:"custom_key"`
		Operator     string `json:"operator"`
		OperateTime  int64  `json:"operate_time"`
		Remark       string `json:"remark"`
	} `json:"event"`
}

// HandleFeishuCallback 处理飞书审批回调并向 Temporal 注入 Signal
func (h *FeishuWebhookHandler) HandleFeishuCallback(c *gin.Context) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "读取请求体失败"})
		return
	}

	var payload FeishuCallbackPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		log.Printf("[WARN] Failed to unmarshal feishu callback: %v, body: %s", err, string(body))
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "ignored"})
		return
	}

	// 1. 处理飞书 URL 验证握手 (Challenge)
	if payload.Type == "url_verification" {
		log.Printf("[INFO] Answering Feishu URL verification challenge: %s", payload.Challenge)
		c.JSON(http.StatusOK, gin.H{"challenge": payload.Challenge})
		return
	}

	// 2. 解析审批实例状态变更事件 (approval_instance)
	eventType := payload.Header.EventType
	if eventType == "approval_instance" || payload.Event.InstanceCode != "" {
		instanceCode := payload.Event.InstanceCode
		status := payload.Event.Status
		remark := payload.Event.Remark
		operator := payload.Event.Operator

		log.Printf("[INFO] Received Feishu Approval Event: instance=%s, status=%s, operator=%s",
			instanceCode, status, operator)

		signal := workflow.ApprovalSignal{
			InstanceCode: instanceCode,
			Status:       status,
			ApproverID:   operator,
			Comment:      remark,
			Timestamp:    time.Now().Unix(),
		}

		// 3. 向挂起的 Temporal 工作流发送 Signal (唤醒流程并驱动金蝶 Audit)
		if h.wfManager != nil && h.wfManager.temporalClient != nil {
			workflowID := payload.Event.CustomKey
			if workflowID == "" {
				workflowID = "approval-" + instanceCode
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			err := h.wfManager.temporalClient.SignalWorkflow(
				ctx,
				workflowID,
				"",
				workflow.SignalFeishuApproval,
				signal,
			)
			if err != nil {
				log.Printf("[ERROR] Failed to send Signal to Temporal workflow %s: %v", workflowID, err)
			} else {
				log.Printf("[SUCCESS] Successfully sent Signal [%s] to Temporal workflow %s",
					status, workflowID)
			}
		}
	}

	// 按照飞书协议必须返回 200 与 {"code": 0}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success"})
}

// StartApprovalWorkflow 手动或系统触发单据审批流
func (h *FeishuWebhookHandler) StartApprovalWorkflow(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	var req workflow.ApprovalRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"code": 400, "msg": "请求参数格式错误: " + err.Error()})
		return
	}

	req.TenantID = tenantID
	if req.WorkflowID == "" {
		req.WorkflowID = "approval-" + req.BillType + "-" + req.FID
	}

	if h.wfManager == nil || h.wfManager.temporalClient == nil {
		c.JSON(http.StatusOK, gin.H{
			"code": 200,
			"msg":  "工作流参数检验通过 (Temporal 引擎处于待命连接态)",
			"data": gin.H{
				"workflow_id": req.WorkflowID,
				"status":      workflow.StatusPendingApproval,
				"request":     req,
			},
		})
		return
	}

	// 启动 Temporal 真实工作流
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	workflowOptions := client.StartWorkflowOptions{
		ID:        req.WorkflowID,
		TaskQueue: workflow.TaskQueueOrderApproval,
	}

	we, err := h.wfManager.temporalClient.ExecuteWorkflow(ctx, workflowOptions, workflow.OrderApprovalWorkflow, req)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"code": 500, "msg": "启动工作流失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 200,
		"msg":  "审批工作流启动成功",
		"data": gin.H{
			"workflow_id": we.GetID(),
			"run_id":      we.GetRunID(),
			"status":      workflow.StatusPendingApproval,
		},
	})
}
