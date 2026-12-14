package subagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/runtime"
	"github.com/Shonei/agents/pkg/skill"
	"github.com/Shonei/agents/pkg/tool"
)

// Status represents the live lifecycle state of a managed subagent.
type Status string

const (
	StatusRunning   Status = "running"
	StatusWaiting   Status = "waiting"
	StatusPaused    Status = "paused"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusStopped   Status = "stopped"
)

var (
	ErrSubagentNotFound = errors.New("subagent not found")
	ErrSubagentStopped  = errors.New("subagent is stopped")
	ErrProfileNotFound  = errors.New("subagent profile not found")
	ErrNoProvider       = errors.New("subagent requires a provider (directly or via profile/default)")
)

// Profile defines a reusable subagent blueprint (role, provider, prompt, tools, skills).
type Profile struct {
	Name         string
	Description  string
	Provider     provider.Provider
	SystemPrompt string
	Tools        *tool.Registry
	ServerTools  []core.ServerTool
	Skills       *skill.Registry
	Approval     tool.ApprovalGate
	WorkDir      string
	MaxSteps     int
	Middleware   []runtime.Middleware
}

// SpawnSpec configures a single subagent instance to start.
type SpawnSpec struct {
	ID           string
	Profile      string
	Role         string
	Prompt       string
	SystemPrompt string
	Provider     provider.Provider
	Tools        *tool.Registry
	ServerTools  []core.ServerTool
	Skills       *skill.Registry
	Approval     tool.ApprovalGate
	WorkDir      string
	MaxSteps     int
	Middleware   []runtime.Middleware
	// KeepAlive keeps the subagent alive in StatusWaiting after completing a turn
	// so the orchestrator can send follow-up messages. Defaults to true when nil.
	KeepAlive *bool
}

// Message is a mailbox message exchanged between an orchestrator and a subagent.
type Message struct {
	From      string    `json:"from"`
	Role      string    `json:"role,omitempty"`
	To        string    `json:"to"`
	Content   string    `json:"content"`
	IsError   bool      `json:"is_error,omitempty"`
	Final     bool      `json:"final,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// Handle is a point-in-time snapshot of a managed subagent's state.
type Handle struct {
	ID        string    `json:"id"`
	Role      string    `json:"role"`
	Profile   string    `json:"profile,omitempty"`
	Status    Status    `json:"status"`
	LastReply string    `json:"last_reply,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ManagerConfig configures a subagent Manager.
type ManagerConfig struct {
	ParentSessionID   string
	DefaultProvider   provider.Provider
	DefaultTools      *tool.Registry
	DefaultSkills     *skill.Registry
	DefaultApproval   tool.ApprovalGate
	DefaultWorkDir    string
	DefaultMiddleware []runtime.Middleware
	Sink              core.EventSink
}

type worker struct {
	id        string
	role      string
	profile   string
	keepAlive bool
	session   *runtime.Session
	cancel    context.CancelFunc
	inbox     chan string
	done      chan struct{}

	mu        sync.Mutex
	status    Status
	lastReply string
	lastError string
	createdAt time.Time
	updatedAt time.Time
}

func (w *worker) snapshot() Handle {
	w.mu.Lock()
	defer w.mu.Unlock()

	return Handle{
		ID:        w.id,
		Role:      w.role,
		Profile:   w.profile,
		Status:    w.status,
		LastReply: w.lastReply,
		LastError: w.lastError,
		CreatedAt: w.createdAt,
		UpdatedAt: w.updatedAt,
	}
}

// Manager orchestrates spawning, messaging, waiting on, and stopping multiple
// concurrent SDK subagents.
type Manager struct {
	parentID          string
	defaultProvider   provider.Provider
	defaultTools      *tool.Registry
	defaultSkills     *skill.Registry
	defaultApproval   tool.ApprovalGate
	defaultWorkDir    string
	defaultMiddleware []runtime.Middleware
	sink              core.EventSink

	rootCtx    context.Context
	rootCancel context.CancelFunc

	mu            sync.Mutex
	profiles      map[string]Profile
	workers       map[string]*worker
	parentInbox   []Message
	activeWaiters int
	notifyCh      chan struct{}
}

// NewManager creates a new subagent Manager.
func NewManager(cfg ManagerConfig) *Manager {
	sink := cfg.Sink
	if sink == nil {
		sink = core.NoopSink{}
	}

	rCtx, rCancel := context.WithCancel(context.Background())

	return &Manager{
		parentID:          cfg.ParentSessionID,
		defaultProvider:   cfg.DefaultProvider,
		defaultTools:      cfg.DefaultTools,
		defaultSkills:     cfg.DefaultSkills,
		defaultApproval:   cfg.DefaultApproval,
		defaultWorkDir:    cfg.DefaultWorkDir,
		defaultMiddleware: append([]runtime.Middleware(nil), cfg.DefaultMiddleware...),
		sink:              sink,
		rootCtx:           rCtx,
		rootCancel:        rCancel,
		profiles:          make(map[string]Profile),
		workers:           make(map[string]*worker),
		notifyCh:          make(chan struct{}),
	}
}

// RegisterProfile registers a reusable subagent profile.
func (m *Manager) RegisterProfile(p Profile) {
	if p.Name == "" {
		return
	}

	m.mu.Lock()
	m.profiles[p.Name] = p
	m.mu.Unlock()
}

// Profiles returns all registered profiles sorted by name.
func (m *Manager) Profiles() []Profile {
	m.mu.Lock()
	out := make([]Profile, 0, len(m.profiles))
	for _, p := range m.profiles {
		out = append(out, p)
	}
	m.mu.Unlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})

	return out
}

