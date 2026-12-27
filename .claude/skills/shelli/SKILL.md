---
name: shelli
description: "Drive persistent interactive terminal sessions with shelli (CLI or MCP). Use to run several commands in one SSH session, Python/Node/Ruby REPL, database CLI, debugger or stateful shell, to answer interactive prompts, or to operate a TUI such as vim, k9s or lazygit. Covers creating sessions, sending input, waiting for a prompt or pattern, and reading output."
---

# shelli - Persistent Interactive Shell Sessions

shelli enables persistent interactive shell sessions (REPLs, SSH, database CLIs, etc.) that survive across CLI invocations. This skill provides comprehensive knowledge for using shelli effectively.

## MCP tools

**If the shelli MCP tools are available, use them** and not the Bash commands below.

| Tool | What it does |
|------|--------------|
| `create` | Start a session |
| `exec` | Type a line, press Enter, return the output |
| `send` | Send keystrokes, return the resulting output or screen |
| `read` | Return new output, all output, the first or last lines, or lines that match `search` |
| `list` | List sessions, or show one in detail |
| `manage` | `stop`, `kill`, `clear`, or `resize` a session |

`exec` and `send` return when the prompt is back. Without a prompt they return after `settle_ms` of silence (2000 for `exec`, 500 for `send`) and say so, because the program may still run or wait for an answer. Raise `settle_ms` for slow, quiet commands, or set `wait_pattern` to wait for a regex. `read` waits only when you set one of them.

Typical flow:

```json
create  {"name": "db", "command": "psql -d mydb"}
exec    {"name": "db", "input": "SELECT count(*) FROM users;"}
send    {"name": "db", "inputs": ["\\x03"]}
manage  {"name": "db", "action": "kill"}
```

Full-screen apps need `"tui": true` on `create`. Then `send` returns the new screen:

```json
create  {"name": "ed", "command": "vim notes.txt", "tui": true}
send    {"name": "ed", "inputs": ["i", "hello", "\\e", ":wq", "\\r"]}
```

## When to Use shelli

Use shelli instead of regular Bash when you need:

- **State persistence**: Variables, session state, or context must survive between commands
- **Interactive prompts**: REPLs that wait for input (Python `>>>`, Node `>`, etc.)
- **Remote sessions**: SSH connections where you run multiple commands
- **Database CLIs**: psql, mysql, sqlite3, mongosh, redis-cli
- **Multi-step workflows**: Sequential operations that depend on prior state
- **Long-running processes**: Servers, watchers, or processes you need to interact with

Do NOT use shelli for:
- One-off commands that don't need state (`ls`, `cat file.txt`, `git status`)
- Commands that complete immediately and don't require follow-up

## Commands Reference

### create - Create a new session

```bash
shelli create <name> [flags]
```

