package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

func signTestToken(secret, src string, exp int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(src + "|" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestAotouMediaAuthAndAllowlist(t *testing.T) {
	upstreamCalled := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalled = true
		if r.URL.Query().Get("exp") != "" || r.URL.Query().Get("sig") != "" {
			t.Errorf("exp/sig must be stripped before forwarding, got %s", r.URL.RawQuery)
		}
		if r.URL.Path != "/api/stream.mp4" {
			t.Errorf("unexpected upstream path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("fmp4-ok"))
	}))
	defer upstream.Close()

	secret := "test-secret-0123456789"
	now := time.Unix(1700000000, 0)
	p, err := newAotouProxy("", upstream.URL, upstream.URL, secret, defaultAotouCORSOrigins())
	if err != nil {
		t.Fatalf("newAotouProxy failed: %v", err)
	}
	p.nowFn = func() time.Time { return now }

	srv := newSnapServer(config{token: "tok", allowedHost: "192.168.7.250:554", timeoutSec: 5, maxQueue: 1, defaultQuality: 3})
	srv.aotou = p
	h := srv.routes()

	// 1. OPTIONS preflight succeeds without auth & echoes allowed Vercel origin
	req := httptest.NewRequest(http.MethodOptions, "/at-media/api/stream.mp4?src=cam1", nil)
	req.Header.Set("Origin", "https://my-app.vercel.app")
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS expected 204, got %d", rw.Code)
	}
	if got := rw.Header().Get("Access-Control-Allow-Origin"); got != "https://my-app.vercel.app" {
		t.Fatalf("expected CORS origin echoed, got %q", got)
	}

	// 2. Disallowed go2rtc admin path is rejected even with valid sig
	exp := now.Add(5 * time.Minute).Unix()
	sig := signTestToken(secret, "cam1", exp)
	req = httptest.NewRequest(http.MethodGet, "/at-media/api/streams?src=cam1&exp="+strconv.FormatInt(exp, 10)+"&sig="+sig, nil)
	rw = httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for /api/streams, got %d", rw.Code)
	}

	// 3. Unsigned request is rejected
	req = httptest.NewRequest(http.MethodGet, "/at-media/api/stream.mp4?src=cam1", nil)
	rw = httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unsigned, got %d", rw.Code)
	}

	// 4. Expired signature is rejected
	oldExp := now.Add(-1 * time.Second).Unix()
	oldSig := signTestToken(secret, "cam1", oldExp)
	req = httptest.NewRequest(http.MethodGet, "/at-media/api/stream.mp4?src=cam1&exp="+strconv.FormatInt(oldExp, 10)+"&sig="+oldSig, nil)
	rw = httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for expired sig, got %d", rw.Code)
	}

	// 5. Src swap is rejected
	req = httptest.NewRequest(http.MethodGet, "/at-media/api/stream.mp4?src=cam2&exp="+strconv.FormatInt(exp, 10)+"&sig="+sig, nil)
	rw = httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for swapped src, got %d", rw.Code)
	}

	// 6. Valid signed request succeeds and strips exp/sig
	req = httptest.NewRequest(http.MethodGet, "/at-media/api/stream.mp4?src=cam1&exp="+strconv.FormatInt(exp, 10)+"&sig="+sig, nil)
	rw = httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusOK || !upstreamCalled {
		t.Fatalf("expected 200 forwarded, got %d (called=%v)", rw.Code, upstreamCalled)
	}
	if rw.Body.String() != "fmp4-ok" {
		t.Fatalf("unexpected body: %q", rw.Body.String())
	}
}

