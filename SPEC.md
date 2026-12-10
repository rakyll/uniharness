# uniharness API specification

Version: v1 (server `0.1.0-dev`)

uniharness exposes coding agents (Antigravity, Claude Code, Codex)
through a session-based HTTP API. A **session** is a conversation with one
agent in one working directory. Clients send **inputs** to a session; the
agent processes one input at a time and its activity is published as
**events**.

## Conventions

- Base URL: `http://127.0.0.1:7777` (configurable with `-addr`).
- All request and response bodies are JSON (UTF-8), except the event streams,
  which are [Server-Sent Events](#server-sent-events).
- Timestamps are RFC 3339 strings in UTC, e.g. `"2026-12-03T03:21:06.04495Z"`.
- Optional response fields are omitted when empty.
- Unknown request fields are rejected with `400 invalid_request`.

### Request requirements

| Requirement | Applies to | On violation |
|---|---|---|
| `Host` header is `localhost` or an IP address (with optional port) | All requests | `403 forbidden_host` |
| `Content-Type: application/json` (parameters such as `charset` allowed) | All `POST` requests, including ones without a body | `415 unsupported_media_type` |
| Body is a single JSON object | Endpoints that take a body | `400 invalid_json` |
| Body is at most 2 MiB | Endpoints that take a body | `413 too_large` |

### Errors

Errors use a single shape:

```json
{"error": {"code": "busy", "message": "session is busy with another input"}}
```

| HTTP | `code` | Meaning |
|---|---|---|
| 400 | `invalid_json` | The body is not a single valid JSON object |
| 400 | `invalid_request` | A field is missing, unknown or invalid |
| 403 | `forbidden_host` | The `Host` header is not `localhost` or an IP address |
| 404 | `not_found` | No such session, permission request or route |
| 405 | `method_not_allowed` | The route exists but not for this method |
| 409 | `busy` | The session is already processing an input or a compaction |
| 409 | `conflict` | The input's configuration differs from the existing session's |
| 409 | `not_running` | Nothing to cancel |
| 410 | `closed` | The session is closed |
| 413 | `too_large` | The body exceeds 2 MiB |
| 415 | `unsupported_media_type` | A `POST` without `Content-Type: application/json` |
| 500 | `internal_error` | Unexpected server error |

## Endpoints

| Method | Path | Description |
|---|---|---|
| `GET` | [`/healthz`](#get-healthz) | Liveness check |
| `GET` | `/ui/` | Web UI (`/ui` redirects here). Not part of the API. `404 not_found` when the server runs with `-disallow-ui`. |
| `GET` | [`/v1/agents`](#get-v1agents) | List agents |
| `POST` | [`/v1/sessions`](#post-v1sessions-and-post-v1sessionsid) | Send the first input of a new session (generated id) |
| `POST` | [`/v1/sessions/{id}`](#post-v1sessions-and-post-v1sessionsid) | Send an input to session `{id}`, creating it if needed |
| `GET` | [`/v1/sessions/{id}`](#get-v1sessionsid) | Get a session |
| `GET` | [`/v1/sessions/{id}/events`](#get-v1sessionsidevents) | Stream the session's events |
| `POST` | [`/v1/sessions/{id}/cancel`](#post-v1sessionsidcancel) | Cancel the input being processed |
| `POST` | [`/v1/sessions/{id}/permission`](#post-v1sessionsidpermission) | Answer a permission request |
| `POST` | [`/v1/sessions/{id}/compactions`](#post-v1sessionsidcompactions) | Compact the agent's conversation |
| `DELETE` | [`/v1/sessions/{id}`](#delete-v1sessionsid) | Close the session |

---

### `GET /healthz`

Reports that uniharness is running, and with which settings.

```json
200 OK
{"status": "ok", "version": "0.1.0-dev", "workdir": "/Users/me/my-code"}
```

| Field | Type | Description |
|---|---|---|
| `status` | string | Always `ok` |
| `version` | string | Server version |
| `workdir` | string | Directory every session's agent works in: the server's `-workdir`, with symlinks resolved |

---

### `GET /v1/agents`

Lists the agents sessions may use. With `-allow-agents` (a comma-separated
list such as `claude,codex`; default: all agents), the server offers only
the listed agents and treats the others as unknown.

```json
200 OK
{
  "agents": [
    {
      "name": "claude",
      "display_name": "Claude Code",
      "available": true,
      "binary": "/Users/me/.local/bin/claude"
    }
  ]
}
```

| Field | Type | Description |
|---|---|---|
| `name` | string | Agent id used in requests: `agy`, `claude` or `codex` |
| `display_name` | string | Human readable name |
| `available` | bool | Whether the agent's CLI was found on the server |
| `binary` | string | Path of the CLI, when available |

---

### `POST /v1/sessions` and `POST /v1/sessions/{id}`

Sends an input to a session. There is no separate step to create a session:
a session is created by its first input.

- `POST /v1/sessions` always creates a new session, with a random UUID (v4)
  as its id.
- `POST /v1/sessions/{id}` sends the input to session `{id}`. If it does not
  exist, it is created with that id.

#### Request

```json
{
  "input": "Summarize this repo",
  "mode": "default",
  "agent": "claude",
  "model": "claude-sonnet-5-5",
  "permission_mode": "ask",
  "env": {"ANTHROPIC_API_KEY": "sk-ant-…"},
  "mcp_servers": {"docs": {"url": "https://mcp.example.com/mcp"}}
}
```

| Field | Type | Required | Description |
|---|---|---|---|
| `input` | string | yes | The prompt. Not blank, at most 1 MiB, no NUL bytes. |
| `mode` | string | no | How the response is delivered: `default`, `background` or `stream`. See [modes](#modes). |

The remaining fields are the **session configuration**. They are applied when
the input creates the session:

| Field | Type | Required | Description |
|---|---|---|---|
| `agent` | string | on the first input | `agy`, `claude` or `codex`. The agent must be allowed by `-allow-agents` and available. On a later input, another agent takes over the session. See [switching agents](#switching-agents). |
| `model` | string | no | Model name passed to the agent. At most 128 characters of letters, digits and `-_.:/@[]`; must not start with `-`. Default: the agent's own default. |
| `permission_mode` | string | no | See [permission modes](#permission-modes). Default: `ask`. |
| `env` | object | no | Environment variables for the agent process. See [environment variables](#environment-variables). |
| `mcp_servers` | object | no | MCP servers for the agent. See [MCP servers](#mcp-servers). |

On later inputs the configuration fields may be omitted. If present, each must
match the session (a stateless client may send them on every input);
otherwise the request fails with `409 conflict`. The exception is `agent`: a
different `agent` [switches the session](#switching-agents) to that agent.

If the first input or its configuration is invalid, no session is created.

#### Switching agents

An input to an existing session that names a different `agent` moves the
session to that agent. The input is then handled by the new agent.

```json
{"input": "Review the change you see in the transcript", "agent": "codex"}
```

- The new agent starts a conversation of its own. With this input uniharness gives
  it a **transcript** of the session, built from the session's retained
  [events](#events): every input, the tools the agent used and the agent's
  answer. The transcript is at most 64 KiB; the oldest inputs are left out
  first. Thinking, tool output and
  [compactions](#post-v1sessionsidcompactions) are not included.
- The session's events, [result](#result) and `last_result` hold the input as
  the client sent it, without the transcript.
- `model` is set from this input, because model names belong to an agent.
  Without `model`, the new agent uses its default.
- `permission_mode`, `env` and `mcp_servers` stay as they are.
- The session must be `idle`. While it is `running`, including while a
  permission request waits for an answer, the request fails with `409 busy`
  and the session keeps its agent.
- Switching back to an earlier agent works the same way: that agent starts a
  new conversation and receives the transcript.
- The `status: running` event of every input names the agent that handles it
  in `agent`.

#### Session ids

Client-chosen ids are 1–128 characters of letters, digits, `.`, `_` and `-`,
starting with a letter or digit. Generated ids are random UUIDs.

#### Modes

| `mode` | Response |
|---|---|
| `default` (or omitted) | Waits until the agent is done, then `200` with the [result](#result). If the client disconnects, the input keeps running. |
| `background` | `202` right away with the result in status `running`. Follow progress with [`GET /v1/sessions/{id}`](#get-v1sessionsid) or the [event stream](#get-v1sessionsidevents). |
| `stream` | `200` with a [Server-Sent Events](#server-sent-events) stream of the session's events, starting with the input's `status: running` event and ending after its final `status` event (`completed`, `failed` or `canceled`), or `closed` if the session goes away. |

Every successful response has a `Location: /v1/sessions/{id}` header, so a
client that streams the first input of a new session learns its id up front.

#### Result

```json
{
  "session_id": "5f0c9d4e-2b1a-4c3d-9e8f-0a1b2c3d4e5f",
  "status": "completed",
  "input": "Summarize this repo",
  "output": "This repository is…",
  "usage": {"input_tokens": 1200, "output_tokens": 300, "cached_tokens": 800, "total_tokens": 1500},
  "started_at": "2026-12-03T03:20:42.121684Z",
  "finished_at": "2026-12-03T03:21:06.04495Z"
}
```

| Field | Type | Description |
|---|---|---|
| `session_id` | string | The session the input was sent to |
| `status` | string | `running`, `completed`, `failed` or `canceled` |
| `input` | string | The input |
| `output` | string | The agent's final answer |
| `usage` | object | Token usage, when the agent reports it: `input_tokens`, `output_tokens`, `cached_tokens`, `total_tokens` |
| `error` | string | Why the input `failed` or was `canceled` (e.g. `"canceled"`, `"timed out"`, or the agent's error output) |
| `started_at` | string | When the input was accepted |
| `finished_at` | string | When the agent finished, whether it completed, failed or was canceled |

#### Errors

| Status | When |
|---|---|
| `400 invalid_request` | Missing or invalid `input`, invalid `mode`, missing `agent` on the first input, unknown or unavailable agent, invalid configuration, invalid id |
| `409 busy` | The session is processing another input |
| `409 conflict` | A configuration field other than `agent` differs from the session's |

---

### `GET /v1/sessions/{id}`

```json
200 OK
{
  "id": "5f0c9d4e-2b1a-4c3d-9e8f-0a1b2c3d4e5f",
  "agent": "claude",
  "workdir": "/Users/me/my-code",
  "model": "claude-sonnet-5-5",
  "permission_mode": "ask",
  "mcp_servers": ["docs"],
  "env": ["ANTHROPIC_API_KEY"],
  "status": "running",
  "last_result": {"session_id": "5f0c9d4e-…", "status": "running", "input": "Deploy", "started_at": "…"},
  "pending_permissions": [
    {"id": "2c1f…", "tool": "Bash", "title": "make deploy", "input": {"command": "make deploy"}, "created_at": "…"}
  ],
  "created_at": "2026-12-03T03:20:42.121642Z",
  "updated_at": "2026-12-03T03:21:06.044967Z"
}
```

| Field | Type | Description |
|---|---|---|
| `id` | string | Session id |
| `agent` | string | The session's agent: the one from the first input, or the one it last [switched](#switching-agents) to |
| `workdir` | string | Directory the agent works in: the server's `-workdir`, with symlinks resolved |
| `model` | string | Model from the first input or the last switch, when one was set |
| `permission_mode` | string | [Permission mode](#permission-modes) from the first input |
| `mcp_servers` | string[] | Names of the session's MCP servers. Their configuration is never returned. |
| `env` | string[] | Names of the session's environment variables. Values are never returned. |
| `status` | string | `idle`, `running` or `closed` |
| `last_result` | object | [Result](#result) of the most recent input |
| `pending_permissions` | object[] | Permission requests waiting for an answer: `id`, `tool`, `title`, `input`, `created_at`. See [permissions](#permissions). |
| `created_at` | string | When the session was created |
| `updated_at` | string | When the session last published an event |

`404 not_found` if the session does not exist.

---

### `GET /v1/sessions/{id}/events`

Streams the session's events as [Server-Sent Events](#server-sent-events).
The stream first replays retained past events, then follows new ones. It ends
after the session's `status: closed` event.

To resume after a disconnect, send the last received event id in the
`Last-Event-ID` header, or `?since=SEQ`. Only events with a greater `seq`
are sent. Sessions retain their most recent 10,000 events.

`400 invalid_request` if `since` or `Last-Event-ID` is not a non-negative
integer; `404 not_found` if the session does not exist.

---

### `POST /v1/sessions/{id}/cancel`

Interrupts the input or the
[compaction](#post-v1sessionsidcompactions) the session is processing. It
ends with status `canceled` and the session becomes `idle`. Requires
`Content-Type: application/json`; the body is ignored.

```json
202 Accepted
{"status": "canceling"}
```

`409 not_running` if the session is not processing an input or a compaction;
`404 not_found` if the session does not exist.

---

### `POST /v1/sessions/{id}/permission`

Answers a pending permission request (`permission_mode: "ask"`).

```json
{"id": "2c1f…", "decision": "deny", "message": "Not on Fridays."}
```

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | Id of the pending request (from `pending_permissions` or the `permission_request` event) |
| `decision` | string | yes | `allow` or `deny` |
| `message` | string | no | Reason shown to the agent when denied. At most 4,096 bytes. |

```json
200 OK
{"id": "2c1f…", "decision": "deny"}
```

| Status | When |
|---|---|
| `400 invalid_request` | Missing `id`, invalid `decision`, message too long |
| `404 not_found` | No such session, or no such pending request (unknown, already answered, or expired) |

---

### `POST /v1/sessions/{id}/compactions`

Asks the session's agent for a **compaction**: the agent replaces its
conversation so far with a summary, which frees up its context window. The
session and its [events](#events) stay as they are. The response is sent when
the agent is done. If the client disconnects, the compaction keeps running.
Requires `Content-Type: application/json`; the body is ignored.

```json
200 OK
{
  "session_id": "5f0c9d4e-2b1a-4c3d-9e8f-0a1b2c3d4e5f",
  "status": "completed",
  "usage": {"input_tokens": 2991, "output_tokens": 337, "cached_tokens": 7380, "total_tokens": 10708},
  "started_at": "2026-12-03T03:24:10.295780Z",
  "finished_at": "2026-12-03T03:24:15.601308Z"
}
```

| Field | Type | Description |
|---|---|---|
| `session_id` | string | The session |
| `status` | string | `completed`, `failed` or `canceled` |
| `usage` | object | Tokens the compaction used, when the agent reports them: `input_tokens`, `output_tokens`, `cached_tokens`, `total_tokens` |
| `error` | string | Why the compaction failed or was canceled |
| `started_at` | string | When the compaction started |
| `finished_at` | string | When the compaction ended |

- The session is `running` during a compaction: inputs and other compactions
  fail with `409 busy`, and
  [`POST /v1/sessions/{id}/cancel`](#post-v1sessionsidcancel) cancels it.
- A compaction is not an input: `last_result` keeps the
  [result](#result) of the most recent input.
- A compaction that runs longer than `-input-timeout` (default 30 minutes)
  fails with error `"timed out"`.
- The `status` events of a compaction carry `"compaction": true`. See
  [events](#events).

How each agent compacts:

| Agent | Compaction |
|---|---|
| `agy` | The `/compact` command, sent as an ACP prompt |
| `claude` | The `/compact` command, sent as a message |
| `codex` | `thread/compact/start` of `codex app-server`, in every permission mode |

| Status | When |
|---|---|
| `400 invalid_request` | The agent has no conversation yet: no input has reached it since the session was created or [switched](#switching-agents) to it |
| `404 not_found` | The session does not exist |
| `409 busy` | The session is `running` |
| `410 closed` | The session is closed |

---

### `DELETE /v1/sessions/{id}`

Closes the session: cancels any input or compaction in progress, denies its pending
permission requests, publishes `status: closed` and removes the session.

`204 No Content`, or `404 not_found` if the session does not exist.

## Permission modes

| `permission_mode` | Behavior |
|---|---|
| `ask` | Every permission prompt is forwarded to the client. See [permissions](#permissions). Used when `permission_mode` is omitted. |
| `accept_edits` | File edits in the workdir are approved automatically. |
| `bypass` | Everything is approved automatically. Rejected unless the server runs with `-allow-bypass`. |

How each agent implements them:

| uniharness | Antigravity | Claude Code | Codex |
|---|---|---|---|
| `ask` | ACP mode `default` | `--input-format stream-json --permission-prompt-tool stdio` | `codex app-server`, approval policy `untrusted`, sandbox `workspace-write` |
| `accept_edits` | ACP mode `accept-edits` | `--permission-mode acceptEdits` | `--sandbox workspace-write` |
| `bypass` | `agy acp --dangerously-skip-permissions` | `--dangerously-skip-permissions` | `--dangerously-bypass-approvals-and-sandbox` |

Antigravity always runs as `agy acp` (Agent Client Protocol), which streams
its thinking. In `accept_edits` mode, permission requests it still sends are
denied; these include calls to MCP tools, so use `ask` or `bypass` with
[`mcp_servers`](#mcp-servers). Its MCP servers are passed in the ACP session
setup calls. Claude Code
runs with `--thinking-display summarized`. Codex runs as `codex app-server`
in `ask` mode, where it asks before file changes and before commands it does
not know to be safe, and as `codex exec` in the other modes. Some providers (e.g. Vertex AI)
still send no thinking text, so no `thinking` events appear.

## Permissions

In `permission_mode: "ask"`, when the agent asks to use a tool:

1. The agent is paused. uniharness publishes a `permission_request` event and adds
   the request to the session's `pending_permissions`.
2. The client answers with
   [`POST /v1/sessions/{id}/permission`](#post-v1sessionsidpermission).
3. uniharness publishes a `permission_response` event and the agent continues.

If the input ends before the request is answered, the request is denied. On
cancel or `-input-timeout`, a `permission_response` event with status
`denied` is published; when the session is closed, nothing is published after
`status: closed`.

Rules configured in the agent's own CLI (for example Claude Code allow rules
or hooks) apply first and may answer a prompt before it reaches uniharness.

Inputs in `ask` mode should use `mode: "background"` or `"stream"`, so the
client can answer while the input runs.

## Environment variables

`env` sets environment variables for the session's agent process, on top of
the server's environment (same names are overridden).

- Names match `^[A-Za-z_][A-Za-z0-9_]{0,127}$`; at most 64 variables.
- Values are at most 8,192 bytes and contain no NUL bytes.
- Rejected names, since they would run code regardless of permission mode:
  `LD_*`, `DYLD_*`, `NODE_OPTIONS`, `BASH_ENV`, `ENV`, `PROMPT_COMMAND`,
  `PYTHONSTARTUP`, `PERL5OPT`, `RUBYOPT`.
- Values are never returned or logged. Unless uniharness runs with
  `-config-dir none`, they are stored in the session's files on disk (see
  [session lifecycle](#session-lifecycle)). Agents with shell access can read
  their own environment.

## MCP servers

`mcp_servers` maps server names to configurations, in the common `mcpServers`
shape.

```json
{
  "docs":   {"url": "https://mcp.example.com/mcp", "headers": {"Authorization": "Bearer …"}},
  "sqlite": {"command": "sqlite-mcp-server", "args": ["/data/app.db"], "env": {"READONLY": "1"}}
}
```

| Field | Type | Description |
|---|---|---|
| `type` | string | `http` (Streamable HTTP) or `stdio`. Inferred when omitted: `http` if `url` is set, else `stdio`. |
| `url` | string | `http`: absolute `http` or `https` URL |
| `headers` | object | `http`: request headers. Values contain no line breaks; at most 8,192 bytes. |
| `command` | string | `stdio`: executable to run |
| `args` | string[] | `stdio`: arguments |
| `env` | object | `stdio`: environment variables (names as in [environment variables](#environment-variables)) |

- Names match `^[A-Za-z0-9_-]{1,64}$`; at most 32 servers.
- `http` servers must not set `command`, `args` or `env`; `stdio` servers must
  not set `url` or `headers`.
- `stdio` servers run commands on the server and are rejected unless it runs
  with `-allow-mcp-stdio`.
- The configuration is never returned; sessions only list server names.
  Unless uniharness runs with `-config-dir none`, it is stored in the session's
  files on disk (see [session lifecycle](#session-lifecycle)).

## Events

Every event has the same envelope:

```json
{
  "seq": 12,
  "time": "2026-12-03T03:21:05.9Z",
  "type": "text",
  "text": "…",
  "tool": "…",
  "status": "…",
  "agent": "…",
  "compaction": true,
  "error": "…",
  "id": "…",
  "input": {…},
  "usage": {…},
  "raw": {…}
}
```

| Field | Description |
|---|---|
| `seq` | Sequence number, increasing by one per session event. Used for resuming. |
| `time` | When uniharness published the event |
| `type` | Event type (below) |
| `text` | Text of the event, depending on the type |
| `tool` | Tool name, for tool and permission events |
| `status` | Status, for `status` and permission events |
| `agent` | Agent handling the input, for `status` events with status `running` |
| `compaction` | `true` on the `status` events that start and end a [compaction](#post-v1sessionsidcompactions). Absent on the events of an input. |
| `error` | Error message, for `status` events of failed or canceled inputs |
| `id` | Permission request id, for permission events |
| `input` | Tool arguments, for `permission_request` events |
| `usage` | Token usage, when the agent reports it |
| `raw` | For events produced by the agent: the agent's original JSON output line, unmodified |

| `type` | Fields | Meaning |
|---|---|---|
| `status` | `status`, `text`, `agent`, `compaction`, `error`, `usage` | The session's status changed (below) |
| `text` | `text` | Assistant text: a full block or a delta, depending on the agent |
| `thinking` | `text` | Reasoning content, when the agent exposes it |
| `tool_use` | `tool`, `text` | The agent started a tool call; `text` summarizes it (the command, file path, URL, …) |
| `tool_result` | `tool` | A tool call finished |
| `result` | `text`, `usage` | The agent's final answer for the input |
| `error` | `text` | The agent reported an error |
| `permission_request` | `id`, `tool`, `text` (title), `input`, `status: "pending"` | The agent asks to use a tool |
| `permission_response` | `id`, `tool`, `text` (message), `status: "allowed"` or `"denied"` | The decision |

`status` values:

| `status` | When | Fields |
|---|---|---|
| `running` | The session accepted an input | `text`: the input; `agent`: the agent handling it |
| `completed` | The agent finished the input | `text`: the output; `usage` |
| `failed` | The agent failed or timed out | `error`; `text` if the agent produced output |
| `canceled` | The input was canceled | `error` |
| `idle` | The session accepts a new input | |
| `closed` | The session was closed. Always the last event. | |

One input produces:

```
status: running → agent events (text, tool_use, …) → status: completed → status: idle
```

A [compaction](#post-v1sessionsidcompactions) produces the same sequence. Its
`running` event has `compaction: true` and no `text`, and so does the
`completed`, `failed` or `canceled` event that ends it.

### Server-Sent Events

Event streams use `Content-Type: text/event-stream`. Each event is sent as:

```
id: 12
event: text
data: {"seq":12,"time":"…","type":"text","text":"…","raw":{…}}

```

- `id` is the event's `seq`, and `event` its `type`.
- A comment line (`: ping`) is sent every 15 seconds to keep the connection
  open.
- A client that falls too far behind is disconnected; it can reconnect with
  `Last-Event-ID` without losing retained events.

## Session lifecycle

```
(first input) → running → idle → running → idle → … → closed
```

- A session is `running` while it processes an input or a
  [compaction](#post-v1sessionsidcompactions), and `idle` otherwise.
- A session handles one input or compaction at a time (`409 busy`
  otherwise).
- An input that runs longer than `-input-timeout` (default 30 minutes) fails
  with error `"timed out"`.
- A session stays until the client [deletes](#delete-v1sessionsid) it.
- For Antigravity, Claude Code and Codex in `ask` mode, a session keeps its
  agent process running between inputs, so follow-up inputs skip the agent's
  startup. The process is stopped when an input is canceled or times out,
  when the session is deleted, or after `-agent-idle-timeout` (default 10
  minutes) without inputs; the next input starts a new one that resumes the
  conversation. Codex in the other modes starts a new process for every
  input.
- Every session's agent works in the server's `-workdir` (default: the
  directory uniharness was started in). Clients cannot choose another directory.
- Sessions are stored in the `sessions` directory of `-config-dir` (default
  `~/.uniharness`), one directory per session holding `session.json` and the
  event log `events.jsonl`, and are restored when the server starts. An
  input that was running when the server stopped ends as `canceled` (clean
  shutdown) or `failed` with error `"uniharness restarted"` (crash). Deleting a
  session removes its directory. With `-config-dir none`, sessions live in
  memory only.
- Stored sessions that were created with another `-workdir` are not restored.
  They stay on disk and come back when uniharness runs with that `-workdir` again.
- Session files are readable only by the user running uniharness (directories
  `0700`, files `0600`); they include `env` values and MCP configuration.

## Limits

| Limit | Value |
|---|---|
| Request body | 2 MiB |
| `input` | 1 MiB |
| Session id | 128 characters |
| `model` | 128 characters |
| `env` | 64 variables; values up to 8,192 bytes |
| `mcp_servers` | 32 servers |
| Permission `message` | 4,096 bytes |
| Retained events per session | 10,000 |
| Transcript for a [switched](#switching-agents) agent | 64 KiB |
| Input duration | `-input-timeout` (default 30m) |
