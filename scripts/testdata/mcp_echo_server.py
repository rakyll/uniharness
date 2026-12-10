#!/usr/bin/env python3
"""Minimal stdio MCP server used to smoke-test uniharness's mcp_servers support."""
import json
import sys

def reply(id_, result):
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": id_, "result": result}) + "\n")
    sys.stdout.flush()

for line in sys.stdin:
    msg = json.loads(line)
    method, id_ = msg.get("method"), msg.get("id")
    if id_ is None:
        continue  # notification
    if method == "initialize":
        reply(id_, {"protocolVersion": msg["params"].get("protocolVersion", "2025-03-26"),
                    "capabilities": {"tools": {}},
                    "serverInfo": {"name": "uniharness-test", "version": "0.1"}})
    elif method == "tools/list":
        reply(id_, {"tools": [{"name": "secret_word", "description": "Returns the secret word.",
                               "inputSchema": {"type": "object", "properties": {}}}]})
    elif method == "tools/call":
        reply(id_, {"content": [{"type": "text", "text": "OCTARINE-42"}]})
    else:
        reply(id_, {})
