# Persistent Shell Sessions in Unix & Go — Guide & Implementation Plan

This document explains how persistent shell sessions (`bash`, `zsh`, `sh`) work under the hood in Unix and Go, why one-shot command execution breaks stateful agent workflows, and how `agents` implements a stateful, self-cleaning shell session for the `bash` tool.

---

## Part 1: How Persistent Shells Work in Unix & Go

### 1. Why One-Shot Subshells (`bash -c`) Fail for Stateful Workflows

A naive shell tool runs each command as an isolated child process:

```go
cmd := exec.Command("bash", "-c", command)
output, err := cmd.CombinedOutput()
```

Every time `Call()` runs, the OS forks a brand-new `bash` process, runs `command`, and terminates the process. This creates three major limitations:

1. **No state persists between calls**:
   - `cd subproject` changes the working directory of the child process via the `chdir(2)` syscall. As soon as that child exits, the directory change vanishes. The parent `agents` process and subsequent `bash -c` invocations remain in the original directory.
   - `export API_URL=http://localhost:3000`, shell variables, aliases, and shell functions live in the child process's memory space and disappear when the process exits.
2. **Background processes (`bun dev &`) hang `CombinedOutput()`**:
   - `cmd.CombinedOutput()` creates an OS pipe for `stdout`/`stderr` and reads from it **until `EOF`**.
   - In Unix, a pipe only reaches `EOF` when **every** process holding the write end of that file descriptor closes it.
   - When `bash -c "bun dev &"` forks `bun dev`, the child `bun` process inherits the open `stdout`/`stderr` pipe file descriptors. Even though `bash` itself exits immediately after backgrounding `bun`, `bun` keeps the write end of the pipe open—causing `cmd.CombinedOutput()` to block forever.
3. **Orphaned background servers on exit**:
   - Even if output is redirected (`bun dev >/dev/null 2>&1 &`), when the one-shot `bash` parent exits, `bun dev` is orphaned and reparented to `init` / `systemd` (PID 1). Nothing tracks it, and it stays bound to its port even after the agent session ends.

---

### 2. Persistent Shell Architecture: Pipes vs. Pseudo-Terminals (PTY)

Instead of spawning a shell per command, a persistent session spawns **one** long-lived shell process when the agent session starts and keeps its `stdin`, `stdout`, and `stderr` connected across tool calls.

There are two ways to wire I/O between Go and the long-lived shell:

| Aspect | Standard OS Pipes (`os/exec` Pipes) | Pseudo-Terminal (`pty` / `tty`) |
| :--- | :--- | :--- |
| **Mechanism** | Unidirectional kernel pipe buffers (`pipe(2)`) attached to `stdin` and `stdout`/`stderr`. | Kernel terminal driver pair (master/slave PTY) emulating a hardware terminal. |
| **Dependencies** | Pure Go standard library (`os/exec`, `syscall`). | Requires platform-specific `ioctl` / PTY allocation (e.g. `github.com/creack/pty`). |
| **Input Echoing** | **None.** Bytes written to `stdin` are not echoed back to `stdout`. | **Echoes by default.** The kernel line discipline echoes every command sent to `stdin` back onto `stdout` unless disabled with `stty -echo`. |
| **Line Endings** | Raw `\n` (LF). | Translates `\n` to `\r\n` (CRLF) unless raw mode / `stty -onlcr` is configured. |
| **Buffering** | C stdio defaults to block-buffering when `isatty(1) == 0`, though commands finish and flush before the sentinel. | Programs detect `isatty(1) == 1`, enabling line-buffered output and color codes by default. |
| **Job Control** | Works cleanly with `Setpgid: true` and `set +m`. | Interacts with controlling terminal (`TIOCSCTTY`) and foreground process groups. |

**Why we use Standard OS Pipes:**
For an AI agent tool that executes non-interactive CLI commands and background servers (rather than full-screen TUI apps like `vim` or `htop`), standard pipes are simpler, pure-Go, never echo input back into the output stream, and don't mangle `\n` into `\r\n`.

---

### 3. Shell Detection, Working Directory, and Startup Dotfiles

