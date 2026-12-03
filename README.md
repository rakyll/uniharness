# openh

**openh** is an open source server that wraps popular coding agents
behind a single, session-based HTTP API. Run Claude Code, OpenAI Codex, and the
Antigravity CLI through the same endpoints, event stream, and session model.

| Agent | `agent` id | CLI | Headless invocation |
|---|---|---|---|
| Claude Code | `claude` | `claude` | `claude -p --output-format stream-json --verbose [--resume ID]` (input on stdin) |
| OpenAI Codex | `codex` | `codex` | `codex exec --json [...] [resume ID] -- INPUT` |
| Antigravity CLI | `antigravity` | `agy` | `agy --print=INPUT --output-format stream-json [--conversation ID]` |

Each agent keeps its own conversation state. openh tracks it internally and
resumes it on every input, so a session works as one continuous conversation.

## Quick start

```sh
go install github.com/rakyll/openh/cmd/openh@latest   # or `go install ./cmd/openh` from a checkout

# Sessions may only use workdirs under the given roots (default: cwd).
openh -root ~/src
```

```sh
# The first input creates the session. Without an id in the URL, openh
# generates a UUID and returns it as session_id.
curl -s --json '{"agent":"claude","workdir":"/Users/me/src/app","input":"Summarize this repo"}' \
  localhost:7777/v1/sessions
# → {"session_id":"5f0c9d4e-…","status":"completed","input":"…","output":"…",…}

# Or pick the session id yourself
curl -s --json '{"agent":"claude","input":"Summarize this repo"}' \
  localhost:7777/v1/sessions/my-app

# Follow-up inputs only need the session id
curl -s --json '{"input":"Now add tests"}' localhost:7777/v1/sessions/my-app

# Or stream the agent's events while it works
curl -N --json '{"input":"Run the tests","mode":"stream"}' localhost:7777/v1/sessions/my-app
```

See [`scripts/demo.sh`](scripts/demo.sh) for a guided tour of every feature.
It installs openh, starts it on a random local port, runs everything against
an installed agent (`AGENT=claude|codex|antigravity`), then cleans up.
[`scripts/smoke.sh`](scripts/smoke.sh) is a shorter end-to-end check.

## API

| Method | Path | Description |
|---|---|---|
| `GET` | `/healthz` | Liveness check |
| `GET` | `/v1/agents` | List agents, whether each is installed, and their capabilities |
| `POST` | `/v1/sessions` | Send the first input of a new session with a generated id |
| `POST` | `/v1/sessions/{id}` | Send an input to session `{id}`, creating it on its first input |
| `GET` | `/v1/sessions/{id}` | Get a session |
| `POST` | `/v1/sessions/{id}/cancel` | Interrupt the input the session is working on |
| `POST` | `/v1/sessions/{id}/permission` | Approve or deny a pending permission request |
| `GET` | `/v1/sessions/{id}/events` | SSE stream of all session events (`?after=SEQ` or `Last-Event-ID`) |
| `DELETE` | `/v1/sessions/{id}` | Close the session, canceling any in-flight input |

### Send an input

There is no separate step to create a session: a session is created by its
first input.

```json
POST /v1/sessions/{id}        // or POST /v1/sessions to get a generated UUID
{
  "input": "Summarize this repo",     // required
  "mode": "default",                  // default | background | stream

  // Session configuration, used when this input creates the session:
  "agent": "codex",                 // required on the first input: claude | codex | antigravity
  "workdir": "/abs/path",             // optional; must be under a -root (default: the first root)
  "model": "gpt-5-codex",             // optional; passed through to the CLI
  "permission_mode": "accept_edits",  // default | plan | accept_edits | ask | bypass
  "mcp_servers": { … },               // optional; see "MCP servers" below
  "env": { "ANTHROPIC_API_KEY": "…" }  // optional; see "Environment variables" below
}
```

* **First input:** if no session `{id}` exists yet, or you post to
  `/v1/sessions`, openh creates the session from the configuration fields
  (`agent` is required) and sends it the input. If the input or the
  configuration is invalid, nothing is created.
