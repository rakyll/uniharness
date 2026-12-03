#!/bin/sh
# Smoke test against a running openh server.
# Usage: scripts/smoke.sh [agent] [base_url]
set -eu
H=${1:-antigravity}
BASE=${2:-http://127.0.0.1:7777}
JSON="Content-Type: application/json"

echo "== agents"
curl -sf "$BASE/v1/agents"

echo "== input 1 (default mode; creates the $H session)"
OUT=$(curl -sf -H "$JSON" -d "{\"agent\":\"$H\",\"permission_mode\":\"accept_edits\",\"input\":\"Remember the number 42. Reply with just OK.\"}" "$BASE/v1/sessions")
echo "$OUT"
SID=$(echo "$OUT" | sed -n 's/^  "session_id": "\(.*\)",$/\1/p')
echo "session: $SID"

echo "== input 2 (stream)"
curl -sfN -H "$JSON" -d '{"input":"What number did I ask you to remember? Reply with just the number.","mode":"stream"}' \
	"$BASE/v1/sessions/$SID" | grep -E '^event: |"text"' | cut -c1-200

echo "== session"
curl -sf "$BASE/v1/sessions/$SID"

curl -sf -X DELETE "$BASE/v1/sessions/$SID" && echo "deleted $SID"
