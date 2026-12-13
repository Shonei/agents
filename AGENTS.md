# AI Agent Instructions (AGENTS.md)

Context and development guidelines for AI coding assistants working on the `agents` (v2) repository.

## Project Overview

`agents` is a pure-Go AI agent SDK and interactive Bubble Tea TUI CLI. It supports pluggable event-driven agent loops, mid-loop interruption and steering, sequential tool calling, async multi-subagent orchestration with mailboxes, progressive-disclosure skills, smart `auto`-mode bash safety classification, and per-directory file-based session persistence.

## Tech Stack

- **Language**: Go (1.26+)
- **CLI**: Cobra (`github.com/spf13/cobra`)
- **TUI**: Bubble Tea (`bubbletea`), Bubbles (`bubbles`), Lipgloss (`lipgloss`), Glamour (`glamour`)
- **Storage**: Pure file-based JSON/JSONL (`pkg/store`) — no database or CGO dependencies.

## Repository Structure

- `main.go`, `cmd/`: Cobra CLI entrypoints (`root.go`, `session_builder.go`, `sessions.go`, `skills.go`).
- `pkg/core/`: Domain types (`Message`, `ContentBlock`, `Usage`, `Event`, `EventSink`).
- `pkg/provider/`: Context-aware streaming `Provider` interface + `gemini/` and `openrouter/` adapters.
- `pkg/tool/`: `Tool` interface, `Registry`, parallel `Executor`, `ApprovalGate`, plus `builtin/` and `github/` toolsets.
- `pkg/skill/`: Skill parser, `Registry`, pluggable sources (`DirSource`, `FSSource`, `MemorySource`), and `load_skill` / `read_skill_file` tools.
- `pkg/runtime/`: Core `Session` loop with `Steer`, `Interrupt`, `Resume`, `InterruptAndSteer`, `Stop`, and `Middleware` hooks.
- `pkg/subagent/`: Async `Manager`, goroutine workers with mailboxes, and orchestrator tools.
- `pkg/middleware/`: Auto-compaction, token budget, and `JSONLSink`.
- `pkg/approval/`: Live-switchable `ask` / `auto` (LLM bash safety classifier) / `allow-all` gate.
- `pkg/store/`: Per-directory `FileStore` (`~/agents/projects/<slug>/sessions/<id>/`) and `MemoryStore`.
- `pkg/config/`: YAML config loader (`~/agents/config.yaml` + `.agents.yaml` overlay).
- `pkg/tui/`: Bubble Tea TUI, Glamour markdown renderer, and SDK `Bridge`.
- `examples/`: Example v2 config (`config.yaml`) and SDK usage (`v2_sdk/main.go`).

## Development Workflow

Always run these checks before considering a task complete:

- **Build**: `make build` (outputs `bin/agents`)
- **Test**: `make test` (`go test -race ./...`)
- **Lint**: `make lint`
- **Lint & Fix**: `make lint-fix`

## Coding Standards

1. **Strict Linting**: Configured in `.golangci.yaml` (`gosec`, `nlreturn`, `gci`, `gofumpt`).
   - Imports must be grouped: standard library, third-party, local (`github.com/Shonei/agents`).
   - Leave a blank line before `return` statements (`nlreturn`).
   - Always run `make lint-fix` and `make lint` after editing Go files.
2. **Context & Concurrency**: Pass `context.Context` through all provider, tool, and runtime calls so interruption and cancellation always propagate cleanly. Always verify concurrency changes with `go test -race ./...`.
3. **Security**: Never hardcode API keys or tokens in the codebase. Guard file reads/writes against path traversal.
4. **SDK Purity**: Keep `pkg/core`, `pkg/runtime`, `pkg/tool`, `pkg/skill`, `pkg/subagent`, and `pkg/provider` free of CLI/TUI dependencies so they can be embedded in HTTP/SSE APIs or other Go services.
