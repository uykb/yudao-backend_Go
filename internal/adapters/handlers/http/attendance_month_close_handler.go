package http

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"yw-attendance-engine/internal/adapters/db"
)

func (h *AttendanceUIHandler) ensureMonthCloseSchema() {
	// Managed idempotently by embedded migrations/001_init.sql.
}

func normalizeMonthCloseFactory(factory string) string {
	f := strings.TrimSpace(factory)
	if strings.Contains(f, "鳌头") || strings.EqualFold(f, "AOTOU") {
		return "鳌头厂区"
	}
	if strings.Contains(f, "新和") || strings.EqualFold(f, "XINHE") {
		return "新和厂区"
	}
	return f
}

// validateClosableMonth enforces "next month closes previous month" (次月封上月)
// and blocks closing the previous month before 10:30 on the 1st day of the current month
// so the final night shift clock-out punches have completed.
func validateClosableMonth(yearMonth string, now time.Time, loc *time.Location) (time.Time, time.Time, error) {
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	now = now.In(loc)
	ym := strings.TrimSpace(yearMonth)
	parsed, err := time.ParseInLocation("2006-01", ym, loc)
	if err != nil || len(ym) != 7 {
		return time.Time{}, time.Time{}, fmt.Errorf("月份格式错误，需为 YYYY-MM（例如 2026-11）")
	}

	monthStart := time.Date(parsed.Year(), parsed.Month(), 1, 0, 0, 0, 0, loc)
	monthEnd := monthStart.AddDate(0, 1, -1)
	curMonthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)

	if !monthStart.Before(curMonthStart) {
		return time.Time{}, time.Time{}, fmt.Errorf("仅允许次月封上月，禁止封档当前未结束月份或未来月份 (%s)", ym)
	}

	prevMonthStart := curMonthStart.AddDate(0, -1, 0)
	if monthStart.Equal(prevMonthStart) && now.Day() == 1 {
		cutoff := time.Date(now.Year(), now.Month(), 1, 10, 30, 0, 0, loc)
		if now.Before(cutoff) {
			return time.Time{}, time.Time{}, fmt.Errorf("次月1日 10:30 前尚有上月末夜班下班卡未闭合，请在 10:30 后再执行 %s 月结封档", ym)
		}
	}

	return monthStart, monthEnd, nil
}

