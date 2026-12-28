---
name: shelli
description: "Keep a terminal session open across calls. Use for several commands over one SSH connection, a Python/Node/Ruby REPL, a database CLI, a debugger, a program that asks questions or needs a real terminal, a server to watch and control, or a full-screen app such as vim, k9s or lazygit. Not for one-off commands."
---

# shelli

A session is a real terminal that stays open between calls. Other agents on this machine can use it too.

**Use it** when a later step needs the same process: a login, variables in a REPL, an open transaction, a question to answer, a screen to navigate.

**Use your normal shell tool** when a command runs, prints and exits: `ls`, `git status`, `npm test`, `kubectl get pods`, `ssh host uptime`.

## With the MCP tools

Use these when they are available. If they are deferred, load `create`, `exec`, `send`, `read` and `manage` together.

```
create  {"name": "db", "command": "psql -d shop"}
exec    {"name": "db", "input": "SELECT count(*) FROM users;"}
manage  {"name": "db", "action": "kill"}
```

- `create` returns the first output, such as the prompt or a login question.
- `exec` types one line and presses Enter. It returns the new output when the prompt is back, so do not call `read` after it.
- `send` types keys and adds no Enter. Answer a question with `["yes", "\\r"]`, interrupt with `["\\x03"]`.
- A note that no prompt was seen means that the program still runs or waits for an answer. Look at the output, then answer it or call `read` with `settle_ms` or `wait_pattern`.
- For a slow command or a server, set `timeout_sec` and a `wait_pattern` that matches the line you need. `create` takes both too. A timeout does not stop the program.
- For long output, call `read` with `search` or `tail`, not `all`.

Full-screen apps need `"tui": true`. Use `send` for all keys there, not `exec`. Each call returns the new screen:

```
create  {"name": "ed", "command": "vim notes.txt", "tui": true}
send    {"name": "ed", "inputs": ["i", "hello", "\\e", ":wq", "\\r"]}
```

## With the CLI

Use this when there are no MCP tools. `shelli <command> --help` lists all flags.

```bash
shelli create db --cmd "psql -d shop"
shelli read db --wait-prompt                                      # wait for the first prompt
shelli exec db "SELECT count(*) FROM users;" --wait-prompt --strip-ansi
shelli send db "\x03"                                             # keys, no Enter added: "y\n" answers a question
shelli read db --wait 'ready' --timeout 60 --strip-ansi           # wait for a text
shelli search db 'ERROR' --around 3 --strip-ansi
shelli kill db
```

- Without `--wait-prompt` or `--wait`, `exec` returns after 500 ms of silence. That is too early for a slow command.
- Full-screen apps: `create --tui`, `send app "\e[B" "\r"`, then `read app --strip-ansi` for the current screen.

## Rules

- Name a session after its job, such as `prod-ssh`. Check `list` before you create one that may exist.
- Kill your sessions when the work is done, even if the program already ended, unless the user wants to keep one. Do not kill sessions that you did not create.
- Do not type passwords or other secrets. Everything you send and read becomes part of your context. Stop and ask the user.
- When a session hangs, send `\x03`, then `\x04`. Kill it last.
