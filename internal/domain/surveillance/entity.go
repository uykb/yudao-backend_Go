package surveillance

// ProviderConfig represents a surveillance video platform configuration (Mock / Hikvision iSC / MediaMTX).
type ProviderConfig struct {
	ID                  int64  `json:"id"`
	ProviderCode        string `json:"providerCode"`
	ProviderName        string `json:"providerName"`
	FactoryCode         string `json:"factoryCode"`
	APIBaseURL          string `json:"apiBaseUrl"`
	PublicWSSURL        string `json:"publicWssUrl"`
	AppKey              string `json:"appKey"`
	AppSecretEnc        string `json:"-"`
	AppSecretMasked     string `json:"appSecretMasked"`
	HasAppSecret        bool   `json:"hasAppSecret"`
	WebhookSecretEnc    string `json:"-"`
	WebhookSecretMasked string `json:"webhookSecretMasked"`
	HasWebhookSecret    bool   `json:"hasWebhookSecret"`
	ExtraConfigJSON     string `json:"extraConfigJson"`
	IsDefault           bool   `json:"isDefault"`
	Status              int    `json:"status"`
	Remark              string `json:"remark"`
	CreateTime          string `json:"createTime"`
	UpdateTime          string `json:"updateTime"`
}

// NVRDevice represents a physical Hikvision NVR (e.g., iDS-8664NX-i9/X).
type NVRDevice struct {
	ID              int64  `json:"id"`
	ProviderID      int64  `json:"providerId"`
	NVRCode         string `json:"nvrCode"`
	NVRName         string `json:"nvrName"`
	FactoryCode     string `json:"factoryCode"`
	DeviceModel     string `json:"deviceModel"`
	IPAddress       string `json:"ipAddress"`
	Port            int    `json:"port"`
	AccessProtocol  string `json:"accessProtocol"`
	ChannelCapacity int    `json:"channelCapacity"`
	ActiveChannels  int    `json:"activeChannels"`
	Status          int    `json:"status"`
	Remark          string `json:"remark"`
	OnlineStatus    int    `json:"onlineStatus"` // 1=online, 0=offline, -1=unknown (memory-only)
	OnlineCheckedAt string `json:"onlineCheckedAt"`
	CreateTime      string `json:"createTime"`
	UpdateTime      string `json:"updateTime"`
}

// EncodeDeviceInfo represents a physical encoding device (NVR/DVR) synced from a video platform.
type EncodeDeviceInfo struct {
	NVRCode         string `json:"nvrCode"`
	NVRName         string `json:"nvrName"`
	FactoryCode     string `json:"factoryCode"`
	DeviceModel     string `json:"deviceModel"`
	IPAddress       string `json:"ipAddress"`
	Port            int    `json:"port"`
	AccessProtocol  string `json:"accessProtocol"`
	ChannelCapacity int    `json:"channelCapacity"`
	ActiveChannels  int    `json:"activeChannels"`
	RegionCode      string `json:"regionCode"`
}

// RegionInfo represents a logical area/workshop group from a video platform.
type RegionInfo struct {
	RegionCode  string `json:"regionCode"`
	RegionName  string `json:"regionName"`
	ParentCode  string `json:"parentCode"`
	RegionPath  string `json:"regionPath,omitempty"`
	FactoryCode string `json:"factoryCode"`
}

// Camera represents a surveillance camera channel (online state is hydrated strictly from HotCache memory).
type Camera struct {
	ID                int64  `json:"id"`
	ProviderID        int64  `json:"providerId"`
	NVRID             int64  `json:"nvrId"`
	NVRCode           string `json:"nvrCode"`
	FactoryCode       string `json:"factoryCode"`
	RegionCode        string `json:"regionCode"`
	RegionName        string `json:"regionName"`
	CameraIndexCode   string `json:"cameraIndexCode"`
	CameraName        string `json:"cameraName"`
	ChannelNo         int    `json:"channelNo"`
	Capability        string `json:"capability"`
	PTZSupported      bool   `json:"ptzSupported"`
	StreamURLOverride string `json:"streamUrlOverride"`
	InstallLocation   string `json:"installLocation"`
	Enabled           bool   `json:"enabled"`
	Sort              int    `json:"sort"`
	Remark            string `json:"remark"`
	OnlineStatus      int    `json:"onlineStatus"` // 1=online, 0=offline, -1=unknown (memory-only)
	OnlineCheckedAt   string `json:"onlineCheckedAt"`
	CreateTime        string `json:"createTime"`
	UpdateTime        string `json:"updateTime"`
}

