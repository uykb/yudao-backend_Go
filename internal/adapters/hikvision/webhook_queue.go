package hikvision

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"yw-attendance-engine/internal/domain/attendance"
)

const (
	webhookDedupKeyPrefix  = "attendance:hik:dedup:"
	webhookQueueCapacity   = 8192
	webhookWorkerCount     = 2
	webhookDedupTTL        = 24 * time.Hour
	webhookMaxFutureDrift  = 15 * time.Minute
	webhookMaxPastAge      = 7 * 24 * time.Hour
	recalcDebounceInterval = 3 * time.Second
)

type webhookQueueItem struct {
	TenantID          int64  `json:"tenantId"`
	VerificationToken string `json:"verificationToken"`
	RawBody           string `json:"rawBody"`
	ReceivedAtMs      int64  `json:"receivedAtMs"`
}

type recalcJob struct {
	TenantID    int64
	FactoryName string
	EmployeeNo  string
	StartDate   time.Time
	EndDate     time.Time
}

type recalcDebouncer struct {
	mu       sync.Mutex
	pending  map[string]recalcJob
	interval time.Duration
}

func newRecalcDebouncer(interval time.Duration) *recalcDebouncer {
	if interval <= 0 {
		interval = recalcDebounceInterval
	}
	return &recalcDebouncer{
		pending:  make(map[string]recalcJob),
		interval: interval,
	}
}

func (d *recalcDebouncer) Add(job recalcJob) {
	if strings.TrimSpace(job.EmployeeNo) == "" {
		return
	}
	key := fmt.Sprintf("%d|%s|%s", job.TenantID, job.FactoryName, job.EmployeeNo)
	d.mu.Lock()
	defer d.mu.Unlock()

	if existing, ok := d.pending[key]; ok {
		if job.StartDate.Before(existing.StartDate) {
			existing.StartDate = job.StartDate
		}
		if job.EndDate.After(existing.EndDate) {
			existing.EndDate = job.EndDate
		}
		d.pending[key] = existing
		return
	}
	d.pending[key] = job
}

func (d *recalcDebouncer) Drain() []recalcJob {
	d.mu.Lock()
	defer d.mu.Unlock()

	if len(d.pending) == 0 {
		return nil
	}
	jobs := make([]recalcJob, 0, len(d.pending))
	for _, job := range d.pending {
		jobs = append(jobs, job)
	}
	d.pending = make(map[string]recalcJob)
	return jobs
}

func (d *recalcDebouncer) Run(ctx context.Context, handler func(context.Context, recalcJob)) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[Hikvision][Debouncer] Panic recovered: %v", r)
		}
	}()
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			for _, job := range d.Drain() {
				handler(flushCtx, job)
			}
			cancel()
			return
		case <-ticker.C:
			for _, job := range d.Drain() {
				handler(ctx, job)
			}
		}
	}
}

// verifyWebhookToken enforces Verification-Token when configured for the factory.
// Rejects missing or mismatched tokens using constant-time comparison.
func verifyWebhookToken(cfg *ConfigDTO, headerToken string) bool {
	if cfg == nil {
		return true
	}
	expected := strings.TrimSpace(cfg.VerificationToken)
	if expected == "" {
		return true
	}
	actual := strings.TrimSpace(headerToken)
	if actual == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) == 1
}

func extractWebhookDedupKey(root, eventInfo map[string]interface{}, rawBody string) string {
	if eb := parseJSONMap(root["eventBase"]); eb != nil {
		if msgID := strings.TrimSpace(getString(eb, "msgId")); msgID != "" {
			return "msg:" + msgID
		}
		if eventID := strings.TrimSpace(getString(eb, "eventId")); eventID != "" {
			return "evt:" + eventID
		}
	}
	if eventInfo != nil {
		if secCode := strings.TrimSpace(getString(eventInfo, "secMsgCode")); secCode != "" {
			return "sec:" + secCode
		}
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawBody)))
	return "sha:" + hex.EncodeToString(sum[:16])
}

func validateEventTimestamp(root map[string]interface{}, receivedAt time.Time) bool {
	eb := parseJSONMap(root["eventBase"])
	if eb == nil {
		return true
	}
	ms := getInt64(eb, "createTime")
	if ms <= 0 {
		return true
	}
	eventTime := time.UnixMilli(ms)
	if eventTime.After(receivedAt.Add(webhookMaxFutureDrift)) {
		return false
	}
	if eventTime.Before(receivedAt.Add(-webhookMaxPastAge)) {
		return false
	}
	return true
}

// isReplayEvent checks HotCache in-memory SETNX for 24h replay/duplicate suppression (zero disk I/O).
func (s *Service) isReplayEvent(_ context.Context, tenantID int64, eventKey string) bool {
	if s.cache == nil || strings.TrimSpace(eventKey) == "" {
		return false
	}
	cacheKey := fmt.Sprintf("%s%d:%s", webhookDedupKeyPrefix, tenantID, eventKey)
	return !s.cache.SetNXMemory(cacheKey, "1", webhookDedupTTL)
}

