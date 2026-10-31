# Router Agents

A **router agent** is a meta-agent that combines several specialized
sub-agents under one name. Conversations begin on a configured
`default_route` (for example, `assistant`), and each sub-agent is
automatically equipped with a `handoff` tool and descriptions of its
peer routes so it can transfer control directly when a task belongs to
another specialist or when its phase of the work is complete.

The canonical example is an `assistant` / `planner` / `coder` trio:

- Everyday questions stay on `assistant`.
- When the user asks to design or scope a non-trivial change, `assistant`
  hands off to `planner`.
- Once the user approves the plan, `planner` calls `handoff` to transfer
  control to `coder` (with `drop_history: true` and a comprehensive
  briefing) so `coder` starts building immediately in the same turn.

## Configuration

Router agents live in the same `agents:` map as regular agents. The
distinguishing field is `kind: router`.

```yaml
agents:
  planner:
    model: gemini-3.1-pro-preview
    system_prompt: |
      You are the PLAN agent. Help the user scope and design changes
      without touching the codebase.
    tools:
      - name: view_file
      - name: list_dir
      - name: todo

  builder:
    model: gemini-3.1-pro-preview
    system_prompt: |
      You are the BUILD agent. Implement the plan the user has approved.
    tools:
      - name: view_file
      - name: list_dir
      - name: str_replace_editor
      - name: write_to_file
      - name: bash

  dev:
    kind: router
    default_route: planner
    routes:
      - agent: planner
        when: "User is exploring, scoping, or asking 'how should we...'."
      - agent: builder
        when: "User has approved a plan and wants code changes implemented (e.g. 'looks good, let's build it')."
```

You then engage the router as you would any other agent:

```bash
agents engage dev
```

Router agents are currently authored in YAML only. `agents add` does not
yet provide a `--kind=router` shortcut because the router schema is
richer than what a flat flag set can comfortably express.

## Configuration reference

### Top-level fields

| Field           | Required | Description                                              |
|-----------------|----------|----------------------------------------------------------|
| `kind`          | yes      | Must be `router`.                                        |
| `default_route` | yes      | Name of the route sub-agent that starts the conversation.|
| `routes`        | yes      | At least 2 routes pointing to plain (non-router) agents. |

The fields used by plain agents (`model`, `system_prompt`, `tools`, etc.)
are ignored on a router and may be omitted.

### `routes`

Each route binds a name from the `agents:` map to a short natural-language
description shown to peer sub-agents so they know when to hand off to it.

```yaml
routes:
  - agent: planner
    when: "User is exploring, scoping, or asking 'how should we...'."
  - agent: builder
    when: "User has approved a plan and wants code changes implemented."
```

## Runtime behavior

```mermaid
flowchart TD
    user[User turn] --> run[Active sub-agent runs]
    run -->|no handoff tool call| done[Reply printed; waiting for next turn]
    run -->|calls handoff tool| mode{drop_history?}
    mode -->|false| keep["Preserve history + append handoff briefing"]
    mode -->|true| clear["Reset history to handoff briefing"]
    keep --> next[Incoming sub-agent runs immediately in same turn]
    clear --> next
    next --> done
```

Key points:

- **Zero per-turn classifier overhead.** The active sub-agent handles
  each turn directly without a separate classifier call in front of it.
- **Agent-driven `handoff` tool.** Every sub-agent in a router is
  automatically given a `handoff(route, briefing, drop_history)` tool
  and a system-prompt section listing its peer routes.
- **Immediate mid-turn takeover.** When an agent calls `handoff`, its
  turn ends immediately and the target sub-agent runs in the **same**
  user turn (capped at 3 handoffs per turn to prevent loops).
- **Flexible history handling (`drop_history`).**
  - `drop_history: false` (default): keeps the full verbatim conversation
    history and appends the outgoing agent's briefing.
  - `drop_history: true`: clears prior messages and starts the incoming
    agent with a clean context window containing the handoff envelope
    (noting that a prior conversation took place and history was cleared)
    and the outgoing agent's `briefing`.
- **Shared audit session.** A router opens a single audit session for
  the whole chat. All sub-agent messages, tool calls, and handoffs are
  recorded under one `session_id` so the audit-viewer can render them in
  order.

## Audit events

Routers emit a `handoff` event whenever control transfers between sub-agents:

| Event     | Payload fields                                              |
|-----------|-------------------------------------------------------------|
| `handoff` | `from`, `to`, `summary`, `drop_history`, `system_prompt`    |

## Limitations

- **No nested routers.** A route must point at a plain agent.
- **Single CLI invocation.** Sub-agent state (e.g. `plan` and `todo` tools)
  is shared across the router invocation but is not persisted across CLI runs.
- **`agents add` does not author routers.** Edit YAML directly.
