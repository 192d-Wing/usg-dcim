#!/bin/sh
# Check a running wren:
#   - the CSP it sends allows the start script it serves, in both modes;
#   - only canonical paths are served, so nothing under /lir/ can reach the
#     embedded page or its API proxy (nor the other way round);
#   - the embedded API proxy passes on the listed calls and nothing else;
#   - assets are compressed behind a proxy too, and too large a request gets
#     an answer in the API's shape;
#   - with --echo, when both upstreams are tools/echo.conf: the proxy drops the
#     headers it must not pass on and keeps the ones it must.
#   tools/check-served.sh http://127.0.0.1:8000 [--echo]
# tools/test-image.sh runs an image and this script with --echo.
set -eu
usage() { echo "usage: $0 <origin> [--echo]" >&2; exit 2; }
echo_upstreams=0
case "$#:${2:-}" in 1:) ;; 2:--echo) echo_upstreams=1 ;; *) usage ;; esac
origin=${1%/}
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

die() { echo "check-served: $*" >&2; exit 1; }

check() { # <base href>
  curl -fsS -D "$tmp/headers" -o "$tmp/page" "$origin$1deep/link"
  grep -qF "<base href=\"$1\"" "$tmp/page" || die "$1: wrong <base href>"
  csp=$(tr -d '\r' < "$tmp/headers" | sed -n 's/^[Cc]ontent-[Ss]ecurity-[Pp]olicy: //p')
  hash=$(perl "$here/csp-hash.pl" "$tmp/page")
  case "$csp" in *"script-src 'self' 'wasm-unsafe-eval' $hash;"*) ;; *) die "$1: CSP does not match the script: $csp" ;; esac
  case "$csp" in *"'unsafe-inline'"* | *"'unsafe-eval'"*) die "$1: unsafe CSP: $csp" ;; esac
}

check /lir/
case "$csp" in *"frame-ancestors 'none'"*) ;; *) die "/lir/: must forbid framing" ;; esac
check /t/lir/
case "$csp" in *frame-ancestors*) die "/t/lir/: the console sets frame-ancestors" ;; *) ;; esac

# Raw request targets. curl sends each one exactly as written.
status() { # <request target>
  curl -sS -o "$tmp/body" -w '%{http_code} %{redirect_url}' --path-as-is --request-target "$1" "$origin/" \
    || die "request failed: $1"
}
bad=0
expect() { # <status> <request target>
  got=$(status "$2")
  [ "${got%% *}" = "$1" ] || { printf 'check-served: %s: expected %s, got %s\n' "$2" "$1" "${got%% *}" >&2; bad=1; }
}
refused() { # <request target>; 400 is nginx's own answer above the root
  got=$(status "$1")
  case "$got" in
    400* | 404*) ;;
    *) printf 'check-served: %s: expected 400 or 404, got %s\n' "$1" "${got%% *}" >&2; bad=1 ;;
  esac
}
redirects() { # <request target> <path>
  got=$(status "$1")
  [ "$got" = "302 $origin$2" ] || { echo "check-served: $1: expected 302 to $2, got $got" >&2; bad=1; }
}

asset=$(grep -oE 'wren-[0-9a-f]+\.js' "$tmp/page" | head -1)
for base in /lir /t/lir; do
  redirects "$base" "$base/"
  redirects "$base?x=1" "$base/?x=1"
  expect 200 "$base/"
  expect 200 "$base/pools/0b9d6c1e-0000-4000-8000-000000000001"
  # Dots and escapes in a query are data, not a path.
  expect 200 "$base/requests?next=%2Ft%2Flir/../x&y=//z"
  expect 200 "$base/$asset"
  expect 404 "$base/missing-0000000000000000.js"
done
api=api/v1/lir/pools
# The proxy answers: 503 without an upstream, otherwise whatever it says.
case "$(status "/t/lir/$api")" in 404*) echo "check-served: /t/lir/$api: not proxied" >&2; bad=1 ;; *) ;; esac

# The proxy's list. Without upstreams a listed call is a 503 and any other a
# 404; an upstream's own 404 is not nginx's page.
sent_on() { # <method> <path below /t/lir/api/v1/>
  curl -sS -X "$1" -o "$tmp/body" --path-as-is "$origin/t/lir/api/v1/$2" || die "request failed: $1 $2"
  ! grep -q '<center><h1>404 Not Found</h1></center>' "$tmp/body"
}
uuid=0b9d6c1e-0000-4000-8000-000000000001
while read -r method path; do
  sent_on "$method" "$path" || { echo "check-served: $method $path: not proxied" >&2; bad=1; }
done <<EOF
GET auth/me
GET organizations
GET ipam/fabrics
GET ipam/vrfs
GET ipam/vrfs?fabric_id=$uuid
POST ipam/supernets/$uuid/move
PATCH lir/pools/$uuid
EOF
while read -r method path; do
  ! sent_on "$method" "$path" || { echo "check-served: $method $path: must not be proxied" >&2; bad=1; }
