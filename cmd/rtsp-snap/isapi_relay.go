package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxISAPIBodyBytes  = 2 << 20   // 2 MiB (compatible with multipart alarms containing images; oversized images are discarded in RAM)
	maxISAPIPartBytes  = 64 << 10
	maxInlineJPEGBytes = 512 << 10 // 512 KiB max inline alarm snapshot forwarded as base64
)

type cameraMapping struct {
	Code string
	Name string
}

type isapiEventAlert struct {
	IPAddress        string `xml:"ipAddress"`
	ChannelID        string `xml:"channelID"`
	DynChannelID     string `xml:"dynChannelID"`
	ChannelName      string `xml:"channelName"`
	DateTime         string `xml:"dateTime"`
	EventType        string `xml:"eventType"`
	EventState       string `xml:"eventState"`
	EventDescription string `xml:"eventDescription"`
}

type isapiRelay struct {
	forwardURL   string
	forwardToken string
	cameraMap    map[string]cameraMapping
	debounce     time.Duration
	vmdDebounce  time.Duration
	client       *http.Client

	mu       sync.Mutex
	lastSent map[string]time.Time
}

func newISAPIRelayFromEnv() *isapiRelay {
	forwardURL := strings.TrimSpace(os.Getenv("ISAPI_FORWARD_URL"))
	forwardToken := strings.TrimSpace(os.Getenv("ISAPI_FORWARD_TOKEN"))
	camMap := parseCameraMap(os.Getenv("ISAPI_CAMERA_MAP"))
	debounceSec := envInt("ISAPI_DEBOUNCE_SEC", 20, 5, 120)
	vmdDebounceSec := envInt("ISAPI_VMD_DEBOUNCE_SEC", 60, 15, 300)
	rl := newISAPIRelay(forwardURL, forwardToken, camMap, time.Duration(debounceSec)*time.Second)
	rl.vmdDebounce = time.Duration(vmdDebounceSec) * time.Second
	return rl
}

func newISAPIRelay(forwardURL, forwardToken string, camMap map[string]cameraMapping, debounce time.Duration) *isapiRelay {
	if debounce <= 0 {
		debounce = 20 * time.Second
	}
	vmdDebounce := debounce
	if vmdDebounce < 60*time.Second {
		vmdDebounce = 60 * time.Second
	}
	if camMap == nil {
		camMap = map[string]cameraMapping{}
	}
	return &isapiRelay{
		forwardURL:   strings.TrimSpace(forwardURL),
		forwardToken: strings.TrimSpace(forwardToken),
		cameraMap:    camMap,
		debounce:     debounce,
		vmdDebounce:  vmdDebounce,
		client: &http.Client{
			Timeout: 8 * time.Second,
		},
		lastSent: make(map[string]time.Time),
	}
}

// parseCameraMap parses "ip:ch=cameraIndexCode|cameraName;..." entries.
func parseCameraMap(raw string) map[string]cameraMapping {
	out := make(map[string]cameraMapping)
	for _, item := range strings.Split(raw, ";") {
		entry := strings.TrimSpace(item)
		if entry == "" {
			continue
		}
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 || eq >= len(entry)-1 {
			continue
		}
		key := strings.TrimSpace(entry[:eq])
		val := strings.TrimSpace(entry[eq+1:])
		if key == "" || val == "" {
			continue
		}
		code, name := val, ""
		if bar := strings.IndexByte(val, '|'); bar >= 0 {
			code = strings.TrimSpace(val[:bar])
			name = strings.TrimSpace(val[bar+1:])
		}
		if code == "" {
			continue
		}
		out[key] = cameraMapping{Code: code, Name: name}
	}
	return out
}

func mapISAPIEventType(raw string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "fielddetection":
		return 131588, true
	case "linedetection":
		return 131585, true
	case "regionentrance":
		return 131586, true
	case "vmd":
		return 131331, true
	default:
		return 0, false
	}
}

func extractAlertXML(contentType string, body []byte) ([]byte, bool) {
	xmlBytes, _, ok := extractAlertXMLAndImage(contentType, body)
	return xmlBytes, ok
}

