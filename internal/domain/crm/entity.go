package crm

import (
	"database/sql/driver"
	"encoding/json"
	"time"
)

// BitBool 适配 MySQL bit(1) 字段，向前端输出标准布尔值 JSON
type BitBool bool

func (b *BitBool) Scan(src interface{}) error {
	if src == nil {
		*b = false
		return nil
	}
	switch v := src.(type) {
	case []byte:
		*b = len(v) > 0 && v[0] == 1
	case int64:
		*b = BitBool(v == 1)
	case bool:
		*b = BitBool(v)
	default:
		*b = false
	}
	return nil
}

func (b BitBool) Value() (driver.Value, error) {
	return bool(b), nil
}

func (b BitBool) MarshalJSON() ([]byte, error) {
	return json.Marshal(bool(b))
}

func (b *BitBool) UnmarshalJSON(data []byte) error {
	var val bool
	if err := json.Unmarshal(data, &val); err == nil {
		*b = BitBool(val)
		return nil
	}
	var intVal int
	if err := json.Unmarshal(data, &intVal); err == nil {
		*b = BitBool(intVal == 1)
		return nil
	}
	*b = false
	return nil
}

// Customer 客户核心领域实体 (对齐 crm_customer 表)
type Customer struct {
	ID             int64      `json:"id" gorm:"primaryKey;autoIncrement"`
	TenantID       int64      `json:"tenant_id" gorm:"column:tenant_id;default:1"`
	Name           string     `json:"name" gorm:"column:name"`
	FollowUpStatus BitBool    `json:"follow_up_status" gorm:"column:follow_up_status"`
	Mobile         string     `json:"mobile" gorm:"column:mobile"`
	Telephone      string     `json:"telephone" gorm:"column:telephone"`
	Wechat         string     `json:"wechat" gorm:"column:wechat"`
	Email          string     `json:"email" gorm:"column:email"`
	AreaID         int        `json:"area_id" gorm:"column:area_id"`
	DetailAddress  string     `json:"detail_address" gorm:"column:detail_address"`
	IndustryID     int        `json:"industry_id" gorm:"column:industry_id"`
	Level          int        `json:"level" gorm:"column:level"`
	Source         int        `json:"source" gorm:"column:source"`
	Remark         string     `json:"remark" gorm:"column:remark"`
	OwnerUserID    int64      `json:"owner_user_id" gorm:"column:owner_user_id"`
	LockStatus     BitBool    `json:"lock_status" gorm:"column:lock_status"`
	DealStatus     BitBool    `json:"deal_status" gorm:"column:deal_status"`
	Creator        string     `json:"creator" gorm:"column:creator"`
	CreateTime     time.Time  `json:"create_time" gorm:"column:create_time;autoCreateTime"`
	Updater        string     `json:"updater" gorm:"column:updater"`
	UpdateTime     time.Time  `json:"update_time" gorm:"column:update_time;autoUpdateTime"`
	Deleted        BitBool    `json:"deleted" gorm:"column:deleted;default:false"`
}

func (Customer) TableName() string {
	return "crm_customer"
}

// Contract 合同核心领域实体 (对齐 crm_contract 表)
type Contract struct {
	ID                int64      `json:"id" gorm:"primaryKey;autoIncrement"`
	TenantID          int64      `json:"tenant_id" gorm:"column:tenant_id;default:1"`
	Name              string     `json:"name" gorm:"column:name"`
	No                string     `json:"no" gorm:"column:no"`
	CustomerID        int64      `json:"customer_id" gorm:"column:customer_id"`
	BusinessID        int64      `json:"business_id" gorm:"column:business_id"`
	OwnerUserID       int64      `json:"owner_user_id" gorm:"column:owner_user_id"`
	ProcessInstanceID string     `json:"process_instance_id" gorm:"column:process_instance_id"`
	AuditStatus       int        `json:"audit_status" gorm:"column:audit_status"` // 0待提交 1审批中 2已通过 3已驳回
	OrderDate         *time.Time `json:"order_date" gorm:"column:order_date"`
	StartTime         *time.Time `json:"start_time" gorm:"column:start_time"`
	EndTime           *time.Time `json:"end_time" gorm:"column:end_time"`
	TotalPrice        float64    `json:"total_price" gorm:"column:total_price"`
	SignContactID     int64      `json:"sign_contact_id" gorm:"column:sign_contact_id"`
	SignUserID        int64      `json:"sign_user_id" gorm:"column:sign_user_id"`
	Remark            string     `json:"remark" gorm:"column:remark"`
	Creator           string     `json:"creator" gorm:"column:creator"`
	CreateTime        time.Time  `json:"create_time" gorm:"column:create_time;autoCreateTime"`
	Updater           string     `json:"updater" gorm:"column:updater"`
	UpdateTime        time.Time  `json:"update_time" gorm:"column:update_time;autoUpdateTime"`
	Deleted           BitBool    `json:"deleted" gorm:"column:deleted;default:false"`
}

func (Contract) TableName() string {
	return "crm_contract"
}

// PageQuery 分页查询基础模型
type PageQuery struct {
	PageNo   int    `json:"pageNo" form:"pageNo"`
	PageSize int    `json:"pageSize" form:"pageSize"`
	Name     string `json:"name" form:"name"`
	Mobile   string `json:"mobile" form:"mobile"`
}

// PageResult 通用分页结果返回模型 (完全对齐前端 CommonResult<PageResult<T>>)
type PageResult[T any] struct {
	List  []T   `json:"list"`
	Total int64 `json:"total"`
}
