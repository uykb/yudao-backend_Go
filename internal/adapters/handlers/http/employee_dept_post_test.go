package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"yw-attendance-engine/internal/adapters/hikvision"
)

func TestIsPlaceholderHikDeptNameAndCleanDeptName(t *testing.T) {
	placeholders := []string{
		"",
		"   ",
		"耀威的互联",
		"耀威的互联/排班打卡",
		"排班打卡",
		"广州耀威塑胶有限公司/排班打卡",
		"广州耀威塑胶有限公司",
		"耀威车间",
		"飞书打卡",
		"默认根组织",
	}
	for _, p := range placeholders {
		require.True(t, hikvision.IsPlaceholderHikDeptName(p), "expected placeholder: %q", p)
		require.Equal(t, "车间员工", cleanDeptName(p), "cleanDeptName(%q)", p)
	}

	reals := []string{
		"新和生产部",
		"鳌头生产部",
		"工程技术部",
		"广州耀威塑胶有限公司/吹瓶车间",
		"耀威的互联/品管部",
	}
	for _, r := range reals {
		require.False(t, hikvision.IsPlaceholderHikDeptName(r), "expected real dept: %q", r)
	}
	require.Equal(t, "吹瓶车间", hikvision.ExtractMeaningfulHikDeptName("广州耀威塑胶有限公司/吹瓶车间"))
	require.Equal(t, "品管部", hikvision.ExtractMeaningfulHikDeptName("耀威的互联/品管部"))
}

