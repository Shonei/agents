package builtin

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

// Config controls shared behavior for built-in tools.
type Config struct {
	// RequireConfirmation enables ApprovalGate checks for side-effecting tools
	// (write_to_file, delete_file, str_replace_editor, bash). Defaults to true.
	RequireConfirmation bool
	// Shell overrides the shell binary used by the persistent bash tool.
	Shell string
}

// DefaultConfig returns a Config with safe confirmation defaults enabled.
func DefaultConfig() Config {
	return Config{
		RequireConfirmation: true,
	}
}

// RegisterCore registers all core coding, filesystem, persistent bash, and time tools.
// Returns the created BashTool so callers can Close() its persistent shell on shutdown.
func RegisterCore(reg *tool.Registry, cfg Config) *BashTool {
	if reg == nil {
		return nil
	}

	bashTool := NewBashTool(cfg.RequireConfirmation, cfg.Shell)

	reg.Register(NewViewFileTool())
	reg.Register(NewListDirTool())
	reg.Register(NewStrReplaceTool(cfg.RequireConfirmation))
	reg.Register(NewWriteFileTool(cfg.RequireConfirmation))
	reg.Register(NewDeleteFileTool(cfg.RequireConfirmation))
	reg.Register(NewTimeTool())
	reg.Register(bashTool)

	return bashTool
}

func resolvePath(env tool.Env, p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		if env.WorkDir != "" {
			return env.WorkDir
		}

		return "."
	}

	if filepath.IsAbs(trimmed) || env.WorkDir == "" {
		return filepath.Clean(trimmed)
	}

	return filepath.Join(env.WorkDir, trimmed)
}

func checkApproval(
	ctx context.Context,
	env tool.Env,
	requireConfirm bool,
	req tool.ApprovalRequest,
) (*core.ToolResult, error) {
	if !requireConfirm {
		return nil, nil
	}

	decision, err := env.RequestApproval(ctx, req)
	if err != nil {
		return nil, err
	}

	switch decision {
	case tool.ApprovalAllow:
		return nil, nil
	case tool.ApprovalDeny:
		res := core.ToolResult{
			Content: fmt.Sprintf("user denied %s action", req.ToolName),
			IsError: true,
		}

		return &res, nil
	default:
		return nil, tool.ErrAborted
	}
}
