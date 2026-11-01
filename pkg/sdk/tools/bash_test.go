package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/sdk"
)

type stubConfirmIO struct {
	sdk.IO
	choice sdk.ToolExecutionChoice
	err    error
}

func (s *stubConfirmIO) ConfirmTool(_ sdk.ToolConfirmation) (sdk.ToolExecutionChoice, error) {
	return s.choice, s.err
}

func newTestBashTool(t *testing.T) *BashTool {
	t.Helper()

	tool := &BashTool{}
	tool.Init(map[string]string{
		"require_confirmation": "false",
	}, nil)

	t.Cleanup(func() {
		_ = tool.Close()
	})

	return tool
}

func currentRealWorkDir(t *testing.T) string {
	t.Helper()

	wd, err := os.Getwd()
	require.NoError(t, err)

	realWd, err := filepath.EvalSymlinks(wd)
	require.NoError(t, err)

	return realWd
}

func TestBashToolResetsWorkingDirectoryAndPersistsEnv(t *testing.T) {
	tool := newTestBashTool(t)
	wd := currentRealWorkDir(t)

	tmpDir := t.TempDir()
	realTmpDir, err := filepath.EvalSymlinks(tmpDir)
	require.NoError(t, err)

	res, err := tool.Call(map[string]interface{}{
		"command": fmt.Sprintf("cd %q && export AGENTS_TEST_VAR='persistent_value'", realTmpDir),
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output></output>", realTmpDir), res)

	// Next invocation resets PWD to the anchored workspace root while preserving exported env vars.
	res, err = tool.Call(map[string]interface{}{
		"command": "pwd && printf '%s' \"$AGENTS_TEST_VAR\"",
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>%s\npersistent_value</output>", wd, wd), res)

	// Repeated relative cd commands from the workspace root both succeed.
	for i := 0; i < 2; i++ {
		res, err = tool.Call(map[string]interface{}{
			"command": "cd testfiles && pwd",
		})
		require.NoError(t, err)
		expectedSub := filepath.Join(wd, "testfiles")
		assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>%s\n</output>", expectedSub, expectedSub), res)
	}
}

func TestBashToolCwdParameter(t *testing.T) {
	tool := newTestBashTool(t)
	wd := currentRealWorkDir(t)

	tmpDir := t.TempDir()
	realTmpDir, err := filepath.EvalSymlinks(tmpDir)
	require.NoError(t, err)

	// 1. Switch to realTmpDir via absolute cwd parameter
	res, err := tool.Call(map[string]interface{}{
		"command": "printf '%s' \"$(basename \"$PWD\")\"",
		"cwd":     realTmpDir,
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>%s</output>", realTmpDir, filepath.Base(realTmpDir)), res)

	// 2. Relative cwd parameter resolves from the anchored workspace root (not previous call's cwd)
	expectedTestfiles := filepath.Join(wd, "testfiles")
	res, err = tool.Call(map[string]interface{}{
		"command": "pwd",
		"cwd":     "testfiles",
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>%s\n</output>", expectedTestfiles, expectedTestfiles), res)

	// 3. Subsequent call without cwd resets to the anchored workspace root
	res, err = tool.Call(map[string]interface{}{
		"command": "pwd",
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>%s\n</output>", wd, wd), res)

	// 4. Non-existent cwd returns non-zero exit code without running command and stays at anchored workspace root
	res, err = tool.Call(map[string]interface{}{
		"command": "echo should_not_execute",
		"cwd":     filepath.Join(realTmpDir, "does_not_exist"),
	})
	require.NoError(t, err)
	resStr, ok := res.(string)
	require.True(t, ok)
	assert.False(t, strings.HasPrefix(resStr, "<exitcode>0</exitcode>"), "expected non-zero exit code for invalid cwd, got: %s", resStr)
	assert.Contains(t, resStr, fmt.Sprintf("<cwd>%s</cwd>", wd))
	assert.NotContains(t, resStr, "should_not_execute")
}

func TestBashToolPreservesExactOutputAndExitCodes(t *testing.T) {
	tool := newTestBashTool(t)
	wd := currentRealWorkDir(t)

	// 1. Empty output
	res, err := tool.Call(map[string]interface{}{"command": "true"})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output></output>", wd), res)

	// 2. Output without trailing newline
	res, err = tool.Call(map[string]interface{}{"command": "printf 'no_newline'"})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>no_newline</output>", wd), res)

	// 3. Multiline output with single quotes and non-zero exit code
	res, err = tool.Call(map[string]interface{}{
		"command": "echo 'line 1'; echo \"it's line 2\"; (exit 42)",
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>42</exitcode><cwd>%s</cwd><output>line 1\nit's line 2\n</output>", wd), res)
}

func TestBashToolRecoversFromSyntaxErrorWithoutLosingState(t *testing.T) {
	tool := newTestBashTool(t)
	wd := currentRealWorkDir(t)

	_, err := tool.Call(map[string]interface{}{
		"command": "export SYNTAX_SURVIVOR=alive",
	})
	require.NoError(t, err)

	// Unclosed quote should fail inside eval without hanging the persistent shell
	res, err := tool.Call(map[string]interface{}{
		"command": `echo "unclosed quote`,
	})
	require.NoError(t, err)

	resStr, ok := res.(string)
	require.True(t, ok)
	assert.False(t, strings.HasPrefix(resStr, "<exitcode>0</exitcode>"), "expected non-zero exit code on syntax error, got: %s", resStr)

	// Subsequent command must succeed and preserve prior state
	res, err = tool.Call(map[string]interface{}{
		"command": "printf '%s' \"$SYNTAX_SURVIVOR\"",
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>alive</output>", wd), res)
}

func TestBashToolBackgroundProcessDoesNotHangAndIsKilledOnClose(t *testing.T) {
	tool := newTestBashTool(t)
	wd := currentRealWorkDir(t)

	// Start a background process without closing stdout/stderr
	doneCh := make(chan struct{})
	var (
		res interface{}
		err error
	)

	go func() {
		res, err = tool.Call(map[string]interface{}{
			"command": "sleep 60 & echo $!",
		})
		close(doneCh)
	}()

	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatal("background command hung BashTool.Call")
	}

	require.NoError(t, err)
	resStr, ok := res.(string)
	require.True(t, ok)
	expectedPrefix := fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>", wd)
	require.True(t, strings.HasPrefix(resStr, expectedPrefix), "unexpected result: %s", resStr)

	pidStr := strings.TrimSuffix(strings.TrimPrefix(resStr, expectedPrefix), "</output>")
	pidStr = strings.TrimSpace(pidStr)
	bgPid, err := strconv.Atoi(pidStr)
	require.NoError(t, err, "expected background PID in output, got %q", pidStr)

	// Verify the background process is currently alive
	require.NoError(t, syscall.Kill(bgPid, 0), "expected background process %d to be running", bgPid)

	// Closing all shell sessions must kill the entire process group including sleep 60
	CloseAllShellSessions()

	require.Eventually(t, func() bool {
		err := syscall.Kill(bgPid, 0)

		return err != nil
	}, 2*time.Second, 20*time.Millisecond, "expected background process %d to be terminated after CloseAllShellSessions", bgPid)
}

func TestBashToolRespawnsAfterExplicitExit(t *testing.T) {
	tool := newTestBashTool(t)
	wd := currentRealWorkDir(t)

	res, err := tool.Call(map[string]interface{}{
		"command": "echo 'goodbye'; exit 7",
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>7</exitcode><cwd>%s</cwd><output>goodbye\n</output>", wd), res)

	// Next call should transparently start a fresh shell session
	res, err = tool.Call(map[string]interface{}{
		"command": "echo 'reborn'",
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>reborn\n</output>", wd), res)
}

func TestBashToolConfirmationChoices(t *testing.T) {
	tool := &BashTool{}
	tool.Init(map[string]string{
		"require_confirmation": "true",
	}, nil)
	t.Cleanup(func() {
		_ = tool.Close()
	})

	// Skip choice
	tool.SetIO(&stubConfirmIO{
		IO:     sdk.NewNoopIO(),
		choice: sdk.ToolExecutionSkip,
	})

	res, err := tool.Call(map[string]interface{}{"command": "echo should_not_run"})
	require.NoError(t, err)
	assert.Equal(t, "<exitcode>1</exitcode><output>Skipped by user</output>", res)

	// Abort choice
	tool.SetIO(&stubConfirmIO{
		IO:     sdk.NewNoopIO(),
		choice: sdk.ToolExecutionAbort,
	})

	_, err = tool.Call(map[string]interface{}{"command": "echo should_abort"})
	require.ErrorIs(t, err, sdk.ErrToolAborted)
}

func TestBashToolTruncatesLargeOutputHeadAndTail(t *testing.T) {
	tool := &BashTool{}
	tool.Init(map[string]string{
		"require_confirmation": "false",
		"max_output_bytes":     "100",
	}, nil)
	t.Cleanup(func() {
		_ = tool.Close()
	})

	wd := currentRealWorkDir(t)

	res, err := tool.Call(map[string]interface{}{
		"command": "printf 'HEAD_MARKER_'; printf 'x%.0s' $(seq 1 200); printf '_TAIL_MARKER\n'",
	})
	require.NoError(t, err)

	resStr, ok := res.(string)
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(resStr, fmt.Sprintf("<exitcode>0</exitcode><cwd>%s</cwd><output>HEAD_MARKER_", wd)), "expected head marker preserved, got: %s", resStr)
	assert.True(t, strings.HasSuffix(resStr, "_TAIL_MARKER\n</output>"), "expected tail marker preserved, got: %s", resStr)
	assert.Contains(t, resStr, "... [output truncated: 125 bytes (0 lines) omitted out of 225 total bytes;")
}

func TestTruncateBashOutputUTF8Boundaries(t *testing.T) {
	// Each '世' is 3 bytes in UTF-8; 20 runes = 60 bytes.
	input := strings.Repeat("世", 20)
	// maxBytes = 10 -> headBudget = 5 (rounds down to 3 bytes = 1 rune), tailBudget = 5 (rounds down to 3 bytes = 1 rune).
	out := truncateBashOutput(input, 10)

	assert.True(t, strings.HasPrefix(out, "世\n... [output truncated: 54 bytes (0 lines) omitted out of 60 total bytes;"))
	assert.True(t, strings.HasSuffix(out, "...\n世"))
}
