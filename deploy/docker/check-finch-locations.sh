#!/bin/sh
# Check where finch's nginx sends LIR paths, for each file it can include:
# the compose file, the ConfigMap of the raw manifests and the Helm chart's.
# Uses finch's real nginx.conf and base image. api, lir and wren are stubs.
# Needs podman, helm and curl.
#   deploy/docker/check-finch-locations.sh [<nginx.conf to test instead>]
set -eu
[ $# -le 1 ] || { echo "usage: $0 [<nginx.conf>]" >&2; exit 2; }
root=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd)
conf=${1:-$root/packages/finch/nginx.conf}
image=$(awk '$1 == "FROM" && /nginx:/ { for (i = 2; i <= NF; i++) if ($i ~ /nginx:/) print $i }' "$root/packages/finch/Containerfile")
[ -n "$image" ] || { echo "no nginx base image in finch's Containerfile" >&2; exit 1; }
case $image in */*) ;; *) image=docker.io/library/$image ;; esac

tmp=$(mktemp -d)
container=
stop() {
  [ -z "$container" ] || podman rm -f -t 2 "$container" >/dev/null
  container=
}
trap 'stop; rm -rf "$tmp"' EXIT

# The lir.conf block of a ConfigMap, without its indentation.
block() { awk '/^  lir\.conf: \|/ { on = 1; next } on && /^ ? ?[^ ]/ { exit } on { sub(/^    /, ""); print }'; }

mkdir "$tmp/html" "$tmp/chart" "$tmp/chart-without-lir" "$tmp/compose" "$tmp/templates"
cp "$root/deploy/docker/finch-resolver.conf.template" "$tmp/templates/resolver.conf.template"
echo finch > "$tmp/html/index.html"
cp "$conf" "$tmp/default.conf"
cp "$root/deploy/docker/finch-locations.conf" "$tmp/compose/lir.conf"
chart() { # <variant> <helm arguments>
  name=$1
  shift
  helm template dcim "$root/deploy/helm/dcim" -f "$root/deploy/helm/dcim/ci/ingress-values.yaml" \
    -s templates/finch-locations.yaml "$@" > "$tmp/chart.yaml"
  block < "$tmp/chart.yaml" > "$tmp/$name/lir.conf"
}
chart chart
for name in lir wren; do
  grep -q "proxy_pass http://dcim-$name:8000;" "$tmp/chart/lir.conf" || # NOSONAR shell:S5332 pod-to-pod address in the file under test
    { echo "the chart's file has no route to $name" >&2; exit 1; }
done
chart chart-without-lir --set noLIR=true,lir.enabled=false,wren.enabled=false
[ -s "$tmp/chart-without-lir/lir.conf" ] || { echo "the chart has no file without lir" >&2; exit 1; }

# The raw manifests carry a copy of the compose file, without its header and
# with the names in proxy_pass.
block < "$root/deploy/k8s/central/finch.yaml" | grep -v '^ *#' | grep . > "$tmp/k8s"
grep -v '^ *#' "$tmp/compose/lir.conf" | grep . |
  awk '$1 == "set" { name = $3; next } { sub(/proxy_pass \$upstream;/, "proxy_pass " name); print }' > "$tmp/want"
diff "$tmp/want" "$tmp/k8s" ||
  { echo "deploy/k8s/central/finch.yaml differs from finch-locations.conf" >&2; exit 1; }

# nginx does not read /etc/hosts for a name in a variable, so the compose file
# gets the stubs' addresses. This changes nothing else in it.
sed -e 's#http://lir:#http://127.0.0.3:#' -e 's#http://wren:#http://127.0.0.4:#' "$tmp/compose/lir.conf" > "$tmp/lir.conf" # NOSONAR shell:S5332 loopback stubs
mv "$tmp/lir.conf" "$tmp/compose/lir.conf"

# Each stub answers with its name and the path it was sent.
n=2
for name in api lir wren; do
  # shellcheck disable=SC2016 # $request_uri is nginx's
  printf 'server { listen 127.0.0.%s:8000; return 200 "%s $request_uri\\n"; }\n' "$n" "$name"
  n=$((n + 1))
done > "$tmp/stubs.conf"
chmod -R a+rX "$tmp"

bad=0
expect() { # <path> <answer>
  path=$1
  want=$2
  got=$(curl -s --path-as-is --max-time 10 "http://$address$path") || got="curl failed: $?" # NOSONAR shell:S5332 container on loopback
  [ "$got" = "$want" ] || { echo "$variant: $path gave '$got', expected '$want'" >&2; bad=1; }
}

expect_404() { # <path>, answered by finch itself
  got=$(curl -s -o /dev/null -w '%{http_code}' --path-as-is --max-time 10 "http://$address$1") || got="curl failed: $?" # NOSONAR shell:S5332 container on loopback
  [ "$got" = 404 ] || { echo "$variant: $1 gave '$got', expected 404" >&2; bad=1; }
}

for variant in compose chart chart-without-lir; do
  container=$(podman run -d -p 127.0.0.1::80 \
    --add-host api:127.0.0.2 --add-host lir:127.0.0.3 --add-host dcim-lir:127.0.0.3 --add-host wren:127.0.0.4 --add-host dcim-wren:127.0.0.4 \
    -v "$tmp/default.conf:/etc/nginx/conf.d/default.conf:ro" \
    -v "$tmp/stubs.conf:/etc/nginx/conf.d/stubs.conf:ro" \
    -v "$tmp/$variant:/etc/nginx/dcim-locations.d:ro" \
    -e NGINX_ENTRYPOINT_LOCAL_RESOLVERS=1 -v "$tmp/templates:/etc/nginx/templates:ro" \
    -v "$tmp/html:/usr/share/nginx/html:ro" "$image")
  address=$(podman port "$container" 80/tcp)
  tries=0
  until curl -fs "http://$address/" >/dev/null; do # NOSONAR shell:S5332 container on loopback
    tries=$((tries + 1))
    [ "$tries" -lt 20 ] || { podman logs "$container" >&2; echo "$variant: nginx did not start" >&2; exit 1; }
    sleep 1
  done

  expect /api/v1/auth/me 'api /api/v1/auth/me'
  expect /t/dcim/api/v1/auth/me 'api /api/v1/auth/me'
  expect /api/v1/lirx 'api /api/v1/lirx'
  expect /api/v1/lir/../auth/me 'api /api/v1/lir/../auth/me'

  if [ "$variant" = chart-without-lir ]; then
    expect /lir finch
    expect /lir/ finch
    # otter-go has no LIR API and answers 404.
    expect /api/v1/lir/pools 'api /api/v1/lir/pools'
    stop
    continue
  fi

  expect /lir 'wren /lir'
  expect '/lir?a=/t/' 'wren /lir?a=/t/'
  expect /lir/ 'wren /lir/'
  expect '/lir/requests?next=%2Flir%2F' 'wren /lir/requests?next=%2Flir%2F'
  # Never wren: the console's paths, look-alikes and paths that only turn into
  # /lir or /t/lir/ after decoding.
  for path in / /lirx /ipam /t/lir /t/lir/ /t/lir/api/v1/lir/pools /t/dcim/lir /t/dcim/lir/ \
    /t/dcim/lir/requests //t/dcim/lir/ /t/dcim//lir/ /%6cir/ /%74/dcim/lir/ /lir/..%2ft/lir/ \
    /lir/%2e%2e/t/lir/ /lir/../t/lir/; do
    expect "$path" finch
  done
  expect /api/v1/lir 'lir /api/v1/lir'
  expect '/api/v1/lir?limit=5' 'lir /api/v1/lir?limit=5'
  expect /api/v1/lir/ 'lir /api/v1/lir/'
  expect '/api/v1/lir/pools?limit=5' 'lir /api/v1/lir/pools?limit=5'
  # The chart can run behind the console, whose calls for DCIM lir would refuse.
  if [ "$variant" = chart ]; then
    for path in /t/dcim/api/v1/lir '/t/dcim/api/v1/lir?limit=5' /t/dcim/api/v1/lir/ \
      '/t/dcim/api/v1/lir/pools?limit=5' //t/dcim/api/v1/lir/pools /%74/dcim/api/v1/lir/pools \
      /api/v1/%6cir/ /api/v1/auth/../lir/pools; do
      expect_404 "$path"
    done
  fi
  stop
done
[ "$bad" -eq 0 ] || exit 1
echo "check-finch-locations: ok"
