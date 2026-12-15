package http

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"

	"yw-attendance-engine/internal/adapters/db"
)

const infraConfigCachePrefix = "infra:cfg:"

var lastErrLogPruneUnix int64

// APIErrorLogEntry 描述轻量异常与外部回调失败日志条目
type APIErrorLogEntry struct {
	TraceID           string
	UserID            int64
	UserType          int
	ApplicationName   string
	RequestMethod     string
	RequestURL        string
	RequestParams     string
	UserIP            string
	UserAgent         string
	ExceptionName     string
	ExceptionMessage  string
	ExceptionRootMsg  string
	ExceptionStack    string
	ResultCode        int
	TenantID          int64
}

func parseInfraPageParams(c *gin.Context) (pageNo, pageSize, offset int) {
	pageNo, _ = strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ = strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	} else if pageSize > 200 {
		pageSize = 200
	}
	offset = (pageNo - 1) * pageSize
	return pageNo, pageSize, offset
}

func parseDateRangeQuery(c *gin.Context, key string) (string, string) {
	arr := c.QueryArray(key + "[]")
	if len(arr) < 2 {
		arr = c.QueryArray(key)
	}
	if len(arr) >= 2 {
		start := strings.TrimSpace(arr[0])
		end := strings.TrimSpace(arr[1])
		if start != "" && end != "" {
			return start, end
		}
	}
	return "", ""
}

func truncateUTF8(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if maxChars <= 0 || utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxChars]) + "...(truncated)"
}

func isSensitiveConfigKey(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	for _, kw := range []string{"secret", "password", "token", "private_key", "privatekey", "access_key", "accesskey"} {
		if strings.Contains(lk, kw) {
			return true
		}
	}
	return false
}

func redactRawQuery(rawQuery string) string {
	rawQuery = strings.TrimSpace(rawQuery)
	if rawQuery == "" {
		return ""
	}
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		return truncateUTF8(rawQuery, 512)
	}
	for k := range vals {
		if isSensitiveConfigKey(k) || strings.Contains(strings.ToLower(k), "auth") {
			vals.Set(k, "***")
		}
	}
	return truncateUTF8(vals.Encode(), 2048)
}

func (h *InfraHandler) loadErrorLogRetentionDays(ctx context.Context) int {
	days := 30
	if h == nil || h.store == nil || h.store.ReadDB == nil {
		return days
	}
	var val string
	err := h.store.ReadDB.QueryRowContext(ctx, `
		SELECT value FROM infra_config WHERE config_key = 'infra.error_log.retention_days' AND deleted = 0 LIMIT 1`).Scan(&val)
	if err == nil {
		if parsed, pErr := strconv.Atoi(strings.TrimSpace(val)); pErr == nil && parsed >= 1 && parsed <= 365 {
			return parsed
		}
	}
	return days
}

// RecordAPIErrorLog 写入轻量异常日志并按保留天数节流清理历史记录
func RecordAPIErrorLog(store *db.Store, entry APIErrorLogEntry) {
	if store == nil || store.WriteDB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	appName := strings.TrimSpace(entry.ApplicationName)
	if appName == "" {
		appName = "yw-attendance-engine"
	}
	userType := entry.UserType
	if userType <= 0 {
		userType = 2
	}
	tenantID := entry.TenantID
	if tenantID <= 0 {
		tenantID = 1
	}
	if entry.ResultCode == 0 {
		entry.ResultCode = 500
	}

	_, _ = store.ExecWrite(ctx, `
		INSERT INTO infra_api_error_log (
			trace_id, user_id, user_type, application_name,
			request_method, request_url, request_params, user_ip, user_agent,
			exception_time, exception_name, exception_message,
			exception_root_cause_message, exception_stack_trace,
			result_code, process_status, tenant_id, deleted
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, datetime('now', '+8 hours'), ?, ?, ?, ?, ?, 0, ?, 0)`,
		truncateUTF8(entry.TraceID, 64),
		entry.UserID,
		userType,
		truncateUTF8(appName, 64),
		truncateUTF8(entry.RequestMethod, 16),
		truncateUTF8(entry.RequestURL, 512),
		truncateUTF8(entry.RequestParams, 2048),
		truncateUTF8(entry.UserIP, 64),
		truncateUTF8(entry.UserAgent, 512),
		truncateUTF8(entry.ExceptionName, 128),
		truncateUTF8(entry.ExceptionMessage, 2048),
		truncateUTF8(entry.ExceptionRootMsg, 1024),
		truncateUTF8(entry.ExceptionStack, 2048),
		entry.ResultCode,
		tenantID,
	)

	nowUnix := time.Now().Unix()
	last := atomic.LoadInt64(&lastErrLogPruneUnix)
	if nowUnix-last >= 3600 && atomic.CompareAndSwapInt64(&lastErrLogPruneUnix, last, nowUnix) {
		retentionDays := 30
		var val string
		if err := store.ReadDB.QueryRowContext(ctx, `
			SELECT value FROM infra_config WHERE config_key = 'infra.error_log.retention_days' AND deleted = 0 LIMIT 1`).Scan(&val); err == nil {
			if d, pErr := strconv.Atoi(strings.TrimSpace(val)); pErr == nil && d >= 1 && d <= 365 {
				retentionDays = d
			}
		}
		cutoff := fmt.Sprintf("-%d days", retentionDays)
		_, _ = store.ExecWrite(ctx, `DELETE FROM infra_api_error_log WHERE exception_time < datetime('now', '+8 hours', ?)`, cutoff)
	}
}

