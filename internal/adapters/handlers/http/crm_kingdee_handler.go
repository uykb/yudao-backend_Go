package http

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/feishu"
	"yw-attendance-engine/internal/adapters/hikvision"
	"yw-attendance-engine/internal/adapters/kingdee"
)

type kingdeeConfigRecord struct {
	ID        int64
	URL       string
	DBID      string
	UserName  string
	AppID     string
	AppSecret string
	Enabled   string
	Remark    string
}

func maskMidSecret(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) > 6 {
		return trimmed[:3] + strings.Repeat("*", len(trimmed)-6) + trimmed[len(trimmed)-3:]
	}
	return "******"
}

func maskMobileNumber(mobile string) string {
	m := strings.TrimSpace(mobile)
	if len(m) < 7 {
		return m
	}
	return m[:3] + strings.Repeat("*", len(m)-7) + m[len(m)-4:]
}

func (h *CRMHandler) loadKingdeeConfig(ctx context.Context, tenantID int64) (*kingdeeConfigRecord, error) {
	var cfg kingdeeConfigRecord
	err := h.db.QueryRowContext(ctx, `
		SELECT id, COALESCE(url,''), COALESCE(db_id,''), COALESCE(user_name,''),
		       COALESCE(app_id,''), COALESCE(app_secret,''), COALESCE(enabled,'1'), COALESCE(remark,'')
		FROM crm_kingdee_config
		WHERE tenant_id = $1 AND deleted = false
		ORDER BY id ASC LIMIT 1`, tenantID).Scan(
		&cfg.ID, &cfg.URL, &cfg.DBID, &cfg.UserName, &cfg.AppID, &cfg.AppSecret, &cfg.Enabled, &cfg.Remark,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cfg.AppSecret = hikvision.DecryptSecretHex(cfg.AppSecret)
	return &cfg, nil
}

func (h *CRMHandler) loadFeishuCredentials(ctx context.Context, tenantID int64) (string, string, error) {
	var dataStr string
	err := h.db.QueryRowContext(ctx, `
		SELECT config_data::text FROM crm_config
		WHERE tenant_id = $1 AND config_type = 'feishu' LIMIT 1`, tenantID).Scan(&dataStr)
	if err == nil && dataStr != "" {
		var m struct {
			AppID     string `json:"appId"`
			AppSecret string `json:"appSecret"`
		}
		if json.Unmarshal([]byte(dataStr), &m) == nil && m.AppID != "" && m.AppSecret != "" {
			return m.AppID, hikvision.DecryptSecretHex(m.AppSecret), nil
		}
	}
	appID := strings.TrimSpace(os.Getenv("FEISHU_APP_ID"))
	appSecret := hikvision.DecryptSecretHex(strings.TrimSpace(os.Getenv("FEISHU_APP_SECRET")))
	if appID != "" && appSecret != "" {
		return appID, appSecret, nil
	}
	return "", "", fmt.Errorf("未配置飞书开放平台 AppId/AppSecret，请先在系统配置中初始化飞书凭证")
}

func (h *CRMHandler) newKingdeeClient(ctx context.Context, tenantID int64, url, dbID, userName, appID, appSecret string) (*kingdee.Client, error) {
	saved, err := h.loadKingdeeConfig(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if saved != nil {
		if strings.TrimSpace(url) == "" {
			url = saved.URL
		}
		if strings.TrimSpace(dbID) == "" {
			dbID = saved.DBID
		}
		if strings.TrimSpace(userName) == "" {
			userName = saved.UserName
		}
		if strings.TrimSpace(appID) == "" {
			appID = saved.AppID
		}
		if strings.TrimSpace(appSecret) == "" || strings.Contains(appSecret, "*") {
			appSecret = saved.AppSecret
		}
	}
	if strings.TrimSpace(url) == "" || strings.TrimSpace(dbID) == "" || strings.TrimSpace(appID) == "" || strings.TrimSpace(appSecret) == "" {
		return nil, fmt.Errorf("请完善金蝶服务器地址、账套ID、appId 及 appSecret")
	}
	return kingdee.NewClient(url, dbID, userName, appID, appSecret), nil
}

// GetKingdeeConfig GET /admin-api/crm/kingdee/config/get
func (h *CRMHandler) GetKingdeeConfig(c *gin.Context) {
	tenantID := h.getTenantID(c)
	cfg, err := h.loadKingdeeConfig(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "读取金蝶配置失败: " + err.Error(), "data": nil})
		return
	}
	if cfg == nil {
		c.JSON(http.StatusOK, gin.H{
			"code": 0,
			"data": gin.H{
				"id":       1,
				"url":      "http://183.6.98.164:9080",
				"dbId":     "",
				"userName": "Administrator",
				"appId":    "",
				"enabled":  "1",
				"remark":   "金蝶云星空公网连接配置",
			},
			"msg": "success",
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"id":        cfg.ID,
			"url":       cfg.URL,
			"dbId":      cfg.DBID,
			"userName":  cfg.UserName,
			"appId":     cfg.AppID,
			"appSecret": maskMidSecret(cfg.AppSecret),
			"enabled":   cfg.Enabled,
			"remark":    cfg.Remark,
		},
		"msg": "success",
	})
}

