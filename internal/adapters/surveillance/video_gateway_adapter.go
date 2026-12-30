package surveillance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"yw-attendance-engine/internal/adapters/db"
	domain "yw-attendance-engine/internal/domain/surveillance"
)

const (
	vgMaxSnapshotBytes = 5 << 20 // 5 MiB
	vgPreviewTTL       = 10 * time.Minute
	vgPlaybackTTL      = 30 * time.Minute
	vgPageSize         = 100
)

// sharedVGHTTPClient reuses connections across per-camera provider instances to avoid FD leaks.
var sharedVGHTTPClient = &http.Client{
	Timeout: 20 * time.Second,
	Transport: &http.Transport{
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
	},
}

type videoGatewayExtraConfig struct {
	LanMediaURL     string            `json:"lanMediaUrl"`
	PreferredPlayer string            `json:"preferredPlayerMode"`
	NVRAliases      map[string]string `json:"nvrAliases"`
	SyncIncludeSub  *bool             `json:"syncIncludeSubStream"`
	WallClockZ      *bool             `json:"wallClockZ"`
}

func (a *VideoGatewayAdapter) useWallClockZ() bool {
	return a.extra.WallClockZ == nil || *a.extra.WallClockZ
}

// formatVGTime formats timestamps for Hikvision DS-8864N-R8(C) NVR APIs.
// When wallClockZ is enabled (default), China local wall-clock time is formatted with a literal 'Z'
// suffix instead of true UTC to match the NVR firmware's clock convention.
func formatVGTime(t time.Time, loc *time.Location, wallClockZ bool) string {
	if wallClockZ {
		return t.In(loc).Format("2006-01-02T15:04:05Z")
	}
	return t.UTC().Format(time.RFC3339)
}

func parseVGTime(raw string, loc *time.Location, wallClockZ bool) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if wallClockZ {
		trimmed := strings.TrimSuffix(strings.TrimSuffix(s, "Z"), "z")
		for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05"} {
			if t, err := time.ParseInLocation(layout, trimmed, loc); err == nil {
				return t, nil
			}
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.In(loc), nil
		}
		return time.Time{}, fmt.Errorf("invalid wall-clock time: %q", raw)
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, err
	}
	return t.In(loc), nil
}

// VideoGatewayAdapter connects yw-attendance-engine to an external video-gateway + go2rtc instance
// (e.g. AOTOU OneCloud 100.97.60.100 reached via 192.168.8.111 edge proxy).
type VideoGatewayAdapter struct {
	apiBaseURL      string
	publicMediaBase string
	apiKey          string
	mediaSignSecret string
	factoryCode     string
	extra           videoGatewayExtraConfig
	client          *http.Client
	nowFn           func() time.Time
}

func NewVideoGatewayAdapter(apiBaseURL, publicMediaBase, apiKey, mediaSignSecret, factoryCode, extraJSON string) (*VideoGatewayAdapter, error) {
	api := strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	if api == "" {
		return nil, errors.New("video_gateway apiBaseUrl 不能为空")
	}
	fc := strings.ToUpper(strings.TrimSpace(factoryCode))
	if fc == "" || fc == "ALL" {
		fc = "AOTOU"
	}
	var extra videoGatewayExtraConfig
	if raw := strings.TrimSpace(extraJSON); raw != "" && raw != "{}" {
		_ = json.Unmarshal([]byte(raw), &extra)
	}
	return &VideoGatewayAdapter{
		apiBaseURL:      api,
		publicMediaBase: strings.TrimRight(strings.TrimSpace(publicMediaBase), "/"),
		apiKey:          strings.TrimSpace(apiKey),
		mediaSignSecret: strings.TrimSpace(mediaSignSecret),
		factoryCode:     fc,
		extra:           extra,
		client:          sharedVGHTTPClient,
		nowFn:           time.Now,
	}, nil
}

func (a *VideoGatewayAdapter) Code() string { return "video_gateway" }

func (a *VideoGatewayAdapter) selectMediaBase(routeMode string) string {
	if strings.EqualFold(strings.TrimSpace(routeMode), "lan") && strings.TrimSpace(a.extra.LanMediaURL) != "" {
		return strings.TrimRight(strings.TrimSpace(a.extra.LanMediaURL), "/")
	}
	return a.publicMediaBase
}

