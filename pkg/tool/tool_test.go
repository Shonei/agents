package tool

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
)

func TestExecutorParallelAndOrdered(t *testing.T) {
	type echoArgs struct {
		Value string `json:"value"`
		Delay int    `json:"delay_ms"`
	}

	var active atomic.Int32
	var maxActive atomic.Int32

	echoTool := NewTypedTool[echoArgs]("echo", "echoes value", nil, func(ctx context.Context, _ Env, args echoArgs) (core.ToolResult, error) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)

		timer := time.NewTimer(time.Duration(args.Delay) * time.Millisecond)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			return core.ToolResult{}, ctx.Err()
		case <-timer.C:
			return core.ToolResult{Content: "echo:" + args.Value}, nil
		}
	})

	reg := NewRegistry(echoTool)
	exec := NewExecutor(reg, 4)

	calls := []core.ToolUseBlock{
		{ID: "1", Name: "echo", Input: json.RawMessage(`{"value":"first","delay_ms":40}`)},
		{ID: "2", Name: "echo", Input: json.RawMessage(`{"value":"second","delay_ms":10}`)},
		{ID: "3", Name: "echo", Input: json.RawMessage(`{"value":"third","delay_ms":20}`)},
	}

	outcomes := exec.ExecuteBatch(context.Background(), Env{}, calls)
	require.Len(t, outcomes, 3)
	require.Equal(t, "echo:first", outcomes[0].Result.Content)
	require.Equal(t, "echo:second", outcomes[1].Result.Content)
	require.Equal(t, "echo:third", outcomes[2].Result.Content)
	require.GreaterOrEqual(t, maxActive.Load(), int32(2))
}

func TestExecutorCancellationSynthesizesErrorResults(t *testing.T) {
	blockTool := NewFuncTool(core.ToolDefinition{Name: "block"}, func(ctx context.Context, _ Env, _ json.RawMessage) (core.ToolResult, error) {
		<-ctx.Done()

		return core.ToolResult{}, ctx.Err()
	})

	reg := NewRegistry(blockTool)
	exec := NewExecutor(reg, 2)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	outcomes := exec.ExecuteBatch(ctx, Env{}, []core.ToolUseBlock{
		{ID: "1", Name: "block", Input: json.RawMessage(`{}`)},
	})
	require.Len(t, outcomes, 1)
	require.True(t, outcomes[0].Result.IsError)
	require.ErrorIs(t, outcomes[0].Err, context.DeadlineExceeded)
}