// UpdateKingdeeConfig PUT /admin-api/crm/kingdee/config/update
func (h *CRMHandler) UpdateKingdeeConfig(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		ID        int64  `json:"id"`
		URL       string `json:"url"`
		DBID      string `json:"dbId"`
		UserName  string `json:"userName"`
		AppID     string `json:"appId"`
		AppSecret string `json:"appSecret"`
		Enabled   string `json:"enabled"`
		Remark    string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请求数据格式有误", "data": nil})
		return
	}
	if req.Enabled == "" {
		req.Enabled = "1"
	}

	existing, _ := h.loadKingdeeConfig(c.Request.Context(), tenantID)
	encSecret := ""
	if existing != nil {
		if enc, err := hikvision.EncryptSecretHex(existing.AppSecret); err == nil {
			encSecret = enc
		}
	}
	if strings.TrimSpace(req.AppSecret) != "" && !strings.Contains(req.AppSecret, "*") {
		var err error
		encSecret, err = hikvision.EncryptSecretHex(strings.TrimSpace(req.AppSecret))
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "加密密钥失败", "data": false})
			return
		}
	}

	if existing == nil {
		_, err := h.db.ExecContext(c.Request.Context(), `
			INSERT INTO crm_kingdee_config (tenant_id, url, db_id, user_name, app_id, app_secret, enabled, remark, deleted)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,false)`,
			tenantID, strings.TrimSpace(req.URL), strings.TrimSpace(req.DBID), strings.TrimSpace(req.UserName),
			strings.TrimSpace(req.AppID), encSecret, req.Enabled, req.Remark)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "保存金蝶配置失败: " + err.Error(), "data": false})
			return
		}
	} else {
		_, err := h.db.ExecContext(c.Request.Context(), `
			UPDATE crm_kingdee_config
			SET url=$1, db_id=$2, user_name=$3, app_id=$4, app_secret=$5, enabled=$6, remark=$7, update_time=NOW()
			WHERE id=$8 AND tenant_id=$9`,
			strings.TrimSpace(req.URL), strings.TrimSpace(req.DBID), strings.TrimSpace(req.UserName),
			strings.TrimSpace(req.AppID), encSecret, req.Enabled, req.Remark, existing.ID, tenantID)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "更新金蝶配置失败: " + err.Error(), "data": false})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "success"})
}

// TestKingdeeConnection POST /admin-api/crm/kingdee/config/test-connection
func (h *CRMHandler) TestKingdeeConnection(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		URL       string `json:"url"`
		DBID      string `json:"dbId"`
		UserName  string `json:"userName"`
		AppID     string `json:"appId"`
		AppSecret string `json:"appSecret"`
	}
	_ = c.ShouldBindJSON(&req)

	client, err := h.newKingdeeClient(c.Request.Context(), tenantID, req.URL, req.DBID, req.UserName, req.AppID, req.AppSecret)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{
			"code": 0,
			"data": gin.H{"success": false, "latencyMs": 0, "message": err.Error()},
			"msg":  "success",
		})
		return
	}

	latencyMs, ok, msg := client.TestConnection(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"success":   ok,
			"status":    200,
			"latencyMs": latencyMs,
			"message":   msg,
		},
		"msg": "success",
	})
}

