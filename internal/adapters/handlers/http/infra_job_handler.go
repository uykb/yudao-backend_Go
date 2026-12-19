package http

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
)

const (
	InfraJobStatusInit   = 0
	InfraJobStatusNormal = 1
	InfraJobStatusStop   = 2

	InfraJobLogStatusRunning = 0
	InfraJobLogStatusSuccess = 1
	InfraJobLogStatusFailure = 2
)

// InfraJobFunc defines a runnable Go scheduled job handler.
type InfraJobFunc func(ctx context.Context, tenantID int64, handlerParam string) (string, error)

type infraJobManualTriggerKey struct{}

// WithInfraJobManualTrigger marks a job execution context as manually triggered (e.g. "执行一次").
func WithInfraJobManualTrigger(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, infraJobManualTriggerKey{}, true)
}

// IsInfraJobManualTrigger reports whether the job execution context came from a manual trigger.
func IsInfraJobManualTrigger(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(infraJobManualTriggerKey{}).(bool)
	return v
}

type infraJobRegistry struct {
	mu          sync.RWMutex
	handlers    map[string]InfraJobFunc
	runningJobs sync.Map
}

func maskJobHandlerParam(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return raw
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return raw
	}
	changed := false
	for _, k := range []string{"webhookUrl", "chatId"} {
		if v, ok := m[k].(string); ok && strings.HasPrefix(strings.ToLower(strings.TrimSpace(v)), "http") {
			m[k] = maskWebhookURL(v)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return string(b)
}

func mergePreservedWebhookParam(incoming, existing string) string {
	trimmed := strings.TrimSpace(incoming)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return incoming
	}
	var inMap, oldMap map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &inMap); err != nil {
		return incoming
	}
	_ = json.Unmarshal([]byte(strings.TrimSpace(existing)), &oldMap)
	changed := false
	for _, k := range []string{"webhookUrl", "chatId"} {
		if v, ok := inMap[k].(string); ok && strings.Contains(v, "******") && oldMap != nil {
			if prev, ok2 := oldMap[k].(string); ok2 && strings.TrimSpace(prev) != "" {
				inMap[k] = prev
				changed = true
			}
		}
	}
	if !changed {
		return incoming
	}
	b, err := json.Marshal(inMap)
	if err != nil {
		return incoming
	}
	return string(b)
}

func newInfraJobRegistry() *infraJobRegistry {
	return &infraJobRegistry{handlers: make(map[string]InfraJobFunc)}
}

// RegisterJobHandler registers a named handler matching infra_job.handler_name.
func (h *InfraHandler) RegisterJobHandler(name string, fn InfraJobFunc) {
	if h.jobReg == nil {
		h.jobReg = newInfraJobRegistry()
	}
	h.jobReg.mu.Lock()
	h.jobReg.handlers[strings.TrimSpace(name)] = fn
	h.jobReg.mu.Unlock()
}

func (h *InfraHandler) getJobHandler(name string) (InfraJobFunc, bool) {
	if h.jobReg == nil {
		return nil, false
	}
	h.jobReg.mu.RLock()
	defer h.jobReg.mu.RUnlock()
	fn, ok := h.jobReg.handlers[strings.TrimSpace(name)]
	return fn, ok
}