func isClientDisconnectErr(msg string) bool {
	lower := strings.ToLower(msg)
	for _, kw := range []string{
		"http2: stream closed",
		"context canceled",
		"broken pipe",
		"connection reset by peer",
		"client disconnected",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// ErrorLogMiddleware 轻量异常日志采集中间件（仅捕获 5xx / 403 / 已知业务路由异常写请求 / 外部回调异常，过滤公网扫描器探测与客户端断流）
func ErrorLogMiddleware(store *db.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()

		if store == nil {
			return
		}
		path := c.Request.URL.Path
		if path == "/health" || path == "/metrics" ||
			strings.HasPrefix(path, "/admin-api/infra/api-error-log") ||
			strings.HasPrefix(path, "/admin-api/infra/file/static/") {
			return
		}

		status := c.Writer.Status()
		isWebhookOrCallback := strings.Contains(path, "webhook") || strings.Contains(path, "hik-push")
		isKnownAPIPath := strings.HasPrefix(path, "/admin-api/") || strings.HasPrefix(path, "/attendance/") || isWebhookOrCallback
		isAnonymousTenantReject := c.GetBool("tenant_header_rejected") && strings.TrimSpace(c.GetHeader("Authorization")) == ""
		isCORSPreflightReject := c.GetBool("cors_preflight_rejected") || (c.Request.Method == http.MethodOptions && status == http.StatusForbidden)
		hasActionableErr := len(c.Errors) > 0 && (status >= 500 || !isClientDisconnectErr(c.Errors.String()))
		shouldRecord := status >= 500 ||
			(status == http.StatusForbidden && isKnownAPIPath && !isCORSPreflightReject) ||
			(status == http.StatusBadRequest && isKnownAPIPath && !isAnonymousTenantReject && (c.Request.Method != http.MethodGet || isWebhookOrCallback)) ||
			hasActionableErr
		if !shouldRecord {
			return
		}

		excName := fmt.Sprintf("HTTP_%d", status)
		excMsg := http.StatusText(status)
		if len(c.Errors) > 0 {
			excName = "GIN_HANDLER_ERROR"
			excMsg = c.Errors.String()
		}

		RecordAPIErrorLog(store, APIErrorLogEntry{
			TraceID:          strings.TrimSpace(c.GetHeader("X-Request-Id")),
			UserID:           c.GetInt64("user_id"),
			UserType:         2,
			ApplicationName:  "yw-attendance-engine",
			RequestMethod:    c.Request.Method,
			RequestURL:       path,
			RequestParams:    redactRawQuery(c.Request.URL.RawQuery),
			UserIP:           c.ClientIP(),
			UserAgent:        c.Request.UserAgent(),
			ExceptionName:    excName,
			ExceptionMessage: excMsg,
			ExceptionRootMsg: excMsg,
			ResultCode:       status,
			TenantID:         c.GetInt64("tenant_id"),
		})
	}
}

// --- 1. 文件管理 (/admin-api/infra/file/*) ---

func (h *InfraHandler) PageInfraFile(c *gin.Context) {
	_, pageSize, offset := parseInfraPageParams(c)
	pathQ := strings.TrimSpace(c.Query("path"))
	typeQ := strings.TrimSpace(c.Query("type"))
	startT, endT := parseDateRangeQuery(c, "createTime")

	where := "WHERE deleted = 0"
	var args []interface{}
	if pathQ != "" {
		where += " AND (path LIKE ? OR name LIKE ?)"
		like := "%" + pathQ + "%"
		args = append(args, like, like)
	}
	if typeQ != "" {
		where += " AND type LIKE ?"
		args = append(args, "%"+typeQ+"%")
	}
	if startT != "" && endT != "" {
		where += " AND create_time >= ? AND create_time <= ?"
		args = append(args, startT, endT)
	}

	var total int64
	if err := h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(1) FROM infra_file "+where, args...).Scan(&total); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	queryArgs := append(append([]interface{}{}, args...), pageSize, offset)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, config_id, name, path, url, type, size, create_time
		FROM infra_file `+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]gin.H, 0)
	for rows.Next() {
		var id, configID, size int64
		var name, path, fileURL, fileType string
		var ct db.LocalTime
		if scanErr := rows.Scan(&id, &configID, &name, &path, &fileURL, &fileType, &size, &ct); scanErr == nil {
			list = append(list, gin.H{
				"id":         id,
				"configId":   configID,
				"name":       name,
				"path":       path,
				"url":        fileURL,
				"type":       fileType,
				"size":       size,
				"createTime": ct.Time.UnixMilli(),
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *InfraHandler) CreateInfraFile(c *gin.Context) {
	var req struct {
		ConfigID int64  `json:"configId"`
		Name     string `json:"name"`
		Path     string `json:"path"`
		URL      string `json:"url"`
		Type     string `json:"type"`
		Size     int64  `json:"size"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.URL) == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "文件名与 URL 不能为空", "data": nil})
		return
	}
	if strings.TrimSpace(req.Type) == "" {
		req.Type = "application/octet-stream"
	}
	res, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO infra_file (config_id, name, path, url, type, size, creator, deleted)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0)`,
		req.ConfigID, strings.TrimSpace(req.Name), strings.TrimSpace(req.Path),
		strings.TrimSpace(req.URL), strings.TrimSpace(req.Type), req.Size, c.GetString("username"))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	newID, _ := res.LastInsertId()
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *InfraHandler) deleteInfraFileByIDs(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	pathsToRemove := make([]string, 0, len(ids))
	err := h.store.WithWriteTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if id <= 0 {
				continue
			}
			var storedPath string
			_ = tx.QueryRowContext(ctx, `SELECT path FROM infra_file WHERE id = ? AND deleted = 0`, id).Scan(&storedPath)
			if _, e := tx.ExecContext(ctx, `
				UPDATE infra_file SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE id = ? AND deleted = 0`, id); e != nil {
				return e
			}
			if strings.TrimSpace(storedPath) != "" {
				pathsToRemove = append(pathsToRemove, storedPath)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	baseDir := h.uploadBaseDir()
	for _, p := range pathsToRemove {
		clean := filepath.Base(strings.TrimSpace(p))
		if clean != "" && clean != "." && clean != ".." {
			_ = os.Remove(filepath.Join(baseDir, clean))
		}
	}
	return nil
}

func (h *InfraHandler) DeleteInfraFile(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "id 无效", "data": false})
		return
	}
	if err := h.deleteInfraFileByIDs(c.Request.Context(), []int64{id}); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) DeleteInfraFileList(c *gin.Context) {
	var ids []int64
	for _, part := range strings.Split(strings.TrimSpace(c.Query("ids")), ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	if err := h.deleteInfraFileByIDs(c.Request.Context(), ids); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

// --- 2. 参数配置管理 (/admin-api/infra/config/*) ---

func (h *InfraHandler) GetConfigValueByKey(c *gin.Context) {
	key := strings.TrimSpace(c.Query("key"))
	if key == "" || key == "url.swagger" {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": "", "msg": "success"})
		return
	}
	if isSensitiveConfigKey(key) {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": "", "msg": "success"})
		return
	}
	if h.cache != nil {
		if cached, ok := h.cache.Get(c.Request.Context(), infraConfigCachePrefix+key); ok {
			c.JSON(http.StatusOK, gin.H{"code": 0, "data": cached, "msg": "success"})
			return
		}
	}
	var val string
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT value FROM infra_config WHERE config_key = ? AND deleted = 0 LIMIT 1`, key).Scan(&val)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": "", "msg": "success"})
		return
	}
	if h.cache != nil {
		_ = h.cache.Set(c.Request.Context(), infraConfigCachePrefix+key, val, 5*time.Minute)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": val, "msg": "success"})
}

