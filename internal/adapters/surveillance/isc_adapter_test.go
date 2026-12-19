package surveillance

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestISCAdapter_CaptureSnapshotBytes_RTSPRelayAndFallback(t *testing.T) {
	validJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01}

	var relayCalls int32
	var gotToken string
	var failFirstRelay atomic.Bool
	failFirstRelay.Store(true)

	var seenStreams []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/artemis/api/video/v2/cameras/previewURLs":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.Equal(t, "rtsp", body["protocol"])
			if st, ok := body["streamType"].(float64); ok {
				seenStreams = append(seenStreams, int(st))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"url":"rtsp://192.168.7.250:554/openUrl/test123"}}`))
		case "/_snap":
			gotToken = r.Header.Get("X-Snap-Token")
			raw, _ := io.ReadAll(r.Body)
			require.Contains(t, string(raw), "rtsp://192.168.7.250:554/openUrl/test123")
			n := atomic.AddInt32(&relayCalls, 1)
			if failFirstRelay.Load() && n == 1 {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"ok":false,"error":"substream failed"}`))
				return
			}
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPEG)
		case "/artemis/api/video/v1/manualCapture":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"picUrl":"/pic?=legacy"}}`))
		case "/pic":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPEG)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Relay enabled: streamType=1 fails once -> auto-fallback to streamType=0 succeeds
	extra := `{"snapProxyUrl":"` + srv.URL + `/_snap","snapProxyToken":"relay-secret-tok"}`
	adapter, err := NewISCAdapter(srv.URL, "wss://isc.example.com:18443", "ak", "sk", "XINHE", extra)
	require.NoError(t, err)

	img, ct, src, err := adapter.CaptureSnapshotBytes(context.Background(), "cam-1", -1)
	require.NoError(t, err)
	require.Equal(t, validJPEG, img)
	require.Equal(t, "image/jpeg", ct)
	require.Equal(t, "rtsp-relay://stream0", src)
	require.Equal(t, "relay-secret-tok", gotToken)
	require.Equal(t, []int{1, 0}, seenStreams)

	// 2. Relay unconfigured: falls back cleanly to manualCapture + DownloadSnapshotBytes
	t.Setenv("SURV_RTSP_SNAP_URL", "")
	t.Setenv("SURV_RTSP_SNAP_TOKEN", "")
	legacy, err := NewISCAdapter(srv.URL, "wss://isc.example.com:18443", "ak", "sk", "XINHE", "")
	require.NoError(t, err)
	img2, ct2, src2, err := legacy.CaptureSnapshotBytes(context.Background(), "cam-1", 1)
	require.NoError(t, err)
	require.Equal(t, validJPEG, img2)
	require.Equal(t, "image/jpeg", ct2)
	require.Equal(t, "/pic?=legacy", src2)
}
