package runtime

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/tool"
)

type mockProvider struct {
	mu      sync.Mutex
	calls   int
	handler func(ctx context.Context, callNum int, req core.ModelRequest) (*core.ModelResponse, error)
}

func (m *mockProvider) Name() string  { return "mock" }
func (m *mockProvider) Model() string { return "mock-1" }

func (m *mockProvider) Generate(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	m.mu.Lock()
	m.calls++
	n := m.calls
	m.mu.Unlock()

	return m.handler(ctx, n, req)
}

func (m *mockProvider) Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error) {
	return provider.StreamFromGenerate(ctx, func(c context.Context) (*core.ModelResponse, error) {
		return m.Generate(c, req)
	}), nil
}

func TestSessionInterruptMidToolAndResume(t *testing.T) {
	toolStarted := make(chan struct{})

	slowTool := tool.NewFuncTool(
		core.ToolDefinition{Name: "slow_cmd"},
		func(ctx context.Context, _ tool.Env, _ json.RawMessage) (core.ToolResult, error) {
			close(toolStarted)
			<-ctx.Done()

			return core.ToolResult{}, ctx.Err()
		},
	)

	var seenExtraContext bool
	prov := &mockProvider{
		handler: func(_ context.Context, n int, req core.ModelRequest) (*core.ModelResponse, error) {
			if n == 1 {
				return &core.ModelResponse{
					Message: core.Message{
						Role: core.RoleAssistant,
						Blocks: []core.ContentBlock{{
							Type: core.ContentTypeToolUse,
							ToolUse: &core.ToolUseBlock{
								ID:    "call_1",
								Name:  "slow_cmd",
								Input: json.RawMessage(`{}`),
							},
						}},
					},
				}, nil
			}

			// Verify synthetic tool_result was preserved AND extra user context arrived.
			var hasToolResult bool
			for _, msg := range req.Messages {
				for _, blk := range msg.Blocks {
					if blk.Type == core.ContentTypeToolResult && blk.ToolResult.ToolUseID == "call_1" && blk.ToolResult.IsError {
						hasToolResult = true
					}
					if blk.Type == core.ContentTypeText && blk.Text == "use fast path instead" {
						seenExtraContext = true
					}
				}
			}
			require.True(t, hasToolResult, "history must contain synthetic tool_result for interrupted call")

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "done via fast path"),
			}, nil
		},
	}

	sink := core.NewChanSink(64)
	sess, err := NewSession(Config{
		Provider: prov,
		Tools:    tool.NewRegistry(slowTool),
		Sink:     sink,
	})
	require.NoError(t, err)

	// Interrupt once slow_cmd starts.
	go func() {
		<-toolStarted
		sess.Interrupt("tool is stuck")
	}()

	res, err := sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "run slow task"))
	require.NoError(t, err)
	require.True(t, res.Interrupted)
	require.Equal(t, StatePaused, res.State)
	require.Equal(t, StatePaused, sess.State())

	// Now resume with extra context.
	hint := core.NewTextMessage(core.RoleUser, "use fast path instead")
	res2, err := sess.Resume(context.Background(), &hint)
	require.NoError(t, err)
	require.False(t, res2.Interrupted)
	require.Equal(t, StateIdle, res2.State)
	require.True(t, seenExtraContext)
	require.Equal(t, "done via fast path", res2.FinalMessage.Text())
}

func TestSessionInterruptAndSteerMidModel(t *testing.T) {
	firstModelStarted := make(chan struct{})

	prov := &mockProvider{
		handler: func(ctx context.Context, n int, req core.ModelRequest) (*core.ModelResponse, error) {
			if n == 1 {
				close(firstModelStarted)
				<-ctx.Done()

				return nil, ctx.Err()
			}

			// Second call should see the injected steering message.
			last := req.Messages[len(req.Messages)-1]
			require.Equal(t, "actually do B", last.Text())

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "did B"),
			}, nil
		},
	}

	sess, err := NewSession(Config{Provider: prov})
	require.NoError(t, err)

	go func() {
		<-firstModelStarted
		sess.InterruptAndSteer(core.NewTextMessage(core.RoleUser, "actually do B"))
	}()

	res, err := sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "do A"))
	require.NoError(t, err)
	require.Equal(t, StateIdle, res.State)
	require.Equal(t, "did B", res.FinalMessage.Text())
}

