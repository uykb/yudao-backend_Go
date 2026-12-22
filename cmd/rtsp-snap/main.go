package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	maxBodyBytes   = 4096
	maxJPEGBytes   = 5 << 20 // 5 MiB
	minJPEGBytes   = 4096    // Reject corrupted mid-GOP grey frames (< 4 KiB)
	maxStderrBytes = 4096
)

type config struct {
	listenAddr     string
	token          string
	allowedHost    string
	ffmpegBin      string
	timeoutSec     int
	maxQueue       int
	defaultQuality int
}

type snapServer struct {
	cfg      config
	sem      chan struct{}
	inFlight atomic.Int32
	relay    *isapiRelay
	aotou    *aotouProxy
}

type snapRequest struct {
	RTSPURL string `json:"rtspUrl"`
	Quality int    `json:"quality"`
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() >= b.max {
		return len(p), nil
	}
	rem := b.max - b.buf.Len()
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) String() string {
	return strings.TrimSpace(b.buf.String())
}

func validateRTSPURL(raw, allowedHost string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("rtspUrl is required")
	}
	if len(trimmed) > 512 {
		return errors.New("rtspUrl too long")
	}
	if strings.HasPrefix(trimmed, "-") {
		return errors.New("rtspUrl must not start with '-'")
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c <= 0x20 || c == 0x7f {
			return errors.New("rtspUrl contains forbidden whitespace or control characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return errors.New("invalid rtspUrl format")
	}
	if !strings.EqualFold(u.Scheme, "rtsp") {
		return errors.New("only rtsp scheme is allowed")
	}
	if u.User != nil {
		return errors.New("userinfo in rtspUrl is not allowed")
	}
	if !strings.EqualFold(u.Host, strings.TrimSpace(allowedHost)) {
		return errors.New("rtspUrl host is not allowed")
	}
	if !strings.HasPrefix(u.Path, "/openUrl/") || len(u.Path) <= len("/openUrl/") {
		return errors.New("rtspUrl path must start with /openUrl/")
	}
	if strings.Contains(u.Path, "..") {
		return errors.New("path traversal is not allowed")
	}
	return nil
}

func envInt(key string, def, minV, maxV int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	if n < minV {
		return minV
	}
	if n > maxV {
		return maxV
	}
	return n
}

func newSnapServer(cfg config) *snapServer {
	return &snapServer{
		cfg: cfg,
		sem: make(chan struct{}, 1),
	}
}

func (s *snapServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/_snap/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(struct {
			OK                 bool  `json:"ok"`
			SnapInFlight       int32 `json:"snapInFlight"`
			AotouActiveStreams int32 `json:"aotouActiveStreams"`
			AotouMaxStreams    int32 `json:"aotouMaxStreams"`
		}{
			OK:                 true,
			SnapInFlight:       s.inFlight.Load(),
			AotouActiveStreams: s.aotou.activeStreamCount(),
			AotouMaxStreams:    s.aotou.maxStreamCount(),
		})
	})
	mux.HandleFunc("/_snap", s.handleSnap)
	mux.HandleFunc("/isapi-event", s.handleISAPIEvent)
	mux.HandleFunc("/isapi-event/", s.handleISAPIEvent)
	mux.HandleFunc("/_at/", s.aotou.handleAotouAPI)
	mux.HandleFunc("/at-media/", s.aotou.handleAotouMedia)
	return mux
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":    false,
		"error": msg,
	})
}

func (s *snapServer) handleSnap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	gotTok := strings.TrimSpace(r.Header.Get("X-Snap-Token"))
	if len(gotTok) != len(s.cfg.token) || subtle.ConstantTimeCompare([]byte(gotTok), []byte(s.cfg.token)) != 1 {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req snapRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if err := validateRTSPURL(req.RTSPURL, s.cfg.allowedHost); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	q := req.Quality
	if q == 0 {
		q = s.cfg.defaultQuality
	}
	if q < 2 {
		q = 2
	} else if q > 10 {
		q = 10
	}

	cur := s.inFlight.Add(1)
	defer s.inFlight.Add(-1)
	if int(cur) > s.cfg.maxQueue {
		writeJSONError(w, http.StatusTooManyRequests, "snapshot queue full")
		return
	}

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-r.Context().Done():
		writeJSONError(w, http.StatusRequestTimeout, "request cancelled while queued")
		return
	}

	start := time.Now()
	jpegBytes, err := s.captureFrame(r.Context(), strings.TrimSpace(req.RTSPURL), q)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(jpegBytes)))
	w.Header().Set("X-Snap-Latency-Ms", strconv.FormatInt(latencyMs, 10))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(jpegBytes)
}

