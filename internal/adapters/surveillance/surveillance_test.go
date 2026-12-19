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
	require.Equal(t, "wss://media.gzyaowei.cn:8443/proxy/192.168.10.20:559/openUrl/abc123XYZ?beginTime=20261216T080000&endTime=20261216T080500", got)

	// Already proxied wss URL must not double-wrap /proxy/
	gotNoDouble, err := RewriteMediaWSSURL("wss://192.168.7.250:6014/proxy/192.168.7.250:559/openUrl/abc", "wss://isc.gzyaowei.cn:18443")
	require.NoError(t, err)
	require.Equal(t, "wss://isc.gzyaowei.cn:18443/proxy/192.168.7.250:559/openUrl/abc", gotNoDouble)

	// LAN direct ws:// URL must not wrap /proxy/
	gotLAN, err := RewriteMediaWSSURL("ws://192.168.7.250:559/openUrl/abc", "ws://192.168.7.250:559")
	require.NoError(t, err)
	require.Equal(t, "ws://192.168.7.250:559/openUrl/abc", gotLAN)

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

	// Accept /media/, /sms/, .m3u8, .flv
	for _, p := range []string{
		"ws://10.0.0.1:559/media/cam01?token=t1",
		"wss://10.0.0.1:559/sms/cam02?token=t2",
		"wss://10.0.0.1:559/live/cam03.m3u8?a=1",
		"ws://10.0.0.1:559/live/cam04.flv?a=2",
	} {
		out, e := RewriteMediaWSSURL(p, "wss://media.gzyaowei.cn:8443")
		require.NoError(t, e, p)
		require.True(t, strings.HasPrefix(out, "wss://media.gzyaowei.cn:8443/proxy/10.0.0.1:559/"), out)
	}

	// Reject path traversal
	_, err = RewriteMediaWSSURL("wss://10.0.0.1:559/openUrl/../secret", "wss://media.gzyaowei.cn")
	require.Error(t, err)
	_, err = RewriteMediaWSSURL("wss://10.0.0.1:559/openUrl/%2e%2e/secret", "wss://media.gzyaowei.cn")
	require.Error(t, err)

	// RewriteMediaStreamURL supports http/https HLS rewrite
	hlsOut, err := RewriteMediaStreamURL("http://192.168.1.50:83/openUrl/hls123/index.m3u8?t=1", "https://media.gzyaowei.cn:8443", "hls")
	require.NoError(t, err)
	require.Equal(t, "https://media.gzyaowei.cn:8443/openUrl/hls123/index.m3u8?t=1", hlsOut)
	_, err = RewriteMediaStreamURL("http://192.168.1.50:83/openUrl/hls123/index.m3u8", "wss://media.gzyaowei.cn:8443", "hls")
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
	require.Equal(t, "wss://wss.gzyaowei.cn:8443/proxy/192.168.1.99:559/openUrl/previewToken123?stream=sub", preview.URL)

	begin := time.Date(2026, 12, 16, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	end := begin.Add(15 * time.Second)
	playback, err := adapter.GetPlaybackStream(ctx, "CAM-01", begin, end, "wss")
	require.NoError(t, err)
	require.Equal(t, "wss://wss.gzyaowei.cn:8443/proxy/10.0.0.5:559/openUrl/playbackToken456", playback.URL)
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

	// Verify MockAdapter.GetPlaybackStream populates UTC Z, RecordLocation=1, and 2 demo segments
	b := time.Date(2026, 12, 18, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	e := b.Add(10 * time.Minute)
	mockPB, err := mockP.GetPlaybackStream(context.Background(), "MOCK-XINHE-01", b, e, "")
	require.NoError(t, err)
	require.Equal(t, 1, mockPB.RecordLocation)
	require.Equal(t, "2026-12-18 09:00:00", mockPB.BeginTime)
	require.Equal(t, "2026-12-18 09:10:00", mockPB.EndTime)
	require.Equal(t, "2026-12-18T01:00:00Z", mockPB.BeginUTC)
	require.Equal(t, "2026-12-18T01:10:00Z", mockPB.EndUTC)
	require.Len(t, mockPB.Segments, 2)
}

func TestISCAdapter_ProExtraConfigV2NVRPlaybackAndSnapshot(t *testing.T) {
	const appKey = "29009988"
	const appSecret = "isc-pro-secret-xyz"

	var lastHost string
	var lastPreviewReq map[string]any
	var lastPlaybackReq map[string]any
	var nvrOnlineBatches []int
	validJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastHost = r.Host
		if r.Method == http.MethodGet && r.URL.Path == "/pic/snap.jpg" {
			w.Header().Set("Content-Type", "application/octet-stream") // test magic byte detection
			_, _ = w.Write(validJPEG)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/pic/bad.jpg" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>not an image</html>"))
			return
		}

		rawBody, _ := io.ReadAll(r.Body)
		var reqBody map[string]any
		_ = json.Unmarshal(rawBody, &reqBody)
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/artemis/api/resource/v1/regions":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":1,"list":[{"indexCode":"R_AT","name":"鳌头","parentIndexCode":"root","regionPath":"@root@R_AT@"}]}}`))
		case "/artemis/api/resource/v2/camera/search":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":1,"list":[{"cameraIndexCode":"CAM-V2-01","cameraName":"通道1","cameraType":1,"channelNo":7,"encodeDevIndexCode":"NVR-AT-01","regionIndexCode":"R_AT","regionPathName":"总公司/鳌头/包装车间","capabilitySet":"video,ptz"}]}}`))
		case "/artemis/api/resource/v1/encodeDevice/search":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":1,"list":[{"indexCode":"NVR-AT-01","name":"鳌头主NVR","devTypeCode":"iDS-8664NX","ip":"192.168.20.10","port":"8000","treatyType":"hiksdk_net","chanNum":64,"regionPathName":"总公司/鳌头"}]}}`))
		case "/artemis/api/nms/v1/online/encode_device/get":
			codes := reqBody["indexCodes"].([]any)
			nvrOnlineBatches = append(nvrOnlineBatches, len(codes))
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"list":[{"indexCode":"NVR-AT-01","online":1}]}}`))
		case "/artemis/api/video/v2/cameras/previewURLs":
			lastPreviewReq = reqBody
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"url":"ws://10.1.1.5:559/sms/liveToken"}}`))
		case "/artemis/api/video/v2/cameras/playbackURLs":
			lastPlaybackReq = reqBody
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"url":"ws://10.1.1.5:559/openUrl/pbToken","list":[{"beginTime":"2026-12-18T10:00:00.000+08:00","endTime":"2026-12-18T10:05:00.000+08:00","size":"123456"},{"beginTime":"2026-12-18T10:05:00.000+08:00","endTime":"2026-12-18T10:10:00.000+08:00","size":654321}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Default protocol should be "ws" when publicWssUrl != "", "wss" when empty.
	adapterNoPub, err := NewISCAdapter(srv.URL, "", appKey, appSecret, "ALL", "")
	require.NoError(t, err)
	require.Equal(t, "wss", adapterNoPub.defaultProtocol)

	extra := `{"insecureSkipVerify":false,"hostHeader":"isc.internal.yaowei","lanWssUrl":"ws://192.168.10.250:559"}`
	adapter, err := NewISCAdapter(srv.URL, "wss://media.gzyaowei.cn:8443", appKey, appSecret, "ALL", extra)
	require.NoError(t, err)
	require.Equal(t, "ws", adapter.defaultProtocol)
	require.Equal(t, "streamform=ps", adapter.streamExpand)
	require.Equal(t, 1, adapter.defaultRecordLocation)

	ctx := context.Background()
	cams, err := adapter.SyncCameras(ctx)
	require.NoError(t, err)
	require.Equal(t, "isc.internal.yaowei", lastHost)
	require.Len(t, cams, 1)
	require.Equal(t, "NVR-AT-01", cams[0].NVRCode)
	require.Equal(t, "AOTOU", cams[0].FactoryCode)
	require.Equal(t, 7, cams[0].ChannelNo)

	nvrs, err := adapter.SyncEncodeDevices(ctx)
	require.NoError(t, err)
	require.Len(t, nvrs, 1)
	require.Equal(t, "NVR-AT-01", nvrs[0].NVRCode)
	require.Equal(t, "AOTOU", nvrs[0].FactoryCode)
	require.Equal(t, 64, nvrs[0].ChannelCapacity)

	nvrStatus, err := adapter.GetEncodeDeviceOnlineStatus(ctx, []string{"NVR-AT-01"})
	require.NoError(t, err)
	require.Equal(t, []int{1}, nvrOnlineBatches)
	require.Equal(t, 1, nvrStatus["NVR-AT-01"])

	// Preview with routeMode=lan selects lanWssUrl and sends default ws + streamform=ps
	prev, err := adapter.GetPreviewStreamWithOptions(ctx, "CAM-V2-01", domain.PreviewOptions{StreamType: 1, RouteMode: "lan"})
	require.NoError(t, err)
	require.Equal(t, "ws", lastPreviewReq["protocol"])
	require.Equal(t, "streamform=ps", lastPreviewReq["expand"])
	require.Equal(t, "lan", prev.RouteMode)
	require.Equal(t, "ws://192.168.10.250:559/sms/liveToken", prev.URL)

	// Playback defaults to recordLocation=1, sends lockType, parses segments & UTC Z
	lockType := 1
	begin := time.Date(2026, 12, 18, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	end := begin.Add(10 * time.Minute)
	pb, err := adapter.GetPlaybackStreamWithOptions(ctx, "CAM-V2-01", begin, end, domain.PlaybackOptions{LockType: &lockType})
	require.NoError(t, err)
	require.Equal(t, float64(1), lastPlaybackReq["recordLocation"])
	require.Equal(t, float64(1), lastPlaybackReq["lockType"])
	require.Equal(t, "streamform=ps", lastPlaybackReq["expand"])
	require.Equal(t, 1, pb.RecordLocation)
	require.Equal(t, "public", pb.RouteMode)
	require.Equal(t, "wss://media.gzyaowei.cn:8443/proxy/10.1.1.5:559/openUrl/pbToken", pb.URL)
	require.Equal(t, "2026-12-18 10:00:00", pb.BeginTime)
	require.Equal(t, "2026-12-18T02:00:00Z", pb.BeginUTC)
	require.Equal(t, "2026-12-18T02:10:00Z", pb.EndUTC)
	require.Len(t, pb.Segments, 2)
	require.Equal(t, int64(123456), pb.Segments[0].Size)
	require.Equal(t, int64(654321), pb.Segments[1].Size)
	require.Equal(t, "2026-12-18T02:05:00Z", pb.Segments[0].EndUTC)

	// Snapshot download retries against baseURL on unreachable private host
	imgBytes, ct, err := adapter.DownloadSnapshotBytes(ctx, "http://127.0.0.1:1/pic/snap.jpg?sig=secret")
	require.NoError(t, err)
	require.Equal(t, "image/jpeg", ct)
	require.Equal(t, validJPEG, imgBytes)

	// Reject non-image payload
	_, _, err = adapter.DownloadSnapshotBytes(ctx, srv.URL+"/pic/bad.jpg")
	require.Error(t, err)
}

func TestISCAdapter_V2CameraFieldsCappedPaginationAndNMSFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		pageNo := int(req["pageNo"].(float64))

		switch r.URL.Path {
		case "/artemis/api/resource/v1/regions":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":1,"list":[{"indexCode":"REG-1","name":"新和车间","parentIndexCode":"root000000"}]}}`))
		case "/artemis/api/resource/v2/camera/search":
			// Simulate server-side capped page size (total=3, page1 returns 2, page2 returns 1 even when pageSize=500 requested)
			if pageNo == 1 {
				_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":3,"list":[
					{"indexCode":"CAM-V2-A","name":"一车间入口","chanNum":"1","parentIndexCode":"NVR-1","regionIndexCode":"REG-1","capability":"ptz,vss","status":1},
					{"indexCode":"CAM-V2-B","name":"二车间出口","chanNum":2,"parentIndexCode":"NVR-1","regionIndexCode":"REG-1","capability":"vss","status":"0"}
				]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":3,"list":[
				{"indexCode":"CAM-V2-C","name":"仓库通道","chanNum":3,"parentIndexCode":"NVR-2","regionIndexCode":"REG-1","capability":"vss"}
			]}}`))
		case "/artemis/api/resource/v1/encodeDevice/search":
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"total":2,"list":[
				{"indexCode":"NVR-1","name":"新和NVR1","ip":"192.168.7.245","status":1},
				{"indexCode":"NVR-2","name":"新和NVR2","ip":"192.168.7.246"}
			]}}`))
		case "/artemis/api/nms/v1/online/camera/get", "/artemis/api/nms/v1/online/encode_device/get":
			_, _ = w.Write([]byte(`{"code":"0x0240103a","msg":"No available service.The component maybe not installed.","data":null}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter, err := NewISCAdapter(srv.URL, "wss://isc.gzyaowei.cn:18443", "ak", "sk", "ALL", "")
	require.NoError(t, err)
	ctx := context.Background()

	cams, err := adapter.SyncCameras(ctx)
	require.NoError(t, err)
	require.Len(t, cams, 3)
	require.Equal(t, "CAM-V2-A", cams[0].CameraIndexCode)
	require.Equal(t, "一车间入口", cams[0].CameraName)
	require.Equal(t, "NVR-1", cams[0].NVRCode)
	require.True(t, cams[0].PTZSupported)
	require.Equal(t, "CAM-V2-C", cams[2].CameraIndexCode)
	require.Equal(t, "NVR-2", cams[2].NVRCode)
	require.Equal(t, 3, cams[2].ChannelNo)

	// NMS unavailable -> falls back cleanly to iRDS v2/camera/search & encodeDevice/search
	camOnline, err := adapter.GetOnlineStatus(ctx, []string{"CAM-V2-A", "CAM-V2-B", "CAM-V2-C", "CAM-MISSING"})
	require.NoError(t, err)
	require.Equal(t, 1, camOnline["CAM-V2-A"])
	require.Equal(t, 0, camOnline["CAM-V2-B"])
	require.Equal(t, 1, camOnline["CAM-V2-C"])
	require.Equal(t, 0, camOnline["CAM-MISSING"])

	nvrOnline, err := adapter.GetEncodeDeviceOnlineStatus(ctx, []string{"NVR-1", "NVR-2", "NVR-MISSING"})
	require.NoError(t, err)
	require.Equal(t, 1, nvrOnline["NVR-1"])
	require.Equal(t, 1, nvrOnline["NVR-2"])
	require.Equal(t, 0, nvrOnline["NVR-MISSING"])
}

func TestISCAdapter_EventSubscriptionAndPrivateSnapshotRewrite(t *testing.T) {
	var subPath, viewPath, unsubPath string
	var subReq map[string]any
	validJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	var picHit int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/pic") {
			atomic.AddInt32(&picHit, 1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPEG)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/artemis/api/eventService/v1/eventSubscriptionByEventTypes":
			subPath = r.URL.Path
			subReq = body
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":null}`))
		case "/artemis/api/eventService/v1/eventSubscriptionView":
			viewPath = r.URL.Path
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":{"detail":[{"eventTypes":[131585,131588],"eventDest":"http://192.168.8.111:18080/isc-event"}]}}`))
		case "/artemis/api/eventService/v1/eventUnSubscriptionByEventTypes":
			unsubPath = r.URL.Path
			_, _ = w.Write([]byte(`{"code":"0","msg":"success","data":null}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter, err := NewISCAdapter(srv.URL, "wss://isc.gzyaowei.cn:18443", "ak", "sk", "ALL", "")
	require.NoError(t, err)
	ctx := context.Background()

	require.NoError(t, adapter.SubscribeEvents(ctx, domain.ISCEventSubscriptionSpec{
		EventTypes: []int{131585, 131588},
		EventDest:  "http://192.168.8.111:18080/isc-event?token=abc",
		SubType:    0,
		EventLvl:   []int{1, 2, 3},
	}))
	require.Equal(t, "/artemis/api/eventService/v1/eventSubscriptionByEventTypes", subPath)
	require.Equal(t, float64(0), subReq["subType"])

	items, err := adapter.GetEventSubscriptions(ctx)
	require.NoError(t, err)
	require.Equal(t, "/artemis/api/eventService/v1/eventSubscriptionView", viewPath)
	require.Len(t, items, 1)
	require.Equal(t, []int{131585, 131588}, items[0].EventTypes)

	require.NoError(t, adapter.UnsubscribeEvents(ctx, []int{131585, 131588}))
	require.Equal(t, "/artemis/api/eventService/v1/eventUnSubscriptionByEventTypes", unsubPath)

	// Relative /pic?... resolves against baseURL
	data, ct, err := adapter.DownloadSnapshotBytes(ctx, "/pic?=test123")
	require.NoError(t, err)
	require.Equal(t, "image/jpeg", ct)
	require.Equal(t, validJPEG, data)
	require.Equal(t, int32(1), atomic.LoadInt32(&picHit))
}
