package system

import "time"

// User 系统用户实体 (对齐 system_users)
type User struct {
	ID         int64  `json:"id"`
	Username   string `json:"username"`
	Password   string `json:"-"` // 严禁序列化输出密码密文
	Nickname   string `json:"nickname"`
	DeptID     int64  `json:"deptId"`
	Email      string `json:"email"`
	Mobile     string `json:"mobile"`
	Sex        int    `json:"sex"`
	Avatar     string `json:"avatar"`
	Status     int    `json:"status"` // 0正常 1停用
	TenantID   int64  `json:"tenantId"`
	FeishuOpen string `json:"feishuOpenId,omitempty"`
}

// UserVO 用户管理前端展示结构
type UserVO struct {
	ID         int64      `json:"id"`
	Username   string     `json:"username"`
	Nickname   string     `json:"nickname"`
	DeptID     int64      `json:"deptId"`
	DeptName   string     `json:"deptName,omitempty"`
	PostIDs    []int64    `json:"postIds"`
	Email      string     `json:"email"`
	Mobile     string     `json:"mobile"`
	Sex        int        `json:"sex"`
	Avatar     string     `json:"avatar"`
	Status     int        `json:"status"`
	Remark     string     `json:"remark"`
	LoginIP    string     `json:"loginIp"`
	LoginDate  *time.Time `json:"loginDate"`
	CreateTime time.Time  `json:"createTime"`
}

// Role 系统角色实体 (对齐 system_role)
type Role struct {
	ID               int64     `json:"id"`
	Name             string    `json:"name"`
	Code             string    `json:"code"`
	Sort             int       `json:"sort"`
	Status           int       `json:"status"`
	Type             int       `json:"type"`
	DataScope        int       `json:"dataScope"`
	DataScopeDeptIDs []int64   `json:"dataScopeDeptIds"`
	Remark           string    `json:"remark"`
	TenantID         int64     `json:"tenantId"`
	CreateTime       time.Time `json:"createTime"`
}

// Menu 系统菜单实体 (对齐 system_menu)
type Menu struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	Permission    string    `json:"permission"`
	Type          int       `json:"type"` // 1目录 2菜单 3按钮
	Sort          int       `json:"sort"`
	ParentID      int64     `json:"parentId"`
	Path          string    `json:"path"`
	Icon          string    `json:"icon"`
	Component     string    `json:"component"`
	ComponentName string    `json:"componentName"`
	Status        int       `json:"status"`
	Visible       bool      `json:"visible"`
	KeepAlive     bool      `json:"keepAlive"`
	AlwaysShow    bool      `json:"alwaysShow"`
	CreateTime    time.Time `json:"createTime"`
}

// MenuTreeNode 前端路由树节点 (1:1 对齐 yudao-ui-admin-vue3)
type MenuTreeNode struct {
	ID            int64           `json:"id"`
	ParentID      int64           `json:"parentId"`
	Name          string          `json:"name"`
	Path          string          `json:"path"`
	Component     string          `json:"component,omitempty"`
	ComponentName string          `json:"componentName,omitempty"`
	Icon          string          `json:"icon"`
	Visible       bool            `json:"visible"`
	KeepAlive     bool            `json:"keepAlive"`
	AlwaysShow    bool            `json:"alwaysShow"`
	Children      []*MenuTreeNode `json:"children"`
}

// Dept 部门实体
type Dept struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	ParentID     int64     `json:"parentId"`
	Sort         int       `json:"sort"`
	LeaderUserID int64     `json:"leaderUserId"`
	Phone        string    `json:"phone"`
	Email        string    `json:"email"`
	Status       int       `json:"status"`
	CreateTime   time.Time `json:"createTime"`
}

// Post 岗位实体
type Post struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Code       string    `json:"code"`
	Sort       int       `json:"sort"`
	Status     int       `json:"status"`
	Remark     string    `json:"remark"`
	TenantID   int64     `json:"tenantId"`
	CreateTime time.Time `json:"createTime"`
}

// DictType 字典类型实体
type DictType struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Type       string    `json:"type"`
	Status     int       `json:"status"`
	Remark     string    `json:"remark"`
	CreateTime time.Time `json:"createTime"`
}

// DictData 字典数据实体
type DictData struct {
	ID         int64     `json:"id"`
	Sort       int       `json:"sort"`
	Label      string    `json:"label"`
	Value      string    `json:"value"`
	DictType   string    `json:"dictType"`
	Status     int       `json:"status"`
	ColorType  string    `json:"colorType"`
	CssClass   string    `json:"cssClass"`
	Remark     string    `json:"remark"`
	CreateTime time.Time `json:"createTime"`
}

// SessionToken 登录会话结构 (存入 Redis)
type SessionToken struct {
	AccessToken  string    `json:"accessToken"`
	RefreshToken string    `json:"refreshToken"`
	UserID       int64     `json:"userId"`
	TenantID     int64     `json:"tenantId"`
	Username     string    `json:"username"`
	ExpiresTime  int64     `json:"expiresTime"`
	CreatedAt    time.Time `json:"createdAt"`
}
