package http

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
)

// BPMHandler 工作流程与审批中心处理器 (基于 SQLite bpm_task/bpm_process_instance 持久化)
type BPMHandler struct {
	store *db.Store
}

func NewBPMHandler(store *db.Store) *BPMHandler {
	return &BPMHandler{store: store}
}

func (h *BPMHandler) RegisterRoutes(r *gin.Engine) {
	bpm := r.Group("/admin-api/bpm")
	{
		emptyPage := func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": gin.H{
					"list":  []gin.H{},
					"total": 0,
				},
				"msg": "success",
			})
		}
		emptyList := func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": []gin.H{},
				"msg":  "success",
			})
		}
		emptyObj := func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": nil,
				"msg":  "success",
			})
		}
		successAction := func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": true,
				"msg":  "success",
			})
		}

		// 1. 审批中心与待办/已办任务 (实时落库持久化)
		bpm.GET("/task/todo-page", h.GetTaskTodoPage)
		bpm.GET("/task/done-page", h.GetTaskDonePage)
		bpm.GET("/task/manager-page", h.GetTaskManagerPage)
		bpm.GET("/task/get", h.GetTaskDetail)
		bpm.GET("/task/list-by-process-instance-id", h.GetTaskListByProcessInstanceId)
		bpm.PUT("/task/approve", h.ApproveTask)
		bpm.PUT("/task/reject", h.RejectTask)
		bpm.PUT("/task/withdraw", h.WithdrawTask)

		// 2. 我的流程与流程实例管理 (实时落库持久化)
		bpm.GET("/process-instance/my-page", h.GetMyProcessInstancePage)
		bpm.GET("/process-instance/manager-page", h.GetMyProcessInstancePage)
		bpm.GET("/process-instance/copy/page", emptyPage)
		bpm.GET("/process-instance/get", h.GetProcessInstanceDetail)
		bpm.GET("/process-instance/get-approval-detail", h.GetApprovalDetail)
		bpm.GET("/process-instance/get-bpmn-model-view", h.GetBpmnModelView)
		bpm.GET("/process-instance/get-print-data", h.GetProcessInstancePrintData)
		bpm.GET("/process-instance/get-next-approval-nodes", emptyList)
		bpm.GET("/process-instance/get-form-fields-permission", emptyObj)
		bpm.POST("/process-instance/create", h.CreateProcessInstance)
		bpm.DELETE("/process-instance/cancel", successAction)
		bpm.DELETE("/process-instance/cancel-by-admin", successAction)

		// 3. 流程模型与定义
		bpm.GET("/model/list", emptyList)
		bpm.GET("/model/page", emptyPage)
		bpm.GET("/model/get", emptyObj)
		bpm.POST("/model/create", successAction)
		bpm.PUT("/model/update", successAction)
		bpm.DELETE("/model/delete", successAction)

		bpm.GET("/process-definition/page", emptyPage)
		bpm.GET("/process-definition/list", emptyList)
		bpm.GET("/process-definition/simple-list", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": []gin.H{
					{"id": "crm-contract-approval", "name": "CRM合同评审与流转工作流", "category": "crm"},
					{"id": "mold-verification-approval", "name": "3D注塑模具试模验模审批", "category": "production"},
				},
				"msg": "success",
			})
		})
		bpm.GET("/process-definition/get", emptyObj)

		// 4. 表单与分类
		bpm.GET("/form/page", emptyPage)
		bpm.GET("/form/list", emptyList)
		bpm.GET("/form/simple-list", emptyList)
		bpm.GET("/form/get", emptyObj)

		bpm.GET("/category/page", emptyPage)
		bpm.GET("/category/list", emptyList)
		bpm.GET("/category/simple-list", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"code": 0,
				"data": []gin.H{
					{"id": 1, "code": "crm", "name": "销售合同与商机"},
					{"id": 2, "code": "production", "name": "生产制造与模具"},
				},
				"msg": "success",
			})
		})
		bpm.GET("/category/get", emptyObj)

		// 5. 用户组、表达式、监听器
		bpm.GET("/user-group/page", emptyPage)
		bpm.GET("/user-group/simple-list", emptyList)
		bpm.GET("/process-expression/page", emptyPage)
		bpm.GET("/process-listener/page", emptyPage)

		// 6. 请假业务与评论
		bpm.GET("/oa/leave/page", emptyPage)
		bpm.GET("/oa/leave/get", emptyObj)
		bpm.POST("/oa/leave/create", successAction)
		bpm.GET("/comment/list-by-process-instance-id", emptyList)
		bpm.POST("/comment/create", successAction)
	}
}

