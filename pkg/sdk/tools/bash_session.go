package tools

import (
	"bufio"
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

	"github.com/Shonei/agents/pkg/utils"
)

const (
	gracefulShutdownTimeout = 100 * time.Millisecond
	bootstrapTimeout        = 10 * time.Second
)

var (
	activeSessionsMu sync.Mutex
	activeSessions   = make(map[*shellSession]struct{})
)

// CloseAllShellSessions terminates all active persistent shell sessions and their
// process groups. It is safe to call multiple times (e.g. from defer and signal handlers).
func CloseAllShellSessions() {
	activeSessionsMu.Lock()
	sessions := make([]*shellSession, 0, len(activeSessions))
	for s := range activeSessions {
		sessions = append(sessions, s)
	}
	activeSessionsMu.Unlock()

	for _, s := range sessions {
		_ = s.close()
	}
}

type lineRead struct {
	line string
	err  error
}

type shellSession struct {
	mu            sync.Mutex
	shellOverride string
	shellPath     string
	cwd           string
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	stdout        io.ReadCloser
	lineCh        chan lineRead
	pgid          int
	started       bool
}

func newShellSession(shellOverride string) *shellSession {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	} else if realCwd, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = realCwd
	}

	return &shellSession{
		shellOverride: strings.TrimSpace(shellOverride),
		cwd:           cwd,
	}
}

func resolveUserShell(override string) string {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		return trimmed
	}

	if envShell := strings.TrimSpace(os.Getenv("SHELL")); envShell != "" {
		if path, err := exec.LookPath(envShell); err == nil {
			return path
		}
	}

	candidates := []string{"/bin/zsh", "/bin/bash", "/bin/sh"}
	for _, candidate := range candidates {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}

	return "/bin/sh"
}

func (s *shellSession) startLocked() error {
	s.shellPath = resolveUserShell(s.shellOverride)

	cwd := s.cwd
	if cwd != "" {
		if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
			cwd = ""
		}
	}

	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			if realWd, err := filepath.EvalSymlinks(wd); err == nil {
				cwd = realWd
			} else {
				cwd = wd
			}
		}
	}

	s.cwd = cwd

	cmd := exec.Command(s.shellPath, "-l") // #nosec G204
	cmd.Dir = cwd
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("failed to create stdin pipe for shell: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()

		return fmt.Errorf("failed to create stdout pipe for shell: %w", err)
	}

	cmd.Stderr = cmd.Stdout

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()

		return fmt.Errorf("failed to start shell %s: %w", s.shellPath, err)
	}

	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil || pgid <= 0 {
		pgid = cmd.Process.Pid
	}

	lineCh := make(chan lineRead, 256)
	go readShellLines(stdout, lineCh)

	s.cmd = cmd
	s.stdin = stdin
	s.stdout = stdout
	s.lineCh = lineCh
	s.pgid = pgid
	s.started = true

	activeSessionsMu.Lock()
	activeSessions[s] = struct{}{}
	activeSessionsMu.Unlock()

	if err := s.bootstrapLocked(); err != nil {
		s.terminateLocked()

		return err
	}

	return nil
}

func readShellLines(r io.Reader, ch chan<- lineRead) {
	defer close(ch)

	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			ch <- lineRead{line: line}
		}

		if err != nil {
			if !errors.Is(err, io.EOF) {
				ch <- lineRead{err: err}
			}

			return
		}
	}
}

func (s *shellSession) bootstrapLocked() error {
	initToken := utils.RandomString(8)
	initSentinel := fmt.Sprintf("__AGENTS_INIT_DONE_%s__", initToken)

	bootstrapScript := fmt.Sprintf(`{
  __agents_pwd=$PWD
  [ -n "$ZSH_VERSION" ] && [ -f ~/.zshrc ] && . ~/.zshrc
  [ -n "$BASH_VERSION" ] && [ -f ~/.bashrc ] && . ~/.bashrc
  cd "$__agents_pwd" || true
  unset __agents_pwd
  unset PROMPT_COMMAND
  PS1="" PS2="" PROMPT="" RPROMPT=""
  [ -n "$ZSH_VERSION" ] && eval 'precmd_functions=(); preexec_functions=(); chpwd_functions=(); unfunction precmd preexec chpwd 2>/dev/null; unsetopt MONITOR PROMPT_SP 2>/dev/null'
  set +m 2>/dev/null || true
} >/dev/null 2>&1
printf "\n%s\n"
`, initSentinel)

	if _, err := io.WriteString(s.stdin, bootstrapScript); err != nil {
		return fmt.Errorf("failed to write shell bootstrap: %w", err)
	}

	timer := time.NewTimer(bootstrapTimeout)
	defer timer.Stop()

	for {
		select {
		case item, ok := <-s.lineCh:
			if !ok {
				return fmt.Errorf("shell exited unexpectedly during bootstrap")
			}

			if item.err != nil {
				return fmt.Errorf("shell read error during bootstrap: %w", item.err)
			}

			if strings.TrimRight(item.line, "\r\n") == initSentinel {
				return nil
			}
		case <-timer.C:
			return fmt.Errorf("timed out waiting for shell bootstrap")
		}
	}
}

