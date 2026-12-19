package surveillance

import (
	"context"
	"fmt"
	"strings"
	"time"

	"yw-attendance-engine/internal/adapters/db"
	domain "yw-attendance-engine/internal/domain/surveillance"
)

// MockAdapter implements SurveillanceProvider for offline/no-GPU MVP demonstration and integration testing.
type MockAdapter struct{}

func NewMockAdapter() *MockAdapter {
	return &MockAdapter{}
}

func (m *MockAdapter) Code() string {
	return "mock"
}

func (m *MockAdapter) TestConnection(context.Context) error {
	return nil
}

func (m *MockAdapter) ListRegions(context.Context) ([]domain.RegionInfo, error) {
	return []domain.RegionInfo{
		{RegionCode: "XINHE_PRINT", RegionName: "新和印刷车间", FactoryCode: "XINHE"},
		{RegionCode: "XINHE_INJECTION", RegionName: "新和注塑车间", FactoryCode: "XINHE"},
		{RegionCode: "AOTOU_WAREHOUSE", RegionName: "鳌头成品仓库", FactoryCode: "AOTOU"},
		{RegionCode: "AOTOU_GATE", RegionName: "鳌头安全帽准入区", FactoryCode: "AOTOU"},
	}, nil
}

func (m *MockAdapter) SyncCameras(context.Context) ([]domain.Camera, error) {
	return []domain.Camera{
		{
			FactoryCode:     "XINHE",
			NVRCode:         "XINHE-NVR-01",
			RegionCode:      "XINHE_PRINT",
			RegionName:      "新和印刷车间",
			CameraIndexCode: "MOCK-XINHE-01",
			CameraName:      "新和一车间印刷机东侧",
			ChannelNo:       1,
			Capability:      "video,ptz",
			PTZSupported:    true,
			InstallLocation: "一车间印刷机东侧通道",
			Enabled:         true,
			Sort:            1,
			Remark:          "MVP 演示点位（支持模拟 PTZ）",
		},
		{
			FactoryCode:     "XINHE",
			NVRCode:         "XINHE-NVR-02",
			RegionCode:      "XINHE_INJECTION",
			RegionName:      "新和注塑车间",
			CameraIndexCode: "MOCK-XINHE-02",
			CameraName:      "新和二车间注塑机台区",
			ChannelNo:       2,
			Capability:      "video",
			PTZSupported:    false,
			InstallLocation: "二车间注塑机台 3-6 号",
			Enabled:         true,
			Sort:            2,
			Remark:          "MVP 演示点位",
		},
		{
			FactoryCode:     "AOTOU",
			NVRCode:         "AOTOU-NVR-01",
			RegionCode:      "AOTOU_WAREHOUSE",
			RegionName:      "鳌头成品仓库",
			CameraIndexCode: "MOCK-AOTOU-01",
			CameraName:      "鳌头成品仓禁烟监控点",
			ChannelNo:       1,
			Capability:      "video,ptz",
			PTZSupported:    true,
			InstallLocation: "成品仓西门装卸通道",
			Enabled:         true,
			Sort:            3,
			Remark:          "MVP 演示点位（禁烟重点点位）",
		},
		{
			FactoryCode:     "AOTOU",
			NVRCode:         "AOTOU-NVR-02",
			RegionCode:      "AOTOU_GATE",
			RegionName:      "鳌头安全帽准入区",
			CameraIndexCode: "MOCK-AOTOU-02",
			CameraName:      "鳌头车间安全帽出入口",
			ChannelNo:       2,
			Capability:      "video",
			PTZSupported:    false,
			InstallLocation: "鳌头主车间东侧出入口",
			Enabled:         true,
			Sort:            4,
			Remark:          "MVP 演示点位（安全帽重点点位）",
		},
	}, nil
}

func (m *MockAdapter) GetOnlineStatus(_ context.Context, cameraIndexCodes []string) (map[string]int, error) {
	res := make(map[string]int, len(cameraIndexCodes))
	for _, code := range cameraIndexCodes {
		c := strings.TrimSpace(code)
		if c != "" {
			res[c] = 1
		}
	}
	return res, nil
}

