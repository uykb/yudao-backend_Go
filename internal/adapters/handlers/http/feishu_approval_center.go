package http

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
	"yw-attendance-engine/internal/adapters/feishu"
)

const (
	ApprovalModuleAttendanceProxy = "attendance_proxy"
	ApprovalModuleKingdeeERP      = "kingdee_erp"
	ApprovalModuleCustom          = "custom"
)

// ApprovalFieldMapping 描述飞书控件到业务 API 字段的对齐关系
type ApprovalFieldMapping struct {
	WidgetCustomID string `json:"widgetCustomId"`
	WidgetName     string `json:"widgetName,omitempty"`
	Scope          string `json:"scope,omitempty"` // "master" | "detail"
	TargetField    string `json:"targetField"`
	Transform      string `json:"transform,omitempty"` // "direct" | "number" | "option_key" | "option_text" | "rfc3339"
	DefaultValue   string `json:"defaultValue,omitempty"`
	Required       bool   `json:"required,omitempty"`
}

// ApprovalViewerConfig 定义谁可以在飞书发起该审批
type ApprovalViewerConfig struct {
	ViewerType    string   `json:"viewerType"` // "TENANT" | "USER"
	ViewerUserIDs []string `json:"viewerUserIds"`
}

// FeishuApprovalDefRecord 统一审批配置中心存储结构
type FeishuApprovalDefRecord struct {
	ID             int64                          `json:"id"`
	ModuleCode     string                         `json:"moduleCode"`
	BizCode        string                         `json:"bizCode"`
	ApprovalCode   string                         `json:"approvalCode"`
	ApprovalName   string                         `json:"approvalName"`
	Description    string                         `json:"description"`
	FormFields     []feishu.ApprovalFormFieldSpec `json:"formFields"`
	Nodes          []feishu.OverwriteApprovalNode `json:"nodes"`
	ViewerConfig   ApprovalViewerConfig           `json:"viewerConfig"`
	FieldMappings  []ApprovalFieldMapping         `json:"fieldMappings"`
	TargetConfig   map[string]interface{}         `json:"targetConfig"`
	Subscribed     bool                           `json:"subscribed"`
	Enabled        bool                           `json:"enabled"`
	LastSyncTime   string                         `json:"lastSyncTime"`
	LastSyncStatus string                         `json:"lastSyncStatus"`
}

// FeishuApprovalPreset 模块场景预设模板
type FeishuApprovalPreset struct {
	ModuleCode    string                         `json:"moduleCode"`
	ModuleLabel   string                         `json:"moduleLabel"`
	BizCode       string                         `json:"bizCode"`
	Title         string                         `json:"title"`
	Description   string                         `json:"description"`
	FormFields    []feishu.ApprovalFormFieldSpec `json:"formFields"`
	FieldMappings []ApprovalFieldMapping         `json:"fieldMappings"`
	TargetConfig  map[string]interface{}         `json:"targetConfig"`
}

// FeishuApprovalModuleCallback 可插拔的模块审批回调处理器
type FeishuApprovalModuleCallback func(
	ctx context.Context,
	def *FeishuApprovalDefRecord,
	approvalCode, instanceCode, status, operator string,
	mappedFields map[string]interface{},
)

// FeishuApprovalCenterHandler 通用模块化飞书审批配置中心与事件分发器
type FeishuApprovalCenterHandler struct {
	store          *db.Store
	attUI          *AttendanceUIHandler
	mu             sync.RWMutex
	moduleHandlers map[string]FeishuApprovalModuleCallback
}

// NewFeishuApprovalCenterHandler 创建通用审批配置中心处理器并自动初始化表与已有模板纳管
func NewFeishuApprovalCenterHandler(store *db.Store, attUI *AttendanceUIHandler) *FeishuApprovalCenterHandler {
	h := &FeishuApprovalCenterHandler{
		store:          store,
		attUI:          attUI,
		moduleHandlers: make(map[string]FeishuApprovalModuleCallback),
	}
	h.ensureTableAndSeedDefaults()
	return h
}

// RegisterModuleHandler 注册业务模块审批状态回调（如 kingdee_erp 或新开发模块）
func (h *FeishuApprovalCenterHandler) RegisterModuleHandler(moduleCode string, fn FeishuApprovalModuleCallback) {
	if fn == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(moduleCode))
	h.mu.Lock()
	h.moduleHandlers[key] = fn
	h.mu.Unlock()
}

// RegisterRoutes 注册 /admin-api/bpm/feishu-approval 相关接口
func (h *FeishuApprovalCenterHandler) RegisterRoutes(r *gin.Engine) {
	grp := r.Group("/admin-api/bpm/feishu-approval")
	{
		grp.GET("/presets", h.GetPresets)
		grp.GET("/list", h.ListDefinitions)
		grp.GET("/get", h.GetDefinition)
		grp.POST("/save", h.SaveDefinition)
		grp.DELETE("/delete", h.DeleteDefinition)
		grp.POST("/import-from-feishu", h.ImportFromFeishu)
		grp.POST("/publish", h.PublishDefinition)
		grp.POST("/subscribe", h.SubscribeDefinition)
	}
}

