package surveillance

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	domain "yw-attendance-engine/internal/domain/surveillance"
)

func TestVLMClient_ProviderThinkingFlagsAndStreamingInspect(t *testing.T) {
	cases := []struct {
		name      string
		provider  string
		model     string
		wantKey   string
		wantValue any
	}{
		{"gemini-2.5", "gemini", "gemini-2.5-flash-lite", "reasoning_effort", "none"},
		{"gemini-3", "gemini", "gemini-3.5-flash-lite", "reasoning_effort", "minimal"},
		{"gemini-flash-latest", "gemini", "gemini-flash-latest", "reasoning_effort", "low"},
		{"doubao", "doubao", "doubao-seed-1-6-flash", "thinking", map[string]any{"type": "disabled"}},
		{"qwen", "qwen", "qwen-vl-plus", "enable_thinking", false},
	}

	fakeJPEG := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody map[string]any
			var gotAuth string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "/v1/chat/completions", r.URL.Path)
				gotAuth = r.Header.Get("Authorization")
				raw, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(raw, &gotBody))
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("{\"model\":\"" + tc.model + "\",\"choices\":[{\"message\":{\"content\":\"```json\\n{\\\"violation\\\":true,\\\"confidence\\\":0.91,\\\"reason\\\":\\\"卸货通道堆放纸箱堵塞\\\"}\\n```\"}}],\"usage\":{\"prompt_tokens\":1020,\"completion_tokens\":28}}"))
			}))
			defer srv.Close()

			cli, err := NewVLMClient(domain.VLMConfig{
				ProviderCode:    tc.provider,
				APIBaseURL:      srv.URL + "/v1",
				ModelName:       tc.model,
				MediaResolution: "medium",
				DisableThinking: true,
				TimeoutSec:      10,
				MaxSnapshotKB:   1536,
			}, "test-api-key-123")
			require.NoError(t, err)

			verdict, err := cli.InspectImage(context.Background(), fakeJPEG, "image/jpeg", "检查占道")
			require.NoError(t, err)
			require.Equal(t, "Bearer test-api-key-123", gotAuth)
			require.Equal(t, tc.wantValue, gotBody[tc.wantKey])
			require.True(t, verdict.Violation)
			require.InDelta(t, 0.91, verdict.Confidence, 0.001)
			require.Equal(t, "卸货通道堆放纸箱堵塞", verdict.Reason)
			require.Equal(t, tc.model, verdict.ModelName)
			require.Equal(t, 1020, verdict.PromptTokens)
			require.Equal(t, 28, verdict.CompletionTokens)

			// Verify base64 data URI was streamed cleanly
			msgs := gotBody["messages"].([]any)
			userMsg := msgs[1].(map[string]any)
			parts := userMsg["content"].([]any)
			imgPart := parts[1].(map[string]any)["image_url"].(map[string]any)
			require.True(t, strings.HasPrefix(imgPart["url"].(string), "data:image/jpeg;base64,/9j/"))

			// Lightweight TestConnection
			ping, err := cli.TestConnection(context.Background())
			require.NoError(t, err)
			require.Equal(t, tc.model, ping.ModelName)
		})
	}
}

func TestVLMClient_RejectsOversizedImage(t *testing.T) {
	cli, err := NewVLMClient(domain.VLMConfig{
		ProviderCode:  "gemini",
		APIBaseURL:    "https://example.com/v1",
		ModelName:     "gemini-2.5-flash-lite",
		MaxSnapshotKB: 1,
	}, "k")
	require.NoError(t, err)
	oversized := make([]byte, 2048)
	_, err = cli.InspectImage(context.Background(), oversized, "image/jpeg", "check")
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds VLM limit")
}
