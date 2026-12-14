package builtin

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

const (
	defaultBashTimeout  = 120 * time.Second
	maxBashCaptureBytes = 16 * 1024 * 1024 // OOM guard; OutputOffload handles context sizing
)

type lineRead struct {
	line      string
	lineStart bool
	hasNL     bool
	err       error
}

// BashTool executes shell commands in a persistent shell session that preserves
// working directory and environment variables across calls, while cleanly
// terminating the process group on context cancellation or timeout.
type BashTool struct {
	requireConfirm bool
	shellOverride  string

	mu      sync.Mutex
	cwd     string
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	lineCh  chan lineRead
	pgid    int
	started bool
}

// NewBashTool creates a new persistent BashTool.
func NewBashTool(requireConfirmation bool, shellOverride string) *BashTool {
	return &BashTool{
		requireConfirm: requireConfirmation,
		shellOverride:  strings.TrimSpace(shellOverride),
	}
}

// Definition returns the tool schema for `bash`.
func (b *BashTool) Definition() core.ToolDefinition {
	return core.ToolDefinition{
		Name:        "bash",
		Description: "Execute a shell command in a persistent bash session (preserving working directory and environment variables across calls).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{
					"type":        "string",
					"description": "Shell command to execute.",
				},
				"timeout_seconds": map[string]any{
					"type":        "integer",
					"description": "Optional timeout in seconds (default 120).",
				},
				"reset": map[string]any{
					"type":        "boolean",
					"description": "Restart the persistent shell session before running the command.",
				},
			},
			"required": []string{"command"},
		},
	}
}

