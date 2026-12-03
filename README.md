# openh

openh is a server that runs coding agents behind one HTTP API. It supports
Claude Code, Codex and Antigravity.

## Install

```sh
go install github.com/rakyll/openh/cmd/openh@latest
```

The agent CLIs (`claude`, `codex`, `agy`) must be installed and logged in.

## Run

```sh
openh -root ~/src
```

Or, from a checkout: `make serve` (set `ROOT`, `ADDR` or `FLAGS` to change the
defaults, e.g. `make serve ROOT=~/src`).

openh listens on `127.0.0.1:7777`. Agents can only work in directories under
`-root`.

Open http://127.0.0.1:7777/ui/ for a web UI: start sessions, chat with
agents, watch their activity and approve permission requests.

## Use

Send an input. The first input creates a session:

```sh
curl --json '{"agent":"claude","input":"Summarize this repo"}' localhost:7777/v1/sessions
```

```json
{"session_id":"5f0c9d4e-…","status":"completed","input":"Summarize this repo","output":"…"}
```

Continue the conversation with the session id:

```sh
curl --json '{"input":"Now add tests"}' localhost:7777/v1/sessions/5f0c9d4e-…
```

You can also choose the session id yourself:

```sh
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

### Input

| Field | |
|---|---|
| `input` | The prompt. Required. |
| `mode` | `default` waits for the result, `background` returns right away, `stream` streams events. |

The first input of a session also sets its configuration. Later inputs can
leave these out:

| Field | |
|---|---|
| `agent` | `claude`, `codex` or `antigravity`. Required on the first input. |
| `workdir` | Directory to work in, under `-root`. |
| `model` | Model name, passed to the agent. |
| `permission_mode` | `ask` (default), `accept_edits` or `bypass`. |
| `env` | Environment variables for the agent, e.g. API keys. |
| `mcp_servers` | MCP servers for the agent (Claude Code and Codex). |

A session handles one input at a time and always uses the agent it started
with. Sessions are stored in `~/.openh/sessions` and survive restarts.

### Events

`GET /v1/sessions/{id}/events` streams what happens in a session:
`status`, `text`, `thinking`, `tool_use`, `tool_result`, `result`, `error`,
`permission_request` and `permission_response`. Every event includes the
agent's original output in `raw`.

### Permissions

With `"permission_mode": "ask"`, openh asks you before the agent uses a tool.
Pending requests show up in the session's `pending_permissions` and as
`permission_request` events. Answer them with:

```sh
curl --json '{"id":"…","decision":"allow"}' localhost:7777/v1/sessions/{id}/permission
```

Supported by Claude Code and Antigravity.

See [SPEC.md](SPEC.md) for the full API specification.

## Flags

| Flag | Default | |
|---|---|---|
| `-addr` | `127.0.0.1:7777` | Listen address |
| `-root` | current directory | Directory agents may work in (repeatable) |
| `-allow-bypass` | `false` | Allow `permission_mode: bypass` |
| `-allow-mcp-stdio` | `false` | Allow stdio MCP servers |
| `-input-timeout` | `30m` | Maximum time for one input |
| `-sessions-dir` | `~/.openh/sessions` | Where sessions are stored (`none` keeps them in memory) |
| `-idle-ttl` | `24h` | Delete sessions that have been idle this long |
| `-process-idle-ttl` | `10m` | Stop a session's agent process after it has been idle this long |
| `-max-sessions` | `100` | Maximum number of sessions |
| `-rate-limit` | `20` | Requests per second per client |
| `-tls-cert`, `-tls-key` | | Serve HTTPS |
| `-claude-bin`, `-codex-bin`, `-agy-bin` | from `PATH` | Agent binaries |

## Security

The API has no authentication. Anyone who can reach it can run agents on your
machine, so keep it on `127.0.0.1`. openh rejects requests from web pages.

## Demo

[`scripts/demo.sh`](scripts/demo.sh) starts openh and walks through every
feature with an installed agent.

## License

Apache 2.0. See [LICENSE](LICENSE).
