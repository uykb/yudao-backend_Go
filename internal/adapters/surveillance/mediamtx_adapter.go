package surveillance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"yw-attendance-engine/internal/adapters/db"
	domain "yw-attendance-engine/internal/domain/surveillance"
)

// MediaMTXAdapter implements SurveillanceProvider for MediaMTX WebRTC/HLS gateways.
type MediaMTXAdapter struct {
	baseURL      string
	publicWSSURL string
	factoryCode  string
	httpClient   *http.Client
}

func NewMediaMTXAdapter(baseURL, publicWSSURL, factoryCode string) (*MediaMTXAdapter, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return nil, errors.New("MediaMTX apiBaseUrl is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") || strings.TrimSpace(u.Host) == "" {
		return nil, errors.New("MediaMTX apiBaseUrl must be a valid http/https URL")
	}
	return &MediaMTXAdapter{
		baseURL:      trimmed,
		publicWSSURL: strings.TrimRight(strings.TrimSpace(publicWSSURL), "/"),
		factoryCode:  strings.ToUpper(strings.TrimSpace(factoryCode)),
		httpClient:   sharedISCHTTPClient,
	}, nil
}

func (m *MediaMTXAdapter) Code() string {
	return "mediamtx"
}

func (m *MediaMTXAdapter) TestConnection(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/v3/paths/list", nil)
	if err != nil {
		return err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, iscMaxResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("MediaMTX HTTP %d", resp.StatusCode)
	}
	return nil
}

func (m *MediaMTXAdapter) ListRegions(context.Context) ([]domain.RegionInfo, error) {
	fc := m.factoryCode
	if fc == "" || fc == "ALL" {
		fc = "XINHE"
	}
	return []domain.RegionInfo{
		{RegionCode: fc + "_MEDIAMTX", RegionName: "MediaMTX 网关通道", FactoryCode: fc},
	}, nil
}

func (m *MediaMTXAdapter) SyncCameras(ctx context.Context) ([]domain.Camera, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/v3/paths/list", nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, iscMaxResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("MediaMTX HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var payload struct {
		Items []struct {
			Name  string `json:"name"`
			Ready bool   `json:"ready"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	fc := m.factoryCode
	if fc == "" || fc == "ALL" {
		fc = "XINHE"
	}
	out := make([]domain.Camera, 0, len(payload.Items))
	for i, item := range payload.Items {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		out = append(out, domain.Camera{
			FactoryCode:     fc,
			RegionCode:      fc + "_MEDIAMTX",
			RegionName:      "MediaMTX 网关通道",
			CameraIndexCode: name,
			CameraName:      name,
			ChannelNo:       i + 1,
			Capability:      "video",
			Enabled:         true,
			Sort:            i + 1,
		})
	}
	return out, nil
}

func (m *MediaMTXAdapter) GetOnlineStatus(ctx context.Context, cameraIndexCodes []string) (map[string]int, error) {
	res := make(map[string]int, len(cameraIndexCodes))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/v3/paths/list", nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, iscMaxResponseBytes))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Name  string `json:"name"`
			Ready bool   `json:"ready"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	readyMap := make(map[string]bool, len(payload.Items))
	for _, it := range payload.Items {
		readyMap[strings.TrimSpace(it.Name)] = it.Ready
	}
	for _, code := range cameraIndexCodes {
		c := strings.TrimSpace(code)
		if readyMap[c] {
			res[c] = 1
		} else {
			res[c] = 0
		}
	}
	return res, nil
}

func (m *MediaMTXAdapter) GetPreviewStream(_ context.Context, cameraIndexCode string, streamType int, _ string) (*domain.StreamURLResult, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, errors.New("cameraIndexCode is required")
	}
	streamBase := m.publicWSSURL
	if streamBase == "" {
		streamBase = m.baseURL
	}
	streamURL := fmt.Sprintf("%s/%s/whep", strings.TrimRight(streamBase, "/"), url.PathEscape(code))
	return &domain.StreamURLResult{
		CameraIndexCode: code,
		ProviderCode:    "mediamtx",
		PlayerMode:      "webrtc",
		Protocol:        "webrtc",
		URL:             streamURL,
		StreamType:      streamType,
		ExpiresAt:       time.Now().Add(10 * time.Minute).In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05"),
		RenewAfterSec:   240,
	}, nil
}

func (m *MediaMTXAdapter) GetPlaybackStream(context.Context, string, time.Time, time.Time, string) (*domain.StreamURLResult, error) {
	return nil, errors.New("MediaMTX 网关暂不支持历史回放，请使用 iSC 平台或边缘录像片段")
}

func (m *MediaMTXAdapter) PTZControl(context.Context, domain.PTZCommand) error {
	return errors.New("MediaMTX 网关暂不支持 PTZ 云台控制")
}

func (m *MediaMTXAdapter) CaptureSnapshot(context.Context, string) (*domain.SnapshotResult, error) {
	return nil, errors.New("MediaMTX 网关暂不支持远程抓拍")
}
