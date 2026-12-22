package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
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
