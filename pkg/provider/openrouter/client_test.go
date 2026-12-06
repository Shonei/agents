package openrouter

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

func TestOpenRouterGenerateAndStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))

		var req chatCompletionRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))

		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			chunks := []string{
				`{"id":"id1","model":"m1","choices":[{"delta":{"reasoning":"hmm"}}]}`,
				`{"id":"id1","model":"m1","choices":[{"delta":{"content":"Hi "}}]}`,
				`{"id":"id1","model":"m1","choices":[{"delta":{"content":"there","tool_calls":[{"index":0,"id":"tc1","type":"function","function":{"name":"echo","arguments":"{\"msg\":"}}]}}]}`,
				`{"id":"id1","model":"m1","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ok\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":8}}`,
			}
			for _, c := range chunks {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")

			return
		}

		w.Header().Set("Content-Type", "application/json")
		resp := chatCompletionResponse{
			ID:    "id-sync",
			Model: "m1",
			Choices: []wireChoice{{
				Message: respMessage{
					Role:    "assistant",
					Content: "sync reply",
				},
				FinishReason: "stop",
			}},
			Usage: &wireUsage{PromptTokens: 5, CompletionTokens: 3},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	client := New(WithBaseURL(srv.URL), WithAPIKey("test-key"), WithModel("m1"))

	resp, err := client.Generate(context.Background(), core.ModelRequest{
		System:   "sys",
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, "hi")},
	})
	require.NoError(t, err)
	require.Equal(t, "sync reply", resp.Message.Text())

	ch, err := client.Stream(context.Background(), core.ModelRequest{
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, "hi")},
	})
	require.NoError(t, err)

	var textDeltas string
	final, err := provider.CollectStream(context.Background(), ch, func(ev core.StreamEvent) {
		if ev.Type == core.StreamEventTextDelta {
			textDeltas += ev.Delta
		}
	})
	require.NoError(t, err)
	require.Equal(t, "Hi there", textDeltas)
	require.Equal(t, "hmm", final.Message.Thinking())
	uses := final.Message.ToolUses()
	require.Len(t, uses, 1)
	require.Equal(t, "tc1", uses[0].ID)
	require.Equal(t, "echo", uses[0].Name)
	require.JSONEq(t, `{"msg":"ok"}`, string(uses[0].Input))
}
