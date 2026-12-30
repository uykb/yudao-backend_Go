package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var allowedAotouMediaPaths = map[string]struct{}{
	"/api/ws":         {},
	"/api/ws-flv":     {},
	"/api/stream.mp4": {},
	"/api/stream.flv": {},
}

type aotouProxy struct {
	socks5Addr      string
	apiUpstream     *url.URL
	mediaUpstream   *url.URL
	mediaSignSecret string
	vgAPIKey        string
	corsOrigins     []string
	apiProxy        *httputil.ReverseProxy
	mediaProxy      *httputil.ReverseProxy
	wsFlvProxy      *httputil.ReverseProxy
	nowFn           func() time.Time
	maxStreams      int32
	activeStreams   atomic.Int32
}

func defaultAotouCORSOrigins() []string {
	return []string{
		"https://crm.gzyaowei.cn",
		"https://crm.uykb.eu.org",
		"https://*.uykb.eu.org",
		"https://*.vercel.app",
		"http://localhost:*",
		"http://127.0.0.1:*",
	}
}

func parseCORSOrigins(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultAotouCORSOrigins()
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, strings.TrimRight(v, "/"))
		}
	}
	if len(out) == 0 {
		return defaultAotouCORSOrigins()
	}
	return out
}

func newAotouProxyFromEnv() *aotouProxy {
	rawSocks5 := strings.TrimSpace(os.Getenv("AOTOU_SOCKS5_ADDR"))
	var socks5 string
	switch strings.ToLower(rawSocks5) {
	case "":
		socks5 = "127.0.0.1:1055"
	case "direct", "none", "off":
		socks5 = ""
	default:
		socks5 = rawSocks5
	}
	apiRaw := strings.TrimSpace(os.Getenv("AOTOU_API_UPSTREAM"))
	if apiRaw == "" {
		apiRaw = "http://100.97.60.100:8080"
	}
	mediaRaw := strings.TrimSpace(os.Getenv("AOTOU_MEDIA_UPSTREAM"))
	if mediaRaw == "" {
		mediaRaw = "http://100.97.60.100:1984"
	}
	secret := strings.TrimSpace(os.Getenv("AOTOU_MEDIA_SIGN_SECRET"))
	vgAPIKey := strings.TrimSpace(os.Getenv("AOTOU_VG_API_KEY"))
	cors := parseCORSOrigins(os.Getenv("AOTOU_CORS_ORIGINS"))

	p, err := newAotouProxy(socks5, apiRaw, mediaRaw, secret, cors)
	if err != nil {
		log.Printf("[WARN] aotou proxy init failed: %v", err)
		return nil
	}
	p.vgAPIKey = vgAPIKey
	p.maxStreams = int32(envInt("AOTOU_MAX_STREAMS", 16, 1, 64))
	return p
}

func newAotouProxy(socks5Addr, apiRaw, mediaRaw, signSecret string, corsOrigins []string) (*aotouProxy, error) {
	apiU, err := url.Parse(strings.TrimRight(apiRaw, "/"))
	if err != nil || apiU.Host == "" {
		return nil, fmt.Errorf("invalid AOTOU_API_UPSTREAM: %q", apiRaw)
	}
	mediaU, err := url.Parse(strings.TrimRight(mediaRaw, "/"))
	if err != nil || mediaU.Host == "" {
		return nil, fmt.Errorf("invalid AOTOU_MEDIA_UPSTREAM: %q", mediaRaw)
	}
	p := &aotouProxy{
		socks5Addr:      strings.TrimSpace(socks5Addr),
		apiUpstream:     apiU,
		mediaUpstream:   mediaU,
		mediaSignSecret: strings.TrimSpace(signSecret),
		corsOrigins:     corsOrigins,
		nowFn:           time.Now,
		maxStreams:      16,
	}

	dialFn := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if p.socks5Addr == "" {
			var d net.Dialer
			d.Timeout = 10 * time.Second
			return d.DialContext(ctx, network, addr)
		}
		return dialSOCKS5(ctx, p.socks5Addr, addr, 10*time.Second)
	}

	apiTransport := &http.Transport{
		DialContext:           dialFn,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 25 * time.Second,
	}
	p.apiProxy = httputil.NewSingleHostReverseProxy(apiU)
	p.apiProxy.Transport = apiTransport
	p.apiProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("[WARN] aotou API proxy error %s: %v", r.URL.Path, err)
		writeJSONError(w, http.StatusBadGateway, "aotou api upstream error")
	}

	mediaTransport := &http.Transport{
		DialContext:           dialFn,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		DisableCompression:    true,
	}
	stripMediaCORS := func(resp *http.Response) error {
		// Prevent duplicate wildcard CORS header from go2rtc/video-gateway breaking credentialed/canvas requests.
		resp.Header.Del("Access-Control-Allow-Origin")
		resp.Header.Del("Access-Control-Allow-Methods")
		resp.Header.Del("Access-Control-Allow-Headers")
		return nil
	}
	p.mediaProxy = httputil.NewSingleHostReverseProxy(mediaU)
	p.mediaProxy.Transport = mediaTransport
	p.mediaProxy.FlushInterval = -1
	p.mediaProxy.ModifyResponse = stripMediaCORS
	p.mediaProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if !errors.Is(err, context.Canceled) {
			log.Printf("[WARN] aotou media proxy error %s: %v", r.URL.Path, err)
		}
		if w.Header().Get("Content-Type") == "" {
			writeJSONError(w, http.StatusBadGateway, "aotou media upstream error")
		}
	}

	p.wsFlvProxy = httputil.NewSingleHostReverseProxy(apiU)
	p.wsFlvProxy.Transport = mediaTransport
	p.wsFlvProxy.FlushInterval = -1
	p.wsFlvProxy.ModifyResponse = stripMediaCORS
	p.wsFlvProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if !errors.Is(err, context.Canceled) {
			log.Printf("[WARN] aotou ws-flv proxy error %s: %v", r.URL.Path, err)
		}
		if w.Header().Get("Content-Type") == "" {
			writeJSONError(w, http.StatusBadGateway, "aotou ws-flv upstream error")
		}
	}
	return p, nil
}

