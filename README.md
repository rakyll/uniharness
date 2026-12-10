# uniharness

uniharness is a server that exposes a coding agent behind the
`ax.v1alpha1.AgentService` gRPC API (defined in
[`api/v1alpha1/agent_service.proto`](api/v1alpha1/agent_service.proto)). It
supports Antigravity, Claude Code and Codex.

## Install

```sh
go install github.com/rakyll/uniharness/cmd/uniharness@latest
```

The chosen agent CLI (`agy`, `claude` or `codex`) must be installed and logged
in.

## Run

```sh
uniharness -agent claude -workdir ~/my-code
```

uniharness listens on `127.0.0.1:7777` (h2c when TLS is unset; pass `-tls-cert`
and `-tls-key` for TLS). Without `-agent`, it picks the first installed CLI in
order (`agy`, `claude`, `codex`).

Open http://127.0.0.1:7777/ui/ for an embedded web UI backed by a private
`/ui/api/` HTTP/SSE bridge (disable with `-disallow-ui`).

## Use

```sh
# Send an input. The first input creates a session and returns immediately:
grpcurl -plaintext -import-path api/v1alpha1 -proto agent_service.proto \
  -d '{"input":{"text":"Summarize this repo"},"permission_mode":"PERMISSION_MODE_ACCEPT_EDITS"}' \
  127.0.0.1:7777 ax.v1alpha1.AgentService/Send

# Stream events from that session:
grpcurl -plaintext -import-path api/v1alpha1 -proto agent_service.proto \
  -d '{"session_id":"5f0c9d4e-…"}' \
  127.0.0.1:7777 ax.v1alpha1.AgentService/StreamEvents
```

## RPCs

| RPC | Description |
|---|---|
| `Send` | Send an input to a session, creating it if needed |
| `GetSession` | Get a session's current state |
| `StreamEvents` | Replay retained events after `since_seq` and follow live events |
| `Cancel` | Cancel the running input or compaction |
| `AnswerPermission` | Allow or deny a pending permission request |
| `CompactSession` | Compact the agent's conversation |
| `DeleteSession` | Close and remove the session |

Standard gRPC health checking (`grpc.health.v1.Health`) is also registered.
See [SPEC.md](SPEC.md) for server behavior, limits and agent details.

## Flags

| Flag | Default | Description |
|---|---|---|
| `-addr` | `127.0.0.1:7777` | Listen address |
| `-agent` | first installed | Default agent for gRPC sessions: `agy`, `claude` or `codex` |
| `-workdir` | current directory | Directory the agent works in |
| `-allow-bypass` | `false` | Allow `PERMISSION_MODE_BYPASS` |
| `-input-timeout` | `30m` | Maximum time for one input or compaction |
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
