# uniharness

uniharness is a server that runs coding agents behind one HTTP API. It supports
Antigravity, Claude Code and Codex.

## Install

```sh
go install github.com/rakyll/uniharness/cmd/uniharness@latest
```

The agent CLIs (`agy`, `claude`, `codex`) must be installed and logged in.

## Run

```sh
uniharness -workdir ~/my-code
```

uniharness listens on `127.0.0.1:7777`. Agents work in `-workdir`.

Open http://127.0.0.1:7777/ui/ for a web UI: start sessions, chat with
agents, watch their activity and approve permission requests.

## Use

```sh
# Send an input. The first input creates a session:
curl --json '{"agent":"claude","input":"Summarize this repo"}' localhost:7777/v1/sessions
# {"session_id":"5f0c9d4e-…","status":"completed","input":"Summarize this repo","output":"…"}

# Continue the conversation with the session id:
curl --json '{"input":"Now add tests"}' localhost:7777/v1/sessions/5f0c9d4e-…

# You can also choose the session id yourself:
curl --json '{"agent":"codex","input":"Fix the build"}' localhost:7777/v1/sessions/my-session
```

## API

| Method | Path | |
|---|---|---|
| `POST` | `/v1/sessions` | Send the first input of a new session |
| `POST` | `/v1/sessions/{id}` | Send an input (creates session `{id}` if it doesn't exist) |
| `GET` | `/v1/sessions/{id}` | Get a session |
| `GET` | `/v1/sessions/{id}/events` | Stream the session's events (SSE) |
| `POST` | `/v1/sessions/{id}/cancel` | Cancel the current input |
| `POST` | `/v1/sessions/{id}/permission` | Answer a permission request |
| `DELETE` | `/v1/sessions/{id}` | Close the session |
| `GET` | `/v1/agents` | List agents and what they support |

See [SPEC.md](SPEC.md) for request fields, events, permissions and errors.

## Flags

| Flag | Default | |
|---|---|---|
| `-addr` | `127.0.0.1:7777` | Listen address |
| `-workdir` | current directory | Directory the agents work in |
| `-allow-agents` | all agents | Agents sessions may use, comma-separated, e.g. `claude,codex` |
| `-allow-bypass` | `false` | Allow `permission_mode: bypass` |
| `-allow-mcp-stdio` | `false` | Allow stdio MCP servers |
| `-input-timeout` | `30m` | Maximum time for one input |
| `-config-dir` | `~/.uniharness` | Where uniharness keeps its files, such as sessions (`none` keeps them in memory) |
| `-agent-idle-timeout` | `10m` | Stop a session's agent process after it has been idle this long |
| `-disallow-ui` | `false` | Do not serve the web UI |
| `-tls-cert`, `-tls-key` | | Serve HTTPS |
| `-agy-bin`, `-claude-bin`, `-codex-bin` | from `PATH` | Agent binaries |

## Security

The API has no authentication. Anyone who can reach it can run agents on your
machine, so keep it on `127.0.0.1`. uniharness rejects requests from web pages.

## Demo

[`scripts/demo.sh`](scripts/demo.sh) starts uniharness and walks through every
feature with an installed agent.

## License

Apache 2.0. See [LICENSE](LICENSE).
