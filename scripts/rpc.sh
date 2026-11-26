#!/usr/bin/env bash
# Calls the gameplay JSON-RPC API of a running `agent-wow char play` session.
# Usage: scripts/rpc.sh <module.method> ['{"json":"params"}']
set -euo pipefail
params=${2:-'{}'}
curl -sS "http://${AGENT_WOW_WORLDRPC_HOST:-localhost}:${AGENT_WOW_WORLDRPC_PORT:-8086}/rpc" \
  -H 'Content-Type: application/json' \
  -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"$1\",\"params\":$params}"
echo
