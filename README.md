<p align="center">
  <img src="docs/assets/icon-small.png" alt="shelli" width="120">
</p>

<h1 align="center">shelli</h1>

<p align="center">
  <strong>Shell Interface</strong>: persistent shell sessions for AI agents
</p>

<p align="center">
  Enables persistent interactive shell sessions (REPLs, SSH, database CLIs, etc.) that survive across CLI invocations.
</p>

<p align="center">
  <a href="https://github.com/schovi/shelli/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/schovi/shelli/ci.yml?branch=main&style=flat-square" alt="Build"></a>
  <a href="https://github.com/schovi/shelli/releases"><img src="https://img.shields.io/github/v/release/schovi/shelli?style=flat-square" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue?style=flat-square" alt="License"></a>
</p>

## Installation

### Homebrew (macOS/Linux)

```bash
brew install schovi/tap/shelli
```

### Go

```bash
go install github.com/schovi/shelli@latest
```

### From Source

```bash
git clone https://github.com/schovi/shelli
cd shelli
make build
```

## Claude Code Integration

shelli ships as a single **Claude Code plugin**. Installing it gives Claude two things at once:

- **A skill** that teaches Claude *when* to use a persistent session (SSH, REPLs, databases, interactive programs) and *how* to drive one. Type `/shelli:shelli <task>` to ask for a session yourself.
- **The `shelli` MCP server**, which provides the tools Claude actually calls. The plugin bundles it, so there is **no separate MCP setup** to do.

