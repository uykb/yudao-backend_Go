package http

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
