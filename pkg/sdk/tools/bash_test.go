package tools

import (
	"fmt"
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

func TestBashToolPersistsWorkingDirectoryAndEnv(t *testing.T) {
	tool := newTestBashTool(t)

	tmpDir := t.TempDir()
	realTmpDir, err := filepath.EvalSymlinks(tmpDir)
	require.NoError(t, err)

	res, err := tool.Call(map[string]interface{}{
		"command": fmt.Sprintf("cd %q && export AGENTS_TEST_VAR='persistent_value'", realTmpDir),
	})
	require.NoError(t, err)
	assert.Equal(t, "<exitcode>0</exitcode><output></output>", res)

	res, err = tool.Call(map[string]interface{}{
		"command": "pwd && printf '%s' \"$AGENTS_TEST_VAR\"",
	})
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("<exitcode>0</exitcode><output>%s\npersistent_value</output>", realTmpDir), res)
}

func TestBashToolPreservesExactOutputAndExitCodes(t *testing.T) {
	tool := newTestBashTool(t)

	// 1. Empty output
	res, err := tool.Call(map[string]interface{}{"command": "true"})
	require.NoError(t, err)
	assert.Equal(t, "<exitcode>0</exitcode><output></output>", res)

	// 2. Output without trailing newline
	res, err = tool.Call(map[string]interface{}{"command": "printf 'no_newline'"})
	require.NoError(t, err)
	assert.Equal(t, "<exitcode>0</exitcode><output>no_newline</output>", res)

	// 3. Multiline output with single quotes and non-zero exit code
	res, err = tool.Call(map[string]interface{}{
		"command": "echo 'line 1'; echo \"it's line 2\"; (exit 42)",
	})
	require.NoError(t, err)
	assert.Equal(t, "<exitcode>42</exitcode><output>line 1\nit's line 2\n</output>", res)
}

func TestBashToolRecoversFromSyntaxErrorWithoutLosingState(t *testing.T) {
	tool := newTestBashTool(t)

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
	assert.Equal(t, "<exitcode>0</exitcode><output>alive</output>", res)
}

func TestBashToolBackgroundProcessDoesNotHangAndIsKilledOnClose(t *testing.T) {
	tool := newTestBashTool(t)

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
	require.True(t, strings.HasPrefix(resStr, "<exitcode>0</exitcode><output>"), "unexpected result: %s", resStr)

	pidStr := strings.TrimSuffix(strings.TrimPrefix(resStr, "<exitcode>0</exitcode><output>"), "</output>")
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

	res, err := tool.Call(map[string]interface{}{
		"command": "echo 'goodbye'; exit 7",
	})
	require.NoError(t, err)
	assert.Equal(t, "<exitcode>7</exitcode><output>goodbye\n</output>", res)

	// Next call should transparently start a fresh shell session
	res, err = tool.Call(map[string]interface{}{
		"command": "echo 'reborn'",
	})
	require.NoError(t, err)
	assert.Equal(t, "<exitcode>0</exitcode><output>reborn\n</output>", res)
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
