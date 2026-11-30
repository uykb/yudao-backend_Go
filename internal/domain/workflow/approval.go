package workflow

// ApprovalStatus 审批流状态定义
type ApprovalStatus string

const (
	StatusPendingApproval ApprovalStatus = "PENDING_APPROVAL"
	StatusApproved        ApprovalStatus = "APPROVED"
	StatusRejected        ApprovalStatus = "REJECTED"
	StatusAuditedKingdee  ApprovalStatus = "AUDITED_KINGDEE"
	StatusFailedKingdee   ApprovalStatus = "FAILED_KINGDEE"
)

const (
	// SignalFeishuApproval 飞书审批回调 Signal 频道名
	SignalFeishuApproval = "FeishuApprovalSignal"
	// TaskQueueOrderApproval 订单审批工作流任务队列
	TaskQueueOrderApproval = "ORDER_APPROVAL_TASK_QUEUE"
)

// ApprovalRequest 审批工作流启动请求参数
type ApprovalRequest struct {
	WorkflowID      string `json:"workflow_id"`
	TenantID        int64  `json:"tenant_id"`
	BillType        string `json:"bill_type"`         // 金蝶表单ID, 例如: SAL_SaleOrder
	BillNo          string `json:"bill_no"`           // 金蝶单据编号, 例如: YW26072400537
	FID             string `json:"fid"`               // 金蝶单据内码 FID, 例如: 100523
	ApprovalCode    string `json:"approval_code"`     // 飞书预设审批定义 Code (严禁通过 API 创建)
	ApplicantOpenID string `json:"applicant_open_id"` // 发起人飞书 open_id
	FormDataJSON    string `json:"form_data_json"`    // 审批表单控件内容 JSON
}

// ApprovalSignal 飞书审批回调 Signal 载荷
type ApprovalSignal struct {
	InstanceCode string `json:"instance_code"` // 飞书审批实例 Code
	Status       string `json:"status"`        // APPROVED / REJECTED / CANCELED
	ApproverID   string `json:"approver_id"`
	Comment      string `json:"comment"`
	Timestamp    int64  `json:"timestamp"`
}

// WorkflowResult 工作流执行结果
type WorkflowResult struct {
	WorkflowID         string         `json:"workflow_id"`
	FID                string         `json:"fid"`
	BillNo             string         `json:"bill_no"`
	FeishuInstanceCode string         `json:"feishu_instance_code"`
	FinalStatus        ApprovalStatus `json:"final_status"`
	KingdeeAudited     bool           `json:"kingdee_audited"`
	Message            string         `json:"message"`
}
