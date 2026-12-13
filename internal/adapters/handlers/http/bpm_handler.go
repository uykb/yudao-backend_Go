package http

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
)

type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		*f = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt64(v)
		return nil
	}
	var v int64
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return err
	}
	*f = flexInt64(v)
	return nil
}

func parseBPMPageParams(c *gin.Context) (pageNo, pageSize, offset int) {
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
		bpm.DELETE("/process-instance/cancel", h.CancelProcessInstance)
		bpm.DELETE("/process-instance/cancel-by-start-user", h.CancelProcessInstance)
		bpm.DELETE("/process-instance/cancel-by-admin", h.CancelProcessInstance)

		// 3. 流程模型与定义
		bpm.GET("/model/list", emptyList)
		bpm.GET("/model/page", emptyPage)
		bpm.GET("/model/get", emptyObj)
		bpm.POST("/model/create", successAction)
		bpm.PUT("/model/update", successAction)
		bpm.DELETE("/model/delete", successAction)

		seededDefs := []gin.H{
			{"id": "workshop-proxy-leave", "name": "车间代员工请假/补卡申请（飞书联动）", "category": "attendance", "formType": 10},
		}
		bpm.GET("/process-definition/page", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "data": gin.H{"list": seededDefs, "total": len(seededDefs)}, "msg": "success"})
		})
		bpm.GET("/process-definition/list", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "data": seededDefs, "msg": "success"})
		})
		bpm.GET("/process-definition/simple-list", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"code": 0, "data": seededDefs, "msg": "success"})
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
					{"id": 1, "code": "attendance", "name": "车间考勤与飞书代申请"},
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

func (h *BPMHandler) queryBPMTaskPage(c *gin.Context, statusFilter string) {
	tenantID := getTenantID(c)
	_, pageSize, offset := parseBPMPageParams(c)

	where := "WHERE t.tenant_id = ? AND t.deleted = 0"
	if statusFilter != "" {
		where += " AND " + statusFilter
	}
	args := []interface{}{tenantID}
	if name := strings.TrimSpace(c.Query("name")); name != "" {
		where += " AND (t.name LIKE ? OR t.process_instance_name LIKE ?)"
		args = append(args, "%"+name+"%", "%"+name+"%")
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM bpm_task t "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT t.id, t.process_instance_id, COALESCE(p.name, t.process_instance_name, ''), t.name,
		       t.assignee_user_id, COALESCE(t.assignee_user_name, ''), t.status, COALESCE(t.reason, ''),
		       COALESCE(strftime('%%Y-%%m-%%d %%H:%%M:%%S', t.create_time), ''),
		       COALESCE(strftime('%%Y-%%m-%%d %%H:%%M:%%S', t.end_time), ''),
		       COALESCE(p.start_user_id, 1), COALESCE(p.start_user_name, '管理员'),
		       COALESCE(strftime('%%Y-%%m-%%d %%H:%%M:%%S', p.start_time), '')
		FROM bpm_task t
		LEFT JOIN bpm_process_instance p ON p.id = t.process_instance_id AND p.tenant_id = t.tenant_id AND p.deleted = 0
		%s
		ORDER BY t.id DESC
		LIMIT ? OFFSET ?`, where)
	args = append(args, pageSize, offset)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	list := make([]gin.H, 0)
	if err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var (
				id, procID, assigneeID, startUID                               int64
				procName, taskName, assigneeName, reason, createT, endT        string
				startUName, procStartT                                         string
				dbStatus                                                       int
			)
			if rows.Scan(
				&id, &procID, &procName, &taskName,
				&assigneeID, &assigneeName, &dbStatus, &reason,
				&createT, &endT, &startUID, &startUName, &procStartT,
			) == nil {
				list = append(list, gin.H{
					"id":                  strconv.FormatInt(id, 10),
					"processInstanceId":   strconv.FormatInt(procID, 10),
					"processInstanceName": procName,
					"name":                taskName,
					"assigneeUserId":      assigneeID,
					"assigneeUserName":    assigneeName,
					"assigneeUser":        gin.H{"id": assigneeID, "nickname": assigneeName},
					"status":              mapBPMTaskStatus(dbStatus),
					"reason":              reason,
					"createTime":          createT,
					"endTime":             endT,
					"durationInMillis":    calcDurationMs(createT, endT),
					"processInstance": gin.H{
						"id":         strconv.FormatInt(procID, 10),
						"name":       procName,
						"createTime": procStartT,
						"startUser":  gin.H{"id": startUID, "nickname": startUName},
						"summary":    []gin.H{},
					},
				})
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

func (h *BPMHandler) GetTaskTodoPage(c *gin.Context) {
	h.queryBPMTaskPage(c, "t.status IN (0, 1)")
}

func (h *BPMHandler) GetTaskDonePage(c *gin.Context) {
	h.queryBPMTaskPage(c, "t.status IN (2, 3, 4)")
}

func (h *BPMHandler) GetTaskManagerPage(c *gin.Context) {
	h.queryBPMTaskPage(c, "")
}

func (h *BPMHandler) GetTaskDetail(c *gin.Context) {
	tenantID := getTenantID(c)
	idStr := c.Query("id")
	id, _ := strconv.ParseInt(idStr, 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "id 无效", "data": nil})
		return
	}

	var (
		procID   int64
		procName string
		taskName string
		status   int
	)
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT process_instance_id, process_instance_name, name, status
		FROM bpm_task WHERE id = ? AND tenant_id = ? AND deleted = 0;
	`, id, tenantID).Scan(&procID, &procName, &taskName, &status)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "任务不存在", "data": nil})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"id":                  strconv.FormatInt(id, 10),
			"processInstanceId":   strconv.FormatInt(procID, 10),
			"processInstanceName": procName,
			"name":                taskName,
			"status":              mapBPMTaskStatus(status),
		},
		"msg": "success",
	})
}

