#!/bin/sh
# Smoke test against a running openh server.
# Usage: OPENH_TOKEN=... scripts/smoke.sh [harness] [base_url]
set -eu
H=${1:-antigravity}
BASE=${2:-http://127.0.0.1:7777}
AUTH="Authorization: Bearer ${OPENH_TOKEN:?set OPENH_TOKEN}"

echo "== harnesses"
curl -sf -H "$AUTH" "$BASE/v1/harnesses"

echo "== create $H session"
SID=$(curl -sf -H "$AUTH" -d "{\"harness\":\"$H\",\"permission_mode\":\"plan\"}" "$BASE/v1/sessions" |
	sed -n 's/^  "id": "\(.*\)",$/\1/p')
echo "session: $SID"

echo "== input 1 (default mode)"
curl -sf -H "$AUTH" -d '{"input":"Remember the number 42. Reply with just OK."}' "$BASE/v1/sessions/$SID"

echo "== input 2 (stream)"
curl -sfN -H "$AUTH" -d '{"input":"What number did I ask you to remember? Reply with just the number.","mode":"stream"}' \
	"$BASE/v1/sessions/$SID" | grep -E '^event: |"text"' | cut -c1-200

echo "== session"
curl -sf -H "$AUTH" "$BASE/v1/sessions/$SID"

curl -sf -X DELETE -H "$AUTH" "$BASE/v1/sessions/$SID" && echo "deleted $SID"
