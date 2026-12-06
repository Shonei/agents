package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/tool"
)

func TestFilesystemTools(t *testing.T) {
	dir := t.TempDir()
	env := tool.Env{
		WorkDir:  dir,
		Approval: tool.AutoApproveGate{},
	}

	reg := tool.NewRegistry()
	bashTool := RegisterCore(reg, Config{RequireConfirmation: true})
	defer func() { _ = bashTool.Close() }()

	// write_to_file
	wt, ok := reg.Get("write_to_file")
	require.True(t, ok)
	res, err := wt.Execute(context.Background(), env, json.RawMessage(`{"path":"sub/hello.txt","content":"line1\nline2\nline3"}`))
	require.NoError(t, err)
	require.False(t, res.IsError)

	// view_file
	vf, ok := reg.Get("view_file")
	require.True(t, ok)
	res, err = vf.Execute(context.Background(), env, json.RawMessage(`{"path":"sub/hello.txt","start_line":2,"end_line":3}`))
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Content, "2: line2")
	require.Contains(t, res.Content, "3: line3")

	// str_replace_editor
	sr, ok := reg.Get("str_replace_editor")
	require.True(t, ok)
	res, err = sr.Execute(context.Background(), env, json.RawMessage(`{"path":"sub/hello.txt","old_str":"line2","new_str":"LINE_TWO"}`))
	require.NoError(t, err)
	require.False(t, res.IsError)

	data, err := os.ReadFile(filepath.Join(dir, "sub", "hello.txt"))
	require.NoError(t, err)
	require.Contains(t, string(data), "LINE_TWO")

	// list_dir
	ld, ok := reg.Get("list_dir")
	require.True(t, ok)
	res, err = ld.Execute(context.Background(), env, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.Contains(t, res.Content, "sub/hello.txt")

	// delete_file with DenyAllGate should fail cleanly without deleting.
	df, ok := reg.Get("delete_file")
	require.True(t, ok)
	deniedEnv := tool.Env{WorkDir: dir, Approval: tool.DenyAllGate{}}
	res, err = df.Execute(context.Background(), deniedEnv, json.RawMessage(`{"path":"sub/hello.txt"}`))
	require.NoError(t, err)
	require.True(t, res.IsError)
	_, statErr := os.Stat(filepath.Join(dir, "sub", "hello.txt"))
	require.NoError(t, statErr)

	// delete_file with AutoApproveGate succeeds.
	res, err = df.Execute(context.Background(), env, json.RawMessage(`{"path":"sub/hello.txt"}`))
	require.NoError(t, err)
	require.False(t, res.IsError)
	_, statErr = os.Stat(filepath.Join(dir, "sub", "hello.txt"))
	require.True(t, os.IsNotExist(statErr))
}

func TestBashPersistenceAndCancellation(t *testing.T) {
	dir := t.TempDir()
	env := tool.Env{WorkDir: dir, Approval: tool.AutoApproveGate{}}

	bt := NewBashTool(false, "")
	defer func() { _ = bt.Close() }()

	// Export env var & create subdir, then verify persistence in next call.
	res, err := bt.Execute(context.Background(), env, json.RawMessage(`{"command":"export FOO=bar && mkdir -p nested && cd nested"}`))
	require.NoError(t, err)
	require.False(t, res.IsError)

	res, err = bt.Execute(context.Background(), env, json.RawMessage(`{"command":"echo $FOO && pwd"}`))
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Content, "bar")
	require.Contains(t, res.Content, "nested")

	// Interrupt a stuck command via ctx cancellation and verify recovery on next call.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	_, err = bt.Execute(ctx, env, json.RawMessage(`{"command":"sleep 30"}`))
	require.ErrorIs(t, err, context.DeadlineExceeded)

	// Shell should cleanly restart in last known cwd ("nested").
	res, err = bt.Execute(context.Background(), env, json.RawMessage(`{"command":"pwd"}`))
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Content, "nested")
}
