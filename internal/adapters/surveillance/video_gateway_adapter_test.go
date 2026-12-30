package surveillance

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	domain "yw-attendance-engine/internal/domain/surveillance"
)

func TestVideoGatewayAdapterCoreFlow(t *testing.T) {
	var deletedStream string
	var lastPTZ map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" && r.Header.Get("X-API-Key") != "secret-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":401,"msg":"unauthorized"}`))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"status":"ok","go2rtc":"up"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nvrs":
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"count":2,"items":[{"nvr_ip":"192.168.54.200","model":"DS-8864N-R8(C)","max_channels":64,"total_channels":55,"online_channels":53,"isapi_ptz_enabled":true},{"nvr_ip":"192.168.54.201","model":"DS-8864N-R8(C)","max_channels":64,"total_channels":54,"online_channels":53,"isapi_ptz_enabled":false}]}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/channels":
			if r.URL.Query().Get("page") == "1" {
				items := make([]map[string]any, 100)
				for i := 0; i < 100; i++ {
					items[i] = map[string]any{"id": i + 1, "name": "Cam", "nvr_ip": "192.168.54.200", "nvr_channel": i + 1, "status": "online"}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "msg": "success", "data": map[string]any{"items": items, "total": 102, "page": 1, "page_size": 100}})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "msg": "success", "data": map[string]any{"items": []map[string]any{
					{"id": 101, "name": "Cam101", "nvr_ip": "192.168.54.201", "nvr_channel": 1, "status": "online"},
					{"id": 102, "name": "Cam102", "nvr_ip": "192.168.54.201", "nvr_channel": 2, "status": "offline"},
				}, "total": 102, "page": 2, "page_size": 100}})
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/play/1":
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"channel_id":1,"channel_name":"大门口","stream_name":"factory_b_nvr1_ch01_sub","ws":"ws://100.97.60.100:1984/api/ws?src=factory_b_nvr1_ch01_sub","mp4":"http://100.97.60.100:1984/api/stream.mp4?src=factory_b_nvr1_ch01_sub"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/recordings/search":
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"count":1,"items":[{"track_id":"101","start_time":"2026-12-21T01:00:00Z","end_time":"2026-12-21T02:00:00Z"}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/playback":
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"channel_id":1,"channel_name":"大门口","stream_name":"pb_ch1_abc","ws":"ws://100.97.60.100:1984/api/ws?src=pb_ch1_abc","mp4":"http://100.97.60.100:1984/api/stream.mp4?src=pb_ch1_abc"}}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/playback/"):
			deletedStream = strings.TrimPrefix(r.URL.Path, "/api/v1/playback/")
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"stopped":true}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ptz":
			_ = json.NewDecoder(r.Body).Decode(&lastPTZ)
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"executed":true}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/channels/1/snapshot":
			w.Header().Set("Content-Type", "image/jpeg")
			buf := make([]byte, 512)
			buf[0], buf[1], buf[2] = 0xFF, 0xD8, 0xFF
			_, _ = w.Write(buf)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter, err := NewVideoGatewayAdapter(srv.URL, "https://isc.gzyaowei.cn:18443/at-media", "secret-key", "hmac-sec", "AOTOU", `{}`)
	if err != nil {
		t.Fatalf("NewVideoGatewayAdapter failed: %v", err)
	}
	now := time.Unix(1700000000, 0)
	adapter.nowFn = func() time.Time { return now }

	ctx := context.Background()
	if err := adapter.TestConnection(ctx); err != nil {
		t.Fatalf("TestConnection failed: %v", err)
	}

	cams, err := adapter.SyncCameras(ctx)
	if err != nil {
		t.Fatalf("SyncCameras failed: %v", err)
	}
	if len(cams) != 102 {
		t.Fatalf("expected 102 paginated cameras, got %d", len(cams))
	}
	if cams[0].CameraIndexCode != "vg-1" || !cams[0].PTZSupported || cams[100].PTZSupported {
		t.Fatalf("unexpected camera mapping: first=%+v ch101=%+v", cams[0], cams[100])
	}

	prev, err := adapter.GetPreviewStream(ctx, "vg-1", 1, "wss")
	if err != nil {
		t.Fatalf("GetPreviewStream failed: %v", err)
	}
	if prev.PlayerMode != "go2rtc-mse" || !strings.HasPrefix(prev.URL, "wss://isc.gzyaowei.cn:18443/at-media/api/ws?") || !strings.Contains(prev.URL, "sig=") {
		t.Fatalf("unexpected preview result: %+v", prev)
	}
	if !strings.HasPrefix(prev.FallbackURL, "https://isc.gzyaowei.cn:18443/at-media/api/stream.mp4?") {
		t.Fatalf("unexpected fallback url: %s", prev.FallbackURL)
	}

	pb, err := adapter.GetPlaybackStream(ctx, "vg-1", now, now.Add(time.Hour), "wss")
	if err != nil {
		t.Fatalf("GetPlaybackStream failed: %v", err)
	}
	if pb.SeekMode != "refetch" || pb.StreamName != "pb_ch1_abc" || len(pb.Segments) != 1 {
		t.Fatalf("unexpected playback result: %+v", pb)
	}
	if err := adapter.StopPlayback(ctx, pb.StreamName); err != nil || deletedStream != "pb_ch1_abc" {
		t.Fatalf("StopPlayback failed: err=%v deleted=%q", err, deletedStream)
	}

	if err := adapter.PTZControl(ctx, domain.PTZCommand{CameraIndexCode: "vg-1", Command: "LEFT_UP", Action: 0, Speed: 60}); err != nil {
		t.Fatalf("PTZ start failed: %v", err)
	}
	if lastPTZ["direction"] != "up_left" || lastPTZ["speed"].(float64) != 0.6 {
		t.Fatalf("unexpected PTZ start payload: %+v", lastPTZ)
	}
	if err := adapter.PTZControl(ctx, domain.PTZCommand{CameraIndexCode: "vg-1", Command: "LEFT_UP", Action: 1, Speed: 60}); err != nil {
		t.Fatalf("PTZ stop failed: %v", err)
	}
	if lastPTZ["direction"] != "stop" || lastPTZ["speed"].(float64) != 0 {
		t.Fatalf("unexpected PTZ stop payload: %+v", lastPTZ)
	}

	jpeg, ct, _, err := adapter.CaptureSnapshotBytes(ctx, "vg-1", 1)
	if err != nil || len(jpeg) != 512 || !strings.Contains(ct, "jpeg") {
		t.Fatalf("CaptureSnapshotBytes failed: err=%v len=%d ct=%q", err, len(jpeg), ct)
	}
}

