package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExtractMappedFields_KingdeeMasterAndDetail(t *testing.T) {
	formJSON := `[
		{"id":"w1","custom_id":"bill_no","type":"input","value":"SO20261213001"},
		{"id":"w2","custom_id":"total_amount","type":"amount","value":"12850.5"},
		{"id":"w3","custom_id":"order_type","type":"radioV2","value":{"value":"std","text":"标准销售"}},
		{"id":"w4","custom_id":"order_items","type":"fieldList","value":[
			[
				{"id":"c1","custom_id":"material_code","type":"input","value":"MAT-001"},
				{"id":"c2","custom_id":"qty","type":"number","value":"500"}
			],
			[
				{"id":"c1","custom_id":"material_code","type":"input","value":"MAT-002"},
				{"id":"c2","custom_id":"qty","type":"number","value":"1200"}
			]
		]}
	]`

	mappings := []ApprovalFieldMapping{
		{WidgetCustomID: "bill_no", Scope: "master", TargetField: "FBillNo", Transform: "direct"},
		{WidgetCustomID: "total_amount", Scope: "master", TargetField: "FAllAmount", Transform: "number"},
		{WidgetCustomID: "order_type", Scope: "master", TargetField: "FSaleType", Transform: "option_key"},
		{WidgetCustomID: "material_code", Scope: "detail", TargetField: "FEntity[].FMaterialId", Transform: "direct"},
		{WidgetCustomID: "qty", Scope: "detail", TargetField: "FEntity[].FQty", Transform: "number"},
	}

	mapped := ExtractMappedFields(formJSON, mappings)
	require.Equal(t, "SO20261213001", mapped["FBillNo"])
	require.Equal(t, 12850.5, mapped["FAllAmount"])
	require.Equal(t, "std", mapped["FSaleType"])

	entities, ok := mapped["FEntity"].([]map[string]interface{})
	require.True(t, ok)
	require.Len(t, entities, 2)
	require.Equal(t, "MAT-001", entities[0]["FMaterialId"])
	require.Equal(t, 500.0, entities[0]["FQty"])
	require.Equal(t, "MAT-002", entities[1]["FMaterialId"])
	require.Equal(t, 1200.0, entities[1]["FQty"])
}

func TestFeishuApprovalCenter_CRUDPresetsAndKingdeeRedline(t *testing.T) {
	store, _, router, attUI, _, _ := setupHTTPTestEnv(t)
	center := NewFeishuApprovalCenterHandler(store, attUI)
	center.RegisterRoutes(router)

	// 1. Get presets
	reqP := httptest.NewRequest(http.MethodGet, "/admin-api/bpm/feishu-approval/presets", nil)
	reqP.Header.Set("tenant-id", "1")
	wP := httptest.NewRecorder()
	router.ServeHTTP(wP, reqP)
	require.Equal(t, http.StatusOK, wP.Code)
	require.Contains(t, wP.Body.String(), `"kingdee_sal_order"`)
	require.Contains(t, wP.Body.String(), `"workshop_proxy_leave"`)

	// 2. Save a Kingdee approval definition (even if caller omits isVerifyProcInst, backend enforces "false")
	saveBody := []byte(`{
		"moduleCode":"kingdee_erp",
		"bizCode":"kingdee_sal_order",
		"approvalCode":"KD-TEST-CODE-001",
		"approvalName":"金蝶销售订单审批",
		"formFields":[{"customId":"bill_no","name":"单据编号","type":"input","required":true}],
		"nodes":[{"name":"财务审核","approverStrategy":"Supervisor","nodeType":"AND","supervisorLevel":"1"}],
		"fieldMappings":[{"widgetCustomId":"bill_no","scope":"master","targetField":"FBillNo","transform":"direct"}],
		"targetConfig":{"formId":"SAL_SaleOrder","auditAction":"Audit","isVerifyProcInst":"true"}
	}`)
	reqS := httptest.NewRequest(http.MethodPost, "/admin-api/bpm/feishu-approval/save", bytes.NewReader(saveBody))
	reqS.Header.Set("tenant-id", "1")
	reqS.Header.Set("Content-Type", "application/json")
	wS := httptest.NewRecorder()
	router.ServeHTTP(wS, reqS)
	require.Equal(t, http.StatusOK, wS.Code)
	require.Contains(t, wS.Body.String(), `"isVerifyProcInst":"false"`)

	// 3. List by moduleCode
	reqL := httptest.NewRequest(http.MethodGet, "/admin-api/bpm/feishu-approval/list?moduleCode=kingdee_erp", nil)
	reqL.Header.Set("tenant-id", "1")
	wL := httptest.NewRecorder()
	router.ServeHTTP(wL, reqL)
	require.Equal(t, http.StatusOK, wL.Code)
	require.Contains(t, wL.Body.String(), `"KD-TEST-CODE-001"`)

	var listResp struct {
		Code int `json:"code"`
		Data []struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wL.Body.Bytes(), &listResp))
	require.Len(t, listResp.Data, 1)

	// 4. Test pluggable module callback dispatch
	called := ""
	center.RegisterModuleHandler(ApprovalModuleKingdeeERP, func(ctx context.Context, def *FeishuApprovalDefRecord, approvalCode, instanceCode, status, operator string, mapped map[string]interface{}) {
		called = def.ModuleCode + "|" + approvalCode + "|" + status
	})
	center.DispatchFeishuApproval(context.Background(), "KD-TEST-CODE-001", "INST-KD-1", "APPROVED", "fin_mgr")
	require.Equal(t, "kingdee_erp|KD-TEST-CODE-001|APPROVED", called)

	// 5. Delete local managed definition
	reqD := httptest.NewRequest(http.MethodDelete, "/admin-api/bpm/feishu-approval/delete?id="+jsonNumberStr(listResp.Data[0].ID), nil)
	reqD.Header.Set("tenant-id", "1")
	wD := httptest.NewRecorder()
	router.ServeHTTP(wD, reqD)
	require.Equal(t, http.StatusOK, wD.Code)
	require.Contains(t, wD.Body.String(), `"code":0`)
}

func jsonNumberStr(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
