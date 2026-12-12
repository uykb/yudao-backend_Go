package http

import (
	"database/sql"
	"net/http"
	"strconv"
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
		bpm.PUT("/task/approve", h.ApproveTask)
		bpm.PUT("/task/reject", h.RejectTask)

		// 2. 我的流程与流程实例管理 (实时落库持久化)
		bpm.GET("/process-instance/my-page", h.GetMyProcessInstancePage)
		bpm.GET("/process-instance/manager-page", h.GetMyProcessInstancePage)
		bpm.GET("/process-instance/copy/page", emptyPage)
		bpm.GET("/process-instance/get", h.GetProcessInstanceDetail)
		bpm.POST("/process-instance/create", h.CreateProcessInstance)
		bpm.DELETE("/process-instance/cancel", successAction)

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
