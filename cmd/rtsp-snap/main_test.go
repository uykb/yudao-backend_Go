package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestValidateRTSPURL(t *testing.T) {
	const allowed = "192.168.7.250:554"
	valid := []string{
		"rtsp://192.168.7.250:554/openUrl/zaF10kw",
		"RTSP://192.168.7.250:554/openUrl/ze1VM40?token=abc",
	}
	for _, u := range valid {
		if err := validateRTSPURL(u, allowed); err != nil {
			t.Fatalf("expected valid URL %q, got error: %v", u, err)
		}
	}

	invalid := []string{
		"",
		"http://192.168.7.250:554/openUrl/abc",
		"rtsp://192.168.7.251:554/openUrl/abc",
		"rtsp://192.168.7.250:8554/openUrl/abc",
		"rtsp://admin:pass@192.168.7.250:554/openUrl/abc",
		"rtsp://192.168.7.250:554/other/abc",
		"rtsp://192.168.7.250:554/openUrl/",
		"rtsp://192.168.7.250:554/openUrl/../secret",
		"rtsp://192.168.7.250:554/openUrl/abc def",
		"rtsp://192.168.7.250:554/openUrl/abc\n-i",
		"-rtsp://192.168.7.250:554/openUrl/abc",
	}
	for _, u := range invalid {
		if err := validateRTSPURL(u, allowed); err == nil {
			t.Fatalf("expected invalid URL %q to fail validation", u)
		}
	}
}

func TestSnapServerHandlers(t *testing.T) {
	srv := newSnapServer(config{
		token:          "unit-test-token",
		allowedHost:    "192.168.7.250:554",
		ffmpegBin:      "ffmpeg",
		timeoutSec:     5,
		maxQueue:       2,
		defaultQuality: 4,
	})
	h := srv.routes()

	// Health endpoint
	wHealth := httptest.NewRecorder()
	h.ServeHTTP(wHealth, httptest.NewRequest(http.MethodGet, "/_snap/health", nil))
	if wHealth.Code != http.StatusOK || wHealth.Body.String() != `{"ok":true}` {
		t.Fatalf("unexpected health response: code=%d body=%s", wHealth.Code, wHealth.Body.String())
	}

	// Missing token -> 401
	wNoTok := httptest.NewRecorder()
	h.ServeHTTP(wNoTok, httptest.NewRequest(http.MethodPost, "/_snap", bytes.NewBufferString(`{"rtspUrl":"rtsp://192.168.7.250:554/openUrl/abc"}`)))
	if wNoTok.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", wNoTok.Code)
	}

	// Wrong token -> 401
	reqWrong := httptest.NewRequest(http.MethodPost, "/_snap", bytes.NewBufferString(`{"rtspUrl":"rtsp://192.168.7.250:554/openUrl/abc"}`))
	reqWrong.Header.Set("X-Snap-Token", "wrong")
	wWrong := httptest.NewRecorder()
	h.ServeHTTP(wWrong, reqWrong)
	if wWrong.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", wWrong.Code)
	}

	// Valid token + invalid URL -> 400
	reqBad := httptest.NewRequest(http.MethodPost, "/_snap", bytes.NewBufferString(`{"rtspUrl":"rtsp://10.0.0.1:554/openUrl/abc"}`))
	reqBad.Header.Set("X-Snap-Token", "unit-test-token")
	wBad := httptest.NewRecorder()
	h.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 with disallowed host, got %d", wBad.Code)
	}
}
