package tui

import (
	"context"
	"sync"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

type sdkEventMsg struct {
	ev core.Event
}

type approvalPromptMsg struct {
	ctx     context.Context
	req     tool.ApprovalRequest
	replyCh chan tool.ApprovalDecision
}

type turnFinishedMsg struct {
	err error
}

// Bridge connects runtime.Session's EventSink and ApprovalGate to a running tea.Program.
type Bridge struct {
	mu   sync.RWMutex
	prog *tea.Program
}

// NewBridge creates an unattached Bridge. Call Attach once tea.NewProgram is created.
func NewBridge() *Bridge {
	return &Bridge{}
}

// Attach binds the Bubble Tea program to receive SDK events and approval prompts.
func (b *Bridge) Attach(p *tea.Program) {
	b.mu.Lock()
	b.prog = p
	b.mu.Unlock()
}

// Emit implements core.EventSink.
func (b *Bridge) Emit(_ context.Context, ev core.Event) {
	b.mu.RLock()
	p := b.prog
	b.mu.RUnlock()
	if p != nil {
		p.Send(sdkEventMsg{ev: ev})
	}
}

// Approve implements tool.ApprovalGate by displaying an interactive prompt in the TUI.
func (b *Bridge) Approve(ctx context.Context, req tool.ApprovalRequest) (tool.ApprovalDecision, error) {
	if err := ctx.Err(); err != nil {
		return tool.ApprovalAbort, err
	}

	b.mu.RLock()
	p := b.prog
	b.mu.RUnlock()
	if p == nil {
		return tool.ApprovalDeny, nil
	}

	replyCh := make(chan tool.ApprovalDecision, 1)
	p.Send(approvalPromptMsg{ctx: ctx, req: req, replyCh: replyCh})

	select {
	case dec := <-replyCh:
		return dec, nil
	case <-ctx.Done():
		return tool.ApprovalAbort, ctx.Err()
	}
}