func buildInfraConfigWhere(c *gin.Context) (string, []interface{}) {
	where := "WHERE deleted = 0"
	var args []interface{}
	if name := strings.TrimSpace(c.Query("name")); name != "" {
		where += " AND name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if key := strings.TrimSpace(c.Query("key")); key != "" {
		where += " AND config_key LIKE ?"
		args = append(args, "%"+key+"%")
	}
	if typeStr := strings.TrimSpace(c.Query("type")); typeStr != "" {
		if tp, err := strconv.Atoi(typeStr); err == nil {
			where += " AND type = ?"
			args = append(args, tp)
		}
	}
	if startT, endT := parseDateRangeQuery(c, "createTime"); startT != "" && endT != "" {
		where += " AND create_time >= ? AND create_time <= ?"
		args = append(args, startT, endT)
	}
	return where, args
}

func (h *InfraHandler) PageInfraConfig(c *gin.Context) {
	_, pageSize, offset := parseInfraPageParams(c)
	where, args := buildInfraConfigWhere(c)

	var total int64
	if err := h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(1) FROM infra_config "+where, args...).Scan(&total); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	queryArgs := append(append([]interface{}{}, args...), pageSize, offset)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, category, type, name, config_key, value, visible, COALESCE(remark, ''), create_time
		FROM infra_config `+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]gin.H, 0)
	for rows.Next() {
		var id int64
		var tp, vis int
		var category, name, cfgKey, val, remark string
		var ct db.LocalTime
		if scanErr := rows.Scan(&id, &category, &tp, &name, &cfgKey, &val, &vis, &remark, &ct); scanErr == nil {
			list = append(list, gin.H{
				"id":         id,
				"category":   category,
				"type":       tp,
				"name":       name,
				"key":        cfgKey,
				"value":      val,
				"visible":    vis == 1,
				"remark":     remark,
				"createTime": ct.Time.UnixMilli(),
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *InfraHandler) GetInfraConfig(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "id 无效", "data": nil})
		return
	}
	var tp, vis int
	var category, name, cfgKey, val, remark string
	var ct db.LocalTime
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT category, type, name, config_key, value, visible, COALESCE(remark, ''), create_time
		FROM infra_config WHERE id = ? AND deleted = 0`, id).Scan(&category, &tp, &name, &cfgKey, &val, &vis, &remark, &ct)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "参数配置不存在", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"id":         id,
			"category":   category,
			"type":       tp,
			"name":       name,
			"key":        cfgKey,
			"value":      val,
			"visible":    vis == 1,
			"remark":     remark,
			"createTime": ct.Time.UnixMilli(),
		},
	})
}

