#!/bin/sh
# Release build into dist/. Only the two fetch steps use the network, and they
# are no-ops once everything is present; Trunk and Cargo then run offline.
set -eu
cd "$(dirname -- "$0")/.."

sh tools/fetch-tools.sh
PATH="$PWD/.tools/bin:$PATH"
export PATH
cargo fetch --locked --target wasm32-unknown-unknown
exec trunk build --release --offline --locked "$@"
