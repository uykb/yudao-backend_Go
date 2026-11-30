package workflow

import (
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/suite"
	"go.temporal.io/sdk/testsuite"
)

type WorkflowTestSuite struct {
	suite.Suite
	testsuite.WorkflowTestSuite
	env *testsuite.TestWorkflowEnvironment
}

func (s *WorkflowTestSuite) SetupTest() {
	s.env = s.NewTestWorkflowEnvironment()
}

func (s *WorkflowTestSuite) AfterTest(suiteName, testName string) {
	s.env.AssertExpectations(s.T())
}

func TestWorkflowTestSuite(t *testing.T) {
	suite.Run(t, new(WorkflowTestSuite))
}

// Test_OrderApprovalWorkflow_Approved 模拟测试：飞书审批同意 -> Temporal Signal 唤醒 -> 驱动金蝶自动审核
func (s *WorkflowTestSuite) Test_OrderApprovalWorkflow_Approved() {
	req := ApprovalRequest{
		WorkflowID:      "order-approval-100523",
		TenantID:        1,
		BillType:        "SAL_SaleOrder",
		BillNo:          "YW26072400537",
		FID:             "100523",
		ApprovalCode:    "APPROVAL_SO_TEST",
		ApplicantOpenID: "ou_test_user_001",
	}

	var acts *Activities

	// 1. Mock 飞书提交 Activity
	s.env.OnActivity(acts.SubmitFeishuApprovalActivity, mock.Anything, req).
		Return("ins_feishu_mock_9988", nil)

	// 2. 模拟延迟 2 小时后飞书回调发送 Signal: APPROVED
	s.env.RegisterDelayedCallback(func() {
		signal := ApprovalSignal{
			InstanceCode: "ins_feishu_mock_9988",
			Status:       "APPROVED",
			ApproverID:   "ou_manager_002",
			Comment:      "同意开工发货",
			Timestamp:    time.Now().Unix(),
		}
		s.env.SignalWorkflow(SignalFeishuApproval, signal)
	}, 2*time.Hour)

	// 3. Mock 金蝶审核 Activity: 必须断言被调用且传入了正确的 BillType 和 FID
	s.env.OnActivity(acts.AuditKingdeeDocumentActivity, mock.Anything, "SAL_SaleOrder", "100523").
		Return(true, nil)

	// 4. 执行工作流
	s.env.ExecuteWorkflow(OrderApprovalWorkflow, req)

	s.True(s.env.IsWorkflowCompleted())
	s.NoError(s.env.GetWorkflowError())

	var result WorkflowResult
	s.NoError(s.env.GetWorkflowResult(&result))

	s.Equal(StatusAuditedKingdee, result.FinalStatus)
	s.True(result.KingdeeAudited)
	s.Equal("ins_feishu_mock_9988", result.FeishuInstanceCode)
	s.Equal("100523", result.FID)
}

// Test_OrderApprovalWorkflow_Rejected 模拟测试：飞书审批驳回 -> 挂起唤醒 -> 拒绝并不触发金蝶审核
func (s *WorkflowTestSuite) Test_OrderApprovalWorkflow_Rejected() {
	req := ApprovalRequest{
		WorkflowID:      "order-approval-100524",
		TenantID:        1,
		BillType:        "SAL_SaleOrder",
		BillNo:          "YW26072400538",
		FID:             "100524",
		ApprovalCode:    "APPROVAL_SO_TEST",
		ApplicantOpenID: "ou_test_user_001",
	}

	var acts *Activities

	// 1. Mock 飞书提交 Activity
	s.env.OnActivity(acts.SubmitFeishuApprovalActivity, mock.Anything, req).
		Return("ins_feishu_mock_9989", nil)

	// 2. 模拟飞书回调发送 Signal: REJECTED
	s.env.RegisterDelayedCallback(func() {
		signal := ApprovalSignal{
			InstanceCode: "ins_feishu_mock_9989",
			Status:       "REJECTED",
			ApproverID:   "ou_manager_002",
			Comment:      "单价过低，请重新核算成本",
			Timestamp:    time.Now().Unix(),
		}
		s.env.SignalWorkflow(SignalFeishuApproval, signal)
	}, 1*time.Hour)

	// 3. 执行工作流 (绝不应该调用 AuditKingdeeDocumentActivity)
	s.env.ExecuteWorkflow(OrderApprovalWorkflow, req)

	s.True(s.env.IsWorkflowCompleted())
	s.NoError(s.env.GetWorkflowError())

	var result WorkflowResult
	s.NoError(s.env.GetWorkflowResult(&result))

	s.Equal(StatusRejected, result.FinalStatus)
	s.False(result.KingdeeAudited)
}
