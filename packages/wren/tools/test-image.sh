#!/bin/sh
# Run a wren image as the chart runs it, with tools/echo.conf as both upstreams,
# and check it with tools/check-served.sh.
#   tools/test-image.sh <image> [<free local port>]
set -eu
[ $# -ge 1 ] && [ $# -le 2 ] || { echo "usage: $0 <image> [<port>]" >&2; exit 2; }
image=$1
port=${2:-18000}
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)

# One pod, so that wren reaches the echo server on 127.0.0.1.
pod=$(podman pod create -p "127.0.0.1:$port:8000")
trap 'podman pod stop -t 3 "$pod" >/dev/null; podman pod rm "$pod" >/dev/null' EXIT
run() { podman run -d --pod "$pod" --read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges "$@"; }
run -v "$here/echo.conf:/etc/echo.conf:ro" --entrypoint nginx "$image" -c /etc/echo.conf -g 'daemon off;' >/dev/null
wren=$(run -e LIR_UPSTREAM=http://127.0.0.1:8001 -e API_UPSTREAM=http://127.0.0.1:8001 "$image")

i=0
until curl -fs "http://127.0.0.1:$port/healthz" >/dev/null; do
  i=$((i + 1))
  [ "$i" -lt 20 ] || { podman logs "$wren" >&2; echo "test-image: wren did not start" >&2; exit 1; }
  sleep 1
done
sh "$here/check-served.sh" "http://127.0.0.1:$port" --echo || { podman logs "$wren" >&2; exit 1; }