func (h *FeishuApprovalCenterHandler) ensureTableAndSeedDefaults() {
	if h.store == nil || h.store.WriteDB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, _ = h.store.ExecWrite(ctx, `
		CREATE TABLE IF NOT EXISTS feishu_approval_definition (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tenant_id INTEGER NOT NULL DEFAULT 1,
			module_code TEXT NOT NULL DEFAULT 'custom',
			biz_code TEXT NOT NULL DEFAULT '',
			approval_code TEXT NOT NULL,
			approval_name TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			form_schema_json TEXT NOT NULL DEFAULT '[]',
			flow_nodes_json TEXT NOT NULL DEFAULT '[]',
			viewer_config_json TEXT NOT NULL DEFAULT '{}',
			field_mappings_json TEXT NOT NULL DEFAULT '[]',
			target_config_json TEXT NOT NULL DEFAULT '{}',
			subscribed INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			last_sync_time TEXT NOT NULL DEFAULT '',
			last_sync_status TEXT NOT NULL DEFAULT '',
			creator TEXT NOT NULL DEFAULT '',
			create_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
			update_time TEXT NOT NULL DEFAULT (datetime('now', '+8 hours')),
			deleted INTEGER NOT NULL DEFAULT 0,
			UNIQUE (tenant_id, approval_code)
		)`)

	// 将已绑定在 attendance_feishu_config 的 approval_code 自动纳管到通用中心
	rows, err := h.store.ReadDB.QueryContext(ctx, `
		SELECT tenant_id, factory_name, COALESCE(proxy_approval_code,'')
		FROM attendance_feishu_config
		WHERE deleted = 0 AND COALESCE(proxy_approval_code,'') != ''`)
	if err != nil || rows == nil {
		return
	}
	type seedEntry struct {
		tenantID  int64
		factories []string
	}
	seeds := make(map[string]*seedEntry)
	for rows.Next() {
		var tid int64
		var fac, rawCodes string
		if rows.Scan(&tid, &fac, &rawCodes) != nil {
			continue
		}
		for _, code := range splitApprovalCodes(rawCodes) {
			k := fmt.Sprintf("%d::%s", tid, code)
			if seeds[k] == nil {
				seeds[k] = &seedEntry{tenantID: tid}
			}
			seeds[k].factories = append(seeds[k].factories, fac)
		}
	}
	rows.Close()

	presets := buildFeishuApprovalPresets()
	attPreset := presets[0]
	for k, entry := range seeds {
		parts := strings.SplitN(k, "::", 2)
		code := parts[1]
		var existing int
		_ = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT COUNT(1) FROM feishu_approval_definition
			WHERE tenant_id = ? AND approval_code = ? AND deleted = 0`, entry.tenantID, code).Scan(&existing)
		if existing > 0 {
			continue
		}

		// 若之前已在 sys_kv_cache 保存过交互式流程，优先合并恢复
		nodes := []feishu.OverwriteApprovalNode{{
			Name:             "主管/经理审批",
			ApproverStrategy: "Supervisor",
			NodeType:         "AND",
			SupervisorLevel:  "1",
		}}
		viewers := ApprovalViewerConfig{ViewerType: "TENANT", ViewerUserIDs: []string{}}
		appName := "车间代员工请假/补卡申请"
		appDesc := attPreset.Description
		var kvRaw string
		kvKey := fmt.Sprintf("feishu_approval_flow:%d:%s", entry.tenantID, code)
		if h.store.ReadDB.QueryRowContext(ctx, `SELECT v FROM sys_kv_cache WHERE k = ? LIMIT 1`, kvKey).Scan(&kvRaw) == nil && kvRaw != "" {
			var kvCfg struct {
				ApprovalName  string                         `json:"approvalName"`
				Description   string                         `json:"description"`
				ViewerType    string                         `json:"viewerType"`
				ViewerUserIDs []string                       `json:"viewerUserIds"`
				Nodes         []feishu.OverwriteApprovalNode `json:"nodes"`
			}
			if json.Unmarshal([]byte(kvRaw), &kvCfg) == nil {
				if strings.TrimSpace(kvCfg.ApprovalName) != "" {
					appName = kvCfg.ApprovalName
				}
				if strings.TrimSpace(kvCfg.Description) != "" {
					appDesc = kvCfg.Description
				}
				if kvCfg.ViewerType == "USER" {
					viewers.ViewerType = "USER"
					viewers.ViewerUserIDs = kvCfg.ViewerUserIDs
				}
				if len(kvCfg.Nodes) > 0 {
					nodes = kvCfg.Nodes
				}
			}
		}

		targetCfg := map[string]interface{}{
			"bindFactories": entry.factories,
		}
		fBytes, _ := json.Marshal(attPreset.FormFields)
		nBytes, _ := json.Marshal(nodes)
		vBytes, _ := json.Marshal(viewers)
		mBytes, _ := json.Marshal(attPreset.FieldMappings)
		tBytes, _ := json.Marshal(targetCfg)

		_, _ = h.store.ExecWrite(ctx, `
			INSERT INTO feishu_approval_definition (
				tenant_id, module_code, biz_code, approval_code, approval_name, description,
				form_schema_json, flow_nodes_json, viewer_config_json, field_mappings_json,
				target_config_json, subscribed, enabled, deleted
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 1, 0)
			ON CONFLICT (tenant_id, approval_code) DO NOTHING`,
			entry.tenantID, ApprovalModuleAttendanceProxy, attPreset.BizCode, code,
			appName, appDesc, string(fBytes), string(nBytes), string(vBytes),
			string(mBytes), string(tBytes))
	}
}

func buildFeishuApprovalPresets() []FeishuApprovalPreset {
	workshopLeaveOpts := []feishu.ApprovalWidgetOption{
		{Key: "personal", Text: "事假"},
		{Key: "sick", Text: "病假"},
		{Key: "annual", Text: "年假"},
		{Key: "comp", Text: "调休"},
		{Key: "bereavement", Text: "婚丧假"},
		{Key: "injury", Text: "工伤"},
		{Key: "maternity", Text: "产假"},
	}
	workshopFactoryOpts := []feishu.ApprovalWidgetOption{
		{Key: "xinhe", Text: "新和厂区"},
		{Key: "aotou", Text: "鳌头厂区"},
	}
	workshopApplyOpts := []feishu.ApprovalWidgetOption{
		{Key: "LEAVE", Text: "请假"},
		{Key: "MAKEUP", Text: "补卡"},
		{Key: "OVERTIME", Text: "加班"},
		{Key: "SHIFT_CHANGE", Text: "调班"},
	}
	empChildren := []feishu.ApprovalFormFieldSpec{
		{ID: "employee_name", CustomID: "employee_name", Name: "员工姓名", Type: "input", Required: true},
		{ID: "employee_no", CustomID: "employee_no", Name: "员工工号", Type: "input", Required: false},
		{ID: "date_range", CustomID: "date_range", Name: "起止时间", Type: "dateInterval", Required: true, DateFormat: "YYYY-MM-DD hh:mm"},
		{ID: "reason", CustomID: "reason", Name: "申请事由", Type: "textarea", Required: true},
	}
	attMappings := []ApprovalFieldMapping{
		{WidgetCustomID: "factory_name", WidgetName: "所属厂区", Scope: "master", TargetField: "factoryName", Transform: "option_key", Required: true},
		{WidgetCustomID: "apply_type", WidgetName: "申请类型", Scope: "master", TargetField: "applyType", Transform: "option_key", Required: true},
		{WidgetCustomID: "leave_type", WidgetName: "请假类型", Scope: "master", TargetField: "leaveType", Transform: "option_text"},
		{WidgetCustomID: "employee_name", WidgetName: "员工姓名", Scope: "detail", TargetField: "employeeName", Transform: "direct", Required: true},
		{WidgetCustomID: "employee_no", WidgetName: "员工工号", Scope: "detail", TargetField: "employeeNo", Transform: "direct"},
		{WidgetCustomID: "date_range", WidgetName: "起止时间", Scope: "detail", TargetField: "startTime,endTime", Transform: "rfc3339", Required: true},
		{WidgetCustomID: "reason", WidgetName: "申请事由", Scope: "detail", TargetField: "reason", Transform: "direct", Required: true},
	}

	batchFields := []feishu.ApprovalFormFieldSpec{
		{ID: "factory_name", CustomID: "factory_name", Name: "所属厂区", Type: "radioV2", Required: true, Options: workshopFactoryOpts},
		{ID: "apply_type", CustomID: "apply_type", Name: "申请类型", Type: "radioV2", Required: true, Options: workshopApplyOpts},
		{ID: "leave_type", CustomID: "leave_type", Name: "请假类型", Type: "radioV2", Required: false, Options: workshopLeaveOpts},
		{ID: "proxy_details", CustomID: "proxy_details", Name: "代申请明细", Type: "fieldList", Required: true, Children: empChildren},
	}

	simpleFields := []feishu.ApprovalFormFieldSpec{
		{ID: "factory_name", CustomID: "factory_name", Name: "所属厂区", Type: "radioV2", Required: true, Options: workshopFactoryOpts},
		{ID: "apply_type", CustomID: "apply_type", Name: "申请类型", Type: "radioV2", Required: true, Options: workshopApplyOpts},
		{ID: "leave_type", CustomID: "leave_type", Name: "请假类型", Type: "radioV2", Required: false, Options: workshopLeaveOpts},
	}
	simpleFields = append(simpleFields, empChildren...)
	simpleMappings := make([]ApprovalFieldMapping, 0, len(attMappings))
	for _, m := range attMappings {
		cp := m
		cp.Scope = "master"
		simpleMappings = append(simpleMappings, cp)
	}

	return []FeishuApprovalPreset{
		{
			ModuleCode:    ApprovalModuleAttendanceProxy,
			ModuleLabel:   "车间考勤代申请",
			BizCode:       "workshop_proxy_leave",
			Title:         "车间代员工请假/补卡（明细批量版）",
			Description:   "车间经理/主管/领班代一线员工提交请假、补卡、加班及调班申请，审批通过后自动回写考勤系统并重算。",
			FormFields:    batchFields,
			FieldMappings: attMappings,
			TargetConfig:  map[string]interface{}{"bindFactories": []string{"新和厂区", "鳌头厂区"}},
		},
		{
			ModuleCode:    ApprovalModuleAttendanceProxy,
			ModuleLabel:   "车间考勤代申请",
			BizCode:       "workshop_proxy_simple",
			Title:         "车间代员工请假/补卡（单人简洁版）",
			Description:   "单人单次考勤代申请，平铺表单无明细子表，适合单笔快速发起。",
			FormFields:    simpleFields,
			FieldMappings: simpleMappings,
			TargetConfig:  map[string]interface{}{"bindFactories": []string{"新和厂区", "鳌头厂区"}},
		},
		{
			ModuleCode:  ApprovalModuleKingdeeERP,
			ModuleLabel: "金蝶云星空 ERP 对接",
			BizCode:     "kingdee_sal_order",
			Title:       "金蝶销售订单审核 (SAL_SaleOrder)",
			Description: "飞书审批通过后按字段映射对齐金蝶云星空销售订单字段并调用 Audit（强制携带 IsVerifyProcInst: false）。",
			FormFields: []feishu.ApprovalFormFieldSpec{
				{ID: "bill_no", CustomID: "bill_no", Name: "金蝶单据编号", Type: "input", Required: true},
				{ID: "customer_name", CustomID: "customer_name", Name: "客户名称/编码", Type: "input", Required: true},
				{ID: "total_amount", CustomID: "total_amount", Name: "订单总金额", Type: "amount", Required: true},
				{ID: "order_date", CustomID: "order_date", Name: "下单日期", Type: "date", Required: true, DateFormat: "YYYY-MM-DD"},
				{
					ID: "order_items", CustomID: "order_items", Name: "订单物料明细", Type: "fieldList", Required: true,
					Children: []feishu.ApprovalFormFieldSpec{
						{ID: "material_code", CustomID: "material_code", Name: "物料编码", Type: "input", Required: true},
						{ID: "qty", CustomID: "qty", Name: "数量", Type: "number", Required: true},
						{ID: "amount", CustomID: "amount", Name: "含税金额", Type: "amount", Required: false},
					},
				},
				{ID: "remark", CustomID: "remark", Name: "备注说明", Type: "textarea", Required: false},
			},
			FieldMappings: []ApprovalFieldMapping{
				{WidgetCustomID: "bill_no", WidgetName: "金蝶单据编号", Scope: "master", TargetField: "FBillNo", Transform: "direct", Required: true},
				{WidgetCustomID: "customer_name", WidgetName: "客户名称/编码", Scope: "master", TargetField: "FCustId", Transform: "direct", Required: true},
				{WidgetCustomID: "total_amount", WidgetName: "订单总金额", Scope: "master", TargetField: "FAllAmount", Transform: "number", Required: true},
				{WidgetCustomID: "order_date", WidgetName: "下单日期", Scope: "master", TargetField: "FDate", Transform: "direct"},
				{WidgetCustomID: "material_code", WidgetName: "物料编码", Scope: "detail", TargetField: "FEntity[].FMaterialId", Transform: "direct", Required: true},
				{WidgetCustomID: "qty", WidgetName: "数量", Scope: "detail", TargetField: "FEntity[].FQty", Transform: "number", Required: true},
				{WidgetCustomID: "amount", WidgetName: "含税金额", Scope: "detail", TargetField: "FEntity[].FAmount", Transform: "number"},
				{WidgetCustomID: "remark", WidgetName: "备注说明", Scope: "master", TargetField: "FNote", Transform: "direct"},
			},
			TargetConfig: map[string]interface{}{
				"formId":           "SAL_SaleOrder",
				"auditAction":      "Audit",
				"isVerifyProcInst": "false",
			},
		},
		{
			ModuleCode:  ApprovalModuleKingdeeERP,
			ModuleLabel: "金蝶云星空 ERP 对接",
			BizCode:     "kingdee_pur_req",
			Title:       "金蝶采购申请单审批 (PUR_Requisition)",
			Description: "对接金蝶采购申请单审批回调，审批通过后自动审核采购申请（IsVerifyProcInst: false）。",
			FormFields: []feishu.ApprovalFormFieldSpec{
				{ID: "bill_no", CustomID: "bill_no", Name: "采购申请单号", Type: "input", Required: true},
				{ID: "dept_name", CustomID: "dept_name", Name: "申请部门", Type: "input", Required: true},
				{ID: "est_amount", CustomID: "est_amount", Name: "预估金额", Type: "amount", Required: false},
				{ID: "reason", CustomID: "reason", Name: "采购用途", Type: "textarea", Required: true},
			},
			FieldMappings: []ApprovalFieldMapping{
				{WidgetCustomID: "bill_no", WidgetName: "采购申请单号", Scope: "master", TargetField: "FBillNo", Transform: "direct", Required: true},
				{WidgetCustomID: "dept_name", WidgetName: "申请部门", Scope: "master", TargetField: "FApplicationDeptId", Transform: "direct"},
				{WidgetCustomID: "est_amount", WidgetName: "预估金额", Scope: "master", TargetField: "FTotalAmount", Transform: "number"},
				{WidgetCustomID: "reason", WidgetName: "采购用途", Scope: "master", TargetField: "FNote", Transform: "direct"},
			},
			TargetConfig: map[string]interface{}{
				"formId":           "PUR_Requisition",
				"auditAction":      "Audit",
				"isVerifyProcInst": "false",
			},
		},
		{
			ModuleCode:  ApprovalModuleCustom,
			ModuleLabel: "自定义业务 / 新功能扩展",
			BizCode:     "custom_generic",
			Title:       "通用自定义业务审批模板",
			Description: "用于后续项目扩展的新业务审批场景，支持自由增减控件、配置目标 API 字段对齐与回调标识符。",
			FormFields: []feishu.ApprovalFormFieldSpec{
				{ID: "biz_title", CustomID: "biz_title", Name: "业务事项标题", Type: "input", Required: true},
				{ID: "biz_no", CustomID: "biz_no", Name: "业务单号", Type: "input", Required: false},
				{ID: "amount", CustomID: "amount", Name: "涉及金额", Type: "amount", Required: false},
				{ID: "remark", CustomID: "remark", Name: "详情说明", Type: "textarea", Required: true},
			},
			FieldMappings: []ApprovalFieldMapping{
				{WidgetCustomID: "biz_title", WidgetName: "业务事项标题", Scope: "master", TargetField: "title", Transform: "direct", Required: true},
				{WidgetCustomID: "biz_no", WidgetName: "业务单号", Scope: "master", TargetField: "bizNo", Transform: "direct"},
				{WidgetCustomID: "amount", WidgetName: "涉及金额", Scope: "master", TargetField: "amount", Transform: "number"},
				{WidgetCustomID: "remark", WidgetName: "详情说明", Scope: "master", TargetField: "remark", Transform: "direct"},
			},
			TargetConfig: map[string]interface{}{
				"callbackKey": "",
				"webhookUrl":  "",
			},
		},
	}
}

func scanApprovalDefRecord(scan func(dest ...any) error) (*FeishuApprovalDefRecord, error) {
	var rec FeishuApprovalDefRecord
	var formStr, flowStr, viewerStr, mapStr, targetStr string
	var subInt, enInt int
	if err := scan(
		&rec.ID, &rec.ModuleCode, &rec.BizCode, &rec.ApprovalCode, &rec.ApprovalName, &rec.Description,
		&formStr, &flowStr, &viewerStr, &mapStr, &targetStr,
		&subInt, &enInt, &rec.LastSyncTime, &rec.LastSyncStatus,
	); err != nil {
		return nil, err
	}
	rec.Subscribed = subInt != 0
	rec.Enabled = enInt != 0
	_ = json.Unmarshal([]byte(formStr), &rec.FormFields)
	_ = json.Unmarshal([]byte(flowStr), &rec.Nodes)
	_ = json.Unmarshal([]byte(viewerStr), &rec.ViewerConfig)
	_ = json.Unmarshal([]byte(mapStr), &rec.FieldMappings)
	_ = json.Unmarshal([]byte(targetStr), &rec.TargetConfig)

	if rec.FormFields == nil {
		rec.FormFields = []feishu.ApprovalFormFieldSpec{}
	}
	if rec.Nodes == nil {
		rec.Nodes = []feishu.OverwriteApprovalNode{}
	}
	if rec.ViewerConfig.ViewerType == "" {
		rec.ViewerConfig.ViewerType = "TENANT"
	}
	if rec.ViewerConfig.ViewerUserIDs == nil {
		rec.ViewerConfig.ViewerUserIDs = []string{}
	}
	if rec.FieldMappings == nil {
		rec.FieldMappings = []ApprovalFieldMapping{}
	}
	if rec.TargetConfig == nil {
		rec.TargetConfig = map[string]interface{}{}
	}
	return &rec, nil
}

// GetPresets GET /admin-api/bpm/feishu-approval/presets
func (h *FeishuApprovalCenterHandler) GetPresets(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": buildFeishuApprovalPresets(),
	})
}

// ListDefinitions GET /admin-api/bpm/feishu-approval/list
func (h *FeishuApprovalCenterHandler) ListDefinitions(c *gin.Context) {
	tenantID := getTenantID(c)
	moduleCode := strings.TrimSpace(c.Query("moduleCode"))
	keyword := strings.TrimSpace(c.Query("keyword"))

	query := `
		SELECT id, module_code, biz_code, approval_code, approval_name, description,
		       form_schema_json, flow_nodes_json, viewer_config_json, field_mappings_json, target_config_json,
		       subscribed, enabled, COALESCE(last_sync_time,''), COALESCE(last_sync_status,'')
		FROM feishu_approval_definition
		WHERE tenant_id = ? AND deleted = 0`
	args := []interface{}{tenantID}
	if moduleCode != "" && moduleCode != "all" {
		query += ` AND module_code = ?`
		args = append(args, moduleCode)
	}
	if keyword != "" {
		like := "%" + keyword + "%"
		query += ` AND (approval_name LIKE ? OR approval_code LIKE ? OR biz_code LIKE ?)`
		args = append(args, like, like, like)
	}
	query += ` ORDER BY id DESC`

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	list := make([]*FeishuApprovalDefRecord, 0)
	if err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			if rec, sErr := scanApprovalDefRecord(rows.Scan); sErr == nil {
				list = append(list, rec)
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

// GetDefinition GET /admin-api/bpm/feishu-approval/get
func (h *FeishuApprovalCenterHandler) GetDefinition(c *gin.Context) {
	tenantID := getTenantID(c)
	idStr := strings.TrimSpace(c.Query("id"))
	code := strings.TrimSpace(c.Query("approvalCode"))
	withLive := c.Query("withLive") == "1" || strings.EqualFold(c.Query("withLive"), "true")

	var row *FeishuApprovalDefRecord
	if idStr != "" {
		id, _ := strconv.ParseInt(idStr, 10, 64)
		row, _ = scanApprovalDefRecord(h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT id, module_code, biz_code, approval_code, approval_name, description,
			       form_schema_json, flow_nodes_json, viewer_config_json, field_mappings_json, target_config_json,
			       subscribed, enabled, COALESCE(last_sync_time,''), COALESCE(last_sync_status,'')
			FROM feishu_approval_definition WHERE id = ? AND tenant_id = ? AND deleted = 0 LIMIT 1`,
			id, tenantID).Scan)
	} else if code != "" {
		row, _ = scanApprovalDefRecord(h.store.ReadDB.QueryRowContext(c.Request.Context(), `
			SELECT id, module_code, biz_code, approval_code, approval_name, description,
			       form_schema_json, flow_nodes_json, viewer_config_json, field_mappings_json, target_config_json,
			       subscribed, enabled, COALESCE(last_sync_time,''), COALESCE(last_sync_status,'')
			FROM feishu_approval_definition WHERE approval_code = ? AND tenant_id = ? AND deleted = 0 LIMIT 1`,
			code, tenantID).Scan)
	}

	var liveDetail *feishu.ApprovalDefinitionDetail
	lookupCode := code
	if lookupCode == "" && row != nil {
		lookupCode = row.ApprovalCode
	}
	if withLive && lookupCode != "" && h.attUI != nil {
		if appID, appSecret, err := h.attUI.loadFeishuAppCredentials(c.Request.Context(), tenantID); err == nil {
			if d, dErr := feishu.NewClient(appID, appSecret).GetApprovalDetail(c.Request.Context(), lookupCode); dErr == nil {
				liveDetail = d
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"definition": row,
			"liveDetail": liveDetail,
		},
	})
}

