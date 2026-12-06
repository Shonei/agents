package tui

import (
	"strings"

	"github.com/charmbracelet/glamour"
)

type markdownRenderer struct {
	width    int
	renderer *glamour.TermRenderer
}

func newMarkdownRenderer(width int) *markdownRenderer {
	if width < 20 {
		width = 20
	}

	// Use WithStandardStyle("dark") rather than WithAutoStyle() so glamour
	// never sends OSC terminal background queries that conflict with Bubble Tea's
	// stdin reader.
	r, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle("dark"),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		return &markdownRenderer{width: width}
	}

	return &markdownRenderer{
		width:    width,
		renderer: r,
	}
}

func (m *markdownRenderer) Render(md string) string {
	trimmed := strings.TrimSpace(md)
	if trimmed == "" {
		return ""
	}
	if m == nil || m.renderer == nil {
		return trimmed
	}

	out, err := m.renderer.Render(trimmed)
	if err != nil {
		return trimmed
	}

	return strings.Trim(out, "\n")
}