func (h *InfraHandler) CreateInfraConfig(c *gin.Context) {
	var req struct {
		Category string `json:"category"`
		Name     string `json:"name"`
		Key      string `json:"key"`
		Value    string `json:"value"`
		Visible  *bool  `json:"visible"`
		Remark   string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误", "data": nil})
		return
	}
	req.Category = strings.TrimSpace(req.Category)
	req.Name = strings.TrimSpace(req.Name)
	req.Key = strings.TrimSpace(req.Key)
	req.Value = strings.TrimSpace(req.Value)
	if req.Category == "" || req.Name == "" || req.Key == "" || req.Value == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数分类、名称、键名和键值均不能为空", "data": nil})
		return
	}
	if isSensitiveConfigKey(req.Key) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "禁止在明文参数中心保存密钥/密码/Token等敏感配置", "data": nil})
		return
	}

	var exists int
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `SELECT COUNT(1) FROM infra_config WHERE config_key = ? AND deleted = 0`, req.Key).Scan(&exists)
	if exists > 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数键名已存在: " + req.Key, "data": nil})
		return
	}

	vis := 1
	if req.Visible != nil && !*req.Visible {
		vis = 0
	}
	res, err := h.store.ExecWrite(c.Request.Context(), `
		INSERT INTO infra_config (category, type, name, config_key, value, visible, remark, creator, deleted)
		VALUES (?, 2, ?, ?, ?, ?, ?, ?, 0)`,
		req.Category, req.Name, req.Key, req.Value, vis, strings.TrimSpace(req.Remark), c.GetString("username"))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	if h.cache != nil {
		_ = h.cache.Del(c.Request.Context(), infraConfigCachePrefix+req.Key)
	}
	newID, _ := res.LastInsertId()
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *InfraHandler) UpdateInfraConfig(c *gin.Context) {
	var req struct {
		ID       int64  `json:"id"`
		Category string `json:"category"`
		Name     string `json:"name"`
		Key      string `json:"key"`
		Value    string `json:"value"`
		Visible  *bool  `json:"visible"`
		Remark   string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数 id 无效", "data": false})
		return
	}
	req.Category = strings.TrimSpace(req.Category)
	req.Name = strings.TrimSpace(req.Name)
	req.Key = strings.TrimSpace(req.Key)
	req.Value = strings.TrimSpace(req.Value)
	if req.Category == "" || req.Name == "" || req.Key == "" || req.Value == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数分类、名称、键名和键值均不能为空", "data": false})
		return
	}
	if isSensitiveConfigKey(req.Key) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "禁止在明文参数中心保存密钥/密码/Token等敏感配置", "data": false})
		return
	}

	var oldKey string
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `SELECT config_key FROM infra_config WHERE id = ? AND deleted = 0`, req.ID).Scan(&oldKey)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "参数配置不存在", "data": false})
		return
	}

	var dup int
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `SELECT COUNT(1) FROM infra_config WHERE config_key = ? AND id != ? AND deleted = 0`, req.Key, req.ID).Scan(&dup)
	if dup > 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数键名已存在: " + req.Key, "data": false})
		return
	}

	vis := 1
	if req.Visible != nil && !*req.Visible {
		vis = 0
	}
	_, err = h.store.ExecWrite(c.Request.Context(), `
		UPDATE infra_config
		SET category = ?, name = ?, config_key = ?, value = ?, visible = ?, remark = ?, updater = ?, update_time = datetime('now', '+8 hours')
		WHERE id = ? AND deleted = 0`,
		req.Category, req.Name, req.Key, req.Value, vis, strings.TrimSpace(req.Remark), c.GetString("username"), req.ID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	if h.cache != nil {
		if oldKey != "" {
			_ = h.cache.Del(c.Request.Context(), infraConfigCachePrefix+oldKey)
		}
		_ = h.cache.Del(c.Request.Context(), infraConfigCachePrefix+req.Key)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) deleteInfraConfigsByIDs(ctx context.Context, ids []int64) (string, error) {
	var keysToEvict []string
	var errMsg string
	err := h.store.WithWriteTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if id <= 0 {
				continue
			}
			var tp int
			var cfgKey string
			qErr := tx.QueryRowContext(ctx, `SELECT type, config_key FROM infra_config WHERE id = ? AND deleted = 0`, id).Scan(&tp, &cfgKey)
			if qErr == sql.ErrNoRows {
				continue
			}
			if qErr != nil {
				return qErr
			}
			if tp == 1 {
				errMsg = fmt.Sprintf("系统内置参数[%s]禁止删除", cfgKey)
				return fmt.Errorf("%s", errMsg)
			}
			if _, e := tx.ExecContext(ctx, `
				UPDATE infra_config SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE id = ? AND deleted = 0`, id); e != nil {
				return e
			}
			keysToEvict = append(keysToEvict, cfgKey)
		}
		return nil
	})
	if err != nil {
		return errMsg, err
	}
	if h.cache != nil {
		for _, k := range keysToEvict {
			_ = h.cache.Del(ctx, infraConfigCachePrefix+k)
		}
	}
	return "", nil
}