func (h *BPMHandler) GetTaskTodoPage(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, process_instance_id, process_instance_name, name,
		       assignee_user_id, COALESCE(assignee_user_name, ''), status, COALESCE(reason, ''),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', create_time), '')
		FROM bpm_task
		WHERE tenant_id = ? AND status = 0
		ORDER BY id DESC;
	`, tenantID)

	type RespItem struct {
		ID                  int64  `json:"id"`
		ProcessInstanceId   int64  `json:"processInstanceId"`
		ProcessInstanceName string `json:"processInstanceName"`
		Name                string `json:"name"`
		AssigneeUserId      int64  `json:"assigneeUserId"`
		AssigneeUserName    string `json:"assigneeUserName"`
		Status              int    `json:"status"`
		Reason              string `json:"reason"`
		CreateTime          string `json:"createTime"`
	}

	list := make([]RespItem, 0)
	if err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var item RespItem
			if err := rows.Scan(
				&item.ID, &item.ProcessInstanceId, &item.ProcessInstanceName, &item.Name,
				&item.AssigneeUserId, &item.AssigneeUserName, &item.Status, &item.Reason, &item.CreateTime,
			); err == nil {
				list = append(list, item)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"list":  list,
			"total": len(list),
		},
		"msg": "success",
	})
}

func (h *BPMHandler) GetTaskDonePage(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, process_instance_id, process_instance_name, name,
		       assignee_user_id, COALESCE(assignee_user_name, ''), status, COALESCE(reason, ''),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', create_time), ''),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', COALESCE(end_time, create_time)), '')
		FROM bpm_task
		WHERE tenant_id = ? AND status IN (2, 3, 4)
		ORDER BY id DESC;
	`, tenantID)

	type RespItem struct {
		ID                  int64  `json:"id"`
		ProcessInstanceId   int64  `json:"processInstanceId"`
		ProcessInstanceName string `json:"processInstanceName"`
		Name                string `json:"name"`
		AssigneeUserId      int64  `json:"assigneeUserId"`
		AssigneeUserName    string `json:"assigneeUserName"`
		Status              int    `json:"status"`
		Reason              string `json:"reason"`
		CreateTime          string `json:"createTime"`
		EndTime             string `json:"endTime"`
	}

	list := make([]RespItem, 0)
	if err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var item RespItem
			if err := rows.Scan(
				&item.ID, &item.ProcessInstanceId, &item.ProcessInstanceName, &item.Name,
				&item.AssigneeUserId, &item.AssigneeUserName, &item.Status, &item.Reason, &item.CreateTime, &item.EndTime,
			); err == nil {
				list = append(list, item)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"list":  list,
			"total": len(list),
		},
		"msg": "success",
	})
}