func (h *FeishuApprovalCenterHandler) upsertDefinition(
	ctx context.Context,
	tenantID int64,
	rec *FeishuApprovalDefRecord,
	syncStatus string,
) (int64, error) {
	rec.ModuleCode = strings.ToLower(strings.TrimSpace(rec.ModuleCode))
	if rec.ModuleCode == "" {
		rec.ModuleCode = ApprovalModuleCustom
	}
	if rec.TargetConfig == nil {
		rec.TargetConfig = map[string]interface{}{}
	}
	// 硬红线 #2: 金蝶云星空审核必须强制传递 IsVerifyProcInst = "false"
	if rec.ModuleCode == ApprovalModuleKingdeeERP {
		rec.TargetConfig["isVerifyProcInst"] = "false"
	}
	if rec.ViewerConfig.ViewerType != "USER" {
		rec.ViewerConfig.ViewerType = "TENANT"
	}

	fBytes, _ := json.Marshal(rec.FormFields)
	nBytes, _ := json.Marshal(rec.Nodes)
	vBytes, _ := json.Marshal(rec.ViewerConfig)
	mBytes, _ := json.Marshal(rec.FieldMappings)
	tBytes, _ := json.Marshal(rec.TargetConfig)

	subInt := 0
	if rec.Subscribed {
		subInt = 1
	}
	enInt := 0
	if rec.Enabled {
		enInt = 1
	}

	if syncStatus != "" {
		rec.LastSyncTime = db.NowShanghai().Format("2006-01-02 15:04:05")
		rec.LastSyncStatus = syncStatus
	}

	return h.store.WriteQueryRowInt64(ctx, `
		INSERT INTO feishu_approval_definition (
			tenant_id, module_code, biz_code, approval_code, approval_name, description,
			form_schema_json, flow_nodes_json, viewer_config_json, field_mappings_json, target_config_json,
			subscribed, enabled, last_sync_time, last_sync_status, deleted
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT (tenant_id, approval_code) DO UPDATE SET
			module_code = excluded.module_code,
			biz_code = excluded.biz_code,
			approval_name = excluded.approval_name,
			description = excluded.description,
			form_schema_json = excluded.form_schema_json,
			flow_nodes_json = excluded.flow_nodes_json,
			viewer_config_json = excluded.viewer_config_json,
			field_mappings_json = excluded.field_mappings_json,
			target_config_json = excluded.target_config_json,
			subscribed = CASE WHEN excluded.subscribed = 1 THEN 1 ELSE feishu_approval_definition.subscribed END,
			enabled = excluded.enabled,
			last_sync_time = CASE WHEN excluded.last_sync_time != '' THEN excluded.last_sync_time ELSE feishu_approval_definition.last_sync_time END,
			last_sync_status = CASE WHEN excluded.last_sync_status != '' THEN excluded.last_sync_status ELSE feishu_approval_definition.last_sync_status END,
			update_time = datetime('now', '+8 hours'),
			deleted = 0
		RETURNING id`,
		tenantID, rec.ModuleCode, strings.TrimSpace(rec.BizCode), strings.TrimSpace(rec.ApprovalCode),
		strings.TrimSpace(rec.ApprovalName), strings.TrimSpace(rec.Description),
		string(fBytes), string(nBytes), string(vBytes), string(mBytes), string(tBytes),
		subInt, enInt, rec.LastSyncTime, rec.LastSyncStatus)
}