func (h *InfraHandler) ensureInfraJobSchema() {
	if h.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Seed default built-in scheduled jobs idempotently (default status=2 STOP until user verifies chatId and enables).
	const defaultSalesReportParam = `{"ruleName":"销售部工作日报","webhookUrl":""}`
	_ = h.store.WithWriteTx(ctx, func(tx *sql.Tx) error {
		salesReportParam := defaultSalesReportParam
		var existingDailyParam string
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(handler_param, '') FROM infra_job
			WHERE handler_name = 'feishuSalesReportDailySummaryJob' AND deleted = 0 AND TRIM(handler_param) != ''
			LIMIT 1`).Scan(&existingDailyParam); err == nil && strings.TrimSpace(existingDailyParam) != "" {
			salesReportParam = existingDailyParam
		}

		seeds := []struct {
			name, handlerName, handlerParam, cron string
		}{
			{
				name:         "飞书上周考勤排行榜推送",
				handlerName:  "feishuWeeklyRankJob",
				handlerParam: `{"roleId":"dxd17vadaxy1ro9","operatorUserId":"7b6f547g","webhookUrl":"","punchHourStart":6,"punchHourEnd":8}`,
				cron:         "0 0 8 ? * MON",
			},
			{
				name:         "销售部工作日报-22:30当日汇总",
				handlerName:  "feishuSalesReportDailySummaryJob",
				handlerParam: defaultSalesReportParam,
				cron:         "0 30 22 ? * MON-FRI",
			},
			{
				name:         "销售部工作日报-次日8点未提交提醒",
				handlerName:  "feishuSalesReportMissingJob",
				handlerParam: defaultSalesReportParam,
				cron:         "0 0 8 ? * TUE-SAT",
			},
			{
				name:         "销售部工作日报-周报汇总",
				handlerName:  "feishuSalesReportWeeklySummaryJob",
				handlerParam: salesReportParam,
				cron:         "0 30 22 ? * SUN",
			},
			{
				name:         "销售部工作日报-月报汇总",
				handlerName:  "feishuSalesReportMonthlySummaryJob",
				handlerParam: salesReportParam,
				cron:         "0 30 22 L * ?",
			},
			{
				name:         "车间管理群每日考勤异常汇总",
				handlerName:  "attendanceDailyAnomalyNotifyJob",
				handlerParam: `{"factoryName":"新和厂区","webhookUrl":""}`,
				cron:         "0 30 9 * * ?",
			},
			{
				name:         "飞书代员工请假审批同步兜底",
				handlerName:  "feishuProxyApprovalSyncJob",
				handlerParam: `{"days":3}`,
				cron:         "0 */15 * * * ?",
			},
		}
		for _, s := range seeds {
			initStatus := 2
			if s.handlerName == "feishuProxyApprovalSyncJob" {
				initStatus = 1
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO infra_job (name, status, handler_name, handler_param, cron_expression, retry_count, retry_interval, monitor_timeout, deleted)
				VALUES (?, ?, ?, ?, ?, 0, 0, 0, 0)`,
				s.name, initStatus, s.handlerName, s.handlerParam, s.cron); err != nil {
				log.Printf("[Infra][Job] Seed warning (%s): %v", s.handlerName, err)
			}
		}
		return nil
	})
}

func (h *InfraHandler) registerJobRoutes(infra *gin.RouterGroup) {
	job := infra.Group("/job")
	{
		job.GET("/page", h.PageInfraJob)
		job.GET("/get", h.GetInfraJob)
		job.POST("/create", h.CreateInfraJob)
		job.PUT("/update", h.UpdateInfraJob)
		job.PUT("/update-status", h.UpdateInfraJobStatus)
		job.DELETE("/delete", h.DeleteInfraJob)
		job.DELETE("/delete-list", h.DeleteInfraJobList)
		job.PUT("/trigger", h.TriggerInfraJob)
		job.GET("/get_next_times", h.GetInfraJobNextTimes)
		job.POST("/sync", h.SyncInfraJob)
	}
	jobLog := infra.Group("/job-log")
	{
		jobLog.GET("/page", h.PageInfraJobLog)
		jobLog.GET("/get", h.GetInfraJobLog)
	}
}