// dialSOCKS5 implements RFC 1928 no-auth SOCKS5 TCP CONNECT using stdlib only.
func dialSOCKS5(ctx context.Context, proxyAddr, targetAddr string, timeout time.Duration) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return nil, fmt.Errorf("invalid target address %q: %w", targetAddr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("invalid target port %q", portStr)
	}

	var d net.Dialer
	d.Timeout = timeout
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("dial socks5 %s: %w", proxyAddr, err)
	}

	deadline := time.Now().Add(timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	// Method negotiation: VER=5, NMETHODS=1, METHOD=0 (no auth)
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("socks5 greeting write: %w", err)
	}
	var greetResp [2]byte
	if _, err := io.ReadFull(conn, greetResp[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("socks5 greeting read: %w", err)
	}
	if greetResp[0] != 0x05 || greetResp[1] != 0x00 {
		_ = conn.Close()
		return nil, fmt.Errorf("socks5 greeting rejected: %x", greetResp)
	}

	// CONNECT request
	req := make([]byte, 0, 7+len(host))
	req = append(req, 0x05, 0x01, 0x00)
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, 0x01)
			req = append(req, ip4...)
		} else {
			req = append(req, 0x04)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			_ = conn.Close()
			return nil, errors.New("socks5 domain name too long")
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	var portBuf [2]byte
	binary.BigEndian.PutUint16(portBuf[:], uint16(port))
	req = append(req, portBuf[:]...)

	if _, err := conn.Write(req); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("socks5 connect write: %w", err)
	}

	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("socks5 connect read: %w", err)
	}
	if hdr[0] != 0x05 || hdr[1] != 0x00 {
		_ = conn.Close()
		return nil, fmt.Errorf("socks5 connect failed (rep=%d)", hdr[1])
	}
	var skip int
	switch hdr[3] {
	case 0x01:
		skip = 4 + 2
	case 0x04:
		skip = 16 + 2
	case 0x03:
		var ln [1]byte
		if _, err := io.ReadFull(conn, ln[:]); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("socks5 atyp len read: %w", err)
		}
		skip = int(ln[0]) + 2
	default:
		_ = conn.Close()
		return nil, fmt.Errorf("socks5 unsupported atyp=%d", hdr[3])
	}
	discard := make([]byte, skip)
	if _, err := io.ReadFull(conn, discard); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("socks5 bind addr read: %w", err)
	}

	// Clear handshake deadline so streaming / WebSocket stays open.
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func (p *aotouProxy) matchCORSOrigin(origin string) bool {
	o := strings.TrimRight(strings.TrimSpace(origin), "/")
	if o == "" {
		return false
	}
	for _, pat := range p.corsOrigins {
		if strings.EqualFold(o, pat) {
			return true
		}
		if strings.HasPrefix(pat, "https://*.") {
			suffix := strings.TrimPrefix(pat, "https://*")
			if strings.HasPrefix(strings.ToLower(o), "https://") && strings.HasSuffix(strings.ToLower(o), strings.ToLower(suffix)) {
				return true
			}
		}
		if strings.HasSuffix(pat, ":*") {
			prefix := strings.TrimSuffix(pat, "*")
			if strings.HasPrefix(strings.ToLower(o), strings.ToLower(prefix)) {
				return true
			}
		}
	}
	return false
}

