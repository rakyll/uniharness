#!/bin/sh
# Smoke test against a running uniharness gRPC server (requires grpcurl and python3).
# Usage: scripts/smoke.sh [addr]
set -eu
ADDR=${1:-127.0.0.1:7777}
CALL() {
	grpcurl -plaintext -import-path api/v1alpha1 -proto agent_service.proto -d "$2" "$ADDR" "ax.v1alpha1.AgentService/$1"
}

echo "== CreateSession"
OUT=$(CALL CreateSession '{}')
echo "$OUT"
SID=$(printf '%s' "$OUT" | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')
echo "session: $SID"

echo "== Send input 1"
CALL Send "{\"session_id\":\"$SID\",\"permission_mode\":\"PERMISSION_MODE_ACCEPT_EDITS\",\"input\":{\"text\":\"Remember the number 42. Reply with just OK.\"}}"

echo "== GetSession"
CALL GetSession "{\"session_id\":\"$SID\"}"

echo "== StreamEvents"
CALL StreamEvents "{\"session_id\":\"$SID\"}" &
SPID=$!
sleep 2
kill "$SPID" 2>/dev/null || true
wait "$SPID" 2>/dev/null || true

echo "== DeleteSession"
CALL DeleteSession "{\"session_id\":\"$SID\"}" && echo "deleted $SID"
