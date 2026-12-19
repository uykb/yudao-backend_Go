package surveillance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	domain "yw-attendance-engine/internal/domain/surveillance"
)

const (
	vlmMaxResponseBytes = 64 << 10 // 64 KiB
	vlmDefaultMaxKB     = 1536     // 1.5 MiB
	vlmHardMaxKB        = 4096     // 4 MiB
)

const vlmSystemPrompt = `你是工厂安全生产与5S巡检AI复核员。请严格只输出一个合法JSON对象，不要输出任何额外文字、解释或Markdown代码块。
JSON格式：{"violation": boolean, "confidence": number, "reason": string}
规则：
- violation: 画面明确符合违规/异常条件时为 true，否则为 false。
- confidence: 0 到 1 之间的小数，代表判断置信度。
- reason: 用简洁中文（不超过60字）说明判断依据；若无异常，简述正常状态。
- 当画面模糊、过暗、遮挡或无法确凿判断时，请将 violation 设为 false。`

// VLMClient calls OpenAI-compatible multimodal chat/completions APIs (Gemini, Qwen-VL, Doubao Vision)
// using pure Go stdlib with streaming base64 encoding (zero image pixel decoding, GOMEMLIMIT-safe).
type VLMClient struct {
	providerCode    string
	apiBaseURL      string
	modelName       string
	apiKey          string
	mediaResolution string
	disableThinking bool
	maxSnapshotKB   int
	httpClient      *http.Client
}

// NewVLMClient constructs a validated VLMClient for a given VLMConfig and decrypted API key.
func NewVLMClient(cfg domain.VLMConfig, plainAPIKey string) (*VLMClient, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if base == "" {
		return nil, errors.New("VLM apiBaseUrl is required")
	}
	u, err := url.Parse(base)
	if err != nil || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") || strings.TrimSpace(u.Host) == "" {
		return nil, errors.New("VLM apiBaseUrl must be a valid http/https URL")
	}
	model := strings.TrimSpace(cfg.ModelName)
	if model == "" {
		return nil, errors.New("VLM modelName is required")
	}
	apiKey := strings.TrimSpace(plainAPIKey)
	if apiKey == "" {
		return nil, errors.New("VLM apiKey is required")
	}

	provider := strings.ToLower(strings.TrimSpace(cfg.ProviderCode))
	if provider == "" {
		provider = "openai_compat"
	}
	res := strings.ToLower(strings.TrimSpace(cfg.MediaResolution))
	if res != "low" && res != "medium" && res != "high" {
		res = "medium"
	}
	timeoutSec := cfg.TimeoutSec
	if timeoutSec <= 0 || timeoutSec > 60 {
		timeoutSec = 20
	}
	maxKB := cfg.MaxSnapshotKB
	if maxKB <= 0 {
		maxKB = vlmDefaultMaxKB
	}
	if maxKB > vlmHardMaxKB {
		maxKB = vlmHardMaxKB
	}

	return &VLMClient{
		providerCode:    provider,
		apiBaseURL:      base,
		modelName:       model,
		apiKey:          apiKey,
		mediaResolution: res,
		disableThinking: cfg.DisableThinking,
		maxSnapshotKB:   maxKB,
		httpClient: &http.Client{
			Timeout: time.Duration(timeoutSec) * time.Second,
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				MaxIdleConns:        10,
				IdleConnTimeout:     60 * time.Second,
				TLSHandshakeTimeout: 10 * time.Second,
			},
		},
	}, nil
}

func (c *VLMClient) endpointURL() string {
	if strings.HasSuffix(strings.ToLower(c.apiBaseURL), "/chat/completions") {
		return c.apiBaseURL
	}
	return c.apiBaseURL + "/chat/completions"
}

func (c *VLMClient) imageDetail() string {
	switch c.mediaResolution {
	case "low":
		return "low"
	case "high":
		return "high"
	default:
		return "auto"
	}
}

