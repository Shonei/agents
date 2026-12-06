package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
)

func TestGeminiGenerateAndStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "test-key", r.Header.Get("x-goog-api-key"))

		if r.URL.Query().Get("alt") == "sse" {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				`{"candidates":[{"content":{"parts":[{"text":"think ","thought":true}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"text":"Hello "}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"text":"world"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`,
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
				if flusher != nil {
					flusher.Flush()
				}
			}

			return
		}

		w.Header().Set("Content-Type", "application/json")
		resp := generateContentResponse{
			Candidates: []candidate{{
				Content: content{
					Role: "model",
					Parts: []part{
						{Text: "hi"},
						{
							FunctionCall:     &functionCall{Name: "get_time", Args: map[string]any{"tz": "UTC"}},
							ThoughtSignature: "sig123",
						},
					},
				},
				FinishReason: "STOP",
			}},
			UsageMetadata: &usageMetadata{PromptTokenCount: 12, CandidatesTokenCount: 6},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	client := New(WithBaseURL(srv.URL), WithAPIKey("test-key"), WithModel("gemini-test"))

	// Test Generate
	resp, err := client.Generate(context.Background(), core.ModelRequest{
		System:   "be helpful",
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, "hello")},
	})
	require.NoError(t, err)
	require.Equal(t, "hi", resp.Message.Text())
	uses := resp.Message.ToolUses()
	require.Len(t, uses, 1)
	require.Equal(t, "get_time", uses[0].Name)
	require.Equal(t, "sig123", uses[0].ThoughtSignature)
	require.Equal(t, 12, resp.Usage.InputTokens)

	// Test Stream
	ch, err := client.Stream(context.Background(), core.ModelRequest{
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, "hello")},
	})
	require.NoError(t, err)

	var textDeltas, thinkDeltas string
	final, err := provider.CollectStream(context.Background(), ch, func(ev core.StreamEvent) {
		switch ev.Type {
		case core.StreamEventTextDelta:
			textDeltas += ev.Delta
		case core.StreamEventThinkingDelta:
			thinkDeltas += ev.Delta
		}
	})
	require.NoError(t, err)
	require.Equal(t, "Hello world", textDeltas)
	require.Equal(t, "think ", thinkDeltas)
	require.Equal(t, "Hello world", final.Message.Text())
	require.Equal(t, "think ", final.Message.Thinking())
}
