package feishu

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseWidgetOptions_ObjectVsArray(t *testing.T) {
	// Object option (like fieldList / amount / dateInterval) must return nil without erroring
	require.Nil(t, parseWidgetOptions(json.RawMessage(`{"currencyRange":["CNY"],"isCapital":false}`)))
	require.Nil(t, parseWidgetOptions(json.RawMessage(`  {"input_type":"LIST"} `)))
	require.Nil(t, parseWidgetOptions(nil))

	// Array option with "key" (or Feishu GET "value") must parse options cleanly
	opts := parseWidgetOptions(json.RawMessage(`[{"key":"xinhe","text":"新和厂区"},{"value":"aotou","text":"鳌头厂区"}]`))
	require.Len(t, opts, 2)
	require.Equal(t, "xinhe", opts[0].Key)
	require.Equal(t, "新和厂区", opts[0].Text)
	require.Equal(t, "aotou", opts[1].Key)
	require.Equal(t, "鳌头厂区", opts[1].Text)
}

func TestBuildProxyLeaveApprovalPayload_GuardrailsAndModes(t *testing.T) {
	// 1. Must reject empty approval_code (Hard Redline: never create new definitions without target code)
	_, _, _, err := BuildProxyLeaveApprovalPayload(OverwriteApprovalReq{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "approvalCode 不能为空")

	// 2. Must reject Personal strategy when approverIds is empty
	_, _, _, err = BuildProxyLeaveApprovalPayload(OverwriteApprovalReq{
		ApprovalCode:     "FC604070-4F34-4EC3-AEED-936D3BE3ACE1",
		ApproverStrategy: "Personal",
	})
	require.Error(t, err)

	// 3. Batch mode (fieldList) with Supervisor strategy
	payload, userIDType, widgetCount, err := BuildProxyLeaveApprovalPayload(OverwriteApprovalReq{
		ApprovalCode:     "FC604070-4F34-4EC3-AEED-936D3BE3ACE1",
		FormMode:         "batch",
		ApproverStrategy: "Supervisor",
	})
	require.NoError(t, err)
	require.Equal(t, "user_id", userIDType)
	require.Equal(t, 7, widgetCount)
	require.Equal(t, "FC604070-4F34-4EC3-AEED-936D3BE3ACE1", payload["approval_code"])

	cfg, ok := payload["config"].(map[string]bool)
	require.True(t, ok)
	require.True(t, cfg["can_update_form"])
	require.True(t, cfg["can_update_process"])

	nodes, ok := payload["node_list"].([]map[string]interface{})
	require.True(t, ok)
	require.Len(t, nodes, 3)
	require.Equal(t, "START", nodes[0]["id"])
	require.Equal(t, "END", nodes[2]["id"])

	// Verify i18n keys are >= 9 chars and present in i18n_resources
	i18nRes := payload["i18n_resources"].([]map[string]interface{})
	texts := i18nRes[0]["texts"].([]map[string]string)
	keyMap := make(map[string]bool, len(texts))
	for _, kv := range texts {
		require.True(t, strings.HasPrefix(kv["key"], "@i18n@"))
		require.GreaterOrEqual(t, len(kv["key"]), 9)
		keyMap[kv["key"]] = true
	}
	require.True(t, keyMap[payload["approval_name"].(string)])

	formObj := payload["form"].(map[string]string)
	var widgets []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(formObj["form_content"]), &widgets))
	require.Len(t, widgets, 4) // factory_name, apply_type, leave_type, proxy_details(fieldList)
	require.Equal(t, "fieldList", widgets[3]["type"])
	_, hasChildren := widgets[3]["children"]
	require.False(t, hasChildren, "fieldList in form_content must use value, not children")
	flVals, ok := widgets[3]["value"].([]interface{})
	require.True(t, ok)
	require.Len(t, flVals, 4)
	for i := 0; i < 3; i++ {
		require.Equal(t, "radioV2", widgets[i]["type"])
		_, hasOpt := widgets[i]["option"]
		require.False(t, hasOpt, "radioV2 in form_content must use value, not option")
		vals, ok := widgets[i]["value"].([]interface{})
		require.True(t, ok)
		require.NotEmpty(t, vals)
	}

	// 4. Simple mode with open_id Personal approver
	simplePayload, uidType2, count2, err := BuildProxyLeaveApprovalPayload(OverwriteApprovalReq{
		ApprovalCode:     "FC604070-4F34-4EC3-AEED-936D3BE3ACE1",
		FormMode:         "simple",
		ApproverStrategy: "Personal",
		ApproverIDs:      []string{"ou_123456"},
	})
	require.NoError(t, err)
	require.Equal(t, "open_id", uidType2)
	require.Equal(t, 7, count2)
	simpleForm := simplePayload["form"].(map[string]string)
	var simpleWidgets []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(simpleForm["form_content"]), &simpleWidgets))
	require.Len(t, simpleWidgets, 7)

	// 5. Multi-stage Nodes + CCer + ViewerType USER with open_id
	multiPayload, uidType3, _, err := BuildProxyLeaveApprovalPayload(OverwriteApprovalReq{
		ApprovalCode:  "FC604070-4F34-4EC3-AEED-936D3BE3ACE1",
		ViewerType:    "USER",
		ViewerUserIDs: []string{"ou_viewer_1"},
		Nodes: []OverwriteApprovalNode{
			{
				Name:             "车间主管初审",
				ApproverStrategy: "Supervisor",
				NodeType:         "AND",
				SupervisorLevel:  "1",
			},
			{
				Name:             "生产经理复核",
				ApproverStrategy: "Personal",
				NodeType:         "OR",
				ApproverIDs:      []string{"ou_mgr_1", "ou_mgr_2"},
				CCerIDs:          []string{"ou_hr_1"},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "open_id", uidType3)

	multiNodes := multiPayload["node_list"].([]map[string]interface{})
	require.Len(t, multiNodes, 4) // START + 2 stages + END
	require.Equal(t, "START", multiNodes[0]["id"])
	require.Equal(t, "END", multiNodes[3]["id"])
	require.NotEmpty(t, multiNodes[2]["ccer"])

	multiViewers := multiPayload["viewers"].([]map[string]string)
	require.Len(t, multiViewers, 1)
	require.Equal(t, "USER", multiViewers[0]["viewer_type"])
	require.Equal(t, "ou_viewer_1", multiViewers[0]["viewer_user_id"])

	i18nRes3 := multiPayload["i18n_resources"].([]map[string]interface{})
	texts3 := i18nRes3[0]["texts"].([]map[string]string)
	keyMap3 := make(map[string]string, len(texts3))
	for _, kv := range texts3 {
		require.GreaterOrEqual(t, len(kv["key"]), 9)
		keyMap3[kv["key"]] = kv["value"]
	}
	require.Equal(t, "车间主管初审", keyMap3["@i18n@node_approver_1"])
	require.Equal(t, "生产经理复核", keyMap3["@i18n@node_approver_2"])

	// 6. Reject mixing open_id (ou_...) and user_id
	_, _, _, err = BuildProxyLeaveApprovalPayload(OverwriteApprovalReq{
		ApprovalCode:  "FC604070-4F34-4EC3-AEED-936D3BE3ACE1",
		ViewerType:    "USER",
		ViewerUserIDs: []string{"ou_viewer_1"},
		Nodes: []OverwriteApprovalNode{
			{
				Name:             "混合ID节点",
				ApproverStrategy: "Personal",
				ApproverIDs:      []string{"raw_user_id_123"},
			},
		},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "不能混用")
}

func TestBuildGenericApprovalPayload_KingdeeAndConvertBack(t *testing.T) {
	// Reject empty approvalCode & empty formFields
	_, _, _, _, err := BuildGenericApprovalPayload(GenericApprovalOverwriteReq{})
	require.Error(t, err)
	_, _, _, _, err = BuildGenericApprovalPayload(GenericApprovalOverwriteReq{ApprovalCode: "CODE_1"})
	require.Error(t, err)

	req := GenericApprovalOverwriteReq{
		ApprovalCode:  "KINGDEE_SAL_CODE_1",
		ApprovalName:  "金蝶销售订单审核",
		ViewerType:    "USER",
		ViewerUserIDs: []string{"ou_sales_1"},
		FormFields: []ApprovalFormFieldSpec{
			{CustomID: "bill_no", Name: "单据编号", Type: "input", Required: true},
			{CustomID: "total_amount", Name: "总金额", Type: "amount", Required: true},
			{CustomID: "order_date", Name: "下单日期", Type: "date", Required: true, DateFormat: "YYYY-MM-DD"},
			{
				CustomID: "order_type", Name: "订单类型", Type: "radioV2", Required: true,
				Options: []ApprovalWidgetOption{{Key: "std", Text: "标准销售"}, {Key: "rush", Text: "加急订单"}},
			},
			{
				CustomID: "order_items", Name: "订单明细", Type: "fieldList", Required: true,
				Children: []ApprovalFormFieldSpec{
					{CustomID: "material_code", Name: "物料编码", Type: "input", Required: true},
					{CustomID: "qty", Name: "数量", Type: "number", Required: true},
				},
			},
		},
		Nodes: []OverwriteApprovalNode{
			{Name: "销售总监审批", ApproverStrategy: "Personal", NodeType: "OR", ApproverIDs: []string{"ou_director_1"}},
		},
	}

	payload, uidType, widgetCnt, firstStrat, err := BuildGenericApprovalPayload(req)
	require.NoError(t, err)
	require.Equal(t, "open_id", uidType)
	require.Equal(t, 6, widgetCnt)
	require.Equal(t, "Personal", firstStrat)
	require.Equal(t, "KINGDEE_SAL_CODE_1", payload["approval_code"])

	formObj := payload["form"].(map[string]string)
	var widgets []map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(formObj["form_content"]), &widgets))
	require.Len(t, widgets, 5)
	require.Equal(t, "amount", widgets[1]["type"])
	require.Equal(t, "CNY", widgets[1]["currency"])
	require.Equal(t, "fieldList", widgets[4]["type"])
	flVal, ok := widgets[4]["value"].([]interface{})
	require.True(t, ok)
	require.Len(t, flVal, 2)

	// Verify ConvertDetailToFormFields reconstructs nested fieldList from GET widgets
	rebuilt := ConvertDetailToFormFields([]ApprovalWidget{
		{ID: "w1", CustomID: "bill_no", Name: "单据编号", Type: "input", Scope: "master"},
		{ID: "w2", CustomID: "material_code", Name: "物料编码", Type: "input", Scope: "detail", ParentWidgetID: "w_list"},
		{ID: "w3", CustomID: "qty", Name: "数量", Type: "number", Scope: "detail", ParentWidgetID: "w_list"},
	})
	require.Len(t, rebuilt, 2)
	require.Equal(t, "fieldList", rebuilt[1].Type)
	require.Len(t, rebuilt[1].Children, 2)
}

func TestReportSplitTimeWindows(t *testing.T) {
	const day = int64(86400)
	const maxWin = 7 * day

	// 1. Single day: [00:00:00, 23:59:59] -> 1 chunk
	single := splitReportTimeWindows(1700000000, 1700000000+day-1, maxWin)
	require.Equal(t, [][2]int64{{1700000000, 1700000000 + day - 1}}, single)

	// 2. Exact 7 days: [Day1 00:00:00, Day7 23:59:59] -> 1 chunk
	base := int64(1700000000)
	week := splitReportTimeWindows(base, base+7*day-1, maxWin)
	require.Equal(t, [][2]int64{{base, base + 7*day - 1}}, week)

	// 3. 31-day month: [Day1 00:00:00, Day31 23:59:59] -> 5 contiguous non-overlapping chunks (7+7+7+7+3 days)
	monthEnd := base + 31*day - 1
	month := splitReportTimeWindows(base, monthEnd, maxWin)
	require.Len(t, month, 5)
	require.Equal(t, base, month[0][0])
	require.Equal(t, monthEnd, month[4][1])
	for i := range month {
		require.LessOrEqual(t, month[i][1]-month[i][0]+1, maxWin)
		if i > 0 {
			require.Equal(t, month[i-1][1]+1, month[i][0], "windows must be contiguous and non-overlapping")
		}
	}

	// 4. Invalid / inverted range -> empty
	require.Empty(t, splitReportTimeWindows(base+100, base, maxWin))
	require.Empty(t, splitReportTimeWindows(10, -1, maxWin))

	// 5. Equal start and end -> 1 point window
	require.Equal(t, [][2]int64{{base, base}}, splitReportTimeWindows(base, base, maxWin))
}

func TestReportDedupTasks(t *testing.T) {
	require.Nil(t, dedupReportTasks(nil))
	require.Nil(t, dedupReportTasks([]ReportTask{}))

	tasks := []ReportTask{
		{TaskID: "t1", FromUserID: "u1", FromUserName: "张三", CommitTime: 100},
		{TaskID: "t1", FromUserID: "u1", FromUserName: "张三", CommitTime: 100}, // duplicate TaskID
		{TaskID: "", FromUserID: "u2", FromUserName: "李四", CommitTime: 200},
		{TaskID: "", FromUserID: "u2", FromUserName: "李四", CommitTime: 200}, // duplicate fallback key
		{TaskID: "", FromUserID: "u2", FromUserName: "李四", CommitTime: 201}, // different CommitTime
		{TaskID: "t2", FromUserID: "u1", FromUserName: "张三", CommitTime: 100}, // different TaskID
	}

	got := dedupReportTasks(tasks)
	require.Len(t, got, 4)
	require.Equal(t, "t1", got[0].TaskID)
	require.Equal(t, "u2", got[1].FromUserID)
	require.Equal(t, int64(200), got[1].CommitTime)
	require.Equal(t, int64(201), got[2].CommitTime)
	require.Equal(t, "t2", got[3].TaskID)
}