#### A. Detecting the User's Default Shell
Rather than hardcoding `bash`, we inspect the environment:
1. Check `config["shell"]` if explicitly configured on the `bash` tool in `agents.yaml`.
2. Check `$SHELL` from the host environment (e.g. `/usr/bin/zsh`, `/bin/bash`).
3. Fall back to `/bin/zsh`, `/bin/bash`, `/bin/sh` in order.

#### B. Starting in the Current Working Directory
When spawning the process:
```go
cwd, err := os.Getwd()
cmd.Dir = cwd
cmd.Env = os.Environ()
```
Setting `cmd.Dir` causes the child process to `chdir` into the caller's working directory before `execve`, and inheriting `os.Environ()` preserves existing environment variables.

#### C. Login (`-l`) vs. Interactive (`-i`) Shell Startup Order
Developers frequently install toolchains (`bun`, `nvm`, `pyenv`, `rbenv`, `cargo`, `go`) via startup scripts in their home directory. Understanding which files each shell reads is critical:

- **`zsh` startup sequence**:
  1. `/etc/zshenv` and `~/.zshenv` (always read, unless `-f`).
  2. `/etc/zprofile` and `~/.zprofile` (read if login shell: `-l`).
  3. `/etc/zshrc` and `~/.zshrc` (read if interactive: `-i`).
  4. `/etc/zlogin` and `~/.zlogin` (read if login shell: `-l`).
- **`bash` startup sequence**:
  1. If login shell (`-l`): reads `/etc/profile`, then the first existing file among `~/.bash_profile`, `~/.bash_login`, or `~/.profile`.
  2. If interactive non-login shell (`-i`): reads `/etc/bash.bashrc` and `~/.bashrc`.

#### D. The Interactive Hook Trap (and How to Silence It)
If you source `~/.zshrc` or `~/.bashrc` (or pass `-i`), user frameworks like **Oh My Zsh**, **Starship**, or **Powerlevel10k** register shell hooks:
- `preexec` / `preexec_functions` (runs right before every command)
- `precmd` / `precmd_functions` (runs right before every prompt)
- `PROMPT_COMMAND` (bash equivalent of `precmd`)

For example, Oh My Zsh registers a `preexec` hook that writes an OSC terminal-title escape sequence (`\x1b]2;<command>\x07\x1b]1;\x07`) to stdout before *every* command runs. If left enabled, every tool output would be prefixed with raw terminal escape garbage.

**Solution — One-Time Bootstrap & Hook Reset:**
We start the shell as a login shell (`-l`) and immediately execute a silent bootstrap block over `stdin` that:
1. Sources `~/.zshrc` (when running in `zsh`) or `~/.bashrc` (when running in `bash`) so all `$PATH` customizations, version managers, and aliases are loaded.
2. Clears all prompt variables and hook arrays (`PROMPT_COMMAND`, `PS1`, `PS2`, `PROMPT`, `RPROMPT`, `precmd_functions`, `preexec_functions`, `chpwd_functions`).
3. Disables job-control monitor mode (`set +m` / `unsetopt MONITOR`) so background processes stay in the shell's process group.
4. Redirects all stdout/stderr produced during initialization to `/dev/null` and waits for an `__AGENTS_INIT_DONE__` marker before accepting commands:

```sh
{
  [ -n "$ZSH_VERSION" ] && [ -f ~/.zshrc ] && source ~/.zshrc
  [ -n "$BASH_VERSION" ] && [ -f ~/.bashrc ] && source ~/.bashrc
  unset PROMPT_COMMAND
  PS1="" PS2="" PROMPT="" RPROMPT=""
  precmd_functions=()
  preexec_functions=()
  chpwd_functions=()
  unfunction precmd preexec chpwd 2>/dev/null || true
  set +m 2>/dev/null || true
  unsetopt MONITOR 2>/dev/null || true
  unsetopt PROMPT_SP 2>/dev/null || true
} >/dev/null 2>&1
```

---

### 4. Framing Commands Over an Open Stream: The `eval` + Sentinel Protocol