// SaveDefinition POST /admin-api/bpm/feishu-approval/save
func (h *FeishuApprovalCenterHandler) SaveDefinition(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		FeishuApprovalDefRecord
		EnabledPtr *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	rec := req.FeishuApprovalDefRecord
	if req.EnabledPtr != nil {
		rec.Enabled = *req.EnabledPtr
	} else if rec.ID == 0 {
		rec.Enabled = true
	}
	if strings.TrimSpace(rec.ApprovalCode) == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "approvalCode 不能为空", "data": nil})
		return
	}
	id, err := h.upsertDefinition(c.Request.Context(), tenantID, &rec, "")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	rec.ID = id
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "保存成功", "data": rec})
}

// DeleteDefinition DELETE /admin-api/bpm/feishu-approval/delete?id=...
func (h *FeishuApprovalCenterHandler) DeleteDefinition(c *gin.Context) {
	tenantID := getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "id 无效", "data": false})
		return
	}
	if _, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE feishu_approval_definition
		SET deleted = 1, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND tenant_id = ?`, id, tenantID); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "已移除纳管记录（飞书后台原模板不受影响）", "data": true})
}

// ImportFromFeishu POST /admin-api/bpm/feishu-approval/import-from-feishu
func (h *FeishuApprovalCenterHandler) ImportFromFeishu(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ApprovalCode string `json:"approvalCode"`
		ModuleCode   string `json:"moduleCode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	code := strings.TrimSpace(req.ApprovalCode)
	if code == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "approvalCode 不能为空", "data": nil})
		return
	}
	if h.attUI == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "attendance handler unavailable", "data": nil})
		return
	}
	appID, appSecret, err := h.attUI.loadFeishuAppCredentials(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	detail, err := feishu.NewClient(appID, appSecret).GetApprovalDetail(c.Request.Context(), code)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "读取飞书模板失败: " + err.Error(), "data": nil})
		return
	}

	formFields := feishu.ConvertDetailToFormFields(detail.Widgets)
	var mappings []ApprovalFieldMapping
	for _, f := range formFields {
		if f.Type == "fieldList" {
			for _, ch := range f.Children {
				mappings = append(mappings, ApprovalFieldMapping{
					WidgetCustomID: ch.CustomID,
					WidgetName:     ch.Name,
					Scope:          "detail",
					TargetField:    ch.CustomID,
					Transform:      defaultTransformForWidget(ch.Type),
					Required:       ch.Required,
				})
			}
		} else {
			mappings = append(mappings, ApprovalFieldMapping{
				WidgetCustomID: f.CustomID,
				WidgetName:     f.Name,
				Scope:          "master",
				TargetField:    f.CustomID,
				Transform:      defaultTransformForWidget(f.Type),
				Required:       f.Required,
			})
		}
	}

	var nodes []feishu.OverwriteApprovalNode
	for _, n := range detail.Nodes {
		cidUp := strings.ToUpper(strings.TrimSpace(n.CustomNodeID))
		nidUp := strings.ToUpper(strings.TrimSpace(n.NodeID))
		if cidUp == "START" || cidUp == "END" || nidUp == "START" || nidUp == "END" {
			continue
		}
		if strings.TrimSpace(n.Name) == "" && !n.NeedApprover {
			continue
		}
		strategy := "Supervisor"
		if n.NeedApprover {
			strategy = "Free"
		}
		nt := strings.ToUpper(strings.TrimSpace(n.NodeType))
		if nt == "" {
			nt = "OR"
		}
		nodes = append(nodes, feishu.OverwriteApprovalNode{
			ID:               n.CustomNodeID,
			Name:             n.Name,
			ApproverStrategy: strategy,
			NodeType:         nt,
			SupervisorLevel:  "1",
		})
	}
	if len(nodes) == 0 {
		nodes = []feishu.OverwriteApprovalNode{{
			Name:             "主管审批",
			ApproverStrategy: "Supervisor",
			NodeType:         "OR",
			SupervisorLevel:  "1",
		}}
	}

	modCode := strings.TrimSpace(req.ModuleCode)
	if modCode == "" {
		modCode = ApprovalModuleCustom
	}

	rec := FeishuApprovalDefRecord{
		ModuleCode:    modCode,
		BizCode:       modCode + "_imported",
		ApprovalCode:  code,
		ApprovalName:  detail.ApprovalName,
		Description:   "从飞书反向导入的可编辑审批模板",
		FormFields:    formFields,
		Nodes:         nodes,
		ViewerConfig:  ApprovalViewerConfig{ViewerType: "TENANT", ViewerUserIDs: []string{}},
		FieldMappings: mappings,
		TargetConfig:  map[string]interface{}{},
	}
	if modCode == ApprovalModuleKingdeeERP {
		rec.TargetConfig["isVerifyProcInst"] = "false"
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  fmt.Sprintf("已从飞书导入 %d 个控件（未覆盖飞书原模板）", len(detail.Widgets)),
		"data": gin.H{
			"definition": rec,
			"liveDetail": detail,
		},
	})
}