func (c *VLMClient) applyProviderThinkingFlags(payload map[string]any) {
	if !c.disableThinking {
		return
	}
	switch c.providerCode {
	case "gemini":
		// OpenAI-compatible Gemini endpoint maps reasoning_effort to thinking_budget / thinking_level.
		m := strings.ToLower(c.modelName)
		if strings.Contains(m, "2.5") {
			payload["reasoning_effort"] = "none"
		} else if strings.Contains(m, "flash-lite") || strings.Contains(m, "3-flash") || strings.Contains(m, "3.1-flash") {
			payload["reasoning_effort"] = "minimal"
		} else {
			payload["reasoning_effort"] = "low"
		}
	case "doubao":
		payload["thinking"] = map[string]any{"type": "disabled"}
	case "qwen":
		payload["enable_thinking"] = false
	}
}

type openAIChatResp struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Code    any    `json:"code"`
	} `json:"error,omitempty"`
}

func extractAssistantText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var sb strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				sb.WriteString(p.Text)
			}
		}
		return strings.TrimSpace(sb.String())
	}
	return trimmed
}

// ParseVLMVerdictText extracts a structured VLMVerdict from a raw model response,
// stripping optional markdown ```json fences and clamping confidence to [0, 1].
func ParseVLMVerdictText(raw string) (*domain.VLMVerdict, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return nil, errors.New("empty VLM response content")
	}
	if strings.HasPrefix(cleaned, "```") {
		if idx := strings.Index(cleaned, "\n"); idx > 0 {
			cleaned = cleaned[idx+1:]
		}
		cleaned = strings.TrimSuffix(strings.TrimSpace(cleaned), "```")
		cleaned = strings.TrimSpace(cleaned)
	}
	if start := strings.Index(cleaned, "{"); start >= 0 {
		if end := strings.LastIndex(cleaned, "}"); end > start {
			cleaned = cleaned[start : end+1]
		}
	}

	var parsed struct {
		Violation  bool    `json:"violation"`
		Confidence float64 `json:"confidence"`
		Reason     string  `json:"reason"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return nil, fmt.Errorf("parse VLM JSON verdict failed: %w", err)
	}
	conf := parsed.Confidence
	if conf < 0 {
		conf = 0
	} else if conf > 1 {
		if conf <= 100 {
			conf = conf / 100
		} else {
			conf = 1
		}
	}
	return &domain.VLMVerdict{
		Violation:  parsed.Violation,
		Confidence: conf,
		Reason:     strings.TrimSpace(parsed.Reason),
		RawText:    raw,
	}, nil
}

// InspectImage sends raw image bytes via streaming base64 JSON to the OpenAI-compatible VLM endpoint.
func (c *VLMClient) InspectImage(ctx context.Context, imageBytes []byte, contentType, userPrompt string) (*domain.VLMVerdict, error) {
	if len(imageBytes) == 0 {
		return nil, errors.New("snapshot image bytes are empty")
	}
	maxBytes := c.maxSnapshotKB * 1024
	if len(imageBytes) > maxBytes {
		return nil, fmt.Errorf("snapshot size %d bytes exceeds VLM limit %d KiB", len(imageBytes), c.maxSnapshotKB)
	}
	ct := strings.TrimSpace(contentType)
	if !strings.HasPrefix(strings.ToLower(ct), "image/") {
		ct = "image/jpeg"
	}
	prompt := strings.TrimSpace(userPrompt)
	if prompt == "" {
		prompt = "请检查监控画面是否存在明显安全隐患或违规行为。"
	}

	// Build JSON envelope using a unique sentinel so base64 image bytes stream directly through io.Pipe
	// without allocating 2.7x duplicate copies in Go heap.
	const dataSentinel = "__YW_STREAM_BASE64_IMAGE__"
	payload := map[string]any{
		"model":       c.modelName,
		"temperature": 0.1,
		"max_tokens":  220,
		"response_format": map[string]any{
			"type": "json_object",
		},
		"messages": []map[string]any{
			{
				"role":    "system",
				"content": vlmSystemPrompt,
			},
			{
				"role": "user",
				"content": []map[string]any{
					{
						"type": "text",
						"text": prompt,
					},
					{
						"type": "image_url",
						"image_url": map[string]any{
							"url":    "data:" + ct + ";base64," + dataSentinel,
							"detail": c.imageDetail(),
						},
					},
				},
			},
		},
	}
	c.applyProviderThinkingFlags(payload)

	tmplBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal VLM request: %w", err)
	}
	splitIdx := bytes.Index(tmplBytes, []byte(dataSentinel))
	if splitIdx < 0 {
		return nil, errors.New("failed to locate base64 stream slot")
	}
	prefix := tmplBytes[:splitIdx]
	suffix := tmplBytes[splitIdx+len(dataSentinel):]

	pr, pw := io.Pipe()
	go func() {
		if _, wErr := pw.Write(prefix); wErr != nil {
			_ = pw.CloseWithError(wErr)
			return
		}
		enc := base64.NewEncoder(base64.StdEncoding, pw)
		if _, wErr := enc.Write(imageBytes); wErr != nil {
			_ = enc.Close()
			_ = pw.CloseWithError(wErr)
			return
		}
		if cErr := enc.Close(); cErr != nil {
			_ = pw.CloseWithError(cErr)
			return
		}
		if _, wErr := pw.Write(suffix); wErr != nil {
			_ = pw.CloseWithError(wErr)
			return
		}
		_ = pw.Close()
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpointURL(), pr)
	if err != nil {
		_ = pr.Close()
		return nil, fmt.Errorf("create VLM request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	start := time.Now()
	resp, err := c.httpClient.Do(req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return nil, fmt.Errorf("VLM request failed: %w", err)
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, vlmMaxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read VLM response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("VLM HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawBody)))
	}

	var chatResp openAIChatResp
	if err := json.Unmarshal(rawBody, &chatResp); err != nil {
		return nil, fmt.Errorf("decode VLM response: %w", err)
	}
	if chatResp.Error != nil && strings.TrimSpace(chatResp.Error.Message) != "" {
		return nil, fmt.Errorf("VLM API error: %s", chatResp.Error.Message)
	}
	if len(chatResp.Choices) == 0 {
		return nil, errors.New("VLM returned no choices")
	}
	text := extractAssistantText(chatResp.Choices[0].Message.Content)
	verdict, err := ParseVLMVerdictText(text)
	if err != nil {
		return nil, err
	}
	verdict.LatencyMs = latency
	verdict.PromptTokens = chatResp.Usage.PromptTokens
	verdict.CompletionTokens = chatResp.Usage.CompletionTokens
	if strings.TrimSpace(chatResp.Model) != "" {
		verdict.ModelName = strings.TrimSpace(chatResp.Model)
	} else {
		verdict.ModelName = c.modelName
	}
	return verdict, nil
}

// TestConnection performs a lightweight text-only ping against the configured VLM endpoint.
func (c *VLMClient) TestConnection(ctx context.Context) (*domain.VLMVerdict, error) {
	payload := map[string]any{
		"model":       c.modelName,
		"temperature": 0,
		"max_tokens":  48,
		"response_format": map[string]any{
			"type": "json_object",
		},
		"messages": []map[string]any{
			{
				"role":    "user",
				"content": `请只回复JSON：{"violation":false,"confidence":1,"reason":"ok"}`,
			},
		},
	}
	c.applyProviderThinkingFlags(payload)
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpointURL(), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	start := time.Now()
	resp, err := c.httpClient.Do(req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return nil, fmt.Errorf("VLM connectivity test failed: %w", err)
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, vlmMaxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read VLM test response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("VLM HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawBody)))
	}
	var chatResp openAIChatResp
	if err := json.Unmarshal(rawBody, &chatResp); err != nil {
		return nil, fmt.Errorf("decode VLM test response: %w", err)
	}
	if chatResp.Error != nil && strings.TrimSpace(chatResp.Error.Message) != "" {
		return nil, fmt.Errorf("VLM API error: %s", chatResp.Error.Message)
	}
	if len(chatResp.Choices) == 0 {
		return nil, errors.New("VLM returned no choices")
	}
	model := strings.TrimSpace(chatResp.Model)
	if model == "" {
		model = c.modelName
	}
	return &domain.VLMVerdict{
		Violation:        false,
		Confidence:       1,
		Reason:           "连通成功",
		ModelName:        model,
		LatencyMs:        latency,
		PromptTokens:     chatResp.Usage.PromptTokens,
		CompletionTokens: chatResp.Usage.CompletionTokens,
		RawText:          extractAssistantText(chatResp.Choices[0].Message.Content),
	}, nil
}