done <<EOF
GET admin/users
GET auth/tokens
POST auth/login
POST auth/me
POST organizations
DELETE ipam/vrfs
GET organizations/$uuid
GET ipam/fabrics/$uuid
GET ipam/supernets
PATCH ipam/supernets/$uuid
GET ipam/supernets/$uuid/move
POST ipam/supernets/x/move
POST ipam/supernets/$uuid/move/x
GET inventory/sites
GET lirx
EOF

# Each of these names another path once decoded or resolved. All are refused,
# for the page, an asset and the API alike.
for tail in "" "$asset" "$api"; do
  while read -r target; do
    refused "$target$tail"
  done <<'EOF'
/lir/../t/lir/
/lir/..%2ft/lir/
/lir/..%2Ft/lir/
/lir/..%2ft%2flir%2f
/lir/%2e%2e/t/lir/
/lir/%2E%2E/t/lir/
/lir/.%2e/t/lir/
/lir/%2e./t/lir/
/lir/%2e%2e%2ft/lir/
/lir//../t/lir/
/lir//../../t/lir/
/lir/./../t/lir/
/lir/x/../../t/lir/
/lir/%2e/%2e%2e/t/lir/
/lir/../t//lir/
/lir/../%74/lir/
/lir/..\t/lir/
/lir/..%5ct/lir/
/lir/..%5Ct/lir/
/lir\..\t\lir\
/lir/..;/t/lir/
/lir/..%252ft/lir/
//t/lir/
/./t/lir/
/x/../t/lir/
/%74/lir/
/t%2flir/
/t%2Flir/
/t//lir/
/t/./lir/
/t/lir//
/t/lir/./
/t/lir/%2e/
/t/lir/../lir/
/t/lir/../../lir/
/t/lir/..%2f..%2flir/
/t/lir/%2e%2e/%2E%2E/lir/
/t/lir/../../t/lir/
/t/lir/x/../
http://wren.test/lir/../t/lir/
http://wren.test/lir/..%2ft/lir/
http://wren.test/t/lir/../../lir/
EOF
done
refused '/lir/..%2ft/lir'
refused '/lir/../t/lir?x=1'
refused '/lir/../t/lir/?x=1'
refused "/t/lir/api/v1/lir/../auth/me"
refused "/t/lir/api/v1/lir/..%2f..%2f..%2f..%2f..%2flir/"

# Behind a proxy that adds Via, or over HTTP/1.0.
compressed() { # <curl options...>
  curl -sS -o /dev/null -D "$tmp/headers" -H 'Accept-Encoding: gzip' "$@" "$origin/lir/$asset" || die "request failed: $asset"
  grep -qi '^content-encoding: gzip' "$tmp/headers" || { echo "check-served: $asset not compressed with: $*" >&2; bad=1; }
}
compressed -H 'Via: 1.1 proxy'
compressed --http1.0

# One byte over the limit in nginx.conf.
head -c 1048577 /dev/zero > "$tmp/large"
got=$(curl -sS -o "$tmp/body" -w '%{http_code} %{content_type}' -X POST --data-binary "@$tmp/large" "$origin/t/lir/api/v1/lir/requests") \
  || die "request failed: large body"
case "$got" in "413 application/json"*) ;; *) echo "check-served: large body: expected 413 as JSON, got $got" >&2; bad=1 ;; esac
grep -qxF '{"detail":"request body is larger than 1 MiB"}' "$tmp/body" || { echo "check-served: large body: not the answer lir gives" >&2; bad=1; }

if [ "$echo_upstreams" -eq 1 ]; then
  for path in lir/pools auth/me; do
    curl -fsS -o "$tmp/body" -D "$tmp/headers" -H 'Accept-Encoding: gzip' \
      -H 'True-Client-IP: 203.0.113.77' -H 'X-Real-IP: 203.0.113.78' \
      -H 'Authorization: Bearer secret' -H 'Cookie: session=secret' \
      -H 'X-Console-Assertion: assertion' -H 'X-DCIM-CSRF: 1' \
      "$origin/t/lir/api/v1/$path" || die "request failed: $path"
    has() { grep -qxF -- "$1" "$tmp/body" || { echo "check-served: $path: upstream did not get exactly '$1'" >&2; bad=1; }; }
    has "uri=/api/v1/$path"
    has "x-console-assertion=assertion"
    has "x-dcim-csrf=1"
    has "true-client-ip="
    has "authorization="
    has "cookie="
    ! grep -qF 'x-real-ip=203.0.113.78' "$tmp/body" || { echo "check-served: $path: client's X-Real-IP passed on" >&2; bad=1; }
    ! grep -qi '^content-encoding:' "$tmp/headers" || { echo "check-served: $path: API response compressed" >&2; bad=1; }
  done
fi
[ "$bad" -eq 0 ] || die "failed"
echo "check-served: ok"
