#!/bin/sh
# Rewrites tests/fixtures/api/*.json with what the real Go handlers send.
#
# The Go files in capture/ are tests that call the handlers through their
# routers. They need the handlers' packages (internal/), so this copies the
# committed Go sources to a temporary directory and runs them there.
# packages/otter-go itself is never touched.
#
#   tests/fixtures/capture.sh [git revision, default HEAD]
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
repo=$(git -C "$here" rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

git -C "$repo" archive "${1:-HEAD}" packages/otter-go packages/shared-go | tar -x -C "$tmp"
for pkg in lir ipam organization auth; do
  cp "$here/capture/$pkg.go.txt" "$tmp/packages/otter-go/internal/$pkg/wren_capture_test.go"
done
cd "$tmp/packages/otter-go"
WREN_FIXTURES="$here/api" GOWORK=off go test -count=1 -run '^TestWrenCapture$' \
  ./internal/lir ./internal/ipam ./internal/organization ./internal/auth