func defaultTransformForWidget(wType string) string {
	switch wType {
	case "number", "amount":
		return "number"
	case "dateInterval":
		return "rfc3339"
	case "radioV2":
		return "option_key"
	default:
		return "direct"
	}
}

// PublishDefinition POST /admin-api/bpm/feishu-approval/publish
func (h *FeishuApprovalCenterHandler) PublishDefinition(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		FeishuApprovalDefRecord
		AutoSubscribe *bool `json:"autoSubscribe"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	targetCode := strings.TrimSpace(req.ApprovalCode)
	if targetCode == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "approvalCode 不能为空：严禁无目标 Code 创建新飞书审批定义", "data": nil})
		return
	}
	if h.attUI == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "attendance handler unavailable", "data": nil})
		return
	}
	appID, appSecret, err := h.attUI.loadFeishuAppCredentials(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}

	client := feishu.NewClient(appID, appSecret)
	ovRes, err := client.OverwriteGenericApprovalDefinition(c.Request.Context(), feishu.GenericApprovalOverwriteReq{
		ApprovalCode:  targetCode,
		ApprovalName:  req.ApprovalName,
		Description:   req.Description,
		ViewerType:    req.ViewerConfig.ViewerType,
		ViewerUserIDs: req.ViewerConfig.ViewerUserIDs,
		FormFields:    req.FormFields,
		Nodes:         req.Nodes,
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	autoSub := true
	if req.AutoSubscribe != nil {
		autoSub = *req.AutoSubscribe
	}
	subscribed := req.Subscribed
	var subMsg string
	if autoSub {
		if sErr := client.SubscribeApproval(c.Request.Context(), targetCode); sErr != nil {
			subMsg = sErr.Error()
		} else {
			subscribed = true
		}
	}
	req.Subscribed = subscribed

	// 考勤模块发布时同步绑定至 attendance_feishu_config
	var boundFactories []string
	if strings.EqualFold(strings.TrimSpace(req.ModuleCode), ApprovalModuleAttendanceProxy) && req.TargetConfig != nil {
		if rawFacs, ok := req.TargetConfig["bindFactories"].([]interface{}); ok {
			seen := make(map[string]bool)
			for _, rf := range rawFacs {
				fName := normalizeMonthCloseFactory(fmt.Sprintf("%v", rf))
				if fName == "" || seen[fName] {
					continue
				}
				seen[fName] = true
				var existingCodes string
				_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
					SELECT COALESCE(proxy_approval_code,'') FROM attendance_feishu_config
					WHERE tenant_id = ? AND factory_name = ? AND deleted = 0 LIMIT 1`,
					tenantID, fName).Scan(&existingCodes)
				merged := targetCode
				if strings.TrimSpace(existingCodes) != "" {
					if approvalCodeMatches(existingCodes, targetCode) {
						merged = strings.TrimSpace(existingCodes)
					} else {
						merged = strings.TrimSpace(existingCodes) + "," + targetCode
					}
				}
				if _, wErr := h.store.ExecWrite(c.Request.Context(), `
					INSERT INTO attendance_feishu_config (tenant_id, factory_name, proxy_approval_code, deleted)
					VALUES (?, ?, ?, 0)
					ON CONFLICT (tenant_id, factory_name) DO UPDATE SET
						proxy_approval_code = excluded.proxy_approval_code,
						update_time = datetime('now', '+8 hours'),
						deleted = 0`, tenantID, fName, merged); wErr == nil {
					boundFactories = append(boundFactories, fName)
				}
			}
		}
	}

	savedID, _ := h.upsertDefinition(c.Request.Context(), tenantID, &req.FeishuApprovalDefRecord, "SUCCESS")
	req.ID = savedID

	var liveDetail *feishu.ApprovalDefinitionDetail
	if d, dErr := client.GetApprovalDetail(c.Request.Context(), targetCode); dErr == nil {
		liveDetail = d
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  fmt.Sprintf("已覆写飞书审批定义 %s", targetCode),
		"data": gin.H{
			"definition":     req.FeishuApprovalDefRecord,
			"approvalCode":   ovRes.ApprovalCode,
			"approvalId":     ovRes.ApprovalID,
			"approvalName":   ovRes.ApprovalName,
			"widgetCount":    ovRes.WidgetCount,
			"subscribed":     subscribed,
			"subscribeMsg":   subMsg,
			"boundFactories": boundFactories,
			"liveDetail":     liveDetail,
		},
	})
}

