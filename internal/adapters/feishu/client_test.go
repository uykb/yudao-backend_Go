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
}
