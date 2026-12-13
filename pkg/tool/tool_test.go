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

func TestExecutorSequentialAndOrdered(t *testing.T) {
	type echoArgs struct {
		Value string `json:"value"`
		Delay int    `json:"delay_ms"`
	}

	var (
		active    atomic.Int32
		maxActive atomic.Int32
		order     []string
	)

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
			order = append(order, args.Value)

			return core.ToolResult{Content: "echo:" + args.Value}, nil
		}
	})

	reg := NewRegistry(echoTool)
	exec := NewExecutor(reg)

	calls := []core.ToolUseBlock{
		{ID: "1", Name: "echo", Input: json.RawMessage(`{"value":"first","delay_ms":20}`)},
		{ID: "2", Name: "echo", Input: json.RawMessage(`{"value":"second","delay_ms":5}`)},
		{ID: "3", Name: "echo", Input: json.RawMessage(`{"value":"third","delay_ms":10}`)},
	}

	outcomes := exec.ExecuteBatch(context.Background(), Env{}, calls)
	require.Len(t, outcomes, 3)
	require.Equal(t, "echo:first", outcomes[0].Result.Content)
	require.Equal(t, "echo:second", outcomes[1].Result.Content)
	require.Equal(t, "echo:third", outcomes[2].Result.Content)
	require.Equal(t, []string{"first", "second", "third"}, order)
	require.Equal(t, int32(1), maxActive.Load())
}

func TestExecutorCancellationSynthesizesErrorResults(t *testing.T) {
	var executed atomic.Int32
	blockTool := NewFuncTool(core.ToolDefinition{Name: "block"}, func(ctx context.Context, _ Env, _ json.RawMessage) (core.ToolResult, error) {
		executed.Add(1)
		<-ctx.Done()

		return core.ToolResult{}, ctx.Err()
	})

	reg := NewRegistry(blockTool)
	exec := NewExecutor(reg)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	outcomes := exec.ExecuteBatch(ctx, Env{}, []core.ToolUseBlock{
		{ID: "1", Name: "block", Input: json.RawMessage(`{}`)},
		{ID: "2", Name: "block", Input: json.RawMessage(`{}`)},
	})
	require.Len(t, outcomes, 2)
	require.Equal(t, int32(1), executed.Load())
	for _, oc := range outcomes {
		require.True(t, oc.Result.IsError)
		require.ErrorIs(t, oc.Err, context.DeadlineExceeded)
	}
}

func TestExecutorAbortedShortCircuitsRemainingCalls(t *testing.T) {
	type opArgs struct {
		Seq   int  `json:"seq"`
		Abort bool `json:"abort,omitempty"`
	}

	var ran []int
	opTool := NewTypedTool[opArgs]("op", "op", nil, func(_ context.Context, _ Env, args opArgs) (core.ToolResult, error) {
		ran = append(ran, args.Seq)
		if args.Abort {
			return core.ToolResult{}, ErrAborted
		}

		return core.ToolResult{Content: "ok"}, nil
	})

	reg := NewRegistry(opTool)
	exec := NewExecutor(reg)

	calls := []core.ToolUseBlock{
		{ID: "1", Name: "op", Input: json.RawMessage(`{"seq":1}`)},
		{ID: "2", Name: "op", Input: json.RawMessage(`{"seq":2,"abort":true}`)},
		{ID: "3", Name: "op", Input: json.RawMessage(`{"seq":3}`)},
	}

	outcomes := exec.ExecuteBatch(context.Background(), Env{}, calls)
	require.Len(t, outcomes, 3)
	require.Equal(t, []int{1, 2}, ran)

	require.NoError(t, outcomes[0].Err)
	require.False(t, outcomes[0].Result.IsError)

	require.ErrorIs(t, outcomes[1].Err, ErrAborted)
	require.True(t, outcomes[1].Result.IsError)

	require.ErrorIs(t, outcomes[2].Err, ErrAborted)
	require.True(t, outcomes[2].Result.IsError)
}