func (m *MockAdapter) GetPreviewStream(_ context.Context, cameraIndexCode string, streamType int, _ string) (*domain.StreamURLResult, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, fmt.Errorf("cameraIndexCode is required")
	}
	expiresAt := time.Now().Add(4 * time.Minute).In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05")
	return &domain.StreamURLResult{
		CameraIndexCode: code,
		ProviderCode:    "mock",
		PlayerMode:      "mock",
		Protocol:        "mock",
		URL:             fmt.Sprintf("mock://live/%s?streamType=%d", code, streamType),
		StreamType:      streamType,
		ExpiresAt:       expiresAt,
		RenewAfterSec:   240,
	}, nil
}

func (m *MockAdapter) GetPlaybackStream(_ context.Context, cameraIndexCode string, beginTime, endTime time.Time, _ string) (*domain.StreamURLResult, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, fmt.Errorf("cameraIndexCode is required")
	}
	loc := db.ShanghaiLoc()
	bLocal := beginTime.In(loc)
	eLocal := endTime.In(loc)
	mid := bLocal.Add(eLocal.Sub(bLocal) / 2)
	expiresAt := time.Now().Add(4 * time.Minute).In(loc).Format("2006-01-02 15:04:05")
	return &domain.StreamURLResult{
		CameraIndexCode: code,
		ProviderCode:    "mock",
		PlayerMode:      "mock",
		Protocol:        "mock",
		URL: fmt.Sprintf("mock://playback/%s?begin=%s&end=%s",
			code,
			bLocal.Format("20060102T150405"),
			eLocal.Format("20060102T150405"),
		),
		StreamType:     0,
		ExpiresAt:      expiresAt,
		RenewAfterSec:  240,
		BeginTime:      bLocal.Format("2006-01-02 15:04:05"),
		EndTime:        eLocal.Format("2006-01-02 15:04:05"),
		BeginUTC:       beginTime.UTC().Format("2006-01-02T15:04:05Z"),
		EndUTC:         endTime.UTC().Format("2006-01-02T15:04:05Z"),
		RecordLocation: 1,
		RouteMode:      "mock",
		Segments: []domain.PlaybackSegment{
			{
				BeginTime: bLocal.Format("2006-01-02 15:04:05"),
				EndTime:   mid.Format("2006-01-02 15:04:05"),
				BeginUTC:  beginTime.UTC().Format("2006-01-02T15:04:05Z"),
				EndUTC:    mid.UTC().Format("2006-01-02T15:04:05Z"),
				Size:      18432000,
			},
			{
				BeginTime: mid.Format("2006-01-02 15:04:05"),
				EndTime:   eLocal.Format("2006-01-02 15:04:05"),
				BeginUTC:  mid.UTC().Format("2006-01-02T15:04:05Z"),
				EndUTC:    endTime.UTC().Format("2006-01-02T15:04:05Z"),
				Size:      22528000,
			},
		},
	}, nil
}

func (m *MockAdapter) PTZControl(_ context.Context, cmd domain.PTZCommand) error {
	if strings.TrimSpace(cmd.CameraIndexCode) == "" {
		return fmt.Errorf("cameraIndexCode is required")
	}
	return nil
}

func (m *MockAdapter) CaptureSnapshot(_ context.Context, cameraIndexCode string) (*domain.SnapshotResult, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, fmt.Errorf("cameraIndexCode is required")
	}
	now := time.Now().In(db.ShanghaiLoc())
	return &domain.SnapshotResult{
		CameraIndexCode: code,
		ProviderCode:    "mock",
		ImageURL:        fmt.Sprintf("mock://snapshot/%s/%d.jpg", code, now.Unix()),
		CapturedAt:      now.Format("2006-01-02 15:04:05"),
		Message:         "演示模式模拟抓拍成功",
	}, nil
}