func extractAlertXMLAndImage(contentType string, body []byte) (xmlBytes []byte, jpegBytes []byte, ok bool) {
	if mediaType, params, err := mime.ParseMediaType(contentType); err == nil && strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		boundary := params["boundary"]
		if boundary != "" {
			mr := multipart.NewReader(bytes.NewReader(body), boundary)
			for {
				part, pErr := mr.NextPart()
				if pErr != nil {
					break
				}
				pt := strings.ToLower(strings.TrimSpace(part.Header.Get("Content-Type")))
				if pt == "" || strings.Contains(pt, "xml") || strings.Contains(pt, "text") {
					if xmlBytes == nil {
						data, _ := io.ReadAll(io.LimitReader(part, maxISAPIPartBytes))
						if xmlSlice, found := sliceEventNotificationAlert(data); found {
							xmlBytes = xmlSlice
						}
					} else {
						_, _ = io.Copy(io.Discard, part)
					}
					_ = part.Close()
				} else if jpegBytes == nil && (strings.Contains(pt, "image/jpeg") || strings.Contains(pt, "image/jpg")) {
					data, _ := io.ReadAll(io.LimitReader(part, maxInlineJPEGBytes+1))
					if len(data) >= minJPEGBytes && len(data) <= maxInlineJPEGBytes && data[0] == 0xFF && data[1] == 0xD8 {
						jpegBytes = data
					} else {
						_, _ = io.Copy(io.Discard, part)
					}
					_ = part.Close()
				} else {
					_, _ = io.Copy(io.Discard, part)
					_ = part.Close()
				}
				if xmlBytes != nil && jpegBytes != nil {
					break
				}
			}
			if xmlBytes != nil {
				return xmlBytes, jpegBytes, true
			}
		}
	}
	xmlSlice, found := sliceEventNotificationAlert(body)
	return xmlSlice, nil, found
}

func sliceEventNotificationAlert(data []byte) ([]byte, bool) {
	start := bytes.Index(data, []byte("<EventNotificationAlert"))
	if start < 0 {
		return nil, false
	}
	endTag := []byte("</EventNotificationAlert>")
	end := bytes.Index(data[start:], endTag)
	if end < 0 {
		return nil, false
	}
	return data[start : start+end+len(endTag)], true
}

func parseISAPIAlert(contentType string, body []byte) (*isapiEventAlert, bool) {
	alert, _, ok := parseISAPIAlertWithImage(contentType, body)
	return alert, ok
}

func parseISAPIAlertWithImage(contentType string, body []byte) (*isapiEventAlert, []byte, bool) {
	xmlBytes, jpegBytes, ok := extractAlertXMLAndImage(contentType, body)
	if !ok {
		return nil, nil, false
	}
	var alert isapiEventAlert
	if err := xml.Unmarshal(xmlBytes, &alert); err != nil {
		return nil, nil, false
	}
	alert.IPAddress = strings.TrimSpace(alert.IPAddress)
	alert.ChannelID = strings.TrimSpace(alert.ChannelID)
	alert.DynChannelID = strings.TrimSpace(alert.DynChannelID)
	alert.ChannelName = strings.TrimSpace(alert.ChannelName)
	alert.DateTime = strings.TrimSpace(alert.DateTime)
	alert.EventType = strings.TrimSpace(alert.EventType)
	alert.EventState = strings.TrimSpace(alert.EventState)
	alert.EventDescription = strings.TrimSpace(alert.EventDescription)
	return &alert, jpegBytes, true
}