// Spawn creates a new SDK runtime.Session for the subagent, starts it in a
// background goroutine, and returns its Handle immediately.
func (m *Manager) Spawn(_ context.Context, spec SpawnSpec) (Handle, error) {
	resolved, err := m.resolveSpec(spec)
	if err != nil {
		return Handle{}, err
	}

	id := resolved.ID
	if id == "" {
		id = generateID("sub")
	}

	role := resolved.Role
	if role == "" {
		if resolved.Profile != "" {
			role = resolved.Profile
		} else {
			role = "worker"
		}
	}

	keepAlive := true
	if resolved.KeepAlive != nil {
		keepAlive = *resolved.KeepAlive
	}

	// Build a child tool registry with message_parent automatically available.
	var childTools *tool.Registry
	if resolved.Tools != nil {
		childTools = resolved.Tools.Clone()
	} else {
		childTools = tool.NewRegistry()
	}
	childTools.Register(m.newMessageParentTool(id, role))

	// Forward child runtime events to the parent sink wrapped in EventSubagentEvent.
	childSink := core.EventSinkFunc(func(ctx context.Context, ev core.Event) {
		evCopy := ev
		m.emit(ctx, core.Event{
			Type:         core.EventSubagentEvent,
			SubagentID:   id,
			SubagentRole: role,
			Inner:        &evCopy,
		})
	})

	sess, err := runtime.NewSession(runtime.Config{
		ID:           id,
		Provider:     resolved.Provider,
		SystemPrompt: resolved.SystemPrompt,
		Tools:        childTools,
		ServerTools:  resolved.ServerTools,
		Skills:       resolved.Skills,
		Sink:         childSink,
		Approval:     resolved.Approval,
		WorkDir:      resolved.WorkDir,
		MaxSteps:     resolved.MaxSteps,
		Middleware:   resolved.Middleware,
	})
	if err != nil {
		return Handle{}, fmt.Errorf("create subagent session: %w", err)
	}

	wCtx, wCancel := context.WithCancel(m.rootCtx)
	now := time.Now().UTC()
	w := &worker{
		id:        id,
		role:      role,
		profile:   resolved.Profile,
		keepAlive: keepAlive,
		session:   sess,
		cancel:    wCancel,
		inbox:     make(chan string, 16),
		done:      make(chan struct{}),
		status:    StatusRunning,
		createdAt: now,
		updatedAt: now,
	}

	m.mu.Lock()
	m.workers[id] = w
	m.mu.Unlock()

	m.emit(m.rootCtx, core.Event{
		Type:          core.EventSubagentSpawned,
		SubagentID:    id,
		SubagentRole:  role,
		SubagentState: string(StatusRunning),
		Text:          resolved.Prompt,
	})

	go m.runWorker(wCtx, w, resolved.Prompt)

	return w.snapshot(), nil
}