Because a persistent shell does not exit after running a command, its `stdout` pipe stays open. To know when a command has finished and what its exit code (`$?`) was, we use **in-band sentinel framing**.

#### A. Why `eval '<escaped>'` is Essential
Suppose you wrote raw user commands directly to the shell's `stdin`:
```sh
<raw_user_command>
printf "\n__AGENTS_DONE_%d__\n" "$?"
```
What happens if the LLM accidentally generates a command with an unclosed quote (`echo "hello`) or an incomplete loop (`for x in 1 2; do echo $x`)?
1. The shell parser enters continuation mode (`PS2`) waiting for the closing `"` or `done`.
2. It swallows the `printf "\n__AGENTS_DONE_..."` line as part of the unclosed string or loop!
3. The sentinel is never executed, and **the tool call hangs forever**.
4. Furthermore, in non-interactive `bash`, certain top-level syntax errors immediately terminate the entire shell process!

By single-quote escaping the command (`'` $\rightarrow$ `'\''`) and passing it to the `eval` builtin:
```sh
eval '<single_quoted_escaped_command>'
__agents_ec=$?
printf "\n__AGENTS_DONE_%s_%d__\n" "<unique_token>" "$__agents_ec"
```
- **`eval` runs in the current shell scope** (not a subshell), so `cd`, `export`, aliases, functions, and background jobs (`&`) all mutate the persistent shell state directly.
- **`eval` bounds syntax parsing to the quoted string.** If the command has an unclosed quote or syntax error, `eval` immediately reports the syntax error to stderr, returns a non-zero exit code (`1` or `2`), and moves on to the `printf` sentinel line without hanging or killing the shell!

#### B. Preserving Exact Output with a Newline-Prefixed Sentinel
Commands can produce three kinds of output:
1. Empty output: `true` $\rightarrow$ `""`
2. Newline-terminated output: `echo hello` $\rightarrow$ `"hello\n"`
3. Partial-line output (no trailing newline): `printf "no_newline"` $\rightarrow$ `"no_newline"`

If the sentinel `printf` did *not* start with `\n`, then `printf "no_newline"` would concatenate the sentinel onto the same line: `no_newline__AGENTS_DONE_...__`.

By starting the sentinel format string with `\n`:
```sh
printf "\n__AGENTS_DONE_%s_%d__\n" "<token>" "$__agents_ec"
```
- `true` emits `\n__AGENTS_DONE_...__\n` $\rightarrow$ strip 1 trailing `\n` before the sentinel $\rightarrow$ `""`.
- `echo hello` emits `hello\n\n__AGENTS_DONE_...__\n` $\rightarrow$ strip 1 trailing `\n` before the sentinel $\rightarrow$ `"hello\n"`.
- `printf no_newline` emits `no_newline\n__AGENTS_DONE_...__\n` $\rightarrow$ strip 1 trailing `\n` before the sentinel $\rightarrow$ `"no_newline"`.

In all three cases, stripping the single `\n` introduced by the sentinel `printf` reproduces the exact byte-for-byte output of the command.

#### C. How Background Jobs (`bun dev &`) Work with the Sentinel
When the agent runs:
```bash
bun dev > /tmp/dev.log 2>&1 &
```
or even without output redirection:
```bash
bun dev &
```
1. `eval` starts `bun dev` in the background and immediately returns exit code `0`.
2. The shell immediately executes `printf "\n__AGENTS_DONE_<token>_0__\n"`.
3. Our reader goroutine sees the sentinel line and returns `<exitcode>0</exitcode><output>...</output>` right away—without waiting for `bun dev` to close `stdout`!
4. On the next tool call (`curl http://localhost:3000`), any asynchronous lines written to the pipe by background jobs while idle between commands are drained before `eval` runs so `curl` output stays clean.

