# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build & Run Commands

```bash
make build      # Build binary
make run        # Run directly (go run .)
make test       # Run tests
make lint       # Run golangci-lint
make security   # Run gosec + govulncheck
make install    # Install globally
```

Or without Make:
```bash
go build -o shelli .
go test -v -race ./...
```

## Architecture

shelli provides persistent interactive shell sessions via PTY-backed processes managed by a daemon.

### Components

**Daemon** (`internal/daemon/`)
- `server.go`: Session manager with PTY handles, session state, and process lifecycle
- `client.go`: Unix socket client for CLI-to-daemon communication
- `storage.go`: `OutputStorage` interface for pluggable backends
- `storage_memory.go`: In-memory storage that drops the oldest output over its limit (`--memory-backend`, 10MB)
- `storage_file.go`: File-based persistent storage (default, no size limit)
- `runtime.go`: Runtime directory checks, the daemon lock, and socket ownership
- `process.go`: Command lookup in the caller's environment, process group signals, and exit codes
- `pty.go`: PTY handle with bounded writes
- `wait.go`, `client_wait.go`: Server and client side of blocking reads
- `constants.go`: Shared constants (buffer sizes, timeouts)
- Socket at `shelli-{uid}/shelli.sock` in `os.TempDir()` (`$TMPDIR`, else `/tmp`), auto-started on first command

**MCP Server** (`internal/mcp/`)
- `server.go`: JSON-RPC stdio server implementing MCP protocol. Tool calls for one session run in arrival order, other calls run in parallel
- `output.go`: Plain-text results, size limits, and the grep layout of search results
- `tools.go`: Six tools: create/exec/send/read/list/manage. Every conversation pays for the definitions, so a test limits their size
- Started via `shelli daemon --mcp`. It is a separate process and a client of the daemon

**CLI** (`cmd/`)
- Cobra commands wrapping client calls
- Commands: create, exec, send, read, search, list, info, clear, resize, stop, kill, version, daemon

**Utilities** (`internal/`)
- `wait/`: Shared polling for silence, regex matches, and text prompts. The daemon supplies byte ranges for text and full frames for TUI sessions.
- `vterm/`: VT terminal emulator wrapper using `charmbracelet/x/vt` (see `docs/TUI.md` for details)
  - `screen.go`: `Screen` wraps a thread-safe VT emulator with atomic version counter and terminal query response bridge. Used for TUI sessions (replaces raw byte storage + frame detection + terminal responder).
  - `query.go`: Answers terminal queries (device attributes, cursor position) for sessions without a live screen. Programs such as fish block on them at startup.
  - `strip.go`: ANSI escape code removal. Detects cursor positioning sequences and uses a temporary VT emulator for correct rendering; falls back to fast regex stripping for simple output.
  - `overwrite.go`: Rebuilds lines that go back with a carriage return, backspace or erase. A test compares it with the emulator on random input.
- `escape/`: Escape sequence interpretation for raw mode

### Data Flow

```
CLI/MCP → daemon.Client → Unix socket → daemon.Server → PTY → subprocess
                                              ↓
                                    ┌─── TUI sessions ───┐
                                    │  vterm.Screen       │
                                    │  (VT emulator IS    │
                                    │   the screen state) │
                                    └─────────────────────┘
                                    ┌─── Non-TUI sessions ┐
                                    │  OutputStorage       │
                                    │  ├─ MemoryStorage    │
                                    │  └─ FileStorage      │
                                    └──────────────────────┘
```

CLI and MCP use the same daemon client for waits. The client can still poll older daemons for patterns or silence.

### Key Design Decisions