// SubscribeDefinition POST /admin-api/bpm/feishu-approval/subscribe
func (h *FeishuApprovalCenterHandler) SubscribeDefinition(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ApprovalCode string `json:"approvalCode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	code := strings.TrimSpace(req.ApprovalCode)
	if code == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "approvalCode 不能为空", "data": false})
		return
	}
	if h.attUI == nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "attendance handler unavailable", "data": false})
		return
	}
	appID, appSecret, err := h.attUI.loadFeishuAppCredentials(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	if err := feishu.NewClient(appID, appSecret).SubscribeApproval(c.Request.Context(), code); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	_, _ = h.store.ExecWrite(c.Request.Context(), `
		UPDATE feishu_approval_definition
		SET subscribed = 1, update_time = datetime('now', '+8 hours')
		WHERE approval_code = ? AND tenant_id = ?`, code, tenantID)
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "订阅成功", "data": true})
}

// ExtractMappedFields 根据字段映射规则从飞书实例表单 JSON 中提取并转换为目标业务 API 字段。
func ExtractMappedFields(formJSON string, mappings []ApprovalFieldMapping) map[string]interface{} {
	result := make(map[string]interface{})
	if strings.TrimSpace(formJSON) == "" || len(mappings) == 0 {
		return result
	}
	var widgets []feishuRawFormWidget
	if err := json.Unmarshal([]byte(formJSON), &widgets); err != nil {
		return result
	}

	transformVal := func(raw interface{}, rule, defVal string) interface{} {
		if raw == nil {
			if defVal != "" {
				return defVal
			}
			return nil
		}
		switch strings.ToLower(strings.TrimSpace(rule)) {
		case "number":
			txt := extractWidgetText(raw)
			if txt == "" {
				txt = defVal
			}
			if f, err := strconv.ParseFloat(txt, 64); err == nil {
				return f
			}
			return txt
		case "option_key":
			if m, ok := raw.(map[string]interface{}); ok {
				for _, k := range []string{"key", "value"} {
					if s, okS := m[k].(string); okS && strings.TrimSpace(s) != "" {
						return strings.TrimSpace(s)
					}
				}
			}
			return extractWidgetText(raw)
		case "option_text":
			if m, ok := raw.(map[string]interface{}); ok {
				for _, k := range []string{"text", "label", "name"} {
					if s, okS := m[k].(string); okS && strings.TrimSpace(s) != "" {
						return strings.TrimSpace(s)
					}
				}
			}
			return extractWidgetText(raw)
		case "rfc3339":
			if m, ok := raw.(map[string]interface{}); ok {
				return m
			}
			return extractWidgetText(raw)
		default:
			txt := extractWidgetText(raw)
			if txt == "" {
				return defVal
			}
			return txt
		}
	}

	matchWidget := func(w feishuRawFormWidget, m ApprovalFieldMapping) bool {
		cid := strings.TrimSpace(w.CustomID)
		id := strings.TrimSpace(w.ID)
		target := strings.TrimSpace(m.WidgetCustomID)
		return (cid != "" && strings.EqualFold(cid, target)) ||
			(id != "" && strings.EqualFold(id, target))
	}

	// 1. 提取主表字段
	for _, m := range mappings {
		if strings.EqualFold(m.Scope, "detail") || strings.Contains(m.TargetField, "[]") {
			continue
		}
		var val interface{}
		for _, w := range widgets {
			if matchWidget(w, m) {
				val = transformVal(w.Value, m.Transform, m.DefaultValue)
				break
			}
		}
		if val == nil && m.DefaultValue != "" {
			val = m.DefaultValue
		}
		if val != nil && strings.TrimSpace(m.TargetField) != "" {
			tf := strings.TrimSpace(m.TargetField)
			if strings.Contains(tf, ",") {
				keys := strings.Split(tf, ",")
				if pair, ok := val.([]interface{}); ok && len(pair) > 0 {
					for i, k := range keys {
						k = strings.TrimSpace(k)
						if k != "" && i < len(pair) && pair[i] != nil {
							result[k] = pair[i]
						}
					}
					continue
				}
				if vm, ok := val.(map[string]interface{}); ok {
					k0 := strings.TrimSpace(keys[0])
					k1 := strings.TrimSpace(keys[1])
					if k0 != "" && vm["start"] != nil {
						result[k0] = vm["start"]
					}
					if k1 != "" && vm["end"] != nil {
						result[k1] = vm["end"]
					}
					continue
				}
			}
			result[tf] = val
		}
	}

	// 2. 提取 fieldList 明细行映射 (e.g. "FEntity[].FMaterialId" -> result["FEntity"][row]["FMaterialId"])
	detailMappings := make([]ApprovalFieldMapping, 0)
	for _, m := range mappings {
		if strings.EqualFold(m.Scope, "detail") || strings.Contains(m.TargetField, "[]") {
			detailMappings = append(detailMappings, m)
		}
	}
	if len(detailMappings) > 0 {
		for _, w := range widgets {
			if !strings.EqualFold(w.Type, "fieldList") {
				continue
			}
			rawRows, ok := w.Value.([]interface{})
			if !ok {
				continue
			}
			buckets := make(map[string][]map[string]interface{})
			for rIdx, rawRow := range rawRows {
				rowBytes, err := json.Marshal(rawRow)
				if err != nil {
					continue
				}
				var rowWidgets []feishuRawFormWidget
				if json.Unmarshal(rowBytes, &rowWidgets) != nil {
					continue
				}
				for _, m := range detailMappings {
					bucketKey := "items"
					colKey := strings.TrimSpace(m.TargetField)
					if parts := strings.SplitN(colKey, "[].", 2); len(parts) == 2 {
						bucketKey = strings.TrimSpace(parts[0])
						colKey = strings.TrimSpace(parts[1])
					}
					if colKey == "" {
						continue
					}
					if buckets[bucketKey] == nil {
						buckets[bucketKey] = make([]map[string]interface{}, len(rawRows))
					}
					if buckets[bucketKey][rIdx] == nil {
						buckets[bucketKey][rIdx] = make(map[string]interface{})
					}
					var val interface{}
					for _, rw := range rowWidgets {
						if matchWidget(rw, m) {
							val = transformVal(rw.Value, m.Transform, m.DefaultValue)
							break
						}
					}
					if val == nil && m.DefaultValue != "" {
						val = m.DefaultValue
					}
					if val != nil {
						buckets[bucketKey][rIdx][colKey] = val
					}
				}
			}
			for bKey, slice := range buckets {
				nonEmpty := make([]map[string]interface{}, 0, len(slice))
				for _, item := range slice {
					if len(item) > 0 {
						nonEmpty = append(nonEmpty, item)
					}
				}
				if len(nonEmpty) > 0 {
					result[bKey] = nonEmpty
				}
			}
		}
	}

	return result
}

// DispatchFeishuApproval 统一审批回调路由器：按 approval_code 匹配所属模块并调用对应处理逻辑。
func (h *FeishuApprovalCenterHandler) DispatchFeishuApproval(ctx context.Context, approvalCode, instanceCode, status, operator string) {
	code := strings.TrimSpace(approvalCode)
	tenantID := int64(1)

	def, _ := scanApprovalDefRecord(h.store.ReadDB.QueryRowContext(ctx, `
		SELECT id, module_code, biz_code, approval_code, approval_name, description,
		       form_schema_json, flow_nodes_json, viewer_config_json, field_mappings_json, target_config_json,
		       subscribed, enabled, COALESCE(last_sync_time,''), COALESCE(last_sync_status,'')
		FROM feishu_approval_definition
		WHERE tenant_id = ? AND approval_code = ? AND deleted = 0 LIMIT 1`,
		tenantID, code).Scan)

	if def != nil && !def.Enabled {
		log.Printf("[FeishuApprovalCenter] Approval definition %s (module=%s) is disabled, ignoring instance %s", code, def.ModuleCode, instanceCode)
		return
	}
	if def == nil || strings.EqualFold(strings.TrimSpace(def.ModuleCode), ApprovalModuleAttendanceProxy) {
		if h.attUI != nil {
			h.attUI.HandleAttendanceFeishuApproval(ctx, approvalCode, instanceCode, status, operator)
		}
		return
	}

	var mapped map[string]interface{}
	if h.attUI != nil {
		if appID, appSecret, err := h.attUI.loadFeishuAppCredentials(ctx, tenantID); err == nil {
			if detail, dErr := feishu.NewClient(appID, appSecret).GetApprovalInstance(ctx, instanceCode); dErr == nil && detail != nil {
				mapped = ExtractMappedFields(detail.Form, def.FieldMappings)
			}
		}
	}
	if mapped == nil {
		mapped = make(map[string]interface{})
	}

	modKey := strings.ToLower(strings.TrimSpace(def.ModuleCode))
	h.mu.RLock()
	fn := h.moduleHandlers[modKey]
	h.mu.RUnlock()
	if fn != nil {
		fn(ctx, def, code, instanceCode, status, operator, mapped)
		return
	}

	if modKey == ApprovalModuleKingdeeERP {
		formID, _ := def.TargetConfig["formId"].(string)
		auditAction, _ := def.TargetConfig["auditAction"].(string)
		if auditAction == "" {
			auditAction = "Audit"
		}
		mappedJSON, _ := json.Marshal(mapped)
		log.Printf("[FeishuApprovalCenter][KingdeeERP] Instance=%s status=%s formId=%s action=%s IsVerifyProcInst=false mapped=%s",
			instanceCode, status, formID, auditAction, string(mappedJSON))
		return
	}

	mappedJSON, _ := json.Marshal(mapped)
	log.Printf("[FeishuApprovalCenter][Module=%s Biz=%s] Instance=%s status=%s mapped=%s",
		def.ModuleCode, def.BizCode, instanceCode, status, string(mappedJSON))
}