// EnqueueHikPush pushes a webhook payload onto the 8192-capacity buffered channel for peak shaving.
func (s *Service) EnqueueHikPush(_ context.Context, tenantID int64, verificationToken, rawBody string, receivedAt time.Time) {
	if strings.TrimSpace(rawBody) == "" {
		return
	}
	if receivedAt.IsZero() {
		receivedAt = time.Now().In(s.loc)
	}
	item := webhookQueueItem{
		TenantID:          tenantID,
		VerificationToken: verificationToken,
		RawBody:           rawBody,
		ReceivedAtMs:      receivedAt.UnixMilli(),
	}

	s.queueMu.RLock()
	defer s.queueMu.RUnlock()
	if s.queueClosed || s.queueCh == nil {
		log.Printf("[Hikvision][Queue] Queue is closed, dropping incoming webhook payload")
		return
	}
	select {
	case s.queueCh <- item:
		return
	default:
		log.Printf("[Hikvision][Queue] Channel saturated (%d), dropping overflow webhook payload (cloud pull will compensate)", cap(s.queueCh))
		return
	}
}

func (s *Service) startWebhookWorkers(_ context.Context) {
	if s.debouncer != nil {
		debCtx, debCancel := context.WithCancel(context.Background())
		s.queueMu.Lock()
		s.debouncerCancel = debCancel
		s.queueMu.Unlock()
		s.debouncerWG.Add(1)
		go func() {
			defer s.debouncerWG.Done()
			s.debouncer.Run(debCtx, s.executeRecalcJob)
		}()
	}
	for i := 0; i < webhookWorkerCount; i++ {
		workerID := i + 1
		s.workerWG.Add(1)
		go s.runWebhookWorker(workerID)
	}
	log.Printf("[Hikvision][Queue] Started %d async webhook workers (cap=%d) + %v recalc debouncer",
		webhookWorkerCount, cap(s.queueCh), recalcDebounceInterval)
}

func (s *Service) runWebhookWorker(workerID int) {
	defer s.workerWG.Done()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[Hikvision][Queue][W%d] Panic recovered: %v", workerID, r)
		}
	}()
	for item := range s.queueCh {
		receivedAt := time.UnixMilli(item.ReceivedAtMs).In(s.loc)
		procCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		s.ReceiveHikPush(procCtx, item.TenantID, item.VerificationToken, item.RawBody, receivedAt)
		cancel()
	}
	log.Printf("[Hikvision][Queue][W%d] Drained and stopped cleanly", workerID)
}

// Shutdown closes the 8192 webhook channel, drains workers first, then flushes the debouncer cleanly.
func (s *Service) Shutdown(ctx context.Context) error {
	s.queueMu.Lock()
	if !s.queueClosed {
		s.queueClosed = true
		close(s.queueCh)
	}
	debCancel := s.debouncerCancel
	s.queueMu.Unlock()

	workersDone := make(chan struct{})
	go func() {
		s.workerWG.Wait()
		close(workersDone)
	}()

	select {
	case <-workersDone:
	case <-ctx.Done():
		if debCancel != nil {
			debCancel()
		}
		return ctx.Err()
	}

	if debCancel != nil {
		debCancel()
	}
	debDone := make(chan struct{})
	go func() {
		s.debouncerWG.Wait()
		close(debDone)
	}()

	select {
	case <-debDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) scheduleEmployeeRecalc(tenantID int64, factoryName, empNo string, punchTime time.Time) {
	if empNo == "" || s.useCase == nil {
		return
	}
	d := time.Date(punchTime.Year(), punchTime.Month(), punchTime.Day(), 0, 0, 0, 0, s.loc)
	startD := d
	// Morning punches before 11:00 may close previous day's night shift.
	if punchTime.Hour() < 11 {
		startD = d.AddDate(0, 0, -1)
	}
	job := recalcJob{
		TenantID:    tenantID,
		FactoryName: factoryName,
		EmployeeNo:  empNo,
		StartDate:   startD,
		EndDate:     d,
	}
	if s.debouncer != nil {
		s.debouncer.Add(job)
		return
	}
	s.executeRecalcJob(context.Background(), job)
}

func (s *Service) executeRecalcJob(ctx context.Context, job recalcJob) {
	if s.useCase == nil {
		return
	}
	if _, err := s.useCase.Recalculate(ctx, attendance.RecalculateRequest{
		TenantID:    job.TenantID,
		StartDate:   job.StartDate,
		EndDate:     job.EndDate,
		EmployeeNo:  job.EmployeeNo,
		FactoryName: job.FactoryName,
	}); err == nil {
		s.markRawProcessed(ctx, job.TenantID, job.StartDate, job.EndDate.AddDate(0, 0, 1), job.EmployeeNo, job.FactoryName)
	}
}
