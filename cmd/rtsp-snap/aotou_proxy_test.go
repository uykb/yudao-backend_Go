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