// CameraTreeNode represents a hierarchical node (factory -> region -> camera) for the surveillance wall.
type CameraTreeNode struct {
	Key         string            `json:"key"`
	Label       string            `json:"label"`
	NodeType    string            `json:"nodeType"` // factory | region | camera
	FactoryCode string            `json:"factoryCode,omitempty"`
	RegionCode  string            `json:"regionCode,omitempty"`
	RegionName  string            `json:"regionName,omitempty"`
	TotalCount  int               `json:"totalCount"`
	OnlineCount int               `json:"onlineCount"`
	Camera      *Camera           `json:"camera,omitempty"`
	Children    []*CameraTreeNode `json:"children,omitempty"`
}

// PlaybackSegment represents a single recording fragment returned by a video platform.
type PlaybackSegment struct {
	BeginTime string `json:"beginTime"`
	EndTime   string `json:"endTime"`
	BeginUTC  string `json:"beginUtc"`
	EndUTC    string `json:"endUtc"`
	Size      int64  `json:"size"`
}

// PreviewOptions carries optional parameters for live preview stream requests.
type PreviewOptions struct {
	StreamType int    `json:"streamType"`
	Protocol   string `json:"protocol"`
	RouteMode  string `json:"routeMode"`
}

// PlaybackOptions carries optional parameters for historical playback stream requests.
type PlaybackOptions struct {
	Protocol       string `json:"protocol"`
	RecordLocation *int   `json:"recordLocation"`
	LockType       *int   `json:"lockType"`
	RouteMode      string `json:"routeMode"`
}

// StreamURLResult describes a preview or playback stream descriptor consumed by VideoPlayerTile.
type StreamURLResult struct {
	CameraIndexCode string            `json:"cameraIndexCode"`
	CameraName      string            `json:"cameraName"`
	ProviderCode    string            `json:"providerCode"`
	PlayerMode      string            `json:"playerMode"` // h5player | webrtc | hls | mock
	Protocol        string            `json:"protocol"`   // ws | wss | webrtc | hls | mock
	URL             string            `json:"url"`
	StreamType      int               `json:"streamType"` // 0=main, 1=sub
	ExpiresAt       string            `json:"expiresAt"`
	RenewAfterSec   int               `json:"renewAfterSec"`
	BeginTime       string            `json:"beginTime,omitempty"`
	EndTime         string            `json:"endTime,omitempty"`
	BeginUTC        string            `json:"beginUtc,omitempty"`
	EndUTC          string            `json:"endUtc,omitempty"`
	RecordLocation  int               `json:"recordLocation"`
	RouteMode       string            `json:"routeMode,omitempty"`
	Segments        []PlaybackSegment `json:"segments,omitempty"`
}

// PTZCommand describes a pan-tilt-zoom control directive.
type PTZCommand struct {
	ProviderID      int64  `json:"providerId"`
	CameraIndexCode string `json:"cameraIndexCode"`
	Command         string `json:"command"`
	Action          int    `json:"action"` // 0=start, 1=stop
	Speed           int    `json:"speed"`  // 1..100
}

// SnapshotResult describes a manual snapshot result.
type SnapshotResult struct {
	CameraIndexCode string `json:"cameraIndexCode"`
	ProviderCode    string `json:"providerCode"`
	ImageURL        string `json:"imageUrl"`
	CapturedAt      string `json:"capturedAt"`
	Message         string `json:"message"`
}

// AIRule represents an AI safety detection rule with encrypted Feishu webhook support.
type AIRule struct {
	ID                  int64   `json:"id"`
	RuleCode            string  `json:"ruleCode"`
	RuleName            string  `json:"ruleName"`
	RuleType            string  `json:"ruleType"`
	AlertLevel          string  `json:"alertLevel"`
	FactoryCode         string  `json:"factoryCode"`
	CameraIndexCode     string  `json:"cameraIndexCode"`
	ScheduleMode        string  `json:"scheduleMode"`
	CooldownSeconds     int     `json:"cooldownSeconds"`
	ConfidenceThreshold float64 `json:"confidenceThreshold"`
	VLMVerifyEnabled    bool    `json:"vlmVerifyEnabled"`
	VLMPrompt           string  `json:"vlmPrompt"`
	ROIPolygonJSON      string  `json:"roiPolygonJson"`
	FeishuWebhookEnc    string  `json:"-"`
	FeishuWebhookMasked string  `json:"feishuWebhookMasked"`
	HasFeishuWebhook    bool    `json:"hasFeishuWebhook"`
	Enabled             bool    `json:"enabled"`
	Remark              string  `json:"remark"`
	CreateTime          string  `json:"createTime"`
	UpdateTime          string  `json:"updateTime"`
}

