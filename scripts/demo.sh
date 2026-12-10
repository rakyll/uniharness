#!/usr/bin/env bash
# demo.sh: a guided tour of the uniharness API.
#
# By default it installs uniharness (go install), starts it on a random local port with a
# throwaway workdir, runs every feature against a real agent, and
# shuts it down again.
#
#   scripts/demo.sh                    # pick the first installed agent
#   AGENT=claude scripts/demo.sh     # or choose one: claude | codex | agy
#   BASE=http://127.0.0.1:7777 scripts/demo.sh   # use a running server
#
# Requires: go (unless BASE is set), curl, python3.
set -euo pipefail

cd "$(dirname "$0")/.."
REPO=$(pwd)

# ---- pretty output -----------------------------------------------------------
if [ -t 1 ]; then B=$'\e[1m'; D=$'\e[2m'; G=$'\e[32m'; C=$'\e[36m'; R=$'\e[0m'; else B= D= G= C= R=; fi
step() { printf '\n%s━━ %s%s\n' "$B$C" "$*" "$R"; }
note() { printf '%s%s%s\n' "$D" "$*" "$R"; }
show() { printf "%s$ %s%s\n" "$G" "$*" "$R" >&2; }

# api METHOD PATH [JSON]: prints the response body, then "HTTP <code>".
api() {
	local method=$1 path=$2 body=${3:-}
	show "curl -X $method $path${body:+ -d '$body'}"
	local args=(-sS -X "$method" -w '\nHTTP %{http_code}\n')
	[ "$method" = POST ] && args+=(-H 'Content-Type: application/json')
	[ -n "$body" ] && args+=(-d "$body")
	curl "${args[@]}" "$BASE$path"
}

# json FIELD: reads JSON on stdin and prints one top-level field.
json() { python3 -c 'import sys,json; print(json.load(sys.stdin).get(sys.argv[1], ""))' "$1"; }

# Condenses an SSE stream into one line per event.
sse() {
	python3 -u -c '
import sys, json
for line in sys.stdin:
    if not line.startswith("data: "):
        continue
    e = json.loads(line[6:])
    seq, typ = e["seq"], e["type"]
    extra = e.get("status") or e.get("tool") or ""
    text = (e.get("text") or e.get("error") or "").replace("\n", " ")
    print(f"  #{seq:<4} {typ:<15} {extra:<10} {text[:70]}")
'
}

# ---- server --------------------------------------------------------------------
if [ -z "${BASE:-}" ]; then
	step "Starting uniharness"
	ROOT=$(mktemp -d /tmp/uniharness-demo.XXXXXX)
	PORT=$((20000 + RANDOM % 20000))
	BASE=http://127.0.0.1:$PORT
	go install ./cmd/uniharness
	GOBIN=$(go env GOBIN)
	UNIHARNESS=${GOBIN:-$(go env GOPATH)/bin}/uniharness
	"$UNIHARNESS" -addr 127.0.0.1:$PORT -workdir "$ROOT" -config-dir none -allow-mcp-stdio 2>"$ROOT/.uniharness.log" &
	SERVER_PID=$!
	trap 'kill $SERVER_PID 2>/dev/null; wait $SERVER_PID 2>/dev/null; rm -rf "$ROOT"' EXIT
	for _ in $(seq 50); do curl -sf "$BASE/healthz" >/dev/null && break; sleep 0.1; done
	note "uniharness -addr 127.0.0.1:$PORT -workdir $ROOT -config-dir none -allow-mcp-stdio   (log: $ROOT/.uniharness.log)"
else
	:
	ROOT=""
fi

# ---- 1. health and auth ----------------------------------------------------------
step "1. Health check"
show "curl $BASE/healthz"
curl -sS "$BASE/healthz"

step "2. No token needed, but web pages are kept out"
note "Requests under a foreign Host name (DNS rebinding) are rejected:"
show "curl -H 'Host: evil.example' $BASE/v1/sessions"
curl -sS -H 'Host: evil.example' -w 'HTTP %{http_code}\n' "$BASE/v1/sessions"
note "POSTs must be JSON, which web pages cannot send cross-site:"
show "curl -H 'Content-Type: text/plain' -d '{...}' $BASE/v1/sessions"
curl -sS -H 'Content-Type: text/plain' -d '{"agent":"x","input":"hi"}' -w 'HTTP %{http_code}\n' "$BASE/v1/sessions"

