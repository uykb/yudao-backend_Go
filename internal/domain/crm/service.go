package crm

import (
	"context"
	"fmt"
	"time"

	"yw-attendance-engine/internal/domain/workflow"
)

// Service CRM 领域服务
type Service struct {
	customerRepo CustomerRepository
	contractRepo ContractRepository
}

// NewService 创建 CRM 领域服务
func NewService(customerRepo CustomerRepository, contractRepo ContractRepository) *Service {
	return &Service{
		customerRepo: customerRepo,
		contractRepo: contractRepo,
	}
}

// ---- 客户用例 ----

func (s *Service) CreateCustomer(ctx context.Context, c *Customer) error {
	if c.Name == "" {
		return fmt.Errorf("customer name cannot be empty")
	}
	return s.customerRepo.Create(ctx, c)
}

func (s *Service) GetCustomer(ctx context.Context, tenantID, id int64) (*Customer, error) {
	return s.customerRepo.Get(ctx, tenantID, id)
}

func (s *Service) UpdateCustomer(ctx context.Context, c *Customer) error {
	return s.customerRepo.Update(ctx, c)
}

func (s *Service) DeleteCustomer(ctx context.Context, tenantID, id int64) error {
	return s.customerRepo.Delete(ctx, tenantID, id)
}

func (s *Service) PageCustomers(ctx context.Context, tenantID int64, q PageQuery) (*PageResult[Customer], error) {
	return s.customerRepo.Page(ctx, tenantID, q)
}

// ---- 合同用例 ----

func (s *Service) CreateContract(ctx context.Context, c *Contract) error {
	if c.Name == "" {
		return fmt.Errorf("contract name cannot be empty")
	}
	if c.No == "" {
		c.No = fmt.Sprintf("HT%s", time.Now().Format("20060102150405"))
	}
	c.AuditStatus = 0 // 待提交
	return s.contractRepo.Create(ctx, c)
}

func (s *Service) GetContract(ctx context.Context, tenantID, id int64) (*Contract, error) {
	return s.contractRepo.Get(ctx, tenantID, id)
}

func (s *Service) PageContracts(ctx context.Context, tenantID int64, q PageQuery) (*PageResult[Contract], error) {
	return s.contractRepo.Page(ctx, tenantID, q)
}

// SubmitContractForApproval 提交合同审批并构建 Temporal 审批请求载荷
func (s *Service) SubmitContractForApproval(ctx context.Context, tenantID, contractID int64, approvalCode string) (*workflow.ApprovalRequest, error) {
	contract, err := s.contractRepo.Get(ctx, tenantID, contractID)
	if err != nil {
		return nil, fmt.Errorf("contract not found: %w", err)
	}
	if contract == nil {
		return nil, fmt.Errorf("contract %d does not exist", contractID)
	}

	// 更新为审批中状态
	contract.AuditStatus = 1 // 审批中
	if err := s.contractRepo.Update(ctx, contract); err != nil {
		return nil, fmt.Errorf("failed to update contract status: %w", err)
	}

	if approvalCode == "" {
		approvalCode = "APPROVAL_SO_TEST" // 默认预设销售订单审批模板
	}

	wfReq := &workflow.ApprovalRequest{
		WorkflowID:   fmt.Sprintf("contract-approval-%d", contract.ID),
		TenantID:     tenantID,
		BillType:     "SAL_SaleOrder",
		BillNo:       contract.No,
		FID:          fmt.Sprintf("%d", contract.ID),
		ApprovalCode: approvalCode,
		FormDataJSON: fmt.Sprintf(`{"contract_name":"%s","total_price":%.2f}`, contract.Name, contract.TotalPrice),
	}

	return wfReq, nil
}