func resolveRemoteIP(r *http.Request, alertIP string) string {
	if ip := strings.TrimSpace(alertIP); ip != "" {
		return ip
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		if first := strings.TrimSpace(parts[0]); first != "" {
			return first
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (rl *isapiRelay) lookupCamera(ip, dynCh, ch string) (cameraMapping, string, bool) {
	dyn := strings.TrimSpace(dynCh)
	if n, err := strconv.Atoi(dyn); err == nil && n > 0 {
		if m, ok := rl.cameraMap[ip+":"+dyn]; ok {
			return m, dyn, true
		}
	}
	c := strings.TrimSpace(ch)
	if c != "" {
		if m, ok := rl.cameraMap[ip+":"+c]; ok {
			return m, c, true
		}
	}
	if dyn != "" {
		return cameraMapping{}, dyn, false
	}
	return cameraMapping{}, c, false
}

func (rl *isapiRelay) allowSend(key string, now time.Time) bool {
	return rl.allowSendWithTTL(key, rl.debounce, now)
}

func (rl *isapiRelay) allowSendWithTTL(key string, ttl time.Duration, now time.Time) bool {
	if ttl <= 0 {
		ttl = rl.debounce
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if prev, ok := rl.lastSent[key]; ok && now.Sub(prev) < ttl {
		return false
	}
	rl.lastSent[key] = now
	if len(rl.lastSent) > 256 {
		maxTTL := rl.debounce
		if rl.vmdDebounce > maxTTL {
			maxTTL = rl.vmdDebounce
		}
		if ttl > maxTTL {
			maxTTL = ttl
		}
		cutoff := now.Add(-maxTTL * 2)
		for k, ts := range rl.lastSent {
			if ts.Before(cutoff) {
				delete(rl.lastSent, k)
			}
		}
	}
	return true
}

func randomEventID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("isapi-%d", time.Now().UnixNano())
	}
	return "isapi-" + hex.EncodeToString(b[:])
}

func writeISAPIJSON(w http.ResponseWriter, status int, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *snapServer) handleISAPIEvent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeISAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxISAPIBodyBytes+1))
	if err != nil || len(body) > maxISAPIBodyBytes {
		writeISAPIJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "error": "body too large"})
		return
	}
	if s.relay == nil || s.relay.forwardURL == "" {
		writeISAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true})
		return
	}
	alert, jpegBytes, ok := parseISAPIAlertWithImage(r.Header.Get("Content-Type"), body)
	if !ok {
		writeISAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true})
		return
	}
	if strings.EqualFold(alert.EventState, "inactive") {
		writeISAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true})
		return
	}
	iscType, ok := mapISAPIEventType(alert.EventType)
	if !ok {
		writeISAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true})
		return
	}
	remoteIP := resolveRemoteIP(r, alert.IPAddress)
	cam, chUsed, ok := s.relay.lookupCamera(remoteIP, alert.DynChannelID, alert.ChannelID)
	if !ok {
		writeISAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true})
		return
	}
	ttl := s.relay.debounce
	if iscType == 131331 && s.relay.vmdDebounce > 0 {
		ttl = s.relay.vmdDebounce
	}
	debounceKey := cam.Code + ":" + strconv.Itoa(iscType)
	if !s.relay.allowSendWithTTL(debounceKey, ttl, time.Now()) {
		writeISAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "debounced": true})
		return
	}

	nowStr := time.Now().Format(time.RFC3339)
	happenTime := alert.DateTime
	if happenTime == "" {
		happenTime = nowStr
	}
	srcName := cam.Name
	if srcName == "" {
		srcName = alert.ChannelName
	}
	eventData := map[string]any{
		"source":       "hik-isapi",
		"remoteIp":     remoteIP,
		"channel":      chUsed,
		"rawEventType": alert.EventType,
	}
	if len(jpegBytes) > 0 {
		eventData["snapshotBase64"] = base64.StdEncoding.EncodeToString(jpegBytes)
		eventData["snapshotContentType"] = "image/jpeg"
	}
	payload := map[string]any{
		"method": "OnEventNotify",
		"params": map[string]any{
			"sendTime": nowStr,
			"events": []map[string]any{
				{
					"eventId":    randomEventID(),
					"srcIndex":   cam.Code,
					"srcName":    srcName,
					"eventType":  iscType,
					"happenTime": happenTime,
					"data":       eventData,
				},
			},
		},
	}
	payloadBytes, _ := json.Marshal(payload)

	// Return 200 OK immediately so cameras do not stall or retry.
	go s.relay.forwardAsync(remoteIP, chUsed, alert.EventType, iscType, cam.Code, payloadBytes)
	writeISAPIJSON(w, http.StatusOK, map[string]any{"ok": true, "accepted": true})
}

func (rl *isapiRelay) forwardAsync(remoteIP, ch, rawType string, iscType int, camCode string, body []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rl.forwardURL, bytes.NewReader(body))
	if err != nil {
		log.Printf("[WARN] isapi-event build forward request failed: ip=%s ch=%s err=%v", remoteIP, ch, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if rl.forwardToken != "" {
		req.Header.Set("X-YW-ISC-Token", rl.forwardToken)
	}
	resp, err := rl.client.Do(req)
	if err != nil {
		log.Printf("[WARN] isapi-event forward failed: ip=%s ch=%s rawType=%s iscType=%d cam=%s err=%v",
			remoteIP, ch, rawType, iscType, camCode, err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	log.Printf("[INFO] isapi-event forwarded: ip=%s ch=%s rawType=%s iscType=%d cam=%s status=%d",
		remoteIP, ch, rawType, iscType, camCode, resp.StatusCode)
}
