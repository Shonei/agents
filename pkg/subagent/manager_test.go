package subagent

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/runtime"
	"github.com/Shonei/agents/pkg/tool"
)

type stubProvider struct {
	fn func(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error)
}

func (s *stubProvider) Name() string  { return "stub" }
func (s *stubProvider) Model() string { return "stub-1" }

func (s *stubProvider) Generate(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	return s.fn(ctx, req)
}

func (s *stubProvider) Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error) {
	return provider.StreamFromGenerate(ctx, func(c context.Context) (*core.ModelResponse, error) {
		return s.fn(c, req)
	}), nil
}

func TestSubagentSpawnCommunicateAndStop(t *testing.T) {
	workerProv := &stubProvider{
		fn: func(_ context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
			last := req.Messages[len(req.Messages)-1].Text()

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "worker processed: "+last),
			}, nil
		},
	}

	sink := core.NewChanSink(128)
	mgr := NewManager(ManagerConfig{
		ParentSessionID: "orch_1",
		DefaultProvider: workerProv,
		Sink:            sink,
	})
	defer mgr.StopAll()

	// Spawn two concurrent workers.
	h1, err := mgr.Spawn(context.Background(), SpawnSpec{Role: "researcher", Prompt: "task A"})
	require.NoError(t, err)
	h2, err := mgr.Spawn(context.Background(), SpawnSpec{Role: "reviewer", Prompt: "task B"})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Receive both initial replies.
	m1, err := mgr.Wait(ctx, h1.ID)
	require.NoError(t, err)
	require.Equal(t, "worker processed: task A", m1.Content)

	m2, err := mgr.Wait(ctx, h2.ID)
	require.NoError(t, err)
	require.Equal(t, "worker processed: task B", m2.Content)

	// Send a follow-up message to worker 1 (it stays alive in StatusWaiting).
	require.NoError(t, mgr.Send(h1.ID, "follow-up A2", false))
	m3, err := mgr.Wait(ctx, h1.ID)
	require.NoError(t, err)
	require.Equal(t, "worker processed: follow-up A2", m3.Content)

	// Stop worker 1 explicitly and verify status.
	require.NoError(t, mgr.Stop(h1.ID))
	got, ok := mgr.Get(h1.ID)
	require.True(t, ok)
	require.Equal(t, StatusStopped, got.Status)
}

func TestOrchestratorSessionDrivesSubagentsViaTools(t *testing.T) {
	workerProv := &stubProvider{
		fn: func(_ context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
			last := req.Messages[len(req.Messages)-1].Text()

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "result("+last+")"),
			}, nil
		},
	}

	mgr := NewManager(ManagerConfig{
		ParentSessionID: "orch_main",
		DefaultProvider: workerProv,
	})
	defer mgr.StopAll()

	orchTools := tool.NewRegistry()
	RegisterOrchestratorTools(orchTools, mgr)

	var (
		mu   sync.Mutex
		step int
	)

	orchProv := &stubProvider{
		fn: func(_ context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
			mu.Lock()
			step++
			s := step
			mu.Unlock()

			switch s {
			case 1:
				// Spawn 2 subagents in parallel in a single turn.
				return &core.ModelResponse{
					Message: core.Message{
						Role: core.RoleAssistant,
						Blocks: []core.ContentBlock{
							{
								Type: core.ContentTypeToolUse,
								ToolUse: &core.ToolUseBlock{
									ID:    "t1",
									Name:  ToolSpawnSubagent,
									Input: json.RawMessage(`{"role":"w1","prompt":"part1"}`),
								},
							},
							{
								Type: core.ContentTypeToolUse,
								ToolUse: &core.ToolUseBlock{
									ID:    "t2",
									Name:  ToolSpawnSubagent,
									Input: json.RawMessage(`{"role":"w2","prompt":"part2"}`),
								},
							},
						},
					},
				}, nil
			case 2:
				// Wait for all spawned subagents to finish.
				return &core.ModelResponse{
					Message: core.Message{
						Role: core.RoleAssistant,
						Blocks: []core.ContentBlock{{
							Type: core.ContentTypeToolUse,
							ToolUse: &core.ToolUseBlock{
								ID:    "t3",
								Name:  ToolWaitSubagents,
								Input: json.RawMessage(`{"mode":"all"}`),
							},
						}},
					},
				}, nil
			default:
				// Verify we received both workers' results in tool_result.
				var combined string
				for _, m := range req.Messages {
					for _, b := range m.Blocks {
						if b.Type == core.ContentTypeToolResult && b.ToolResult != nil {
							combined += b.ToolResult.Content
						}
					}
				}
				require.True(t, strings.Contains(combined, "result(part1)"))
				require.True(t, strings.Contains(combined, "result(part2)"))

				return &core.ModelResponse{
					Message: core.NewTextMessage(core.RoleAssistant, "orchestration complete"),
				}, nil
			}
		},
	}

	orch, err := runtime.NewSession(runtime.Config{
		ID:       "orch_main",
		Provider: orchProv,
		Tools:    orchTools,
	})
	require.NoError(t, err)

	res, err := orch.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "run both parts"))
	require.NoError(t, err)
	require.Equal(t, "orchestration complete", res.FinalMessage.Text())
}