func (h *BPMHandler) GetMyProcessInstancePage(c *gin.Context) {
	tenantID := getTenantID(c)
	_, pageSize, offset := parseBPMPageParams(c)

	where := "WHERE tenant_id = ? AND deleted = 0"
	args := []interface{}{tenantID}
	if name := strings.TrimSpace(c.Query("name")); name != "" {
		where += " AND name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if stStr := strings.TrimSpace(c.Query("status")); stStr != "" {
		if st, err := strconv.Atoi(stStr); err == nil {
			where += " AND status = ?"
			args = append(args, st)
		}
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM bpm_process_instance "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT id, name, COALESCE(category, ''), status, result,
		       start_user_id, COALESCE(start_user_name, ''),
		       COALESCE(strftime('%%Y-%%m-%%d %%H:%%M:%%S', start_time), ''),
		       COALESCE(strftime('%%Y-%%m-%%d %%H:%%M:%%S', COALESCE(end_time, start_time)), ''),
		       COALESCE(business_key, '')
		FROM bpm_process_instance
		%s
		ORDER BY id DESC
		LIMIT ? OFFSET ?`, where)
	args = append(args, pageSize, offset)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	list := make([]gin.H, 0)
	if err == nil && rows != nil {
		defer rows.Close()
		for rows.Next() {
			var (
				id, startUserID                                  int64
				status, result                                   int
				name, category, startUserName, startT, endT, bk  string
			)
			if rows.Scan(
				&id, &name, &category, &status, &result,
				&startUserID, &startUserName, &startT, &endT, &bk,
			) == nil {
				catName := category
				if category == "attendance" {
					catName = "车间考勤与飞书代申请"
				}
				list = append(list, gin.H{
					"id":               strconv.FormatInt(id, 10),
					"name":             name,
					"category":         category,
					"categoryName":     catName,
					"status":           status,
					"result":           result,
					"startUserId":      startUserID,
					"startUserName":    startUserName,
					"startUser":        gin.H{"id": startUserID, "nickname": startUserName},
					"startTime":        startT,
					"createTime":       startT,
					"endTime":          endT,
					"durationInMillis": calcDurationMs(startT, endT),
					"businessKey":      bk,
					"tasks":            []gin.H{},
					"summary":          []gin.H{},
				})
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

func (h *BPMHandler) GetProcessInstanceDetail(c *gin.Context) {
	tenantID := getTenantID(c)
	idStr := c.Query("id")
	id, _ := strconv.ParseInt(idStr, 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "id 无效", "data": nil})
		return
	}

	var (
		name        string
		status      int
		result      int
		startUser   string
		startTime   string
		businessKey string
	)
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT name, status, result, COALESCE(start_user_name, ''), COALESCE(strftime('%Y-%m-%d %H:%M:%S', start_time), ''), COALESCE(business_key, '')
		FROM bpm_process_instance WHERE id = ? AND tenant_id = ? AND deleted = 0;
	`, id, tenantID).Scan(&name, &status, &result, &startUser, &startTime, &businessKey)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "流程实例不存在", "data": nil})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"data": gin.H{
			"id":            strconv.FormatInt(id, 10),
			"name":          name,
			"status":        status,
			"result":        result,
			"startUserName": startUser,
			"startUser":     gin.H{"nickname": startUser},
			"startTime":     startTime,
			"businessKey":   businessKey,
			"tasks":         h.queryBPMTasksByInstance(c, tenantID, id),
		},
		"msg": "success",
	})
}