// matchQuartzField matches a single Quartz cron field (supports *, ?, n, a-b, */s, a,b,c).
func matchQuartzField(field string, val, minVal, maxVal int, aliases map[string]int) bool {
	f := strings.ToUpper(strings.TrimSpace(field))
	if f == "*" || f == "?" || f == "" {
		return true
	}
	parseNum := func(tok string) (int, bool) {
		tok = strings.TrimSpace(tok)
		if aliases != nil {
			if v, ok := aliases[tok]; ok {
				return v, true
			}
		}
		n, err := strconv.Atoi(tok)
		if err != nil {
			return 0, false
		}
		return n, true
	}

	for _, part := range strings.Split(f, ",") {
		part = strings.TrimSpace(part)
		step := 1
		rangePart := part
		if idx := strings.Index(part, "/"); idx >= 0 {
			rangePart = part[:idx]
			if s, err := strconv.Atoi(part[idx+1:]); err == nil && s > 0 {
				step = s
			} else {
				continue
			}
		}
		if rangePart == "*" || rangePart == "?" {
			if (val-minVal)%step == 0 {
				return true
			}
			continue
		}
		if idx := strings.Index(rangePart, "-"); idx >= 0 {
			startV, ok1 := parseNum(rangePart[:idx])
			endV, ok2 := parseNum(rangePart[idx+1:])
			if ok1 && ok2 && val >= startV && val <= endV && (val-startV)%step == 0 {
				return true
			}
			continue
		}
		if single, ok := parseNum(rangePart); ok {
			if step == 1 && val == single {
				return true
			}
			if step > 1 && val >= single && val <= maxVal && (val-single)%step == 0 {
				return true
			}
		}
	}
	return false
}

var quartzWeekdayAliases = map[string]int{
	"SUN": 1, "MON": 2, "TUE": 3, "WED": 4, "THU": 5, "FRI": 6, "SAT": 7,
}

var unixWeekdayAliases = map[string]int{
	"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6,
}