func (a *VideoGatewayAdapter) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.apiBaseURL+path, bodyReader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.apiKey != "" {
		req.Header.Set("X-API-Key", a.apiKey)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("video_gateway %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("video_gateway read %s: %w", path, err)
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if resp.StatusCode >= 400 {
			return fmt.Errorf("video_gateway HTTP %d on %s", resp.StatusCode, path)
		}
		return nil
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("video_gateway invalid JSON (HTTP %d) on %s", resp.StatusCode, path)
	}
	if resp.StatusCode >= 400 || (env.Code != 0 && env.Code != 200) {
		msg := strings.TrimSpace(env.Msg)
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("video_gateway API error [%d] on %s: %s", env.Code, path, msg)
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("video_gateway decode data on %s: %w", path, err)
		}
	}
	return nil
}

func formatVGCameraCode(id int) string {
	return fmt.Sprintf("vg-%d", id)
}

func parseVGChannelID(code string) (int, error) {
	c := strings.TrimSpace(code)
	c = strings.TrimPrefix(c, "vg-")
	id, err := strconv.Atoi(c)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("非法的 video_gateway 通道编码: %q", code)
	}
	return id, nil
}

func vgNVRCode(ip string) string {
	return "AOTOU-NVR-" + strings.TrimSpace(ip)
}

func vgRegionCode(ip string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(ip), ".", "_")
	return "AOTOU_NVR_" + clean
}

type vgNVRItem struct {
	NVRIP           string `json:"nvr_ip"`
	Model           string `json:"model"`
	SourceType      string `json:"source_type"`
	MaxChannels     int    `json:"max_channels"`
	TotalChannels   int    `json:"total_channels"`
	OnlineChannels  int    `json:"online_channels"`
	OfflineChannels int    `json:"offline_channels"`
	ISAPIPTZEnabled bool   `json:"isapi_ptz_enabled"`
}

type vgChannelItem struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	SourceType  string `json:"source_type"`
	StreamName  string `json:"stream_name"`
	NVRIP       string `json:"nvr_ip"`
	NVRChannel  int    `json:"nvr_channel"`
	Status      string `json:"status"`
	Description string `json:"description"`
}

