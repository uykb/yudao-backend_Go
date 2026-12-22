package http

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestErrorLogMiddleware_FiltersScannerNoiseAndClientDisconnect(t *testing.T) {
	store, _, _, _, _, _ := setupHTTPTestEnv(t)
	ctx := context.Background()

	r := gin.New()
	r.Use(ErrorLogMiddleware(store))
	r.POST("/", func(c *gin.Context) {
		c.Status(http.StatusBadRequest)
	})
	r.POST("/wp-json/batch/v1", func(c *gin.Context) {
		c.Status(http.StatusBadRequest)
	})
	r.GET("/admin-api/system/dict-data/simple-list", func(c *gin.Context) {
		_ = c.Error(fmt.Errorf("http2: stream closed"))
		c.Status(http.StatusOK)
	})
	r.POST("/admin-api/attendance/proxy-apply/create", func(c *gin.Context) {
		c.Status(http.StatusBadRequest)
	})

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/"},
		{http.MethodPost, "/wp-json/batch/v1"},
		{http.MethodGet, "/admin-api/system/dict-data/simple-list"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
	}

	var cnt int
	require.NoError(t, store.ReadDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM infra_api_error_log WHERE deleted=0`).Scan(&cnt))
	require.Equal(t, 0, cnt, "scanner 400 probes and client-disconnect stream errors must not be recorded")

	// Actionable 400 on a real business API write endpoint MUST still be recorded.
	apiReq := httptest.NewRequest(http.MethodPost, "/admin-api/attendance/proxy-apply/create", nil)
	apiW := httptest.NewRecorder()
	r.ServeHTTP(apiW, apiReq)
	require.Equal(t, http.StatusBadRequest, apiW.Code)

	require.NoError(t, store.ReadDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM infra_api_error_log WHERE deleted=0`).Scan(&cnt))
	require.Equal(t, 1, cnt)
}

func TestFullMiddlewareChain_FiltersScannersAndCORS(t *testing.T) {
	env := setupSecurityTestEnv(t)
	ctx := context.Background()

	r := gin.New()
	r.Use(ErrorLogMiddleware(env.store))
	r.Use(CORSMiddleware())
	r.Use(TenantMiddleware())
	r.Use(AuthMiddleware(env.cache, env.sysRepo))
	r.POST("/admin-api/attendance/proxy-apply/create", func(c *gin.Context) {
		c.Status(http.StatusBadRequest)
	})
	r.GET("/admin-api/test/err500", func(c *gin.Context) {
		c.Status(http.StatusInternalServerError)
	})

	// 1. Unknown scanner paths without tenant-id -> 404 and 0 error logs
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/"},
		{http.MethodPost, "/wp-json/batch/v1"},
		{http.MethodGet, "/.svn/wc.db"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, http.StatusNotFound, w.Code, "%s %s should return 404", tc.method, tc.path)
	}

	// 2. Evil Origin OPTIONS preflight -> 403 and 0 error logs
	evilOpt := httptest.NewRequest(http.MethodOptions, "/admin-api/attendance/employee/page", nil)
	evilOpt.Header.Set("Origin", "https://evil.example")
	wOpt := httptest.NewRecorder()
	r.ServeHTTP(wOpt, evilOpt)
	require.Equal(t, http.StatusForbidden, wOpt.Code)

	// 3. Anonymous POST /admin-api/... without tenant-id -> HTTP 200 code 401 and 0 error logs
	anonReq := httptest.NewRequest(http.MethodPost, "/admin-api/attendance/proxy-apply/create", nil)
	wAnon := httptest.NewRecorder()
	r.ServeHTTP(wAnon, anonReq)
	require.Equal(t, http.StatusOK, wAnon.Code)
	var anonResp struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(wAnon.Body.Bytes(), &anonResp))
	require.Equal(t, 401, anonResp.Code)

	var cnt int
	require.NoError(t, env.store.ReadDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM infra_api_error_log WHERE deleted=0`).Scan(&cnt))
	require.Equal(t, 0, cnt)

	// 4. Authenticated /admin-api/... write 400 and 500 MUST be recorded
	wBad := httptest.NewRecorder()
	r.ServeHTTP(wBad, authReq(http.MethodPost, "/admin-api/attendance/proxy-apply/create", nil, env.token, "1"))
	require.Equal(t, http.StatusBadRequest, wBad.Code)

	wErr := httptest.NewRecorder()
	r.ServeHTTP(wErr, authReq(http.MethodGet, "/admin-api/test/err500", nil, env.token, "1"))
	require.Equal(t, http.StatusInternalServerError, wErr.Code)

	require.NoError(t, env.store.ReadDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM infra_api_error_log WHERE deleted=0`).Scan(&cnt))
	require.Equal(t, 2, cnt)
}

