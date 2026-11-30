package repositories

import (
	"context"
	"gorm.io/gorm"
	"yw-attendance-engine/internal/domain/crm"
)

// GORMCustomerRepo GORM 客户仓储实现
type GORMCustomerRepo struct {
	db *gorm.DB
}

// NewGORMCustomerRepo 创建客户仓储适配器
func NewGORMCustomerRepo(db *gorm.DB) *GORMCustomerRepo {
	return &GORMCustomerRepo{db: db}
}

func (r *GORMCustomerRepo) Create(ctx context.Context, c *crm.Customer) error {
	return r.db.WithContext(ctx).Create(c).Error
}

func (r *GORMCustomerRepo) Get(ctx context.Context, tenantID, id int64) (*crm.Customer, error) {
	var c crm.Customer
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND id = ? AND deleted = false", tenantID, id).
		First(&c).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &c, err
}

func (r *GORMCustomerRepo) Update(ctx context.Context, c *crm.Customer) error {
	return r.db.WithContext(ctx).
		Where("tenant_id = ? AND id = ?", c.TenantID, c.ID).
		Save(c).Error
}

func (r *GORMCustomerRepo) Delete(ctx context.Context, tenantID, id int64) error {
	return r.db.WithContext(ctx).
		Model(&crm.Customer{}).
		Where("tenant_id = ? AND id = ?", tenantID, id).
		Update("deleted", true).Error
}

func (r *GORMCustomerRepo) Page(ctx context.Context, tenantID int64, q crm.PageQuery) (*crm.PageResult[crm.Customer], error) {
	if q.PageNo <= 0 {
		q.PageNo = 1
	}
	if q.PageSize <= 0 {
		q.PageSize = 10
	}

	db := r.db.WithContext(ctx).Model(&crm.Customer{}).
		Where("tenant_id = ? AND deleted = false", tenantID)

	if q.Name != "" {
		db = db.Where("name LIKE ?", "%"+q.Name+"%")
	}
	if q.Mobile != "" {
		db = db.Where("mobile LIKE ?", "%"+q.Mobile+"%")
	}

	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, err
	}

	var list []crm.Customer
	offset := (q.PageNo - 1) * q.PageSize
	if err := db.Order("id DESC").Offset(offset).Limit(q.PageSize).Find(&list).Error; err != nil {
		return nil, err
	}

	return &crm.PageResult[crm.Customer]{
		List:  list,
		Total: total,
	}, nil
}

// GORMContractRepo GORM 合同仓储实现
type GORMContractRepo struct {
	db *gorm.DB
}

// NewGORMContractRepo 创建合同仓储适配器
func NewGORMContractRepo(db *gorm.DB) *GORMContractRepo {
	return &GORMContractRepo{db: db}
}

func (r *GORMContractRepo) Create(ctx context.Context, c *crm.Contract) error {
	return r.db.WithContext(ctx).Create(c).Error
}

func (r *GORMContractRepo) Get(ctx context.Context, tenantID, id int64) (*crm.Contract, error) {
	var c crm.Contract
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND id = ? AND deleted = false", tenantID, id).
		First(&c).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &c, err
}

func (r *GORMContractRepo) Update(ctx context.Context, c *crm.Contract) error {
	return r.db.WithContext(ctx).
		Where("tenant_id = ? AND id = ?", c.TenantID, c.ID).
		Save(c).Error
}

func (r *GORMContractRepo) Delete(ctx context.Context, tenantID, id int64) error {
	return r.db.WithContext(ctx).
		Model(&crm.Contract{}).
		Where("tenant_id = ? AND id = ?", tenantID, id).
		Update("deleted", true).Error
}

func (r *GORMContractRepo) Page(ctx context.Context, tenantID int64, q crm.PageQuery) (*crm.PageResult[crm.Contract], error) {
	if q.PageNo <= 0 {
		q.PageNo = 1
	}
	if q.PageSize <= 0 {
		q.PageSize = 10
	}

	db := r.db.WithContext(ctx).Model(&crm.Contract{}).
		Where("tenant_id = ? AND deleted = false", tenantID)

	if q.Name != "" {
		db = db.Where("name LIKE ?", "%"+q.Name+"%")
	}

	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, err
	}

	var list []crm.Contract
	offset := (q.PageNo - 1) * q.PageSize
	if err := db.Order("id DESC").Offset(offset).Limit(q.PageSize).Find(&list).Error; err != nil {
		return nil, err
	}

	return &crm.PageResult[crm.Contract]{
		List:  list,
		Total: total,
	}, nil
}