func (p *aotouProxy) applyCORS(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if p.matchCORSOrigin(origin) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Range, Content-Type")
}

func verifyAotouMediaSig(secret, src, expStr, sigHex string, now time.Time) error {
	sec := strings.TrimSpace(secret)
	if sec == "" {
		return errors.New("media signing secret not configured")
	}
	srcTrim := strings.TrimSpace(src)
	if srcTrim == "" {
		return errors.New("missing src")
	}
	exp, err := strconv.ParseInt(strings.TrimSpace(expStr), 10, 64)
	if err != nil || exp <= 0 {
		return errors.New("invalid exp")
	}
	if now.Unix() > exp {
		return errors.New("signature expired")
	}
	provided, err := hex.DecodeString(strings.TrimSpace(sigHex))
	if err != nil || len(provided) != sha256.Size {
		return errors.New("invalid sig format")
	}
	mac := hmac.New(sha256.New, []byte(sec))
	mac.Write([]byte(srcTrim))
	mac.Write([]byte("|"))
	mac.Write([]byte(strconv.FormatInt(exp, 10)))
	expected := mac.Sum(nil)
	if !hmac.Equal(expected, provided) {
		return errors.New("signature mismatch")
	}
	return nil
}

func (p *aotouProxy) handleAotouAPI(w http.ResponseWriter, r *http.Request) {
	if p == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "aotou proxy unavailable")
		return
	}
	if strings.Contains(r.URL.Path, "..") {
		writeJSONError(w, http.StatusForbidden, "invalid path")
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/_at")
	if trimmed == "" {
		trimmed = "/"
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = trimmed
	r2.URL.RawPath = ""
	r2.Host = p.apiUpstream.Host
	p.apiProxy.ServeHTTP(w, r2)
}

func (p *aotouProxy) activeStreamCount() int32 {
	if p == nil {
		return 0
	}
	return p.activeStreams.Load()
}

func (p *aotouProxy) maxStreamCount() int32 {
	if p == nil {
		return 0
	}
	return p.maxStreams
}

func (p *aotouProxy) handleAotouMedia(w http.ResponseWriter, r *http.Request) {
	if p == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "aotou media proxy unavailable")
		return
	}
	p.applyCORS(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if strings.Contains(r.URL.Path, "..") {
		writeJSONError(w, http.StatusForbidden, "invalid path")
		return
	}
	if unescaped, err := url.PathUnescape(r.URL.Path); err == nil && strings.Contains(unescaped, "..") {
		writeJSONError(w, http.StatusForbidden, "invalid path")
		return
	}

	stripped := strings.TrimPrefix(r.URL.Path, "/at-media")
	if _, ok := allowedAotouMediaPaths[stripped]; !ok {
		writeJSONError(w, http.StatusForbidden, "media path not allowed")
		return
	}

	q := r.URL.Query()
	if err := verifyAotouMediaSig(p.mediaSignSecret, q.Get("src"), q.Get("exp"), q.Get("sig"), p.nowFn()); err != nil {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}

	cur := p.activeStreams.Add(1)
	if p.maxStreams > 0 && cur > p.maxStreams {
		p.activeStreams.Add(-1)
		writeJSONError(w, http.StatusTooManyRequests, "aotou media stream limit reached")
		return
	}
	defer p.activeStreams.Add(-1)

	q.Del("exp")
	q.Del("sig")

	r2 := r.Clone(r.Context())
	r2.URL.RawPath = ""
	r2.URL.RawQuery = q.Encode()
	// Strip Origin before forwarding to upstream so default same-origin WS checks
	// don't reject allowlisted Vercel/prod browsers (HMAC + CORS are already verified above).
	r2.Header.Del("Origin")
	// Forward directly to raw ResponseWriter so httputil.ReverseProxy preserves native WebSocket Hijack.
	if stripped == "/api/ws-flv" {
		r2.URL.Path = "/api/v1/stream/ws-flv"
		r2.Host = p.apiUpstream.Host
		if p.vgAPIKey != "" {
			r2.Header.Set("X-API-Key", p.vgAPIKey)
		}
		p.wsFlvProxy.ServeHTTP(w, r2)
		return
	}
	r2.URL.Path = stripped
	r2.Host = p.mediaUpstream.Host
	p.mediaProxy.ServeHTTP(w, r2)
}