# ---- 2. agents ------------------------------------------------------------------
step "3. List agents and whether each is installed"
api GET /v1/agents

if [ -z "${AGENT:-}" ]; then
	AGENT=$(curl -sS "$BASE/v1/agents" | python3 -c '
import sys, json
names = [h["name"] for h in json.load(sys.stdin)["agents"] if h["available"]]
print(names[0] if names else "")')
fi
[ -n "$AGENT" ] || { echo "no agent installed (claude, codex or agy)"; exit 1; }
note "Using agent: $AGENT"

# ---- 3. sessions -------------------------------------------------------------------
step "4. The first input creates the session (no id given, so uniharness generates a UUID)"
OUT=$(api POST /v1/sessions "{\"agent\":\"$AGENT\",\"permission_mode\":\"accept_edits\",\"input\":\"Remember the number 42. Reply with just OK.\"}")
echo "$OUT"
SID=$(echo "$OUT" | sed '$d' | json session_id)

step "5. The session now exists"
api GET "/v1/sessions/$SID"

step "6. Follow-up input in stream mode: only the session id is needed"
note "The session resumes the same agent conversation, so it remembers 42."
show "curl -N -X POST /v1/sessions/$SID -d '{\"input\":\"...\",\"mode\":\"stream\"}'"
curl -sSN -H 'Content-Type: application/json' \
	-d '{"input":"What number did I ask you to remember? Reply with just the number.","mode":"stream"}' \
	"$BASE/v1/sessions/$SID" | sse

step "7. Compact the agent's conversation to free up its context window"
note "The agent summarizes the conversation so far. The session and its events stay."
api POST "/v1/sessions/$SID/compactions"

step "8. Send an input in background mode: returns 202 immediately"
api POST "/v1/sessions/$SID" '{"input":"Write a long, detailed essay about the history of computing, at least 1500 words.","mode":"background"}'

step "9. One input at a time: another input gets 409 while the session is running"
api POST "/v1/sessions/$SID" '{"input":"hello"}'

step "10. The session reports that it is running"
api GET "/v1/sessions/$SID" | grep -E '"(status|input)"|HTTP'

step "11. Cancel the in-flight input"
sleep 2
api POST "/v1/sessions/$SID/cancel"
for _ in $(seq 100); do
	ST=$(curl -sS "$BASE/v1/sessions/$SID" | json status)
	[ "$ST" != running ] && break
	sleep 0.2
done

step "12. The session keeps the latest result as last_result"
api GET "/v1/sessions/$SID"

step "13. Replay the whole session event log (resumable with ?since=SEQ)"
note "status = session status changes; the rest come from the agent."
show "curl -N /v1/sessions/$SID/events?since=0"
curl -sSN --max-time 3 "$BASE/v1/sessions/$SID/events?since=0" 2>/dev/null | sse || true

step "14. Choose your own session id: the first input to an unknown id creates it"
api POST /v1/sessions/demo-build-42 "{\"agent\":\"$AGENT\",\"permission_mode\":\"accept_edits\",\"input\":\"Reply with just the word ready.\"}" |
	grep -E '"(session_id|status|output)"|HTTP'
note "Repeating matching configuration is fine; changing it is a conflict:"
api POST /v1/sessions/demo-build-42 '{"permission_mode":"accept_edits","input":"hi"}'
api DELETE /v1/sessions/demo-build-42 >/dev/null

# ---- 4. MCP ------------------------------------------------------------------------
step "15. Per-session MCP servers, set on the first input"
MCP="{\"uniharnesstest\":{\"command\":\"python3\",\"args\":[\"$REPO/scripts/testdata/mcp_echo_server.py\"]}}"
note "Without a permission_mode the session asks before each tool call, so the input runs"
note "in background mode and the demo allows the MCP tool call (step 16 covers approvals)."
OUT=$(api POST /v1/sessions "{\"agent\":\"$AGENT\",\"mcp_servers\":$MCP,\"mode\":\"background\",\"input\":\"Call the secret_word tool from the uniharnesstest MCP server and reply with exactly what it returns.\"}")
echo "$OUT" | grep -E '"(session_id|status|error|code|message)"|HTTP'
MSID=$(echo "$OUT" | sed '$d' | json session_id)
if [ -n "$MSID" ]; then
	for _ in $(seq 600); do
		REQ=$(curl -sS "$BASE/v1/sessions/$MSID" | python3 -c '
import sys, json
d = json.load(sys.stdin); print((d.get("pending_permissions") or [{}])[0].get("id", "") if d["status"] == "running" else "-")')
		[ "$REQ" = "-" ] && break
		[ -n "$REQ" ] && api POST "/v1/sessions/$MSID/permission" "{\"id\":\"$REQ\",\"decision\":\"allow\"}"
		sleep 0.5
	done
	api GET "/v1/sessions/$MSID" | grep -E '"(status|output|error)"'
	note "(Expected output: OCTARINE-42. Managed/enterprise CLI policies may block MCP servers.)"
	note "Only server names are exposed on the session:"
	api GET "/v1/sessions/$MSID" | grep -A2 -E '"mcp_servers"'
	api DELETE "/v1/sessions/$MSID" >/dev/null
else
	note "The session was not created; see the error above."
fi

# ---- 4b. permission approvals ------------------------------------------------------
step "16. Permission approvals: permission_mode \"ask\" forwards tool prompts to the API"
ASK_FILE="${ROOT:-/tmp}/approved-by-api.txt"
api POST /v1/sessions/demo-approvals "{\"agent\":\"$AGENT\",\"permission_mode\":\"ask\",\"mode\":\"background\",\"input\":\"Use your shell tool to run exactly: echo approved > $ASK_FILE . Then reply DONE.\"}" |
	grep -E '"status"|HTTP'
REQ=""
for _ in $(seq 600); do
	REQ=$(curl -sS "$BASE/v1/sessions/demo-approvals" | python3 -c '
import sys, json
d = json.load(sys.stdin); print((d.get("pending_permissions") or [{}])[0].get("id", "") if d["status"] == "running" else "-")')
	[ -n "$REQ" ] && break
	sleep 0.5
done
if [ "$REQ" != "-" ] && [ -n "$REQ" ]; then
	note "The agent is paused, waiting for an answer:"
	api GET /v1/sessions/demo-approvals | grep -A8 '"pending_permissions"'
	api POST /v1/sessions/demo-approvals/permission "{\"id\":\"$REQ\",\"decision\":\"allow\"}"
	for _ in $(seq 600); do
		[ "$(curl -sS "$BASE/v1/sessions/demo-approvals" | json status)" = idle ] && break
		sleep 0.5
	done
	api GET /v1/sessions/demo-approvals | grep -E '"(status|output)"'
	note "File written by the approved command: $(cat "$ASK_FILE" 2>/dev/null || echo '(none)')"
	show "curl -N /v1/sessions/demo-approvals/events   # permission events"
	curl -sSN --max-time 2 "$BASE/v1/sessions/demo-approvals/events" 2>/dev/null | sse | grep -E 'permission|status' || true
else
	note "No permission prompt reached uniharness (the CLI's own rules or hooks may have answered it)."
fi
api DELETE /v1/sessions/demo-approvals >/dev/null

# ---- 5. validation -----------------------------------------------------------------
step "17. Input validation: invalid first inputs create nothing"
api POST /v1/sessions '{"input":"hi"}'
api POST /v1/sessions "{\"agent\":\"$AGENT\",\"workdir\":\"/etc\",\"input\":\"hi\"}" # a server setting, not a field
api POST /v1/sessions "{\"agent\":\"$AGENT\",\"permission_mode\":\"bypass\",\"input\":\"hi\"}"
api POST /v1/sessions "{\"agent\":\"$AGENT\",\"model\":\"--dangerously-skip-permissions\",\"input\":\"hi\"}"
api POST "/v1/sessions/$SID" '{"input":"hi","mode":"wait"}'
api PUT /v1/sessions

# ---- 6. teardown -------------------------------------------------------------------
step "18. Delete the session: watchers get status closed"
show "curl -N /v1/sessions/$SID/events?since=<latest>  (in the background)"
LAST=$(curl -sSN --max-time 2 "$BASE/v1/sessions/$SID/events?since=0" 2>/dev/null |
	sed -n 's/^id: //p' | tail -1 || true)
curl -sSN "$BASE/v1/sessions/$SID/events?since=${LAST:-0}" | sse &
WATCH=$!
sleep 0.5
api DELETE "/v1/sessions/$SID"
wait $WATCH 2>/dev/null || true
api GET "/v1/sessions/$SID"

step "Done"
