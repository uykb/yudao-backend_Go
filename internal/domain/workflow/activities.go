package workflow

import (
	"context"
	"fmt"
)

// FeishuClient 飞书适配器接口 (Ports)
type FeishuClient interface {
	CreateApprovalInstance(ctx context.Context, approvalCode, applicantOpenID, formJSON string) (instanceCode string, err error)
}

// KingdeeClient 金蝶适配器接口 (Ports)
type KingdeeClient interface {
	AuditDocument(ctx context.Context, formID, fid string) (success bool, err error)
}

// Activities Temporal 活动集合
type Activities struct {
	feishuClient  FeishuClient
	kingdeeClient KingdeeClient
}

// NewActivities 创建 Activities 实例
func NewActivities(feishu FeishuClient, kingdee KingdeeClient) *Activities {
	return &Activities{
		feishuClient:  feishu,
		kingdeeClient: kingdee,
	}
}

// SubmitFeishuApprovalActivity 提交创建飞书审批实例 Activity
func (a *Activities) SubmitFeishuApprovalActivity(ctx context.Context, req ApprovalRequest) (string, error) {
	if a.feishuClient == nil {
		return "", fmt.Errorf("feishu client is not initialized")
	}
	instanceCode, err := a.feishuClient.CreateApprovalInstance(ctx, req.ApprovalCode, req.ApplicantOpenID, req.FormDataJSON)
	if err != nil {
		return "", fmt.Errorf("feishu CreateApprovalInstance failed: %w", err)
	}
	return instanceCode, nil
}

// AuditKingdeeDocumentActivity 审核金蝶单据 Activity (严格遵守 IsVerifyProcInst=false 红线)
func (a *Activities) AuditKingdeeDocumentActivity(ctx context.Context, formID, fid string) (bool, error) {
	if a.kingdeeClient == nil {
		return false, fmt.Errorf("kingdee client is not initialized")
	}
	success, err := a.kingdeeClient.AuditDocument(ctx, formID, fid)
	if err != nil {
		return false, fmt.Errorf("kingdee AuditDocument failed: %w", err)
	}
	return success, nil
}
