package surveillance

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"yw-attendance-engine/internal/adapters/db"
	domain "yw-attendance-engine/internal/domain/surveillance"
)

const (
	iscMaxResponseBytes = 4 << 20 // 4 MiB
	iscMaxSnapshotBytes = 5 << 20 // 5 MiB
)

var (
	sharedISCHTTPClient = &http.Client{
		Timeout: 12 * time.Second,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			MaxIdleConns:        20,
			IdleConnTimeout:     60 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
	sharedISCInsecureHTTPClient = &http.Client{
		Timeout: 12 * time.Second,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			MaxIdleConns:        20,
			IdleConnTimeout:     60 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
			TLSClientConfig:     &tls.Config{InsecureSkipVerify: true},
		},
	}
)

// ISCAdapter implements SurveillanceProvider and SurveillanceExtendedProvider
// against Hikvision iSecure Center (Artemis OpenAPI).
type ISCAdapter struct {
	baseURL               string
	publicWSSURL          string
	lanWSSURL             string
	hostHeader            string
	defaultProtocol       string
	streamExpand          string
	defaultRecordLocation int
	appKey                string
	appSecret             string
	factoryCode           string
	httpClient            *http.Client
	snapProxyURL          string
	snapProxyToken        string
	snapStreamType        int
	snapHTTPClient        *http.Client
}

var _ domain.SurveillanceProvider = (*ISCAdapter)(nil)
var _ domain.SurveillanceExtendedProvider = (*ISCAdapter)(nil)
var _ domain.SurveillanceEventProvider = (*ISCAdapter)(nil)
var _ domain.SurveillanceSnapshotBytesProvider = (*ISCAdapter)(nil)

type iscExtraConfig struct {
	InsecureSkipVerify    bool   `json:"insecureSkipVerify"`
	HostHeader            string `json:"hostHeader"`
	DefaultProtocol       string `json:"defaultProtocol"`
	StreamExpand          string `json:"streamExpand"`
	DefaultRecordLocation *int   `json:"defaultRecordLocation"`
	LanWSSURL             string `json:"lanWssUrl"`
	SnapProxyURL          string `json:"snapProxyUrl"`
	SnapProxyToken        string `json:"snapProxyToken"`
	SnapStreamType        *int   `json:"snapStreamType"`
}

func NewISCAdapter(baseURL, publicWSSURL, appKey, appSecret, factoryCode, extraConfigJSON string) (*ISCAdapter, error) {
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmedBase == "" {
		return nil, errors.New("iSC apiBaseUrl is required")
	}
	u, err := url.Parse(trimmedBase)
	if err != nil || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") || strings.TrimSpace(u.Host) == "" {
		return nil, errors.New("iSC apiBaseUrl must be a valid http/https URL")
	}
	if strings.TrimSpace(appKey) == "" || strings.TrimSpace(appSecret) == "" {
		return nil, errors.New("iSC appKey and appSecret are required")
	}

	trimmedPubWSS := strings.TrimRight(strings.TrimSpace(publicWSSURL), "/")
	var extra iscExtraConfig
	if strings.TrimSpace(extraConfigJSON) != "" {
		_ = json.Unmarshal([]byte(extraConfigJSON), &extra)
	}

	client := sharedISCHTTPClient
	if extra.InsecureSkipVerify {
		client = sharedISCInsecureHTTPClient
	}

	defaultProto := strings.ToLower(strings.TrimSpace(extra.DefaultProtocol))
	if defaultProto == "" {
		if trimmedPubWSS != "" {
			defaultProto = "ws"
		} else {
			defaultProto = "wss"
		}
	}

	streamExpand := strings.TrimSpace(extra.StreamExpand)
	if streamExpand == "" {
		streamExpand = "streamform=ps"
	}

	defaultRecLoc := 1
	if extra.DefaultRecordLocation != nil {
		defaultRecLoc = *extra.DefaultRecordLocation
	}

	snapProxyURL := strings.TrimSpace(extra.SnapProxyURL)
	if snapProxyURL == "" {
		snapProxyURL = strings.TrimSpace(os.Getenv("SURV_RTSP_SNAP_URL"))
	}
	snapProxyToken := strings.TrimSpace(extra.SnapProxyToken)
	if snapProxyToken == "" {
		snapProxyToken = strings.TrimSpace(os.Getenv("SURV_RTSP_SNAP_TOKEN"))
	}
	snapStreamType := 1
	if extra.SnapStreamType != nil && (*extra.SnapStreamType == 0 || *extra.SnapStreamType == 1) {
		snapStreamType = *extra.SnapStreamType
	} else if rawSt := strings.TrimSpace(os.Getenv("SURV_RTSP_SNAP_STREAM")); rawSt == "0" || rawSt == "1" {
		if parsedSt, err := strconv.Atoi(rawSt); err == nil {
			snapStreamType = parsedSt
		}
	}

	return &ISCAdapter{
		baseURL:               trimmedBase,
		publicWSSURL:          trimmedPubWSS,
		lanWSSURL:             strings.TrimRight(strings.TrimSpace(extra.LanWSSURL), "/"),
		hostHeader:            strings.TrimSpace(extra.HostHeader),
		defaultProtocol:       defaultProto,
		streamExpand:          streamExpand,
		defaultRecordLocation: defaultRecLoc,
		appKey:                strings.TrimSpace(appKey),
		appSecret:             strings.TrimSpace(appSecret),
		factoryCode:           strings.ToUpper(strings.TrimSpace(factoryCode)),
		httpClient:            client,
		snapProxyURL:          snapProxyURL,
		snapProxyToken:        snapProxyToken,
		snapStreamType:        snapStreamType,
		snapHTTPClient: &http.Client{
			Timeout: 20 * time.Second,
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				MaxIdleConns:        4,
				IdleConnTimeout:     60 * time.Second,
				TLSHandshakeTimeout: 10 * time.Second,
			},
		},
	}, nil
}

