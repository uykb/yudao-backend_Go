package surveillance

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	domain "yw-attendance-engine/internal/domain/surveillance"
)

func TestRewriteMediaWSSURL(t *testing.T) {
	raw := "wss://192.168.10.20:559/openUrl/abc123XYZ?beginTime=20261216T080000&endTime=20261216T080500"
	got, err := RewriteMediaWSSURL(raw, "wss://media.gzyaowei.cn:8443")
	require.NoError(t, err)
	require.Equal(t, "wss://media.gzyaowei.cn:8443/openUrl/abc123XYZ?beginTime=20261216T080000&endTime=20261216T080500", got)

	// Without publicWSS keeps original scheme/host
	gotSame, err := RewriteMediaWSSURL(raw, "")
	require.NoError(t, err)
	require.Equal(t, raw, gotSame)

	// Reject non-ws/wss and missing /openUrl/
	_, err = RewriteMediaWSSURL("https://192.168.10.20/openUrl/abc", "wss://media.gzyaowei.cn")
	require.Error(t, err)
	_, err = RewriteMediaWSSURL("wss://192.168.10.20/live/stream1", "wss://media.gzyaowei.cn")
	require.Error(t, err)
	_, err = RewriteMediaWSSURL(raw, "https://media.gzyaowei.cn")
	require.Error(t, err)
}

func TestVerifyEdgeWebhookSignature(t *testing.T) {
	now := time.Unix(1765850000, 0)
	secret := "super-secret-edge-key"
	nonce := "nonce-123456"
	body := []byte(`{"event_id":"evt_1","camera_index_code":"CAM01"}`)
	tsValid := strconv.FormatInt(now.Unix()-120, 10)
	sig := SignEdgeWebhookPayload(secret, tsValid, nonce, body)

	require.NoError(t, VerifyEdgeWebhookSignature(secret, tsValid, nonce, body, sig, now))

	// Expired (>300s)
	tsExpired := strconv.FormatInt(now.Unix()-301, 10)
	require.Error(t, VerifyEdgeWebhookSignature(secret, tsExpired, nonce, body, SignEdgeWebhookPayload(secret, tsExpired, nonce, body), now))

	// Future (>300s)
	tsFuture := strconv.FormatInt(now.Unix()+305, 10)
	require.Error(t, VerifyEdgeWebhookSignature(secret, tsFuture, nonce, body, SignEdgeWebhookPayload(secret, tsFuture, nonce, body), now))

	// Tampered body or wrong secret or bad prefix
	require.Error(t, VerifyEdgeWebhookSignature(secret, tsValid, nonce, []byte(`{"event_id":"tampered"}`), sig, now))
	require.Error(t, VerifyEdgeWebhookSignature("wrong-secret", tsValid, nonce, body, sig, now))
	require.Error(t, VerifyEdgeWebhookSignature(secret, tsValid, nonce, body, strings.TrimPrefix(sig, "v1="), now))
	require.Error(t, VerifyEdgeWebhookSignature(secret, tsValid, "", body, sig, now))
}

