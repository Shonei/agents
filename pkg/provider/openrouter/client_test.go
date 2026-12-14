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

func TestOpenRouterMultimodalToolResults(t *testing.T) {
	blocks := []core.ContentBlock{
		core.NewToolResultBlockWithAttachments(
			"tc1",
			"view_file",
			"Loaded pic.png",
			false,
			[]core.MediaAttachment{
				{MimeType: "image/png", Data: "cG5n", FilePath: "/tmp/pic.png"},
			},
		),
		core.NewToolResultBlockWithAttachments(
			"tc2",
			"view_file",
			"Loaded doc.pdf",
			false,
			[]core.MediaAttachment{
				{MimeType: "application/pdf", Data: "cGRm", FilePath: "/tmp/doc.pdf"},
			},
		),
	}

	msgs := convertMessageBlocks("user", blocks)
	// Both role:tool messages must precede the synthesized role:user media message.
	require.Len(t, msgs, 3)
	require.Equal(t, "tool", msgs[0].Role)
	require.Equal(t, "tc1", msgs[0].ToolCallID)
	require.Equal(t, "tool", msgs[1].Role)
	require.Equal(t, "tc2", msgs[1].ToolCallID)

	require.Equal(t, "user", msgs[2].Role)
	parts, ok := msgs[2].Content.([]contentPart)
	require.True(t, ok)
	require.Len(t, parts, 3)
	require.Equal(t, "text", parts[0].Type)
	require.Equal(t, "image_url", parts[1].Type)
	require.Equal(t, "data:image/png;base64,cG5n", parts[1].ImageURL.URL)
	require.Equal(t, "file", parts[2].Type)
	require.Equal(t, "doc.pdf", parts[2].File.Filename)
	require.Equal(t, "data:application/pdf;base64,cGRm", parts[2].File.FileData)
}