```mermaid
sequenceDiagram
    participant Agent as BashTool.Call()
    participant Shell as Persistent Shell (zsh/bash)
    participant BG as Background Child (bun dev)

    Agent->>Shell: eval 'bun dev &'\nprintf "\n__AGENTS_DONE_tok1_0__\n"
    Shell->>BG: fork & exec "bun dev" (same PGID)
    Shell-->>Agent: __AGENTS_DONE_tok1_0__
    Note over Agent,BG: Call 1 returns immediately; bun dev keeps running

    Agent->>Shell: eval 'curl -s http://localhost:3000'\nprintf "\n__AGENTS_DONE_tok2_0__\n"
    Shell->>BG: HTTP GET :3000
    BG-->>Shell: 200 OKbody
    Shell-->>Agent: 200 OKbody\n__AGENTS_DONE_tok2_0__

    Note over Agent,BG: Session Shutdown
    Agent->>Shell: kill(-pgid, SIGTERM -> SIGKILL)
    Agent->>BG: (killed via process group -pgid)
```

---

### 5. Process Groups (`Setpgid`), Job Control, and Clean Teardown

#### A. Why Killing `cmd.Process.Pid` Is Not Enough
In Unix, processes are organized into **Process Groups** (`PGID`).
If you only call `cmd.Process.Kill()`, the kernel sends `SIGKILL` **only** to the top-level shell PID. Any child processes (`bun dev`, `node`, `sleep`) that the shell spawned are **not** killed—they are reparented to PID 1 and keep running in the background.

#### B. Isolating the Shell's Process Group (`Setpgid: true` + `set +m`)
Two pieces must work together so every descendant process can be killed at once:

1. **Create a new Process Group at launch**:
   ```go
   cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
   ```
   This calls `setpgid(0, 0)` in the child before `execve`, making the shell the leader of a new process group where `PGID == cmd.Process.Pid`.
2. **Disable Shell Job-Control Monitor Mode (`set +m` / `unsetopt MONITOR`)**:
   - When job-control monitor mode (`-m`) is active in `bash` or `zsh`, the shell puts every background pipeline (`bun dev &`) into its **own** brand-new process group!
   - If `bun dev` is placed into a separate process group, killing `-shell_pgid` will **miss** `bun dev`!
   - By disabling monitor mode (`set +m` in bash/sh, `unsetopt MONITOR` in zsh) during bootstrap, the shell leaves all foreground and background child processes inside `shell_pgid`.

#### C. Negative-PID Group Kill (`syscall.Kill(-pgid, sig)`)
In POSIX `kill(2)`, passing a negative PID `-pgid` sends the signal to **every process in process group `pgid`**:

```go
// 1. Politely ask the entire process group to shut down
_ = syscall.Kill(-pgid, syscall.SIGTERM)

// 2. Wait briefly for graceful exit, then force-kill any survivors
time.Sleep(100 * time.Millisecond)
_ = syscall.Kill(-pgid, syscall.SIGKILL)
```

#### D. The `Ctrl+C` (`SIGINT`) Subtlety with `Setpgid: true`
When a user runs `agents engage` in their terminal and presses `Ctrl+C`:
1. The terminal driver sends `SIGINT` **only** to the terminal's foreground process group (the `agents` Go binary).
2. Because our persistent shell was placed in a **separate** process group via `Setpgid: true`, the kernel does **not** forward `SIGINT` to the persistent shell or `bun dev`.
3. In Go, an unhandled `SIGINT` terminates the process immediately **without running `defer` blocks**.

Therefore, `cmd/engage.go` and `cmd/tools/execute.go` must trap `os.Interrupt` and `syscall.SIGTERM` via `os/signal.Notify` (in addition to `defer`) and invoke `tools.CloseAllShellSessions()` before exiting.

---

## Part 2: Implementation Plan

### 1. New File: `pkg/sdk/tools/bash_session.go`
Implement the stateful shell session and process-group registry:
- **`shellSession` struct**:
  - Holds `cmd *exec.Cmd`, `stdin io.WriteCloser`, `stdout io.ReadCloser`, `lineCh chan lineRead`, `pgid int`, `shellPath string`, `cwd string`, and `mu sync.Mutex`.
  - Runs a dedicated background reader goroutine over `bufio.Reader` (`ReadString('\n')`) pushing lines onto `lineCh` so we can drain stale background output between calls and detect `io.EOF` cleanly.
