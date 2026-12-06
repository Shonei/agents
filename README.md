# Agents v2

A modular Go AI agent SDK and interactive Bubble Tea TUI CLI.

## Highlights

- **Pluggable Event-Driven SDK (`pkg/runtime`, `pkg/core`)** — decoupled from terminal I/O so the exact same `Session` runtime can power a CLI, a TUI, or an HTTP/SSE/WebSocket API.
- **Interrupt & Steer Mid-Loop** — `Ctrl+C` cleanly pauses a running agent (preserving `tool_use`/`tool_result` history invariants), `Enter` while running injects steering context at the next safe checkpoint, and `Alt+Enter` interrupts and redirects immediately.
- **Async Subagent Orchestration (`pkg/subagent`)** — an orchestrator can spawn multiple concurrent SDK subagents in background goroutines, send follow-up/steering messages via mailboxes, wait on any or all workers, and stop them individually or together.
- **First-Class Skills (`pkg/skill`)** — progressive-disclosure `<skills>` catalog, `always_on` rules, pluggable sources (local `.skills/` & `skills/`, global `~/agents/skills`, `fs.FS`, in-memory), and built-in `load_skill` / `read_skill_file` tools.
- **Smart Approval Modes (`pkg/approval`)** — cycle live between `ASK`, `AUTO`, and `ALLOW-ALL` (`Shift+Tab`). In `AUTO` mode, `bash` commands are evaluated by a fast safety-classifier LLM; safe commands auto-approve and unsafe/ambiguous commands escalate to an interactive prompt with the classifier's reason.
- **Per-Directory File Storage (`pkg/store`)** — zero-DB, file-based session storage under `~/agents/projects/<dir-slug>/sessions/<session-id>/{meta.json, history.json, events.jsonl}` for instant per-project session resume.
- **Interactive Bubble Tea TUI (`pkg/tui`)** — Glamour markdown rendering, live streaming, inline approval prompts, session picker (`Ctrl+O`), live agent switching (`/agent`), and slash-command autocomplete (`Tab`).

## Quick Start

```bash
make build
./bin/agents                           # start TUI in current directory
./bin/agents --agent pr-reviewer       # start with a specific agent profile
./bin/agents --resume latest           # resume most recent session in current dir
./bin/agents --mode ask                # override approval mode (ask | auto | allow-all)
./bin/agents sessions                  # list sessions for current dir (--all for all dirs)
./bin/agents skills                    # list discovered local + global skills
```

## TUI Keybindings & Slash Commands

| Shortcut / Command | Action |
|---|---|
| `Enter` | Send message / steer running agent / resume paused agent |
| `Alt+Enter` | Interrupt current step & steer immediately |
| `Ctrl+C` | Interrupt & pause running loop (or quit when idle/paused) |
| `Shift+Tab` | Cycle approval mode (`ASK` → `AUTO` → `ALLOW-ALL`) |
| `Ctrl+O` | Open session picker for current directory |
| `Ctrl+T` | Toggle thinking blocks |
| `Tab` | Autocomplete `/` commands and `/agent <name>` |
| `/agent [name]` | Open agent picker or switch directly to a configured agent |
| `/sessions` | Browse and resume sessions for the current directory |
| `/new` | Start a fresh session |
| `/mode <mode>` | Switch approval mode (`ask`, `auto`, `allow-all`) |
| `/subagents` | List active subagents and their status |
| `/skills` | List discovered skills |
| `/clear` / `/help` / `/quit` | Clear viewport / show help / exit |

## Configuration

Configuration is loaded from `~/agents/config.yaml` with an optional repo-local `.agents.yaml` override. See [examples/config.yaml](examples/config.yaml) for a full example.

Set `GEMINI_API_KEY` or `OPENROUTER_API_KEY` (or configure keys under `providers:` in `config.yaml`).

## Repository Structure

```text
cmd/                    # Cobra CLI commands (root, sessions, skills)
pkg/
├── core/               # Domain types: Message, ContentBlock, Event, EventSink
├── provider/           # Context-aware streaming Provider interface
│   ├── gemini/         # Gemini API adapter (Generate + SSE Stream)
│   └── openrouter/     # OpenRouter API adapter (Generate + SSE Stream)
├── tool/               # Tool interface, Registry, parallel Executor, ApprovalGate
│   ├── builtin/        # Filesystem tools, persistent bash, time
│   └── github/         # Optional GitHub PR review & checkout tools
├── skill/              # Pluggable skill sources, Registry, load_skill tools
├── runtime/            # Core interruptible/steerable Session loop & Middleware
├── subagent/           # Async Manager, mailboxes, and orchestrator tools
├── middleware/         # Context compaction, token budget, JSONL sink
├── approval/           # Ask / Auto (LLM safety classifier) / Allow-All gate
├── store/              # Per-directory FileStore & MemoryStore
├── config/             # YAML config loader & provider factory
└── tui/                # Bubble Tea + Glamour interactive TUI
examples/
├── config.yaml         # Example v2 config
└── v2_sdk/main.go      # Embedding the v2 SDK directly in Go
```

## Development

```bash
make build      # builds bin/agents
make test       # runs go test -race ./...
make lint       # runs golangci-lint
make lint-fix   # auto-fixes formatting & lint issues
```
