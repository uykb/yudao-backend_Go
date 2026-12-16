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
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"yw-attendance-engine/internal/adapters/db"
	domain "yw-attendance-engine/internal/domain/surveillance"
)

const iscMaxResponseBytes = 4 << 20 // 4 MiB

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

// ISCAdapter implements SurveillanceProvider against Hikvision iSecure Center (Artemis OpenAPI).
type ISCAdapter struct {
	baseURL      string
	publicWSSURL string
	appKey       string
	appSecret    string
	factoryCode  string
	httpClient   *http.Client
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

	client := sharedISCHTTPClient
	if strings.TrimSpace(extraConfigJSON) != "" {
		var extra struct {
			InsecureSkipVerify bool `json:"insecureSkipVerify"`
		}
		if json.Unmarshal([]byte(extraConfigJSON), &extra) == nil && extra.InsecureSkipVerify {
			client = sharedISCInsecureHTTPClient
		}
	}

	return &ISCAdapter{
		baseURL:      trimmedBase,
		publicWSSURL: strings.TrimSpace(publicWSSURL),
		appKey:       strings.TrimSpace(appKey),
		appSecret:    strings.TrimSpace(appSecret),
		factoryCode:  strings.ToUpper(strings.TrimSpace(factoryCode)),
		httpClient:   client,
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
				FactoryCode: a.inferFactoryCode(r.Name),
			})
		}
		if len(data.List) < pageSize || len(out) >= data.Total {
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

	var out []domain.Camera
	pageNo := 1
	const pageSize = 500
	for pageNo <= 200 {
		var data struct {
			Total int `json:"total"`
			List  []struct {
				CameraIndexCode string `json:"cameraIndexCode"`
				CameraName      string `json:"cameraName"`
				CameraType      int    `json:"cameraType"`
				ChannelNo       string `json:"channelNo"`
				RegionIndexCode string `json:"regionIndexCode"`
				CapabilitySet   string `json:"capabilitySet"`
				InstallLocation string `json:"installLocation"`
			} `json:"list"`
		}
		if err := a.doArtemisPOST(ctx, "/artemis/api/resource/v1/cameras", map[string]any{
			"pageNo":   pageNo,
			"pageSize": pageSize,
		}, &data); err != nil {
			return nil, err
		}
		for idx, c := range data.List {
			regCode := strings.TrimSpace(c.RegionIndexCode)
			regName := regionNames[regCode]
			capLower := strings.ToLower(strings.TrimSpace(c.CapabilitySet))
			ptz := strings.Contains(capLower, "ptz") || c.CameraType == 1 || c.CameraType == 2
			chNo, _ := strconv.Atoi(strings.TrimSpace(c.ChannelNo))
			if chNo <= 0 {
				chNo = idx + 1
			}
			out = append(out, domain.Camera{
				FactoryCode:     a.inferFactoryCode(regName + " " + c.CameraName),
				RegionCode:      regCode,
				RegionName:      regName,
				CameraIndexCode: strings.TrimSpace(c.CameraIndexCode),
				CameraName:      strings.TrimSpace(c.CameraName),
				ChannelNo:       chNo,
				Capability:      strings.TrimSpace(c.CapabilitySet),
				PTZSupported:    ptz,
				InstallLocation: strings.TrimSpace(c.InstallLocation),
				Enabled:         true,
				Sort:            len(out) + 1,
			})
		}
		if len(data.List) < pageSize || len(out) >= data.Total {
			break
		}
		pageNo++
	}
	return out, nil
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

func (a *ISCAdapter) GetPreviewStream(ctx context.Context, cameraIndexCode string, streamType int, protocol string) (*domain.StreamURLResult, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, errors.New("cameraIndexCode is required")
	}
	proto := strings.ToLower(strings.TrimSpace(protocol))
	if proto == "" {
		proto = "wss"
	}
	var data struct {
		URL string `json:"url"`
	}
	if err := a.doArtemisPOST(ctx, "/artemis/api/video/v2/cameras/previewURLs", map[string]any{
		"cameraIndexCode": code,
		"streamType":      streamType,
		"protocol":        proto,
		"transmode":       1,
	}, &data); err != nil {
		return nil, err
	}

	finalURL := strings.TrimSpace(data.URL)
	playerMode := "h5player"
	if proto == "ws" || proto == "wss" {
		rewritten, err := RewriteMediaWSSURL(finalURL, a.publicWSSURL)
		if err != nil {
			return nil, err
		}
		finalURL = rewritten
	} else if proto == "hls" {
		playerMode = "hls"
	} else if proto == "webrtc" {
		playerMode = "webrtc"
	}

	return &domain.StreamURLResult{
		CameraIndexCode: code,
		ProviderCode:    "isc",
		PlayerMode:      playerMode,
		Protocol:        proto,
		URL:             finalURL,
		StreamType:      streamType,
		ExpiresAt:       time.Now().Add(4 * time.Minute).In(db.ShanghaiLoc()).Format("2006-01-02 15:04:05"),
		RenewAfterSec:   240,
	}, nil
}

func (a *ISCAdapter) GetPlaybackStream(ctx context.Context, cameraIndexCode string, beginTime, endTime time.Time, protocol string) (*domain.StreamURLResult, error) {
	code := strings.TrimSpace(cameraIndexCode)
	if code == "" {
		return nil, errors.New("cameraIndexCode is required")
	}
	proto := strings.ToLower(strings.TrimSpace(protocol))
	if proto == "" {
		proto = "wss"
	}
	loc := db.ShanghaiLoc()
	var data struct {
		URL string `json:"url"`
	}
	if err := a.doArtemisPOST(ctx, "/artemis/api/video/v2/cameras/playbackURLs", map[string]any{
		"cameraIndexCode": code,
		"recordLocation":  0,
		"protocol":        proto,
		"transmode":       1,
		"beginTime":       beginTime.In(loc).Format("2006-01-02T15:04:05.000+08:00"),
		"endTime":         endTime.In(loc).Format("2006-01-02T15:04:05.000+08:00"),
	}, &data); err != nil {
		return nil, err
	}

	finalURL := strings.TrimSpace(data.URL)
	playerMode := "h5player"
	if proto == "ws" || proto == "wss" {
		rewritten, err := RewriteMediaWSSURL(finalURL, a.publicWSSURL)
		if err != nil {
			return nil, err
		}
		finalURL = rewritten
	} else if proto == "hls" {
		playerMode = "hls"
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
