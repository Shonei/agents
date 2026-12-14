package builtin

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

const maxMediaFileBytes = 20 * 1024 * 1024 // 20 MB

var supportedMediaExtensions = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
	".pdf":  "application/pdf",
	".mp3":  "audio/mpeg",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".flac": "audio/flac",
	".mp4":  "video/mp4",
	".webm": "video/webm",
}

var supportedMediaMIMEs = map[string]string{
	"image/png":       "image/png",
	"image/jpeg":      "image/jpeg",
	"image/webp":      "image/webp",
	"image/gif":       "image/gif",
	"application/pdf": "application/pdf",
	"audio/mpeg":      "audio/mpeg",
	"audio/wav":       "audio/wav",
	"audio/wave":      "audio/wav",
	"audio/x-wav":     "audio/wav",
	"audio/ogg":       "audio/ogg",
	"audio/flac":      "audio/flac",
	"video/mp4":       "video/mp4",
	"video/webm":      "video/webm",
}

// NewViewFileTool creates the `view_file` tool for reading text files (with line numbers)
// as well as supported multimodal media files (images, PDFs, audio, video).
func NewViewFileTool() tool.Tool {
	type args struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line,omitempty"`
		EndLine   int    `json:"end_line,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":       map[string]any{"type": "string", "description": "Path to the file to read (text, image, PDF, audio, or video)."},
			"start_line": map[string]any{"type": "integer", "description": "Optional 1-based start line (inclusive, text files only)."},
			"end_line":   map[string]any{"type": "integer", "description": "Optional 1-based end line (inclusive, text files only)."},
		},
		"required": []string{"path"},
	}

	return tool.NewTypedTool[args](
		"view_file",
		"Read the contents of a file. Returns 1-based line numbers for text files (with optional start_line/end_line), and attaches multimodal content directly for images (PNG, JPEG, WebP, GIF), PDFs, audio, and video.",
		schema,
		func(_ context.Context, env tool.Env, in args) (core.ToolResult, error) {
			if strings.TrimSpace(in.Path) == "" {
				return core.ToolResult{Content: "path is required", IsError: true}, nil
			}

			target := resolvePath(env, in.Path)
			info, err := os.Stat(target)
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to read %s: %v", in.Path, err), IsError: true}, nil
			}
			if info.IsDir() {
				return core.ToolResult{Content: fmt.Sprintf("%s is a directory; use list_dir instead", in.Path), IsError: true}, nil
			}

			data, err := os.ReadFile(target) // #nosec G304 - agent tool reads caller-requested file path
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to read %s: %v", in.Path, err), IsError: true}, nil
			}

			if mimeType, ok := detectSupportedMediaMIME(target, data); ok {
				if len(data) > maxMediaFileBytes {
					return core.ToolResult{
						Content: fmt.Sprintf("media file %s (%s) is too large (%s; max %s)", in.Path, mimeType, formatMediaSize(len(data)), formatMediaSize(maxMediaFileBytes)),
						IsError: true,
					}, nil
				}

				return core.ToolResult{
					Content: fmt.Sprintf("Loaded media file %s (%s, %s)", in.Path, mimeType, formatMediaSize(len(data))),
					Attachments: []core.MediaAttachment{
						{
							MimeType:  mimeType,
							Data:      base64.StdEncoding.EncodeToString(data),
							FilePath:  target,
							SizeBytes: int64(len(data)),
						},
					},
				}, nil
			}

			if looksBinary(data) {
				sniffed := http.DetectContentType(data)

				return core.ToolResult{
					Content: fmt.Sprintf("cannot display binary file %s (%s, %s) as text; use bash or python to inspect it", in.Path, sniffed, formatMediaSize(len(data))),
					IsError: true,
				}, nil
			}

			lines := strings.Split(string(data), "\n")
			total := len(lines)

			start := in.StartLine
			if start <= 0 {
				start = 1
			}
			if start > total {
				return core.ToolResult{
					Content: fmt.Sprintf("start_line %d exceeds file length (%d lines)", start, total),
					IsError: true,
				}, nil
			}

			end := in.EndLine
			if end <= 0 || end > total {
				end = total
			}
			if end < start {
				return core.ToolResult{
					Content: fmt.Sprintf("end_line (%d) must be >= start_line (%d)", end, start),
					IsError: true,
				}, nil
			}

			var b strings.Builder
			fmt.Fprintf(&b, "Showing lines %d-%d of %d (%s)\n", start, end, total, in.Path)
			for i := start; i <= end; i++ {
				fmt.Fprintf(&b, "%d: %s\n", i, lines[i-1])
			}

			return core.ToolResult{Content: b.String()}, nil
		},
	)
}

func detectSupportedMediaMIME(path string, data []byte) (string, bool) {
	if len(data) > 0 {
		sniffed := http.DetectContentType(data)
		if idx := strings.IndexByte(sniffed, ';'); idx >= 0 {
			sniffed = strings.TrimSpace(sniffed[:idx])
		}
		if canonical, ok := supportedMediaMIMEs[strings.ToLower(sniffed)]; ok {
			return canonical, true
		}
	}

	ext := strings.ToLower(filepath.Ext(path))
	if mimeType, ok := supportedMediaExtensions[ext]; ok {
		return mimeType, true
	}

	return "", false
}

func looksBinary(data []byte) bool {
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}

	return bytes.IndexByte(sample, 0) >= 0
}

func formatMediaSize(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