// Execute runs the requested shell command.
func (b *BashTool) Execute(ctx context.Context, env tool.Env, raw json.RawMessage) (core.ToolResult, error) {
	var in struct {
		Command        string `json:"command"`
		TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
		Reset          bool   `json:"reset,omitempty"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return core.ToolResult{Content: fmt.Sprintf("invalid arguments: %v", err), IsError: true}, nil
	}

	if strings.TrimSpace(in.Command) == "" {
		return core.ToolResult{Content: "command is required", IsError: true}, nil
	}

	if denied, err := checkApproval(ctx, env, b.requireConfirm, tool.ApprovalRequest{
		ToolName: "bash",
		Input:    raw,
		Summary:  fmt.Sprintf("Run shell command: %s", in.Command),
		Details:  map[string]any{"command": in.Command, "work_dir": env.WorkDir},
	}); err != nil {
		return core.ToolResult{}, err
	} else if denied != nil {
		return *denied, nil
	}

	timeout := defaultBashTimeout
	if in.TimeoutSeconds > 0 {
		timeout = time.Duration(in.TimeoutSeconds) * time.Second
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out, exitCode, err := b.runCommand(execCtx, env.WorkDir, in.Command, in.Reset)
	if err != nil {
		if ctx.Err() != nil {
			return core.ToolResult{
				Content: fmt.Sprintf("command interrupted: %v\n%s", ctx.Err(), out),
				IsError: true,
			}, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return core.ToolResult{
				Content: fmt.Sprintf("command timed out after %s\n%s", timeout, out),
				IsError: true,
			}, nil
		}

		return core.ToolResult{Content: fmt.Sprintf("bash error: %v", err), IsError: true}, nil
	}

	if exitCode != 0 {
		return core.ToolResult{
			Content: fmt.Sprintf("exit code %d\n%s", exitCode, out),
			IsError: true,
		}, nil
	}

	if out == "" {
		out = "(no output)"
	}

	return core.ToolResult{Content: out}, nil
}

// Close terminates the persistent shell process group if running.
func (b *BashTool) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.closeLocked()
}

func (b *BashTool) runCommand(ctx context.Context, workDir, command string, reset bool) (string, int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if reset {
		_ = b.closeLocked()
	}

	if !b.started {
		if b.cwd == "" && workDir != "" {
			b.cwd = workDir
		}
		if err := b.startLocked(); err != nil {
			return "", 1, err
		}
	}

	sentinel := randomSentinel()
	// Emit sentinel + exit code + current working directory on one parseable line.
	script := fmt.Sprintf("%s\n__ag_ec=$?\nprintf '\\n%s:%%d:%%s\\n' \"$__ag_ec\" \"$PWD\"\n", command, sentinel)

	if _, err := io.WriteString(b.stdin, script); err != nil {
		_ = b.closeLocked()

		return "", 1, fmt.Errorf("write to shell stdin: %w", err)
	}

	var output strings.Builder
	prefix := sentinel + ":"

	for {
		select {
		case <-ctx.Done():
			_ = b.closeLocked()

			return strings.TrimSpace(output.String()), 1, ctx.Err()
		case rd, ok := <-b.lineCh:
			if !ok {
				_ = b.closeLocked()

				return strings.TrimSpace(output.String()), 1, errors.New("shell process exited unexpectedly")
			}
			if rd.err != nil {
				_ = b.closeLocked()
				if errors.Is(rd.err, io.EOF) {
					return strings.TrimSpace(output.String()), 1, errors.New("shell process closed stdout")
				}

				return strings.TrimSpace(output.String()), 1, rd.err
			}

			if rd.lineStart && strings.HasPrefix(rd.line, prefix) {
				rest := strings.TrimPrefix(rd.line, prefix)
				ecStr, newCwd, _ := strings.Cut(rest, ":")
				ec, _ := strconv.Atoi(strings.TrimSpace(ecStr))
				if strings.TrimSpace(newCwd) != "" {
					b.cwd = strings.TrimSpace(newCwd)
				}

				return strings.TrimSpace(output.String()), ec, nil
			}

			if remaining := maxBashCaptureBytes - output.Len(); remaining > 0 {
				if len(rd.line) > remaining {
					output.WriteString(rd.line[:remaining])
				} else {
					output.WriteString(rd.line)
					if rd.hasNL && output.Len() < maxBashCaptureBytes {
						output.WriteByte('\n')
					}
				}
			}
		}
	}
}

func (b *BashTool) startLocked() error {
	shellPath := resolveShell(b.shellOverride)

	cwd := b.cwd
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	if cwd != "" {
		if abs, err := filepath.Abs(cwd); err == nil {
			cwd = abs
		}
	}
	b.cwd = cwd

	cmdR, cmdW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create command pipe: %w", err)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		_ = cmdR.Close()
		_ = cmdW.Close()

		return fmt.Errorf("create output pipe: %w", err)
	}

	// Feed commands via fd 3 (/dev/fd/3) while leaving fd 0 attached to /dev/null
	// so child commands cannot steal sentinel lines or block reading stdin.
	// Setsid creates a new session and process group (pgid == pid) detached from
	// the controlling terminal so interactive tools cannot freeze on SIGTTIN.
	cmd := exec.Command(shellPath, "/dev/fd/3") // #nosec G204 - resolved local shell binary
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{cmdR}
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = cmdR.Close()
		_ = cmdW.Close()
		_ = pr.Close()
		_ = pw.Close()

		return fmt.Errorf("start shell %s: %w", shellPath, err)
	}
	// Close parent's copies of child-side pipe ends so EOF propagates cleanly.
	_ = cmdR.Close()
	_ = pw.Close()

	stdin := cmdW

	lineCh := make(chan lineRead, 64)
	go func() {
		defer close(lineCh)
		defer func() { _ = pr.Close() }()

		reader := bufio.NewReaderSize(pr, 64*1024)
		lineStart := true
		for {
			chunk, isPrefix, err := reader.ReadLine()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					lineCh <- lineRead{err: err}
				}

				return
			}

			lineCh <- lineRead{
				line:      string(chunk),
				lineStart: lineStart,
				hasNL:     !isPrefix,
			}
			lineStart = !isPrefix
		}
	}()

	b.cmd = cmd
	b.stdin = stdin
	b.lineCh = lineCh
	b.pgid = cmd.Process.Pid
	b.started = true

	return nil
}

func (b *BashTool) closeLocked() error {
	if !b.started {
		return nil
	}

	b.started = false
	if b.stdin != nil {
		_ = b.stdin.Close()
		b.stdin = nil
	}
	if b.pgid > 0 {
		_ = syscall.Kill(-b.pgid, syscall.SIGKILL)
		b.pgid = 0
	}
	if b.cmd != nil {
		_ = b.cmd.Wait()
		b.cmd = nil
	}

	return nil
}

func resolveShell(override string) string {
	if override != "" {
		if p, err := exec.LookPath(override); err == nil {
			return p
		}
	}
	for _, cand := range []string{"/bin/bash", "/bin/sh"} {
		if p, err := exec.LookPath(cand); err == nil {
			return p
		}
	}

	return "/bin/sh"
}

func randomSentinel() string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])

	return "__AGENTS_DONE_" + hex.EncodeToString(buf[:])
}
