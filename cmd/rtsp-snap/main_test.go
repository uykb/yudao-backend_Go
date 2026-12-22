package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"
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
	if wHealth.Code != http.StatusOK {
		t.Fatalf("unexpected health code: %d body=%s", wHealth.Code, wHealth.Body.String())
	}
	var health map[string]any
	if err := json.Unmarshal(wHealth.Body.Bytes(), &health); err != nil {
		t.Fatalf("invalid health json: %v body=%s", err, wHealth.Body.String())
	}
	if health["ok"] != true || health["snapInFlight"] != float64(0) || health["aotouActiveStreams"] != float64(0) || health["aotouMaxStreams"] != float64(0) {
		t.Fatalf("unexpected health telemetry: %s", wHealth.Body.String())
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

func TestISAPIRelayParsingAndForwarding(t *testing.T) {
	type gotReq struct {
		token string
		body  []byte
	}
	ch := make(chan gotReq, 4)
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch <- gotReq{token: r.Header.Get("X-YW-ISC-Token"), body: b}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer downstream.Close()

	camMap := parseCameraMap("192.168.7.69:1=ecb552a79064440fa7fe1c98267f8e3b|12栋1楼换鞋区;192.168.7.245:32=8942166be8ca42e5a07c2d54ec44707f|前台大厅1")
	srv := newSnapServer(config{token: "t", allowedHost: "192.168.7.250:554", ffmpegBin: "ffmpeg", timeoutSec: 5, maxQueue: 2, defaultQuality: 3})
	srv.relay = newISAPIRelay(downstream.URL, "secret-relay-tok", camMap, 15*time.Second)
	h := srv.routes()

	// 1. Inactive event ignored
	inactiveXML := `<EventNotificationAlert version="2.0"><ipAddress>192.168.7.69</ipAddress><channelID>1</channelID><eventType>VMD</eventType><eventState>inactive</eventState></EventNotificationAlert>`
	req1 := httptest.NewRequest(http.MethodPost, "/isapi-event", bytes.NewBufferString(inactiveXML))
	req1.Header.Set("Content-Type", "application/xml")
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK || !bytes.Contains(w1.Body.Bytes(), []byte(`"ignored":true`)) {
		t.Fatalf("expected inactive event ignored, got %d %s", w1.Code, w1.Body.String())
	}

	// 2. videoloss ignored
	vlXML := `<EventNotificationAlert version="2.0"><ipAddress>192.168.7.69</ipAddress><channelID>1</channelID><eventType>videoloss</eventType><eventState>active</eventState></EventNotificationAlert>`
	req2 := httptest.NewRequest(http.MethodPost, "/isapi-event", bytes.NewBufferString(vlXML))
	req2.Header.Set("Content-Type", "application/xml")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK || !bytes.Contains(w2.Body.Bytes(), []byte(`"ignored":true`)) {
		t.Fatalf("expected videoloss ignored, got %d %s", w2.Code, w2.Body.String())
	}

	// 3. Multipart active VMD with dummy image part -> forwarded once, image discarded
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	xmlHdr := make(textproto.MIMEHeader)
	xmlHdr.Set("Content-Type", "application/xml")
	pw, _ := mw.CreatePart(xmlHdr)
	_, _ = pw.Write([]byte(`<EventNotificationAlert version="2.0"><ipAddress>192.168.7.69</ipAddress><channelID>1</channelID><dateTime>2026-12-20T08:50:00+08:00</dateTime><eventType>VMD</eventType><eventState>active</eventState></EventNotificationAlert>`))
	imgHdr := make(textproto.MIMEHeader)
	imgHdr.Set("Content-Type", "image/jpeg")
	iw, _ := mw.CreatePart(imgHdr)
	_, _ = iw.Write([]byte("fake-jpeg-bytes"))
	_ = mw.Close()

	req3 := httptest.NewRequest(http.MethodPost, "/isapi-event", bytes.NewReader(mpBuf.Bytes()))
	req3.Header.Set("Content-Type", mw.FormDataContentType())
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, req3)
	if w3.Code != http.StatusOK || !bytes.Contains(w3.Body.Bytes(), []byte(`"accepted":true`)) {
		t.Fatalf("expected multipart VMD accepted, got %d %s", w3.Code, w3.Body.String())
	}

	select {
	case got := <-ch:
		if got.token != "secret-relay-tok" {
			t.Fatalf("unexpected X-YW-ISC-Token: %q", got.token)
		}
		var env struct {
			Method string `json:"method"`
			Params struct {
				Events []struct {
					SrcIndex  string `json:"srcIndex"`
					SrcName   string `json:"srcName"`
					EventType int    `json:"eventType"`
				} `json:"events"`
			} `json:"params"`
		}
		if err := json.Unmarshal(got.body, &env); err != nil {
			t.Fatalf("invalid forwarded json: %v", err)
		}
		if env.Method != "OnEventNotify" || len(env.Params.Events) != 1 || env.Params.Events[0].EventType != 131331 || env.Params.Events[0].SrcIndex != "ecb552a79064440fa7fe1c98267f8e3b" {
			t.Fatalf("unexpected forwarded event payload: %s", string(got.body))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarded event")
	}

	// 4. Duplicate within debounce window -> debounced
	req4 := httptest.NewRequest(http.MethodPost, "/isapi-event", bytes.NewBufferString(`<EventNotificationAlert><ipAddress>192.168.7.69</ipAddress><channelID>1</channelID><eventType>VMD</eventType><eventState>active</eventState></EventNotificationAlert>`))
	req4.Header.Set("Content-Type", "application/xml")
	w4 := httptest.NewRecorder()
	h.ServeHTTP(w4, req4)
	if w4.Code != http.StatusOK || !bytes.Contains(w4.Body.Bytes(), []byte(`"debounced":true`)) {
		t.Fatalf("expected debounced, got %d %s", w4.Code, w4.Body.String())
	}

	// 5. Fallback to X-Forwarded-For + dynChannelID for NVR event
	nvrXML := `<EventNotificationAlert><channelID>1</channelID><dynChannelID>32</dynChannelID><eventType>fielddetection</eventType><eventState>active</eventState></EventNotificationAlert>`
	req5 := httptest.NewRequest(http.MethodPost, "/isapi-event", bytes.NewBufferString(nvrXML))
	req5.Header.Set("Content-Type", "application/xml")
	req5.Header.Set("X-Forwarded-For", "192.168.7.245")
	w5 := httptest.NewRecorder()
	h.ServeHTTP(w5, req5)
	if w5.Code != http.StatusOK || !bytes.Contains(w5.Body.Bytes(), []byte(`"accepted":true`)) {
		t.Fatalf("expected NVR event accepted, got %d %s", w5.Code, w5.Body.String())
	}
	select {
	case got := <-ch:
		if !bytes.Contains(got.body, []byte(`"eventType":131588`)) || !bytes.Contains(got.body, []byte(`"8942166be8ca42e5a07c2d54ec44707f"`)) {
			t.Fatalf("unexpected NVR forwarded payload: %s", string(got.body))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for NVR forwarded event")
	}
}

func makeFakeJPEG(size int) []byte {
	b := bytes.Repeat([]byte{0x42}, size)
	if size >= 3 {
		b[0] = 0xFF
		b[1] = 0xD8
		b[2] = 0xFF
	}
	return b
}

func TestISAPITieredDebounce(t *testing.T) {
	// Default vmdDebounce is max(debounce, 60s)
	rl := newISAPIRelay("http://example.invalid", "", map[string]cameraMapping{"192.168.7.69:1": {Code: "cam1"}}, 20*time.Second)
	if rl.debounce != 20*time.Second || rl.vmdDebounce != 60*time.Second {
		t.Fatalf("expected debounce=20s vmdDebounce=60s, got %v / %v", rl.debounce, rl.vmdDebounce)
	}
	// If debounce > 60s, vmdDebounce matches debounce
	rlLong := newISAPIRelay("http://example.invalid", "", nil, 90*time.Second)
	if rlLong.vmdDebounce != 90*time.Second {
		t.Fatalf("expected vmdDebounce=90s, got %v", rlLong.vmdDebounce)
	}

	// Env loading and clamping
	t.Setenv("ISAPI_DEBOUNCE_SEC", "20")
	t.Setenv("ISAPI_VMD_DEBOUNCE_SEC", "75")
	if got := newISAPIRelayFromEnv(); got.debounce != 20*time.Second || got.vmdDebounce != 75*time.Second {
		t.Fatalf("unexpected env debounce: %v / %v", got.debounce, got.vmdDebounce)
	}
	t.Setenv("ISAPI_VMD_DEBOUNCE_SEC", "500")
	if got := newISAPIRelayFromEnv(); got.vmdDebounce != 300*time.Second {
		t.Fatalf("expected vmdDebounce clamped to 300s, got %v", got.vmdDebounce)
	}
	t.Setenv("ISAPI_VMD_DEBOUNCE_SEC", "5")
	if got := newISAPIRelayFromEnv(); got.vmdDebounce != 15*time.Second {
		t.Fatalf("expected vmdDebounce clamped to 15s, got %v", got.vmdDebounce)
	}

	// Time-based TTL behavior
	t0 := time.Unix(1700000000, 0)
	if !rl.allowSendWithTTL("cam1:131331", rl.vmdDebounce, t0) {
		t.Fatal("VMD at t0 should be allowed")
	}
	if rl.allowSendWithTTL("cam1:131331", rl.vmdDebounce, t0.Add(25*time.Second)) {
		t.Fatal("VMD at t0+25s should be debounced")
	}
	if rl.allowSendWithTTL("cam1:131331", rl.vmdDebounce, t0.Add(59*time.Second)) {
		t.Fatal("VMD at t0+59s should be debounced")
	}
	if !rl.allowSendWithTTL("cam1:131331", rl.vmdDebounce, t0.Add(60*time.Second)) {
		t.Fatal("VMD at t0+60s should be allowed")
	}

	if !rl.allowSendWithTTL("cam1:131588", rl.debounce, t0) {
		t.Fatal("smart event at t0 should be allowed")
	}
	if rl.allowSendWithTTL("cam1:131588", rl.debounce, t0.Add(19*time.Second)) {
		t.Fatal("smart event at t0+19s should be debounced")
	}
	if !rl.allowSendWithTTL("cam1:131588", rl.debounce, t0.Add(20*time.Second)) {
		t.Fatal("smart event at t0+20s should be allowed")
	}

	// Handler integration: both sent 30s ago -> VMD debounced, smart event allowed
	ch := make(chan []byte, 4)
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch <- b
		w.WriteHeader(http.StatusOK)
	}))
	defer downstream.Close()

	srv := newSnapServer(config{token: "t", allowedHost: "192.168.7.250:554", timeoutSec: 5, maxQueue: 2, defaultQuality: 3})
	srv.relay = newISAPIRelay(downstream.URL, "", map[string]cameraMapping{"192.168.7.69:1": {Code: "cam1"}}, 20*time.Second)
	past30 := time.Now().Add(-30 * time.Second)
	srv.relay.lastSent["cam1:131331"] = past30
	srv.relay.lastSent["cam1:131588"] = past30
	h := srv.routes()

	vmdReq := httptest.NewRequest(http.MethodPost, "/isapi-event", bytes.NewBufferString(`<EventNotificationAlert><ipAddress>192.168.7.69</ipAddress><channelID>1</channelID><eventType>VMD</eventType><eventState>active</eventState></EventNotificationAlert>`))
	vmdReq.Header.Set("Content-Type", "application/xml")
	wVMD := httptest.NewRecorder()
	h.ServeHTTP(wVMD, vmdReq)
	if !bytes.Contains(wVMD.Body.Bytes(), []byte(`"debounced":true`)) {
		t.Fatalf("expected VMD debounced after 30s, got %s", wVMD.Body.String())
	}

	smartReq := httptest.NewRequest(http.MethodPost, "/isapi-event", bytes.NewBufferString(`<EventNotificationAlert><ipAddress>192.168.7.69</ipAddress><channelID>1</channelID><eventType>fielddetection</eventType><eventState>active</eventState></EventNotificationAlert>`))
	smartReq.Header.Set("Content-Type", "application/xml")
	wSmart := httptest.NewRecorder()
	h.ServeHTTP(wSmart, smartReq)
	if !bytes.Contains(wSmart.Body.Bytes(), []byte(`"accepted":true`)) {
		t.Fatalf("expected smart event accepted after 30s, got %s", wSmart.Body.String())
	}
	select {
	case got := <-ch:
		if !bytes.Contains(got, []byte(`"eventType":131588`)) {
			t.Fatalf("unexpected smart event payload: %s", string(got))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for smart event forward")
	}
}