// TestFeishuConnection POST/GET /admin-api/crm/kingdee/config/test-feishu
func (h *CRMHandler) TestFeishuConnection(c *gin.Context) {
	tenantID := h.getTenantID(c)
	appID, appSecret, err := h.loadFeishuCredentials(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{
			"code": 0,
			"data": gin.H{"success": false, "latencyMs": 0, "message": err.Error()},
			"msg":  "success",
		})
		return
	}
	client := feishu.NewClient(appID, appSecret)
	latencyMs, ok, msg := client.TestConnection(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"success":   ok,
			"latencyMs": latencyMs,
			"message":   msg,
		},
		"msg": "success",
	})
}

// GetFeishuApprovalSchema GET /admin-api/crm/kingdee/config/feishu-approval-schema
func (h *CRMHandler) GetFeishuApprovalSchema(c *gin.Context) {
	tenantID := h.getTenantID(c)
	approvalCode := strings.TrimSpace(c.Query("approvalCode"))
	if approvalCode == "" {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": []gin.H{}, "msg": "success"})
		return
	}
	appID, appSecret, err := h.loadFeishuCredentials(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": []gin.H{}, "msg": err.Error()})
		return
	}
	widgets, err := feishu.NewClient(appID, appSecret).GetApprovalSchema(c.Request.Context(), approvalCode)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": []gin.H{}, "msg": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": widgets, "msg": "success"})
}

