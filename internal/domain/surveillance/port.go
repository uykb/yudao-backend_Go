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
