#!/usr/bin/env bash
# Copies shared code and dependency contracts into each module, then regenerates
# protobuf bindings and module.pb. Requires Go, protoc, protoc-gen-go, and
# protoc-gen-go-grpc (make tools builds the plugins into ./bin).
# Usage: scripts/sync.sh [module...]
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
declare -A deps=([movement]="" [world]="movement" [combat]="movement world" [interact]="movement world" [chat]="" [agent]="movement world combat interact")
aw=$(cd "$root/shared" && go list -m -f '{{.Dir}}' github.com/agent-wow/agent-wow)
inc=()
if p=$(command -v protoc) && [ -d "$(dirname "$p")/../include" ]; then inc=(-I "$(dirname "$p")/../include"); fi
plugins=()
[ -x "$root/bin/protoc-gen-go" ] && plugins+=(--plugin=protoc-gen-go="$root/bin/protoc-gen-go")
[ -x "$root/bin/protoc-gen-go-grpc" ] && plugins+=(--plugin=protoc-gen-go-grpc="$root/bin/protoc-gen-go-grpc")
for m in ${*:-movement world combat interact chat agent}; do
  dir=$root/$m
  [ -d "$dir" ] || { echo "skip $m (no directory)"; continue; }
  rm -rf "$dir/src/kit" "$dir/src/kittest" "$dir/src/wow" "$dir/src/api"
  for pkg in kit kittest wow; do
    mkdir -p "$dir/src/$pkg"
    for f in "$root/shared/src/$pkg"/*.go; do
      case "$f" in *_test.go) continue ;; esac
      { printf '// Code synced from shared/src/%s by scripts/sync.sh. DO NOT EDIT.\n\n' "$pkg"
        sed "s#agentwow-core/shared/#agentwow-core/$m/#g" "$f"; } > "$dir/src/$pkg/$(basename "$f")"
    done
  done
  cp "$root/shared/kit.proto" "$dir/kit.proto"
  for d in ${deps[$m]}; do cp "$root/$d/$d.proto" "$dir/$d.proto"; done
  args=()
  for f in "$dir"/*.proto; do
    f=$(basename "$f"); pkg=agentwow-core/$m/src/api/${f%.proto}v1
    args+=(--go_opt=M"$f"="$pkg" --go-grpc_opt=M"$f"="$pkg")
  done
  (cd "$dir" && protoc -I . -I "$aw" "${inc[@]}" "${plugins[@]}" \
    --go_out=. --go_opt=module="agentwow-core/$m" --go-grpc_out=. --go-grpc_opt=module="agentwow-core/$m" "${args[@]}" \
    --include_imports --descriptor_set_out=module.pb ./*.proto)
  echo "synced $m"
done
