# openh

**openh** is an open source server that wraps popular coding-agent harnesses
behind a single, session-based HTTP API. Run Claude Code, OpenAI Codex, and the
Antigravity CLI through the same endpoints, event stream, and session model.

| Harness | `harness` id | CLI | Headless invocation |
|---|---|---|---|
| Claude Code | `claude` | `claude` | `claude -p --output-format stream-json --verbose [--resume ID]` (input on stdin) |
| OpenAI Codex | `codex` | `codex` | `codex exec --json [...] [resume ID] -- INPUT` |
| Antigravity CLI | `antigravity` | `agy` | `agy --print=INPUT --output-format stream-json [--conversation ID]` |

Each harness keeps its own conversation state. openh tracks it internally and
resumes it on every input, so a session works as one continuous conversation.

## Quick start

```sh
go install github.com/rakyll/openh/cmd/openh@latest   # or `go install ./cmd/openh` from a checkout

# Sessions may only use workdirs under the given roots (default: cwd).
openh -root ~/src
```

The API has no authentication: anyone who can reach the port can run agents
on your machine. Keep openh on loopback (the default). See
[Security model](#security-model).

```sh
# The first input creates the session. Without an id in the URL, openh
# generates a UUID and returns it as session_id.
curl -s --json '{"harness":"claude","workdir":"/Users/me/src/app","input":"Summarize this repo"}' \
  localhost:7777/v1/sessions
# → {"session_id":"5f0c9d4e-…","status":"completed","input":"…","output":"…",…}

# Or pick the session id yourself
curl -s --json '{"harness":"claude","input":"Summarize this repo"}' \
  localhost:7777/v1/sessions/my-app

# Follow-up inputs only need the session id
curl -s --json '{"input":"Now add tests"}' localhost:7777/v1/sessions/my-app

# Or stream the harness's events while it works
curl -N --json '{"input":"Run the tests","mode":"stream"}' localhost:7777/v1/sessions/my-app
```

See [`scripts/demo.sh`](scripts/demo.sh) for a guided tour of every feature.
It installs openh, starts it on a random local port, runs everything against
an installed harness (`HARNESS=claude|codex|antigravity`), then cleans up.
[`scripts/smoke.sh`](scripts/smoke.sh) is a shorter end-to-end check.

## API

There is no authentication. POST requests must use `Content-Type: application/json`
(`curl --json` sets it), and the `Host` header must be `localhost` or an IP address.

| Method | Path | Description |
|---|---|---|
| `GET` | `/healthz` | Liveness check (no auth required) |
| `GET` | `/v1/harnesses` | List harnesses, whether each is installed, and their capabilities |
| `POST` | `/v1/sessions` | Send the first input of a new session with a generated id |
| `POST` | `/v1/sessions/{id}` | Send an input to session `{id}`, creating it on its first input |
| `GET` | `/v1/sessions` | List sessions |
| `GET` | `/v1/sessions/{id}` | Get a session |
| `POST` | `/v1/sessions/{id}/cancel` | Interrupt the input the session is working on |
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
  "harness": "codex",                 // required on the first input: claude | codex | antigravity
  "workdir": "/abs/path",             // optional; must be under a -root (default: the first root)
  "model": "gpt-5-codex",             // optional; passed through to the CLI
  "permission_mode": "accept_edits",  // default | plan | accept_edits | bypass
  "mcp_servers": { … }                // optional; see "MCP servers" below
}
```

* **First input:** if no session `{id}` exists yet, or you post to
  `/v1/sessions`, openh creates the session from the configuration fields
  (`harness` is required) and sends it the input. If the input or the
  configuration is invalid, nothing is created.
* **Later inputs:** only `input` (and `mode`) are needed. You may repeat
  configuration fields, for example from a stateless client, but they must
  match the session or the request fails with `409 conflict`.
* **One harness per session:** a session stays bound to the harness its
  first input chose, because the conversation lives inside that harness.
  Sending `"harness"` with a different value returns `409 conflict`; start a
  new session to use another harness.
* **Session ids:** a generated id is a random UUID. Your own ids may be 1–128
  letters, digits, `.`, `_` or `-`, starting with a letter or digit.
* **Modes:**
  * `default` (or omitted): blocks until the harness is done and returns the result.
  * `background`: returns `202` right away with a `running` result. Poll
    `GET /v1/sessions/{id}` (`status`, `last_result`) or watch `/events`.
  * `stream`: responds with SSE of the session's events until the harness is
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
  "output": "…",                    // the harness's final answer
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
| `bypass` | `--dangerously-skip-permissions` | `--dangerously-bypass-approvals-and-sandbox` | `--dangerously-skip-permissions` |

`bypass` is rejected unless the server was started with `-allow-bypass`.

### Sessions

`GET /v1/sessions/{id}` (and `GET /v1/sessions`) return:

| Field | Description |
|---|---|
| `id` | Session id |
| `harness`, `workdir`, `model`, `permission_mode` | As configured by the first input (`workdir` with symlinks resolved) |
| `mcp_servers` | Names of the session's MCP servers (configs are never returned) |
| `status` | `idle`, `running` or `closed` |
| `last_result` | Result of the most recent input |
| `created_at`, `updated_at` | RFC 3339 timestamps |

### MCP servers

Sessions can bring their own MCP servers. Set them on the first input, using
the common `mcpServers` shape under the key `mcp_servers`:

```json
POST /v1/sessions
{
  "harness": "claude",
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

| Harness | Supported | How openh passes the servers |
|---|---|---|
| Claude Code | ✅ | `--mcp-config <temp file>`, added to your existing MCP servers |
| Codex | ✅ | `-c mcp_servers.<name>.*` overrides |
| Antigravity | ❌ | `agy` only reads its global `~/.gemini/config/mcp_config.json`. Inputs that set `mcp_servers` for it are rejected. |

`GET /v1/harnesses` reports `capabilities.mcp` for each harness.

### Events

`GET /v1/sessions/{id}/events` streams everything that happens in a session
as Server-Sent Events. Every event has the same envelope, whichever harness
produced it:

```json
{
  "seq": 12, "time": "…",
  "type": "text",
  "text": "…", "tool": "…", "status": "…", "error": "…", "usage": {…},
  "raw": { …original harness JSON line… }
}
```

| `type` | Meaning |
|---|---|
| `status` | The session's status changed (see below) |
| `text` | Assistant text (a full block or a delta, depending on the harness) |
| `thinking` | Reasoning content, when the harness exposes it |
| `tool_use` / `tool_result` | The agent started or finished a tool call |
| `result` | The harness's final answer |
| `error` | The harness reported an error |

`status` events report every change in the session's status:

| `status` | When | Other fields |
|---|---|---|
| `running` | The session accepted an input | `text` holds the input |
| `completed` | The harness finished the input successfully | `text` holds the output; `usage` |
| `failed` | The harness errored or timed out | `error` holds the reason |
| `canceled` | The input was canceled | `error` |
| `idle` | The session accepts a new input | |
| `closed` | The session was deleted or expired. This is the last event; streams end after it | |

Sending one input produces: `status: running` → harness events →
`status: completed` → `status: idle`.

`raw` always holds the untouched harness event, so harness-specific details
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
| `-input-timeout` | `30m` | Maximum time a harness may spend on one input |
| `-rate-limit` | `20` | Requests per second per client IP |
| `-tls-cert`, `-tls-key` | | Serve HTTPS |
| `-claude-bin`, `-codex-bin`, `-agy-bin` | PATH | Override harness binaries |

The harness CLIs must already be installed and logged in for the user that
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
* **No shell:** harnesses are started with `execve` from a fixed set of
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
internal/harness/     Harness interface, subprocess runner, adapters
                      (claude.go, codex.go, antigravity.go)
internal/session/     session manager, inputs and results, event log, pub/sub
internal/server/      HTTP handlers, SSE, auth, rate limiting
```

### Adding a harness

Implement `harness.Harness`: build the CLI arguments and write a
`lineParser` that converts its JSONL output into `harness.Event`s. Then register
it in `cmd/openh/main.go`. Parser tests with captured output go in
`internal/harness/harness_test.go`.

## Roadmap

* Persist sessions across restarts (only native session IDs need to survive)
* More harnesses (Cursor agent, Aider, OpenCode, Amp, ...)
* Interactive permission approvals via the API
* Multi-user auth (OIDC) with per-user session ownership

## License

Apache License 2.0. See [LICENSE](LICENSE).
