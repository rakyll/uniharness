#!/usr/bin/env bash
# demo.sh: a guided tour of the openh API.
#
# By default it builds openh, starts it on a random local port with a
# throwaway workdir root, runs every feature against a real harness, and
# shuts it down again.
#
#   scripts/demo.sh                    # pick the first installed harness
#   HARNESS=claude scripts/demo.sh     # or choose one: claude | codex | antigravity
#   BASE=http://127.0.0.1:7777 OPENH_TOKEN=... scripts/demo.sh   # use a running server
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
	local args=(-sS -X "$method" -H "Authorization: Bearer $TOKEN" -w '\nHTTP %{http_code}\n')
	[ -n "$body" ] && args+=(-H 'Content-Type: application/json' -d "$body")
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
	step "Starting openh"
	ROOT=$(mktemp -d /tmp/openh-demo.XXXXXX)
	PORT=$((20000 + RANDOM % 20000))
	TOKEN=$(python3 -c 'import secrets; print(secrets.token_hex(32))')
	BASE=http://127.0.0.1:$PORT
	go build -o bin/openh ./cmd/openh
	OPENH_TOKEN=$TOKEN ./bin/openh -addr 127.0.0.1:$PORT -root "$ROOT" -allow-mcp-stdio 2>"$ROOT/.openh.log" &
	SERVER_PID=$!
	trap 'kill $SERVER_PID 2>/dev/null; wait $SERVER_PID 2>/dev/null; rm -rf "$ROOT"' EXIT
	for _ in $(seq 50); do curl -sf "$BASE/healthz" >/dev/null && break; sleep 0.1; done
	note "openh -addr 127.0.0.1:$PORT -root $ROOT -allow-mcp-stdio   (log: $ROOT/.openh.log)"
else
	TOKEN=${OPENH_TOKEN:?set OPENH_TOKEN when using BASE}
	ROOT=""
fi

# ---- 1. health and auth ----------------------------------------------------------
step "1. Health check (no auth needed)"
show "curl $BASE/healthz"
curl -sS "$BASE/healthz"

step "2. Every /v1 call needs the bearer token"
show "curl $BASE/v1/sessions   # no token"
curl -sS -w 'HTTP %{http_code}\n' "$BASE/v1/sessions"

# ---- 2. harnesses ------------------------------------------------------------------
step "3. List harnesses, whether each is installed, and their capabilities"
api GET /v1/harnesses

if [ -z "${HARNESS:-}" ]; then
	HARNESS=$(curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/harnesses" | python3 -c '
import sys, json
hs = [h["name"] for h in json.load(sys.stdin)["harnesses"] if h["available"]]
print(hs[0] if hs else "")')
fi
[ -n "$HARNESS" ] || { echo "no harness installed (claude, codex or agy)"; exit 1; }
note "Using harness: $HARNESS"

# ---- 3. sessions -------------------------------------------------------------------
step "4. Create a session"
OUT=$(api POST /v1/sessions "{\"harness\":\"$HARNESS\",\"permission_mode\":\"plan\"}")
echo "$OUT"
SID=$(echo "$OUT" | sed '$d' | json id)

step "5. Send an input (default mode): blocks until the harness is done"
api POST "/v1/sessions/$SID" '{"input":"Remember the number 42. Reply with just OK."}'

step "6. Send another input in stream mode: Server-Sent Events while the harness works"
note "The session resumes the same harness conversation, so it remembers 42."
show "curl -N -X POST /v1/sessions/$SID -d '{\"input\":\"...\",\"mode\":\"stream\"}'"
curl -sSN -H "Authorization: Bearer $TOKEN" \
	-d '{"input":"What number did I ask you to remember? Reply with just the number.","mode":"stream"}' \
	"$BASE/v1/sessions/$SID" | sse

step "7. Send an input in async mode: returns 202 immediately"
api POST "/v1/sessions/$SID" '{"input":"Write a long, detailed essay about the history of computing, at least 1500 words.","mode":"async"}'

step "8. One input at a time: another input gets 409 while the session is running"
api POST "/v1/sessions/$SID" '{"input":"hello"}'

step "9. The session reports that it is running"
api GET "/v1/sessions/$SID" | grep -E '"(status|input)"|HTTP'

step "10. Cancel the in-flight input"
sleep 2
api POST "/v1/sessions/$SID/cancel"
for _ in $(seq 100); do
	ST=$(curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/v1/sessions/$SID" | json status)
	[ "$ST" != running ] && break
	sleep 0.2
done

step "11. The session keeps the latest result as last_result"
api GET "/v1/sessions/$SID"

step "12. Replay the whole session event log (resumable with ?after=SEQ)"
note "session_status = session state; status = progress on each input; the rest come from the harness."
show "curl -N /v1/sessions/$SID/events?after=0"
curl -sSN --max-time 3 -H "Authorization: Bearer $TOKEN" "$BASE/v1/sessions/$SID/events?after=0" 2>/dev/null | sse || true

# ---- 4. MCP ------------------------------------------------------------------------
step "13. Per-session MCP servers"
MCP="{\"openhtest\":{\"command\":\"python3\",\"args\":[\"$REPO/scripts/testdata/mcp_echo_server.py\"]}}"
OUT=$(api POST /v1/sessions "{\"harness\":\"$HARNESS\",\"mcp_servers\":$MCP}")
echo "$OUT"
MSID=$(echo "$OUT" | sed '$d' | json id)
if [ -n "$MSID" ]; then
	note "Only server names are exposed (mcp_servers above). Asking the agent to call the tool:"
	api POST "/v1/sessions/$MSID" '{"input":"Call the secret_word tool from the openhtest MCP server and reply with exactly what it returns."}' |
		grep -E '"(status|output|error)"|HTTP'
	note "(Expected answer: OCTARINE-42. Managed/enterprise CLI policies may block MCP servers.)"
	api DELETE "/v1/sessions/$MSID" >/dev/null
else
	note "$HARNESS has no per-session MCP support (see capabilities.mcp in step 3)."
fi

# ---- 5. validation -----------------------------------------------------------------
step "14. Input validation"
api POST /v1/sessions "{\"harness\":\"$HARNESS\",\"workdir\":\"/etc\"}"
api POST /v1/sessions "{\"harness\":\"$HARNESS\",\"permission_mode\":\"bypass\"}"
api POST /v1/sessions "{\"harness\":\"$HARNESS\",\"model\":\"--dangerously-skip-permissions\"}"
api POST "/v1/sessions/$SID" '{"input":"hi","mode":"wait"}'
note "Inputs can only be sent to an existing session, by its id:"
api POST /v1/sessions/ses_doesnotexist '{"input":"hi"}'
api POST /v1/sessions "{\"harness\":\"$HARNESS\",\"input\":\"hi\"}"
api PUT /v1/sessions

# ---- 6. teardown -------------------------------------------------------------------
step "15. List sessions"
api GET /v1/sessions

step "16. Delete the session: watchers get session_status closed"
show "curl -N /v1/sessions/$SID/events?after=<latest>  (in the background)"
LAST=$(curl -sSN --max-time 2 -H "Authorization: Bearer $TOKEN" "$BASE/v1/sessions/$SID/events?after=0" 2>/dev/null |
	sed -n 's/^id: //p' | tail -1 || true)
curl -sSN -H "Authorization: Bearer $TOKEN" "$BASE/v1/sessions/$SID/events?after=${LAST:-0}" | sse &
WATCH=$!
sleep 0.5
api DELETE "/v1/sessions/$SID"
wait $WATCH 2>/dev/null || true
api GET "/v1/sessions/$SID"

step "Done"