func isValidCronExpr(expr string) bool {
	fields := strings.Fields(strings.TrimSpace(expr))
	return len(fields) == 5 || len(fields) == 6 || len(fields) == 7
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// matchQuartzDomField matches a Quartz day-of-month field (including L and L-n).
func matchQuartzDomField(field string, t time.Time) bool {
	f := strings.ToUpper(strings.TrimSpace(field))
	if f == "*" || f == "?" || f == "" {
		return true
	}
	lastDay := daysInMonth(t.Year(), t.Month())
	for _, part := range strings.Split(f, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if part == "L" {
			if t.Day() == lastDay {
				return true
			}
			continue
		}
		if strings.HasPrefix(part, "L-") {
			if n, err := strconv.Atoi(strings.TrimSpace(part[2:])); err == nil && n >= 0 {
				target := lastDay - n
				if target >= 1 && t.Day() == target {
					return true
				}
			}
			continue
		}
		if matchQuartzField(part, t.Day(), 1, 31, nil) {
			return true
		}
	}
	return false
}

func parseQuartzCronFields(expr string) (minF, hourF, domF, monF, dowF string, isFiveField, ok bool) {
	fields := strings.Fields(strings.TrimSpace(expr))
	switch len(fields) {
	case 5:
		return fields[0], fields[1], fields[2], fields[3], fields[4], true, true
	case 6, 7:
		return fields[1], fields[2], fields[3], fields[4], fields[5], false, true
	default:
		return "", "", "", "", "", false, false
	}
}

func matchQuartzDowField(field string, isFiveField bool, t time.Time) bool {
	if isFiveField {
		wd := int(t.Weekday()) // 0=SUN .. 6=SAT
		if matchQuartzField(field, wd, 0, 7, unixWeekdayAliases) {
			return true
		}
		if wd == 0 {
			return matchQuartzField(field, 7, 0, 7, unixWeekdayAliases)
		}
		return false
	}
	// Quartz day-of-week: 1=SUN, 2=MON, ..., 7=SAT
	quartzDOW := int(t.Weekday()) + 1
	return matchQuartzField(field, quartzDOW, 1, 7, quartzWeekdayAliases)
}

func matchQuartzCronDay(domF, dowF string, isFiveField bool, t time.Time) bool {
	domWild := domF == "*" || domF == "?"
	dowWild := dowF == "*" || dowF == "?"

	if !domWild && !dowWild {
		return matchQuartzDomField(domF, t) || matchQuartzDowField(dowF, isFiveField, t)
	}
	if !domWild && !matchQuartzDomField(domF, t) {
		return false
	}
	if !dowWild && !matchQuartzDowField(dowF, isFiveField, t) {
		return false
	}
	return true
}

// matchQuartzCron checks whether time t matches a 6-field (sec min hour dom month dow) or 5-field cron expression.
// Matching is evaluated at minute granularity (seconds field ignored for minute-level scheduler ticks).
func matchQuartzCron(expr string, t time.Time) bool {
	minF, hourF, domF, monF, dowF, isFiveField, ok := parseQuartzCronFields(expr)
	if !ok {
		return false
	}

	if !matchQuartzField(minF, t.Minute(), 0, 59, nil) {
		return false
	}
	if !matchQuartzField(hourF, t.Hour(), 0, 23, nil) {
		return false
	}
	if !matchQuartzField(monF, int(t.Month()), 1, 12, nil) {
		return false
	}

	return matchQuartzCronDay(domF, dowF, isFiveField, t)
}

// computeNextCronTimes scans forward (jumping across unmatched months/days/hours, capped at 2 years & max 20 items) to find the next N firing times.
func computeNextCronTimes(expr string, from time.Time, count int) []time.Time {
	minF, hourF, domF, monF, dowF, isFiveField, ok := parseQuartzCronFields(expr)
	if !ok {
		return nil
	}
	if count <= 0 {
		count = 5
	} else if count > 20 {
		count = 20
	}
	cursor := time.Date(from.Year(), from.Month(), from.Day(), from.Hour(), from.Minute(), 0, 0, from.Location()).Add(time.Minute)
	limit := cursor.AddDate(2, 0, 0)
	var out []time.Time
	for !cursor.After(limit) && len(out) < count {
		if !matchQuartzField(monF, int(cursor.Month()), 1, 12, nil) {
			cursor = time.Date(cursor.Year(), cursor.Month()+1, 1, 0, 0, 0, 0, cursor.Location())
			continue
		}
		if !matchQuartzCronDay(domF, dowF, isFiveField, cursor) {
			cursor = time.Date(cursor.Year(), cursor.Month(), cursor.Day()+1, 0, 0, 0, 0, cursor.Location())
			continue
		}
		if !matchQuartzField(hourF, cursor.Hour(), 0, 23, nil) {
			cursor = time.Date(cursor.Year(), cursor.Month(), cursor.Day(), cursor.Hour()+1, 0, 0, 0, cursor.Location())
			continue
		}
		if matchQuartzField(minF, cursor.Minute(), 0, 59, nil) {
			out = append(out, cursor)
		}
		cursor = cursor.Add(time.Minute)
	}
	return out
}

func (h *InfraHandler) executeInfraJob(ctx context.Context, jobID int64, handlerName, handlerParam string) {
	if h.jobReg != nil {
		if _, loaded := h.jobReg.runningJobs.LoadOrStore(jobID, true); loaded {
			log.Printf("[Infra][Job] Job #%d (%s) is already running, skipping overlap", jobID, handlerName)
			return
		}
		defer h.jobReg.runningJobs.Delete(jobID)
	}

	loc := db.ShanghaiLoc()
	begin := time.Now().In(loc)
	maskedParam := maskJobHandlerParam(handlerParam)

	var logID int64
	timeoutDur := 2 * time.Minute
	if h.store != nil {
		var monitorTimeoutSec int
		_ = h.store.ReadDB.QueryRowContext(ctx, `SELECT COALESCE(monitor_timeout, 0) FROM infra_job WHERE id = ?`, jobID).Scan(&monitorTimeoutSec)
		if monitorTimeoutSec > 0 {
			d := time.Duration(monitorTimeoutSec) * time.Second
			if d > 10*time.Minute {
				d = 10 * time.Minute
			}
			timeoutDur = d
		}
		logID, _ = h.store.WriteQueryRowInt64(ctx, `
			INSERT INTO infra_job_log (job_id, handler_name, handler_param, execute_index, begin_time, status, result, deleted)
			VALUES (?, ?, ?, 1, ?, ?, '', 0)
			RETURNING id`,
			jobID, handlerName, maskedParam, begin.Format("2006-01-02 15:04:05"), InfraJobLogStatusRunning)
	}

	var resultMsg string
	status := InfraJobLogStatusSuccess
	func() {
		defer func() {
			if r := recover(); r != nil {
				status = InfraJobLogStatusFailure
				resultMsg = fmt.Sprintf("panic recovered: %v", r)
				log.Printf("[Infra][Job] Job #%d (%s) PANIC: %v", jobID, handlerName, r)
			}
		}()
		fn, ok := h.getJobHandler(handlerName)
		if !ok {
			status = InfraJobLogStatusFailure
			resultMsg = fmt.Sprintf("未注册的任务处理器: %s", handlerName)
			return
		}
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		runCtx, cancel := context.WithTimeout(baseCtx, timeoutDur)
		msg, err := fn(runCtx, 1, handlerParam)
		cancel()
		if err != nil {
			status = InfraJobLogStatusFailure
			resultMsg = err.Error()
			log.Printf("[Infra][Job] Job #%d (%s) FAILED: %v", jobID, handlerName, err)
		} else {
			resultMsg = msg
			log.Printf("[Infra][Job] Job #%d (%s) SUCCESS: %s", jobID, handlerName, msg)
		}
	}()

	end := time.Now().In(loc)
	durationMs := int(end.Sub(begin).Milliseconds())
	if h.store != nil && logID > 0 {
		_, _ = h.store.ExecWrite(context.Background(), `
			UPDATE infra_job_log
			SET end_time = ?, duration = ?, status = ?, result = ?, update_time = datetime('now', '+8 hours')
			WHERE id = ?`,
			end.Format("2006-01-02 15:04:05"), durationMs, status, resultMsg, logID)
	}
}

// StartInfraJobScheduler runs the unified minute-level cron scheduler for all NORMAL jobs in infra_job.
func (h *InfraHandler) StartInfraJobScheduler(ctx context.Context) {
	loc := db.ShanghaiLoc()
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	lastPruneDay := ""

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if h.store == nil {
				continue
			}
			shNow := now.In(loc)
			minKey := shNow.Format("200601021504")
			if todayKey := shNow.Format("2006-01-02"); todayKey != lastPruneDay && shNow.Hour() == 3 {
				lastPruneDay = todayKey
				cutoff := shNow.AddDate(0, 0, -30).Format("2006-01-02 15:04:05")
				_, _ = h.store.ExecWrite(context.Background(), `DELETE FROM infra_job_log WHERE begin_time < ?`, cutoff)
			}

			rows, err := h.store.ReadDB.QueryContext(ctx, `
				SELECT id, handler_name, COALESCE(handler_param,''), cron_expression
				FROM infra_job
				WHERE deleted = 0 AND status = ?`, InfraJobStatusNormal)
			if err != nil {
				continue
			}
			type jobRow struct {
				id           int64
				handlerName  string
				handlerParam string
				cronExpr     string
			}
			var due []jobRow
			for rows.Next() {
				var r jobRow
				if err := rows.Scan(&r.id, &r.handlerName, &r.handlerParam, &r.cronExpr); err == nil {
					if matchQuartzCron(r.cronExpr, shNow) {
						due = append(due, r)
					}
				}
			}
			rows.Close()

			for _, j := range due {
				if h.cache != nil {
					dedupKey := fmt.Sprintf("infra:job:run:%d:%s", j.id, minKey)
					if j.handlerName == "surveillanceVLMPatrolJob" {
						// High-frequency 1-min patrol dispatcher uses memory-only dedup to avoid SQLite churn.
						if !h.cache.SetNXMemory(dedupKey, "1", 90*time.Second) {
							continue
						}
					} else {
						ok, rErr := h.cache.SetNX(ctx, dedupKey, "1", 90*time.Second)
						if rErr == nil && !ok {
							continue
						}
					}
				}
				go h.executeInfraJob(context.Background(), j.id, j.handlerName, j.handlerParam)
			}
		}
	}
}