// PageUserMap GET /admin-api/crm/kingdee/user-map/page
func (h *CRMHandler) PageUserMap(c *gin.Context) {
	tenantID := h.getTenantID(c)
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	offset := (pageNo - 1) * pageSize

	kdUserId := strings.TrimSpace(c.Query("kdUserId"))
	kdUserName := strings.TrimSpace(c.Query("kdUserName"))
	feishuName := strings.TrimSpace(c.Query("feishuName"))

	where := "WHERE tenant_id = $1 AND deleted = false"
	args := []interface{}{tenantID}
	argIdx := 2

	if kdUserId != "" {
		where += fmt.Sprintf(" AND kd_user_id LIKE $%d", argIdx)
		args = append(args, "%"+kdUserId+"%")
		argIdx++
	}
	if kdUserName != "" {
		where += fmt.Sprintf(" AND kd_user_name LIKE $%d", argIdx)
		args = append(args, "%"+kdUserName+"%")
		argIdx++
	}
	if feishuName != "" {
		where += fmt.Sprintf(" AND feishu_name LIKE $%d", argIdx)
		args = append(args, "%"+feishuName+"%")
		argIdx++
	}

	var total int64
	_ = h.db.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM crm_kingdee_user_map "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT id, COALESCE(kd_user_id,''), COALESCE(kd_user_name,''), COALESCE(kd_dept_code,''),
		       COALESCE(kd_dept_name,''), COALESCE(feishu_open_id,''), COALESCE(feishu_name,''),
		       COALESCE(approver_open_id,''), COALESCE(remark,''),
		       TO_CHAR(update_time, 'YYYY-MM-DD HH24:MI:SS')
		FROM crm_kingdee_user_map
		%s
		ORDER BY id DESC
		LIMIT $%d OFFSET $%d`, where, argIdx, argIdx+1)
	args = append(args, pageSize, offset)

	rows, err := h.db.QueryContext(c.Request.Context(), query, args...)

	type RespItem struct {
		ID             int64  `json:"id"`
		KdUserId       string `json:"kdUserId"`
		KdUserName     string `json:"kdUserName"`
		KdDeptCode     string `json:"kdDeptCode"`
		KdDeptName     string `json:"kdDeptName"`
		FeishuOpenId   string `json:"feishuOpenId"`
		FeishuName     string `json:"feishuName"`
		ApproverOpenId string `json:"approverOpenId"`
		Remark         string `json:"remark"`
		UpdateTime     string `json:"updateTime"`
	}

	list := make([]RespItem, 0)
	if err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var item RespItem
			if err := rows.Scan(
				&item.ID, &item.KdUserId, &item.KdUserName, &item.KdDeptCode, &item.KdDeptName,
				&item.FeishuOpenId, &item.FeishuName, &item.ApproverOpenId, &item.Remark, &item.UpdateTime,
			); err == nil {
				list = append(list, item)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"list":  list,
			"total": total,
		},
		"msg": "success",
	})
}

func (h *CRMHandler) CreateUserMap(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		KdUserId       string `json:"kdUserId"`
		KdUserName     string `json:"kdUserName"`
		KdDeptCode     string `json:"kdDeptCode"`
		KdDeptName     string `json:"kdDeptName"`
		FeishuOpenId   string `json:"feishuOpenId"`
		FeishuName     string `json:"feishuName"`
		ApproverOpenId string `json:"approverOpenId"`
		Remark         string `json:"remark"`
	}
	_ = c.ShouldBindJSON(&req)

	if strings.TrimSpace(req.KdUserName) == "" {
		if strings.TrimSpace(req.FeishuName) != "" {
			req.KdUserName = req.FeishuName
		} else {
			req.KdUserName = req.KdUserId
		}
	}

	var id int64
	err := h.db.QueryRowContext(c.Request.Context(), `
		INSERT INTO crm_kingdee_user_map (
			tenant_id, kd_user_id, kd_user_name, kd_dept_code, kd_dept_name,
			feishu_open_id, feishu_name, approver_open_id, remark, deleted
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, false)
		RETURNING id;
	`, tenantID, req.KdUserId, req.KdUserName, req.KdDeptCode, req.KdDeptName, req.FeishuOpenId, req.FeishuName, req.ApproverOpenId, req.Remark).Scan(&id)

	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "新增金蝶用户映射失败: " + err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": id, "msg": "success"})
}

func (h *CRMHandler) UpdateUserMap(c *gin.Context) {
	tenantID := h.getTenantID(c)
	var req struct {
		ID             int64  `json:"id"`
		KdUserId       string `json:"kdUserId"`
		KdUserName     string `json:"kdUserName"`
		KdDeptCode     string `json:"kdDeptCode"`
		KdDeptName     string `json:"kdDeptName"`
		FeishuOpenId   string `json:"feishuOpenId"`
		FeishuName     string `json:"feishuName"`
		ApproverOpenId string `json:"approverOpenId"`
		Remark         string `json:"remark"`
	}
	_ = c.ShouldBindJSON(&req)

	_, err := h.db.ExecContext(c.Request.Context(), `
		UPDATE crm_kingdee_user_map
		SET kd_user_id = $2, kd_user_name = $3, kd_dept_code = $4, kd_dept_name = $5,
		    feishu_open_id = $6, feishu_name = $7, approver_open_id = $8, remark = $9,
		    update_time = CURRENT_TIMESTAMP
		WHERE id = $1 AND tenant_id = $10;
	`, req.ID, req.KdUserId, req.KdUserName, req.KdDeptCode, req.KdDeptName, req.FeishuOpenId, req.FeishuName, req.ApproverOpenId, req.Remark, tenantID)

	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "更新金蝶用户映射失败: " + err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "success"})
}

func (h *CRMHandler) DeleteUserMap(c *gin.Context) {
	tenantID := h.getTenantID(c)
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)

	_, err := h.db.ExecContext(c.Request.Context(), `
		UPDATE crm_kingdee_user_map
		SET deleted = true, update_time = CURRENT_TIMESTAMP
		WHERE id = $1 AND tenant_id = $2;
	`, id, tenantID)

	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "删除映射失败: " + err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "success"})
}

// GetFeishuUserList GET /admin-api/crm/kingdee/user-map/feishu-users
func (h *CRMHandler) GetFeishuUserList(c *gin.Context) {
	tenantID := h.getTenantID(c)

	type RespItem struct {
		UserId       string `json:"userId"`
		Name         string `json:"name"`
		Mobile       string `json:"mobile"`
		Title        string `json:"title"`
		DeptName     string `json:"deptName"`
		LeaderUserId string `json:"leaderUserId"`
	}

	rows, err := h.db.QueryContext(c.Request.Context(), `
		SELECT u.user_id, u.name, COALESCE(u.mobile,''), COALESCE(u.title,''),
		       COALESCE(u.leader_user_id,''),
		       COALESCE((
		           SELECT d.name FROM feishu_dept d
		           WHERE d.dept_id = ANY(string_to_array(COALESCE(u.department_ids,''), ','))
		           LIMIT 1
		       ), '') AS dept_name
		FROM feishu_user u
		WHERE u.status = 1 AND u.tenant_id = $1
		ORDER BY u.name ASC`, tenantID)

	list := make([]RespItem, 0)
	if err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var it RespItem
			if err := rows.Scan(&it.UserId, &it.Name, &it.Mobile, &it.Title, &it.LeaderUserId, &it.DeptName); err == nil {
				it.Mobile = maskMobileNumber(it.Mobile)
				list = append(list, it)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{"code": 0, "data": list, "msg": "success"})
}

// GetKingdeeUserList GET /admin-api/crm/kingdee/user-map/kingdee-users
func (h *CRMHandler) GetKingdeeUserList(c *gin.Context) {
	tenantID := h.getTenantID(c)
	client, err := h.newKingdeeClient(c.Request.Context(), tenantID, "", "", "", "", "")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": []gin.H{}})
		return
	}
	list, err := client.QueryEmployees(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "查询金蝶员工列表失败: " + err.Error(), "data": []gin.H{}})
		return
	}
	if list == nil {
		list = []kingdee.KingdeeEmployee{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": list, "msg": "success"})
}

// SyncFeishuOrg POST /admin-api/crm/kingdee/user-map/sync-feishu
func (h *CRMHandler) SyncFeishuOrg(c *gin.Context) {
	tenantID := h.getTenantID(c)
	appID, appSecret, err := h.loadFeishuCredentials(c.Request.Context(), tenantID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	client := feishu.NewClient(appID, appSecret)
	depts, users, err := client.FetchOrgSnapshot(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "同步飞书通讯录失败: " + err.Error(), "data": nil})
		return
	}

	ctx := c.Request.Context()
	for _, d := range depts {
		_, _ = h.db.ExecContext(ctx, `
			INSERT INTO feishu_dept (dept_id, name, parent_id, leader_user_id, status, sync_time, tenant_id)
			VALUES ($1,$2,$3,$4,1,NOW(),$5)
			ON CONFLICT (dept_id) DO UPDATE SET
			name=EXCLUDED.name, parent_id=EXCLUDED.parent_id, leader_user_id=EXCLUDED.leader_user_id, status=1, sync_time=NOW()`,
			d.DeptID, d.Name, d.ParentID, d.LeaderUserID, tenantID)
	}
	for _, u := range users {
		_, _ = h.db.ExecContext(ctx, `
			INSERT INTO feishu_user (user_id, union_id, name, en_name, mobile, email, department_ids, leader_user_id, title, employee_no, status, sync_time, tenant_id, avatar)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,1,NOW(),$11,$12)
			ON CONFLICT (user_id) DO UPDATE SET
			union_id=EXCLUDED.union_id, name=EXCLUDED.name, en_name=EXCLUDED.en_name, mobile=EXCLUDED.mobile,
			email=EXCLUDED.email, department_ids=EXCLUDED.department_ids, leader_user_id=EXCLUDED.leader_user_id,
			title=EXCLUDED.title, employee_no=EXCLUDED.employee_no, status=1, sync_time=NOW(), avatar=EXCLUDED.avatar`,
			u.UserID, u.UnionID, u.Name, u.EnName, u.Mobile, u.Email, u.DepartmentIDs, u.LeaderUserID, u.Title, u.EmployeeNo, tenantID, u.Avatar)
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"success": true,
			"users":   len(users),
			"depts":   len(depts),
			"message": fmt.Sprintf("飞书组织架构与人员已成功同步（%d 名员工，%d 个部门）", len(users), len(depts)),
		},
		"msg": "success",
	})
}

func (h *CRMHandler) getTenantID(c *gin.Context) int64 {
	tid := c.GetInt64("tenant_id")
	if tid <= 0 {
		tid = 1
	}
	return tid
}
