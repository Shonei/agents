# Known Issues & Investigations

## Open

### 1. Vertex AI: Missing thought signature on function call
- **Symptom:** Vertex AI returns an error about a missing thought signature on a function call.
- **Likely area:** `pkg/provider/gemini/` (thought signature preservation across multi-turn function calls, or interaction with server tools like `google_search`).
- **Status:** Needs investigation.

### 2. TUI: Cannot select and copy text
- **Symptom:** Text cannot be highlighted/selected and copied directly in the Bubble Tea TUI.
- **Likely area:** `pkg/tui/` (terminal mouse mode / `WithMouseCellMotion` capturing mouse events instead of allowing native terminal selection, or missing copy/toggle-mouse support).
- **Status:** Needs investigation.