func (h *BPMHandler) CreateProcessInstance(c *gin.Context) {
	tenantID := getTenantID(c)

	var req struct {
		ProcessDefinitionId string                 `json:"processDefinitionId"`
		Variables           map[string]interface{} `json:"variables"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数格式错误: " + err.Error(), "data": nil})
		return
	}

	nowStr := db.NowShanghai().Format("200601021504")
	procName := "车间考勤代申请 - " + nowStr
	if strings.TrimSpace(req.ProcessDefinitionId) != "" {
		procName = strings.TrimSpace(req.ProcessDefinitionId) + " - " + nowStr
	}

	startUserID := c.GetInt64("user_id")
	if startUserID <= 0 {
		startUserID = 1
	}
	startUserName := strings.TrimSpace(c.GetString("username"))
	if startUserName == "" {
		startUserName = "管理员"
	}

	var procID int64
	err := h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(c.Request.Context(), `
			INSERT INTO bpm_process_instance (
				tenant_id, name, process_definition_id, category, status, result,
				start_user_id, start_user_name, business_key
			) VALUES (?, ?, ?, 'attendance', 1, 1, ?, ?, ?);
		`, tenantID, procName, req.ProcessDefinitionId, startUserID, startUserName, "YW-BPM-"+strconv.FormatInt(db.NowShanghai().Unix(), 10))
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
			) VALUES (?, ?, ?, '部门负责人审批', ?, ?, 0);
		`, tenantID, procID, procName, startUserID, startUserName)
		return err
	})

	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "创建流程实例失败: " + err.Error(), "data": nil})
		return
	}

	c.JSON(http.StatusOK, gin.H{"code": 0, "data": strconv.FormatInt(procID, 10), "msg": "success"})
}

func (h *BPMHandler) CancelProcessInstance(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		ID     flexInt64 `json:"id"`
		Reason string    `json:"reason"`
	}
	_ = c.ShouldBindJSON(&req)
	procID := int64(req.ID)
	if procID <= 0 {
		procID, _ = strconv.ParseInt(strings.TrimSpace(c.Query("id")), 10, 64)
	}
	if procID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "流程实例 id 无效", "data": false})
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "发起人取消"
	}

	var updatedRows int64
	err := h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(c.Request.Context(), `
			UPDATE bpm_process_instance
			SET status = 4, result = 4, end_time = datetime('now', '+8 hours'),
			    update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ? AND deleted = 0 AND status IN (0, 1);
		`, procID, tenantID)
		if err != nil {
			return err
		}
		updatedRows, _ = res.RowsAffected()
		if updatedRows > 0 {
			_, err = tx.ExecContext(c.Request.Context(), `
				UPDATE bpm_task
				SET status = 4, reason = CASE WHEN COALESCE(reason,'') = '' THEN ? ELSE reason END,
				    end_time = datetime('now', '+8 hours'), update_time = datetime('now', '+8 hours')
				WHERE process_instance_id = ? AND tenant_id = ? AND deleted = 0 AND status IN (0, 1);
			`, reason, procID, tenantID)
			return err
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": "取消流程实例失败: " + err.Error(), "data": false})
		return
	}
	if updatedRows == 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "流程实例不存在或已结束", "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "success"})
}