// Send delivers a message from the orchestrator to a running or waiting subagent.
// If the subagent is currently running:
//   - interrupt == false: steers it at the next safe checkpoint.
//   - interrupt == true: immediately interrupts the current step and redirects it.
//
// If the subagent is waiting, the message wakes it up for a new turn.
func (m *Manager) Send(id, content string, interrupt bool) error {
	m.mu.Lock()
	w, ok := m.workers[id]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrSubagentNotFound, id)
	}

	w.mu.Lock()
	st := w.status
	w.mu.Unlock()

	switch st {
	case StatusStopped, StatusCompleted, StatusFailed:
		return fmt.Errorf("%w: %s (status=%s)", ErrSubagentStopped, id, st)
	case StatusRunning:
		msg := core.NewTextMessage(core.RoleUser, content)
		if w.session.TrySteer(msg, interrupt) {
			return nil
		}
		// Worker finished its turn right before TrySteer; re-check status and
		// deliver to inbox if it transitioned to waiting/paused.
		w.mu.Lock()
		st = w.status
		w.mu.Unlock()
		if st == StatusStopped || st == StatusCompleted || st == StatusFailed {
			return fmt.Errorf("%w: %s (status=%s)", ErrSubagentStopped, id, st)
		}
		select {
		case w.inbox <- content:
			return nil
		default:
			return fmt.Errorf("subagent %s inbox is full", id)
		}
	case StatusWaiting, StatusPaused:
		select {
		case w.inbox <- content:
			return nil
		default:
			return fmt.Errorf("subagent %s inbox is full", id)
		}
	default:
		return fmt.Errorf("subagent %s cannot accept messages in state %s", id, st)
	}
}

// Stop cancels a specific subagent and waits for its goroutine to exit.
func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	w, ok := m.workers[id]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrSubagentNotFound, id)
	}

	w.session.Stop()
	w.cancel()
	<-w.done

	return nil
}

// StopAll cancels every managed subagent and waits for all goroutines to exit.
func (m *Manager) StopAll() {
	m.mu.Lock()
	workers := make([]*worker, 0, len(m.workers))
	for _, w := range m.workers {
		workers = append(workers, w)
	}
	m.mu.Unlock()

	for _, w := range workers {
		w.session.Stop()
		w.cancel()
	}

	m.rootCancel()

	for _, w := range workers {
		<-w.done
	}
}

// Get returns the current Handle snapshot for a subagent.
func (m *Manager) Get(id string) (Handle, bool) {
	m.mu.Lock()
	w, ok := m.workers[id]
	m.mu.Unlock()
	if !ok {
		return Handle{}, false
	}

	return w.snapshot(), true
}

// List returns snapshots of all managed subagents sorted by creation time then ID.
func (m *Manager) List() []Handle {
	m.mu.Lock()
	out := make([]Handle, 0, len(m.workers))
	for _, w := range m.workers {
		out = append(out, w.snapshot())
	}
	m.mu.Unlock()

	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}

		return out[i].ID < out[j].ID
	})

	return out
}

// Wait blocks until a message arrives in the parent inbox from any of the given
// subagent IDs (or any subagent when ids is empty), until no matching subagents
// remain active, or until ctx is cancelled.
func (m *Manager) Wait(ctx context.Context, ids ...string) (Message, error) {
	m.mu.Lock()
	m.activeWaiters++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.activeWaiters--
		m.mu.Unlock()
	}()

	filter := make(map[string]bool, len(ids))
	for _, id := range ids {
		filter[id] = true
	}

	for {
		msg, ok, hasActive, notify := m.pollInbox(filter)
		if ok {
			return msg, nil
		}
		if !hasActive {
			return Message{}, ErrSubagentStopped
		}

		select {
		case <-ctx.Done():
			return Message{}, ctx.Err()
		case <-notify:
		}
	}
}

// WaitAll blocks until every specified subagent (or all subagents when ids is
// empty) is no longer in StatusRunning.
func (m *Manager) WaitAll(ctx context.Context, ids ...string) ([]Handle, error) {
	m.mu.Lock()
	m.activeWaiters++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.activeWaiters--
		m.mu.Unlock()
	}()

	for {
		handles, allSettled, notify := m.checkSettled(ids)
		if allSettled {
			m.drainInboxForHandles(handles)

			return handles, nil
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-notify:
		}
	}
}

// DrainInboxFor atomically pops and returns all queued parent-inbox messages
// from the given subagent ID, unless a Wait/WaitAll caller is currently active.
// This lets an orchestrator auto-wake on subagent completion without double-
// delivering messages that an explicit wait_subagents call is consuming.
func (m *Manager) DrainInboxFor(id string) []Message {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.activeWaiters > 0 {
		return nil
	}

	var (
		matched []Message
		kept    []Message
	)
	for _, msg := range m.parentInbox {
		if msg.From == id {
			matched = append(matched, msg)
		} else {
			kept = append(kept, msg)
		}
	}
	m.parentInbox = kept

	return matched
}