func (h *BPMHandler) GetTaskManagerPage(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, process_instance_id, process_instance_name, name,
		       assignee_user_id, COALESCE(assignee_user_name, ''), status, COALESCE(reason, ''),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', create_time), '')
		FROM bpm_task
		WHERE tenant_id = ?
		ORDER BY id DESC;
	`, tenantID)

	type RespItem struct {
		ID                  int64  `json:"id"`
		ProcessInstanceId   int64  `json:"processInstanceId"`
		ProcessInstanceName string `json:"processInstanceName"`
		Name                string `json:"name"`
		AssigneeUserId      int64  `json:"assigneeUserId"`
		AssigneeUserName    string `json:"assigneeUserName"`
		Status              int    `json:"status"`
		Reason              string `json:"reason"`
		CreateTime          string `json:"createTime"`
	}

	list := make([]RespItem, 0)
	if err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var item RespItem
			if err := rows.Scan(
				&item.ID, &item.ProcessInstanceId, &item.ProcessInstanceName, &item.Name,
				&item.AssigneeUserId, &item.AssigneeUserName, &item.Status, &item.Reason, &item.CreateTime,
			); err == nil {
				list = append(list, item)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"list":  list,
			"total": len(list),
		},
		"msg": "success",
	})
}

func (h *BPMHandler) GetTaskDetail(c *gin.Context) {
	idStr := c.Query("id")
	id, _ := strconv.ParseInt(idStr, 10, 64)

	var (
		procID   int64
		procName string
		taskName string
		status   int
	)
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT process_instance_id, process_instance_name, name, status
		FROM bpm_task WHERE id = ?;
	`, id).Scan(&procID, &procName, &taskName, &status)

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"id":                  id,
			"processInstanceId":   procID,
			"processInstanceName": procName,
			"name":                taskName,
			"status":              status,
		},
		"msg": "success",
	})
}

func (h *BPMHandler) GetMyProcessInstancePage(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT id, name, COALESCE(category, ''), status, result,
		       start_user_id, COALESCE(start_user_name, ''),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', start_time), ''),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', COALESCE(end_time, start_time)), ''),
		       COALESCE(business_key, '')
		FROM bpm_process_instance
		WHERE tenant_id = ?
		ORDER BY id DESC;
	`, tenantID)

	type RespItem struct {
		ID            int64  `json:"id"`
		Name          string `json:"name"`
		Category      string `json:"category"`
		Status        int    `json:"status"`
		Result        int    `json:"result"`
		StartUserId   int64  `json:"startUserId"`
		StartUserName string `json:"startUserName"`
		StartTime     string `json:"startTime"`
		EndTime       string `json:"endTime"`
		BusinessKey   string `json:"businessKey"`
	}

	list := make([]RespItem, 0)
	if err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var item RespItem
			if err := rows.Scan(
				&item.ID, &item.Name, &item.Category, &item.Status, &item.Result,
				&item.StartUserId, &item.StartUserName, &item.StartTime, &item.EndTime, &item.BusinessKey,
			); err == nil {
				list = append(list, item)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"list":  list,
			"total": len(list),
		},
		"msg": "success",
	})
}

func (h *BPMHandler) GetProcessInstanceDetail(c *gin.Context) {
	idStr := c.Query("id")
	id, _ := strconv.ParseInt(idStr, 10, 64)

	var (
		name        string
		status      int
		result      int
		startUser   string
		startTime   string
		businessKey string
	)
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT name, status, result, COALESCE(start_user_name, ''), COALESCE(strftime('%Y-%m-%d %H:%M:%S', start_time), ''), COALESCE(business_key, '')
		FROM bpm_process_instance WHERE id = ?;
	`, id).Scan(&name, &status, &result, &startUser, &startTime, &businessKey)

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"id":            id,
			"name":          name,
			"status":        status,
			"result":        result,
			"startUserName": startUser,
			"startTime":     startTime,
			"businessKey":   businessKey,
			"tasks":         []gin.H{},
		},
		"msg": "success",
	})
}

