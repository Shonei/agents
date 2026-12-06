package builtin

import (
	"context"
	"fmt"
	"time"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

// NewTimeTool creates the `get_current_time` tool returning local and UTC timestamps.
func NewTimeTool() tool.Tool {
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}

	return tool.NewTypedTool[struct{}](
		"get_current_time",
		"Get the current local and UTC date and time in RFC3339 format.",
		schema,
		func(_ context.Context, _ tool.Env, _ struct{}) (core.ToolResult, error) {
			now := time.Now()

			return core.ToolResult{
				Content: fmt.Sprintf("local: %s\nutc: %s", now.Format(time.RFC3339), now.UTC().Format(time.RFC3339)),
			}, nil
		},
	)
}
