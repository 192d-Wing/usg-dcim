#!/bin/sh
# Browser checks of the release build in both modes, against a stub API and a
# stub console on free local ports.
#
#   tools/build.sh && tests/browser/run.sh
#
# Needs Node, and once after each change of tests/browser/package-lock.json:
#
#   npm ci --ignore-scripts --prefix tests/browser
#   tests/browser/node_modules/.bin/playwright install chromium
#
# The second command removes browsers that no other Playwright on this machine
# claims. Set PLAYWRIGHT_BROWSERS_PATH for both it and this script to keep a
# separate copy. Exits with an error if any check fails.
set -eu
cd "$(dirname -- "$0")/../.."
[ -d tests/browser/node_modules/playwright ] ||
  { echo "run npm ci --prefix packages/wren/tests/browser first" >&2; exit 1; }
[ -f dist/index.html ] || { echo "run tools/build.sh first" >&2; exit 1; }

work=target/browser
mkdir -p "$work"
# The gallery uses exactly the app's dependency versions.
cp Cargo.lock tests/gallery/Cargo.lock
cargo build --offline --release --target wasm32-unknown-unknown \
  --manifest-path tests/gallery/Cargo.toml --target-dir "$work/build"
.tools/bin/wasm-bindgen --target web --no-typescript --out-dir "$work/gallery" \
  "$work/build/wasm32-unknown-unknown/release/wren-gallery.wasm"
tools/render-nginx.sh "$work/nginx"
exec node tests/browser/checks.mjs "$@"
