# uniharness API specification

Version: `ax.v1alpha1` (server `0.1.0-dev`)

uniharness exposes one coding agent (Antigravity, Claude Code or Codex, chosen
with `-agent`) through the `ax.v1alpha1.AgentService` gRPC service defined in
[`api/v1alpha1/agent_service.proto`](api/v1alpha1/agent_service.proto). A
**session** is a conversation with that agent in one working directory.
Clients send **inputs** to a session; the agent processes one input at a time
and publishes its activity as **events**.

## Transport

- Default address: `127.0.0.1:7777` (configurable with `-addr`).
- Without `-tls-cert` and `-tls-key`, uniharness serves plaintext HTTP/2
  (h2c). With both flags set, it serves TLS.
- Standard gRPC health checking (`grpc.health.v1.Health`) reports `SERVING`
  for `""` and `ax.v1alpha1.AgentService`.
- Unless started with `-disallow-ui`, uniharness multiplexes an embedded web
  UI at `/ui/` (with a private HTTP/SSE bridge under `/ui/api/`) on the same
  listener. All three agents (`agy`, `claude`, `codex`) remain selectable and
  switchable from the UI. The UI routes are not part of the public API and
  require a `Host` header of `localhost` or an IP address (plus
  `Content-Type: application/json` on `POST`).
- With `-disallow-ui`, uniharness serves gRPC directly without an HTTP
  handler.

## Service contract

RPC signatures, message fields and enums match
[`api/v1alpha1/agent_service.proto`](api/v1alpha1/agent_service.proto).

| RPC | Behavior |
|---|---|
| `Send` | Accepts an input (creating the session when it does not exist) and returns the `Session` in `STATUS_RUNNING` without waiting for the agent. |
| `GetSession` | Returns the session snapshot. |
| `StreamEvents` | Replays retained events with `seq` greater than `since_seq`, then streams live events until `STATUS_CLOSED`. |
| `Cancel` | Cancels the input or compaction in progress. |
| `AnswerPermission` | Allows or denies a pending permission request when the session uses `PERMISSION_MODE_ASK`. |
| `CompactSession` | Compacts the agent's conversation and waits until the compaction finishes. |
| `DeleteSession` | Cancels any work in progress, denies pending permission requests, emits `STATUS_CLOSED` and removes the session. |

### Validation and tenancy

- `atespace`: defaults to `"default"` when empty. Any other value fails with
  `INVALID_ARGUMENT`.
- `session_id`: must be a 36-character hyphenated UUID (`8-4-4-4-12` hex
  digits). On `Send`, an empty `session_id` creates a session with a generated
  UUID (v4). On all other RPCs, `session_id` is required.
- `input.text`: required, not blank, at most 1 MiB, and contains no NUL bytes.
- `permission_mode`: defaults to `PERMISSION_MODE_ASK` on the first input. On
  later inputs it must be `PERMISSION_MODE_UNSPECIFIED` or match the session's
  mode; otherwise `Send` fails with `FAILED_PRECONDITION`.
- `since_seq`: must be a non-negative integer.
- `decision`: must be `PERMISSION_DECISION_ALLOW` or
  `PERMISSION_DECISION_DENY`.
- `message`: at most 4,096 bytes.

### Errors

| gRPC code | When |
|---|---|
| `INVALID_ARGUMENT` | Missing or invalid field, non-UUID `session_id`, unsupported `atespace`, disallowed `PERMISSION_MODE_BYPASS`, unknown or unavailable agent, or compacting before any input has reached the agent |
| `NOT_FOUND` | Session or pending permission request does not exist |
| `FAILED_PRECONDITION` | Session is busy (`Send`, `CompactSession`), idle (`Cancel`), closed, or created with a different `permission_mode` |
| `RESOURCE_EXHAUSTED` | `StreamEvents` consumer fell behind the 512-event send buffer; reconnect with the last received `seq` |
| `UNAVAILABLE` | Server is shutting down while streaming a persisted session |
| `INTERNAL` | Unexpected server error |

## Events

Every event carries a 1-based contiguous `seq` and a UTC `time`. One input
produces:

```
STATUS_RUNNING → input → agent events (thinking, output, tool_use, tool_result, error, permission_request, permission_response) → STATUS_COMPLETED | STATUS_FAILED | STATUS_CANCELED → STATUS_IDLE
```

- A compaction produces the same `status` sequence with `compaction: true` on
  its starting and terminal `status` events and no `input` event.
- If an input completes with final output text and the agent emitted no
  streamed `output` event, uniharness emits one `output` event before
  `STATUS_COMPLETED`.
- Deleting a session emits `STATUS_CLOSED` as its final event and ends active
  streams.

## Permission modes

| `PermissionMode` | Antigravity | Claude Code | Codex |
|---|---|---|---|
| `PERMISSION_MODE_ASK` | ACP mode `default` | `--input-format stream-json --permission-prompt-tool stdio` | `codex app-server`, approval policy `untrusted`, sandbox `workspace-write` |
| `PERMISSION_MODE_ACCEPT_EDITS` | ACP mode `accept-edits` | `--permission-mode acceptEdits` | `--sandbox workspace-write` |
| `PERMISSION_MODE_BYPASS` | `agy acp --dangerously-skip-permissions` | `--dangerously-skip-permissions` | `--dangerously-bypass-approvals-and-sandbox` |

`PERMISSION_MODE_BYPASS` is rejected unless uniharness runs with
`-allow-bypass`.

## Compaction

How each agent compacts:

| Agent | Compaction |
|---|---|
| `agy` | The `/compact` command, sent as an ACP prompt |
| `claude` | The `/compact` command, sent as a message |
| `codex` | `thread/compact/start` of `codex app-server`, in every permission mode |

- The session stays in `STATUS_RUNNING` during a compaction.
- Compactions are bounded by `-input-timeout` (default 30 minutes).

## Session lifecycle

- A session processes one input or compaction at a time.
- An input that runs longer than `-input-timeout` (default 30 minutes) fails
  with error `"timed out"`.
- For Antigravity, Claude Code and Codex in `PERMISSION_MODE_ASK`, a session
  reuses its agent process across inputs until canceled, timed out, deleted,
  or idle for `-agent-idle-timeout` (default 10 minutes).
- Every session works in `-workdir` (default: the directory uniharness was
  started in, with symlinks resolved).
- Sessions are stored under `<config-dir>/sessions` (default `~/.uniharness`,
  or in memory with `-config-dir none`) with mode `0700` directories and mode
  `0600` files.
- On restart, only sessions matching the server's `-workdir` are restored. An
  input running during a crash is marked failed with error
  `"uniharness restarted"`.

## Limits

| Limit | Value |
|---|---|
| Inbound gRPC message (and UI bridge request body) | 2 MiB |
| `input.text` | 1 MiB |
| `atespace` | `"default"` only |
| `session_id` | 36-character UUID |
| Permission `message` | 4,096 bytes |
| Retained events per session | 10,000 events |
| Per-subscriber live stream buffer | 512 events |
| Input and compaction duration | `-input-timeout` (default 30 minutes) |