func TestBatchUpdateAPIErrorLogStatus(t *testing.T) {
	env := setupSecurityTestEnv(t)
	ctx := context.Background()

	var ids []int64
	for i := 1; i <= 3; i++ {
		res, err := env.store.ExecWrite(ctx, `
			INSERT INTO infra_api_error_log (
				trace_id, user_id, user_type, application_name, request_method, request_url,
				request_params, user_ip, user_agent, exception_time, exception_name,
				exception_message, result_code, process_status, tenant_id, deleted
			) VALUES (?, 1, 2, 'yw-attendance-engine', 'POST', ?, '', '1.2.3.4', 'test', datetime('now','+8 hours'), 'HTTP_500', 'err', 500, 0, 1, 0)`,
			fmt.Sprintf("trace-%d", i), fmt.Sprintf("/admin-api/test/%d", i))
		require.NoError(t, err)
		id, _ := res.LastInsertId()
		ids = append(ids, id)
	}

	// 1. Batch mark ids[0] as done (1)
	body1 := fmt.Sprintf(`{"ids":[%d],"processStatus":1}`, ids[0])
	w1 := httptest.NewRecorder()
	env.router.ServeHTTP(w1, authReq(http.MethodPut, "/admin-api/infra/api-error-log/batch-update-status", strings.NewReader(body1), env.token, "1"))
	require.Equal(t, http.StatusOK, w1.Code)
	var resp1 struct {
		Code int   `json:"code"`
		Data int64 `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w1.Body.Bytes(), &resp1))
	require.Equal(t, 0, resp1.Code)
	require.Equal(t, int64(1), resp1.Data)

	// 2. Mark all remaining pending logs as ignored (2)
	w2 := httptest.NewRecorder()
	env.router.ServeHTTP(w2, authReq(http.MethodPut, "/admin-api/infra/api-error-log/batch-update-status", strings.NewReader(`{"allPending":true,"processStatus":2}`), env.token, "1"))
	require.Equal(t, http.StatusOK, w2.Code)
	var resp2 struct {
		Code int   `json:"code"`
		Data int64 `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &resp2))
	require.Equal(t, 0, resp2.Code)
	require.Equal(t, int64(2), resp2.Data)

	var s0, s1, s2 int
	require.NoError(t, env.store.ReadDB.QueryRowContext(ctx, `SELECT process_status FROM infra_api_error_log WHERE id=?`, ids[0]).Scan(&s0))
	require.NoError(t, env.store.ReadDB.QueryRowContext(ctx, `SELECT process_status FROM infra_api_error_log WHERE id=?`, ids[1]).Scan(&s1))
	require.NoError(t, env.store.ReadDB.QueryRowContext(ctx, `SELECT process_status FROM infra_api_error_log WHERE id=?`, ids[2]).Scan(&s2))
	require.Equal(t, 1, s0)
	require.Equal(t, 2, s1)
	require.Equal(t, 2, s2)
}

func TestDictSimpleList_CacheGzipAndInvalidation(t *testing.T) {
	env := setupSecurityTestEnv(t)

	// 1. Gzip request
	reqGz := authReq(http.MethodGet, "/admin-api/system/dict-data/simple-list", nil, env.token, "1")
	reqGz.Header.Set("Accept-Encoding", "gzip, deflate")
	wGz := httptest.NewRecorder()
	env.router.ServeHTTP(wGz, reqGz)
	require.Equal(t, http.StatusOK, wGz.Code)
	require.Equal(t, "gzip", wGz.Header().Get("Content-Encoding"))
	require.Contains(t, strings.Join(wGz.Header().Values("Vary"), ","), "Accept-Encoding")

	zr, err := gzip.NewReader(bytes.NewReader(wGz.Body.Bytes()))
	require.NoError(t, err)
	rawBytes, err := io.ReadAll(zr)
	require.NoError(t, err)
	require.NoError(t, zr.Close())

	var listResp struct {
		Code int `json:"code"`
		Data []struct {
			DictType string `json:"dictType"`
			Label    string `json:"label"`
			Value    string `json:"value"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rawBytes, &listResp))
	require.Equal(t, 0, listResp.Code)
	initialCount := len(listResp.Data)

	// 2. Plain JSON request (no Accept-Encoding)
	wPlain := httptest.NewRecorder()
	env.router.ServeHTTP(wPlain, authReq(http.MethodGet, "/admin-api/system/dict-data/simple-list", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wPlain.Code)
	require.Empty(t, wPlain.Header().Get("Content-Encoding"))
	var plainResp struct {
		Code int           `json:"code"`
		Data []interface{} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wPlain.Body.Bytes(), &plainResp))
	require.Equal(t, 0, plainResp.Code)
	require.Equal(t, initialCount, len(plainResp.Data))

	// 3. Create new dict data -> invalidates cache immediately
	createBody := `{"sort":1,"label":"缓存测试项","value":"cache_test_val","dictType":"sys_cache_test","status":0}`
	wCreate := httptest.NewRecorder()
	env.router.ServeHTTP(wCreate, authReq(http.MethodPost, "/admin-api/system/dict-data/create", strings.NewReader(createBody), env.token, "1"))
	require.Equal(t, http.StatusOK, wCreate.Code)

	wAfter := httptest.NewRecorder()
	env.router.ServeHTTP(wAfter, authReq(http.MethodGet, "/admin-api/system/dict-data/simple-list", nil, env.token, "1"))
	require.Equal(t, http.StatusOK, wAfter.Code)
	var afterResp struct {
		Code int `json:"code"`
		Data []struct {
			DictType string `json:"dictType"`
			Value    string `json:"value"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(wAfter.Body.Bytes(), &afterResp))
	require.Equal(t, initialCount+1, len(afterResp.Data))
	found := false
	for _, item := range afterResp.Data {
		if item.DictType == "sys_cache_test" && item.Value == "cache_test_val" {
			found = true
			break
		}
	}
	require.True(t, found, "new dict item must be visible immediately after cache invalidation")
}
