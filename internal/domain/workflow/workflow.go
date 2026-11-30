package workflow

import (
	"fmt"
	"time"

	"go.temporal.io/sdk/workflow"
)

// OrderApprovalWorkflow 订单与单据端到端审批驱动工作流 (Temporal Workflow-as-Code)
func OrderApprovalWorkflow(ctx workflow.Context, req ApprovalRequest) (*WorkflowResult, error) {
	logger := workflow.GetLogger(ctx)
	logger.Info("Starting OrderApprovalWorkflow", "FID", req.FID, "BillNo", req.BillNo)

	result := &WorkflowResult{
		WorkflowID:  req.WorkflowID,
		FID:         req.FID,
		BillNo:      req.BillNo,
		FinalStatus: StatusPendingApproval,
	}

	// 1. 设置 Activity 超时与重试策略
	ao := workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
	}
	ctx = workflow.WithActivityOptions(ctx, ao)

	// 2. 调用 Activity: 提交创建飞书审批实例 (使用预置模板 Code，严禁通过 API 创建定义)
	var acts *Activities
	var feishuInstanceCode string
	err := workflow.ExecuteActivity(ctx, acts.SubmitFeishuApprovalActivity, req).Get(ctx, &feishuInstanceCode)
	if err != nil {
		logger.Error("Failed to submit Feishu approval instance", "error", err)
		result.Message = fmt.Sprintf("提交飞书审批失败: %v", err)
		return result, err
	}
	result.FeishuInstanceCode = feishuInstanceCode
	logger.Info("Feishu approval instance created", "instanceCode", feishuInstanceCode)

	// 3. 挂起工作流，零 CPU / 零内存开销等待飞书回调 Signal (支持跨越数天至数周，崩溃重启自动在挂起点恢复)
	var signal ApprovalSignal
	signalChan := workflow.GetSignalChannel(ctx, SignalFeishuApproval)
	signalChan.Receive(ctx, &signal)

	logger.Info("Received Feishu approval signal", "status", signal.Status, "approver", signal.ApproverID)

	// 4. 判定审批决议
	if signal.Status == "APPROVED" {
		result.FinalStatus = StatusApproved

		// 5. 审批通过：自动触发金蝶云星空 WebAPI 审核 (Audit)
		// 🔴 核心绝对红线：调用金蝶审核接口必须传 IsVerifyProcInst: "false" 跳过工作流检查
		var audited bool
		err = workflow.ExecuteActivity(ctx, acts.AuditKingdeeDocumentActivity, req.BillType, req.FID).Get(ctx, &audited)
		if err != nil || !audited {
			logger.Error("Failed to audit document in Kingdee", "error", err)
			result.FinalStatus = StatusFailedKingdee
			result.KingdeeAudited = false
			result.Message = fmt.Sprintf("金蝶审核接口调用失败: %v", err)
			return result, nil
		}

		result.FinalStatus = StatusAuditedKingdee
		result.KingdeeAudited = true
		result.Message = "飞书审批通过，金蝶单据已自动成功过账审核"
		logger.Info("Kingdee document successfully audited via workflow", "FID", req.FID)
		return result, nil
	}

	// 审批被驳回或撤回
	result.FinalStatus = StatusRejected
	result.Message = fmt.Sprintf("飞书审批被驳回: %s", signal.Comment)
	logger.Info("Approval rejected by user", "FID", req.FID, "comment", signal.Comment)
	return result, nil
}