func TestVideoGatewayAdapterWSFlvAndPreferences(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/play/1":
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"channel_id":1,"channel_name":"大门口","stream_name":"factory_b_nvr1_ch01_sub","ws":"ws://100.97.60.100:1984/api/ws?src=factory_b_nvr1_ch01_sub","ws_flv":"ws://100.97.60.100:8080/api/v1/stream/ws-flv?src=factory_b_nvr1_ch01_sub","mp4":"http://100.97.60.100:1984/api/stream.mp4?src=factory_b_nvr1_ch01_sub"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/recordings/search":
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"count":1,"items":[{"track_id":"101","start_time":"2026-12-21T01:00:00Z","end_time":"2026-12-21T02:00:00Z"}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/playback":
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"channel_id":1,"channel_name":"大门口","stream_name":"pb_ch1_flv","ws":"ws://100.97.60.100:1984/api/ws?src=pb_ch1_flv","ws_flv":"ws://100.97.60.100:8080/api/v1/stream/ws-flv?src=pb_ch1_flv","mp4":"http://100.97.60.100:1984/api/stream.mp4?src=pb_ch1_flv"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	now := time.Unix(1700000000, 0)
	ctx := context.Background()

	// 1. Default preference picks jessibuca + normalizes /api/v1/stream/ws-flv -> /at-media/api/ws-flv
	adapter, err := NewVideoGatewayAdapter(srv.URL, "https://isc.gzyaowei.cn:18443/at-media", "secret-key", "hmac-sec", "AOTOU", `{}`)
	if err != nil {
		t.Fatalf("NewVideoGatewayAdapter failed: %v", err)
	}
	adapter.nowFn = func() time.Time { return now }

	prev, err := adapter.GetPreviewStream(ctx, "vg-1", 1, "wss")
	if err != nil {
		t.Fatalf("GetPreviewStream failed: %v", err)
	}
	if prev.PlayerMode != "jessibuca" || prev.Protocol != "wss" {
		t.Fatalf("expected jessibuca/wss default, got %+v", prev)
	}
	if !strings.HasPrefix(prev.URL, "wss://isc.gzyaowei.cn:18443/at-media/api/ws-flv?") || !strings.Contains(prev.URL, "src=factory_b_nvr1_ch01_sub") || !strings.Contains(prev.URL, "sig=") {
		t.Fatalf("unexpected rewritten ws_flv url: %s", prev.URL)
	}
	if !strings.HasPrefix(prev.FallbackURL, "wss://isc.gzyaowei.cn:18443/at-media/api/ws?") {
		t.Fatalf("expected ws fallback url, got %s", prev.FallbackURL)
	}

	pb, err := adapter.GetPlaybackStream(ctx, "vg-1", now, now.Add(time.Hour), "wss")
	if err != nil {
		t.Fatalf("GetPlaybackStream failed: %v", err)
	}
	if pb.PlayerMode != "jessibuca" || !strings.HasPrefix(pb.URL, "wss://isc.gzyaowei.cn:18443/at-media/api/ws-flv?") || !strings.HasPrefix(pb.FallbackURL, "wss://isc.gzyaowei.cn:18443/at-media/api/ws?") {
		t.Fatalf("unexpected playback jessibuca result: %+v", pb)
	}

	// 2. Explicit go2rtc-mse override
	mseAdapter, err := NewVideoGatewayAdapter(srv.URL, "https://isc.gzyaowei.cn:18443/at-media", "secret-key", "hmac-sec", "AOTOU", `{"preferredPlayerMode":"go2rtc-mse"}`)
	if err != nil {
		t.Fatalf("NewVideoGatewayAdapter mse failed: %v", err)
	}
	mseAdapter.nowFn = func() time.Time { return now }
	prevMSE, err := mseAdapter.GetPreviewStream(ctx, "vg-1", 1, "wss")
	if err != nil {
		t.Fatalf("GetPreviewStream mse failed: %v", err)
	}
	if prevMSE.PlayerMode != "go2rtc-mse" || !strings.HasPrefix(prevMSE.URL, "wss://isc.gzyaowei.cn:18443/at-media/api/ws?") || !strings.HasPrefix(prevMSE.FallbackURL, "https://isc.gzyaowei.cn:18443/at-media/api/stream.mp4?") {
		t.Fatalf("unexpected mse override result: %+v", prevMSE)
	}

	// 3. Explicit mp4 override
	mp4Adapter, err := NewVideoGatewayAdapter(srv.URL, "https://isc.gzyaowei.cn:18443/at-media", "secret-key", "hmac-sec", "AOTOU", `{"preferredPlayerMode":"mp4"}`)
	if err != nil {
		t.Fatalf("NewVideoGatewayAdapter mp4 failed: %v", err)
	}
	mp4Adapter.nowFn = func() time.Time { return now }
	prevMP4, err := mp4Adapter.GetPreviewStream(ctx, "vg-1", 1, "wss")
	if err != nil {
		t.Fatalf("GetPreviewStream mp4 failed: %v", err)
	}
	if prevMP4.PlayerMode != "mp4" || prevMP4.Protocol != "mp4" || !strings.HasPrefix(prevMP4.URL, "https://isc.gzyaowei.cn:18443/at-media/api/stream.mp4?") {
		t.Fatalf("unexpected mp4 override result: %+v", prevMP4)
	}
	if !strings.HasPrefix(prevMP4.FallbackURL, "wss://isc.gzyaowei.cn:18443/at-media/api/ws?") {
		t.Fatalf("expected mp4 fallback to ws url, got %s", prevMP4.FallbackURL)
	}

	// 4. Direct RewriteGo2RTCMediaURL normalization check for /api/v1/stream/ws-flv
	gotURL, err := RewriteGo2RTCMediaURL("ws://100.97.60.100:8080/api/v1/stream/ws-flv?src=camX", "https://isc.gzyaowei.cn:18443/at-media", "hmac-sec", 5*time.Minute, now)
	if err != nil {
		t.Fatalf("RewriteGo2RTCMediaURL failed: %v", err)
	}
	if !strings.HasPrefix(gotURL, "wss://isc.gzyaowei.cn:18443/at-media/api/ws-flv?") || !strings.Contains(gotURL, "src=camX") || !strings.Contains(gotURL, "exp=") || !strings.Contains(gotURL, "sig=") {
		t.Fatalf("unexpected RewriteGo2RTCMediaURL output: %s", gotURL)
	}
}

func TestVideoGatewayAdapterPlaybackSkipSearchMaxResultsAndEmptyReason(t *testing.T) {
	if sharedVGHTTPClient.Timeout != 20*time.Second {
		t.Fatalf("expected sharedVGHTTPClient.Timeout=20s, got %v", sharedVGHTTPClient.Timeout)
	}
	tr, ok := sharedVGHTTPClient.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout != 15*time.Second {
		t.Fatalf("expected ResponseHeaderTimeout=15s, got %+v", sharedVGHTTPClient.Transport)
	}

	var searchCalls, playbackCalls int
	var lastMaxResults float64
	emptySearch := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/recordings/search":
			searchCalls++
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if v, ok := req["max_results"].(float64); ok {
				lastMaxResults = v
			}
			if emptySearch {
				_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"count":0,"items":[]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"count":1,"items":[{"track_id":"101","start_time":"2026-12-21T01:00:00Z","end_time":"2026-12-21T02:00:00Z"}]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/playback":
			playbackCalls++
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"channel_id":1,"channel_name":"大门口","stream_name":"pb_ch1_fast","ws":"ws://100.97.60.100:1984/api/ws?src=pb_ch1_fast","ws_flv":"ws://100.97.60.100:8080/api/v1/stream/ws-flv?src=pb_ch1_fast","mp4":"http://100.97.60.100:1984/api/stream.mp4?src=pb_ch1_fast"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	now := time.Unix(1700000000, 0)
	ctx := context.Background()

	// 1. max_results == 200 when search runs
	adapter, err := NewVideoGatewayAdapter(srv.URL, "https://isc.gzyaowei.cn:18443/at-media", "secret-key", "hmac-sec", "AOTOU", `{"preferredPlayerMode":"jessibuca"}`)
	if err != nil {
		t.Fatalf("NewVideoGatewayAdapter failed: %v", err)
	}
	adapter.nowFn = func() time.Time { return now }

	pb, err := adapter.GetPlaybackStreamWithOptions(ctx, "vg-1", now, now.Add(time.Hour), domain.PlaybackOptions{Protocol: "wss"})
	if err != nil {
		t.Fatalf("GetPlaybackStreamWithOptions failed: %v", err)
	}
	if searchCalls != 1 || playbackCalls != 1 {
		t.Fatalf("expected 1 search and 1 playback call, got search=%d playback=%d", searchCalls, playbackCalls)
	}
	if lastMaxResults != 2000 {
		t.Fatalf("expected max_results=2000, got %v", lastMaxResults)
	}
	if pb.EmptyReason != "" {
		t.Fatalf("expected empty EmptyReason when recordings exist, got %q", pb.EmptyReason)
	}

	// 2. SkipSegmentSearch: true skips recordings/search and calls playback directly
	searchCalls, playbackCalls = 0, 0
	pbFast, err := adapter.GetPlaybackStreamWithOptions(ctx, "vg-1", now, now.Add(time.Hour), domain.PlaybackOptions{
		Protocol:          "wss",
		SkipSegmentSearch: true,
	})
	if err != nil {
		t.Fatalf("GetPlaybackStreamWithOptions skip search failed: %v", err)
	}
	if searchCalls != 0 || playbackCalls != 1 {
		t.Fatalf("expected 0 search and 1 playback call on SkipSegmentSearch=true, got search=%d playback=%d", searchCalls, playbackCalls)
	}
	if pbFast.StreamName != "pb_ch1_fast" || pbFast.PlayerMode != "jessibuca" {
		t.Fatalf("unexpected fast playback result: %+v", pbFast)
	}

	// 3. No recordings -> EmptyReason == "NO_RECORDING" and PlayerMode reflects adapter config
	emptySearch = true
	cases := []struct {
		name      string
		extraJSON string
		wantMode  string
		wantProto string
	}{
		{name: "jessibuca configured", extraJSON: `{"preferredPlayerMode":"jessibuca"}`, wantMode: "jessibuca", wantProto: "wss"},
		{name: "default empty config", extraJSON: `{}`, wantMode: "jessibuca", wantProto: "wss"},
		{name: "mp4 configured", extraJSON: `{"preferredPlayerMode":"mp4"}`, wantMode: "mp4", wantProto: "mp4"},
		{name: "go2rtc-mse configured", extraJSON: `{"preferredPlayerMode":"go2rtc-mse"}`, wantMode: "go2rtc-mse", wantProto: "wss"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			searchCalls, playbackCalls = 0, 0
			a, err := NewVideoGatewayAdapter(srv.URL, "https://isc.gzyaowei.cn:18443/at-media", "secret-key", "hmac-sec", "AOTOU", tc.extraJSON)
			if err != nil {
				t.Fatalf("NewVideoGatewayAdapter failed: %v", err)
			}
			a.nowFn = func() time.Time { return now }
			res, err := a.GetPlaybackStreamWithOptions(ctx, "vg-1", now, now.Add(time.Hour), domain.PlaybackOptions{Protocol: "wss"})
			if err != nil {
				t.Fatalf("GetPlaybackStreamWithOptions empty failed: %v", err)
			}
			if searchCalls != 1 || playbackCalls != 0 {
				t.Fatalf("expected 1 search and 0 playback calls, got search=%d playback=%d", searchCalls, playbackCalls)
			}
			if res.EmptyReason != "NO_RECORDING" {
				t.Fatalf("expected EmptyReason=NO_RECORDING, got %q", res.EmptyReason)
			}
			if res.PlayerMode != tc.wantMode || res.Protocol != tc.wantProto {
				t.Fatalf("expected mode/proto=%s/%s, got %s/%s", tc.wantMode, tc.wantProto, res.PlayerMode, res.Protocol)
			}
		})
	}
}

func TestVideoGatewayAdapterWallClockZDecoupledSearchAndSnap(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	var gotSearchReq, gotPBReq map[string]any
	var returnSegs []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/recordings/search":
			_ = json.NewDecoder(r.Body).Decode(&gotSearchReq)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"msg":  "success",
				"data": map[string]any{"count": len(returnSegs), "items": returnSegs},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/channels/1/playback":
			_ = json.NewDecoder(r.Body).Decode(&gotPBReq)
			_, _ = w.Write([]byte(`{"code":200,"msg":"success","data":{"channel_id":1,"channel_name":"模房","stream_name":"pb_wc","ws":"ws://10.77.0.2:1984/api/ws?src=pb_wc","ws_flv":"ws://10.77.0.2:8080/api/v1/stream/ws-flv?src=pb_wc","mp4":"http://10.77.0.2:1984/api/stream.mp4?src=pb_wc"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Default wallClockZ=true + decoupled search window + gap snapping
	a, err := NewVideoGatewayAdapter(srv.URL, "https://isc.gzyaowei.cn:18443/at-media", "secret", "hmac", "AOTOU", `{}`)
	if err != nil {
		t.Fatalf("NewVideoGatewayAdapter failed: %v", err)
	}
	dayStart := time.Date(2026, 12, 29, 0, 0, 0, 0, loc)
	dayEnd := time.Date(2026, 12, 29, 11, 4, 0, 0, loc)
	reqStart := time.Date(2026, 12, 29, 10, 49, 0, 0, loc)
	returnSegs = []map[string]any{
		{"track_id": "101", "start_time": "2026-12-29T08:00:00Z", "end_time": "2026-12-29T09:30:00Z"},
		{"track_id": "101", "start_time": "2026-12-29T09:30:00Z", "end_time": "2026-12-29T10:27:16Z"},
	}

	res, err := a.GetPlaybackStreamWithOptions(context.Background(), "vg-1", reqStart, dayEnd, domain.PlaybackOptions{
		Protocol:        "wss",
		SearchBeginTime: &dayStart,
		SearchEndTime:   &dayEnd,
	})
	if err != nil {
		t.Fatalf("GetPlaybackStreamWithOptions failed: %v", err)
	}
	if gotSearchReq["start_time"] != "2026-12-29T00:00:00Z" || gotSearchReq["end_time"] != "2026-12-29T11:04:00Z" {
		t.Fatalf("expected wall-clock Z full-day search, got %+v", gotSearchReq)
	}
	if gotSearchReq["max_results"].(float64) != 2000 {
		t.Fatalf("expected max_results=2000, got %v", gotSearchReq["max_results"])
	}
	if len(res.Segments) != 2 || res.Segments[1].EndTime != "2026-12-29 10:27:16" {
		t.Fatalf("expected wall-clock Z segment parsed without +8h shift, got %+v", res.Segments)
	}
	// reqStart (10:49) is past last segment end (10:27:16) -> snaps to 10:26:16 (60s before end)
	if gotPBReq["start_time"] != "2026-12-29T10:26:16Z" || gotPBReq["end_time"] != "2026-12-29T11:04:00Z" {
		t.Fatalf("expected snapped wall-clock Z playback start, got %+v", gotPBReq)
	}
	if res.BeginTime != "2026-12-29 10:26:16" || res.EmptyReason != "" {
		t.Fatalf("expected BeginTime snapped to 10:26:16 with non-empty stream, got %+v", res)
	}

	// 2. Explicit wallClockZ=false falls back to true UTC conversion
	aUTC, err := NewVideoGatewayAdapter(srv.URL, "https://isc.gzyaowei.cn:18443/at-media", "secret", "hmac", "AOTOU", `{"wallClockZ":false}`)
	if err != nil {
		t.Fatalf("NewVideoGatewayAdapter utc failed: %v", err)
	}
	returnSegs = []map[string]any{
		{"track_id": "101", "start_time": "2026-12-29T01:00:00Z", "end_time": "2026-12-29T04:00:00Z"},
	}
	resUTC, err := aUTC.GetPlaybackStreamWithOptions(context.Background(), "vg-1", reqStart, dayEnd, domain.PlaybackOptions{
		Protocol:        "wss",
		SearchBeginTime: &dayStart,
		SearchEndTime:   &dayEnd,
	})
	if err != nil {
		t.Fatalf("GetPlaybackStreamWithOptions utc failed: %v", err)
	}
	if gotSearchReq["start_time"] != "2026-12-28T16:00:00Z" || gotSearchReq["end_time"] != "2026-12-29T03:04:00Z" {
		t.Fatalf("expected true UTC search when wallClockZ=false, got %+v", gotSearchReq)
	}
	if resUTC.Segments[0].BeginTime != "2026-12-29 09:00:00" || resUTC.Segments[0].EndTime != "2026-12-29 12:00:00" {
		t.Fatalf("expected UTC->Shanghai +8h parse when wallClockZ=false, got %+v", resUTC.Segments)
	}
	if gotPBReq["start_time"] != "2026-12-29T02:49:00Z" {
		t.Fatalf("expected true UTC playback start, got %+v", gotPBReq)
	}
	if _, hasSpeed := gotPBReq["speed"]; hasSpeed {
		t.Fatalf("expected speed omitted at 1x, got %+v", gotPBReq)
	}

	// 3. Explicit speed=4 forwards speed to /playback
	_, err = a.GetPlaybackStreamWithOptions(context.Background(), "vg-1", reqStart, dayEnd, domain.PlaybackOptions{
		Protocol:          "wss",
		SkipSegmentSearch: true,
		Speed:             4,
	})
	if err != nil {
		t.Fatalf("GetPlaybackStreamWithOptions speed=4 failed: %v", err)
	}
	if sp, ok := gotPBReq["speed"].(float64); !ok || sp != 4 {
		t.Fatalf("expected speed=4 forwarded, got %+v", gotPBReq)
	}
}