func (h *BPMHandler) CreateProcessInstance(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	var req struct {
		ProcessDefinitionId string                 `json:"processDefinitionId"`
		Variables           map[string]interface{} `json:"variables"`
	}
	_ = c.ShouldBindJSON(&req)

	procName := "耀威合同审批流程 - " + time.Now().Format("200601021504")
	if req.ProcessDefinitionId != "" {
		procName = req.ProcessDefinitionId + " - " + time.Now().Format("200601021504")
	}

	var procID int64
	err := h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(c.Request.Context(), `
			INSERT INTO bpm_process_instance (
				tenant_id, name, process_definition_id, category, status, result,
				start_user_id, start_user_name, business_key
			) VALUES (?, ?, ?, 'production', 1, 1, 1, '管理员(涂贞强)', ?);
		`, tenantID, procName, req.ProcessDefinitionId, "YW-BPM-"+strconv.FormatInt(db.NowShanghai().Unix(), 10))
		if err != nil {
			return err
		}
		procID, err = res.LastInsertId()
		if err != nil {
			return err
		}
		// 同步生成第一节点待审批任务
		_, err = tx.ExecContext(c.Request.Context(), `
			INSERT INTO bpm_task (
				tenant_id, process_instance_id, process_instance_name, name,
				assignee_user_id, assignee_user_name, status
			) VALUES (?, ?, ?, '部门负责人审批', 1, '管理员(涂贞强)', 0);
		`, tenantID, procID, procName)
		return err
	})

	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "创建流程实例失败: " + err.Error(), "data": nil})
		return
	}

	c.JSON(http.StatusOK, gin.H{"code": 0, "data": strconv.FormatInt(procID, 10), "msg": "success"})
}

func (h *BPMHandler) ApproveTask(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	var req struct {
		ID     int64  `json:"id"`
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&req)

	_ = h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		var procID int64
		_ = tx.QueryRowContext(c.Request.Context(), `
			UPDATE bpm_task
			SET status = 2, reason = ?, end_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ?
			RETURNING process_instance_id;
		`, req.Reason, req.ID, tenantID).Scan(&procID)

		if procID > 0 {
			_, _ = tx.ExecContext(c.Request.Context(), `
				UPDATE bpm_process_instance
				SET status = 2, result = 2, end_time = datetime('now', '+8 hours')
				WHERE id = ? AND tenant_id = ?;
			`, procID, tenantID)
		}
		return nil
	})

	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "审批已通过"})
}

func (h *BPMHandler) RejectTask(c *gin.Context) {
	tenantID := c.GetInt64("tenant_id")
	if tenantID <= 0 {
		tenantID = 1
	}

	var req struct {
		ID     int64  `json:"id"`
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&req)

	_ = h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		var procID int64
		_ = tx.QueryRowContext(c.Request.Context(), `
			UPDATE bpm_task
			SET status = 3, reason = ?, end_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ?
			RETURNING process_instance_id;
		`, req.Reason, req.ID, tenantID).Scan(&procID)

		if procID > 0 {
			_, _ = tx.ExecContext(c.Request.Context(), `
				UPDATE bpm_process_instance
				SET status = 3, result = 3, end_time = datetime('now', '+8 hours')
				WHERE id = ? AND tenant_id = ?;
			`, procID, tenantID)
		}
		return nil
	})

	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "审批已退回"})
}

func mapBPMTaskStatus(dbStatus int) int {
	if dbStatus == 0 {
		return 1 // 前端 TaskStatusEnum.RUNNING = 1
	}
	return dbStatus
}

type bpmTaskRecord struct {
	ID                  int64
	ProcessInstanceID   int64
	ProcessInstanceName string
	Name                string
	AssigneeUserID      int64
	AssigneeUserName    string
	Status              int
	Reason              string
	CreateTime          string
	EndTime             string
}

func (h *BPMHandler) queryBPMTasksByInstance(c *gin.Context, tenantID, procID int64) []bpmTaskRecord {
	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), `
		SELECT t.id, t.process_instance_id, COALESCE(t.process_instance_name,''), COALESCE(t.name,''),
		       t.assignee_user_id,
		       COALESCE(NULLIF(t.assignee_user_name,''), u.nickname, ''),
		       t.status, COALESCE(t.reason,''),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', t.create_time), ''),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', t.end_time), '')
		FROM bpm_task t
		LEFT JOIN system_users u ON u.id = t.assignee_user_id AND u.deleted = 0
		WHERE t.tenant_id = ? AND t.process_instance_id = ? AND t.deleted = 0
		ORDER BY t.id ASC`, tenantID, procID)
	out := make([]bpmTaskRecord, 0)
	if err != nil || rows == nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var rec bpmTaskRecord
		if rows.Scan(
			&rec.ID, &rec.ProcessInstanceID, &rec.ProcessInstanceName, &rec.Name,
			&rec.AssigneeUserID, &rec.AssigneeUserName, &rec.Status, &rec.Reason,
			&rec.CreateTime, &rec.EndTime,
		) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func calcDurationMs(startStr, endStr string) int64 {
	if startStr == "" || endStr == "" {
		return 0
	}
	st, err1 := time.Parse("2006-01-02 15:04:05", startStr)
	et, err2 := time.Parse("2006-01-02 15:04:05", endStr)
	if err1 != nil || err2 != nil || et.Before(st) {
		return 0
	}
	return et.Sub(st).Milliseconds()
}