func (s *snapServer) captureFrame(parentCtx context.Context, rtspURL string, quality int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parentCtx, time.Duration(s.cfg.timeoutSec)*time.Second)
	defer cancel()

	args := []string{
		"-n", "10",
		s.cfg.ffmpegBin,
		"-hide_banner",
		"-loglevel", "error",
		"-rtsp_transport", "tcp",
		"-fflags", "+discardcorrupt",
		"-skip_frame", "nokey",
		"-i", rtspURL,
		"-frames:v", "1",
		"-q:v", strconv.Itoa(quality),
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"pipe:1",
	}

	cmd := exec.CommandContext(ctx, "nice", args...)
	setProcGroup(cmd)
	stderrBuf := &limitedBuffer{max: maxStderrBytes}
	cmd.Stderr = stderrBuf

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("open ffmpeg stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start ffmpeg: %w", err)
	}

	doneKill := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killProcGroup(cmd)
		case <-doneKill:
		}
	}()

	data, readErr := io.ReadAll(io.LimitReader(stdout, maxJPEGBytes+1))
	waitErr := cmd.Wait()
	close(doneKill)

	if len(data) > maxJPEGBytes {
		return nil, errors.New("captured jpeg exceeds 5 MiB limit")
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("ffmpeg timeout after %ds", s.cfg.timeoutSec)
	}
	if readErr != nil {
		return nil, fmt.Errorf("read ffmpeg output: %w", readErr)
	}
	if waitErr != nil {
		if msg := stderrBuf.String(); msg != "" {
			return nil, fmt.Errorf("ffmpeg failed: %s", msg)
		}
		return nil, fmt.Errorf("ffmpeg failed: %w", waitErr)
	}
	if len(data) < minJPEGBytes || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return nil, errors.New("ffmpeg output is not a valid jpeg frame")
	}
	return data, nil
}

func main() {
	token := strings.TrimSpace(os.Getenv("SNAP_TOKEN"))
	if token == "" {
		log.Fatal("SNAP_TOKEN is required")
	}
	listen := strings.TrimSpace(os.Getenv("SNAP_LISTEN_ADDR"))
	if listen == "" {
		listen = "127.0.0.1:18085"
	}
	allowedHost := strings.TrimSpace(os.Getenv("SNAP_ALLOWED_HOST"))
	if allowedHost == "" {
		allowedHost = "192.168.7.250:554"
	}
	ffmpegBin := strings.TrimSpace(os.Getenv("SNAP_FFMPEG_BIN"))
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	cfg := config{
		listenAddr:     listen,
		token:          token,
		allowedHost:    allowedHost,
		ffmpegBin:      ffmpegBin,
		timeoutSec:     envInt("SNAP_TIMEOUT_SEC", 10, 3, 15),
		maxQueue:       envInt("SNAP_MAX_QUEUE", 4, 1, 8),
		defaultQuality: envInt("SNAP_DEFAULT_QUALITY", 3, 2, 10),
	}
	snapSrv := newSnapServer(cfg)
	snapSrv.relay = newISAPIRelayFromEnv()
	snapSrv.aotou = newAotouProxyFromEnv()
	srv := &http.Server{
		Addr:              cfg.listenAddr,
		Handler:           snapSrv.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      0, // Allow long-lived WS/fMP4 media streams
		IdleTimeout:       120 * time.Second,
	}
	aotouReady := snapSrv.aotou != nil && snapSrv.aotou.mediaSignSecret != ""
	log.Printf("yw-rtsp-snap listening on %s (allowed=%s, timeout=%ds, maxQueue=%d, isapiRelay=%v, mappedCams=%d, aotouProxy=%v)",
		cfg.listenAddr, cfg.allowedHost, cfg.timeoutSec, cfg.maxQueue, snapSrv.relay.forwardURL != "", len(snapSrv.relay.cameraMap), aotouReady)
	log.Fatal(srv.ListenAndServe())
}