func (h *InfraHandler) PageInfraJob(c *gin.Context) {
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	} else if pageSize > 200 {
		pageSize = 200
	}
	offset := (pageNo - 1) * pageSize

	where := "WHERE deleted = 0"
	var args []interface{}

	if name := strings.TrimSpace(c.Query("name")); name != "" {
		where += " AND name LIKE ?"
		args = append(args, "%"+name+"%")
	}
	if statusStr := strings.TrimSpace(c.Query("status")); statusStr != "" {
		if st, err := strconv.Atoi(statusStr); err == nil {
			where += " AND status = ?"
			args = append(args, st)
		}
	}
	if hName := strings.TrimSpace(c.Query("handlerName")); hName != "" {
		where += " AND handler_name LIKE ?"
		args = append(args, "%"+hName+"%")
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM infra_job "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT id, name, status, handler_name, COALESCE(handler_param,''), cron_expression,
		       retry_count, retry_interval, monitor_timeout, create_time
		FROM infra_job %s
		ORDER BY id ASC LIMIT ? OFFSET ?`, where)
	args = append(args, pageSize, offset)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": gin.H{"list": []gin.H{}, "total": 0}})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var name, hName, hParam, cronExpr string
		var status, rCnt, rInt, mTimeout int
		var ct db.LocalTime
		if err := rows.Scan(&id, &name, &status, &hName, &hParam, &cronExpr, &rCnt, &rInt, &mTimeout, &ct); err == nil {
			list = append(list, gin.H{
				"id":             id,
				"name":           name,
				"status":         status,
				"handlerName":    hName,
				"handlerParam":   maskJobHandlerParam(hParam),
				"cronExpression": cronExpr,
				"retryCount":     rCnt,
				"retryInterval":  rInt,
				"monitorTimeout": mTimeout,
				"createTime":     ct.Time.UnixMilli(),
			})
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *InfraHandler) GetInfraJob(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	var name, hName, hParam, cronExpr string
	var status, rCnt, rInt, mTimeout int
	var ct db.LocalTime
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT name, status, handler_name, COALESCE(handler_param,''), cron_expression,
		       retry_count, retry_interval, monitor_timeout, create_time
		FROM infra_job WHERE id = ? AND deleted = 0`, id).Scan(
		&name, &status, &hName, &hParam, &cronExpr, &rCnt, &rInt, &mTimeout, &ct)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{
		"id":             id,
		"name":           name,
		"status":         status,
		"handlerName":    hName,
		"handlerParam":   maskJobHandlerParam(hParam),
		"cronExpression": cronExpr,
		"retryCount":     rCnt,
		"retryInterval":  rInt,
		"monitorTimeout": mTimeout,
		"createTime":     ct.Time.UnixMilli(),
	}})
}

