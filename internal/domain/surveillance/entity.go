package surveillance

import "time"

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
	Protocol          string     `json:"protocol"`
	RecordLocation    *int       `json:"recordLocation"`
	LockType          *int       `json:"lockType"`
	RouteMode         string     `json:"routeMode"`
	SkipSegmentSearch bool       `json:"skipSegmentSearch"`
	SearchBeginTime   *time.Time `json:"searchBeginTime,omitempty"`
	SearchEndTime     *time.Time `json:"searchEndTime,omitempty"`
	Speed             float64    `json:"speed,omitempty"`
}

// StreamURLResult describes a preview or playback stream descriptor consumed by VideoPlayerTile.
type StreamURLResult struct {
	CameraIndexCode string            `json:"cameraIndexCode"`
	CameraName      string            `json:"cameraName"`
	ProviderCode    string            `json:"providerCode"`
	PlayerMode      string            `json:"playerMode"` // h5player | go2rtc-mse | mp4 | webrtc | hls | mock
	Protocol        string            `json:"protocol"`   // ws | wss | webrtc | hls | mp4 | mock
	URL             string            `json:"url"`
	FallbackURL     string            `json:"fallbackUrl,omitempty"`
	StreamName      string            `json:"streamName,omitempty"`
	SeekMode        string            `json:"seekMode,omitempty"` // in-place | refetch
	StreamType      int               `json:"streamType"`         // 0=main, 1=sub
	ExpiresAt       string            `json:"expiresAt"`
	RenewAfterSec   int               `json:"renewAfterSec"`
	BeginTime       string            `json:"beginTime,omitempty"`
	EndTime         string            `json:"endTime,omitempty"`
	BeginUTC        string            `json:"beginUtc,omitempty"`
	EndUTC          string            `json:"endUtc,omitempty"`
	RecordLocation  int               `json:"recordLocation"`
	RouteMode       string            `json:"routeMode,omitempty"`
	EmptyReason     string            `json:"emptyReason,omitempty"`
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

// AIRule represents an AI safety detection rule with hybrid iSC event + Cloud VLM + Feishu webhook support.
type AIRule struct {
	ID                    int64   `json:"id"`
	RuleCode              string  `json:"ruleCode"`
	RuleName              string  `json:"ruleName"`
	RuleType              string  `json:"ruleType"`
	AlertLevel            string  `json:"alertLevel"`
	FactoryCode           string  `json:"factoryCode"`
	CameraIndexCode       string  `json:"cameraIndexCode"`
	ScheduleMode          string  `json:"scheduleMode"`
	CooldownSeconds       int     `json:"cooldownSeconds"`
	ConfidenceThreshold   float64 `json:"confidenceThreshold"`
	VLMVerifyEnabled      bool    `json:"vlmVerifyEnabled"`
	VLMPrompt             string  `json:"vlmPrompt"`
	ROIPolygonJSON        string  `json:"roiPolygonJson"`
	FeishuWebhookEnc      string  `json:"-"`
	FeishuWebhookMasked   string  `json:"feishuWebhookMasked"`
	HasFeishuWebhook      bool    `json:"hasFeishuWebhook"`
	TriggerMode           string  `json:"triggerMode"` // EDGE_GPU | ISC_EVENT | EVENT_VLM | PATROL_VLM | HYBRID
	ISCEventTypesJSON     string  `json:"iscEventTypesJson"`
	PatrolIntervalMin     int     `json:"patrolIntervalMin"`
	TargetCameraCodesJSON string  `json:"targetCameraCodesJson"`
	TargetRegionCodesJSON string  `json:"targetRegionCodesJson"`
	CustomScheduleJSON    string  `json:"customScheduleJson"`
	Enabled               bool    `json:"enabled"`
	Remark                string  `json:"remark"`
	CreateTime            string  `json:"createTime"`
	UpdateTime            string  `json:"updateTime"`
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
	VLMEnabled          bool    `json:"vlmEnabled"`
	VLMModel            string  `json:"vlmModel"`
	VLMTodayCalls       int     `json:"vlmTodayCalls"`
	VLMDailyLimit       int     `json:"vlmDailyLimit"`
	ISCSubActive        bool    `json:"iscSubActive"`
}

// VLMConfig stores an OpenAI-compatible cloud multimodal VLM provider configuration.
type VLMConfig struct {
	ID              int64  `json:"id"`
	ProviderCode    string `json:"providerCode"` // gemini | qwen | doubao | openai_compat
	ProviderName    string `json:"providerName"`
	Role            string `json:"role"` // PRIMARY | TIER2_VERIFIER
	APIBaseURL      string `json:"apiBaseUrl"`
	ModelName       string `json:"modelName"`
	APIKeyEnc       string `json:"-"`
	APIKeyMasked    string `json:"apiKeyMasked"`
	HasAPIKey       bool   `json:"hasApiKey"`
	MediaResolution string `json:"mediaResolution"` // low | medium | high
	DisableThinking bool   `json:"disableThinking"`
	TimeoutSec      int    `json:"timeoutSec"`
	MaxConcurrency  int    `json:"maxConcurrency"`
	MaxSnapshotKB   int    `json:"maxSnapshotKb"`
	DailyCallLimit  int    `json:"dailyCallLimit"`
	TodayCalls      int    `json:"todayCalls"` // hydrated strictly from HotCache memory
	Enabled         bool   `json:"enabled"`
	Remark          string `json:"remark"`
	CreateTime      string `json:"createTime"`
	UpdateTime      string `json:"updateTime"`
}

// VLMVerdict represents a structured visual inspection result from a Cloud VLM.
type VLMVerdict struct {
	Violation        bool    `json:"violation"`
	Confidence       float64 `json:"confidence"`
	Reason           string  `json:"reason"`
	ModelName        string  `json:"modelName"`
	LatencyMs        int64   `json:"latencyMs"`
	PromptTokens     int     `json:"promptTokens"`
	CompletionTokens int     `json:"completionTokens"`
	RawText          string  `json:"rawText,omitempty"`
}

// ISCSubscription represents the persisted Hikvision iSC event subscription settings.
type ISCSubscription struct {
	ID                int64  `json:"id"`
	ProviderID        int64  `json:"providerId"`
	EventDest         string `json:"eventDest"`
	SubType           int    `json:"subType"` // 0=raw, 1=linkage, 2=both
	EventTypesJSON    string `json:"eventTypesJson"`
	EventLvlJSON      string `json:"eventLvlJson"`
	WebhookTokenEnc   string `json:"-"`
	WebhookTokenMask  string `json:"webhookTokenMasked"`
	HasWebhookToken   bool   `json:"hasWebhookToken"`
	Status            int    `json:"status"` // 0=unsubscribed, 1=active, 2=error
	LastSyncAt        string `json:"lastSyncAt"`
	LastError         string `json:"lastError"`
	ReceivedToday     int    `json:"receivedToday"`     // memory-only
	VLMFilteredToday  int    `json:"vlmFilteredToday"`  // memory-only
	ConfirmedToday    int    `json:"confirmedToday"`    // memory-only
	LastEventAt       string `json:"lastEventAt"`       // memory-only
	CreateTime        string `json:"createTime"`
	UpdateTime        string `json:"updateTime"`
}

// ISCEventSubscriptionSpec describes parameters sent to iSC eventSubscriptionByEventTypes.
type ISCEventSubscriptionSpec struct {
	EventTypes []int  `json:"eventTypes"`
	EventDest  string `json:"eventDest"`
	SubType    int    `json:"subType"`
	EventLvl   []int  `json:"eventLvl,omitempty"`
}

// ISCEventSubscriptionItem represents a live subscription entry returned by iSC eventSubscriptionView.
type ISCEventSubscriptionItem struct {
	EventTypes []int  `json:"eventTypes"`
	EventDest  string `json:"eventDest"`
}

// RuleTestRunResult returns live capture + VLM verification telemetry without pushing alerts.
type RuleTestRunResult struct {
	RuleID          int64       `json:"ruleId"`
	CameraIndexCode string      `json:"cameraIndexCode"`
	CameraName      string      `json:"cameraName"`
	SnapshotURL     string      `json:"snapshotUrl"`
	SnapshotBytes   int         `json:"snapshotBytes"`
	ContentType     string      `json:"contentType"`
	CaptureMs       int64       `json:"captureMs"`
	Verdict         *VLMVerdict `json:"verdict,omitempty"`
	Tier2Verdict    *VLMVerdict `json:"tier2Verdict,omitempty"`
	WouldTrigger    bool        `json:"wouldTrigger"`
	Threshold       float64     `json:"threshold"`
	Message         string      `json:"message"`
}

// SnapshotSelfTestResult verifies live manualCapture + proxy download from iSC.
type SnapshotSelfTestResult struct {
	ProviderID      int64  `json:"providerId"`
	CameraIndexCode string `json:"cameraIndexCode"`
	CameraName      string `json:"cameraName"`
	RawPicURL       string `json:"rawPicUrl"`
	ImageURL        string `json:"imageUrl"`
	Bytes           int    `json:"bytes"`
	ContentType     string `json:"contentType"`
	ElapsedMs       int64  `json:"elapsedMs"`
}
