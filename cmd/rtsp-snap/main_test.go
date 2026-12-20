package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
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