func TestISCAdapter_ArtemisSignaturePaginationBatchingAndStreams(t *testing.T) {
	const appKey = "29001122"
	const appSecret = "isc-secret-abc-999"

	var onlineBatchSizes []int
	var lastPlaybackReq map[string]any
	var ptzCalled int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify Artemis HMAC-SHA256 signature (strictly no blank Content-MD5/Date newlines)
		gotKey := r.Header.Get("X-Ca-Key")
		gotNonce := r.Header.Get("X-Ca-Nonce")
		gotTS := r.Header.Get("X-Ca-Timestamp")
		gotSigHeaders := r.Header.Get("X-Ca-Signature-Headers")
		gotSig := r.Header.Get("X-Ca-Signature")
		require.Equal(t, appKey, gotKey)
		require.NotEmpty(t, gotNonce)
		require.NotEmpty(t, gotTS)
		require.Equal(t, "x-ca-key,x-ca-nonce,x-ca-timestamp", gotSigHeaders)

		expectedStr := fmt.Sprintf("POST\n%s\n%s\nx-ca-key:%s\nx-ca-nonce:%s\nx-ca-timestamp:%s\n%s",
			r.Header.Get("Accept"), r.Header.Get("Content-Type"), gotKey, gotNonce, gotTS, r.URL.RequestURI())
		mac := hmac.New(sha256.New, []byte(appSecret))
		mac.Write([]byte(expectedStr))
		require.Equal(t, base64.StdEncoding.EncodeToString(mac.Sum(nil)), gotSig)

		rawBody, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var reqBody map[string]any
		_ = json.Unmarshal(rawBody, &reqBody)

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/artemis/api/resource/v1/regions":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":2,"list":[{"indexCode":"REG_XH","name":"新和印刷车间","parentIndexCode":"root"},{"indexCode":"REG_AT","name":"鳌头成品仓库","parentIndexCode":"root"}]}}`))
		case "/artemis/api/resource/v1/cameras":
			pageNo := int(reqBody["pageNo"].(float64))
			if pageNo == 1 {
				// Simulate full page of 500 items when total=501? Easier: total=2 with pageSize=500 returns 2.
				_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":2,"pageNo":1,"pageSize":500,"list":[{"cameraIndexCode":"CAM-01","cameraName":"新和印刷机1","cameraType":1,"channelNo":"1","regionIndexCode":"REG_XH","capabilitySet":"video,ptz","installLocation":"一车间"},{"cameraIndexCode":"CAM-02","cameraName":"鳌头成品仓1","cameraType":0,"channelNo":"2","regionIndexCode":"REG_AT","capabilitySet":"video","installLocation":"成品仓"}]}}`))
			}
		case "/artemis/api/nms/v1/online/camera/get":
			codes := reqBody["indexCodes"].([]any)
			onlineBatchSizes = append(onlineBatchSizes, len(codes))
			type item struct {
				IndexCode string `json:"indexCode"`
				Online    int    `json:"online"`
			}
			items := make([]item, 0, len(codes))
			for idx, c := range codes {
				st := 1
				if idx%2 == 1 {
					st = 0
				}
				items = append(items, item{IndexCode: c.(string), Online: st})
			}
			b, _ := json.Marshal(map[string]any{"code": "0", "msg": "success", "data": map[string]any{"list": items}})
			_, _ = w.Write(b)
		case "/artemis/api/video/v2/cameras/previewURLs":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"url":"wss://192.168.1.99:559/openUrl/previewToken123?stream=sub"}}`))
		case "/artemis/api/video/v2/cameras/playbackURLs":
			lastPlaybackReq = reqBody
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"url":"ws://10.0.0.5:559/openUrl/playbackToken456"}}`))
		case "/artemis/api/video/v1/ptzs/controlling":
			atomic.AddInt32(&ptzCalled, 1)
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":null}`))
		case "/artemis/api/video/v1/manualCapture":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"picUrl":"https://isc.local/pic/cap1.jpg"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter, err := NewISCAdapter(srv.URL, "wss://wss.gzyaowei.cn:8443", appKey, appSecret, "ALL", "")
	require.NoError(t, err)
	ctx := context.Background()

	require.NoError(t, adapter.TestConnection(ctx))

	cams, err := adapter.SyncCameras(ctx)
	require.NoError(t, err)
	require.Len(t, cams, 2)
	require.Equal(t, "XINHE", cams[0].FactoryCode)
	require.True(t, cams[0].PTZSupported)
	require.Equal(t, "AOTOU", cams[1].FactoryCode)
	require.False(t, cams[1].PTZSupported)

	// 250 camera codes -> 2 batches (200 + 50)
	codes := make([]string, 250)
	for i := range codes {
		codes[i] = fmt.Sprintf("CAM-%03d", i)
	}
	statusMap, err := adapter.GetOnlineStatus(ctx, codes)
	require.NoError(t, err)
	require.Len(t, statusMap, 250)
	require.Equal(t, []int{200, 50}, onlineBatchSizes)
	require.Equal(t, 1, statusMap["CAM-000"])
	require.Equal(t, 0, statusMap["CAM-001"])

	preview, err := adapter.GetPreviewStream(ctx, "CAM-01", 1, "wss")
	require.NoError(t, err)
	require.Equal(t, "h5player", preview.PlayerMode)
	require.Equal(t, "wss://wss.gzyaowei.cn:8443/openUrl/previewToken123?stream=sub", preview.URL)

	begin := time.Date(2026, 12, 16, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	end := begin.Add(15 * time.Second)
	playback, err := adapter.GetPlaybackStream(ctx, "CAM-01", begin, end, "wss")
	require.NoError(t, err)
	require.Equal(t, "wss://wss.gzyaowei.cn:8443/openUrl/playbackToken456", playback.URL)
	require.Equal(t, "2026-12-16T10:00:00.000+08:00", lastPlaybackReq["beginTime"])
	require.Equal(t, "2026-12-16T10:00:15.000+08:00", lastPlaybackReq["endTime"])

	require.NoError(t, adapter.PTZControl(ctx, domain.PTZCommand{CameraIndexCode: "CAM-01", Command: "LEFT", Action: 0, Speed: 60}))
	require.Equal(t, int32(1), atomic.LoadInt32(&ptzCalled))

	snap, err := adapter.CaptureSnapshot(ctx, "CAM-01")
	require.NoError(t, err)
	require.Equal(t, "https://isc.local/pic/cap1.jpg", snap.ImageURL)
}

func TestMockAndMediaMTXProviders(t *testing.T) {
	mockP, err := NewProvider(domain.ProviderConfig{ProviderCode: "mock"}, "")
	require.NoError(t, err)
	require.Equal(t, "mock", mockP.Code())
	require.NoError(t, mockP.TestConnection(context.Background()))
	stream, err := mockP.GetPreviewStream(context.Background(), "MOCK-XINHE-01", 1, "")
	require.NoError(t, err)
	require.Equal(t, "mock", stream.PlayerMode)

	mtxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v3/paths/list", r.URL.Path)
		_, _ = w.Write([]byte(`{"items":[{"name":"xinhe-cam-01","ready":true},{"name":"xinhe-cam-02","ready":false}]}`))
	}))
	defer mtxSrv.Close()

	mtxP, err := NewProvider(domain.ProviderConfig{
		ProviderCode: "mediamtx",
		APIBaseURL:   mtxSrv.URL,
		PublicWSSURL: "https://webrtc.gzyaowei.cn",
		FactoryCode:  "XINHE",
	}, "")
	require.NoError(t, err)
	require.NoError(t, mtxP.TestConnection(context.Background()))
	cams, err := mtxP.SyncCameras(context.Background())
	require.NoError(t, err)
	require.Len(t, cams, 2)
	mtxStream, err := mtxP.GetPreviewStream(context.Background(), "xinhe-cam-01", 0, "")
	require.NoError(t, err)
	require.Equal(t, "webrtc", mtxStream.PlayerMode)
	require.Equal(t, "https://webrtc.gzyaowei.cn/xinhe-cam-01/whep", mtxStream.URL)
}