func (m *Manager) drainInboxForHandles(handles []Handle) {
	if len(handles) == 0 {
		return
	}

	settledIDs := make(map[string]bool, len(handles))
	for _, h := range handles {
		settledIDs[h.ID] = true
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	kept := m.parentInbox[:0]
	for _, msg := range m.parentInbox {
		if !settledIDs[msg.From] {
			kept = append(kept, msg)
		}
	}
	m.parentInbox = kept
}

func (m *Manager) runWorker(ctx context.Context, w *worker, initialPrompt string) {
	defer close(w.done)

	currentPrompt := initialPrompt

	for {
		m.setWorkerStatus(w, StatusRunning, "", "")

		var (
			res *runtime.TurnResult
			err error
		)

		if w.session.State() == runtime.StatePaused {
			extra := core.NewTextMessage(core.RoleUser, currentPrompt)
			res, err = w.session.Resume(ctx, &extra)
		} else {
			res, err = w.session.RunTurn(ctx, core.NewTextMessage(core.RoleUser, currentPrompt))
		}

		if err != nil {
			if ctx.Err() != nil || errors.Is(err, runtime.ErrSessionStopped) {
				m.setWorkerStatus(w, StatusStopped, "", "")
				m.emit(m.rootCtx, core.Event{
					Type:          core.EventSubagentStopped,
					SubagentID:    w.id,
					SubagentRole:  w.role,
					SubagentState: string(StatusStopped),
				})
				m.signalNotify()

				return
			}

			m.pushParentInbox(Message{
				From:      w.id,
				Role:      w.role,
				To:        m.parentID,
				Content:   fmt.Sprintf("subagent failed: %v", err),
				IsError:   true,
				Final:     true,
				Timestamp: time.Now().UTC(),
			})
			m.setWorkerStatus(w, StatusFailed, "", err.Error())

			return
		}

		if res != nil && res.State == runtime.StatePaused {
			m.setWorkerStatus(w, StatusPaused, "", "")
		} else {
			reply := ""
			if res != nil && res.FinalMessage != nil {
				reply = res.FinalMessage.Text()
			}

			nextStatus := StatusCompleted
			if w.keepAlive {
				nextStatus = StatusWaiting
			}

			m.pushParentInbox(Message{
				From:      w.id,
				Role:      w.role,
				To:        m.parentID,
				Content:   reply,
				Final:     !w.keepAlive,
				Timestamp: time.Now().UTC(),
			})
			m.setWorkerStatus(w, nextStatus, reply, "")

			if !w.keepAlive {
				return
			}
		}

		// Wait for the next follow-up message from the orchestrator or cancellation.
		select {
		case <-ctx.Done():
			m.setWorkerStatus(w, StatusStopped, "", "")
			m.emit(m.rootCtx, core.Event{
				Type:          core.EventSubagentStopped,
				SubagentID:    w.id,
				SubagentRole:  w.role,
				SubagentState: string(StatusStopped),
			})
			m.signalNotify()

			return
		case nextPrompt := <-w.inbox:
			currentPrompt = nextPrompt
		}
	}
}

func (m *Manager) setWorkerStatus(w *worker, st Status, reply, errText string) {
	w.mu.Lock()
	w.status = st
	if reply != "" {
		w.lastReply = reply
	}
	if errText != "" {
		w.lastError = errText
	}
	w.updatedAt = time.Now().UTC()
	w.mu.Unlock()

	text := reply
	if st == StatusFailed && errText != "" {
		text = errText
	}

	m.emit(m.rootCtx, core.Event{
		Type:          core.EventSubagentStateChanged,
		SubagentID:    w.id,
		SubagentRole:  w.role,
		SubagentState: string(st),
		Text:          text,
	})
	m.signalNotify()
}

func (m *Manager) pushParentInbox(msg Message) {
	m.mu.Lock()
	m.parentInbox = append(m.parentInbox, msg)
	m.mu.Unlock()

	m.emit(m.rootCtx, core.Event{
		Type:         core.EventSubagentMessage,
		SubagentID:   msg.From,
		SubagentRole: msg.Role,
		Text:         msg.Content,
	})
	m.signalNotify()
}

func (m *Manager) pollInbox(filter map[string]bool) (Message, bool, bool, <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, msg := range m.parentInbox {
		if len(filter) == 0 || filter[msg.From] {
			m.parentInbox = append(m.parentInbox[:i], m.parentInbox[i+1:]...)

			return msg, true, true, m.notifyCh
		}
	}

	hasActive := false
	for id, w := range m.workers {
		if len(filter) > 0 && !filter[id] {
			continue
		}
		st := w.snapshot().Status
		if st == StatusRunning || st == StatusWaiting || st == StatusPaused {
			hasActive = true

			break
		}
	}

	return Message{}, false, hasActive, m.notifyCh
}

func (m *Manager) checkSettled(ids []string) ([]Handle, bool, <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()

	targets := make([]*worker, 0)
	if len(ids) == 0 {
		for _, w := range m.workers {
			targets = append(targets, w)
		}
	} else {
		for _, id := range ids {
			if w, ok := m.workers[id]; ok {
				targets = append(targets, w)
			}
		}
	}

	handles := make([]Handle, 0, len(targets))
	settled := true
	for _, w := range targets {
		h := w.snapshot()
		handles = append(handles, h)
		if h.Status == StatusRunning {
			settled = false
		}
	}

	return handles, settled, m.notifyCh
}

func (m *Manager) signalNotify() {
	m.mu.Lock()
	close(m.notifyCh)
	m.notifyCh = make(chan struct{})
	m.mu.Unlock()
}

func (m *Manager) resolveSpec(spec SpawnSpec) (SpawnSpec, error) {
	out := spec

	if spec.Profile != "" {
		m.mu.Lock()
		prof, ok := m.profiles[spec.Profile]
		m.mu.Unlock()
		if !ok {
			return SpawnSpec{}, fmt.Errorf("%w: %s", ErrProfileNotFound, spec.Profile)
		}

		if out.Provider == nil {
			out.Provider = prof.Provider
		}
		if out.SystemPrompt == "" {
			out.SystemPrompt = prof.SystemPrompt
		}
		if out.Tools == nil {
			out.Tools = prof.Tools
		}
		if len(out.ServerTools) == 0 {
			out.ServerTools = prof.ServerTools
		}
		if out.Skills == nil {
			out.Skills = prof.Skills
		}
		if out.Approval == nil {
			out.Approval = prof.Approval
		}
		if out.WorkDir == "" {
			out.WorkDir = prof.WorkDir
		}
		if out.MaxSteps == 0 {
			out.MaxSteps = prof.MaxSteps
		}
		if len(out.Middleware) == 0 && len(prof.Middleware) > 0 {
			out.Middleware = append([]runtime.Middleware(nil), prof.Middleware...)
		}
	}

	if out.Provider == nil {
		out.Provider = m.defaultProvider
	}
	if out.Provider == nil {
		return SpawnSpec{}, ErrNoProvider
	}
	if out.Tools == nil {
		out.Tools = m.defaultTools
	}
	if out.Skills == nil {
		out.Skills = m.defaultSkills
	}
	if out.Approval == nil {
		out.Approval = m.defaultApproval
	}
	if out.WorkDir == "" {
		out.WorkDir = m.defaultWorkDir
	}
	if len(out.Middleware) == 0 && len(m.defaultMiddleware) > 0 {
		out.Middleware = append([]runtime.Middleware(nil), m.defaultMiddleware...)
	}

	return out, nil
}

func (m *Manager) newMessageParentTool(subID, role string) tool.Tool {
	type args struct {
		Message string `json:"message"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"message": map[string]any{
				"type":        "string",
				"description": "Progress update, intermediate finding, or question to send to the orchestrator.",
			},
		},
		"required": []string{"message"},
	}

	return tool.NewTypedTool[args](
		"message_parent",
		"Send an intermediate message or progress update to the parent orchestrator without ending your turn.",
		schema,
		func(_ context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			m.pushParentInbox(Message{
				From:      subID,
				Role:      role,
				To:        m.parentID,
				Content:   in.Message,
				Final:     false,
				Timestamp: time.Now().UTC(),
			})

			return core.ToolResult{Content: "message delivered to parent orchestrator"}, nil
		},
	)
}

func (m *Manager) emit(ctx context.Context, ev core.Event) {
	if m.sink == nil {
		return
	}
	ev.SessionID = m.parentID
	ev.Timestamp = time.Now().UTC()
	m.sink.Emit(ctx, ev)
}

func generateID(prefix string) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])

	return fmt.Sprintf("%s_%s", prefix, hex.EncodeToString(buf[:]))
}
