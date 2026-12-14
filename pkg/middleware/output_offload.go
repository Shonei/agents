package middleware

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/Shonei/agents/pkg/runtime"
)

const (
	DefaultMaxInlineBytes      = 16 * 1024 // 16 KB
	DefaultMaxInlineLines      = 250
	DefaultPreviewHeadLines    = 20
	DefaultPreviewTailLines    = 20
	DefaultPreviewMaxLineChars = 300
)

// OutputOffloadConfig configures the OutputOffload middleware.
type OutputOffloadConfig struct {
	// OutputDir returns the directory where offloaded tool outputs should be written
	// for a given sessionID. If nil or returning "", defaults to
	// filepath.Join(os.TempDir(), "agents-outputs", sanitizeFileSegment(sessionID)).
	OutputDir func(sessionID string) string

	// MaxInlineBytes is the maximum byte length of ToolResult.Content kept inline.
	// Defaults to DefaultMaxInlineBytes (16 KB).
	MaxInlineBytes int

	// MaxInlineLines is the maximum line count kept inline.
	// Defaults to DefaultMaxInlineLines (250). Set < 0 to disable line-count triggering.
	MaxInlineLines int

	// PreviewHeadLines is the number of leading lines included in the inline preview.
	// Defaults to DefaultPreviewHeadLines (20).
	PreviewHeadLines int

	// PreviewTailLines is the number of trailing lines included in the inline preview.
	// Defaults to DefaultPreviewTailLines (20).
	PreviewTailLines int

	// PreviewMaxLineChars caps individual preview lines so a single huge minified line
	// cannot bloat context. Defaults to DefaultPreviewMaxLineChars (300).
	PreviewMaxLineChars int
}

// OutputOffload is an AfterTool middleware that writes oversized tool outputs to
// files on disk and replaces the inline ToolResult.Content with a compact preview
// plus the saved file path so the agent can inspect it via view_file or bash.
//
// Tool results carrying multimodal Attachments (e.g. images, PDFs) are never offloaded.
type OutputOffload struct {
	runtime.Hooks
	cfg OutputOffloadConfig
	seq atomic.Uint64
}

// NewOutputOffload creates an OutputOffload middleware with sensible defaults.
func NewOutputOffload(cfg OutputOffloadConfig) *OutputOffload {
	if cfg.MaxInlineBytes <= 0 {
		cfg.MaxInlineBytes = DefaultMaxInlineBytes
	}
	if cfg.MaxInlineLines == 0 {
		cfg.MaxInlineLines = DefaultMaxInlineLines
	}
	if cfg.PreviewHeadLines <= 0 {
		cfg.PreviewHeadLines = DefaultPreviewHeadLines
	}
	if cfg.PreviewTailLines <= 0 {
		cfg.PreviewTailLines = DefaultPreviewTailLines
	}
	if cfg.PreviewMaxLineChars <= 0 {
		cfg.PreviewMaxLineChars = DefaultPreviewMaxLineChars
	}

	o := &OutputOffload{cfg: cfg}
	o.OnAfterTool = o.afterTool

	return o
}

func (o *OutputOffload) afterTool(_ context.Context, tctx *runtime.ToolCallContext) error {
	if tctx == nil || tctx.Outcome == nil {
		return nil
	}

	res := &tctx.Outcome.Result
	// Never offload media/attachment results; their text content is already a short summary.
	if len(res.Attachments) > 0 {
		return nil
	}

	content := res.Content
	if content == "" {
		return nil
	}

	lines := strings.Split(content, "\n")
	lineCount := len(lines)

	exceedsBytes := len(content) > o.cfg.MaxInlineBytes
	exceedsLines := o.cfg.MaxInlineLines > 0 && lineCount > o.cfg.MaxInlineLines
	if !exceedsBytes && !exceedsLines {
		return nil
	}

	dir := o.resolveOutputDir(tctx.SessionID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil
	}

	ext := detectOutputExtension(content)
	seqNum := o.seq.Add(1)
	toolSeg := sanitizeFileSegment(tctx.Call.Name)
	if toolSeg == "" {
		toolSeg = "tool"
	}
	filename := fmt.Sprintf("step%03d_%03d_%s.%s", tctx.Step, seqNum, toolSeg, ext)
	outPath := filepath.Join(dir, filename)

	if err := os.WriteFile(outPath, []byte(content), 0o600); err != nil {
		return nil
	}

	res.Content = o.buildPreview(outPath, content, lines)
	if res.Metadata == nil {
		res.Metadata = make(map[string]any, 3)
	}
	res.Metadata["offloaded_path"] = outPath
	res.Metadata["original_bytes"] = len(content)
	res.Metadata["original_lines"] = lineCount

	return nil
}

func (o *OutputOffload) resolveOutputDir(sessionID string) string {
	if o.cfg.OutputDir != nil {
		if dir := strings.TrimSpace(o.cfg.OutputDir(sessionID)); dir != "" {
			return dir
		}
	}

	sessSeg := sanitizeFileSegment(sessionID)
	if sessSeg == "" {
		sessSeg = "default"
	}

	return filepath.Join(os.TempDir(), "agents-outputs", sessSeg)
}

func (o *OutputOffload) buildPreview(outPath, content string, lines []string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "[Tool output offloaded to file: %s (%s, %d lines)]\n", outPath, formatByteSize(len(content)), len(lines))
	fmt.Fprintf(&b, "Use `view_file` (with start_line/end_line) or `bash` (e.g. rg, jq, head, tail, python3) to inspect the full output.\n\n")

	headN := o.cfg.PreviewHeadLines
	tailN := o.cfg.PreviewTailLines

	if len(lines) <= headN+tailN {
		fmt.Fprintf(&b, "--- Preview (%d lines, long lines truncated) ---\n", len(lines))
		for i, line := range lines {
			fmt.Fprintf(&b, "%d: %s\n", i+1, truncateLine(line, o.cfg.PreviewMaxLineChars))
		}

		return b.String()
	}

	fmt.Fprintf(&b, "--- Head (lines 1-%d) ---\n", headN)
	for i := 0; i < headN; i++ {
		fmt.Fprintf(&b, "%d: %s\n", i+1, truncateLine(lines[i], o.cfg.PreviewMaxLineChars))
	}

	omitted := len(lines) - headN - tailN
	fmt.Fprintf(&b, "\n... (%d lines omitted; see %s) ...\n\n", omitted, outPath)

	tailStart := len(lines) - tailN
	fmt.Fprintf(&b, "--- Tail (lines %d-%d) ---\n", tailStart+1, len(lines))
	for i := tailStart; i < len(lines); i++ {
		fmt.Fprintf(&b, "%d: %s\n", i+1, truncateLine(lines[i], o.cfg.PreviewMaxLineChars))
	}

	return b.String()
}

func detectOutputExtension(content string) string {
	trimmed := strings.TrimSpace(content)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') && json.Valid([]byte(trimmed)) {
		return "json"
	}

	return "txt"
}

func sanitizeFileSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}

	return strings.Trim(b.String(), "_")
}

func truncateLine(line string, maxChars int) string {
	runes := []rune(line)
	if len(runes) <= maxChars {
		return line
	}

	return string(runes[:maxChars]) + "...(line truncated)"
}

func formatByteSize(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
