package hikvision

import (
	"testing"
	"time"
)

func TestComputeAutoOffset_DeadbandAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)

	// 1. Normal network latency (+2s, +6s, +7s) stays at 0 after subtracting 3s relay baseline.
	hist, offset, changed := computeAutoOffset(nil, 0, 2, now)
	if changed || offset != 0 {
		t.Fatalf("expected no change within deadband, got offset=%d changed=%v", offset, changed)
	}
	hist, offset, changed = computeAutoOffset(hist, 0, 7, now.Add(time.Minute))
	if changed || offset != 0 {
		t.Fatalf("expected 7s relay latency (net +4s) to stay at 0, got offset=%d changed=%v", offset, changed)
	}

	// 2. Single deadband hit when currentOffset != 0 does not reset immediately.
	hist, offset, changed = computeAutoOffset(nil, -60, 4, now)
	if changed || offset != -60 {
		t.Fatalf("expected single deadband hit to keep offset=-60, got offset=%d changed=%v", offset, changed)
	}

	// 3. Second consecutive deadband hit resets offset to 0 (device manually recalibrated).
	_, offset, changed = computeAutoOffset(hist, -60, 3, now.Add(time.Minute))
	if !changed || offset != 0 {
		t.Fatalf("expected recovery to offset=0 after 2 deadband hits, got offset=%d changed=%v", offset, changed)
	}
}

func TestComputeAutoOffset_FastDeviceImmediate(t *testing.T) {
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)

	// Device clock is ahead (rawPunchTime > receivedAt -> delta = -90, netOffset = -93).
	_, offset, changed := computeAutoOffset(nil, 0, -90, now)
	if !changed || offset != -93 {
		t.Fatalf("expected immediate calibration to -93s for fast device, got offset=%d changed=%v", offset, changed)
	}
}

func TestComputeAutoOffset_SlowDeviceSlidingWindow(t *testing.T) {
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)

	// 1st slow sample (+92s) could be a one-off network hiccup: wait for 2nd sample.
	hist, offset, changed := computeAutoOffset(nil, 0, 92, now)
	if changed || offset != 0 {
		t.Fatalf("expected single slow sample to wait, got offset=%d changed=%v", offset, changed)
	}

	// 2nd slow sample (+105s, e.g. 90s clock drift + 15s network lag): min is 92 -> 92 - 3 = 89.
	hist, offset, changed = computeAutoOffset(hist, 0, 105, now.Add(2*time.Minute))
	if !changed || offset != 89 {
		t.Fatalf("expected offset=89 from min(92, 105)-3, got offset=%d changed=%v", offset, changed)
	}

	// 3rd slow sample (+91s): min is 91 -> 91 - 3 = 88.
	_, offset, changed = computeAutoOffset(hist, offset, 91, now.Add(4*time.Minute))
	if !changed || offset != 88 {
		t.Fatalf("expected offset=88 from min(92, 105, 91)-3, got offset=%d changed=%v", offset, changed)
	}
}

func TestComputeAutoOffset_OfflineFlushIgnored(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	// Offline flush 2 hours later (delta = +7200s) must NOT overwrite existing offset (-45s).
	_, offset, changed := computeAutoOffset(nil, -45, 7200, now)
	if changed || offset != -45 {
		t.Fatalf("expected offline flush to preserve offset=-45, got offset=%d changed=%v", offset, changed)
	}
}

func TestCalibrationTracker_IsolatedPerDevice(t *testing.T) {
	tracker := newCalibrationTracker()
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)

	// Device A is fast (-75s, netOffset = -78s).
	offA, updA := tracker.recordAndEvaluate(calibrationDeviceKey(1, "DEV_A", 1), 0, -75, now)
	if !updA || offA != -78 {
		t.Fatalf("expected DEV_A offset=-78, got %d (upd=%v)", offA, updA)
	}

	// Device B is accurate (+1s).
	offB, updB := tracker.recordAndEvaluate(calibrationDeviceKey(1, "DEV_B", 1), 0, 1, now)
	if updB || offB != 0 {
		t.Fatalf("expected DEV_B offset=0, got %d (upd=%v)", offB, updB)
	}
}