- **Daemon holds state**: PTY file descriptors can't be passed across processes, so a long-running daemon is required
- **One daemon per runtime directory**: The daemon takes `daemon.lock` before it recovers sessions or touches the socket, and holds it for life. An auto-started daemon that loses the race exits quietly. A daemon from before the lock existed is detected with a ping
- **Additive protocol**: A new client must work with a running old daemon, because a restart ends the user's sessions. Add fields, do not bump `ProtocolVersion`
- **Caller context**: `create` sends the caller's directory and environment. The daemon's own environment is stale
- **Two interfaces**: CLI commands for users/testing, MCP for AI agent integration
- **Wait modes**: `--settle` waits for silence. `--wait` matches raw or ANSI-stripped output. `--wait-prompt` checks the cursor line after 300 ms of silence.
- **Read position tracking**: Each session tracks where the last read ended
- **Storage abstraction**: Pluggable backends allow testing with memory, persistence with files
- **Stop vs Kill**: `stop` terminates process but keeps output accessible; `kill` deletes everything
- **Session states**: Sessions can be "running" or "stopped" with timestamp tracking
- **TTL cleanup**: Optional auto-deletion of stopped sessions via `--stopped-ttl`
- **TUI mode with VT emulator**: `--tui` flag creates a `vterm.Screen` (VT emulator) for the session. PTY output feeds the emulator directly; no raw byte storage needed. The emulator handles all cursor positioning, screen clearing, and character rendering natively. Reads return the current screen state via `Render()` (ANSI) or `String()` (plain text).
- **VT emulator response bridge**: The emulator automatically handles terminal capability queries (DA1, DA2, DSR, etc.) and writes responses to its internal pipe. A `ReadResponses` goroutine drains them into a bounded queue. A separate goroutine writes them to the PTY master.
- **Snapshot read**: `--snapshot` triggers a resize cycle (SIGWINCH) to force a full TUI redraw, waits for the emulator version to settle, then reads `screen.String()` (plain text). No storage clearing or frame detection needed.
- **Per-consumer cursors**: Optional `cursor` parameter on read operations. Each named cursor tracks its own read position (byte offset for non-TUI, version counter for TUI), allowing multiple consumers to tail the same session independently. Without a cursor, the global `ReadPos` is used (backward compatible).
- **MCP instructions**: Clients that load tools on demand first show an agent only the tool names and the `instructions` in `tools.go`. So those say what every tool is for. Agents that have the MCP tools rarely load the skill
- **MCP waits**: `create`, `exec` and `send` return at a prompt, or after a silence with a note. `wait.Config` combines `SettleMs` with `WaitPrompt` or `Pattern` for this. CLI flags stay exclusive
- **Echoed input**: A pattern does not match the typed command that the terminal echoes. `wait/echo.go` traces the echo, and uses the marks of line editors and shell integrations when they redraw it
- **MCP read position**: Every MCP call returns all output that the agent has not seen. The position moves after the response went out (`CallToolResult.delivered`), so a cancelled or lost call loses nothing
- **Keys in TUI sessions**: The daemon rewrites arrow, Home and End keys when the app set application cursor mode, and sends Enter as a carriage return
- **Wait positions**: The daemon records the output position before each input. A blocking read starts at the later of that position and its read cursor. Prompt waits start at the last input.
- **Offsets count all output**: `Size` and read positions keep growing after a full memory buffer drops its start. `Buffered` counts what is kept
- **Size endpoint**: The `size` action returns the buffer byte count or TUI version and session state. Waits fetch output when the position changes or the session stops.

## Claude Plugin & Marketplace

This repo is both the shelli source and a Claude Code plugin marketplace.

- `.claude-plugin/marketplace.json` (repo root): marketplace manifest. Lists one plugin, `shelli`, with `source: "./.claude"`.
- `.claude/` is the **plugin root**. Install with `claude plugin install shelli@shelli` after adding the marketplace (`claude plugin marketplace add schovi/shelli`).

Plugin contents (all paths relative to the plugin root `.claude/`):
- `.claude-plugin/plugin.json`: plugin manifest. References the bundled MCP server via `"mcpServers": "./.mcp.json"`.
- `.mcp.json`: bundled MCP server config. Runs `shelli daemon --mcp` (the `shelli` binary must be on `PATH`). Installing the plugin installs this MCP server too.
- `skills/`:
  - `shelli/SKILL.md`: When to use a session, and how with MCP or the CLI. Flags are left to `--help`. Keep it short, agents pay for all of it on each load
  - `tui-test/SKILL.md`: Automated TUI app testing protocol. Only a user can start it, so its description costs plugin users nothing

The plugin teaches Claude when to use shelli (SSH, REPLs, databases, stateful workflows) and provides native tool integration via the bundled MCP server.

## Tooling

- **Linting**: `.golangci.yml` - golangci-lint config. gosec and govulncheck run on their own (`make security`)
- **CI/CD**: `.github/workflows/ci.yml` - lint, test, build, security on push/PR. Everything runs on Ubuntu. The build also compiles for macOS, but the tests do not run there
- **Releases**: `.goreleaser.yml` - multi-platform binaries, Homebrew tap update on tags
- **Tests**: next to the code. `internal/daemon/server_test.go` and `regression_test.go` start real daemons and shells, so run `make test` on macOS too
- **Version**: `shelli version` - build info injected by goreleaser

## Documentation Sync Rules

When making changes, keep documentation in sync across these files:

| Change Type | Update These Files |
|-------------|-------------------|
| New CLI command/flag | README.md. `.claude/skills/shelli/SKILL.md` only if agents need it often |
| New MCP tool/parameter | README.md, `.claude/skills/shelli/SKILL.md`, `internal/mcp/tools.go` schema |
| Architecture change | CLAUDE.md, README.md (if user-facing) |
| New internal component | CLAUDE.md |
| Plugin behavior change | `.claude/skills/shelli/SKILL.md`, version in `plugin.json` |
| CLI/MCP interface change | `.claude/skills/tui-test/SKILL.md` (update test protocol, app registry, and commands to match new interface) |
| TUI behavior change | `docs/TUI.md`, CLAUDE.md |

**Rule**: After any feature or architecture change, update CLAUDE.md to reflect the current state. CLAUDE.md should always accurately describe the codebase structure.