func (a *ISCAdapter) Code() string {
	return "isc"
}

// buildArtemisStringToSign constructs the Hikvision Artemis canonical signing string.
// Content-MD5 and Date are NOT sent by this client, so no blank newlines are emitted for them.
func buildArtemisStringToSign(method, accept, contentType, appKey, nonce, tsMs, pathWithQuery string) string {
	canonicalHeaders := fmt.Sprintf("x-ca-key:%s\nx-ca-nonce:%s\nx-ca-timestamp:%s\n", appKey, nonce, tsMs)
	return strings.ToUpper(method) + "\n" +
		accept + "\n" +
		contentType + "\n" +
		canonicalHeaders +
		pathWithQuery
}

func signArtemisHMAC(appSecret, stringToSign string) string {
	mac := hmac.New(sha256.New, []byte(appSecret))
	mac.Write([]byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func randomNonceHex() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b[:])
}

type iscEnvelope struct {
	Code string          `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func (a *ISCAdapter) doArtemisPOST(ctx context.Context, apiPath string, bodyObj any, out any) error {
	payloadBytes, err := json.Marshal(bodyObj)
	if err != nil {
		return fmt.Errorf("marshal iSC request: %w", err)
	}

	reqURL := a.baseURL + apiPath
	parsedURL, err := url.Parse(reqURL)
	if err != nil {
		return fmt.Errorf("parse iSC url: %w", err)
	}
	pathWithQuery := parsedURL.EscapedPath()
	if parsedURL.RawQuery != "" {
		pathWithQuery += "?" + parsedURL.RawQuery
	}

	accept := "*/*"
	contentType := "application/json"
	nonce := randomNonceHex()
	tsMs := strconv.FormatInt(time.Now().UnixMilli(), 10)
	stringToSign := buildArtemisStringToSign(http.MethodPost, accept, contentType, a.appKey, nonce, tsMs, pathWithQuery)
	sig := signArtemisHMAC(a.appSecret, stringToSign)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(payloadBytes))
	if err != nil {
		return fmt.Errorf("create iSC request: %w", err)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Ca-Key", a.appKey)
	req.Header.Set("X-Ca-Nonce", nonce)
	req.Header.Set("X-Ca-Timestamp", tsMs)
	req.Header.Set("X-Ca-Signature-Headers", "x-ca-key,x-ca-nonce,x-ca-timestamp")
	req.Header.Set("X-Ca-Signature", sig)
	if a.hostHeader != "" {
		req.Host = a.hostHeader
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("iSC request %s failed: %w", apiPath, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, iscMaxResponseBytes))
	if err != nil {
		return fmt.Errorf("read iSC response %s: %w", apiPath, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("iSC HTTP %d on %s: %s", resp.StatusCode, apiPath, strings.TrimSpace(string(raw)))
	}

	var env iscEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("decode iSC response %s: %w", apiPath, err)
	}
	if env.Code != "0" && env.Code != "" {
		return fmt.Errorf("iSC API error [%s] on %s: %s", env.Code, apiPath, env.Msg)
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("decode iSC data on %s: %w", apiPath, err)
		}
	}
	return nil
}

func (a *ISCAdapter) inferFactoryCode(name string) string {
	if strings.Contains(name, "鳌头") {
		return "AOTOU"
	}
	if strings.Contains(name, "新和") {
		return "XINHE"
	}
	if a.factoryCode != "" && a.factoryCode != "ALL" {
		return a.factoryCode
	}
	return "XINHE"
}

func (a *ISCAdapter) TestConnection(ctx context.Context) error {
	var data struct {
		Total int `json:"total"`
	}
	return a.doArtemisPOST(ctx, "/artemis/api/resource/v1/regions", map[string]any{
		"pageNo":   1,
		"pageSize": 1,
	}, &data)
}

func (a *ISCAdapter) ListRegions(ctx context.Context) ([]domain.RegionInfo, error) {
	var out []domain.RegionInfo
	pageNo := 1
	const pageSize = 500
	for pageNo <= 100 {
		var data struct {
			Total int `json:"total"`
			List  []struct {
				IndexCode       string `json:"indexCode"`
				Name            string `json:"name"`
				ParentIndexCode string `json:"parentIndexCode"`
				RegionPath      string `json:"regionPath"`
				RegionPathName  string `json:"regionPathName"`
			} `json:"list"`
		}
		if err := a.doArtemisPOST(ctx, "/artemis/api/resource/v1/regions", map[string]any{
			"pageNo":   pageNo,
			"pageSize": pageSize,
		}, &data); err != nil {
			return nil, err
		}
		for _, r := range data.List {
			out = append(out, domain.RegionInfo{
				RegionCode:  strings.TrimSpace(r.IndexCode),
				RegionName:  strings.TrimSpace(r.Name),
				ParentCode:  strings.TrimSpace(r.ParentIndexCode),
				RegionPath:  strings.TrimSpace(r.RegionPath),
				FactoryCode: a.inferFactoryCode(r.RegionPathName + " " + r.Name),
			})
		}
		if len(data.List) == 0 || (data.Total > 0 && len(out) >= data.Total) || (data.Total == 0 && len(data.List) < pageSize) {
			break
		}
		pageNo++
	}
	return out, nil
}

type iscCameraRaw struct {
	CameraIndexCode    string          `json:"cameraIndexCode"`
	IndexCode          string          `json:"indexCode"`
	CameraName         string          `json:"cameraName"`
	Name               string          `json:"name"`
	CameraType         int             `json:"cameraType"`
	ChannelNo          json.RawMessage `json:"channelNo"`
	ChanNum            json.RawMessage `json:"chanNum"`
	EncodeDevIndexCode string          `json:"encodeDevIndexCode"`
	ParentIndexCode    string          `json:"parentIndexCode"`
	RegionIndexCode    string          `json:"regionIndexCode"`
	RegionName         string          `json:"regionName"`
	RegionPathName     string          `json:"regionPathName"`
	CapabilitySet      string          `json:"capabilitySet"`
	Capability         string          `json:"capability"`
	Status             json.RawMessage `json:"status"`
	InstallLocation    string          `json:"installLocation"`
}

func isISCNMSUnavailable(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	return strings.Contains(msg, "0x0240103a") ||
		strings.Contains(lower, "no available service") ||
		strings.Contains(lower, "component maybe not installed")
}

func parseOptionalOnlineStatus(raw json.RawMessage) (int, bool) {
	trimmed := strings.Trim(strings.TrimSpace(string(raw)), "\"")
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return 0, false
	}
	switch trimmed {
	case "1", "true":
		return 1, true
	case "0", "false":
		return 0, true
	default:
		if n, err := strconv.Atoi(trimmed); err == nil {
			if n == 1 {
				return 1, true
			}
			return 0, true
		}
		return 0, false
	}
}

func (a *ISCAdapter) fetchCamerasFromPath(ctx context.Context, apiPath string, regionNames map[string]string) ([]domain.Camera, error) {
	var out []domain.Camera
	seenTotal := 0
	pageNo := 1
	const pageSize = 500
	for pageNo <= 200 {
		var data struct {
			Total int            `json:"total"`
			List  []iscCameraRaw `json:"list"`
		}
		if err := a.doArtemisPOST(ctx, apiPath, map[string]any{
			"pageNo":   pageNo,
			"pageSize": pageSize,
		}, &data); err != nil {
			return nil, err
		}
		for idx, c := range data.List {
			camCode := firstNonEmpty(c.CameraIndexCode, c.IndexCode)
			if camCode == "" {
				continue
			}
			camName := firstNonEmpty(c.CameraName, c.Name, camCode)
			regCode := strings.TrimSpace(c.RegionIndexCode)
			regName := strings.TrimSpace(c.RegionName)
			if regName == "" {
				regName = regionNames[regCode]
			}
			nvrCode := strings.TrimSpace(c.EncodeDevIndexCode)
			if nvrCode == "" {
				pCode := strings.TrimSpace(c.ParentIndexCode)
				if pCode != "" && pCode != regCode {
					nvrCode = pCode
				}
			}
			capStr := firstNonEmpty(c.CapabilitySet, c.Capability)
			capLower := strings.ToLower(capStr)
			ptz := strings.Contains(capLower, "ptz") || c.CameraType == 1 || c.CameraType == 2
			chNo := parseFlexInt(c.ChannelNo)
			if chNo <= 0 {
				chNo = parseFlexInt(c.ChanNum)
			}
			if chNo <= 0 {
				chNo = idx + 1
			}
			out = append(out, domain.Camera{
				FactoryCode:     a.inferFactoryCode(c.RegionPathName + " " + regName + " " + camName),
				NVRCode:         nvrCode,
				RegionCode:      regCode,
				RegionName:      regName,
				CameraIndexCode: camCode,
				CameraName:      camName,
				ChannelNo:       chNo,
				Capability:      capStr,
				PTZSupported:    ptz,
				InstallLocation: strings.TrimSpace(c.InstallLocation),
				Enabled:         true,
				Sort:            len(out) + 1,
			})
		}
		seenTotal += len(data.List)
		if len(data.List) == 0 || (data.Total > 0 && seenTotal >= data.Total) || (data.Total == 0 && len(data.List) < pageSize) {
			break
		}
		pageNo++
	}
	return out, nil
}

func (a *ISCAdapter) SyncCameras(ctx context.Context) ([]domain.Camera, error) {
	regionNames := make(map[string]string)
	if regions, err := a.ListRegions(ctx); err == nil {
		for _, r := range regions {
			regionNames[r.RegionCode] = r.RegionName
		}
	}

	// Prefer v2 camera search (carries encodeDevIndexCode & regionPathName), fallback to v1 cameras.
	if cams, err := a.fetchCamerasFromPath(ctx, "/artemis/api/resource/v2/camera/search", regionNames); err == nil && len(cams) > 0 {
		return cams, nil
	}
	return a.fetchCamerasFromPath(ctx, "/artemis/api/resource/v1/cameras", regionNames)
}

func (a *ISCAdapter) SyncEncodeDevices(ctx context.Context) ([]domain.EncodeDeviceInfo, error) {
	var out []domain.EncodeDeviceInfo
	pageNo := 1
	const pageSize = 500
	for pageNo <= 100 {
		var data struct {
			Total int `json:"total"`
			List  []struct {
				IndexCode       string          `json:"indexCode"`
				Name            string          `json:"name"`
				DevTypeCode     string          `json:"devTypeCode"`
				DeviceModel     string          `json:"deviceModel"`
				DevResourceType string          `json:"devResourceType"`
				IP              string          `json:"ip"`
				Address         string          `json:"address"`
				Port            json.RawMessage `json:"port"`
				TreatyType      string          `json:"treatyType"`
				RegionIndexCode string          `json:"regionIndexCode"`
				RegionName      string          `json:"regionName"`
				RegionPathName  string          `json:"regionPathName"`
				ChanNum         json.RawMessage `json:"chanNum"`
				ChannelNum      json.RawMessage `json:"channelNum"`
			} `json:"list"`
		}
		if err := a.doArtemisPOST(ctx, "/artemis/api/resource/v1/encodeDevice/search", map[string]any{
			"pageNo":   pageNo,
			"pageSize": pageSize,
		}, &data); err != nil {
			return nil, err
		}
		for _, d := range data.List {
			code := strings.TrimSpace(d.IndexCode)
			if code == "" {
				continue
			}
			model := firstNonEmpty(d.DeviceModel, d.DevTypeCode, d.DevResourceType)
			ip := firstNonEmpty(d.IP, d.Address)
			port := parseFlexInt(d.Port)
			if port <= 0 {
				port = 8000
			}
			chCap := parseFlexInt(d.ChanNum)
			if chCap <= 0 {
				chCap = parseFlexInt(d.ChannelNum)
			}
			out = append(out, domain.EncodeDeviceInfo{
				NVRCode:         code,
				NVRName:         firstNonEmpty(d.Name, code),
				FactoryCode:     a.inferFactoryCode(d.RegionPathName + " " + d.RegionName + " " + d.Name),
				DeviceModel:     model,
				IPAddress:       ip,
				Port:            port,
				AccessProtocol:  strings.TrimSpace(d.TreatyType),
				ChannelCapacity: chCap,
				RegionCode:      strings.TrimSpace(d.RegionIndexCode),
			})
		}
		if len(data.List) == 0 || (data.Total > 0 && len(out) >= data.Total) || (data.Total == 0 && len(data.List) < pageSize) {
			break
		}
		pageNo++
	}
	return out, nil
}

func (a *ISCAdapter) fallbackEncodeDeviceOnlineFromIRDS(ctx context.Context, requested []string) (map[string]int, error) {
	statusMap := make(map[string]int)
	seenTotal := 0
	pageNo := 1
	const pageSize = 500
	for pageNo <= 100 {
		var data struct {
			Total int `json:"total"`
			List  []struct {
				IndexCode string          `json:"indexCode"`
				Status    json.RawMessage `json:"status"`
			} `json:"list"`
		}
		if err := a.doArtemisPOST(ctx, "/artemis/api/resource/v1/encodeDevice/search", map[string]any{
			"pageNo":   pageNo,
			"pageSize": pageSize,
		}, &data); err != nil {
			return nil, err
		}
		for _, d := range data.List {
			code := strings.TrimSpace(d.IndexCode)
			if code == "" {
				continue
			}
			st, ok := parseOptionalOnlineStatus(d.Status)
			if !ok {
				st = 1
			}
			statusMap[code] = st
		}
		seenTotal += len(data.List)
		if len(data.List) == 0 || (data.Total > 0 && seenTotal >= data.Total) || (data.Total == 0 && len(data.List) < pageSize) {
			break
		}
		pageNo++
	}
	result := make(map[string]int, len(requested))
	for _, code := range requested {
		result[code] = statusMap[code]
	}
	return result, nil
}

func (a *ISCAdapter) GetEncodeDeviceOnlineStatus(ctx context.Context, deviceIndexCodes []string) (map[string]int, error) {
	result := make(map[string]int, len(deviceIndexCodes))
	cleaned := make([]string, 0, len(deviceIndexCodes))
	for _, code := range deviceIndexCodes {
		if c := strings.TrimSpace(code); c != "" {
			cleaned = append(cleaned, c)
		}
	}
	const batchSize = 200
	for start := 0; start < len(cleaned); start += batchSize {
		end := start + batchSize
		if end > len(cleaned) {
			end = len(cleaned)
		}
		batch := cleaned[start:end]
		var data struct {
			List []struct {
				IndexCode string `json:"indexCode"`
				Online    int    `json:"online"`
			} `json:"list"`
		}
		if err := a.doArtemisPOST(ctx, "/artemis/api/nms/v1/online/encode_device/get", map[string]any{
			"indexCodes": batch,
			"pageNo":     1,
			"pageSize":   len(batch),
		}, &data); err != nil {
			if isISCNMSUnavailable(err) {
				return a.fallbackEncodeDeviceOnlineFromIRDS(ctx, cleaned)
			}
			return nil, err
		}
		for _, item := range data.List {
			status := 0
			if item.Online == 1 {
				status = 1
			}
			result[strings.TrimSpace(item.IndexCode)] = status
		}
	}
	return result, nil
}

func (a *ISCAdapter) fallbackCameraOnlineFromIRDS(ctx context.Context, requested []string) (map[string]int, error) {
	statusMap := make(map[string]int)
	seenTotal := 0
	pageNo := 1
	const pageSize = 500
	for pageNo <= 200 {
		var data struct {
			Total int            `json:"total"`
			List  []iscCameraRaw `json:"list"`
		}
		if err := a.doArtemisPOST(ctx, "/artemis/api/resource/v2/camera/search", map[string]any{
			"pageNo":   pageNo,
			"pageSize": pageSize,
		}, &data); err != nil {
			return nil, err
		}
		for _, c := range data.List {
			code := firstNonEmpty(c.CameraIndexCode, c.IndexCode)
			if code == "" {
				continue
			}
			st, ok := parseOptionalOnlineStatus(c.Status)
			if !ok {
				st = 1
			}
			statusMap[code] = st
		}
		seenTotal += len(data.List)
		if len(data.List) == 0 || (data.Total > 0 && seenTotal >= data.Total) || (data.Total == 0 && len(data.List) < pageSize) {
			break
		}
		pageNo++
	}
	result := make(map[string]int, len(requested))
	for _, code := range requested {
		result[code] = statusMap[code]
	}
	return result, nil
}

func (a *ISCAdapter) GetOnlineStatus(ctx context.Context, cameraIndexCodes []string) (map[string]int, error) {
	result := make(map[string]int, len(cameraIndexCodes))
	cleaned := make([]string, 0, len(cameraIndexCodes))
	for _, code := range cameraIndexCodes {
		if c := strings.TrimSpace(code); c != "" {
			cleaned = append(cleaned, c)
		}
	}
	const batchSize = 200
	for start := 0; start < len(cleaned); start += batchSize {
		end := start + batchSize
		if end > len(cleaned) {
			end = len(cleaned)
		}
		batch := cleaned[start:end]
		var data struct {
			List []struct {
				IndexCode string `json:"indexCode"`
				Online    int    `json:"online"`
			} `json:"list"`
		}
		if err := a.doArtemisPOST(ctx, "/artemis/api/nms/v1/online/camera/get", map[string]any{
			"indexCodes": batch,
			"pageNo":     1,
			"pageSize":   len(batch),
		}, &data); err != nil {
			if isISCNMSUnavailable(err) {
				return a.fallbackCameraOnlineFromIRDS(ctx, cleaned)
			}
			return nil, err
		}
		for _, item := range data.List {
			status := 0
			if item.Online == 1 {
				status = 1
			}
			result[strings.TrimSpace(item.IndexCode)] = status
		}
	}
	return result, nil
}

func (a *ISCAdapter) selectMediaBase(routeMode string) (string, string) {
	if strings.EqualFold(strings.TrimSpace(routeMode), "lan") && a.lanWSSURL != "" {
		return a.lanWSSURL, "lan"
	}
	return a.publicWSSURL, "public"
}

func (a *ISCAdapter) rewriteStreamURL(rawURL, proto, targetBase string) (string, string, error) {
	finalURL := strings.TrimSpace(rawURL)
	playerMode := "h5player"
	switch proto {
	case "ws", "wss":
		rewritten, err := RewriteMediaWSSURL(finalURL, targetBase)
		if err != nil {
			return "", "", err
		}
		return rewritten, playerMode, nil
	case "hls":
		playerMode = "hls"
		baseForHLS := targetBase
		if baseForHLS != "" {
			if pu, err := url.Parse(baseForHLS); err == nil {
				ps := strings.ToLower(pu.Scheme)
				if ps != "http" && ps != "https" {
					baseForHLS = ""
				}
			}
		}
		rewritten, err := RewriteMediaStreamURL(finalURL, baseForHLS, proto)
		if err != nil {
			return "", "", err
		}
		return rewritten, playerMode, nil
	case "webrtc":
		return finalURL, "webrtc", nil
	default:
		return finalURL, playerMode, nil
	}
}

func (a *ISCAdapter) GetPreviewStream(ctx context.Context, cameraIndexCode string, streamType int, protocol string) (*domain.StreamURLResult, error) {
	return a.GetPreviewStreamWithOptions(ctx, cameraIndexCode, domain.PreviewOptions{
		StreamType: streamType,
		Protocol:   protocol,
	})
}

func (a *ISCAdapter) GetPreviewStreamWithOptions(ctx context.Context, cameraIndexCode string, opts domain.PreviewOptions) (*domain.StreamURLResult, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, errors.New("cameraIndexCode is required")
	}
	proto := strings.ToLower(strings.TrimSpace(opts.Protocol))
	if proto == "" {
		proto = a.defaultProtocol
	}
	reqBody := map[string]any{
		"cameraIndexCode": code,
		"streamType":      opts.StreamType,
		"protocol":        proto,
		"transmode":       1,
	}
	if (proto == "ws" || proto == "wss") && a.streamExpand != "" {
		reqBody["expand"] = a.streamExpand
	}
	var data struct {
		URL string `json:"url"`
	}
	if err := a.doArtemisPOST(ctx, "/artemis/api/video/v2/cameras/previewURLs", reqBody, &data); err != nil {
		return nil, err
	}

	targetBase, routeMode := a.selectMediaBase(opts.RouteMode)
	finalURL, playerMode, err := a.rewriteStreamURL(data.URL, proto, targetBase)
	if err != nil {
		return nil, err
	}

	return &domain.StreamURLResult{
		CameraIndexCode: code,
		ProviderCode:    "isc",
		PlayerMode:      playerMode,
		Protocol:        proto,
		URL:             finalURL,
		StreamType:      opts.StreamType,
		ExpiresAt:       time.Now().Add(4 * time.Minute).In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05"),
		RenewAfterSec:   240,
		RouteMode:       routeMode,
	}, nil
}

func (a *ISCAdapter) GetPlaybackStream(ctx context.Context, cameraIndexCode string, beginTime, endTime time.Time, protocol string) (*domain.StreamURLResult, error) {
	return a.GetPlaybackStreamWithOptions(ctx, cameraIndexCode, beginTime, endTime, domain.PlaybackOptions{
		Protocol: protocol,
	})
}

func (a *ISCAdapter) GetPlaybackStreamWithOptions(ctx context.Context, cameraIndexCode string, beginTime, endTime time.Time, opts domain.PlaybackOptions) (*domain.StreamURLResult, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, errors.New("cameraIndexCode is required")
	}
	proto := strings.ToLower(strings.TrimSpace(opts.Protocol))
	if proto == "" {
		proto = a.defaultProtocol
	}
	recLoc := a.defaultRecordLocation
	if opts.RecordLocation != nil {
		recLoc = *opts.RecordLocation
	}
	loc := db.ShanghaiLoc()
	bLocal := beginTime.In(loc)
	eLocal := endTime.In(loc)

	reqBody := map[string]any{
		"cameraIndexCode": code,
		"recordLocation":  recLoc,
		"protocol":        proto,
		"transmode":       1,
		"beginTime":       bLocal.Format("2006-01-02T15:04:05.000+08:00"),
		"endTime":         eLocal.Format("2006-01-02T15:04:05.000+08:00"),
	}
	if (proto == "ws" || proto == "wss") && a.streamExpand != "" {
		reqBody["expand"] = a.streamExpand
	}
	if opts.LockType != nil {
		reqBody["lockType"] = *opts.LockType
	}

	var data struct {
		URL  string `json:"url"`
		List []struct {
			BeginTime string          `json:"beginTime"`
			EndTime   string          `json:"endTime"`
			Size      json.RawMessage `json:"size"`
		} `json:"list"`
	}
	if err := a.doArtemisPOST(ctx, "/artemis/api/video/v2/cameras/playbackURLs", reqBody, &data); err != nil {
		return nil, err
	}

	targetBase, routeMode := a.selectMediaBase(opts.RouteMode)
	finalURL, playerMode, err := a.rewriteStreamURL(data.URL, proto, targetBase)
	if err != nil {
		return nil, err
	}

	segments := make([]domain.PlaybackSegment, 0, len(data.List))
	for _, seg := range data.List {
		sbDisplay, sbUTC := formatISCTimePair(seg.BeginTime, loc)
		seDisplay, seUTC := formatISCTimePair(seg.EndTime, loc)
		segments = append(segments, domain.PlaybackSegment{
			BeginTime: sbDisplay,
			EndTime:   seDisplay,
			BeginUTC:  sbUTC,
			EndUTC:    seUTC,
			Size:      parseFlexInt64(seg.Size),
		})
	}

	return &domain.StreamURLResult{
		CameraIndexCode: code,
		ProviderCode:    "isc",
		PlayerMode:      playerMode,
		Protocol:        proto,
		URL:             finalURL,
		StreamType:      0,
		ExpiresAt:       time.Now().Add(4 * time.Minute).In(loc).Format("2006-01-02 15:04:05"),
		RenewAfterSec:   240,
		BeginTime:       bLocal.Format("2006-01-02 15:04:05"),
		EndTime:         eLocal.Format("2006-01-02 15:04:05"),
		BeginUTC:        beginTime.UTC().Format("2006-01-02T15:04:05Z"),
		EndUTC:          endTime.UTC().Format("2006-01-02T15:04:05Z"),
		RecordLocation:  recLoc,
		RouteMode:       routeMode,
		Segments:        segments,
	}, nil
}

func (a *ISCAdapter) PTZControl(ctx context.Context, cmd domain.PTZCommand) error {
	if strings.TrimSpace(cmd.CameraIndexCode) == "" {
		return errors.New("cameraIndexCode is required")
	}
	speed := cmd.Speed
	if speed <= 0 || speed > 100 {
		speed = 50
	}
	return a.doArtemisPOST(ctx, "/artemis/api/video/v1/ptzs/controlling", map[string]any{
		"cameraIndexCode": strings.TrimSpace(cmd.CameraIndexCode),
		"action":          cmd.Action,
		"command":         strings.ToUpper(strings.TrimSpace(cmd.Command)),
		"speed":           speed,
	}, nil)
}

func (a *ISCAdapter) CaptureSnapshot(ctx context.Context, cameraIndexCode string) (*domain.SnapshotResult, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, errors.New("cameraIndexCode is required")
	}
	var data struct {
		PicURL string `json:"picUrl"`
	}
	if err := a.doArtemisPOST(ctx, "/artemis/api/video/v1/manualCapture", map[string]any{
		"cameraIndexCode": code,
	}, &data); err != nil {
		return nil, err
	}
	return &domain.SnapshotResult{
		CameraIndexCode: code,
		ProviderCode:    "isc",
		ImageURL:        strings.TrimSpace(data.PicURL),
		CapturedAt:      time.Now().In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05"),
		Message:         "抓拍成功",
	}, nil
}

func (a *ISCAdapter) fetchRTSPPreviewURL(ctx context.Context, cameraIndexCode string, streamType int) (string, error) {
	var data struct {
		URL string `json:"url"`
	}
	if err := a.doArtemisPOST(ctx, "/artemis/api/video/v2/cameras/previewURLs", map[string]any{
		"cameraIndexCode": cameraIndexCode,
		"streamType":      streamType,
		"protocol":        "rtsp",
		"transmode":       1,
	}, &data); err != nil {
		return "", err
	}
	u := strings.TrimSpace(data.URL)
	if u == "" {
		return "", errors.New("iSC previewURLs returned empty rtsp url")
	}
	return u, nil
}

func (a *ISCAdapter) fetchSnapshotViaRTSPRelay(ctx context.Context, rtspURL string) ([]byte, string, error) {
	bodyBytes, err := json.Marshal(map[string]any{"rtspUrl": rtspURL})
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.snapProxyURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, "", fmt.Errorf("create rtsp snap request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "image/jpeg,application/json")
	req.Header.Set("X-Snap-Token", a.snapProxyToken)

	resp, err := a.snapHTTPClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("rtsp snap relay request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, "", fmt.Errorf("rtsp snap relay HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, iscMaxSnapshotBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read rtsp snap relay body: %w", err)
	}
	if len(data) > iscMaxSnapshotBytes {
		return nil, "", errors.New("rtsp snap relay image exceeds 5 MiB limit")
	}
	if len(data) == 0 {
		return nil, "", errors.New("rtsp snap relay returned empty image")
	}
	ct, ok := detectImageContentType(resp.Header.Get("Content-Type"), data)
	if !ok {
		return nil, "", errors.New("rtsp snap relay response is not a valid image")
	}
	return data, ct, nil
}

// CaptureSnapshotBytes fetches a live JPEG frame. When SURV_RTSP_SNAP_URL / SURV_RTSP_SNAP_TOKEN
// (or extraConfigJSON snapProxyUrl/snapProxyToken) are configured, it captures directly via the LAN
// RTSP single-frame relay (bypassing iSC ASW/pStor error 0x01902015); otherwise falls back to manualCapture.
func (a *ISCAdapter) CaptureSnapshotBytes(ctx context.Context, cameraIndexCode string, streamType int) ([]byte, string, string, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, "", "", errors.New("cameraIndexCode is required")
	}
	if a.snapProxyURL != "" && a.snapProxyToken != "" {
		st := streamType
		if st != 0 && st != 1 {
			st = a.snapStreamType
		}
		candidates := []int{st}
		if st == 1 {
			candidates = append(candidates, 0)
		}
		var lastErr error
		for _, trySt := range candidates {
			rtspURL, err := a.fetchRTSPPreviewURL(ctx, code, trySt)
			if err != nil {
				lastErr = err
				continue
			}
			imgBytes, ct, err := a.fetchSnapshotViaRTSPRelay(ctx, rtspURL)
			if err == nil {
				return imgBytes, ct, fmt.Sprintf("rtsp-relay://stream%d", trySt), nil
			}
			lastErr = err
		}
		return nil, "", "", lastErr
	}

	snap, err := a.CaptureSnapshot(ctx, code)
	if err != nil {
		return nil, "", "", err
	}
	data, ct, err := a.DownloadSnapshotBytes(ctx, snap.ImageURL)
	if err != nil {
		return nil, "", snap.ImageURL, err
	}
	return data, ct, snap.ImageURL, nil
}

// SubscribeEvents registers an HTTP/HTTPS event callback with Hikvision iSC els/esc.
// NOTE: verified on live iSC V1.7.0 / Artemis 3.6.4 that the OpenAPI path is SINGULAR.
func (a *ISCAdapter) SubscribeEvents(ctx context.Context, spec domain.ISCEventSubscriptionSpec) error {
	if len(spec.EventTypes) == 0 {
		return errors.New("eventTypes must not be empty")
	}
	dest := strings.TrimSpace(spec.EventDest)
	if dest == "" {
		return errors.New("eventDest is required")
	}
	body := map[string]any{
		"eventTypes": spec.EventTypes,
		"eventDest":  dest,
		"subType":    spec.SubType,
	}
	if len(spec.EventLvl) > 0 {
		body["eventLvl"] = spec.EventLvl
	}
	return a.doArtemisPOST(ctx, "/artemis/api/eventService/v1/eventSubscriptionByEventTypes", body, nil)
}

// GetEventSubscriptions queries active iSC event subscriptions.
func (a *ISCAdapter) GetEventSubscriptions(ctx context.Context) ([]domain.ISCEventSubscriptionItem, error) {
	var data struct {
		Detail []struct {
			EventTypes []int  `json:"eventTypes"`
			EventDest  string `json:"eventDest"`
		} `json:"detail"`
	}
	if err := a.doArtemisPOST(ctx, "/artemis/api/eventService/v1/eventSubscriptionView", map[string]any{}, &data); err != nil {
		return nil, err
	}
	out := make([]domain.ISCEventSubscriptionItem, 0, len(data.Detail))
	for _, item := range data.Detail {
		out = append(out, domain.ISCEventSubscriptionItem{
			EventTypes: item.EventTypes,
			EventDest:  strings.TrimSpace(item.EventDest),
		})
	}
	return out, nil
}

// UnsubscribeEvents removes iSC event subscriptions for the given eventType codes.
func (a *ISCAdapter) UnsubscribeEvents(ctx context.Context, eventTypes []int) error {
	if len(eventTypes) == 0 {
		return errors.New("eventTypes must not be empty")
	}
	return a.doArtemisPOST(ctx, "/artemis/api/eventService/v1/eventUnSubscriptionByEventTypes", map[string]any{
		"eventTypes": eventTypes,
	}, nil)
}

func isPrivateOrLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// DownloadSnapshotBytes fetches snapshot image bytes (<= 5 MiB) and validates HTTP 200 and image Content-Type or magic bytes.
// Supports relative /pic?... paths (resolved against baseURL) and prefers rewriting private/loopback iSC hosts
// (e.g. 192.168.7.250:6040) to baseURL first so cloud callers avoid TCP timeouts.
func (a *ISCAdapter) DownloadSnapshotBytes(ctx context.Context, rawPicURL string) ([]byte, string, error) {
	trimmed := strings.TrimSpace(rawPicURL)
	if trimmed == "" {
		return nil, "", errors.New("snapshot url is empty")
	}
	if strings.HasPrefix(trimmed, "/") && a.baseURL != "" {
		trimmed = a.baseURL + trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, "", errors.New("invalid snapshot url")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if (scheme != "http" && scheme != "https") || strings.TrimSpace(parsed.Host) == "" {
		return nil, "", errors.New("snapshot url must be http or https with valid host")
	}

	var rewriteURL string
	var preferRewrite bool
	if a.baseURL != "" {
		if bu, err := url.Parse(a.baseURL); err == nil && bu.Host != "" && !strings.EqualFold(bu.Host, parsed.Host) {
			uCopy := *parsed
			uCopy.Scheme = bu.Scheme
			uCopy.Host = bu.Host
			rewriteURL = uCopy.String()
			if isPrivateOrLoopbackHost(parsed.Hostname()) && !isPrivateOrLoopbackHost(bu.Hostname()) {
				preferRewrite = true
			}
		}
	}

	candidates := make([]string, 0, 2)
	if preferRewrite && rewriteURL != "" {
		candidates = append(candidates, rewriteURL, parsed.String())
	} else {
		candidates = append(candidates, parsed.String())
		if rewriteURL != "" {
			candidates = append(candidates, rewriteURL)
		}
	}

	var lastErr error
	for _, target := range candidates {
		data, ct, fetchErr := a.fetchSnapshotOnce(ctx, target)
		if fetchErr == nil {
			return data, ct, nil
		}
		lastErr = fetchErr
	}
	return nil, "", lastErr
}

func (a *ISCAdapter) fetchSnapshotOnce(ctx context.Context, targetURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, "", errors.New("create snapshot request failed")
	}
	if a.hostHeader != "" {
		req.Host = a.hostHeader
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("download snapshot failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("snapshot HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, iscMaxSnapshotBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read snapshot body failed: %w", err)
	}
	if len(body) > iscMaxSnapshotBytes {
		return nil, "", errors.New("snapshot exceeds 5 MiB limit")
	}
	if len(body) == 0 {
		return nil, "", errors.New("snapshot response is empty")
	}

	contentType, ok := detectImageContentType(resp.Header.Get("Content-Type"), body)
	if !ok {
		return nil, "", errors.New("snapshot response is not a valid image")
	}
	return body, contentType, nil
}

func detectImageContentType(headerCT string, body []byte) (string, bool) {
	if len(body) >= 3 && body[0] == 0xFF && body[1] == 0xD8 && body[2] == 0xFF {
		return "image/jpeg", true
	}
	if len(body) >= 8 && body[0] == 0x89 && body[1] == 0x50 && body[2] == 0x4E && body[3] == 0x47 &&
		body[4] == 0x0D && body[5] == 0x0A && body[6] == 0x1A && body[7] == 0x0A {
		return "image/png", true
	}
	if len(body) >= 12 && string(body[0:4]) == "RIFF" && string(body[8:12]) == "WEBP" {
		return "image/webp", true
	}
	ct := strings.ToLower(strings.TrimSpace(headerCT))
	if idx := strings.Index(ct, ";"); idx > 0 {
		ct = strings.TrimSpace(ct[:idx])
	}
	if strings.HasPrefix(ct, "image/") {
		return ct, true
	}
	return "", false
}

func parseFlexInt(raw json.RawMessage) int {
	return int(parseFlexInt64(raw))
}

func parseFlexInt64(raw json.RawMessage) int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		v, _ := strconv.ParseInt(strings.TrimSpace(str), 10, 64)
		return v
	}
	return 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func formatISCTimePair(raw string, loc *time.Location) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	rfcLayouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.000-07:00",
		"2006-01-02T15:04:05-07:00",
	}
	for _, layout := range rfcLayouts {
		if t, err := time.Parse(layout, trimmed); err == nil {
			return t.In(loc).Format("2006-01-02 15:04:05"), t.UTC().Format("2006-01-02T15:04:05Z")
		}
	}
	localLayouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	}
	for _, layout := range localLayouts {
		if t, err := time.ParseInLocation(layout, trimmed, loc); err == nil {
			return t.In(loc).Format("2006-01-02 15:04:05"), t.UTC().Format("2006-01-02T15:04:05Z")
		}
	}
	return trimmed, ""
}
