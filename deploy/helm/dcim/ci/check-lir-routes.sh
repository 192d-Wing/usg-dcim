#!/bin/sh
# Check that the chart refuses values that would lose the LIR API, which only
# the lir service answers, and that it renders the ones that keep it.
# Renders only, needs no cluster. Needs helm.
#   deploy/helm/dcim/ci/check-lir-routes.sh [<chart directory to test instead>]
set -eu
[ $# -le 1 ] || { echo "usage: $0 [<chart directory>]" >&2; exit 2; }
command -v helm >/dev/null || { echo "helm is missing" >&2; exit 2; }
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
chart=${1:-$here/..}
[ -f "$chart/Chart.yaml" ] || { echo "no chart in $chart" >&2; exit 2; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# --- One line per case ---

total=0
failed=0
title=
finish() {
  [ -n "$title" ] || return 0
  total=$((total + 1))
  if [ -s "$tmp/problems" ]; then
    failed=$((failed + 1))
    echo "FAIL  $title: $(awk 'NR > 1 { printf "; " } { printf "%s", $0 }' "$tmp/problems")"
  else
    echo "ok    $title"
  fi
  title=
}
problem() { echo "$*" >> "$tmp/problems"; }
start() {
  finish
  title=$1
  : > "$tmp/problems"
}
# What helm said, on one line, without the YAML it may have printed.
message() { tr -s '[:space:]' ' ' < "$tmp/err"; }

# refuse <title> <helm arguments>: helm must fail. Follow with `says`.
refuse() {
  start "refused:  $1"
  shift
  usable=no
  if helm template dcim "$chart" "$@" > "$tmp/out" 2> "$tmp/err"; then
    problem "it rendered"
  else
    usable=yes
    # No refusal may send anyone back to otter-go.
    # shellcheck disable=SC2016 # the backticks are part of the text
    says_not 'send /api/v1/lir to `backend: otter-go`'
  fi
}
# render <title> <helm arguments>: helm must succeed. Follow with the checks
# below, which read the result.
render() {
  start "rendered: $1"
  shift
  usable=no
  if helm template dcim "$chart" "$@" > "$tmp/out" 2> "$tmp/err"; then
    usable=yes
    routes > "$tmp/routes"
  else
    problem "refused: $(message | cut -c 1-300)"
  fi
}

says() {
  [ "$usable" = yes ] || return 0
  message | grep -qF -- "$1" || problem "no \"$1\" in: $(message | cut -c 1-300)"
}
says_not() {
  [ "$usable" = yes ] || return 0
  if message | grep -qF -- "$1"; then problem "the message has \"$1\""; fi
}
says_like() { # <extended regular expression> <what it stands for>
  [ "$usable" = yes ] || return 0
  message | grep -qE -- "$1" || problem "no $2 in: $(message | cut -c 1-300)"
}

# object <kind> <name>: that object from the output.
object() {
  awk -v kind="$1" -v name="$2" '
    function flush() { if (k == kind && n == name) printf "%s", doc; doc = k = n = "" }
    /^---/ { flush(); next }
    { doc = doc $0 "\n" }
    /^kind: / { k = $2 }
    /^  name: / && n == "" { n = $2; gsub(/"/, "", n) }
    END { flush() }' "$tmp/out"
}
# "<host> <path> <Service>" for every ingress path.
routes() {
  object Ingress dcim-dcim | awk '
    { gsub(/"/, "") }
    $1 == "-" && $2 == "host:" { host = $3 }
    $1 == "-" && $2 == "path:" { path = $3 }
    $1 == "name:" && path != "" { print host, path, $2; path = "" }'
}
has_object() {
  [ "$usable" = yes ] || return 0
  [ -n "$(object "$1" "$2")" ] || problem "no $1 $2"
}
no_object() {
  [ "$usable" = yes ] || return 0
  [ -z "$(object "$1" "$2")" ] || problem "$1 $2 is there"
}
has_route() { # <host> <path> <Service>
  [ "$usable" = yes ] || return 0
  grep -qxF -- "$1 $2 $3" "$tmp/routes" || problem "ingress does not send $1$2 to $3"
}
# Peers that lir's network policy lets in.
lir_peers() { object NetworkPolicy dcim-dcim-lir | awk '/^  ingress:/ { on = 1; next } /^  [a-z]/ { on = 0 } on'; }
admits() {
  [ "$usable" = yes ] || return 0
  lir_peers | grep -qE "app.kubernetes.io/name: \"?$1\"?\$" || problem "lir's network policy does not admit $1"
}
admits_not() {
  [ "$usable" = yes ] || return 0
  if lir_peers | grep -qE "app.kubernetes.io/name: \"?$1\"?\$"; then problem "lir's network policy admits $1"; fi
}
# finch's nginx file, without comments.
finch_file() { object ConfigMap dcim-finch-locations | grep -v '^ *#' || true; }
# The body of one location in it.
location() { finch_file | awk -v want="location $1 {" 'index($0, want) { on = 1; next } on && /^    }/ { exit } on'; }
finch_to_lir() {
  [ "$usable" = yes ] || return 0
  # shellcheck disable=SC2016 # $request_uri is nginx's
  one_location '= /api/v1/lir' 'if ($request_uri !~ "^/api/v1/lir(\?|$)") { return 404; }'
  # shellcheck disable=SC2016
  one_location '^~ /api/v1/lir/' 'if ($request_uri !~ "^/api/v1/lir/") { return 404; }'
}
one_location() { # <location> <guard>
  location "$1" > "$tmp/location"
  if [ ! -s "$tmp/location" ]; then
    problem "finch's file has no location $1"
    return 0
  fi
  grep -qE 'proxy_pass http://dcim-lir:8000;' "$tmp/location" || problem "finch's location $1 does not lead to dcim-lir" # NOSONAR shell:S5332 pod-to-pod address in the file under test
  grep -qF -- "$2" "$tmp/location" || problem "finch's location $1 lacks its guard on the raw path"
}
finch_not_to_lir() {
  [ "$usable" = yes ] || return 0
  has_object ConfigMap dcim-finch-locations
  if finch_file | grep -qE 'location .*/api/v1/lir|dcim-lir'; then problem "finch's file leads to lir"; fi
}
# Nothing for lir or wren: no workload, Service, path or policy.
without_lir_and_wren() {
  [ "$usable" = yes ] || return 0
  for part in lir wren; do
    for kind in Deployment Service PodDisruptionBudget; do no_object "$kind" "dcim-$part"; done
    no_object NetworkPolicy "dcim-dcim-$part"
    if grep -qE " dcim-$part\$" "$tmp/routes"; then problem "an ingress path leads to $part"; fi
  done
  finch_not_to_lir
}

# --- Values ---

peers=$here/ingress-values.yaml   # allowFrom for lir and wren
no_lir='noLIR=true,lir.enabled=false,wren.enabled=false'

# hosts <file>: ingress.hosts from "<host> <path> <type> <backend>" lines.
hosts() {
  awk 'BEGIN { print "ingress:\n  hosts:" }
    NF == 0 { next }
    $1 != host { host = $1; print "    - host: " host "\n      paths:" }
    { print "        - { path: \047" $2 "\047, pathType: " $3 ", backend: " $4 " }" }' > "$tmp/$1.yaml"
}
hosts broad << 'EOF'
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
hosts broad-slash << 'EOF'
a.example.test /api/ Prefix otter-go
a.example.test / Prefix finch
EOF
hosts to-otter-go << 'EOF'
a.example.test /api/v1/lir Prefix otter-go
a.example.test /lir Prefix wren
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
# Exact matches /api/v1/lir alone, and none of the paths below it.
hosts exact << 'EOF'
a.example.test /api/v1/lir Exact lir
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
hosts regex << 'EOF'
a.example.test /api(/|$)(.*) ImplementationSpecific otter-go
a.example.test / Prefix finch
EOF
hosts second << 'EOF'
a.example.test /api/v1/lir Prefix lir
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
b.example.test /api Prefix otter-go
b.example.test / Prefix finch
EOF
hosts own << 'EOF'
a.example.test /api/v1/lir Prefix lir
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
hosts own-lir-wren << 'EOF'
a.example.test /api/v1/lir Prefix lir
a.example.test /lir Prefix wren
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
hosts finch-only << 'EOF'
a.example.test / Prefix finch
EOF
hosts no-otter-go << 'EOF'
a.example.test /api/v1/lir Prefix lir
a.example.test / Prefix finch
EOF
hosts ingest << 'EOF'
a.example.test /api/v1/lir Prefix lir
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
ingest.example.test /api/v1/ingest Prefix otter-go
EOF
hosts move << 'EOF'
a.example.test /api/v1/ipam/supernets/[^/]+/move ImplementationSpecific otter-go
a.example.test /api/v1/lir Prefix lir
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
hosts public-gateway << 'EOF'
a.example.test /api/v1/lir Prefix lir
a.example.test /t/lir Prefix wren
a.example.test / Prefix finch
EOF

hosts regex-many << 'EOF'
a.example.test /api/v1/(lir|ipam|auth)/.* ImplementationSpecific otter-go
a.example.test / Prefix finch
EOF
hosts regex-long << 'EOF'
a.example.test /api/v1/(alerts|audit|auth|bgp|collectors|dashboards|dns|ipam|lir|organizations)/.* ImplementationSpecific otter-go
a.example.test / Prefix finch
EOF
hosts regex-either << 'EOF'
a.example.test /api/v1/lir/|/api/v1/ipam/ ImplementationSpecific otter-go
a.example.test / Prefix finch
EOF
hosts regex-lir << 'EOF'
a.example.test /api/v1/lir(/|$)(.*) ImplementationSpecific otter-go
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
hosts approve << 'EOF'
a.example.test /api/v1/lir/requests/[^/]+/approve ImplementationSpecific otter-go
a.example.test /api/v1/lir Prefix lir
a.example.test /api Prefix otter-go
EOF
hosts pool-items << 'EOF'
a.example.test /api/v1/lir/pools/.+ ImplementationSpecific otter-go
a.example.test /api/v1/lir Prefix lir
a.example.test /api Prefix otter-go
EOF
hosts exact-lists << 'EOF'
a.example.test /api/v1/lir/pools Exact lir
a.example.test /api/v1/lir/requests Exact lir
a.example.test /api/v1/lir/allocations Exact lir
a.example.test /api Prefix otter-go
EOF
hosts exact-otter-go << 'EOF'
a.example.test /api/v1/lir/pools Exact otter-go
a.example.test /api/v1/lir Prefix lir
EOF
hosts many << 'EOF'
a.example.test /api/v1/lir/pools Exact otter-go
a.example.test /api/v1/lir/pools/.+ ImplementationSpecific otter-go
a.example.test /api/v1/lir/requests Prefix otter-go
a.example.test /api/v1/lir/allocations Exact otter-go
a.example.test /api/v1/lir/allocations/.+ ImplementationSpecific otter-go
a.example.test / Prefix finch
EOF
hosts three << 'EOF'
a.example.test /api/v1/lir Prefix otter-go
b.example.test /api Prefix otter-go
c.example.test /api Prefix otter-go
EOF
# Lookaheads: some controllers take them, Go does not.
hosts unread << 'EOF'
a.example.test /api/v1/(?!nothing).* ImplementationSpecific otter-go
a.example.test / Prefix finch
EOF
hosts unread-and-broad << 'EOF'
a.example.test (?!x)/api ImplementationSpecific otter-go
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
hosts unread-to-lir << 'EOF'
a.example.test /api/v1/lir(?=/|$) ImplementationSpecific lir
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
hosts unread-finch << 'EOF'
a.example.test /api Prefix otter-go
a.example.test /(?!api).* ImplementationSpecific finch
EOF
hosts number << 'EOF'
12 /api/v1/lir Prefix lir
12 /api Prefix otter-go
EOF
hosts number-lost << 'EOF'
12 /api Prefix otter-go
EOF
hosts unread-elsewhere << 'EOF'
a.example.test /api/v1/lir Prefix lir
a.example.test /(?!api).* ImplementationSpecific finch
a.example.test /api Prefix otter-go
EOF
hosts items << 'EOF'
a.example.test /api/v1/lir/(pools|requests|allocations).* ImplementationSpecific lir
a.example.test /api Prefix otter-go
a.example.test / Prefix finch
EOF
hosts twice << 'EOF'
a.example.test /api Prefix otter-go
b.example.test / Prefix finch
a.example.test /api/v1/lir Prefix lir
EOF
hosts heron << 'EOF'
a.example.test /api/v1/lir Prefix lir
a.example.test /api Prefix otter-go
heron.example.test / Prefix heron
EOF

# --- Refused ---

c1='lir.enabled is false, and otter-go no longer serves the LIR API.'
refuse 'lir off, ingress on' -f "$peers" --set lir.enabled=false
says "$c1"
says 'noLIR=true'
refuse 'lir off, ingress off' --set lir.enabled=false,ingress.enabled=false
says "$c1"
says 'noLIR=true'
refuse 'lir and wren off, own hosts' -f "$tmp/broad.yaml" --set lir.enabled=false,wren.enabled=false
says "$c1"

c2='noLIR is true, but'
refuse 'noLIR with lir on' --set noLIR=true,wren.enabled=false
says "$c2"
says_like "$c2 (.*[^a-zA-Z.])?lir([^a-zA-Z.].*)? enabled" 'lir among the names'
refuse 'noLIR with wren on' --set noLIR=true,lir.enabled=false
says "$c2"
says_like "$c2 .*wren.* enabled" 'wren among the names'
refuse 'noLIR with the ARIN worker on' \
  --set "$no_lir,lir.worker.enabled=true" --set 'lir.worker.egressCIDRs={192.0.2.0/24}'
says "$c2"
says_like "$c2 .*lir\\.worker.* enabled" 'lir.worker among the names'
refuse 'noLIR with lir on, ingress off' --set noLIR=true,wren.enabled=false,ingress.enabled=false
says "$c2"

c3='ingress.hosts sends /api/v1/lir to'
lir_line='- { path: /api/v1/lir, pathType: Prefix, backend: lir }'
# The longest path wins, so against a long expression the line must be longer.
# shellcheck disable=SC2016 # regular expressions, not commands
regex_line="- { path: '"'/api/v1/lir(/|$)(.*)'"', pathType: ImplementationSpecific, backend: lir }"
# shellcheck disable=SC2016
long_line="- { path: '"'/api/v1/lir/(pools|requests|allocations)(/|$)(.*)'"', pathType: ImplementationSpecific, backend: lir }"
# shellcheck disable=SC2016
longer_line="- { path: '"'/api/v1/lir/(pools|requests|allocations)(/|$)(.*)(.*)'
# shellcheck disable=SC2016 # the backticks are part of the text
remove_text='remove every line with `backend: otter-go` that is only for /api/v1/lir'
# lost <title> <hosts file> <host> <path> [<line to add, or - for none> [remove]]
# Refused, and it renders and leads to lir once the advice is followed.
lost() {
  refuse "$1" -f "$peers" -f "$tmp/$2.yaml"
  says "$c3 otter-go"
  says "$3"
  says "$4"
  line=${5:-$lir_line}
  if [ "$line" = - ]; then says_not 'add this line'; else says "$line"; fi
  if [ "${6:-}" = remove ]; then says "$remove_text"; else says_not "$remove_text"; fi
  says_not 'allowFrom:'   # it is set already
  if [ "$usable" = yes ] && [ "$(message | wc -c)" -gt 900 ]; then problem "the message is too long"; fi
  follow_advice "$1" "$2"
}
# Do what the last message says, host by host, and render again. This reads
# the message itself, not what the case expects of it.
follow_advice() { # <title> <hosts file> [<file with allowFrom>]
  cp "$tmp/err" "$tmp/advice"
  awk -v values="$tmp/$2.yaml" '
    FILENAME != values {
      if (/^On host /) {
        split("", now)
        n = split(substr($0, 1, index($0, ",") - 1), word, " ")
        for (i = 1; i < n; i++) if (word[i] == "host") {
          now[word[i + 1]] = 1
          if (/remove every line/) remove[word[i + 1]] = 1
        }
      } else if (/^    - [{] path: /) {
        for (h in now) add[h] = $0
      }
      next
    }
    /^    - host: / { host = $3 }
    # Lines for LIR alone, not those with another path as an alternative.
    (host in remove) && /backend: otter-go/ && /path: .\/api\/v1\/lir[^a-z]/ && !/[|]\// { next }
    { print }
    /^      paths:/ && (host in add) { print "    " add[host] }' "$tmp/advice" "$tmp/$2.yaml" > "$tmp/$2-fixed.yaml"
  render "$1, advice followed" -f "${3:-$peers}" -f "$tmp/$2-fixed.yaml"
  leads_to_lir "$tmp/$2-fixed.yaml"
}
# Every LIR call to every host in the file, judged without the chart. As in
# ingress-nginx, the longest path wins.
leads_to_lir() {
  [ "$usable" = yes ] || return 0
  awk '
    /^    - host: / { host = $3; hosts[host] = 1; next }
    / path: / {
      m++
      h[m] = host
      line = $0; sub(/^.* path: /, "", line)
      p[m] = line; sub(/, pathType: .*/, "", p[m]); gsub(/\047/, "", p[m])
      t[m] = line; sub(/^.*, pathType: /, "", t[m]); sub(/,.*/, "", t[m])
      b[m] = line; sub(/^.*, backend: /, "", b[m]); sub(/ .*/, "", b[m])
    }
    END {
      count = split("pools pools/ID pools/ID/supernets pools/ID/supernets/ID requests requests/ID requests/ID/cancel requests/ID/approve requests/ID/reject allocations allocations/ID allocations/ID/arin/retry allocations/ID/return-request allocations/ID/return-confirm", want, " ")
      for (host in hosts) for (j = 1; j <= count; j++) {
        w = "/api/v1/lir/" want[j]
        gsub(/ID/, "11111111-2222-4333-8444-555555555555", w)
        best = 0; size = -1
        for (k = 1; k <= m; k++) {
          if (h[k] != host) continue
          len = length(p[k])
          if (t[k] == "Exact") { if (p[k] != w) continue; len = 1000000 }
          else if (t[k] == "Prefix") { q = p[k]; sub(/\/$/, "", q); if (index(w "/", q "/") != 1) continue }
          else if (p[k] ~ /[(][?]/ || w !~ ("^(" p[k] ")")) continue   # awk knows no lookaheads either
          if (len > size) { size = len; best = k }
        }
        if (!best || b[best] != "lir") print host w " leads to " (best ? b[best] " by " p[best] : "nothing")
      }
    }' "$1" > "$tmp/astray"
  [ ! -s "$tmp/astray" ] || problem "$(head -n 1 "$tmp/astray")"
}
# notes <title> <helm arguments>: what helm prints after an upgrade. Follow with
# `says` and `says_not`. `helm template` leaves NOTES.txt out, and Helm 3.15
# wants a cluster even for `helm install --dry-run=client`, so a copy of the
# chart holds the same text in a ConfigMap.
notes() {
  start "notes:    $1"
  shift
  usable=no
  if [ ! -d "$tmp/with-notes" ]; then
    cp -R "$chart" "$tmp/with-notes"
    {
      echo '{{- define "check.notes" }}'
      cat "$chart/templates/NOTES.txt"
      echo '{{- end }}'
      printf 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: check-notes\ndata:\n  notes: |\n    NOTES:\n'
      echo '    {{- include "check.notes" . | nindent 4 }}'
    } > "$tmp/with-notes/templates/check-notes.yaml"
  fi
  if helm template dcim "$tmp/with-notes" -s templates/check-notes.yaml "$@" > "$tmp/out" 2> "$tmp/err"; then
    usable=yes
    sed -n '/^    NOTES:/,$p' "$tmp/out" > "$tmp/err"   # `says` reads this
    [ -s "$tmp/err" ] || problem "no notes"
  else
    problem "refused: $(message | cut -c 1-300)"
  fi
}
lost 'own hosts, /api to otter-go' broad a.example.test /api
lost 'own hosts, /api/ to otter-go' broad-slash a.example.test /api/
lost 'own hosts, /api/v1/lir to otter-go' to-otter-go a.example.test /api/v1/lir "$lir_line" remove
lost 'own hosts, only an Exact path to lir' exact a.example.test /api
# shellcheck disable=SC2016 # a regular expression, not a command
lost 'own hosts, a regular expression to otter-go' regex a.example.test '/api(/|$)(.*)' "$regex_line"
lost 'own hosts, the second one to otter-go' second b.example.test /api
lost 'an expression for LIR and other APIs' regex-many a.example.test '/api/v1/(lir|ipam|auth)/.*' "$long_line"
lost 'a very long expression' regex-long a.example.test '/api/v1/(alerts|' "$longer_line"
lost 'an expression that starts with LIR but covers more' regex-either a.example.test '/api/v1/lir/|/api/v1/ipam/' "$long_line"
# shellcheck disable=SC2016 # a regular expression, not a command
lost 'an expression for LIR alone' regex-lir a.example.test '/api/v1/lir(/|$)(.*)' "$lir_line" remove
lost 'approvals to otter-go' approve a.example.test '/api/v1/lir/requests/[^/]+/approve' - remove
lost 'single pools to otter-go' pool-items a.example.test '/api/v1/lir/pools/.+' - remove
lost 'Exact paths to lir for the three collections' exact-lists a.example.test /api
lost 'an Exact path to otter-go' exact-otter-go a.example.test /api/v1/lir/pools - remove
lost 'many paths to otter-go' many a.example.test 'and 2 more' "$lir_line" remove
lost 'three hosts, two kinds of advice' three c.example.test /api "$lir_line" remove
lost 'an unreadable path beside /api' unread-and-broad a.example.test /api "$lir_line"
# Nothing can tell what an unreadable path takes, so none excuses /api.
lost '/api to otter-go, all but /api to finch' unread-finch a.example.test /api "$lir_line"
lost '/api to otter-go, an unreadable path to lir' unread-to-lir a.example.test /api "$lir_line"
# shellcheck disable=SC2016 # nginx's
refuse 'an expression with a rewrite-target' -f "$peers" -f "$tmp/regex.yaml" \
  --set-string 'ingress.annotations.nginx\.ingress\.kubernetes\.io/rewrite-target=/$2'
says 'Your rewrite-target annotation applies to that line too.'
follow_advice 'an expression with a rewrite-target' regex
refuse 'own hosts, /api to otter-go, no allowFrom' -f "$tmp/broad.yaml"
says "$c3 otter-go"
says 'allowFrom:'
# The part to paste, without the text around it.
awk '/^(lir|wren):$/ { on = 1 } /^$/ { on = 0 } on' "$tmp/err" > "$tmp/pasted.yaml"
follow_advice 'own hosts, /api to otter-go, no allowFrom' broad "$tmp/pasted.yaml"

c4='wren.upstreams.lir leads to otter-go'
for host in dcim-otter-go dcim-otter-go.default.svc.cluster.local api api.default.svc.cluster.local; do
  refuse "wren.upstreams.lir names $host" -f "$peers" --namespace default \
    --set "wren.upstreams.lir=http://$host:8000" # NOSONAR shell:S5332 in-cluster address, never called
  says "$c4"
done

refuse 'default values without allowFrom'
says 'allowFrom:'
says 'ingress.hosts leads to lir and wren'
refuse 'path to a disabled wren' -f "$peers" --set wren.enabled=false
says 'wren.enabled is false'
refuse 'path /t/lir to wren' -f "$peers" -f "$tmp/public-gateway.yaml"
says 'must not lead to wren'
refuse 'no jwtSecret' -f "$peers" --set global.config.jwtSecret=
says 'lir needs global.config.jwtSecret'
says 'noLIR'

# --- Rendered ---

render 'default values with allowFrom' -f "$peers"
has_route dcim.example.mil /api/v1/lir dcim-lir
has_route dcim.example.mil /lir dcim-wren
has_object Service dcim-lir
has_object Service dcim-wren
admits finch
admits wren
finch_to_lir
cp "$tmp/routes" "$tmp/default-routes" 2>/dev/null || : > "$tmp/default-routes"

render 'finch off' -f "$peers" --set finch.enabled=false
has_object NetworkPolicy dcim-dcim-lir
admits wren
admits_not finch

render 'k3d values' -f "$chart/values-k3d.yaml"
has_route dcim.local /api/v1/lir dcim-lir
finch_to_lir

render 'own hosts, /api/v1/lir to lir' -f "$peers" -f "$tmp/own.yaml"
has_route a.example.test /api/v1/lir dcim-lir
finch_to_lir

render 'own hosts, only finch, no allowFrom' -f "$tmp/finch-only.yaml"
has_route a.example.test / dcim-finch
admits finch
finch_to_lir

render 'a second host with only /api/v1/ingest' -f "$peers" -f "$tmp/ingest.yaml"
has_route ingest.example.test /api/v1/ingest dcim-otter-go
has_route a.example.test /api/v1/lir dcim-lir

render 'the old supernets/.../move rule' -f "$peers" -f "$tmp/move.yaml"
has_route a.example.test '/api/v1/ipam/supernets/[^/]+/move' dcim-otter-go
has_route a.example.test /api/v1/lir dcim-lir

render 'ingress off, no allowFrom' --set ingress.enabled=false
no_object Ingress dcim-dcim
has_object Service dcim-lir
admits finch
finch_to_lir

render 'wren off, own hosts without /lir' -f "$peers" -f "$tmp/own.yaml" --set wren.enabled=false
no_object Service dcim-wren
has_object Service dcim-lir
has_route a.example.test /api/v1/lir dcim-lir
finch_to_lir

render 'noLIR, default hosts, no allowFrom' --set "$no_lir"
without_lir_and_wren
if [ "$usable" = yes ]; then
  # Every other path has to stay.
  grep -vE ' dcim-(lir|wren)$' "$tmp/default-routes" > "$tmp/want-routes" || true
  if [ ! -s "$tmp/want-routes" ]; then
    problem "no paths of the default values to compare with"
  elif ! cmp -s "$tmp/want-routes" "$tmp/routes"; then
    problem "the other ingress paths differ from the default ones"
  fi
fi

render 'noLIR, own hosts without LIR paths' -f "$tmp/broad.yaml" --set "$no_lir"
without_lir_and_wren
has_route a.example.test /api dcim-otter-go
has_route a.example.test / dcim-finch

render 'noLIR, own hosts with LIR paths' -f "$tmp/own-lir-wren.yaml" --set "$no_lir"
without_lir_and_wren
has_route a.example.test /api dcim-otter-go
has_route a.example.test / dcim-finch

render 'noLIR, ingress off' --set "$no_lir,ingress.enabled=false"
without_lir_and_wren

render 'no otter-go, lir on' -f "$peers" -f "$tmp/no-otter-go.yaml" --set otter-go.enabled=false
has_route a.example.test /api/v1/lir dcim-lir
has_object Service dcim-lir
no_object Deployment dcim-otter-go

render 'no otter-go, lir and wren off' \
  --set otter-go.enabled=false,lir.enabled=false,wren.enabled=false,ingress.enabled=false
without_lir_and_wren

console=https://console.example.test
render 'console with the LIR tool' -f "$peers" \
  --set global.config.console.mode=both,global.config.console.lirToolId=lir \
  --set "global.config.console.issuer=$console,global.config.console.jwksUrl=$console/jwks.json" \
  --set global.config.console.requiredAcr=example
has_route dcim.example.mil /api/v1/lir dcim-lir
has_object Deployment dcim-otter-go
if [ "$usable" = yes ]; then
  object Deployment dcim-otter-go | grep -A 1 OTTER_CONSOLE_LIR_TOOL_ID | grep -qE 'value: "?lir"?' ||
    problem "otter-go does not get the LIR tool id"
fi

# "This release" only: other hosts that start alike are a site's own business.
for host in lir.example.test api.example.test other-otter-go.elsewhere.svc.cluster.local; do
  render "wren.upstreams.lir names $host" -f "$peers" --set "wren.upstreams.lir=https://$host"
done

render 'an expression to lir for all of LIR' -f "$peers" -f "$tmp/items.yaml"
leads_to_lir "$tmp/items.yaml"
render 'a host listed twice' -f "$peers" -f "$tmp/twice.yaml"
render 'a host for heron alone' -f "$peers" -f "$tmp/heron.yaml"
render 'an unreadable path to otter-go' -f "$peers" -f "$tmp/unread.yaml"
render 'a host name that YAML reads as a number' -f "$peers" -f "$tmp/number.yaml"
has_route 12 /api/v1/lir dcim-lir
lost 'a wrong host whose name is a number' number-lost 'host 12' /api "$lir_line"

# --- NOTES.txt ---

warning='WARNING: USERS MAY LOSE THE LIR API.'
notes 'an unreadable path to otter-go' -f "$peers" -f "$tmp/unread.yaml"
says "$warning"
says 'host a.example.test, path /api/v1/(?!nothing).*, backend otter-go'
says '401 is right.'
says '404 page not found'
notes 'default values' -f "$peers"
says_not "$warning"
notes 'an unreadable path to finch, /api/v1/lir to lir' -f "$peers" -f "$tmp/unread-elsewhere.yaml"
says_not "$warning"
notes 'noLIR with an unreadable path' -f "$tmp/unread.yaml" --set "$no_lir"
says_not "$warning"
notes 'ingress off with an unreadable path' -f "$tmp/unread.yaml" --set ingress.enabled=false
says_not "$warning"

finish
echo "$total cases, $failed failed"
[ "$failed" -eq 0 ]