func (h *InfraHandler) CreateInfraJob(c *gin.Context) {
	var req struct {
		Name           string `json:"name"`
		HandlerName    string `json:"handlerName"`
		HandlerParam   string `json:"handlerParam"`
		CronExpression string `json:"cronExpression"`
		RetryCount     int    `json:"retryCount"`
		RetryInterval  int    `json:"retryInterval"`
		MonitorTimeout int    `json:"monitorTimeout"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}
	if !isValidCronExpr(req.CronExpression) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "Cron 表达式格式无效（需为 5 位或 6 位）", "data": nil})
		return
	}
	newID, err := h.store.WriteQueryRowInt64(c.Request.Context(), `
		INSERT INTO infra_job (name, status, handler_name, handler_param, cron_expression, retry_count, retry_interval, monitor_timeout, deleted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)
		RETURNING id`,
		strings.TrimSpace(req.Name), InfraJobStatusNormal, strings.TrimSpace(req.HandlerName),
		req.HandlerParam, strings.TrimSpace(req.CronExpression), req.RetryCount, req.RetryInterval, req.MonitorTimeout)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": newID})
}

func (h *InfraHandler) UpdateInfraJob(c *gin.Context) {
	var req struct {
		ID             int64  `json:"id"`
		Name           string `json:"name"`
		HandlerParam   string `json:"handlerParam"`
		CronExpression string `json:"cronExpression"`
		RetryCount     int    `json:"retryCount"`
		RetryInterval  int    `json:"retryInterval"`
		MonitorTimeout int    `json:"monitorTimeout"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ID <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数无效", "data": false})
		return
	}
	if !isValidCronExpr(req.CronExpression) {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "Cron 表达式格式无效（需为 5 位或 6 位）", "data": false})
		return
	}
	var existingParam string
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), `SELECT COALESCE(handler_param,'') FROM infra_job WHERE id=? AND deleted=0`, req.ID).Scan(&existingParam)
	mergedParam := mergePreservedWebhookParam(req.HandlerParam, existingParam)

	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE infra_job
		SET name=?, handler_param=?, cron_expression=?, retry_count=?, retry_interval=?, monitor_timeout=?, update_time=datetime('now', '+8 hours')
		WHERE id=? AND deleted=0`,
		strings.TrimSpace(req.Name), mergedParam, strings.TrimSpace(req.CronExpression),
		req.RetryCount, req.RetryInterval, req.MonitorTimeout, req.ID)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) UpdateInfraJobStatus(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	status, _ := strconv.Atoi(c.Query("status"))
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "id 无效", "data": false})
		return
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE infra_job SET status=?, update_time=datetime('now', '+8 hours') WHERE id=? AND deleted=0`, status, id)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) DeleteInfraJob(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	if id <= 0 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "id 无效", "data": false})
		return
	}
	_, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE infra_job
		SET deleted=1, handler_name=handler_name || ':deleted:' || id, update_time=datetime('now', '+8 hours')
		WHERE id=? AND deleted=0`, id)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) DeleteInfraJobList(c *gin.Context) {
	idsStr := strings.TrimSpace(c.Query("ids"))
	_ = h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		for _, p := range strings.Split(idsStr, ",") {
			if id, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil && id > 0 {
				_, _ = tx.ExecContext(c.Request.Context(), `
					UPDATE infra_job
					SET deleted=1, handler_name=handler_name || ':deleted:' || id, update_time=datetime('now', '+8 hours')
					WHERE id=? AND deleted=0`, id)
			}
		}
		return nil
	})
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) TriggerInfraJob(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	var hName, hParam string
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT handler_name, COALESCE(handler_param,'') FROM infra_job WHERE id=? AND deleted=0`, id).Scan(&hName, &hParam)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "未找到定时任务", "data": false})
		return
	}
	go h.executeInfraJob(WithInfraJobManualTrigger(context.Background()), id, hName, hParam)
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "已触发异步执行，请在任务日志中查看结果", "data": true})
}