func TestEmployeeDeptTreeFilterSyncAndOrgBatchUpdate(t *testing.T) {
	env := setupSecurityTestEnv(t)
	ctx := context.Background()

	// Seed dept tree: 210 生产部 -> (203 鳌头生产部, 204 新和生产部), 205 销售部
	_, err := env.store.ExecWrite(ctx, `
		INSERT INTO system_dept (id, name, parent_id, sort, status, tenant_id, deleted) VALUES
		(210, '生产部', 100, 1, 0, 1, 0),
		(203, '鳌头生产部', 210, 2, 0, 1, 0),
		(204, '新和生产部', 210, 3, 0, 1, 0),
		(205, '销售部', 100, 4, 0, 1, 0)
	`)
	require.NoError(t, err)

	// 1. Create two employees via API (one with multi-line remark, one without remark)
	c1Body := `{"employeeNo":"1001","name":"张三","factoryName":"新和厂区","deptId":204,"remark":"残疾人\n6栋注塑"}`
	wC1 := httptest.NewRecorder()
	env.router.ServeHTTP(wC1, authReq(http.MethodPost, "/admin-api/attendance/employee/create", strings.NewReader(c1Body), env.token, "1"))
	require.Equal(t, http.StatusOK, wC1.Code)
	var c1Resp struct {
		Code int   `json:"code"`
		Data int64 `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wC1.Body.Bytes(), &c1Resp))
	require.Equal(t, 0, c1Resp.Code)
	attID1 := c1Resp.Data

	c2Body := `{"employeeNo":"1002","name":"李四","factoryName":"鳌头厂区","deptName":"耀威的互联/排班打卡","remark":""}`
	wC2 := httptest.NewRecorder()
	env.router.ServeHTTP(wC2, authReq(http.MethodPost, "/admin-api/attendance/employee/create", strings.NewReader(c2Body), env.token, "1"))
	require.Equal(t, http.StatusOK, wC2.Code)
	var c2Resp struct {
		Code int   `json:"code"`
		Data int64 `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wC2.Body.Bytes(), &c2Resp))
	require.Equal(t, 0, c2Resp.Code)
	attID2 := c2Resp.Data

	// Verify HRM page reflects real deptName & normalized postName
	wHrm := httptest.NewRecorder()
	env.router.ServeHTTP(wHrm, authReq(http.MethodGet, "/admin-api/hrm/employee/page?pageNo=1&pageSize=20&deptId=210", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wHrm.Code)
	var hrmPage struct {
		Code int `json:"code"`
		Data struct {
			Total int64 `json:"total"`
			List  []struct {
				ID         int64  `json:"id"`
				EmployeeNo string `json:"employeeNo"`
				DeptID     int64  `json:"deptId"`
				DeptName   string `json:"deptName"`
				PostName   string `json:"postName"`
			} `json:"list"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wHrm.Body.Bytes(), &hrmPage))
	require.Equal(t, 0, hrmPage.Code)
	require.Equal(t, int64(2), hrmPage.Data.Total, "parent deptId=210 must include both 203 and 204 descendants")

	var hrmID1, hrmID2 int64
	for _, it := range hrmPage.Data.List {
		switch it.EmployeeNo {
		case "x1001":
			hrmID1 = it.ID
			require.Equal(t, int64(204), it.DeptID)
			require.Equal(t, "新和生产部", it.DeptName)
			require.Equal(t, "残疾人 / 6栋注塑", it.PostName)
		case "a1002":
			hrmID2 = it.ID
			require.Equal(t, int64(203), it.DeptID)
			require.Equal(t, "鳌头生产部", it.DeptName)
			require.Equal(t, "车间员工", it.PostName)
		}
	}
	require.NotZero(t, hrmID1)
	require.NotZero(t, hrmID2)

	// 2. Single update via /admin-api/hrm/employee/update-org syncs back to attendance_employee
	updBody := fmt.Sprintf(`{"id":%d,"deptId":205,"postName":"销售跟单"}`, hrmID2)
	wUpd := httptest.NewRecorder()
	env.router.ServeHTTP(wUpd, authReq(http.MethodPut, "/admin-api/hrm/employee/update-org", strings.NewReader(updBody), env.token, "1"))
	require.Equal(t, http.StatusOK, wUpd.Code)
	var updResp struct {
		Code int  `json:"code"`
		Data bool `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wUpd.Body.Bytes(), &updResp))
	require.Equal(t, 0, updResp.Code)
	require.True(t, updResp.Data)

	var aeDeptID int64
	var aeDeptName, aeRemark string
	require.NoError(t, env.store.ReadDB.QueryRowContext(ctx, `
		SELECT dept_id, dept_name, remark FROM attendance_employee WHERE id=?`, attID2).Scan(&aeDeptID, &aeDeptName, &aeRemark))
	require.Equal(t, int64(205), aeDeptID)
	require.Equal(t, "销售部", aeDeptName)
	require.Equal(t, "销售跟单", aeRemark)

	// 3. Batch update via /admin-api/attendance/employee/batch-update-org syncs to hrm_employee
	batchBody := fmt.Sprintf(`{"ids":[%d,%d],"updateDept":true,"deptId":204,"updatePost":true,"postName":"注塑领班"}`, attID1, attID2)
	wBatch := httptest.NewRecorder()
	env.router.ServeHTTP(wBatch, authReq(http.MethodPut, "/admin-api/attendance/employee/batch-update-org", strings.NewReader(batchBody), env.token, "1"))
	require.Equal(t, http.StatusOK, wBatch.Code)
	var batchResp struct {
		Code int   `json:"code"`
		Data int64 `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wBatch.Body.Bytes(), &batchResp))
	require.Equal(t, 0, batchResp.Code)
	require.Equal(t, int64(2), batchResp.Data)

	var hDeptID int64
	var hPost, hRemark string
	require.NoError(t, env.store.ReadDB.QueryRowContext(ctx, `
		SELECT dept_id, post_name, remark FROM hrm_employee WHERE id=?`, hrmID2).Scan(&hDeptID, &hPost, &hRemark))
	require.Equal(t, int64(204), hDeptID)
	require.Equal(t, "注塑领班", hPost)
	require.Equal(t, "注塑领班", hRemark)

	// 4. Batch update via /admin-api/hrm/employee/batch-update-org clearing post -> "车间员工"
	batchHrmBody := fmt.Sprintf(`{"ids":[%d],"updateDept":false,"updatePost":true,"postName":""}`, hrmID1)
	wBatchHrm := httptest.NewRecorder()
	env.router.ServeHTTP(wBatchHrm, authReq(http.MethodPut, "/admin-api/hrm/employee/batch-update-org", strings.NewReader(batchHrmBody), env.token, "1"))
	require.Equal(t, http.StatusOK, wBatchHrm.Code)

	require.NoError(t, env.store.ReadDB.QueryRowContext(ctx, `SELECT post_name, remark FROM hrm_employee WHERE id=?`, hrmID1).Scan(&hPost, &hRemark))
	require.Equal(t, "车间员工", hPost)
	require.Equal(t, "", hRemark)
	require.NoError(t, env.store.ReadDB.QueryRowContext(ctx, `SELECT remark FROM attendance_employee WHERE id=?`, attID1).Scan(&aeRemark))
	require.Equal(t, "", aeRemark)
}