> **Prerequisite:** install the `shelli` binary first (see [Installation](#installation)) and make sure it is on your `PATH`. The MCP server is just `shelli daemon --mcp`, so the plugin can only connect once the binary is found.

### 1. Install the plugin

This repository doubles as a Claude Code plugin marketplace. Run these in a terminal:

```bash
# Register this repo as a marketplace (one time)
claude plugin marketplace add schovi/shelli

# Install the plugin, which also installs its bundled MCP server
claude plugin install shelli@shelli
```

`shelli@shelli` reads as "the `shelli` plugin from the `shelli` marketplace". You can also browse and install interactively with the `/plugin` command.

### 2. Verify it connected

Restart Claude Code (or run `/reload-plugins`), then check the MCP server is live:

```bash
claude mcp list
```

You should see:

```
plugin:shelli:shelli: shelli daemon --mcp - ✓ Connected
```

If it reports an error instead, the `shelli` binary is most likely not on your `PATH`.

### MCP tools

Once connected, Claude can call these operations:

| Tool | What it does |
|------|--------------|
| `create` | Start a session, return its first output or screen |
| `exec` | Type a line, press Enter, return the output |
| `send` | Send keystrokes, return the resulting output or screen |
| `read` | Return new output, all output, the first or last lines, or lines that match `search` |
| `list` | List sessions, or show one in detail |
| `manage` | `stop`, `kill`, `clear`, or `resize` a session |

`create`, `exec` and `send` return at a prompt. Without a prompt they return after `settle_ms` of silence (2000, or 500 for `send` and for `create` with `tui`) and say so, because the program may still run or wait for an answer. Raise `settle_ms` for slow, quiet commands, or set `wait_pattern` to wait for a regex. `read` waits only when you set one of them.

A result holds all output that the agent has not seen yet, also from background jobs. Results are plain text without colors. Output over 50,000 bytes loses its middle: use `search`, `head`, `tail`, or a larger `max_output_bytes`. `search` returns up to 200 matches.

Calls for one session run in order. Calls for different sessions run in parallel.

### Team setup

To enable shelli for an entire project, commit this to the project's `.claude/settings.json`. Teammates get the marketplace and plugin automatically:

```json
{
  "extraKnownMarketplaces": {
    "shelli": {
      "source": { "source": "github", "repo": "schovi/shelli" }
    }
  },
  "enabledPlugins": {
    "shelli@shelli": true
  }
}
```

### Alternative: MCP server without the plugin

If you want only the MCP tools and not the skill, skip the plugin and register the server directly:

```bash
claude mcp add shelli -- shelli daemon --mcp
```

Add `--scope user` to use it in all your projects.

The server tells Claude in a few sentences when to use the tools. The skill adds examples and the CLI.

### Example interactions

```
User: "SSH to server.example.com and check disk usage"
Claude: [creates SSH session via MCP, waits for prompt, runs df -h]
```

```
User: "Start Python and help me explore this CSV"
Claude: [creates python3 session, imports pandas, loads file interactively]
```

## Other agents and your own tools

shelli is one static binary. Anything that speaks MCP or can run a command can use it.

**MCP clients** (Codex, Cursor, Gemini CLI, opencode, and others) start the server with `shelli daemon --mcp`:

```bash
codex mcp add shelli -- shelli daemon --mcp
```

Most other clients take the JSON form:

```json
{ "mcpServers": { "shelli": { "command": "shelli", "args": ["daemon", "--mcp"] } } }
```

**Skills only**, for agents that run shell commands:

```bash
npx skills add schovi/shelli --skill shelli
```

**Scripts and custom agents** in any language can call the CLI with `--json`:

```bash
shelli create py --cmd python3 --json
shelli read py --wait-prompt --json
shelli exec py "print(6 * 7)" --wait-prompt --strip-ansi --json
```

**Shared sessions.** The daemon owns the sessions, not the agent. A session survives an agent restart, and several agents on one machine can use it. Give each reader its own `--cursor` so that nobody consumes another's output:

```bash
shelli read server --cursor reviewer
```

## Commands

### create

Create a new interactive session.

```bash
shelli create <name> [flags]
```

Flags:
- `--cmd "command"` - Command to run (default: $SHELL)
- `--env KEY=VALUE` - Set environment variable (repeatable)
- `--cwd /path` - Set working directory
- `--cols N` - Terminal columns (default: 80)
- `--rows N` - Terminal rows (default: 24)
- `--tui` - Keep the current screen of a full-screen app, not a log
- `--if-not-exists` - Return the session if it already runs, instead of an error
- `--json` - Output as JSON

A session starts in your current directory with your current environment. `--cwd` and `--env` override them.

Examples:
```bash
shelli create myshell                        # default shell
shelli create pyrepl --cmd "python3"         # Python REPL
shelli create db --cmd "psql -d mydb"        # PostgreSQL
shelli create server --cmd "ssh user@host"   # SSH session
shelli create dev --env "DEBUG=1" --cwd /app # with env and cwd
shelli create wide --cols 200 --rows 50      # large terminal
shelli create vim --cmd "vim" --tui          # TUI mode for editors
```

### exec

Send a command and wait for result. The primary command for AI agents.

```bash
shelli exec <name> <input> [flags]
```

Input is sent as literal text with a newline appended. Escape sequences like `\n` are NOT interpreted by shelli - they're passed to the shell as-is (the shell may interpret them, e.g., `echo -e`).

Use `send` for precise control over escape sequences or TUI apps.

Flags:
- `--settle N` - Wait for N ms of silence (default: 500)
- `--wait "pattern"` - Match a regex against raw or ANSI-stripped output
- `--wait-prompt` - Wait for a text prompt after 300 ms of silence
- `--timeout N` - Max wait time in seconds (default: 10)
- `--strip-ansi` - Remove terminal escape codes
- `--json` - Output as JSON

Choose one of `--wait`, `--settle`, or `--wait-prompt`.
Use `--wait-prompt` for shells, REPLs, SSH sessions, and database CLIs.
It looks for a learned prompt or a common prompt ending. This heuristic can miss prompts or match similar text.
Prompt waits require an updated daemon.

Examples:
```bash
shelli exec pyrepl "print('hello')"                # wait for output to settle
shelli exec pyrepl "print('hello')" --settle 1000  # longer settle
shelli exec myshell "ls" --wait-prompt             # wait for shell prompt
shelli exec db "SELECT 1;" --strip-ansi --json     # clean JSON output
shelli exec myshell "echo -e 'hello\nworld'"       # \n passed to shell's echo
```

### send

Send raw input to a session. Low-level command for precise control.

```bash
shelli send <name> <input> [input...]
```

- Each argument is sent as a separate write to the PTY
- Escape sequences are always interpreted
- No newline is added automatically

Examples:
```bash
shelli send myshell "ls -la\n"          # command with explicit newline
shelli send tui "hello" "\r"            # TUI: type "hello", then Enter (separate writes)
shelli send tui "hello\r"               # TUI: same but single write
shelli send myshell "\x03"              # send Ctrl+C
shelli send myshell "\x04"              # send Ctrl+D (EOF)
shelli send myshell "y"                 # send 'y' without newline
```

In a `--tui` session, arrow, Home and End keys get the codes that the app asked for, as in a real terminal. The Enter that `exec` adds is a carriage return there.

### read

Read output from a session.

```bash
shelli read <name> [flags]
```

**Instant modes** (non-blocking):
- (default) - New output since last read
- `--all` - All output from session start
- `--head N` / `--tail N` - First or last N lines. Also limits the result of a blocking mode

**Streaming mode**:
- `--follow` / `-f` - Continuous output like `tail -f` (great for TUIs)
- `--follow-ms N` - Poll interval in milliseconds (default: 100)

**Snapshot mode** (TUI only):
- `--snapshot` - Force a full redraw via resize, wait for settle, read clean frame

**Blocking modes** (returns new output):
- `--wait "pattern"` - Match a regex against raw or ANSI-stripped output
- `--wait-prompt` - Wait for a text prompt after 300 ms of silence. TUI sessions do not support this mode.
- `--settle N` - Wait for N ms of silence

Choose one blocking mode. Pattern and settle waits start at the later of the selected cursor and the last input.
Prompt waits return output since the last input, even if a previous read returned it.

Other flags:
- `--timeout N` - Max wait time in seconds (default: 10)
- `--settle N` - Override the snapshot settle time (default: 300 ms)
- `--strip-ansi` - Remove terminal escape codes
- `--cursor "name"` - Named cursor for per-consumer read tracking
- `--json` - Output as JSON

Examples:
```bash
shelli read myshell                    # new output, instant
shelli read myshell --all              # all output, instant
shelli read pyrepl --wait-prompt       # wait for Python prompt
shelli read myshell --settle 300       # wait for 300ms silence
shelli read tui-app --snapshot --strip-ansi  # clean TUI frame
```

### search

Search session output buffer for regex patterns.

```bash
shelli search <name> <pattern> [flags]
```

Flags:
- `--before N` - Lines of context before match
- `--after N` - Lines of context after match
- `--around N` - Lines of context before and after
- `--ignore-case` - Case-insensitive search
- `--strip-ansi` - Strip ANSI codes before searching
- `--json` - Output as JSON

Examples:
```bash
shelli search myshell "error"                    # find errors
shelli search myshell "ERROR|WARN" --around 3    # with context
shelli search db "SELECT" --ignore-case          # case-insensitive
```

### list

List all sessions.

```bash
shelli list [--json]
```

Output shows: `name`, `state` (running/stopped), `pid`, `command`

### info

Get detailed information about a session.

```bash
shelli info <name> [--json]
```

Shows: name, state, pid, command, created_at, stopped_at and exit_code (if stopped), uptime, buffer size, read position, terminal dimensions. `output_error` appears when shelli could not save output. The exit code is 128 plus the signal number for a process ended by a signal.

On macOS, the terminal closes when the session leader exits, even if a background process is still running.

### clear

Clear the output buffer of a session.

```bash
shelli clear <name> [--json]
```

Truncates the output buffer and resets the read position. The session continues running.

### resize

Change terminal dimensions of a running session.

```bash
shelli resize <name> [--cols N] [--rows N] [--json]
```

At least one of `--cols` or `--rows` must be specified. Omitted dimensions keep their current value.

Examples:
```bash
shelli resize myshell --cols 120 --rows 40   # set both
shelli resize myshell --cols 200             # change only width
```

### stop

Stop a running session but keep output accessible.

```bash
shelli stop <name> [--json]
```

The process and its children are terminated (SIGTERM → SIGHUP → SIGKILL) but:
- Output remains readable via `read` and `search`
- Session stays in `list` with state `stopped`
- Use `kill` to fully remove

### kill

Stop and delete a session completely.

```bash
shelli kill <name> [--json]
```

This is a compound operation:
- If running: stops the process first
- Deletes all session data (output and metadata)

## Session Lifecycle

Sessions have explicit states with clear transitions:

```
     create
        ↓
    [running] ←→ exec/send/read/search
        ↓
      stop (or natural exit)
        ↓
    [stopped] ←→ read/search only
        ↓
      kill
        ↓
    (removed)
```

- **running**: Process is active, all commands work
- **stopped**: Process terminated, output preserved for reading
- Stopped sessions reject `exec` and `send` with an error

## Storage

By default, shelli stores session output in files in the temporary directory of your user: `$TMPDIR/shelli-{uid}/data/`, or `/tmp/shelli-{uid}/data/` when `TMPDIR` is not set.

```
shelli-{uid}/data/
├── mysession.out    # raw PTY output (0600 permissions)
└── mysession.meta   # JSON metadata (state, pid, timestamps)
```

This means:
- **Output survives daemon restart** - stopped sessions are recovered
- **No size limit** - a session that prints a lot can fill the disk. `clear` empties its file
- **Persistent read position** - continues where you left off

### Daemon Flags

The first command starts the daemon with the defaults. To use other settings, start it yourself before that:

```bash
shelli daemon [flags]
```

| Flag | Default | Description |
|------|---------|-------------|
| `--data-dir` | `$TMPDIR/shelli-{uid}/data` | Directory for session files |
| `--memory-backend` | `false` | Use in-memory storage (no persistence) |
| `--stopped-ttl` | (disabled) | Auto-delete stopped sessions after duration |
| `--max-output` | `10MB` | Buffer size limit per session (memory backend only) |
| `--log-file` | (disabled) | Write daemon logs to a file |
| `--mcp` | `false` | Run as an MCP server over stdio. It uses the running daemon or starts one, and ignores the other flags |

Examples:
```bash
# Use custom storage location
shelli daemon --data-dir /tmp/shelli-sessions

# Keep output in memory only
shelli daemon --memory-backend --max-output 50MB

# Auto-cleanup stopped sessions after 1 hour
shelli daemon --stopped-ttl 1h
```

## Escape Sequences

When using `send`, escape sequences are always interpreted:

| Sequence | Character | Description |
|----------|-----------|-------------|
| `\x00`-`\xFF` | Any byte | Hex byte value |
| `\n` | LF | Newline |
| `\r` | CR | Carriage return |
| `\t` | Tab | Horizontal tab |
| `\e` | ESC | Escape (ASCII 27) |
| `\\` | \ | Literal backslash |
| `\0` | NUL | Null byte |

### Common Control Characters

| Sequence | Key | Effect |
|----------|-----|--------|
| `\x03` | Ctrl+C | Interrupt (SIGINT) |
| `\x04` | Ctrl+D | End of file (EOF) |
| `\x1a` | Ctrl+Z | Suspend (SIGTSTP) |
| `\x1c` | Ctrl+\ | Quit (SIGQUIT) |
| `\x0c` | Ctrl+L | Clear screen |
| `\x09` | Ctrl+I / Tab | Tab character |

### Examples

```bash
# Interrupt a long-running command
shelli send myshell "\x03"

# Send EOF to close stdin
shelli send myshell "\x04"

# Tab completion
shelli send myshell "doc\t"

# Answer a yes/no prompt and press Enter
shelli send myshell "y\n"
```

## Architecture

A daemon owns the terminals, so sessions survive between commands and agents:

```
Claude Code, Codex, ...             you, scripts
        │ MCP over stdio                 │
        ▼                                ▼
shelli daemon --mcp                 shelli CLI
        └───────────────┬────────────────┘
                        │ Unix socket (shelli-{uid}/shelli.sock)
                        ▼
                  shelli daemon
         terminal sessions and their output
```

- The first command or MCP call starts the daemon if it is not running. It keeps running after that terminal closes
- One daemon runs per user. After an upgrade, the old daemon keeps its sessions and serves new clients until you stop it
- Daemon manages PTY handles and session state
- Sessions are shared between MCP and CLI
- Output stored in files (default) or memory, with read position tracking
- Stopped sessions recovered on daemon restart (file backend only)

## Typical Workflow

```bash
# Create a Python REPL session
shelli create py --cmd "python3"

# Execute commands
shelli exec py "x = 42" --wait-prompt
shelli exec py "print(x * 2)" --wait-prompt --strip-ansi
# Output: 84

# Stop session but keep output
shelli stop py
shelli read py --all        # still works!

# Fully remove when done
shelli kill py
```

## Full-screen apps

Create the session with `--tui`. A terminal emulator then keeps the current screen, and `read` returns that screen:

```bash
shelli create mon --cmd "btop" --tui
shelli read mon --strip-ansi             # current screen as text
shelli send mon "\e[B" "\r"              # Down, then Enter
shelli read mon --snapshot --strip-ansi  # force a redraw, then read
shelli read mon --follow                 # stream the screen
```

Limits:
- A `--tui` session has no scrollback and does not support `--wait-prompt`
- `--snapshot` resizes the terminal for a moment. Some apps treat that as a key press
- Mouse input is not supported

[docs/TUI.md](docs/TUI.md) lists the tested apps, such as `vim`, `htop`, `lazygit` and `k9s`, and explains how it works.

## Development

```bash
make build      # Build binary
make test       # Run tests
make lint       # Run golangci-lint
make security   # Run gosec + govulncheck
```

## Contributing

Contributions welcome. Please:

1. Fork the repository
2. Create a feature branch (`git checkout -b feature/my-feature`)
3. Run tests and linting before committing (`make test && make lint`)
4. Open a pull request against `main`

For bugs or feature requests, open an issue first to discuss.