func TestSessionNonCancellingSteer(t *testing.T) {
	toolRunning := make(chan struct{})
	releaseTool := make(chan struct{})

	workTool := tool.NewFuncTool(
		core.ToolDefinition{Name: "work"},
		func(_ context.Context, _ tool.Env, _ json.RawMessage) (core.ToolResult, error) {
			close(toolRunning)
			<-releaseTool

			return core.ToolResult{Content: "work done"}, nil
		},
	)

	prov := &mockProvider{
		handler: func(_ context.Context, n int, req core.ModelRequest) (*core.ModelResponse, error) {
			if n == 1 {
				return &core.ModelResponse{
					Message: core.Message{
						Role: core.RoleAssistant,
						Blocks: []core.ContentBlock{{
							Type:    core.ContentTypeToolUse,
							ToolUse: &core.ToolUseBlock{ID: "w1", Name: "work", Input: json.RawMessage(`{}`)},
						}},
					},
				}, nil
			}

			var sawHint bool
			for _, m := range req.Messages {
				if m.Text() == "also check edge case X" {
					sawHint = true
				}
			}
			require.True(t, sawHint)

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "checked X too"),
			}, nil
		},
	}

	sess, err := NewSession(Config{
		Provider: prov,
		Tools:    tool.NewRegistry(workTool),
	})
	require.NoError(t, err)

	go func() {
		<-toolRunning
		sess.Steer(core.NewTextMessage(core.RoleUser, "also check edge case X"))
		time.Sleep(10 * time.Millisecond)
		close(releaseTool)
	}()

	res, err := sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "start"))
	require.NoError(t, err)
	require.Equal(t, "checked X too", res.FinalMessage.Text())
}

func TestAfterModelSeesAppendedAssistantMessage(t *testing.T) {
	prov := &mockProvider{
		handler: func(_ context.Context, _ int, _ core.ModelRequest) (*core.ModelResponse, error) {
			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "final reply"),
			}, nil
		},
	}

	var (
		sess         *Session
		savedHistory []core.Message
		err          error
	)

	sess, err = NewSession(Config{
		Provider: prov,
		Middleware: []Middleware{
			Hooks{
				OnAfterModel: func(_ context.Context, _ *ModelCallContext) error {
					savedHistory = sess.History()

					return nil
				},
			},
		},
	})
	require.NoError(t, err)

	_, err = sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "hello"))
	require.NoError(t, err)
	require.Len(t, savedHistory, 2)
	require.Equal(t, core.RoleAssistant, savedHistory[1].Role)
	require.Equal(t, "final reply", savedHistory[1].Text())
}

func TestSessionTrySteer(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	prov := &mockProvider{
		handler: func(_ context.Context, call int, req core.ModelRequest) (*core.ModelResponse, error) {
			if call == 1 {
				started <- struct{}{}
				<-release

				return &core.ModelResponse{
					Message: core.NewTextMessage(core.RoleAssistant, "first"),
				}, nil
			}
			last := req.Messages[len(req.Messages)-1]

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "steered: "+last.Text()),
			}, nil
		},
	}

	sess, err := NewSession(Config{Provider: prov})
	require.NoError(t, err)

	// Idle session must reject TrySteer.
	require.False(t, sess.TrySteer(core.NewTextMessage(core.RoleUser, "too early"), false))

	done := make(chan *TurnResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, runErr := sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "start"))
		if runErr != nil {
			errCh <- runErr

			return
		}
		done <- res
	}()

	<-started
	require.True(t, sess.TrySteer(core.NewTextMessage(core.RoleUser, "extra"), false))
	close(release)

	select {
	case runErr := <-errCh:
		require.NoError(t, runErr)
	case res := <-done:
		require.Equal(t, "steered: extra", res.FinalMessage.Text())
	}

	// Once idle again, TrySteer returns false.
	require.False(t, sess.TrySteer(core.NewTextMessage(core.RoleUser, "too late"), false))
}