// GetTaskListByProcessInstanceId GET /admin-api/bpm/task/list-by-process-instance-id?processInstanceId=...
func (h *BPMHandler) GetTaskListByProcessInstanceId(c *gin.Context) {
	tenantID := getTenantID(c)
	procID, _ := strconv.ParseInt(strings.TrimSpace(c.Query("processInstanceId")), 10, 64)
	tasks := h.queryBPMTasksByInstance(c, tenantID, procID)
	list := make([]gin.H, 0, len(tasks))
	for _, t := range tasks {
		userObj := gin.H{"id": t.AssigneeUserID, "nickname": t.AssigneeUserName}
		list = append(list, gin.H{
			"id":                  strconv.FormatInt(t.ID, 10),
			"processInstanceId":   strconv.FormatInt(t.ProcessInstanceID, 10),
			"processInstanceName": t.ProcessInstanceName,
			"name":                t.Name,
			"status":              mapBPMTaskStatus(t.Status),
			"reason":              t.Reason,
			"createTime":          t.CreateTime,
			"endTime":             t.EndTime,
			"durationInMillis":    calcDurationMs(t.CreateTime, t.EndTime),
			"assigneeUser":        userObj,
			"ownerUser":           userObj,
			"attachments":         []gin.H{},
		})
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": list, "msg": "success"})
}

// WithdrawTask PUT /admin-api/bpm/task/withdraw
func (h *BPMHandler) WithdrawTask(c *gin.Context) {
	tenantID := getTenantID(c)
	taskIDStr := strings.TrimSpace(c.Query("taskId"))
	if taskIDStr == "" {
		taskIDStr = strings.TrimSpace(c.Query("id"))
	}
	if taskIDStr == "" {
		var body struct {
			TaskID interface{} `json:"taskId"`
			ID     interface{} `json:"id"`
		}
		if c.ShouldBindJSON(&body) == nil {
			if body.TaskID != nil {
				switch v := body.TaskID.(type) {
				case string:
					taskIDStr = strings.TrimSpace(v)
				case float64:
					taskIDStr = strconv.FormatInt(int64(v), 10)
				}
			} else if body.ID != nil {
				switch v := body.ID.(type) {
				case string:
					taskIDStr = strings.TrimSpace(v)
				case float64:
					taskIDStr = strconv.FormatInt(int64(v), 10)
				}
			}
		}
	}
	taskID, _ := strconv.ParseInt(taskIDStr, 10, 64)
	if taskID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "taskId 不能为空", "data": false})
		return
	}

	_ = h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		var procID int64
		_ = tx.QueryRowContext(c.Request.Context(), `
			UPDATE bpm_task
			SET status = 4, reason = CASE WHEN COALESCE(reason,'') = '' THEN '申请人撤回' ELSE reason END,
			    end_time = datetime('now', '+8 hours'), update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ?
			RETURNING process_instance_id`, taskID, tenantID).Scan(&procID)
		if procID > 0 {
			_, _ = tx.ExecContext(c.Request.Context(), `
				UPDATE bpm_process_instance
				SET status = 4, result = 4, end_time = datetime('now', '+8 hours'),
				    update_time = datetime('now', '+8 hours')
				WHERE id = ? AND tenant_id = ?`, procID, tenantID)
		}
		return nil
	})
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "已撤回"})
}

