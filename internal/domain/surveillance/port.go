package surveillance

import (
	"context"
	"time"
)

// SurveillanceProvider abstracts video platform operations (Mock, Hikvision iSC, MediaMTX).
type SurveillanceProvider interface {
	Code() string
	TestConnection(ctx context.Context) error
	ListRegions(ctx context.Context) ([]RegionInfo, error)
	SyncCameras(ctx context.Context) ([]Camera, error)
	GetOnlineStatus(ctx context.Context, cameraIndexCodes []string) (map[string]int, error)
	GetPreviewStream(ctx context.Context, cameraIndexCode string, streamType int, protocol string) (*StreamURLResult, error)
	GetPlaybackStream(ctx context.Context, cameraIndexCode string, beginTime, endTime time.Time, protocol string) (*StreamURLResult, error)
	PTZControl(ctx context.Context, cmd PTZCommand) error
	CaptureSnapshot(ctx context.Context, cameraIndexCode string) (*SnapshotResult, error)
}

// SurveillanceExtendedProvider exposes optional platform capabilities (iSC Pro options, NVR sync, snapshot proxy).
type SurveillanceExtendedProvider interface {
	GetPreviewStreamWithOptions(ctx context.Context, cameraIndexCode string, opts PreviewOptions) (*StreamURLResult, error)
	GetPlaybackStreamWithOptions(ctx context.Context, cameraIndexCode string, beginTime, endTime time.Time, opts PlaybackOptions) (*StreamURLResult, error)
	SyncEncodeDevices(ctx context.Context) ([]EncodeDeviceInfo, error)
	GetEncodeDeviceOnlineStatus(ctx context.Context, deviceIndexCodes []string) (map[string]int, error)
	DownloadSnapshotBytes(ctx context.Context, rawPicURL string) ([]byte, string, error)
}

// SurveillanceEventProvider exposes optional event-subscription APIs (e.g., Hikvision iSC els/esc).
type SurveillanceEventProvider interface {
	SubscribeEvents(ctx context.Context, spec ISCEventSubscriptionSpec) error
	GetEventSubscriptions(ctx context.Context) ([]ISCEventSubscriptionItem, error)
	UnsubscribeEvents(ctx context.Context, eventTypes []int) error
}

// SurveillanceSnapshotBytesProvider is optionally implemented by providers that can
// directly fetch live JPEG bytes (e.g. via LAN RTSP single-frame relay when iSC ASW is absent).
type SurveillanceSnapshotBytesProvider interface {
	CaptureSnapshotBytes(ctx context.Context, cameraIndexCode string, streamType int) ([]byte, string, string, error)
}

// SurveillancePlaybackControlProvider is optionally implemented by providers that allocate
// temporary server-side playback streams (e.g. video-gateway / go2rtc pb_* streams).
type SurveillancePlaybackControlProvider interface {
	StopPlayback(ctx context.Context, streamName string) error
}
