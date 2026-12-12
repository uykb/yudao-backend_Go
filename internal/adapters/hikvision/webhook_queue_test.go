package hikvision

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestVerifyWebhookToken(t *testing.T) {
	cfgWithToken := &ConfigDTO{VerificationToken: "secret-token-123"}
	cfgNoToken := &ConfigDTO{VerificationToken: ""}

	if !verifyWebhookToken(nil, "") {
		t.Fatal("expected nil config to pass")
	}
	if !verifyWebhookToken(cfgNoToken, "") {
		t.Fatal("expected empty configured token to pass")
	}
	if verifyWebhookToken(cfgWithToken, "") {
		t.Fatal("expected missing header token to be rejected when configured")
	}
	if verifyWebhookToken(cfgWithToken, "wrong-token") {
		t.Fatal("expected mismatched token to be rejected")
	}
	if !verifyWebhookToken(cfgWithToken, " secret-token-123 ") {
		t.Fatal("expected matching token to pass")
	}
}

func TestExtractWebhookDedupKey(t *testing.T) {
	root1 := map[string]interface{}{
		"eventBase": map[string]interface{}{"msgId": "M-1001", "eventId": "E-2002"},
	}
	if got := extractWebhookDedupKey(root1, nil, `{}`); got != "msg:M-1001" {
		t.Fatalf("expected msg:M-1001, got %s", got)
	}

	root2 := map[string]interface{}{
		"eventBase": map[string]interface{}{"eventId": "E-2002"},
	}
	if got := extractWebhookDedupKey(root2, nil, `{}`); got != "evt:E-2002" {
		t.Fatalf("expected evt:E-2002, got %s", got)
	}

	info := map[string]interface{}{"secMsgCode": "SEC-999"}
	if got := extractWebhookDedupKey(map[string]interface{}{}, info, `{}`); got != "sec:SEC-999" {
		t.Fatalf("expected sec:SEC-999, got %s", got)
	}

	hash1 := extractWebhookDedupKey(map[string]interface{}{}, nil, `{"a":1}`)
	hash2 := extractWebhookDedupKey(map[string]interface{}{}, nil, ` {"a":1} `)
	if hash1 != hash2 || len(hash1) != 36 {
		t.Fatalf("expected deterministic sha key, got %s vs %s", hash1, hash2)
	}
}

func TestValidateEventTimestamp(t *testing.T) {
	now := time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)

	// Valid recent event (2 minutes ago)
	okRoot := map[string]interface{}{
		"eventBase": map[string]interface{}{"createTime": float64(now.Add(-2 * time.Minute).UnixMilli())},
	}
	if !validateEventTimestamp(okRoot, now) {
		t.Fatal("expected recent event timestamp to pass")
	}

	// Valid offline flush (2 days ago)
	offlineRoot := map[string]interface{}{
		"eventBase": map[string]interface{}{"createTime": float64(now.Add(-48 * time.Hour).UnixMilli())},
	}
	if !validateEventTimestamp(offlineRoot, now) {
		t.Fatal("expected 2-day offline flush to pass")
	}

	// Invalid future event (30 minutes ahead)
	futureRoot := map[string]interface{}{
		"eventBase": map[string]interface{}{"createTime": float64(now.Add(30 * time.Minute).UnixMilli())},
	}
	if validateEventTimestamp(futureRoot, now) {
		t.Fatal("expected 30m future event to be rejected")
	}

	// Invalid ancient replay (10 days old)
	oldRoot := map[string]interface{}{
		"eventBase": map[string]interface{}{"createTime": float64(now.Add(-10 * 24 * time.Hour).UnixMilli())},
	}
	if validateEventTimestamp(oldRoot, now) {
		t.Fatal("expected 10-day old replay event to be rejected")
	}
}

func TestRecalcDebouncer_MergesAndFlushesOnCancel(t *testing.T) {
	d := newRecalcDebouncer(50 * time.Millisecond)
	day1 := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

	// Two punches for the same employee merge into a single job spanning [day1, day2].
	d.Add(recalcJob{TenantID: 1, FactoryName: "新和厂区", EmployeeNo: "x1001", StartDate: day2, EndDate: day2})
	d.Add(recalcJob{TenantID: 1, FactoryName: "新和厂区", EmployeeNo: "x1001", StartDate: day1, EndDate: day2})

	jobs := d.Drain()
	if len(jobs) != 1 {
		t.Fatalf("expected 1 merged job, got %d", len(jobs))
	}
	if !jobs[0].StartDate.Equal(day1) || !jobs[0].EndDate.Equal(day2) {
		t.Fatalf("expected merged range [%v, %v], got [%v, %v]", day1, day2, jobs[0].StartDate, jobs[0].EndDate)
	}

	// Graceful cancel flushes pending jobs.
	ctx, cancel := context.WithCancel(context.Background())
	var executed int32
	done := make(chan struct{})
	go func() {
		d.Run(ctx, func(_ context.Context, _ recalcJob) {
			atomic.AddInt32(&executed, 1)
		})
		close(done)
	}()

	d.Add(recalcJob{TenantID: 1, FactoryName: "新和厂区", EmployeeNo: "x1002", StartDate: day2, EndDate: day2})
	cancel()
	<-done

	if atomic.LoadInt32(&executed) != 1 {
		t.Fatalf("expected 1 job flushed on cancel, got %d", executed)
	}
}