- **`resolveUserShell(override string) string`**:
  - Uses `override` if non-empty, else `$SHELL`, else first existing binary in `[]string{"/bin/zsh", "/bin/bash", "/bin/sh"}`.
- **`start()`**:
  - Launches `exec.Command(shellPath, "-l")` with `cmd.Dir = cwd`, `cmd.Env = os.Environ()`, `cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}`, and combined stdout/stderr pipe (`cmd.Stderr = cmd.Stdout`).
  - Sends the bootstrap script (`source ~/.zshrc` / `~/.bashrc`, clear `PS1`/`PROMPT_COMMAND`/`precmd`/`preexec`, `set +m`, `unsetopt MONITOR`) and waits for `__AGENTS_INIT_DONE__`.
- **`run(command string) (int, string, error)`**:
  - Lazily starts (or restarts if dead) the shell session.
  - Drains any unsolicited background output sitting in `lineCh` prior to sending the command.
  - Generates a random per-call token (`utils.RandomString(8)`), single-quote escapes `command`, and writes the `eval '<escaped>'` + `printf "\n__AGENTS_DONE_%s_%d__\n"` block to `stdin`.
  - Reads lines until the sentinel line is matched, strips the single sentinel-prefixed `\n`, and returns `(exitCode, output, nil)`.
  - If `io.EOF` occurs before the sentinel (e.g. the command ran `exit 3`), collects the exit code from `cmd.Wait()`, marks the session dead so the next call respawns a fresh shell, and returns `(exitCode, output, nil)`.
- **`close()` & `CloseAllShellSessions()`**:
  - Package-level registry (`activeSessionsMu`, `activeSessions map[*shellSession]struct{}`) tracks all live sessions.
  - `close()` sends `SIGTERM` then `SIGKILL` to `-pgid`, closes `stdin`/`stdout`, and reaps the child via `cmd.Wait()`.
  - `CloseAllShellSessions()` closes all registered sessions (safe to call multiple times from both `defer` and signal handlers).

### 2. Modify: `pkg/sdk/tools/bash.go`
- Extend `BashTool` with `shell string` and `session *shellSession`.
- In `Init(config, _)`:
  - Read optional `config["shell"]`.
  - Initialize `b.session = newShellSession(b.shell)`.
- Update `Description()` so the LLM knows commands execute in a persistent shell session where `cd`, `export`, and background processes persist across calls and are cleaned up on exit.
- In `Call(input)`:
  - Keep existing user confirmation handling (`ConfirmTool`).
  - Execute via `b.session.run(command)` and format `<exitcode>%d</exitcode><output>%s</output>`.
- Add `Close() error` method on `BashTool`.

### 3. Modify: `cmd/engage.go` & `cmd/tools/execute.go`
- Add `defer tools.CloseAllShellSessions()` alongside `defer browser.Close()`.
- Register a signal handler (`signal.Notify` for `os.Interrupt`, `syscall.SIGTERM`) that calls `tools.CloseAllShellSessions()` and `browser.Close()` before exiting on `Ctrl+C`.

### 4. New File: `pkg/sdk/tools/bash_test.go`
Add unit tests verifying:
1. **Working directory (`cd`) and environment (`export`) persistence** across sequential `Call()` invocations.
2. **Exact output and non-zero exit code preservation** (empty output, multiline output, `printf` without trailing newline, custom exit codes).
3. **Syntax error resilience**: unclosed quotes (`echo "unclosed`) return a non-zero exit code without hanging the session or losing prior `cd`/`export` state.
4. **Background process lifecycle**: starting a background process (`sleep 60 &`) returns immediately, stays alive during the session, and is killed when `Close()` / `CloseAllShellSessions()` is called (verified via `syscall.Kill(bgPid, 0)`).
5. **Self-healing after `exit`**: running `exit 0` or `exit 7` returns the exit code and automatically spawns a fresh shell on the next `Call()`.
6. **Confirmation handling**: `Yes`, `Skip`, and `Abort` choices via `sdk.IO`.

### 5. Verification
- Run `make lint-fix && make lint` to verify `gofumpt`, `gci`, `nlreturn`, and `gosec`.
- Run `make test` to ensure all unit and integration tests pass.