func (h *BPMHandler) loadProcessInstanceMeta(c *gin.Context, tenantID, procID int64) (
	name, defID, category string, status, result int, startUserID int64, startUserName, startTime, endTime, businessKey string, found bool,
) {
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT p.name, COALESCE(p.process_definition_id,''), COALESCE(p.category,''),
		       p.status, p.result, p.start_user_id,
		       COALESCE(NULLIF(p.start_user_name,''), u.nickname, '管理员'),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', p.start_time), ''),
		       COALESCE(strftime('%Y-%m-%d %H:%M:%S', p.end_time), ''),
		       COALESCE(p.business_key, '')
		FROM bpm_process_instance p
		LEFT JOIN system_users u ON u.id = p.start_user_id AND u.deleted = 0
		WHERE p.id = ? AND p.tenant_id = ? AND p.deleted = 0`, procID, tenantID).
		Scan(&name, &defID, &category, &status, &result, &startUserID, &startUserName, &startTime, &endTime, &businessKey)
	return name, defID, category, status, result, startUserID, startUserName, startTime, endTime, businessKey, err == nil
}

// GetApprovalDetail GET /admin-api/bpm/process-instance/get-approval-detail?processInstanceId=...
func (h *BPMHandler) GetApprovalDetail(c *gin.Context) {
	tenantID := getTenantID(c)
	idStr := strings.TrimSpace(c.Query("processInstanceId"))
	if idStr == "" {
		idStr = strings.TrimSpace(c.Query("id"))
	}
	procID, _ := strconv.ParseInt(idStr, 10, 64)
	name, defID, category, status, result, startUserID, startUserName, startTime, endTime, businessKey, found := h.loadProcessInstanceMeta(c, tenantID, procID)
	if !found {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": nil, "msg": "未找到流程实例"})
		return
	}

	tasks := h.queryBPMTasksByInstance(c, tenantID, procID)
	startUser := gin.H{"id": startUserID, "nickname": startUserName, "avatar": ""}
	activityNodes := []gin.H{
		{
			"id":        "start",
			"name":      "发起人提交",
			"nodeType":  10, // START_USER_NODE
			"status":    2,  // APPROVE
			"startTime": startTime,
			"endTime":   startTime,
			"tasks": []gin.H{
				{
					"id":           "start-task",
					"name":         "发起申请",
					"status":       2,
					"assigneeUser": startUser,
				},
			},
		},
	}

	var todoTask interface{}
	for idx, t := range tasks {
		tStatus := mapBPMTaskStatus(t.Status)
		assignee := gin.H{"id": t.AssigneeUserID, "nickname": t.AssigneeUserName, "avatar": ""}
		taskObj := gin.H{
			"id":                  strconv.FormatInt(t.ID, 10),
			"processInstanceId":   strconv.FormatInt(t.ProcessInstanceID, 10),
			"processInstanceName": t.ProcessInstanceName,
			"name":                t.Name,
			"status":              tStatus,
			"reason":              t.Reason,
			"createTime":          t.CreateTime,
			"endTime":             t.EndTime,
			"assigneeUser":        assignee,
			"ownerUser":           assignee,
		}
		if tStatus == 1 && todoTask == nil {
			todoTask = taskObj
		}
		activityNodes = append(activityNodes, gin.H{
			"id":        "task_" + strconv.Itoa(idx+1),
			"name":      t.Name,
			"nodeType":  11, // USER_TASK_NODE
			"status":    tStatus,
			"startTime": t.CreateTime,
			"endTime":   t.EndTime,
			"tasks":     []gin.H{taskObj},
		})
	}

	endStatus := -1
	if status == 2 || status == 3 || status == 4 {
		endStatus = status
	}
	activityNodes = append(activityNodes, gin.H{
		"id":       "end",
		"name":     "结束",
		"nodeType": 1, // END_EVENT_NODE
		"status":   endStatus,
		"endTime":  endTime,
	})

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"status": status,
			"processInstance": gin.H{
				"id":                  strconv.FormatInt(procID, 10),
				"name":                name,
				"category":            category,
				"status":              status,
				"result":              result,
				"startTime":           startTime,
				"endTime":             endTime,
				"businessKey":         businessKey,
				"processDefinitionId": defID,
				"startUser":           startUser,
				"formVariables":       gin.H{},
			},
			"processDefinition": gin.H{
				"id":         defID,
				"name":       name,
				"formType":   10, // NORMAL
				"modelType":  20, // SIMPLE
				"formConf":   "{}",
				"formFields": []string{},
			},
			"activityNodes":        activityNodes,
			"formFieldsPermission": gin.H{},
			"todoTask":             todoTask,
		},
	})
}

// GetBpmnModelView GET /admin-api/bpm/process-instance/get-bpmn-model-view?id=...
func (h *BPMHandler) GetBpmnModelView(c *gin.Context) {
	tenantID := getTenantID(c)
	procID, _ := strconv.ParseInt(strings.TrimSpace(c.Query("id")), 10, 64)
	name, defID, _, status, _, startUserID, startUserName, startTime, endTime, businessKey, found := h.loadProcessInstanceMeta(c, tenantID, procID)
	if !found {
		c.JSON(http.StatusOK, gin.H{"code": 0, "data": nil, "msg": "success"})
		return
	}
	tasks := h.queryBPMTasksByInstance(c, tenantID, procID)

	var simpleChild interface{} = map[string]interface{}{
		"id":   "end",
		"type": 1,
		"name": "结束",
	}
	finishedIDs := []string{"start"}
	unfinishedIDs := []string{}
	taskViews := make([]gin.H, 0, len(tasks))
	for i := len(tasks) - 1; i >= 0; i-- {
		t := tasks[i]
		nodeID := "task_" + strconv.Itoa(i+1)
		simpleChild = map[string]interface{}{
			"id":        nodeID,
			"type":      11,
			"name":      t.Name,
			"childNode": simpleChild,
		}
	}
	for i, t := range tasks {
		nodeID := "task_" + strconv.Itoa(i+1)
		tStatus := mapBPMTaskStatus(t.Status)
		if tStatus == 1 {
			unfinishedIDs = append(unfinishedIDs, nodeID)
		} else {
			finishedIDs = append(finishedIDs, nodeID)
		}
		taskViews = append(taskViews, gin.H{
			"id":                strconv.FormatInt(t.ID, 10),
			"name":              t.Name,
			"status":            tStatus,
			"taskDefinitionKey": nodeID,
			"assigneeUser":      gin.H{"id": t.AssigneeUserID, "nickname": t.AssigneeUserName},
		})
	}
	if status == 2 {
		finishedIDs = append(finishedIDs, "end")
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"bpmnXml": "",
			"simpleModel": map[string]interface{}{
				"id":        "start",
				"type":      10,
				"name":      "发起人",
				"childNode": simpleChild,
			},
			"unfinishedTaskActivityIds": unfinishedIDs,
			"finishedTaskActivityIds":   finishedIDs,
			"tasks":                     taskViews,
			"processInstance": gin.H{
				"id":                  strconv.FormatInt(procID, 10),
				"name":                name,
				"status":              status,
				"startTime":           startTime,
				"endTime":             endTime,
				"businessKey":         businessKey,
				"processDefinitionId": defID,
				"startUser":           gin.H{"id": startUserID, "nickname": startUserName},
			},
		},
	})
}

// GetProcessInstancePrintData GET /admin-api/bpm/process-instance/get-print-data?processInstanceId=...
func (h *BPMHandler) GetProcessInstancePrintData(c *gin.Context) {
	tenantID := getTenantID(c)
	procID, _ := strconv.ParseInt(strings.TrimSpace(c.Query("processInstanceId")), 10, 64)
	name, _, _, status, _, _, startUserName, startTime, _, businessKey, _ := h.loadProcessInstanceMeta(c, tenantID, procID)
	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  "success",
		"data": gin.H{
			"processInstance": gin.H{
				"id":          strconv.FormatInt(procID, 10),
				"name":        name,
				"status":      status,
				"startTime":   startTime,
				"businessKey": businessKey,
				"startUser":   gin.H{"nickname": startUserName},
			},
			"printTemplateEnable": false,
			"tasks":               h.queryBPMTasksByInstance(c, tenantID, procID),
		},
	})
}
