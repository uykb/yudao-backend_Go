package crm

import "context"

// CustomerRepository 客户仓储端口
type CustomerRepository interface {
	Create(ctx context.Context, c *Customer) error
	Get(ctx context.Context, tenantID, id int64) (*Customer, error)
	Update(ctx context.Context, c *Customer) error
	Delete(ctx context.Context, tenantID, id int64) error
	Page(ctx context.Context, tenantID int64, q PageQuery) (*PageResult[Customer], error)
}

// ContractRepository 合同仓储端口
type ContractRepository interface {
	Create(ctx context.Context, c *Contract) error
	Get(ctx context.Context, tenantID, id int64) (*Contract, error)
	Update(ctx context.Context, c *Contract) error
	Delete(ctx context.Context, tenantID, id int64) error
	Page(ctx context.Context, tenantID int64, q PageQuery) (*PageResult[Contract], error)
}