func (h *BPMHandler) ApproveTask(c *gin.Context) {
	tenantID := getTenantID(c)

	var req struct {
		ID     flexInt64 `json:"id"`
		Reason string    `json:"reason"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || int64(req.ID) <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "data": false, "msg": "任务 id 无效"})
		return
	}

	var procID int64
	err := h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		err := tx.QueryRowContext(c.Request.Context(), `
			UPDATE bpm_task
			SET status = 2, reason = ?, end_time = datetime('now', '+8 hours'), update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ? AND deleted = 0 AND status IN (0, 1)
			RETURNING process_instance_id;
		`, req.Reason, int64(req.ID), tenantID).Scan(&procID)
		if err != nil {
			return err
		}
		if procID > 0 {
			_, err = tx.ExecContext(c.Request.Context(), `
				UPDATE bpm_process_instance
				SET status = 2, result = 2, end_time = datetime('now', '+8 hours'), update_time = datetime('now', '+8 hours')
				WHERE id = ? AND tenant_id = ? AND deleted = 0;
			`, procID, tenantID)
			return err
		}
		return nil
	})
	if err == sql.ErrNoRows {
		c.JSON(http.StatusOK, gin.H{"code": 400, "data": false, "msg": "任务不存在或已审批"})
		return
	}
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "data": false, "msg": "审批失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "审批已通过"})
}

func (h *BPMHandler) RejectTask(c *gin.Context) {
	tenantID := getTenantID(c)

	var req struct {
		ID     flexInt64 `json:"id"`
		Reason string    `json:"reason"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || int64(req.ID) <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "data": false, "msg": "任务 id 无效"})
		return
	}

	var procID int64
	err := h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		err := tx.QueryRowContext(c.Request.Context(), `
			UPDATE bpm_task
			SET status = 3, reason = ?, end_time = datetime('now', '+8 hours'), update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ? AND deleted = 0 AND status IN (0, 1)
			RETURNING process_instance_id;
		`, req.Reason, int64(req.ID), tenantID).Scan(&procID)
		if err != nil {
			return err
		}
		if procID > 0 {
			_, err = tx.ExecContext(c.Request.Context(), `
				UPDATE bpm_process_instance
				SET status = 3, result = 3, end_time = datetime('now', '+8 hours'), update_time = datetime('now', '+8 hours')
				WHERE id = ? AND tenant_id = ? AND deleted = 0;
			`, procID, tenantID)
			return err
		}
		return nil
	})
	if err == sql.ErrNoRows {
		c.JSON(http.StatusOK, gin.H{"code": 400, "data": false, "msg": "任务不存在或已审批"})
		return
	}
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "data": false, "msg": "退回失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"code": 0, "data": true, "msg": "审批已退回"})
}

func mapBPMTaskStatus(dbStatus int) int {
	if dbStatus == 0 {
		return 1 // 前端 TaskStatusEnum.RUNNING = 1
	}
	return dbStatus
}

type bpmTaskRecord struct {
	ID                  int64  `json:"id"`
	ProcessInstanceID   int64  `json:"processInstanceId"`
	ProcessInstanceName string `json:"processInstanceName"`
	Name                string `json:"name"`
	AssigneeUserID      int64  `json:"assigneeUserId"`
	AssigneeUserName    string `json:"assigneeUserName"`
	Status              int    `json:"status"`
	Reason              string `json:"reason"`
	CreateTime          string `json:"createTime"`
	EndTime             string `json:"endTime"`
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

	var procID int64
	err := h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		err := tx.QueryRowContext(c.Request.Context(), `
			UPDATE bpm_task
			SET status = 4, reason = CASE WHEN COALESCE(reason,'') = '' THEN '申请人撤回' ELSE reason END,
			    end_time = datetime('now', '+8 hours'), update_time = datetime('now', '+8 hours')
			WHERE id = ? AND tenant_id = ? AND deleted = 0 AND status IN (0, 1)
			RETURNING process_instance_id`, taskID, tenantID).Scan(&procID)
		if err != nil {
			return err
		}
		if procID > 0 {
			_, err = tx.ExecContext(c.Request.Context(), `
				UPDATE bpm_process_instance
				SET status = 4, result = 4, end_time = datetime('now', '+8 hours'),
				    update_time = datetime('now', '+8 hours')
				WHERE id = ? AND tenant_id = ? AND deleted = 0`, procID, tenantID)
			return err
		}
		return nil
	})
	if err == sql.ErrNoRows {
		c.JSON(http.StatusOK, gin.H{"code": 400, "data": false, "msg": "任务不存在或已完成，无法撤回"})
		return
	}
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "data": false, "msg": "撤回失败: " + err.Error()})
		return
	}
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
	if status == 2 || status == 3 || status == 4 {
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