* **Later inputs:** only `input` (and `mode`) are needed. You may repeat
  configuration fields, for example from a stateless client, but they must
  match the session or the request fails with `409 conflict`.
* **One agent per session:** a session stays bound to the agent its
  first input chose, because the conversation lives inside that agent.
  Sending `"agent"` with a different value returns `409 conflict`; start a
  new session to use another agent.
* **Session ids:** a generated id is a random UUID. Your own ids may be 1–128
  letters, digits, `.`, `_` or `-`, starting with a letter or digit.
* **Modes:**
  * `default` (or omitted): blocks until the agent is done and returns the result.
  * `background`: returns `202` right away with a `running` result. Poll
    `GET /v1/sessions/{id}` (`status`, `last_result`) or watch `/events`.
  * `stream`: responds with SSE of the session's events until the agent is
    done with this input.

  Every response carries a `Location: /v1/sessions/{id}` header, so a stream
  that created a session tells you its id up front.
* **One input at a time:** sending another while the session is `running`
  returns `409 busy`; `POST /v1/sessions/{id}/cancel` interrupts it.

The result looks like this, and the session keeps the latest one as
`last_result`:

```json
{
  "session_id": "5f0c9d4e-…",
  "status": "completed",            // running | completed | failed | canceled
  "input": "Summarize this repo",
  "output": "…",                    // the agent's final answer
  "usage": { "input_tokens": 1200, "output_tokens": 300, "total_tokens": 1500 },
  "error": "…",                     // on failed / canceled
  "started_at": "…", "ended_at": "…"
}
```

`permission_mode` maps to each CLI's own flags:

| openh | Claude Code | Codex | Antigravity |
|---|---|---|---|
| `default` | *(none)* | *(none: read-only sandbox)* | *(none)* |
| `plan` | `--permission-mode plan` | `--sandbox read-only` | `--mode plan` |
| `accept_edits` | `--permission-mode acceptEdits` | `--full-auto` | `--mode accept-edits` |
| `ask` | `--input-format stream-json --permission-prompt-tool stdio` | *(not supported)* | runs `agy acp` instead of print mode |
| `bypass` | `--dangerously-skip-permissions` | `--dangerously-bypass-approvals-and-sandbox` | `--dangerously-skip-permissions` |