func (h *InfraHandler) DeleteInfraConfig(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "id 无效", "data": false})
		return
	}
	if badMsg, err := h.deleteInfraConfigsByIDs(c.Request.Context(), []int64{id}); err != nil {
		code := 500
		if badMsg != "" {
			code = 400
		}
		c.JSON(http.StatusOK, gin.H{"code": code, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) DeleteInfraConfigList(c *gin.Context) {
	var ids []int64
	for _, part := range strings.Split(strings.TrimSpace(c.Query("ids")), ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	if badMsg, err := h.deleteInfraConfigsByIDs(c.Request.Context(), ids); err != nil {
		code := 500
		if badMsg != "" {
			code = 400
		}
		c.JSON(http.StatusOK, gin.H{"code": code, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) ExportInfraConfig(c *gin.Context) {
	where, args := buildInfraConfigWhere(c)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, category, type, name, config_key, value, visible, COALESCE(remark, ''), create_time
		FROM infra_config `+where+` ORDER BY id DESC LIMIT 5000`, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error()})
		return
	}
	defer rows.Close()

	f := excelize.NewFile()
	defer f.Close()
	sheet := f.GetSheetName(0)
	headers := []string{"参数主键", "参数分类", "参数名称", "参数键名", "参数键值", "系统内置", "是否可见", "备注", "创建时间"}
	for i, hd := range headers {
		cell, _ := excelize.CoordinatesToCellName(i+1, 1)
		_ = f.SetCellValue(sheet, cell, hd)
	}
	rowIdx := 2
	for rows.Next() {
		var id int64
		var tp, vis int
		var category, name, cfgKey, val, remark string
		var ct db.LocalTime
		if scanErr := rows.Scan(&id, &category, &tp, &name, &cfgKey, &val, &vis, &remark, &ct); scanErr == nil {
			tpLabel := "自定义"
			if tp == 1 {
				tpLabel = "系统内置"
			}
			visLabel := "否"
			if vis == 1 {
				visLabel = "是"
			}
			vals := []interface{}{id, category, name, cfgKey, val, tpLabel, visLabel, remark, ct.Time.Format("2006-01-02 15:04:05")}
			for colIdx, v := range vals {
				cell, _ := excelize.CoordinatesToCellName(colIdx+1, rowIdx)
				_ = f.SetCellValue(sheet, cell, v)
			}
			rowIdx++
		}
	}

	c.Header("Content-Disposition", "attachment; filename*=UTF-8''"+url.QueryEscape("参数配置.xlsx"))
	c.Header("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	_ = f.Write(c.Writer)
}

// --- 3. 轻量异常与回调日志 (/admin-api/infra/api-error-log/*) ---

func buildAPIErrorLogWhere(c *gin.Context) (string, []interface{}) {
	where := "WHERE deleted = 0"
	var args []interface{}
	if uidStr := strings.TrimSpace(c.Query("userId")); uidStr != "" {
		if uid, err := strconv.ParseInt(uidStr, 10, 64); err == nil {
			where += " AND user_id = ?"
			args = append(args, uid)
		}
	}
	if utStr := strings.TrimSpace(c.Query("userType")); utStr != "" {
		if ut, err := strconv.Atoi(utStr); err == nil {
			where += " AND user_type = ?"
			args = append(args, ut)
		}
	}
	if appName := strings.TrimSpace(c.Query("applicationName")); appName != "" {
		where += " AND application_name LIKE ?"
		args = append(args, "%"+appName+"%")
	}
	if reqURL := strings.TrimSpace(c.Query("requestUrl")); reqURL != "" {
		where += " AND request_url LIKE ?"
		args = append(args, "%"+reqURL+"%")
	}
	if psStr := strings.TrimSpace(c.Query("processStatus")); psStr != "" {
		if ps, err := strconv.Atoi(psStr); err == nil {
			where += " AND process_status = ?"
			args = append(args, ps)
		}
	}
	if startT, endT := parseDateRangeQuery(c, "exceptionTime"); startT != "" && endT != "" {
		where += " AND exception_time >= ? AND exception_time <= ?"
		args = append(args, startT, endT)
	}
	return where, args
}

func (h *InfraHandler) PageAPIErrorLog(c *gin.Context) {
	_, pageSize, offset := parseInfraPageParams(c)
	where, args := buildAPIErrorLogWhere(c)

	var total int64
	if err := h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(1) FROM infra_api_error_log "+where, args...).Scan(&total); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	queryArgs := append(append([]interface{}{}, args...), pageSize, offset)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, trace_id, user_id, user_type, application_name,
		       request_method, request_url, request_params, user_ip, user_agent,
		       exception_time, exception_name, exception_message,
		       exception_root_cause_message, exception_stack_trace,
		       result_code, process_status, process_time, process_user_id, create_time
		FROM infra_api_error_log `+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	defer rows.Close()

	list := make([]gin.H, 0)
	for rows.Next() {
		var id, userID, procUID int64
		var userType, resultCode, procStatus int
		var traceID, appName, method, reqURL, reqParams, ip, ua, excName, excMsg, rootMsg, stack string
		var excTime, ct db.LocalTime
		var procTime db.NullLocalTime
		if scanErr := rows.Scan(
			&id, &traceID, &userID, &userType, &appName,
			&method, &reqURL, &reqParams, &ip, &ua,
			&excTime, &excName, &excMsg, &rootMsg, &stack,
			&resultCode, &procStatus, &procTime, &procUID, &ct,
		); scanErr == nil {
			item := gin.H{
				"id":                        id,
				"traceId":                   traceID,
				"userId":                    userID,
				"userType":                  userType,
				"applicationName":           appName,
				"requestMethod":             method,
				"requestUrl":                reqURL,
				"requestParams":             reqParams,
				"userIp":                    ip,
				"userAgent":                 ua,
				"exceptionTime":             excTime.Time.UnixMilli(),
				"exceptionName":             excName,
				"exceptionMessage":          excMsg,
				"exceptionRootCauseMessage": rootMsg,
				"exceptionStackTrace":       stack,
				"resultCode":                resultCode,
				"processStatus":             procStatus,
				"processUserId":             procUID,
				"createTime":                ct.Time.UnixMilli(),
			}
			if procTime.Valid {
				item["processTime"] = procTime.Time.UnixMilli()
			}
			list = append(list, item)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *InfraHandler) UpdateAPIErrorLogStatus(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	ps, err := strconv.Atoi(strings.TrimSpace(c.Query("processStatus")))
	if id <= 0 || err != nil || ps < 0 || ps > 2 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数 id 或 processStatus 无效", "data": false})
		return
	}
	_, execErr := h.store.ExecWrite(c.Request.Context(), `
		UPDATE infra_api_error_log
		SET process_status = ?, process_user_id = ?, process_time = datetime('now', '+8 hours')
		WHERE id = ? AND deleted = 0`, ps, c.GetInt64("user_id"), id)
	if execErr != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": execErr.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) BatchUpdateAPIErrorLogStatus(c *gin.Context) {
	var req struct {
		IDs           []int64 `json:"ids"`
		ProcessStatus int     `json:"processStatus"`
		AllPending    bool    `json:"allPending"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ProcessStatus < 0 || req.ProcessStatus > 2 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数 ids 或 processStatus 无效", "data": 0})
		return
	}

	var res sql.Result
	var execErr error
	uid := c.GetInt64("user_id")
	if req.AllPending {
		res, execErr = h.store.ExecWrite(c.Request.Context(), `
			UPDATE infra_api_error_log
			SET process_status = ?, process_user_id = ?, process_time = datetime('now', '+8 hours')
			WHERE deleted = 0 AND process_status = 0`, req.ProcessStatus, uid)
	} else {
		seen := make(map[int64]struct{}, len(req.IDs))
		validIDs := make([]int64, 0, len(req.IDs))
		for _, id := range req.IDs {
			if id <= 0 {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			validIDs = append(validIDs, id)
			if len(validIDs) >= 500 {
				break
			}
		}
		if len(validIDs) == 0 {
			c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请选择需要处理的异常日志", "data": 0})
			return
		}
		placeholders := strings.Repeat("?,", len(validIDs))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]interface{}, 0, 2+len(validIDs))
		args = append(args, req.ProcessStatus, uid)
		for _, id := range validIDs {
			args = append(args, id)
		}
		res, execErr = h.store.ExecWrite(c.Request.Context(), `
			UPDATE infra_api_error_log
			SET process_status = ?, process_user_id = ?, process_time = datetime('now', '+8 hours')
			WHERE deleted = 0 AND id IN (`+placeholders+`)`, args...)
	}
	if execErr != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": execErr.Error(), "data": 0})
		return
	}
	affected, _ := res.RowsAffected()
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": affected})
}

func (h *InfraHandler) ExportAPIErrorLog(c *gin.Context) {
	where, args := buildAPIErrorLogWhere(c)
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, application_name, user_id, request_method, request_url, user_ip,
		       exception_time, exception_name, exception_message, result_code, process_status
		FROM infra_api_error_log `+where+` ORDER BY id DESC LIMIT 5000`, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error()})
		return
	}
	defer rows.Close()

	f := excelize.NewFile()
	defer f.Close()
	sheet := f.GetSheetName(0)
	headers := []string{"日志编号", "应用名", "用户编号", "请求方法", "请求地址", "用户IP", "异常时间", "异常名", "异常信息", "状态码", "处理状态"}
	for i, hd := range headers {
		cell, _ := excelize.CoordinatesToCellName(i+1, 1)
		_ = f.SetCellValue(sheet, cell, hd)
	}
	statusText := map[int]string{0: "未处理", 1: "已处理", 2: "已忽略"}
	rowIdx := 2
	for rows.Next() {
		var id, uid int64
		var rc, ps int
		var appName, method, reqURL, ip, excName, excMsg string
		var excTime db.LocalTime
		if scanErr := rows.Scan(&id, &appName, &uid, &method, &reqURL, &ip, &excTime, &excName, &excMsg, &rc, &ps); scanErr == nil {
			vals := []interface{}{id, appName, uid, method, reqURL, ip, excTime.Time.Format("2006-01-02 15:04:05"), excName, excMsg, rc, statusText[ps]}
			for colIdx, v := range vals {
				cell, _ := excelize.CoordinatesToCellName(colIdx+1, rowIdx)
				_ = f.SetCellValue(sheet, cell, v)
			}
			rowIdx++
		}
	}

	c.Header("Content-Disposition", "attachment; filename*=UTF-8''"+url.QueryEscape("异常日志.xlsx"))
	c.Header("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	_ = f.Write(c.Writer)
}

// --- 4. 系统运行状态实时监控 (/admin-api/infra/monitor/status) ---

func (h *InfraHandler) GetSystemMonitorStatus(c *gin.Context) {
	ctx := c.Request.Context()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	cacheKeys := 0
	if h.cache != nil {
		cacheKeys = h.cache.Size()
	}

	var (
		dbName                           string
		dbSizeBytes, walSizeBytes        int64
		journalMode                      string
		synchronous, walAutocheckpoint   int
		readOpen, readInUse, readIdle    int
		writeOpen                        int
		totalJobs, activeJobs            int64
		fileCount, pendingErrorLogs      int64
	)

	if h.store != nil {
		if h.store.DBPath != "" {
			dbName = filepath.Base(h.store.DBPath)
			if st, err := os.Stat(h.store.DBPath); err == nil {
				dbSizeBytes = st.Size()
			}
			if wst, err := os.Stat(h.store.DBPath + "-wal"); err == nil {
				walSizeBytes = wst.Size()
			}
		}
		if pragmas, err := h.store.Pragmas(ctx); err == nil {
			journalMode = pragmas.JournalMode
			synchronous = pragmas.Synchronous
			walAutocheckpoint = pragmas.WalAutocheckpoint
		}
		stats := h.store.Stats()
		readOpen = stats.Read.OpenConnections
		readInUse = stats.Read.InUse
		readIdle = stats.Read.Idle
		writeOpen = stats.Write.OpenConnections

		_ = h.store.ReadDB.QueryRowContext(ctx, `SELECT COUNT(1), COALESCE(SUM(CASE WHEN status=1 THEN 1 ELSE 0 END), 0) FROM infra_job WHERE deleted=0`).Scan(&totalJobs, &activeJobs)
		_ = h.store.ReadDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM infra_file WHERE deleted=0`).Scan(&fileCount)
		_ = h.store.ReadDB.QueryRowContext(ctx, `SELECT COUNT(1) FROM infra_api_error_log WHERE deleted=0 AND process_status=0`).Scan(&pendingErrorLogs)
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"runtime": gin.H{
				"goVersion":     runtime.Version(),
				"osArch":        runtime.GOOS + "/" + runtime.GOARCH,
				"numCPU":        runtime.NumCPU(),
				"goroutines":    runtime.NumGoroutine(),
				"uptimeSeconds": int64(time.Since(infraStartTime).Seconds()),
				"allocMB":       float64(ms.Alloc) / 1024 / 1024,
				"sysMB":         float64(ms.Sys) / 1024 / 1024,
				"heapInuseMB":   float64(ms.HeapInuse) / 1024 / 1024,
				"numGC":         ms.NumGC,
			},
			"sqlite": gin.H{
				"dbName":            dbName,
				"dbSizeBytes":       dbSizeBytes,
				"walSizeBytes":      walSizeBytes,
				"journalMode":       journalMode,
				"synchronous":       synchronous,
				"walAutocheckpoint": walAutocheckpoint,
				"readOpenConns":     readOpen,
				"readInUseConns":    readInUse,
				"readIdleConns":     readIdle,
				"writeOpenConns":    writeOpen,
			},
			"hotCache": gin.H{
				"keyCount": cacheKeys,
			},
			"stats": gin.H{
				"activeJobs":       activeJobs,
				"totalJobs":        totalJobs,
				"fileCount":        fileCount,
				"pendingErrorLogs": pendingErrorLogs,
			},
			"serverTime": time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05"),
		},
	})
}