func TestISAPIMultipartJPEGExtraction(t *testing.T) {
	ch := make(chan []byte, 4)
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch <- b
		w.WriteHeader(http.StatusOK)
	}))
	defer downstream.Close()

	srv := newSnapServer(config{token: "t", allowedHost: "192.168.7.250:554", timeoutSec: 5, maxQueue: 2, defaultQuality: 3})
	srv.relay = newISAPIRelay(downstream.URL, "", map[string]cameraMapping{"192.168.7.69:1": {Code: "cam1"}}, 5*time.Second)
	h := srv.routes()

	buildMultipart := func(xmlStr string, imgCT string, imgData []byte, imgFirst bool) (string, []byte) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		writeXML := func() {
			hdr := make(textproto.MIMEHeader)
			hdr.Set("Content-Type", "application/xml")
			pw, _ := mw.CreatePart(hdr)
			_, _ = pw.Write([]byte(xmlStr))
		}
		writeImg := func() {
			hdr := make(textproto.MIMEHeader)
			hdr.Set("Content-Type", imgCT)
			iw, _ := mw.CreatePart(hdr)
			_, _ = iw.Write(imgData)
		}
		if imgFirst {
			writeImg()
			writeXML()
		} else {
			writeXML()
			writeImg()
		}
		_ = mw.Close()
		return mw.FormDataContentType(), buf.Bytes()
	}

	// 1. Valid JPEG (8 KiB) before XML -> XML extracted and JPEG forwarded as base64
	validJPEG := makeFakeJPEG(8192)
	ct1, body1 := buildMultipart(`<EventNotificationAlert><ipAddress>192.168.7.69</ipAddress><channelID>1</channelID><eventType>fielddetection</eventType><eventState>active</eventState></EventNotificationAlert>`, "image/jpeg", validJPEG, true)
	if xmlOnly, ok := extractAlertXML(ct1, body1); !ok || len(xmlOnly) == 0 {
		t.Fatalf("extractAlertXML compatibility failed: ok=%v len=%d", ok, len(xmlOnly))
	}
	req1 := httptest.NewRequest(http.MethodPost, "/isapi-event", bytes.NewReader(body1))
	req1.Header.Set("Content-Type", ct1)
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, req1)
	if !bytes.Contains(w1.Body.Bytes(), []byte(`"accepted":true`)) {
		t.Fatalf("expected valid multipart accepted, got %s", w1.Body.String())
	}
	select {
	case got := <-ch:
		var env struct {
			Params struct {
				Events []struct {
					Data map[string]any `json:"data"`
				} `json:"events"`
			} `json:"params"`
		}
		if err := json.Unmarshal(got, &env); err != nil {
			t.Fatalf("unmarshal failed: %v", err)
		}
		data := env.Params.Events[0].Data
		if data["snapshotContentType"] != "image/jpeg" {
			t.Fatalf("expected snapshotContentType=image/jpeg, got %#v", data["snapshotContentType"])
		}
		b64, _ := data["snapshotBase64"].(string)
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || !bytes.Equal(decoded, validJPEG) {
			t.Fatalf("snapshotBase64 mismatch: err=%v len=%d want=%d", err, len(decoded), len(validJPEG))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for multipart event with JPEG")
	}

	// 2. Oversized JPEG (>512 KiB) -> image discarded, XML still forwarded without snapshotBase64
	oversizedJPEG := makeFakeJPEG(maxInlineJPEGBytes + 1024)
	ct2, body2 := buildMultipart(`<EventNotificationAlert><ipAddress>192.168.7.69</ipAddress><channelID>1</channelID><eventType>linedetection</eventType><eventState>active</eventState></EventNotificationAlert>`, "image/jpg", oversizedJPEG, false)
	xml2, img2, ok2 := extractAlertXMLAndImage(ct2, body2)
	if !ok2 || len(xml2) == 0 || img2 != nil {
		t.Fatalf("expected XML ok and oversized JPEG discarded, got ok=%v xmlLen=%d imgLen=%d", ok2, len(xml2), len(img2))
	}
	req2 := httptest.NewRequest(http.MethodPost, "/isapi-event", bytes.NewReader(body2))
	req2.Header.Set("Content-Type", ct2)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if !bytes.Contains(w2.Body.Bytes(), []byte(`"accepted":true`)) {
		t.Fatalf("expected oversized-image multipart accepted, got %s", w2.Body.String())
	}
	select {
	case got := <-ch:
		if strings.Contains(string(got), "snapshotBase64") || strings.Contains(string(got), "snapshotContentType") {
			t.Fatalf("oversized image must not be included in forwarded payload: %s", string(got))
		}
		if !bytes.Contains(got, []byte(`"eventType":131585`)) {
			t.Fatalf("expected linedetection event forwarded, got %s", string(got))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for oversized-image multipart event")
	}

	// 3. Invalid magic or tiny JPEG -> discarded while XML kept
	badJPEG := bytes.Repeat([]byte{0x00}, minJPEGBytes)
	ct3, body3 := buildMultipart(`<EventNotificationAlert><ipAddress>192.168.7.69</ipAddress><channelID>1</channelID><eventType>VMD</eventType><eventState>active</eventState></EventNotificationAlert>`, "image/jpeg", badJPEG, false)
	if xml3, img3, ok3 := extractAlertXMLAndImage(ct3, body3); !ok3 || len(xml3) == 0 || img3 != nil {
		t.Fatalf("expected bad magic JPEG discarded, got ok=%v imgLen=%d", ok3, len(img3))
	}
}

func TestSnapHealthTelemetryWithAotou(t *testing.T) {
	srv := newSnapServer(config{token: "tok", allowedHost: "192.168.7.250:554", timeoutSec: 5, maxQueue: 2, defaultQuality: 3})
	p, err := newAotouProxy("", "http://127.0.0.1:8080", "http://127.0.0.1:1984", "sec", defaultAotouCORSOrigins())
	if err != nil {
		t.Fatalf("newAotouProxy failed: %v", err)
	}
	p.maxStreams = 8
	p.activeStreams.Store(3)
	srv.aotou = p
	srv.inFlight.Store(1)

	w := httptest.NewRecorder()
	srv.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/_snap/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	got := strings.TrimSpace(w.Body.String())
	want := `{"ok":true,"snapInFlight":1,"aotouActiveStreams":3,"aotouMaxStreams":8}`
	if got != want {
		t.Fatalf("unexpected health JSON:\ngot:  %s\nwant: %s", got, want)
	}
}
