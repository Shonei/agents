package middleware

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/runtime"
)

const defaultCompactionPrompt = `Summarize the earlier conversation turns concisely for the same agent continuing this work.
Preserve:
- User goals and explicit constraints
- Concrete findings, file paths, symbol names, commands, and errors
- Completed work and what remains pending
Drop pleasantries and raw repetitive tool output.`

// CompactionConfig configures automatic conversation history compaction.
type CompactionConfig struct {
	Summarizer         provider.Provider
	MaxContextTokens   int
	KeepRecentMessages int
	Sink               core.EventSink
}

// Compaction summarizes older conversation turns when input tokens exceed MaxContextTokens.
type Compaction struct {
	runtime.Hooks
	cfg CompactionConfig
}

// NewCompaction creates a Compaction middleware.
func NewCompaction(cfg CompactionConfig) *Compaction {
	if cfg.KeepRecentMessages <= 0 {
		cfg.KeepRecentMessages = 6
	}

	c := &Compaction{cfg: cfg}
	c.OnBeforeModel = c.beforeModel

	return c
}

func (c *Compaction) beforeModel(ctx context.Context, mctx *runtime.ModelCallContext) error {
	if c.cfg.Summarizer == nil || c.cfg.MaxContextTokens <= 0 {
		return nil
	}

	if mctx.LastUsage.InputTokens < c.cfg.MaxContextTokens {
		return nil
	}

	msgs := mctx.Request.Messages
	if len(msgs) <= c.cfg.KeepRecentMessages+1 {
		return nil
	}

	splitIdx := len(msgs) - c.cfg.KeepRecentMessages
	// Avoid starting the preserved tail on a tool_result message without its preceding tool_use.
	for splitIdx > 1 && hasToolResult(msgs[splitIdx]) {
		splitIdx--
	}

	if splitIdx <= 1 {
		return nil
	}

	evicted := msgs[:splitIdx]
	tail := msgs[splitIdx:]

	var transcript strings.Builder
	for _, m := range evicted {
		formatMessageForCompaction(&transcript, m)
	}

	resp, err := c.cfg.Summarizer.Generate(ctx, core.ModelRequest{
		System:   defaultCompactionPrompt,
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, transcript.String())},
	})
	if err != nil {
		// Compaction failure is non-fatal; warn and continue with existing history.
		if c.cfg.Sink != nil {
			c.cfg.Sink.Emit(ctx, core.Event{
				Type:      core.EventWarning,
				SessionID: mctx.SessionID,
				Step:      mctx.Step,
				Text:      fmt.Sprintf("compaction failed: %v", err),
			})
		}

		return nil
	}

	summaryText := "[Compacted conversation summary]\n" + strings.TrimSpace(resp.Message.Text())

	var compacted []core.Message
	if len(tail) > 0 && tail[0].Role == core.RoleUser {
		// Merge into the leading user message to avoid consecutive RoleUser messages.
		merged := tail[0]
		merged.Blocks = make([]core.ContentBlock, 0, 1+len(tail[0].Blocks))
		merged.Blocks = append(merged.Blocks, core.ContentBlock{
			Type: core.ContentTypeText,
			Text: summaryText + "\n\n",
		})
		merged.Blocks = append(merged.Blocks, tail[0].Blocks...)

		compacted = make([]core.Message, 0, len(tail))
		compacted = append(compacted, merged)
		compacted = append(compacted, tail[1:]...)
	} else {
		compacted = make([]core.Message, 0, 1+len(tail))
		compacted = append(compacted, core.NewTextMessage(core.RoleUser, summaryText))
		compacted = append(compacted, tail...)
	}

	mctx.SetHistory(compacted)

	if c.cfg.Sink != nil {
		c.cfg.Sink.Emit(ctx, core.Event{
			Type:      core.EventCompacted,
			SessionID: mctx.SessionID,
			Step:      mctx.Step,
			Metadata: map[string]any{
				"evicted_messages":   len(evicted),
				"remaining_messages": len(compacted),
				"trigger_tokens":     mctx.LastUsage.InputTokens,
			},
		})
	}

	return nil
}

const maxCompactionBlockChars = 2000

func formatMessageForCompaction(b *strings.Builder, m core.Message) {
	for _, blk := range m.Blocks {
		switch blk.Type {
		case core.ContentTypeText:
			if blk.Text != "" {
				fmt.Fprintf(b, "[%s]: %s\n", m.Role, blk.Text)
			}
		case core.ContentTypeImage, core.ContentTypeFile:
			mime := string(blk.Type)
			if blk.Blob != nil && blk.Blob.MimeType != "" {
				mime = blk.Blob.MimeType
			}
			if blk.FilePath != "" {
				fmt.Fprintf(b, "[%s attachment (%s): %s]\n", m.Role, mime, blk.FilePath)
			} else {
				fmt.Fprintf(b, "[%s attachment (%s)]\n", m.Role, mime)
			}
		case core.ContentTypeToolUse:
			if blk.ToolUse != nil {
				fmt.Fprintf(b, "[%s tool_use %s]: %s\n", m.Role, blk.ToolUse.Name, truncateStr(string(blk.ToolUse.Input), maxCompactionBlockChars))
			}
		case core.ContentTypeToolResult:
			if blk.ToolResult != nil {
				status := "ok"
				if blk.ToolResult.IsError {
					status = "error"
				}
				fmt.Fprintf(b, "[tool_result %s (%s)]: %s\n", blk.ToolResult.Name, status, truncateStr(blk.ToolResult.Content, maxCompactionBlockChars))
				for _, att := range blk.ToolResult.Attachments {
					fmt.Fprintf(b, "  [attachment %s: %s]\n", att.MimeType, att.FilePath)
				}
			}
		}
	}
}

func truncateStr(s string, maxChars int) string {
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}

	return string(runes[:maxChars]) + "...(truncated)"
}

func hasToolResult(m core.Message) bool {
	for _, b := range m.Blocks {
		if b.Type == core.ContentTypeToolResult {
			return true
		}
	}

	return false
}

// TokenBudget enforces a maximum cumulative token budget across a session.
type TokenBudget struct {
	runtime.Hooks
	maxTotal int

	mu    sync.Mutex
	spent int
}

// NewTokenBudget creates a middleware that fails once total tokens exceed maxTotal.
func NewTokenBudget(maxTotal int) *TokenBudget {
	tb := &TokenBudget{maxTotal: maxTotal}
	tb.OnBeforeModel = func(_ context.Context, _ *runtime.ModelCallContext) error {
		tb.mu.Lock()
		defer tb.mu.Unlock()
		if tb.maxTotal > 0 && tb.spent >= tb.maxTotal {
			return fmt.Errorf("token budget exceeded (%d/%d)", tb.spent, tb.maxTotal)
		}

		return nil
	}
	tb.OnAfterModel = func(_ context.Context, mctx *runtime.ModelCallContext) error {
		if mctx.Response == nil {
			return nil
		}
		tb.mu.Lock()
		tb.spent += mctx.Response.Usage.InputTokens + mctx.Response.Usage.OutputTokens
		tb.mu.Unlock()

		return nil
	}

	return tb
}

// Spent returns the cumulative tokens spent so far.
func (tb *TokenBudget) Spent() int {
	tb.mu.Lock()
	defer tb.mu.Unlock()

	return tb.spent
}
