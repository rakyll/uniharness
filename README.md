# uniharness

**One API in front of Antigravity, Claude Code and Codex.**

uniharness is a server that exposes a coding agent behind the
`ax.v1alpha1.AgentService` gRPC API (defined in
[`api/v1alpha1/agent_service.proto`](api/v1alpha1/agent_service.proto)). It
supports Antigravity, Claude Code and Codex.

It is a convenience layer for switching between coding agents and for
building applications that do not depend on any one of them. Some agent
features may lag behind the agents' own releases or be limited.

![uniharness web UI](docs/ui.gif)

## Why

Every coding agent is driven differently. Each has its own command line, its
own output format and its own way of asking for permission. An application
built on one of them has to be rewritten to use another.

uniharness puts the same interface in front of all of them. You write your
client once, and it works with whichever agent is doing the work. You can
choose the agent when you start a session, and you can hand a session to a
different agent later without changing your code.

Whatever the agent does comes back as one stream of events. You see what it
wrote, what it was thinking, which tools it used and how many tokens it
spent. When the agent wants to edit a file or run a command, it asks, and
your application decides whether to let it.

Sessions are saved, so you can come back to one later. An agent that has been
idle is stopped to free resources and starts again when you send it something
new.

A web interface is included, so you can try all of this in a browser before
writing any code.

## Quick start

Install uniharness. At least one agent CLI (`agy`, `claude` or `codex`) must
be installed and logged in.

```sh
go install github.com/rakyll/uniharness/cmd/uniharness@latest
```

Start it in the directory the agent should work in:

```sh
uniharness -workdir ~/my-code
```

Then open http://127.0.0.1:7777/ui/ and send a message.

uniharness listens on `127.0.0.1:7777` (h2c when TLS is unset; pass `-tls-cert`
and `-tls-key` for TLS). Without `-agent`, it picks the first installed CLI in
order (`agy`, `claude`, `codex`).

## API

```sh
# Create a session (pass -H 'x-agent: …' for agy, claude or codex to override -agent):
grpcurl -plaintext -H 'x-agent: claude' -import-path api/v1alpha1 -proto agent_service.proto \
  -d '{}' 127.0.0.1:7777 ax.v1alpha1.AgentService/CreateSession

# Send an input to that session (returns immediately in SESSION_STATE_RUNNING):
grpcurl -plaintext -import-path api/v1alpha1 -proto agent_service.proto \
  -d '{"session_id":"5f0c9d4e-…","input":{"text":"Summarize this repo"},"permission_mode":"PERMISSION_MODE_ACCEPT_EDITS"}' \
  127.0.0.1:7777 ax.v1alpha1.AgentService/Send

# Stream events from that session:
grpcurl -plaintext -import-path api/v1alpha1 -proto agent_service.proto \
  -d '{"session_id":"5f0c9d4e-…"}' \
  127.0.0.1:7777 ax.v1alpha1.AgentService/StreamEvents

# Hand the same session to another agent for the next input:
grpcurl -plaintext -H 'x-agent: codex' -import-path api/v1alpha1 -proto agent_service.proto \
  -d '{"session_id":"5f0c9d4e-…","input":{"text":"Run the tests"}}' \
  127.0.0.1:7777 ax.v1alpha1.AgentService/Send
```

Generate a client for your language from
[`agent_service.proto`](api/v1alpha1/agent_service.proto); the Go client is in
[`api/v1alpha1`](api/v1alpha1).

## RPCs

| RPC | Description |
|---|---|
| `CreateSession` | Create an idle session |
| `Send` | Send an input (with per-input `permission_mode`) to an existing session |
| `GetSession` | Get a session's current state |
| `StreamEvents` | Replay retained events after `since_seq` and follow live events |
| `Cancel` | Cancel the running input or compaction |
| `AnswerPermission` | Allow or deny a pending permission request |
| `CompactSession` | Compact the agent's conversation |
| `DeleteSession` | Close and remove the session |

Standard gRPC health checking (`grpc.health.v1.Health`) is also registered.

## Events

`StreamEvents` returns one of these per event, each with a sequence number
and a time.

| Event | Meaning |
|---|---|
| `state` | The session's state changed |
| `input` | The input the session accepted |
| `output` | Assistant text: a full block or a delta, depending on the agent |
| `thinking` | Reasoning content, when the agent exposes it |
| `tool_use` | The agent started a tool call |
| `tool_result` | A tool call finished |
| `permission_request` | The agent asks to use a tool |
| `permission_response` | The decision on a permission request |
| `error` | The agent reported an error |

## Permission modes

Each `Send` carries a `permission_mode`.

| Mode | Behavior |
|---|---|
| `PERMISSION_MODE_ASK` | Every permission request is forwarded to the client, which answers it with `AnswerPermission`. The default. |
| `PERMISSION_MODE_ACCEPT_EDITS` | File edits in the agent's working directory are approved automatically |
| `PERMISSION_MODE_BYPASS` | Everything is approved automatically. Requires `-allow-bypass`. |

## Web UI

The embedded UI at `/ui/` is a full client for the API, backed by a private
`/ui/api/` HTTP/SSE bridge (disable it with `-disallow-ui`).

- Pick the agent and the permission mode for each message.
- See what the agent is doing as it works, and allow or deny its requests.
- Read each turn as a timeline: a ribbon shows where the time went, and any
  segment opens the raw event in the inspector.
- Queue messages while the agent is busy.
- Jump between sessions and actions from the keyboard with Cmd/Ctrl+K.
- Copy any request as a `grpcurl` command.

## Docker

```sh
make docker WORKDIR=$HOME/my-code
```

This builds an image with the agent CLIs installed and runs it on
http://127.0.0.1:7777/ui/ with `WORKDIR` mounted. It passes `GEMINI_API_KEY`,
`ANTHROPIC_API_KEY` and `OPENAI_API_KEY` from your environment.

## Flags

| Flag | Default | Description |
|---|---|---|
| `-addr` | `127.0.0.1:7777` | Listen address |
| `-agent` | first installed | Default agent for gRPC sessions: `agy`, `claude` or `codex` |
| `-workdir` | current directory | Directory the agent works in |
| `-allow-bypass` | `false` | Allow `PERMISSION_MODE_BYPASS` |
| `-run-timeout` | `30m` | Maximum time for one run (input or compaction) |
| `-config-dir` | `~/.uniharness` | Where uniharness keeps its files, such as sessions (`none` keeps them in memory) |
| `-agent-idle-timeout` | `10m` | Stop a session's agent process after it has been idle this long |
| `-disallow-ui` | `false` | Do not serve the web UI under `/ui/` |
| `-tls-cert`, `-tls-key` | | Serve TLS |
| `-agy-bin`, `-claude-bin`, `-codex-bin` | from `PATH` | Agent binaries |

## Security

The API has no authentication. Anyone who can reach it can run agents on your
machine, so keep it on `127.0.0.1`. The embedded web UI bridge enforces local
`Host` headers and `Content-Type: application/json` on `POST` requests.

## License

Apache 2.0. See [LICENSE](LICENSE).
