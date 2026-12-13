package hikvision

import (
	"context"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"yw-attendance-engine/internal/domain/attendance"
)

const (
	CalibrationModeAuto   = "AUTO"
	CalibrationModeManual = "MANUAL"
	CalibrationModeNone   = "NONE"

	calibrationDeadbandSec         = 5
	calibrationMaxValidDeltaSec    = 600
	calibrationWindowSize          = 5
	calibrationMinSlowSamples      = 2
	calibrationNetworkAllowanceSec = 3
	calibrationSampleTTL           = 24 * time.Hour
)

type calibrationSample struct {
	delta      int
	observedAt time.Time
}

type calibrationTracker struct {
	mu      sync.Mutex
	samples map[string][]calibrationSample
}

func newCalibrationTracker() *calibrationTracker {
	return &calibrationTracker{
		samples: make(map[string][]calibrationSample),
	}
}

func calibrationDeviceKey(tenantID int64, deviceSN string, channelNo int) string {
	return fmt.Sprintf("%d:%s:%d", tenantID, strings.TrimSpace(deviceSN), channelNo)
}

func normalizeCalibrationMode(mode string) string {
	switch strings.ToUpper(strings.TrimSpace(mode)) {
	case CalibrationModeManual:
		return CalibrationModeManual
	case CalibrationModeNone, "DISABLED":
		return CalibrationModeNone
	default:
		return CalibrationModeAuto
	}
}

func (t *calibrationTracker) recordAndEvaluate(key string, currentOffset, delta int, now time.Time) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	updated, newOffset, shouldUpdate := computeAutoOffset(t.samples[key], currentOffset, delta, now)
	t.samples[key] = updated
	return newOffset, shouldUpdate
}

// computeAutoOffset evaluates recent webhook (receivedAt - rawPunchTime) deltas for a single device.
// It filters out normal network jitter (|delta| <= 5s) and offline cached flushes (|delta| > 600s).
func computeAutoOffset(
	history []calibrationSample,
	currentOffset int,
	delta int,
	now time.Time,
) ([]calibrationSample, int, bool) {
	cutoff := now.Add(-calibrationSampleTTL)
	pruned := make([]calibrationSample, 0, len(history)+1)
	for _, s := range history {
		if !s.observedAt.Before(cutoff) {
			pruned = append(pruned, s)
		}
	}

	// Ignore offline cached flushes or extreme outliers so they do not corrupt the device's clock offset.
	if delta < -calibrationMaxValidDeltaSec || delta > calibrationMaxValidDeltaSec {
		return pruned, currentOffset, false
	}

	pruned = append(pruned, calibrationSample{delta: delta, observedAt: now})
	if len(pruned) > calibrationWindowSize {
		pruned = pruned[len(pruned)-calibrationWindowSize:]
	}

	// Subtract typical cloud webhook relay latency (3s) before evaluating the +/-5s deadband.
	// Note: a slightly ahead device (delta in [-5, 0)) stays in the deadband instead of over-correcting via -3s relay baseline.
	netOffset := delta - calibrationNetworkAllowanceSec
	if (delta >= -calibrationDeadbandSec && netOffset <= calibrationDeadbandSec) ||
		(netOffset >= -calibrationDeadbandSec && netOffset <= calibrationDeadbandSec) {
		if currentOffset != 0 && len(pruned) >= 2 {
			prevDelta := pruned[len(pruned)-2].delta
			prevNet := prevDelta - calibrationNetworkAllowanceSec
			if (prevDelta >= -calibrationDeadbandSec && prevNet <= calibrationDeadbandSec) ||
				(prevNet >= -calibrationDeadbandSec && prevNet <= calibrationDeadbandSec) {
				return pruned, 0, true
			}
		}
		return pruned, currentOffset, false
	}

	// Device clock genuinely ahead of NTP server time (delta < -5s): physical punch cannot occur in the future.
	if delta < -calibrationDeadbandSec {
		candidate := netOffset
		if candidate > 0 {
			candidate = 0
		}
		if candidate == currentOffset {
			return pruned, currentOffset, false
		}
		return pruned, candidate, true
	}

	// Device clock appears behind server time: take the minimum positive netOffset across recent samples
	// because network transit delay only inflates delta positively.
	minSlowNet := math.MaxInt32
	slowCount := 0
	for _, s := range pruned {
		sn := s.delta - calibrationNetworkAllowanceSec
		if sn > calibrationDeadbandSec {
			slowCount++
			if sn < minSlowNet {
				minSlowNet = sn
			}
		}
	}
	if slowCount < calibrationMinSlowSamples {
		return pruned, currentOffset, false
	}

	candidate := minSlowNet
	if candidate < 0 {
		candidate = 0
	}
	if candidate == currentOffset {
		return pruned, currentOffset, false
	}
	return pruned, candidate, true
}