// findClosedMonthInRange checks whether any month overlapping [startDate, endDate] is closed (status = 1).
func (h *AttendanceUIHandler) findClosedMonthInRange(
	ctx context.Context,
	tenantID int64,
	factoryName string,
	startDate, endDate time.Time,
) (string, string) {
	if h.store == nil || startDate.IsZero() || endDate.IsZero() {
		return "", ""
	}
	if endDate.Before(startDate) {
		startDate, endDate = endDate, startDate
	}
	startYM := startDate.Format("2006-01")
	endYM := endDate.Format("2006-01")

	normFactory := normalizeMonthCloseFactory(factoryName)
	var closedYM, closedFactory string
	var err error
	if normFactory != "" {
		err = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT year_month, factory_name
			FROM attendance_month_close
			WHERE tenant_id = ? AND deleted = 0 AND status = 1
			  AND factory_name = ?
			  AND year_month >= ? AND year_month <= ?
			ORDER BY year_month DESC LIMIT 1`,
			tenantID, normFactory, startYM, endYM).Scan(&closedYM, &closedFactory)
	} else {
		err = h.store.ReadDB.QueryRowContext(ctx, `
			SELECT year_month, factory_name
			FROM attendance_month_close
			WHERE tenant_id = ? AND deleted = 0 AND status = 1
			  AND year_month >= ? AND year_month <= ?
			ORDER BY year_month DESC LIMIT 1`,
			tenantID, startYM, endYM).Scan(&closedYM, &closedFactory)
	}
	if err != nil {
		return "", ""
	}
	return closedYM, closedFactory
}

// ListMonthCloses GET /admin-api/attendance/month-close/list
func (h *AttendanceUIHandler) ListMonthCloses(c *gin.Context) {
	tenantID := getTenantID(c)
	factory := normalizeMonthCloseFactory(c.Query("factoryName"))

	query := `
		SELECT id, factory_name, year_month, status, summary_count, total_work_hours,
		       purged_raw_count, COALESCE(closed_by,''), closed_at, COALESCE(remark,'')
		FROM attendance_month_close
		WHERE tenant_id = ? AND deleted = 0`
	args := []interface{}{tenantID}
	if factory != "" {
		query += ` AND factory_name = ?`
		args = append(args, factory)
	}
	query += ` ORDER BY year_month DESC, factory_name ASC`

	rows, err := h.store.ReadDB.QueryContext(c.Request.Context(), query, args...)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": []gin.H{}})
		return
	}
	defer rows.Close()

	var list []gin.H
	for rows.Next() {
		var id int64
		var fName, ym, closedBy, remark string
		var status, sumCnt, purgedCnt int
		var totalHours float64
		var closedAt db.NullLocalTime
		if err := rows.Scan(&id, &fName, &ym, &status, &sumCnt, &totalHours, &purgedCnt, &closedBy, &closedAt, &remark); err == nil {
			item := gin.H{
				"id":             id,
				"factoryName":    fName,
				"yearMonth":      ym,
				"status":         status,
				"summaryCount":   sumCnt,
				"totalWorkHours": totalHours,
				"purgedRawCount": purgedCnt,
				"closedBy":       closedBy,
				"remark":         remark,
			}
			if closedAt.Valid {
				item["closedAt"] = closedAt.Time.Format("2006-01-02 15:04:05")
			}
			list = append(list, item)
		}
	}
	if list == nil {
		list = []gin.H{}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "success", "data": list})
}

// CloseMonth POST /admin-api/attendance/month-close/close
func (h *AttendanceUIHandler) CloseMonth(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		YearMonth   string `json:"yearMonth"`
		FactoryName string `json:"factoryName"`
		Remark      string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}

	factoryName := normalizeMonthCloseFactory(req.FactoryName)
	if factoryName == "" {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "请选择需要月结封档的厂区", "data": nil})
		return
	}

	loc := db.ShanghaiLoc()
	monthStart, monthEnd, err := validateClosableMonth(req.YearMonth, time.Now().In(loc), loc)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": nil})
		return
	}

	operator := strings.TrimSpace(c.GetString("username"))
	if operator == "" {
		operator = "admin"
	}

	var sumCount int
	var totalHours float64
	var purgedCount int64
	nowStr := time.Now().In(loc).Format("2006-01-02 15:04:05")

	factoryLike := "%" + strings.TrimSuffix(factoryName, "厂区") + "%"
	var existingStatus int
	if qErr := h.store.ReadDB.QueryRowContext(c.Request.Context(), `
		SELECT status FROM attendance_month_close
		WHERE tenant_id = ? AND deleted = 0 AND factory_name = ? AND year_month = ? LIMIT 1`,
		tenantID, factoryName, req.YearMonth).Scan(&existingStatus); qErr == nil && existingStatus == 1 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": fmt.Sprintf("%s %s 已处于月结封档状态，请勿重复封档", factoryName, req.YearMonth), "data": nil})
		return
	}

	err = h.store.WithWriteTx(c.Request.Context(), func(tx *sql.Tx) error {
		// Snapshot summary totals before closing (summaries are permanently preserved).
		if err := tx.QueryRowContext(c.Request.Context(), `
			SELECT COUNT(*), COALESCE(SUM(actual_work_hours), 0)
			FROM attendance_daily_summary
			WHERE tenant_id = ? AND deleted = 0
			  AND factory_name LIKE ?
			  AND attendance_date >= ? AND attendance_date <= ?`,
			tenantID, factoryLike, monthStart.Format("2006-01-02"), monthEnd.Format("2006-01-02")).Scan(&sumCount, &totalHours); err != nil {
			return err
		}

		// Purge raw punch records strictly within [monthStart 00:00:00, monthEnd 23:59:59].
		purgeRes, err := tx.ExecContext(c.Request.Context(), `
			DELETE FROM attendance_raw_record
			WHERE tenant_id = ?
			  AND factory_name LIKE ?
			  AND punch_time >= ? AND punch_time <= ?`,
			tenantID, factoryLike,
			monthStart.Format("2006-01-02 00:00:00"),
			monthEnd.Format("2006-01-02 23:59:59"))
		if err != nil {
			return err
		}
		purgedCount, _ = purgeRes.RowsAffected()

		_, err = tx.ExecContext(c.Request.Context(), `
			INSERT INTO attendance_month_close
			(tenant_id, factory_name, year_month, status, summary_count, total_work_hours, purged_raw_count, closed_by, closed_at, remark, deleted)
			VALUES (?,?,?,1,?,?,?,?,?,?,0)
			ON CONFLICT (tenant_id, factory_name, year_month) DO UPDATE SET
				status = 1,
				summary_count = excluded.summary_count,
				total_work_hours = excluded.total_work_hours,
				purged_raw_count = attendance_month_close.purged_raw_count + excluded.purged_raw_count,
				closed_by = excluded.closed_by,
				closed_at = excluded.closed_at,
				remark = excluded.remark,
				update_time = datetime('now', '+8 hours'),
				deleted = 0`,
			tenantID, factoryName, req.YearMonth, sumCount, totalHours, int(purgedCount), operator, nowStr, strings.TrimSpace(req.Remark))
		return err
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": nil})
		return
	}

	log.Printf("[Attendance][MonthClose] Closed %s %s: summaries=%d totalHours=%.2f purgedRaw=%d by=%s",
		factoryName, req.YearMonth, sumCount, totalHours, purgedCount, operator)

	c.JSON(http.StatusOK, gin.H{
		"code": 0,
		"msg":  fmt.Sprintf("%s %s 月结封档成功，已保留 %d 条核算台账并清理 %d 条原始打卡流水", factoryName, req.YearMonth, sumCount, purgedCount),
		"data": gin.H{
			"factoryName":    factoryName,
			"yearMonth":      req.YearMonth,
			"summaryCount":   sumCount,
			"totalWorkHours": totalHours,
			"purgedRawCount": purgedCount,
			"closedAt":       nowStr,
		},
	})
}

// ReopenMonth POST /admin-api/attendance/month-close/reopen
func (h *AttendanceUIHandler) ReopenMonth(c *gin.Context) {
	tenantID := getTenantID(c)
	var req struct {
		YearMonth   string `json:"yearMonth"`
		FactoryName string `json:"factoryName"`
		Remark      string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": err.Error(), "data": false})
		return
	}
	factoryName := normalizeMonthCloseFactory(req.FactoryName)
	if factoryName == "" || len(strings.TrimSpace(req.YearMonth)) != 7 {
		c.JSON(http.StatusOK, gin.H{"code": 400, "msg": "参数无效", "data": false})
		return
	}

	trimmedRemark := strings.TrimSpace(req.Remark)
	res, err := h.store.ExecWrite(c.Request.Context(), `
		UPDATE attendance_month_close
		SET status = 0, remark = CASE WHEN ? != '' THEN ? ELSE remark END, update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND factory_name = ? AND year_month = ? AND deleted = 0`,
		trimmedRemark, trimmedRemark, tenantID, factoryName, strings.TrimSpace(req.YearMonth))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"code": 500, "msg": err.Error(), "data": false})
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		c.JSON(http.StatusOK, gin.H{"code": 404, "msg": "未找到对应的月结封档记录", "data": false})
		return
	}

	log.Printf("[Attendance][MonthClose] Reopened %s %s", factoryName, req.YearMonth)
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "已反结账解锁（注意：该月已清理的原始打卡流水无法自动恢复，仅支持手工修正台账）", "data": true})
}
