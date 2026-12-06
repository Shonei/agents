package middleware

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/runtime"
)

type summaryStub struct{}

func (summaryStub) Name() string  { return "stub" }
func (summaryStub) Model() string { return "stub" }
func (summaryStub) Generate(_ context.Context, _ core.ModelRequest) (*core.ModelResponse, error) {
	return &core.ModelResponse{
		Message: core.NewTextMessage(core.RoleAssistant, "compact summary"),
		Usage:   core.Usage{InputTokens: 10, OutputTokens: 5},
	}, nil
}

func (s summaryStub) Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error) {
	return provider.StreamFromGenerate(ctx, func(c context.Context) (*core.ModelResponse, error) {
		return s.Generate(c, req)
	}), nil
}

func TestCompactionAndJSONLSink(t *testing.T) {
	var buf bytes.Buffer
	sink := NewJSONLSink(&buf)

	comp := NewCompaction(CompactionConfig{
		Summarizer:         summaryStub{},
		MaxContextTokens:   100,
		KeepRecentMessages: 2,
		Sink:               sink,
	})

	history := []core.Message{
		core.NewTextMessage(core.RoleUser, "m1"),
		core.NewTextMessage(core.RoleAssistant, "m2"),
		core.NewTextMessage(core.RoleUser, "m3"),
		core.NewTextMessage(core.RoleAssistant, "m4"),
		core.NewTextMessage(core.RoleUser, "m5"),
	}

	var replaced []core.Message
	mctx := &runtime.ModelCallContext{
		SessionID: "s1",
		Step:      2,
		Request:   &core.ModelRequest{Messages: history},
		LastUsage: core.Usage{InputTokens: 150},
		SetHistory: func(msgs []core.Message) {
			replaced = msgs
		},
	}

	require.NoError(t, comp.BeforeModel(context.Background(), mctx))
	require.Len(t, replaced, 3)
	require.Contains(t, replaced[0].Text(), "compact summary")
	require.Equal(t, "m4", replaced[1].Text())
	require.Equal(t, "m5", replaced[2].Text())
	require.True(t, strings.Contains(buf.String(), `"type":"compacted"`))
}

func TestTokenBudget(t *testing.T) {
	tb := NewTokenBudget(50)

	mctx := &runtime.ModelCallContext{
		Response: &core.ModelResponse{Usage: core.Usage{InputTokens: 30, OutputTokens: 25}},
	}
	require.NoError(t, tb.BeforeModel(context.Background(), mctx))
	require.NoError(t, tb.AfterModel(context.Background(), mctx))
	require.Equal(t, 55, tb.Spent())
	require.Error(t, tb.BeforeModel(context.Background(), mctx))
}

type capturingSummaryStub struct {
	capturedPrompt string
}

func (c *capturingSummaryStub) Name() string  { return "stub" }
func (c *capturingSummaryStub) Model() string { return "stub" }
func (c *capturingSummaryStub) Generate(_ context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if len(req.Messages) > 0 {
		c.capturedPrompt = req.Messages[0].Text()
	}

	return &core.ModelResponse{
		Message: core.NewTextMessage(core.RoleAssistant, "summary with tools"),
	}, nil
}

func (c *capturingSummaryStub) Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error) {
	return provider.StreamFromGenerate(ctx, func(ctx context.Context) (*core.ModelResponse, error) {
		return c.Generate(ctx, req)
	}), nil
}

func TestCompactionIncludesToolsAndMergesLeadingUser(t *testing.T) {
	stub := &capturingSummaryStub{}
	comp := NewCompaction(CompactionConfig{
		Summarizer:         stub,
		MaxContextTokens:   100,
		KeepRecentMessages: 1,
	})

	history := []core.Message{
		core.NewTextMessage(core.RoleUser, "inspect main.go"),
		{
			Role: core.RoleAssistant,
			Blocks: []core.ContentBlock{{
				Type: core.ContentTypeToolUse,
				ToolUse: &core.ToolUseBlock{
					ID:    "c1",
					Name:  "view_file",
					Input: []byte(`{"path":"main.go"}`),
				},
			}},
		},
		{
			Role:   core.RoleUser,
			Blocks: []core.ContentBlock{core.NewToolResultBlock("c1", "view_file", "package main", false)},
		},
		core.NewTextMessage(core.RoleAssistant, "looked at main.go"),
		core.NewTextMessage(core.RoleUser, "now fix it"),
	}

	var replaced []core.Message
	mctx := &runtime.ModelCallContext{
		SessionID: "s1",
		Step:      3,
		Request:   &core.ModelRequest{Messages: history},
		LastUsage: core.Usage{InputTokens: 200},
		SetHistory: func(msgs []core.Message) {
			replaced = msgs
		},
	}

	require.NoError(t, comp.BeforeModel(context.Background(), mctx))
	require.Contains(t, stub.capturedPrompt, "view_file")
	require.Contains(t, stub.capturedPrompt, "package main")

	// Tail starts with RoleUser ("now fix it"), so summary is merged into it (no consecutive RoleUser).
	require.Len(t, replaced, 1)
	require.Equal(t, core.RoleUser, replaced[0].Role)
	require.Contains(t, replaced[0].Text(), "summary with tools")
	require.Contains(t, replaced[0].Text(), "now fix it")
}

func TestTruncateStrRuneSafe(t *testing.T) {
	// Multi-byte UTF-8 characters must not be split mid-rune.
	s := "héllo 🌍世界"
	got := truncateStr(s, 7)
	require.Equal(t, "héllo 🌍...(truncated)", got)
	require.Equal(t, s, truncateStr(s, 9))
}