`bypass` is rejected unless the server was started with `-allow-bypass`.
`ask` is described in [Permission approvals](#permission-approvals).

### Permission approvals

With `"permission_mode": "ask"`, every time the agent wants to use a tool
that needs permission, openh pauses the agent and asks the API client:

1. A `permission_request` event is published, and the request appears in the
   session's `pending_permissions`:

   ```json
   {"type": "permission_request", "request_id": "2c1f…", "status": "pending",
    "tool": "Bash", "text": "make deploy", "input": {"command": "make deploy"}}
   ```

2. The client answers it:

   ```json
   POST /v1/sessions/{id}/permission
   { "request_id": "2c1f…", "decision": "allow" }          // or "deny"
   { "request_id": "2c1f…", "decision": "deny", "message": "Not on Fridays." }
   ```

   `message` is optional and is shown to the agent when it is denied.

3. A `permission_response` event records the decision (`status` is `allowed`
   or `denied`) and the agent continues.

If nobody answers before the input ends (cancel, `-input-timeout`, or the
session is deleted), the request is denied. Use `mode: "background"` or
`"stream"` for inputs in `ask` mode, so the client is free to answer while the
input is running.

| Agent | Supported | How |
|---|---|---|
| Claude Code | ✅ | The CLI's stream-json control protocol (`--permission-prompt-tool stdio`), the same one the Claude Agent SDK uses for `canUseTool` |
| Antigravity | ✅ | The [Agent Client Protocol](https://agentclientprotocol.com): openh runs `agy acp` and answers its `session/request_permission` calls |
| Codex | ❌ | `codex exec` never asks for approval |

`GET /v1/agents` reports `capabilities.approvals` for each agent.

> [!NOTE]
> Rules configured in the CLI itself still apply first. For example, Claude
> Code's `allow` rules or a `PermissionRequest` hook in `~/.claude/settings.json`
> can answer a prompt before it reaches openh.

### Sessions

`GET /v1/sessions/{id}` returns:

| Field | Description |
|---|---|
| `id` | Session id |
| `agent`, `workdir`, `model`, `permission_mode` | As configured by the first input (`workdir` with symlinks resolved) |
| `mcp_servers` | Names of the session's MCP servers (configs are never returned) |
| `env` | Names of the session's environment variables (values are never returned) |
| `status` | `idle`, `running` or `closed` |
| `last_result` | Result of the most recent input |
| `pending_permissions` | Permission requests waiting for an answer (`permission_mode: "ask"`): `request_id`, `tool`, `title`, `input`, `created_at` |
| `created_at`, `updated_at` | RFC 3339 timestamps |

### Environment variables

`env` on the first input sets environment variables for the session's
agent process, on top of openh's own environment (same names are
overridden). Use it, for example, to give each session its own credentials:

```json
POST /v1/sessions
{ "agent": "claude", "env": { "ANTHROPIC_API_KEY": "sk-ant-…" }, "input": "…" }
```

* Names must be valid variable names; at most 64 per session.
* Variables that would run code in the agent regardless of its
  `permission_mode` are rejected: `LD_*`, `DYLD_*`, `NODE_OPTIONS`,
  `BASH_ENV`, `ENV`, `PROMPT_COMMAND`, `PYTHONSTARTUP`, `PERL5OPT`, `RUBYOPT`.
* Values are kept in memory only. `GET /v1/sessions/{id}` returns the names,
  never the values, and they are not logged.
* Agents can read their own environment, for example by running `env` with
  shell access.

### MCP servers

Sessions can bring their own MCP servers. Set them on the first input, using
the common `mcpServers` shape under the key `mcp_servers`:

```json
POST /v1/sessions
{
  "agent": "claude",
  "input": "Look up the deploy docs",
  "mcp_servers": {
    "docs":   { "url": "https://mcp.example.com/mcp", "headers": { "Authorization": "Bearer …" } },
    "sqlite": { "command": "sqlite-mcp-server", "args": ["/data/app.db"], "env": { "READONLY": "1" } }
  }
}
```

* `type` is `http` (Streamable HTTP; needs `url`, optional `headers`) or
  `stdio` (needs `command`, optional `args` and `env`). If you leave it out,
  openh infers it from whether `url` is set.
* Stdio servers run commands on the host, so they are rejected unless the
  server was started with `-allow-mcp-stdio`.
* `GET /v1/sessions/{id}` lists only the server names, never their config.

| Agent | Supported | How openh passes the servers |
|---|---|---|
| Claude Code | ✅ | `--mcp-config <temp file>`, added to your existing MCP servers |
| Codex | ✅ | `-c mcp_servers.<name>.*` overrides |
| Antigravity | ❌ | `agy` only reads its global `~/.gemini/config/mcp_config.json`. Inputs that set `mcp_servers` for it are rejected. |

`GET /v1/agents` reports `capabilities.mcp` for each agent.

### Events

`GET /v1/sessions/{id}/events` streams everything that happens in a session
as Server-Sent Events. Every event has the same envelope, whichever agent
produced it:

```json
{
  "seq": 12, "time": "…",
  "type": "text",
  "text": "…", "tool": "…", "status": "…", "error": "…", "usage": {…},
  "raw": { …original agent JSON line… }
}
```

| `type` | Meaning |
|---|---|
| `status` | The session's status changed (see below) |
| `text` | Assistant text (a full block or a delta, depending on the agent) |
| `thinking` | Reasoning content, when the agent exposes it |
| `tool_use` / `tool_result` | The agent started or finished a tool call |
| `result` | The agent's final answer |
| `error` | The agent reported an error |
| `permission_request` / `permission_response` | The agent asked to use a tool, and the client's decision (see [Permission approvals](#permission-approvals)) |

`status` events report every change in the session's status:

| `status` | When | Other fields |
|---|---|---|
| `running` | The session accepted an input | `text` holds the input |
| `completed` | The agent finished the input successfully | `text` holds the output; `usage` |
| `failed` | The agent errored or timed out | `error` holds the reason |
| `canceled` | The input was canceled | `error` |
| `idle` | The session accepts a new input | |
| `closed` | The session was deleted or expired. This is the last event; streams end after it | |

Sending one input produces: `status: running` → agent events →
`status: completed` → `status: idle`.

`raw` always holds the untouched agent event, so agent-specific details
are never lost.

## Server flags

| Flag | Default | |
|---|---|---|
| `-addr` | `127.0.0.1:7777` | Listen address. Keep it on loopback: the API has no authentication |
| `-root` | cwd | Allowed workdir root (repeatable) |
| `-allow-bypass` | `false` | Allow `permission_mode: bypass` |
| `-allow-mcp-stdio` | `false` | Allow sessions to configure stdio MCP servers |
| `-max-sessions` | `100` | Maximum number of live sessions |
| `-idle-ttl` | `24h` | Close sessions idle for longer than this |
| `-input-timeout` | `30m` | Maximum time an agent may spend on one input |
| `-rate-limit` | `20` | Requests per second per client IP |
| `-tls-cert`, `-tls-key` | | Serve HTTPS |
| `-claude-bin`, `-codex-bin`, `-agy-bin` | PATH | Override agent binaries |

The agent CLIs must already be installed and logged in for the user that
runs openh. openh passes its environment through to them.

## Security model

openh hands coding agents access to your machine, and its API has **no
authentication**. Anything that can reach the port can send inputs, so only
run it where everyone who can reach it is trusted.

* **Loopback by default:** openh listens on `127.0.0.1`. Binding to any other
  address logs a warning.
* **Web pages are kept out:** requests whose `Host` is not `localhost` or an IP
  address are rejected, which stops DNS rebinding. POSTs must be
  `application/json`, which browsers cannot send cross-site without a CORS
  preflight that openh never approves, so pages cannot start or cancel work.
  No CORS headers are sent, so pages cannot read responses either.
* **Not protected:** other local users and processes on the machine, and
  anyone who can reach a non-loopback address.
* **No shell:** agents are started with `execve` from a fixed set of
  binaries. Inputs go to the CLI on stdin, after `--`, or bound to
  `--print=`, so an input can never be read as a flag. Model and session IDs
  are checked against an allow-list of characters.
* **Workdir confinement:** workdirs must be absolute, existing directories.
  After symlinks are resolved they must sit inside a `-root`, so `..` and
  symlink escapes are rejected.
* **Least privilege:** the most permissive agent mode (`bypass`) is off unless
  you pass `-allow-bypass`. Stdio MCP servers, which run local commands, are
  off unless you pass `-allow-mcp-stdio`.
* **MCP secrets:** session info only shows MCP server names, never their
  headers or env. Claude Code gets its MCP config through a temp file (mode
  0600) that is deleted after each input. Codex only takes MCP servers as
  `-c` flags, so their secrets are visible in the local process list.
* **Hardening:** per-IP rate limiting, a 2 MiB request body limit, a 1 MiB
  input limit, strict JSON decoding (unknown fields are rejected),
  method-restricted routes, `nosniff`, `X-Frame-Options: DENY`, a CSP of
  `default-src 'none'`, `Cache-Control: no-store`, and no CORS headers.

## Layout

```
cmd/openh/            server entrypoint and flags
internal/harness/     agent adapter interface, subprocess runner, adapters
                      (claude.go, codex.go, antigravity.go, acp.go)
internal/session/     session manager, inputs and results, event log, pub/sub
internal/server/      HTTP handlers, SSE, request checks, rate limiting
```

## Roadmap

* Persist sessions across restarts (only native session IDs need to survive)
* More agents (Cursor agent, Aider, OpenCode, Amp, ...)
* Multi-user auth (OIDC) with per-user session ownership

## License

Apache License 2.0. See [LICENSE](LICENSE).