func TestSubagentProfileMiddlewareAndWaitOnStopped(t *testing.T) {
	workerProv := &stubProvider{
		fn: func(_ context.Context, _ core.ModelRequest) (*core.ModelResponse, error) {
			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "done"),
			}, nil
		},
	}

	var (
		mu       sync.Mutex
		mwCalled bool
	)

	mgr := NewManager(ManagerConfig{
		ParentSessionID: "orch_mw",
		DefaultProvider: workerProv,
	})
	defer mgr.StopAll()

	mgr.RegisterProfile(Profile{
		Name: "audited",
		Middleware: []runtime.Middleware{
			runtime.Hooks{
				OnBeforeModel: func(_ context.Context, _ *runtime.ModelCallContext) error {
					mu.Lock()
					mwCalled = true
					mu.Unlock()

					return nil
				},
			},
		},
	})

	keepAlive := false
	h, err := mgr.Spawn(context.Background(), SpawnSpec{
		Profile:   "audited",
		Prompt:    "check",
		KeepAlive: &keepAlive,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	msg, err := mgr.Wait(ctx, h.ID)
	require.NoError(t, err)
	require.Equal(t, "done", msg.Content)

	mu.Lock()
	require.True(t, mwCalled, "profile middleware must run on spawned subagent")
	mu.Unlock()

	// Once the non-keepAlive worker has completed and inbox is drained, Wait must
	// return ErrSubagentStopped instead of blocking until ctx timeout.
	_, err = mgr.Wait(ctx, h.ID)
	require.ErrorIs(t, err, ErrSubagentStopped)
}

func TestDrainInboxForRespectsActiveWaiters(t *testing.T) {
	release := make(chan struct{})
	workerProv := &stubProvider{
		fn: func(_ context.Context, _ core.ModelRequest) (*core.ModelResponse, error) {
			<-release

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "background result"),
			}, nil
		},
	}

	mgr := NewManager(ManagerConfig{
		ParentSessionID: "orch_drain",
		DefaultProvider: workerProv,
	})
	defer mgr.StopAll()

	keepAlive := false
	h, err := mgr.Spawn(context.Background(), SpawnSpec{
		Role:      "explorer",
		Prompt:    "scan",
		KeepAlive: &keepAlive,
	})
	require.NoError(t, err)

	// Let worker finish with no active Wait/WaitAll.
	close(release)
	require.Eventually(t, func() bool {
		cur, ok := mgr.Get(h.ID)

		return ok && cur.Status == StatusCompleted
	}, 2*time.Second, 10*time.Millisecond)

	msgs := mgr.DrainInboxFor(h.ID)
	require.Len(t, msgs, 1)
	require.Equal(t, "background result", msgs[0].Content)

	// Subsequent drain is empty (no double delivery).
	require.Empty(t, mgr.DrainInboxFor(h.ID))
}