func TestAotouWSFlvProxyAndCORS(t *testing.T) {
	mediaCalled := false
	mediaUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaCalled = true
		w.WriteHeader(http.StatusTeapot)
	}))
	defer mediaUpstream.Close()

	apiCalled := false
	apiUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalled = true
		if r.URL.Path != "/api/v1/stream/ws-flv" {
			t.Errorf("expected rewritten path /api/v1/stream/ws-flv, got %q", r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "vg-test-key" {
			t.Errorf("expected X-API-Key header injected, got %q", r.Header.Get("X-API-Key"))
		}
		if r.Header.Get("Origin") != "" {
			t.Errorf("expected Origin header stripped, got %q", r.Header.Get("Origin"))
		}
		if r.URL.Query().Get("exp") != "" || r.URL.Query().Get("sig") != "" {
			t.Errorf("exp/sig must be stripped, got %s", r.URL.RawQuery)
		}
		if r.URL.Query().Get("src") != "cam_flv" {
			t.Errorf("expected src=cam_flv, got %s", r.URL.RawQuery)
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ws-flv-ok"))
	}))
	defer apiUpstream.Close()

	secret := "test-secret-0123456789"
	now := time.Unix(1700000000, 0)
	p, err := newAotouProxy("", apiUpstream.URL, mediaUpstream.URL, secret, defaultAotouCORSOrigins())
	if err != nil {
		t.Fatalf("newAotouProxy failed: %v", err)
	}
	p.vgAPIKey = "vg-test-key"
	p.nowFn = func() time.Time { return now }

	srv := newSnapServer(config{token: "tok", allowedHost: "192.168.7.250:554", timeoutSec: 5, maxQueue: 1, defaultQuality: 3})
	srv.aotou = p
	h := srv.routes()

	// 1. OPTIONS preflight echoes https://crm.uykb.eu.org and wildcard *.uykb.eu.org
	for _, origin := range []string{"https://crm.uykb.eu.org", "https://sub.uykb.eu.org"} {
		req := httptest.NewRequest(http.MethodOptions, "/at-media/api/ws-flv?src=cam_flv", nil)
		req.Header.Set("Origin", origin)
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		if rw.Code != http.StatusNoContent {
			t.Fatalf("OPTIONS %s expected 204, got %d", origin, rw.Code)
		}
		if got := rw.Header().Get("Access-Control-Allow-Origin"); got != origin {
			t.Fatalf("expected CORS origin %q echoed, got %q", origin, got)
		}
	}

	// 2. Unsigned /at-media/api/ws-flv returns 403
	req := httptest.NewRequest(http.MethodGet, "/at-media/api/ws-flv?src=cam_flv", nil)
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unsigned ws-flv, got %d", rw.Code)
	}
	if apiCalled || mediaCalled {
		t.Fatalf("upstream must not be called on unsigned request")
	}

	// 3. Valid signed /at-media/api/ws-flv rewrites path, injects X-API-Key, strips Origin/exp/sig, strips upstream wildcard CORS
	exp := now.Add(5 * time.Minute).Unix()
	sig := signTestToken(secret, "cam_flv", exp)
	req = httptest.NewRequest(http.MethodGet, "/at-media/api/ws-flv?src=cam_flv&exp="+strconv.FormatInt(exp, 10)+"&sig="+sig, nil)
	req.Header.Set("Origin", "https://crm.uykb.eu.org")
	rw = httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusOK || !apiCalled || mediaCalled {
		t.Fatalf("expected 200 via apiUpstream only, got %d (api=%v media=%v)", rw.Code, apiCalled, mediaCalled)
	}
	if rw.Body.String() != "ws-flv-ok" {
		t.Fatalf("unexpected body: %q", rw.Body.String())
	}
	if got := rw.Header().Get("Access-Control-Allow-Origin"); got != "https://crm.uykb.eu.org" {
		t.Fatalf("expected upstream wildcard CORS stripped and echoed origin preserved, got %q", got)
	}
}

