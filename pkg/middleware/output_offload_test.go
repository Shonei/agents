package middleware

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/runtime"
	"github.com/Shonei/agents/pkg/tool"
)

func TestOutputOffloadSmallStaysInline(t *testing.T) {
	dir := t.TempDir()
	mw := NewOutputOffload(OutputOffloadConfig{
		OutputDir:      func(string) string { return dir },
		MaxInlineBytes: 1024,
		MaxInlineLines: 50,
	})

	oc := &tool.CallOutcome{
		Call:   core.ToolUseBlock{ID: "c1", Name: "bash"},
		Result: core.ToolResult{Content: "hello world"},
	}
	err := mw.AfterTool(context.Background(), &runtime.ToolCallContext{
		SessionID: "sess1",
		Step:      1,
		Call:      oc.Call,
		Outcome:   oc,
	})
	require.NoError(t, err)
	require.Equal(t, "hello world", oc.Result.Content)
	require.Nil(t, oc.Result.Metadata)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestOutputOffloadLargeTextAndJSON(t *testing.T) {
	dir := t.TempDir()
	mw := NewOutputOffload(OutputOffloadConfig{
		OutputDir:        func(string) string { return dir },
		MaxInlineBytes:   512,
		MaxInlineLines:   10,
		PreviewHeadLines: 3,
		PreviewTailLines: 2,
	})

	var sb strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&sb, "log line %02d\n", i)
	}
	fullLog := sb.String()

	oc := &tool.CallOutcome{
		Call:   core.ToolUseBlock{ID: "c1", Name: "bash"},
		Result: core.ToolResult{Content: fullLog},
	}
	err := mw.AfterTool(context.Background(), &runtime.ToolCallContext{
		SessionID: "sess1",
		Step:      2,
		Call:      oc.Call,
		Outcome:   oc,
	})
	require.NoError(t, err)
	require.Contains(t, oc.Result.Content, "Tool output offloaded to file:")
	require.Contains(t, oc.Result.Content, "log line 01")
	require.Contains(t, oc.Result.Content, "log line 30")
	require.Contains(t, oc.Result.Content, "lines omitted")

	offloadedPath, ok := oc.Result.Metadata["offloaded_path"].(string)
	require.True(t, ok)
	require.True(t, strings.HasSuffix(offloadedPath, ".txt"))

	saved, err := os.ReadFile(offloadedPath)
	require.NoError(t, err)
	require.Equal(t, fullLog, string(saved))

	// JSON output should be saved with .json extension.
	largeJSON := `{"data":"` + strings.Repeat("a", 800) + `"}`
	ocJSON := &tool.CallOutcome{
		Call:   core.ToolUseBlock{ID: "c2", Name: "github_get"},
		Result: core.ToolResult{Content: largeJSON},
	}
	err = mw.AfterTool(context.Background(), &runtime.ToolCallContext{
		SessionID: "sess1",
		Step:      3,
		Call:      ocJSON.Call,
		Outcome:   ocJSON,
	})
	require.NoError(t, err)
	jsonPath, ok := ocJSON.Result.Metadata["offloaded_path"].(string)
	require.True(t, ok)
	require.True(t, strings.HasSuffix(jsonPath, ".json"))

	savedJSON, err := os.ReadFile(jsonPath)
	require.NoError(t, err)
	require.Equal(t, largeJSON, string(savedJSON))
}

func TestOutputOffloadSkipsMediaAttachments(t *testing.T) {
	dir := t.TempDir()
	mw := NewOutputOffload(OutputOffloadConfig{
		OutputDir:      func(string) string { return dir },
		MaxInlineBytes: 10, // tiny threshold to ensure media bypasses it
		MaxInlineLines: 1,
	})

	oc := &tool.CallOutcome{
		Call: core.ToolUseBlock{ID: "c1", Name: "view_file"},
		Result: core.ToolResult{
			Content: "Loaded media file screenshot.png (image/png, 42.0 KB)",
			Attachments: []core.MediaAttachment{
				{
					MimeType:  "image/png",
					Data:      base64.StdEncoding.EncodeToString([]byte("fakepng")),
					FilePath:  "/tmp/screenshot.png",
					SizeBytes: 7,
				},
			},
		},
	}
	err := mw.AfterTool(context.Background(), &runtime.ToolCallContext{
		SessionID: "sess1",
		Step:      1,
		Call:      oc.Call,
		Outcome:   oc,
	})
	require.NoError(t, err)
	require.Equal(t, "Loaded media file screenshot.png (image/png, 42.0 KB)", oc.Result.Content)
	require.Len(t, oc.Result.Attachments, 1)
	require.Nil(t, oc.Result.Metadata)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}
