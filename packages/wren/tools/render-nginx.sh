#!/bin/sh
# Copy nginx/ to <outdir> with the CSP hash of this build's inline script.
#   tools/render-nginx.sh <outdir>
set -eu
[ $# -eq 1 ] || { echo "usage: $0 <outdir>" >&2; exit 2; }
out=$1
cd "$(dirname -- "$0")/.."

hash=$(perl tools/csp-hash.pl dist/index.html)
[ "$hash" = "$(perl tools/csp-hash.pl dist/index.console.html)" ] || {
  echo "render-nginx: the two entry pages have different scripts" >&2
  exit 1
}
mkdir -p "$out"
cp nginx/* "$out/"
for f in headers-standalone.conf headers-embedded.conf; do
  # Base64 has no '#', so it is a safe sed delimiter.
  sed "s#script-src 'self' 'wasm-unsafe-eval' @SCRIPT_HASH@#script-src 'self' 'wasm-unsafe-eval' $hash#" "nginx/$f" > "$out/$f"
  grep -qF -- "$hash" "$out/$f" || { echo "render-nginx: no hash placeholder in $f" >&2; exit 1; }
done