func TestAotouMaxStreamsGuard(t *testing.T) {
	// Env parsing and clamping
	t.Setenv("AOTOU_MAX_STREAMS", "")
	if got := newAotouProxyFromEnv(); got == nil || got.maxStreamCount() != 16 {
		t.Fatalf("expected default maxStreams=16, got %v", got)
	}
	t.Setenv("AOTOU_MAX_STREAMS", "0")
	if got := newAotouProxyFromEnv(); got == nil || got.maxStreamCount() != 1 {
		t.Fatalf("expected clamped min maxStreams=1, got %v", got.maxStreamCount())
	}
	t.Setenv("AOTOU_MAX_STREAMS", "999")
	if got := newAotouProxyFromEnv(); got == nil || got.maxStreamCount() != 64 {
		t.Fatalf("expected clamped max maxStreams=64, got %v", got.maxStreamCount())
	}
	t.Setenv("AOTOU_MAX_STREAMS", "2")
	if got := newAotouProxyFromEnv(); got == nil || got.maxStreamCount() != 2 {
		t.Fatalf("expected maxStreams=2, got %v", got.maxStreamCount())
	}

	started := make(chan struct{}, 4)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	secret := "limit-test-secret"
	now := time.Unix(1700000000, 0)
	p, err := newAotouProxy("", upstream.URL, upstream.URL, secret, defaultAotouCORSOrigins())
	if err != nil {
		t.Fatalf("newAotouProxy failed: %v", err)
	}
	p.nowFn = func() time.Time { return now }
	p.maxStreams = 2

	srv := newSnapServer(config{token: "tok", allowedHost: "192.168.7.250:554", timeoutSec: 5, maxQueue: 1, defaultQuality: 3})
	srv.aotou = p
	h := srv.routes()

	exp := now.Add(5 * time.Minute).Unix()
	sig := signTestToken(secret, "cam1", exp)
	streamPath := "/at-media/api/stream.mp4?src=cam1&exp=" + strconv.FormatInt(exp, 10) + "&sig=" + sig

	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rw := httptest.NewRecorder()
			h.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, streamPath, nil))
			codes[idx] = rw.Code
		}(i)
	}

	// Wait until both streams are active in upstream
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for active streams")
		}
	}

	// Health endpoint reflects live stream telemetry
	rwHealth := httptest.NewRecorder()
	h.ServeHTTP(rwHealth, httptest.NewRequest(http.MethodGet, "/_snap/health", nil))
	var health map[string]any
	if err := json.Unmarshal(rwHealth.Body.Bytes(), &health); err != nil {
		t.Fatalf("invalid health json: %v", err)
	}
	if health["aotouActiveStreams"] != float64(2) || health["aotouMaxStreams"] != float64(2) {
		t.Fatalf("expected active=2 max=2 in health, got %s", rwHealth.Body.String())
	}

	// 3rd concurrent stream is rejected with 429
	rw3 := httptest.NewRecorder()
	h.ServeHTTP(rw3, httptest.NewRequest(http.MethodGet, streamPath, nil))
	if rw3.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when stream limit reached, got %d body=%s", rw3.Code, rw3.Body.String())
	}
	if got := p.activeStreamCount(); got != 2 {
		t.Fatalf("expected activeStreamCount to remain 2 after 429, got %d", got)
	}

	close(release)
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("stream %d expected 200, got %d", i, code)
		}
	}
	if got := p.activeStreamCount(); got != 0 {
		t.Fatalf("expected activeStreamCount back to 0, got %d", got)
	}

	// After release, new stream succeeds again
	rw4 := httptest.NewRecorder()
	h.ServeHTTP(rw4, httptest.NewRequest(http.MethodGet, streamPath, nil))
	if rw4.Code != http.StatusOK {
		t.Fatalf("expected 200 after streams released, got %d", rw4.Code)
	}
}

func TestAotouDirectModeSkipsSOCKS5(t *testing.T) {
	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("direct-ok"))
	}))
	defer upstream.Close()

	for _, val := range []string{"direct", "DIRECT", "none", "off"} {
		t.Run(val, func(t *testing.T) {
			called = false
			t.Setenv("AOTOU_SOCKS5_ADDR", val)
			t.Setenv("AOTOU_API_UPSTREAM", upstream.URL)
			t.Setenv("AOTOU_MEDIA_UPSTREAM", upstream.URL)
			t.Setenv("AOTOU_MEDIA_SIGN_SECRET", "direct-secret")
			p := newAotouProxyFromEnv()
			if p == nil {
				t.Fatal("expected non-nil proxy")
			}
			if p.socks5Addr != "" {
				t.Fatalf("expected empty socks5Addr for %q, got %q", val, p.socks5Addr)
			}
			rw := httptest.NewRecorder()
			p.apiProxy.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if rw.Code != http.StatusOK || !called || rw.Body.String() != "direct-ok" {
				t.Fatalf("direct proxy failed: code=%d called=%v body=%q", rw.Code, called, rw.Body.String())
			}
		})
	}
}