func (s *shellSession) drainPendingLinesLocked() bool {
	for {
		select {
		case item, ok := <-s.lineCh:
			if !ok || item.err != nil {
				return false
			}
		default:
			return true
		}
	}
}

func (s *shellSession) run(command, cwd string) (int, string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.started {
		if err := s.startLocked(); err != nil {
			return 1, "", "", err
		}
	} else if !s.drainPendingLinesLocked() {
		_ = s.cleanupDeadLocked()
		if err := s.startLocked(); err != nil {
			return 1, "", "", err
		}
	}

	token := utils.RandomString(8)
	sentinelPrefix := fmt.Sprintf("__AGENTS_DONE_%s_", token)
	escaped := strings.ReplaceAll(command, "'", `'\''`)
	escapedRootCwd := strings.ReplaceAll(s.cwd, "'", `'\''`)

	var payload string
	if cwd != "" {
		escapedCwd := strings.ReplaceAll(cwd, "'", `'\''`)
		payload = fmt.Sprintf(
			"cd -- '%s' || true\nif cd -- '%s'; then\n  eval '%s'\n  __agents_ec=$?\nelse\n  __agents_ec=$?\nfi\nprintf \"\\n%s%%d___CWD___%%s__\\n\" \"$__agents_ec\" \"$PWD\"\n",
			escapedRootCwd,
			escapedCwd,
			escaped,
			sentinelPrefix,
		)
	} else {
		payload = fmt.Sprintf(
			"cd -- '%s' || true\neval '%s'\n__agents_ec=$?\nprintf \"\\n%s%%d___CWD___%%s__\\n\" \"$__agents_ec\" \"$PWD\"\n",
			escapedRootCwd,
			escaped,
			sentinelPrefix,
		)
	}

	if _, err := io.WriteString(s.stdin, payload); err != nil {
		// Shell may have died right before the write; respawn once and retry.
		_ = s.cleanupDeadLocked()
		if startErr := s.startLocked(); startErr != nil {
			return 1, "", "", startErr
		}

		if _, retryErr := io.WriteString(s.stdin, payload); retryErr != nil {
			return 1, "", "", fmt.Errorf("failed to send command to shell: %w", retryErr)
		}
	}

	var output strings.Builder

	for {
		item, ok := <-s.lineCh
		if !ok || item.err != nil {
			exitCode := s.cleanupDeadLocked()

			return exitCode, s.cwd, output.String(), nil
		}

		if exitCode, resolvedCwd, matched := parseSentinelLine(item.line, sentinelPrefix); matched {
			if resolvedCwd == "" {
				resolvedCwd = s.cwd
			}

			outStr := output.String()
			outStr = strings.TrimSuffix(outStr, "\n")

			return exitCode, resolvedCwd, outStr, nil
		}

		output.WriteString(item.line)
	}
}

func parseSentinelLine(line, sentinelPrefix string) (int, string, bool) {
	trimmed := strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(trimmed, sentinelPrefix) || !strings.HasSuffix(trimmed, "__") {
		return 0, "", false
	}

	rest := strings.TrimSuffix(strings.TrimPrefix(trimmed, sentinelPrefix), "__")
	parts := strings.SplitN(rest, "___CWD___", 2)
	if len(parts) != 2 {
		return 0, "", false
	}

	code, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, "", false
	}

	return code, parts[1], true
}

func (s *shellSession) cleanupDeadLocked() int {
	activeSessionsMu.Lock()
	delete(activeSessions, s)
	activeSessionsMu.Unlock()

	if !s.started || s.cmd == nil {
		s.started = false

		return 0
	}

	if s.stdin != nil {
		_ = s.stdin.Close()
	}

	if s.stdout != nil {
		_ = s.stdout.Close()
	}

	exitCode := 0
	if err := s.cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}

	s.cmd = nil
	s.stdin = nil
	s.stdout = nil
	s.lineCh = nil
	s.pgid = 0
	s.started = false

	return exitCode
}

func (s *shellSession) terminateLocked() {
	activeSessionsMu.Lock()
	delete(activeSessions, s)
	activeSessionsMu.Unlock()

	if !s.started || s.cmd == nil {
		s.started = false

		return
	}

	if s.stdin != nil {
		_ = s.stdin.Close()
	}

	if s.pgid > 0 {
		_ = syscall.Kill(-s.pgid, syscall.SIGTERM)

		if s.lineCh != nil {
			timer := time.NewTimer(gracefulShutdownTimeout)
			for {
				select {
				case _, ok := <-s.lineCh:
					if !ok {
						timer.Stop()

						goto killRemaining
					}
				case <-timer.C:
					goto killRemaining
				}
			}
		}

	killRemaining:
		_ = syscall.Kill(-s.pgid, syscall.SIGKILL)
	}

	if s.stdout != nil {
		_ = s.stdout.Close()
	}

	_ = s.cmd.Wait()

	s.cmd = nil
	s.stdin = nil
	s.stdout = nil
	s.lineCh = nil
	s.pgid = 0
	s.started = false
}

func (s *shellSession) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.terminateLocked()

	return nil
}