// AIAlert represents a safety alert ledger record (metadata + R2/MinIO URLs only, zero BLOBs).
type AIAlert struct {
	ID              int64   `json:"id"`
	SourceType      string  `json:"sourceType"`
	ExternalEventID string  `json:"externalEventId"`
	FactoryCode     string  `json:"factoryCode"`
	CameraIndexCode string  `json:"cameraIndexCode"`
	CameraName      string  `json:"cameraName"`
	RuleID          int64   `json:"ruleId"`
	RuleType        string  `json:"ruleType"`
	RuleName        string  `json:"ruleName"`
	AlertLevel      string  `json:"alertLevel"`
	AlertTime       string  `json:"alertTime"`
	IsBackfill      bool    `json:"isBackfill"`
	StreamSource    string  `json:"streamSource"`
	YOLOConfidence  float64 `json:"yoloConfidence"`
	VLMVerified     bool    `json:"vlmVerified"`
	VLMModel        string  `json:"vlmModel"`
	VLMConfidence   float64 `json:"vlmConfidence"`
	VLMReason       string  `json:"vlmReason"`
	SnapshotURL     string  `json:"snapshotUrl"`
	ThumbURL        string  `json:"thumbUrl"`
	ClipURL         string  `json:"clipUrl"`
	RawPayloadJSON  string  `json:"rawPayloadJson,omitempty"`
	ReviewStatus    int     `json:"reviewStatus"` // 0=pending, 1=confirmed, 2=false_positive
	ReviewNote      string  `json:"reviewNote"`
	ReviewedBy      string  `json:"reviewedBy"`
	ReviewedAt      string  `json:"reviewedAt"`
	FeishuNotified  bool    `json:"feishuNotified"`
	CreateTime      string  `json:"createTime"`
}

// EdgeNode represents a GPU edge inference node with memory-only heartbeat telemetry.
type EdgeNode struct {
	ID                  int64          `json:"id"`
	NodeID              string         `json:"nodeId"`
	NodeName            string         `json:"nodeName"`
	FactoryCode         string         `json:"factoryCode"`
	NodeType            string         `json:"nodeType"`
	GPUModel            string         `json:"gpuModel"`
	VRAMGB              int            `json:"vramGb"`
	HostIP              string         `json:"hostIp"`
	WebhookSecretEnc    string         `json:"-"`
	WebhookSecretMasked string         `json:"webhookSecretMasked"`
	HasWebhookSecret    bool           `json:"hasWebhookSecret"`
	Status              int            `json:"status"`
	Online              bool           `json:"online"`
	LastHeartbeatAt     string         `json:"lastHeartbeatAt"`
	Telemetry           map[string]any `json:"telemetry,omitempty"`
	Remark              string         `json:"remark"`
	CreateTime          string         `json:"createTime"`
	UpdateTime          string         `json:"updateTime"`
}

// OverviewStats aggregates dashboard metrics for the Surveillance Center Bento cards.
type OverviewStats struct {
	ProviderCount       int     `json:"providerCount"`
	DefaultProviderCode string  `json:"defaultProviderCode"`
	NVRTotal            int     `json:"nvrTotal"`
	NVRCapacityTotal    int     `json:"nvrCapacityTotal"`
	CameraTotal         int     `json:"cameraTotal"`
	OnlineCameraCount   int     `json:"onlineCameraCount"`
	OnlineRate          float64 `json:"onlineRate"`
	TodayAlertCount     int     `json:"todayAlertCount"`
	PendingReviewCount  int     `json:"pendingReviewCount"`
	FalsePositiveCount  int     `json:"falsePositiveCount"`
	FalsePositiveRate   float64 `json:"falsePositiveRate"`
	GPUNodeTotal        int     `json:"gpuNodeTotal"`
	GPUOnlineCount      int     `json:"gpuOnlineCount"`
	GPUReady            bool    `json:"gpuReady"`
	GPUModelHint        string  `json:"gpuModelHint"`
}
