package gemini

import (
	"context"
	"encoding/base64"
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
	sigB64 := base64.StdEncoding.EncodeToString([]byte("sig123"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "test-key", r.Header.Get("x-goog-api-key"))

		if r.URL.Query().Get("alt") == "sse" {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"think ","thought":true}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello "}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"world"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`,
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
		resp := map[string]any{
			"candidates": []map[string]any{{
				"content": map[string]any{
					"role": "model",
					"parts": []map[string]any{
						{"text": "hi"},
						{
							"functionCall": map[string]any{
								"name": "get_time",
								"args": map[string]any{"tz": "UTC"},
							},
							"thoughtSignature": sigB64,
						},
					},
				},
				"finishReason": "STOP",
			}},
			"usageMetadata": map[string]any{
				"promptTokenCount":     12,
				"candidatesTokenCount": 6,
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	client := New(
		WithBackend(BackendGemini),
		WithBaseURL(srv.URL),
		WithAPIKey("test-key"),
		WithModel("gemini-test"),
	)
	require.Equal(t, BackendGemini, client.Name())
	require.Equal(t, BackendGemini, client.Backend())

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
	require.Equal(t, sigB64, uses[0].ThoughtSignature)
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

func TestVertexAIGenerateAndStream(t *testing.T) {
	var seenPaths []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		require.Empty(t, r.Header.Get("x-goog-api-key"))

		if r.URL.Query().Get("alt") == "sse" {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"vertex "}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"stream"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":4}}`,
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
		resp := map[string]any{
			"candidates": []map[string]any{{
				"content": map[string]any{
					"role":  "model",
					"parts": []map[string]any{{"text": "hello from vertex"}},
				},
				"finishReason": "STOP",
			}},
			"usageMetadata": map[string]any{
				"promptTokenCount":     5,
				"candidatesTokenCount": 3,
			},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	client := New(
		WithVertexAI("my-gcp-project", ""),
		WithBaseURL(srv.URL),
		WithHTTPClient(srv.Client()),
		WithModel("gemini-2.5-flash"),
	)
	require.Equal(t, BackendVertex, client.Name())
	require.Equal(t, BackendVertex, client.Backend())

	resp, err := client.Generate(context.Background(), core.ModelRequest{
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, "hi")},
	})
	require.NoError(t, err)
	require.Equal(t, "hello from vertex", resp.Message.Text())

	ch, err := client.Stream(context.Background(), core.ModelRequest{
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, "hi")},
	})
	require.NoError(t, err)

	final, err := provider.CollectStream(context.Background(), ch, nil)
	require.NoError(t, err)
	require.Equal(t, "vertex stream", final.Message.Text())

	require.Len(t, seenPaths, 2)
	require.Equal(t, "/v1beta1/projects/my-gcp-project/locations/global/publishers/google/models/gemini-2.5-flash:generateContent", seenPaths[0])
	require.Equal(t, "/v1beta1/projects/my-gcp-project/locations/global/publishers/google/models/gemini-2.5-flash:streamGenerateContent", seenPaths[1])
}

func TestValidationErrors(t *testing.T) {
	t.Setenv(EnvAPIKey, "")
	t.Setenv(EnvProject, "")
	t.Setenv(EnvUseVertexAI, "")

	gemCli := New(WithBackend(BackendGemini), WithAPIKey(""))
	_, err := gemCli.Generate(context.Background(), core.ModelRequest{
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, "hi")},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), EnvAPIKey)

	vtxCli := New(WithBackend(BackendVertex), WithProject(""))
	_, err = vtxCli.Generate(context.Background(), core.ModelRequest{
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, "hi")},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), EnvProject)
}

func TestGeminiMultimodalToolResultAndFileBlock(t *testing.T) {
	cli := New(WithAPIKey("test-key"), WithModel("gemini-test"))
	pngData := base64.StdEncoding.EncodeToString([]byte("png-bytes"))
	pdfData := base64.StdEncoding.EncodeToString([]byte("pdf-bytes"))

	contents, _ := cli.convertRequest(core.ModelRequest{
		Messages: []core.Message{
			{
				Role: core.RoleUser,
				Blocks: []core.ContentBlock{
					{
						Type: core.ContentTypeFile,
						Blob: &core.Blob{MimeType: "application/pdf", Data: pdfData},
					},
				},
			},
			{
				Role: core.RoleUser,
				Blocks: []core.ContentBlock{
					core.NewToolResultBlockWithAttachments(
						"call_1",
						"view_file",
						"Loaded media file pic.png",
						false,
						[]core.MediaAttachment{
							{MimeType: "image/png", Data: pngData, FilePath: "/tmp/pic.png"},
						},
					),
				},
			},
		},
	})

	require.Len(t, contents, 2)
	require.Len(t, contents[0].Parts, 1)
	require.NotNil(t, contents[0].Parts[0].InlineData)
	require.Equal(t, "application/pdf", contents[0].Parts[0].InlineData.MIMEType)
	require.Equal(t, []byte("pdf-bytes"), contents[0].Parts[0].InlineData.Data)

	require.Len(t, contents[1].Parts, 1)
	fnResp := contents[1].Parts[0].FunctionResponse
	require.NotNil(t, fnResp)
	require.Equal(t, "view_file", fnResp.Name)
	require.Len(t, fnResp.Parts, 1)
	require.NotNil(t, fnResp.Parts[0].InlineData)
	require.Equal(t, "image/png", fnResp.Parts[0].InlineData.MIMEType)
	require.Equal(t, []byte("png-bytes"), fnResp.Parts[0].InlineData.Data)
}