type vgPlayResult struct {
	ChannelID   int    `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	StreamName  string `json:"stream_name"`
	StreamType  string `json:"stream_type"`
	WebRTC      string `json:"webrtc"`
	MSE         string `json:"mse"`
	WS          string `json:"ws"`
	WSFlv       string `json:"ws_flv"`
	MP4         string `json:"mp4"`
}

func (a *VideoGatewayAdapter) fetchNVRs(ctx context.Context) ([]vgNVRItem, error) {
	var res struct {
		Count int         `json:"count"`
		Items []vgNVRItem `json:"items"`
	}
	if err := a.doJSON(ctx, http.MethodGet, "/api/v1/nvrs", nil, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (a *VideoGatewayAdapter) fetchAllChannels(ctx context.Context) ([]vgChannelItem, error) {
	var all []vgChannelItem
	for page := 1; page <= 20; page++ {
		var res struct {
			Items    []vgChannelItem `json:"items"`
			Total    int             `json:"total"`
			Page     int             `json:"page"`
			PageSize int             `json:"page_size"`
		}
		path := fmt.Sprintf("/api/v1/channels?page=%d&page_size=%d", page, vgPageSize)
		if err := a.doJSON(ctx, http.MethodGet, path, nil, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Items...)
		if len(res.Items) < vgPageSize || (res.Total > 0 && len(all) >= res.Total) {
			break
		}
	}
	return all, nil
}

func (a *VideoGatewayAdapter) TestConnection(ctx context.Context) error {
	var health struct {
		Status string `json:"status"`
		Go2RTC string `json:"go2rtc"`
	}
	if err := a.doJSON(ctx, http.MethodGet, "/healthz", nil, &health); err != nil {
		return err
	}
	if !strings.EqualFold(health.Go2RTC, "up") {
		return fmt.Errorf("video_gateway go2rtc 状态异常: %q", health.Go2RTC)
	}
	// Also call authenticated endpoint to verify X-API-Key.
	_, err := a.fetchNVRs(ctx)
	return err
}

func (a *VideoGatewayAdapter) nvrDisplayName(ip string, idx int) string {
	if a.extra.NVRAliases != nil {
		if alias := strings.TrimSpace(a.extra.NVRAliases[ip]); alias != "" {
			return alias
		}
	}
	if idx > 0 {
		return fmt.Sprintf("鳌头 NVR-%d (%s)", idx, ip)
	}
	return fmt.Sprintf("鳌头 NVR (%s)", ip)
}

func (a *VideoGatewayAdapter) ListRegions(ctx context.Context) ([]domain.RegionInfo, error) {
	nvrs, err := a.fetchNVRs(ctx)
	if err != nil {
		return nil, err
	}
	regions := make([]domain.RegionInfo, 0, len(nvrs))
	for i, n := range nvrs {
		ip := strings.TrimSpace(n.NVRIP)
		if ip == "" {
			continue
		}
		name := a.nvrDisplayName(ip, i+1)
		regions = append(regions, domain.RegionInfo{
			RegionCode:  vgRegionCode(ip),
			RegionName:  name,
			ParentCode:  "",
			RegionPath:  name,
			FactoryCode: a.factoryCode,
		})
	}
	return regions, nil
}

func (a *VideoGatewayAdapter) SyncEncodeDevices(ctx context.Context) ([]domain.EncodeDeviceInfo, error) {
	nvrs, err := a.fetchNVRs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.EncodeDeviceInfo, 0, len(nvrs))
	for i, n := range nvrs {
		ip := strings.TrimSpace(n.NVRIP)
		if ip == "" {
			continue
		}
		cap := n.MaxChannels
		if cap <= 0 {
			cap = 64
		}
		out = append(out, domain.EncodeDeviceInfo{
			NVRCode:         vgNVRCode(ip),
			NVRName:         a.nvrDisplayName(ip, i+1),
			FactoryCode:     a.factoryCode,
			DeviceModel:     strings.TrimSpace(n.Model),
			IPAddress:       ip,
			Port:            80,
			AccessProtocol:  "go2rtc+isapi",
			ChannelCapacity: cap,
			ActiveChannels:  n.TotalChannels,
			RegionCode:      vgRegionCode(ip),
		})
	}
	return out, nil
}

func (a *VideoGatewayAdapter) GetEncodeDeviceOnlineStatus(ctx context.Context, deviceIndexCodes []string) (map[string]int, error) {
	nvrs, err := a.fetchNVRs(ctx)
	if err != nil {
		return nil, err
	}
	byCode := make(map[string]int, len(nvrs))
	for _, n := range nvrs {
		ip := strings.TrimSpace(n.NVRIP)
		if ip == "" {
			continue
		}
		if n.OnlineChannels > 0 {
			byCode[vgNVRCode(ip)] = 1
		} else {
			byCode[vgNVRCode(ip)] = 0
		}
	}
	out := make(map[string]int, len(deviceIndexCodes))
	for _, c := range deviceIndexCodes {
		out[c] = byCode[c]
	}
	return out, nil
}

func (a *VideoGatewayAdapter) SyncCameras(ctx context.Context) ([]domain.Camera, error) {
	nvrs, err := a.fetchNVRs(ctx)
	if err != nil {
		return nil, err
	}
	ptzByIP := make(map[string]bool, len(nvrs))
	nameByIP := make(map[string]string, len(nvrs))
	for i, n := range nvrs {
		ip := strings.TrimSpace(n.NVRIP)
		ptzByIP[ip] = n.ISAPIPTZEnabled
		nameByIP[ip] = a.nvrDisplayName(ip, i+1)
	}
	channels, err := a.fetchAllChannels(ctx)
	if err != nil {
		return nil, err
	}
	cams := make([]domain.Camera, 0, len(channels))
	for _, ch := range channels {
		ip := strings.TrimSpace(ch.NVRIP)
		online := 0
		if strings.EqualFold(ch.Status, "online") {
			online = 1
		}
		regName := nameByIP[ip]
		if regName == "" {
			regName = a.nvrDisplayName(ip, 0)
		}
		cams = append(cams, domain.Camera{
			NVRCode:         vgNVRCode(ip),
			FactoryCode:     a.factoryCode,
			RegionCode:      vgRegionCode(ip),
			RegionName:      regName,
			CameraIndexCode: formatVGCameraCode(ch.ID),
			CameraName:      strings.TrimSpace(ch.Name),
			ChannelNo:       ch.NVRChannel,
			Capability:      "go2rtc",
			PTZSupported:    ptzByIP[ip],
			InstallLocation: regName,
			Enabled:         true,
			Sort:            ch.ID,
			Remark:          strings.TrimSpace(ch.Description),
			OnlineStatus:    online,
		})
	}
	return cams, nil
}

func (a *VideoGatewayAdapter) GetOnlineStatus(ctx context.Context, cameraIndexCodes []string) (map[string]int, error) {
	channels, err := a.fetchAllChannels(ctx)
	if err != nil {
		return nil, err
	}
	byCode := make(map[string]int, len(channels))
	for _, ch := range channels {
		st := 0
		if strings.EqualFold(ch.Status, "online") {
			st = 1
		}
		byCode[formatVGCameraCode(ch.ID)] = st
	}
	if len(cameraIndexCodes) == 0 {
		return byCode, nil
	}
	out := make(map[string]int, len(cameraIndexCodes))
	for _, c := range cameraIndexCodes {
		out[c] = byCode[c]
	}
	return out, nil
}

func (a *VideoGatewayAdapter) buildStreamResult(camCode, camName, streamName string, streamType int, rawWS, rawMP4, rawWSFlv, routeMode string, ttl time.Duration, seekMode string) (*domain.StreamURLResult, error) {
	base := a.selectMediaBase(routeMode)
	now := a.nowFn()
	wsURL := ""
	mp4URL := ""
	wsFlvURL := ""
	var err error
	if strings.TrimSpace(rawWS) != "" {
		wsURL, err = RewriteGo2RTCMediaURL(rawWS, base, a.mediaSignSecret, ttl, now)
		if err != nil {
			return nil, fmt.Errorf("rewrite go2rtc ws url: %w", err)
		}
	}
	if strings.TrimSpace(rawMP4) != "" {
		mp4URL, err = RewriteGo2RTCMediaURL(rawMP4, base, a.mediaSignSecret, ttl, now)
		if err != nil {
			return nil, fmt.Errorf("rewrite go2rtc mp4 url: %w", err)
		}
	}
	if strings.TrimSpace(rawWSFlv) != "" {
		wsFlvURL, err = RewriteGo2RTCMediaURL(rawWSFlv, base, a.mediaSignSecret, ttl, now)
		if err != nil {
			return nil, fmt.Errorf("rewrite go2rtc ws_flv url: %w", err)
		}
	}
	pref := strings.ToLower(strings.TrimSpace(a.extra.PreferredPlayer))
	playerMode := "go2rtc-mse"
	protocol := "wss"
	primaryURL := wsURL
	fallbackURL := mp4URL
	switch {
	case pref == "mp4" && mp4URL != "":
		playerMode = "mp4"
		protocol = "mp4"
		primaryURL = mp4URL
		if wsURL != "" {
			fallbackURL = wsURL
		} else {
			fallbackURL = wsFlvURL
		}
	case pref == "go2rtc-mse" && wsURL != "":
		playerMode = "go2rtc-mse"
		protocol = "wss"
		primaryURL = wsURL
		fallbackURL = mp4URL
	case (pref == "" || pref == "jessibuca") && wsFlvURL != "":
		playerMode = "jessibuca"
		protocol = "wss"
		primaryURL = wsFlvURL
		if wsURL != "" {
			fallbackURL = wsURL
		} else {
			fallbackURL = mp4URL
		}
	case wsURL != "":
		playerMode = "go2rtc-mse"
		protocol = "wss"
		primaryURL = wsURL
		fallbackURL = mp4URL
	case mp4URL != "":
		playerMode = "mp4"
		protocol = "mp4"
		primaryURL = mp4URL
		fallbackURL = ""
	}
	renew := int(ttl.Seconds()) - 120
	if renew < 60 {
		renew = int(ttl.Seconds()) / 2
	}
	return &domain.StreamURLResult{
		CameraIndexCode: camCode,
		CameraName:      camName,
		ProviderCode:    a.Code(),
		PlayerMode:      playerMode,
		Protocol:        protocol,
		URL:             primaryURL,
		FallbackURL:     fallbackURL,
		StreamName:      streamName,
		SeekMode:        seekMode,
		StreamType:      streamType,
		ExpiresAt:       now.Add(ttl).In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05"),
		RenewAfterSec:   renew,
		RouteMode:       routeMode,
	}, nil
}

func (a *VideoGatewayAdapter) GetPreviewStream(ctx context.Context, cameraIndexCode string, streamType int, protocol string) (*domain.StreamURLResult, error) {
	return a.GetPreviewStreamWithOptions(ctx, cameraIndexCode, domain.PreviewOptions{
		StreamType: streamType,
		Protocol:   protocol,
	})
}

func (a *VideoGatewayAdapter) GetPreviewStreamWithOptions(ctx context.Context, cameraIndexCode string, opts domain.PreviewOptions) (*domain.StreamURLResult, error) {
	id, err := parseVGChannelID(cameraIndexCode)
	if err != nil {
		return nil, err
	}
	stream := "sub"
	st := 1
	if opts.StreamType == 0 {
		stream = "main"
		st = 0
	}
	var play vgPlayResult
	if err := a.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v1/play/%d?stream=%s", id, stream), nil, &play); err != nil {
		return nil, err
	}
	return a.buildStreamResult(cameraIndexCode, play.ChannelName, play.StreamName, st, play.WS, play.MP4, play.WSFlv, opts.RouteMode, vgPreviewTTL, "")
}

func (a *VideoGatewayAdapter) preferredPlayerMode() string {
	switch strings.ToLower(strings.TrimSpace(a.extra.PreferredPlayer)) {
	case "mp4":
		return "mp4"
	case "go2rtc-mse":
		return "go2rtc-mse"
	case "jessibuca", "":
		return "jessibuca"
	default:
		return "go2rtc-mse"
	}
}

func (a *VideoGatewayAdapter) GetPlaybackStream(ctx context.Context, cameraIndexCode string, beginTime, endTime time.Time, protocol string) (*domain.StreamURLResult, error) {
	return a.GetPlaybackStreamWithOptions(ctx, cameraIndexCode, beginTime, endTime, domain.PlaybackOptions{Protocol: protocol})
}

func (a *VideoGatewayAdapter) GetPlaybackStreamWithOptions(ctx context.Context, cameraIndexCode string, beginTime, endTime time.Time, opts domain.PlaybackOptions) (*domain.StreamURLResult, error) {
	id, err := parseVGChannelID(cameraIndexCode)
	if err != nil {
		return nil, err
	}
	loc := db.ShanghaiLoc()
	wc := a.useWallClockZ()

	searchBegin := beginTime
	searchEnd := endTime
	if opts.SearchBeginTime != nil && opts.SearchEndTime != nil && opts.SearchEndTime.After(*opts.SearchBeginTime) {
		searchBegin = *opts.SearchBeginTime
		searchEnd = *opts.SearchEndTime
	}
	playBegin := beginTime
	playEnd := endTime

	var segments []domain.PlaybackSegment
	type parsedSeg struct {
		start time.Time
		end   time.Time
	}
	var parsedSegs []parsedSeg

	if !opts.SkipSegmentSearch {
		var searchRes struct {
			Count int `json:"count"`
			Items []struct {
				TrackID   string `json:"track_id"`
				StartTime string `json:"start_time"`
				EndTime   string `json:"end_time"`
			} `json:"items"`
		}
		searchReq := map[string]any{
			"start_time":  formatVGTime(searchBegin, loc, wc),
			"end_time":    formatVGTime(searchEnd, loc, wc),
			"max_results": 2000,
		}
		if err := a.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/channels/%d/recordings/search", id), searchReq, &searchRes); err != nil {
			return nil, err
		}
		segments = make([]domain.PlaybackSegment, 0, len(searchRes.Items))
		parsedSegs = make([]parsedSeg, 0, len(searchRes.Items))
		for _, it := range searchRes.Items {
			btLocal := it.StartTime
			etLocal := it.EndTime
			st, stErr := parseVGTime(it.StartTime, loc, wc)
			if stErr == nil {
				btLocal = st.Format("2006-01-02 15:04:05")
			}
			et, etErr := parseVGTime(it.EndTime, loc, wc)
			if etErr == nil {
				etLocal = et.Format("2006-01-02 15:04:05")
			}
			if stErr == nil && etErr == nil && et.After(st) {
				parsedSegs = append(parsedSegs, parsedSeg{start: st, end: et})
			}
			segments = append(segments, domain.PlaybackSegment{
				BeginTime: btLocal,
				EndTime:   etLocal,
				BeginUTC:  it.StartTime,
				EndUTC:    it.EndTime,
			})
		}
		if len(segments) == 0 {
			pm := a.preferredPlayerMode()
			proto := "wss"
			if pm == "mp4" {
				proto = "mp4"
			}
			return &domain.StreamURLResult{
				CameraIndexCode: cameraIndexCode,
				ProviderCode:    a.Code(),
				PlayerMode:      pm,
				Protocol:        proto,
				SeekMode:        "refetch",
				BeginTime:       playBegin.In(loc).Format("2006-01-02 15:04:05"),
				EndTime:         playEnd.In(loc).Format("2006-01-02 15:04:05"),
				BeginUTC:        formatVGTime(playBegin, loc, wc),
				EndUTC:          formatVGTime(playEnd, loc, wc),
				RecordLocation:  1,
				EmptyReason:     "NO_RECORDING",
				Segments:        segments,
			}, nil
		}

		// If the requested play window falls into a gap or past the last recorded segment,
		// snap to the nearest earlier segment (60s before its end, clamped to [start, end)).
		if len(parsedSegs) > 0 {
			overlaps := false
			for _, ps := range parsedSegs {
				if ps.start.Before(playEnd) && ps.end.After(playBegin) {
					overlaps = true
					break
				}
			}
			if !overlaps {
				target := parsedSegs[len(parsedSegs)-1]
				hasCandidate := false
				for _, ps := range parsedSegs {
					if ps.start.Before(playEnd) {
						if !hasCandidate || ps.end.After(target.end) {
							target = ps
							hasCandidate = true
						}
					}
				}
				snapped := target.end.Add(-60 * time.Second)
				if snapped.Before(target.start) {
					snapped = target.start
				}
				if !snapped.Before(target.end) {
					snapped = target.start
				}
				playBegin = snapped
				if !playEnd.After(playBegin) {
					playEnd = target.end
				}
			}
		}
	}

	bWire := formatVGTime(playBegin, loc, wc)
	eWire := formatVGTime(playEnd, loc, wc)

	var pb struct {
		ChannelID   int    `json:"channel_id"`
		ChannelName string `json:"channel_name"`
		StreamName  string `json:"stream_name"`
		StartTime   string `json:"start_time"`
		EndTime     string `json:"end_time"`
		WS          string `json:"ws"`
		WSFlv       string `json:"ws_flv"`
		MP4         string `json:"mp4"`
	}
	pbReq := map[string]any{
		"start_time": bWire,
		"end_time":   eWire,
	}
	if opts.Speed > 0 && opts.Speed != 1 {
		pbReq["speed"] = opts.Speed
	}
	if err := a.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/channels/%d/playback", id), pbReq, &pb); err != nil {
		return nil, err
	}
	res, err := a.buildStreamResult(cameraIndexCode, pb.ChannelName, pb.StreamName, 1, pb.WS, pb.MP4, pb.WSFlv, opts.RouteMode, vgPlaybackTTL, "refetch")
	if err != nil {
		return nil, err
	}
	res.BeginTime = playBegin.In(loc).Format("2006-01-02 15:04:05")
	res.EndTime = playEnd.In(loc).Format("2006-01-02 15:04:05")
	res.BeginUTC = bWire
	res.EndUTC = eWire
	res.RecordLocation = 1
	res.Segments = segments
	return res, nil
}

func (a *VideoGatewayAdapter) StopPlayback(ctx context.Context, streamName string) error {
	sn := strings.TrimSpace(streamName)
	if sn == "" {
		return nil
	}
	err := a.doJSON(ctx, http.MethodDelete, "/api/v1/playback/"+url.PathEscape(sn), nil, nil)
	if err != nil && strings.Contains(err.Error(), "[404]") {
		return nil
	}
	return err
}

func mapPTZDirection(command string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(command)) {
	case "UP":
		return "up", nil
	case "DOWN":
		return "down", nil
	case "LEFT":
		return "left", nil
	case "RIGHT":
		return "right", nil
	case "LEFT_UP", "UP_LEFT":
		return "up_left", nil
	case "RIGHT_UP", "UP_RIGHT":
		return "up_right", nil
	case "LEFT_DOWN", "DOWN_LEFT":
		return "down_left", nil
	case "RIGHT_DOWN", "DOWN_RIGHT":
		return "down_right", nil
	case "ZOOM_IN":
		return "zoom_in", nil
	case "ZOOM_OUT":
		return "zoom_out", nil
	case "STOP":
		return "stop", nil
	default:
		return "", fmt.Errorf("video_gateway 不支持的云台指令: %s", command)
	}
}

func (a *VideoGatewayAdapter) PTZControl(ctx context.Context, cmd domain.PTZCommand) error {
	id, err := parseVGChannelID(cmd.CameraIndexCode)
	if err != nil {
		return err
	}
	dir := "stop"
	speed := 0.0
	if cmd.Action != 1 && !strings.EqualFold(strings.TrimSpace(cmd.Command), "STOP") {
		dir, err = mapPTZDirection(cmd.Command)
		if err != nil {
			return err
		}
		sp := cmd.Speed
		if sp <= 0 {
			sp = 50
		}
		if sp > 100 {
			sp = 100
		}
		speed = float64(sp) / 100.0
	}
	body := map[string]any{
		"channel_id": id,
		"direction":  dir,
		"speed":      speed,
	}
	return a.doJSON(ctx, http.MethodPost, "/api/v1/ptz", body, nil)
}

func (a *VideoGatewayAdapter) CaptureSnapshot(ctx context.Context, cameraIndexCode string) (*domain.SnapshotResult, error) {
	return nil, errors.New("video_gateway 请通过服务端字节抓拍接口调用")
}

func (a *VideoGatewayAdapter) CaptureSnapshotBytes(ctx context.Context, cameraIndexCode string, streamType int) ([]byte, string, string, error) {
	id, err := parseVGChannelID(cameraIndexCode)
	if err != nil {
		return nil, "", "", err
	}
	stream := "sub"
	if streamType == 0 {
		stream = "main"
	}
	rawURL := fmt.Sprintf("%s/api/v1/channels/%d/snapshot?stream=%s", a.apiBaseURL, id, stream)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", rawURL, err
	}
	if a.apiKey != "" {
		req.Header.Set("X-API-Key", a.apiKey)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, "", rawURL, fmt.Errorf("video_gateway snapshot: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", rawURL, fmt.Errorf("video_gateway snapshot HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, vgMaxSnapshotBytes+1))
	if err != nil {
		return nil, "", rawURL, err
	}
	if len(data) > vgMaxSnapshotBytes {
		return nil, "", rawURL, errors.New("snapshot exceeds 5 MiB limit")
	}
	if len(data) < 256 {
		return nil, "", rawURL, errors.New("snapshot image too small")
	}
	ct := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if ct == "" {
		ct = http.DetectContentType(data)
	}
	return data, ct, rawURL, nil
}

func (a *VideoGatewayAdapter) DownloadSnapshotBytes(ctx context.Context, rawPicURL string) ([]byte, string, error) {
	return nil, "", errors.New("video_gateway 不需要通过 rawPicURL 下载抓拍")
}