func (s *Service) ensureCalibrationSchema() {
	if s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cols := []struct{ table, col, def string }{
		{"attendance_device", "calibration_mode", "TEXT NOT NULL DEFAULT 'AUTO'"},
		{"attendance_device", "time_offset_seconds", "INTEGER NOT NULL DEFAULT 0"},
		{"attendance_device", "observed_offset_seconds", "INTEGER NOT NULL DEFAULT 0"},
		{"attendance_device", "last_calibrated_at", "TEXT"},
		{"attendance_raw_record", "raw_punch_time", "TEXT"},
		{"attendance_raw_record", "calibration_offset_seconds", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, c := range cols {
		if err := s.store.EnsureColumn(ctx, c.table, c.col, c.def); err != nil {
			log.Printf("[Hikvision][Calibration] Schema migration warning (%s.%s): %v", c.table, c.col, err)
		}
	}
}

func isVirtualDeviceSN(deviceSN string) bool {
	sn := strings.TrimSpace(deviceSN)
	return sn == "" || sn == "HIK_OPEN_API" || sn == "HIK_CLOUD_SYNC" || sn == "HIK_DEFAULT_GATE"
}

func (s *Service) getDeviceCalibrationConfig(ctx context.Context, tenantID int64, deviceSN string, channelNo int) (string, int) {
	if s.store == nil || isVirtualDeviceSN(deviceSN) {
		return CalibrationModeAuto, 0
	}
	if channelNo <= 0 {
		channelNo = 1
	}
	var mode string
	var offsetSec int
	err := s.store.ReadDB.QueryRowContext(ctx, `
		SELECT COALESCE(calibration_mode, 'AUTO'), COALESCE(time_offset_seconds, 0)
		FROM attendance_device
		WHERE tenant_id = ? AND device_sn = ? AND channel_no = ? AND deleted = 0
		LIMIT 1`, tenantID, deviceSN, channelNo).Scan(&mode, &offsetSec)
	if err != nil {
		return CalibrationModeAuto, 0
	}
	return normalizeCalibrationMode(mode), offsetSec
}

// resolveWebhookCalibration updates device clock observations from webhook arrival time
// and returns (calibratedPunchTime, appliedOffsetSeconds).
func (s *Service) resolveWebhookCalibration(
	ctx context.Context,
	tenantID int64,
	deviceSN string,
	channelNo int,
	rawPunchTime time.Time,
	receivedAt time.Time,
) (time.Time, int) {
	if isVirtualDeviceSN(deviceSN) {
		return rawPunchTime, 0
	}
	if channelNo <= 0 {
		channelNo = 1
	}
	if receivedAt.IsZero() {
		receivedAt = time.Now().In(s.loc)
	}

	mode, dbOffset := s.getDeviceCalibrationConfig(ctx, tenantID, deviceSN, channelNo)
	delta := int(math.Round(receivedAt.Sub(rawPunchTime).Seconds()))

	var appliedOffset int
	switch mode {
	case CalibrationModeNone:
		appliedOffset = 0
	case CalibrationModeManual:
		appliedOffset = dbOffset
	default: // AUTO
		if s.calibrator != nil {
			key := calibrationDeviceKey(tenantID, deviceSN, channelNo)
			newOffset, shouldUpdate := s.calibrator.recordAndEvaluate(key, dbOffset, delta, receivedAt)
			appliedOffset = newOffset
			if shouldUpdate && s.store != nil {
				_, _ = s.store.ExecWrite(ctx, `
					UPDATE attendance_device
					SET time_offset_seconds = ?, observed_offset_seconds = ?,
					    last_calibrated_at = ?, update_time = datetime('now', '+8 hours')
					WHERE tenant_id = ? AND device_sn = ? AND channel_no = ? AND deleted = 0`,
					newOffset, delta, receivedAt.In(s.loc).Format("2006-01-02 15:04:05"),
					tenantID, deviceSN, channelNo)
				log.Printf("[Hikvision][Calibration] Auto-updated device=%s offset: %ds -> %ds (delta=%ds)",
					deviceSN, dbOffset, newOffset, delta)
			}
		} else {
			appliedOffset = dbOffset
		}
	}

	if s.store != nil && delta >= -calibrationMaxValidDeltaSec && delta <= calibrationMaxValidDeltaSec {
		_, _ = s.store.ExecWrite(ctx, `
			UPDATE attendance_device
			SET observed_offset_seconds = ?, update_time = datetime('now', '+8 hours')
			WHERE tenant_id = ? AND device_sn = ? AND channel_no = ? AND deleted = 0`,
			delta, tenantID, deviceSN, channelNo)
	}

	return rawPunchTime.Add(time.Duration(appliedOffset) * time.Second), appliedOffset
}

func (s *Service) resolveStoredDeviceOffset(ctx context.Context, tenantID int64, deviceSN string, channelNo int) int {
	mode, offsetSec := s.getDeviceCalibrationConfig(ctx, tenantID, deviceSN, channelNo)
	if mode == CalibrationModeNone {
		return 0
	}
	return offsetSec
}

// RecalibrateDeviceRecords reapplies the device's current calibration offset to historical raw records
// in [startDate, endDate] and triggers attendance recalculation.
func (s *Service) RecalibrateDeviceRecords(
	ctx context.Context,
	tenantID int64,
	deviceSN string,
	startDate, endDate time.Time,
) (int64, error) {
	if s.store == nil {
		return 0, fmt.Errorf("database unavailable")
	}
	deviceSN = strings.TrimSpace(deviceSN)
	if deviceSN == "" {
		return 0, fmt.Errorf("deviceSn is required")
	}

	channelNo := 1
	_ = s.store.ReadDB.QueryRowContext(ctx, `
		SELECT COALESCE(channel_no, 1) FROM attendance_device
		WHERE tenant_id = ? AND device_sn = ? AND deleted = 0
		ORDER BY id ASC LIMIT 1`, tenantID, deviceSN).Scan(&channelNo)
	if channelNo <= 0 {
		channelNo = 1
	}
	offsetSec := s.resolveStoredDeviceOffset(ctx, tenantID, deviceSN, channelNo)
	startStr := startDate.In(s.loc).Format("2006-01-02 00:00:00")
	endStr := endDate.In(s.loc).Format("2006-01-02 23:59:59")

	res, err := s.store.ExecWrite(ctx, `
		UPDATE attendance_raw_record
		SET raw_punch_time = COALESCE(raw_punch_time, punch_time),
		    calibration_offset_seconds = ?,
		    punch_time = datetime(COALESCE(raw_punch_time, punch_time), printf('%+d seconds', ?)),
		    update_time = datetime('now', '+8 hours')
		WHERE tenant_id = ? AND device_sn = ? AND deleted = 0
		  AND COALESCE(raw_punch_time, punch_time) >= ?
		  AND COALESCE(raw_punch_time, punch_time) <= ?`,
		offsetSec, offsetSec, tenantID, deviceSN, startStr, endStr)
	if err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()

	if s.useCase != nil && affected > 0 {
		recalcStart := time.Date(startDate.Year(), startDate.Month(), startDate.Day(), 0, 0, 0, 0, s.loc).AddDate(0, 0, -1)
		recalcEnd := time.Date(endDate.Year(), endDate.Month(), endDate.Day(), 0, 0, 0, 0, s.loc)
		_, _ = s.useCase.Recalculate(ctx, attendance.RecalculateRequest{
			TenantID:  tenantID,
			StartDate: recalcStart,
			EndDate:   recalcEnd,
		})
	}
	return affected, nil
}