Flags:
- `--cmd "command"`: Command to run (default: user's shell)
- `--env KEY=VALUE`: Set environment variable (repeatable)
- `--cwd /path`: Set working directory (default: your current directory)
- `--cols N`: Terminal columns (default: 80)
- `--rows N`: Terminal rows (default: 24)
- `--tui`: Keep the current screen of a full-screen app, not a log
- `--json`: Output session info as JSON

Examples:
```bash
shelli create myshell                        # default shell
shelli create pyrepl --cmd "python3"         # Python REPL
shelli create node --cmd "node"              # Node.js REPL
shelli create db --cmd "psql -d mydb"        # PostgreSQL
shelli create server --cmd "ssh user@host"   # SSH session
shelli create redis --cmd "redis-cli"        # Redis CLI
shelli create dev --env "DEBUG=1" --cwd /app # with env and working dir
shelli create wide --cols 200 --rows 50      # large terminal
shelli create vim --cmd "vim" --tui          # TUI mode for editors
```

### exec - Send command and wait for result (primary command for AI)

```bash
shelli exec <name> <input> [flags]
```

Sends literal input with a newline and waits for output.

Input is sent exactly as provided - escape sequences like `\n` are NOT interpreted by shelli. They're passed to the shell as-is (the shell may interpret them, e.g., `echo -e`).

For precise control over escape sequences or TUI apps, use `send` instead.

Flags:
- `--settle N`: Wait for N ms of silence (default: 500)
- `--wait "pattern"`: Match a regex against raw or ANSI-stripped output
- `--wait-prompt`: Wait for a text prompt after 300 ms of silence
- `--timeout N`: Max wait time in seconds (default: 10)
- `--strip-ansi`: Remove terminal escape codes from output
- `--json`: Output as JSON with input, output, position fields

Choose one of `--wait`, `--settle`, or `--wait-prompt`.

Examples:
```bash
# Basic execution (waits 500ms for output to settle)
shelli exec pyrepl "print('hello')"

# Longer settle for slow commands
shelli exec db "SELECT * FROM large_table;" --settle 2000

# Wait for a text prompt
shelli exec myshell "ls" --wait-prompt
shelli exec pyrepl "x = 1" --wait-prompt

# Clean output for parsing
shelli exec session "command" --strip-ansi --json

# Long-running with timeout
shelli exec session "slow_command" --settle 5000 --timeout 120

# Escape sequences passed to shell (shell interprets them)
shelli exec myshell "echo -e 'hello\nworld'"
```

### send - Send raw input without waiting

```bash
shelli send <name> <input> [input...]
```

Low-level command for precise control:
- Each argument is sent as a separate write to PTY
- Escape sequences are always interpreted
- No newline added automatically

Use `send` for:
- Sending control characters (Ctrl+C, Ctrl+D)
- Answering prompts without newlines
- TUI apps that need separate input chunks
- Fine-grained control over input timing

Examples:
```bash
shelli send myshell "ls -la\n"          # command with explicit newline
shelli send pyrepl "print('hi')\n"      # to Python with newline
shelli send myshell "\x03"              # Ctrl+C (interrupt)
shelli send myshell "\x04"              # Ctrl+D (EOF)
shelli send myshell "y"                 # 'y' without newline
shelli send tui "hello" "\r"            # TUI: type "hello", then Enter (separate writes)
```

### read - Read session output

```bash
shelli read <name> [flags]
```

**Instant modes** (non-blocking):
- (default): New output since last read
- `--all`: All output from session start

**Streaming mode** (for TUIs):
- `--follow` / `-f`: Continuous output like `tail -f`
- `--follow-ms N`: Poll interval in ms (default: 100)

**Snapshot mode** (TUI only):
- `--snapshot`: Force full redraw via resize, wait for settle, read clean frame
  - Requires `--tui` on create. Incompatible with `--follow`, `--all`, `--wait`, and `--wait-prompt`.
  - Compatible with `--settle` (overrides default 300ms), `--strip-ansi`, `--json`, `--head`, `--tail`, `--timeout`.

**Blocking modes**:
- `--wait "pattern"`: Match a regex against raw or ANSI-stripped output
- `--settle N`: Wait for N ms of silence
- `--wait-prompt`: Wait for a text prompt after 300 ms of silence. TUI sessions do not support this mode.

Choose one blocking mode. Pattern and settle waits start at the later of the selected cursor and the last input.
Prompt waits return output since the last input, even if a previous read returned it.

Other flags:
- `--timeout N`: Max wait time (default: 10s)
- `--strip-ansi`: Remove ANSI escape codes
- `--json`: Output as JSON
- `--cursor "name"`: Named cursor for per-consumer read tracking. Each cursor maintains its own position.

Examples:
```bash
shelli read myshell                    # new output, instant
shelli read myshell --all              # all output, instant
shelli read myshell --follow           # stream continuously (Ctrl+C to stop)
shelli read pyrepl --wait-prompt       # wait for Python prompt
shelli read myshell --settle 300       # wait for 300ms silence
shelli read myshell --strip-ansi       # clean output
shelli read tui-app --snapshot --strip-ansi       # clean TUI frame
shelli read tui-app --snapshot --tail 10          # last 10 lines of TUI
```

### list - List all sessions

```bash
shelli list [--json]
```

Shows name, PID, command, created time, running status.

### info - Get detailed session info

```bash
shelli info <name> [--json]
```

Shows detailed session information: name, state, pid, command, created_at, stopped_at and exit_code (if stopped), uptime, buffer size, read position, terminal dimensions.

### clear - Clear output buffer

```bash
shelli clear <name> [--json]
```

Truncates the output buffer and resets the read position. The session continues running.

### resize - Change terminal dimensions

```bash
shelli resize <name> [--cols N] [--rows N] [--json]
```

At least one of `--cols` or `--rows` must be specified. Omitted dimensions keep their current value.

Examples:
```bash
shelli resize myshell --cols 120 --rows 40   # set both
shelli resize myshell --cols 200             # change only width
```

### stop - Stop session (keep output)

```bash
shelli stop <name> [--json]
```

Terminates the process but keeps output readable. Session stays in list with state "stopped".

### kill - Kill a session

```bash
shelli kill <name> [--json]
```

Terminates the session and cleans up all resources (output and metadata).

## Escape Sequences (for send)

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
| `\x03` | Ctrl+C | Interrupt (SIGINT) - stop running command |
| `\x04` | Ctrl+D | EOF - close stdin, often exits REPL |
| `\x1a` | Ctrl+Z | Suspend (SIGTSTP) |
| `\x1c` | Ctrl+\ | Quit (SIGQUIT) |
| `\x0c` | Ctrl+L | Clear screen |
| `\x09` | Tab | Tab character (completion) |
| `\x7f` | Backspace | Delete previous character |
| `\x15` | Ctrl+U | Kill line (clear current input) |
| `\x17` | Ctrl+W | Kill word (delete previous word) |

## Best Practices

### Prompt waits

Use `--wait-prompt` for shells, REPLs, SSH sessions, and database CLIs.
It looks for a learned prompt or a common prompt ending. The heuristic can miss prompts or match similar text.

### Settle Times

Default settle time is 500ms. Adjust based on expected response time:

| Scenario | Recommended Settle |
|----------|-------------------|
| Simple REPL commands | 300-500ms |
| File operations | 500-1000ms |
| Network operations | 1000-2000ms |
| Database queries | 1000-3000ms |
| Remote SSH commands | 2000-5000ms |

### Wait Patterns

Use `--wait` when you need a specific result or a prompt the heuristic misses:

```bash
# Shell prompts
--wait '\$\s*$'           # bash prompt ending with $
--wait '#\s*$'            # root prompt ending with #
--wait '>\s*$'            # generic prompt ending with >

# REPL prompts
--wait '>>>\s*$'          # Python
--wait '>\s*$'            # Node.js
--wait 'irb.*>\s*$'       # Ruby IRB
--wait 'iex.*>\s*$'       # Elixir

# Database prompts
--wait '=>\s*$'           # psql
--wait 'mysql>\s*$'       # MySQL
--wait 'sqlite>\s*$'      # SQLite

# Custom patterns
--wait 'Password:'        # Password prompt
--wait '\[y/n\]'          # Yes/no prompt
--wait 'Enter.*:'         # Generic input prompt
```

### Session Naming

Use descriptive, collision-free names:

```bash
# Good
shelli create python-data-analysis --cmd "python3"
shelli create ssh-prod-server --cmd "ssh user@prod.example.com"
shelli create postgres-mydb --cmd "psql -d mydb"

# Avoid
shelli create s1 --cmd "python3"  # Not descriptive
shelli create test --cmd "ssh"    # Too generic
```

### Session Lifecycle

1. **Create when needed**: Only create sessions when you actually need persistence
2. **Reuse existing sessions**: Check `shelli list` before creating duplicates
3. **Clean up when done**: Kill sessions when the workflow is complete
4. **Handle stuck sessions**: Use Ctrl+C (`\x03`) to interrupt, Ctrl+D (`\x04`) to exit

## Common Workflow Patterns

### Python REPL

```bash
# Create and wait for prompt
shelli create py --cmd "python3"
shelli read py --wait-prompt

# Execute commands
shelli exec py "import pandas as pd" --wait-prompt
shelli exec py "df = pd.read_csv('data.csv')" --wait-prompt
shelli exec py "df.describe()" --strip-ansi

# Clean up
shelli kill py
```

### SSH Session

```bash
# Create SSH connection
shelli create remote --cmd "ssh user@server.example.com"
shelli read remote --wait-prompt --timeout 30  # wait for login

# Run commands
shelli exec remote "cd /var/log" --wait-prompt
shelli exec remote "tail -n 50 app.log" --strip-ansi
shelli exec remote "grep ERROR app.log | wc -l" --strip-ansi

# Clean up
shelli exec remote "exit"
shelli kill remote
```

### Database CLI

```bash
# Connect to PostgreSQL
shelli create db --cmd "psql -h localhost -U myuser -d mydb"
shelli read db --wait-prompt --timeout 10

# Run queries
shelli exec db "SELECT count(*) FROM users;" --wait-prompt --strip-ansi
shelli exec db "\\dt" --wait-prompt --strip-ansi  # list tables

# Transaction workflow
shelli exec db "BEGIN;" --wait-prompt
shelli exec db "UPDATE users SET active = true WHERE id = 1;" --wait-prompt
shelli exec db "COMMIT;" --wait-prompt

# Clean up
shelli exec db "\\q"
shelli kill db
```

### Interactive Prompt Handling

```bash
# When a command asks for confirmation
shelli send session "rm -i file.txt"
shelli read session --wait '\[y/n\]'
shelli send session "y"  # Answer with newline
shelli read session --settle 500

# Password prompt (be careful with credentials)
shelli send session "sudo command"
shelli read session --wait 'Password:'
shelli send session "password"  # Sends with newline
shelli read session --settle 1000
```

## Error Handling

### Timeout Errors

If commands timeout:
1. Increase `--timeout` value
2. Check if the session is still running (`shelli list`)
3. Try reading current output (`shelli read <name> --all`)
4. Send Ctrl+C to interrupt (`shelli send <name> "\x03"`)

### Stuck Sessions

```bash
# Interrupt current command
shelli send session "\x03"
shelli read session --settle 500

# If still stuck, send EOF
shelli send session "\x04"

# Force kill as last resort
shelli kill session
```

### Session Not Found

```bash
# Check if session exists
shelli list

# Recreate if needed
shelli create session --cmd "command"
```

## Architecture Notes

- **Daemon-based**: First command auto-starts daemon if not running
- **PTY-backed**: Sessions use pseudo-terminals for full terminal emulation
- **Output buffering**: All output is buffered with position tracking
- **Socket communication**: CLI talks to daemon via Unix socket (`/tmp/shelli-{uid}/shelli.sock`)
- **Max output**: Default 10MB buffer per session (configurable via daemon `--max-output`)
- **Per-consumer cursors**: `--cursor` flag (or MCP `cursor` param) allows multiple consumers to independently track read positions on the same session

## Full-screen apps

Create the session with `--tui`. A terminal emulator then keeps the current screen, and `read` returns it:

```bash
shelli create mon --cmd "btop" --tui
shelli read mon --strip-ansi             # current screen
shelli send mon "\e[B" "\r"              # Down, then Enter
shelli read mon --snapshot --strip-ansi  # resize to force a redraw, then read
shelli read mon --follow                 # stream the screen for a person
```

- `--snapshot` sends a resize. Some apps treat it as a key press
- A `--tui` session has no scrollback
- Mouse input is not supported

### Chat-style apps

Some TUI apps use line-based input/output and work with shelli, but may need special handling:

**Example: OpenClaw TUI**

OpenClaw TUI (`openclaw tui`) is a chat interface for AI agents. It works with shelli by sending message and Enter as separate writes:

```bash
# Step 1: Create SSH session and launch TUI
shelli create openclaw --cmd "ssh user@host"
shelli read openclaw --settle 3000
shelli send openclaw "openclaw tui\n"
shelli read openclaw --settle 3000

# Step 2: Send message then Enter as separate writes
shelli send openclaw "Hello, this is my message" "\r"

# Step 3: Wait for response
sleep 8  # Allow time for AI to respond
shelli read openclaw --strip-ansi
```

**Why separate writes?**

TUI apps often buffer input and only submit when Enter is pressed as a separate keypress event. By using multiple arguments:
1. First arg sends your text
2. Second arg `"\r"` sends carriage return as a separate write, triggering submit

**Pattern for TUIs with input buffers:**
```bash
# Message then Enter as separate writes
shelli send session "your message" "\r"

# If \r doesn't work, try \n
shelli send session "your message" "\n"
```

**Debugging TUI issues:**
1. Read all output: `shelli read session --all --strip-ansi`
2. Look for status lines showing "idle" or "connected"
3. Check if your message appears in input area vs chat history
4. If stuck, try Ctrl+C: `shelli send session "\x03"`