func (h *InfraHandler) GetInfraJobNextTimes(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	count, _ := strconv.Atoi(c.DefaultQuery("count", "5"))
	var cronExpr string
	if err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `SELECT cron_expression FROM infra_job WHERE id=? AND deleted=0`, id).Scan(&cronExpr); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": []int64{}})
		return
	}
	loc := db.ShanghaiLoc()
	times := computeNextCronTimes(cronExpr, time.Now().In(loc), count)
	out := make([]int64, 0, len(times))
	for _, t := range times {
		out = append(out, t.UnixMilli())
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": out})
}

func (h *InfraHandler) SyncInfraJob(c *gin.Context) {
	h.ensureInfraJobSchema()
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": true})
}

func (h *InfraHandler) PageInfraJobLog(c *gin.Context) {
	pageNo, _ := strconv.Atoi(c.DefaultQuery("pageNo", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))
	if pageNo <= 0 {
		pageNo = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	} else if pageSize > 200 {
		pageSize = 200
	}
	offset := (pageNo - 1) * pageSize

	where := "WHERE deleted = 0"
	var args []interface{}

	if jobIDStr := strings.TrimSpace(c.Query("jobId")); jobIDStr != "" {
		if jid, err := strconv.ParseInt(jobIDStr, 10, 64); err == nil && jid > 0 {
			where += " AND job_id = ?"
			args = append(args, jid)
		}
	}
	if hName := strings.TrimSpace(c.Query("handlerName")); hName != "" {
		where += " AND handler_name LIKE ?"
		args = append(args, "%"+hName+"%")
	}
	if statusStr := strings.TrimSpace(c.Query("status")); statusStr != "" {
		if st, err := strconv.Atoi(statusStr); err == nil {
			where += " AND status = ?"
			args = append(args, st)
		}
	}
	if bt := strings.TrimSpace(c.Query("beginTime")); bt != "" {
		where += " AND begin_time >= ?"
		args = append(args, bt)
	}
	if et := strings.TrimSpace(c.Query("endTime")); et != "" {
		where += " AND begin_time <= ?"
		args = append(args, et)
	}

	var total int64
	_ = h.store.ReadDB.QueryRowContext(c.Request.Context(), "SELECT COUNT(*) FROM infra_job_log "+where, args...).Scan(&total)

	query := fmt.Sprintf(`
		SELECT id, job_id, handler_name, COALESCE(handler_param,''), execute_index,
		       begin_time, end_time, duration, status, COALESCE(result,''), create_time
		FROM infra_job_log %s
		ORDER BY id DESC LIMIT ? OFFSET ?`, where)
	args = append(args, pageSize, offset)

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": gin.H{"list": []gin.H{}, "total": 0}})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id, jobID int64
		var hName, hParam, result string
		var execIdx, duration, status int
		var bt, ct db.LocalTime
		var et db.NullLocalTime
		if err := rows.Scan(&id, &jobID, &hName, &hParam, &execIdx, &bt, &et, &duration, &status, &result, &ct); err == nil {
			item := gin.H{
				"id":           id,
				"jobId":        jobID,
				"handlerName":  hName,
				"handlerParam": maskJobHandlerParam(hParam),
				"executeIndex": execIdx,
				"beginTime":    bt.Time.UnixMilli(),
				"duration":     duration,
				"status":       status,
				"result":       result,
				"createTime":   ct.Time.UnixMilli(),
			}
			if et.Valid {
				item["endTime"] = et.Time.UnixMilli()
			}
			list = append(list, item)
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": gin.H{"list": list, "total": total}})
}

func (h *InfraHandler) GetInfraJobLog(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Query("id"), 10, 64)
	var jobID int64
	var hName, hParam, result string
	var execIdx, duration, status int
	var bt, ct db.LocalTime
	var et db.NullLocalTime
	err := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT job_id, handler_name, COALESCE(handler_param,''), execute_index,
		       begin_time, end_time, duration, status, COALESCE(result,''), create_time
		FROM infra_job_log WHERE id = ? AND deleted = 0`, id).Scan(
		&jobID, &hName, &hParam, &execIdx, &bt, &et, &duration, &status, &result, &ct)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": nil})
		return
	}
	item := gin.H{
		"id":           id,
		"jobId":        jobID,
		"handlerName":  hName,
		"handlerParam": maskJobHandlerParam(hParam),
		"executeIndex": execIdx,
		"beginTime":    bt.Time.UnixMilli(),
		"duration":     duration,
		"status":       status,
		"result":       result,
		"createTime":   ct.Time.UnixMilli(),
	}
	if et.Valid {
		item["endTime"] = et.Time.UnixMilli()
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": item})
}
