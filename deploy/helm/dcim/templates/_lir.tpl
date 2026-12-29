{{- /*
Stop on values that would lead the LIR API to otter-go, which no longer serves
it, or to nothing. Refuse only what would lose LIR; everything else renders.
Included by ingress.yaml, also when the ingress is off. ci/check-lir-routes.sh
tests it.
*/ -}}
{{- define "dcim.lirChecks" -}}
{{- $v := .Values.AsMap -}}
{{- $otterGo := dig "otter-go" "enabled" false $v -}}
{{- $lir := dig "lir" "enabled" false $v -}}
{{- $wren := dig "wren" "enabled" false $v -}}
{{- if .Values.noLIR -}}
{{- $on := list -}}
{{- if $lir }}{{ $on = append $on "lir" }}{{ end -}}
{{- if $wren }}{{ $on = append $on "wren" }}{{ end -}}
{{- if dig "lir" "worker" "enabled" false $v }}{{ $on = append $on "lir.worker" }}{{ end -}}
{{- with $on -}}
{{- fail (printf "noLIR is true, but %s %s enabled. Set %s.enabled=false, or remove noLIR" (join " and " .) (ternary "is" "are" (eq (len .) 1)) (join ".enabled=false and " .)) -}}
{{- end -}}
{{- else if and $otterGo (not $lir) -}}
{{- fail "lir.enabled is false, and otter-go no longer serves the LIR API. Nothing was changed. Set lir.enabled=true. If this installation does not use LIR, set noLIR=true, lir.enabled=false and wren.enabled=false" -}}
{{- end -}}
{{- /* The host may be the bare Service name or any longer form of it. */ -}}
{{- $upstream := dig "wren" "upstreams" "lir" "" $v | default "" | toString | lower -}}
{{- if and $otterGo $wren $upstream -}}
{{- $name := regexReplaceAll "^([a-z]+://)?([^/:]*).*$" $upstream "${2}" | trimSuffix "." -}}
{{- $own := printf "^(%s|api)(\\.%s(\\.svc(\\..+)?)?)?$" (include "dcim.subchartService" (dict "ctx" . "name" "otter-go")) .Release.Namespace -}}
{{- if regexMatch $own $name -}}
{{- fail (printf "wren.upstreams.lir leads to otter-go, which no longer serves the LIR API. Leave it empty (it is %s). Nothing was changed" .Values.wren.upstreams.lir) -}}
{{- end -}}
{{- end -}}
{{- $facts := include "dcim.lirHosts" . | fromJson -}}
{{- $lost := list -}}
{{- $fixes := dict -}}
{{- range $facts.hosts -}}
{{- if .lost -}}
{{- $paths := join ", " (slice .lost 0 (min 3 (len .lost) | int)) -}}
{{- if gt (len .lost) 3 }}{{ $paths = printf "%s and %d more" $paths (sub (len .lost) 3) }}{{ end -}}
{{- $lost = append $lost (printf "host %s (path %s)" (.host | default "\"\"") $paths) -}}
{{- $fix := list -}}
{{- if .remove }}{{ $fix = append $fix "remove every line with `backend: otter-go` that is only for /api/v1/lir or for paths below it" }}{{ end -}}
{{- with .line }}{{ $fix = append $fix (printf "add this line to its paths:\n\n    %s" .) }}{{ end -}}
{{- $fix = join ", and " $fix -}}
{{- $_ := set $fixes $fix (append (get $fixes $fix | default list) (printf "host %s" (.host | default "\"\""))) -}}
{{- end -}}
{{- end -}}
{{- with $lost -}}
{{- $more := "" -}}
{{- range $fix := keys $fixes | sortAlpha -}}
{{- $more = printf "%s\n\nOn %s, %s" $more (join " and on " (get $fixes $fix)) $fix -}}
{{- end -}}
{{- if hasKey ($.Values.ingress.annotations | default dict) "nginx.ingress.kubernetes.io/rewrite-target" -}}
{{- $more = printf "%s\n\nYour rewrite-target annotation applies to that line too. lir needs the whole path, with /api/v1/lir." $more -}}
{{- end -}}
{{- $closed := list -}}
{{- if $.Values.networkPolicy.enabled -}}
{{- if not $.Values.lir.allowFrom }}{{ $closed = append $closed "lir" }}{{ end -}}
{{- if and $wren $facts.wren (not $.Values.wren.allowFrom) }}{{ $closed = append $closed "wren" }}{{ end -}}
{{- end -}}
{{- with $closed -}}
{{- $more = printf "%s\n\nThe network policies would then block your ingress controller, so your values file\nalso needs this, at the start of the line:\n%s" $more (include "dcim.allowFromSnippet" .) -}}
{{- end -}}
{{- fail (printf "ingress.hosts sends /api/v1/lir to otter-go on %s, which no longer serves it. Nothing was changed.%s" (join " and on " .) $more) -}}
{{- end -}}
{{- end -}}

{{- /*
Where each ingress host sends the LIR API, as JSON:
  wren   whether a path leads to wren
  hosts  host    its name
         lost    paths that send LIR calls to otter-go
         remove  whether some of them are for LIR only
         line    the line that sends every LIR call to lir, if one is missing
         unread  paths to otter-go that nothing here can tell about
Empty when the ingress, lir or otter-go is off.
*/ -}}
{{- define "dcim.lirHosts" -}}
{{- $v := .Values.AsMap -}}
{{- $hosts := dict -}}
{{- $wren := false -}}
{{- if and .Values.ingress.enabled (dig "lir" "enabled" false $v) (dig "otter-go" "enabled" false $v) -}}
{{- range .Values.ingress.hosts -}}
{{- /* A host may be listed more than once; its paths then add up. YAML may
read a name as a number. */ -}}
{{- $host := ternary "" (toString .host) (kindIs "invalid" .host) -}}
{{- $_ := set $hosts $host (concat (get $hosts $host | default list) (.paths | default list)) -}}
{{- range .paths }}{{ if eq .backend "wren" }}{{ $wren = true }}{{ end }}{{ end -}}
{{- end -}}
{{- end -}}
{{- /* Every route of the API (lirRoutes in packages/otter-go/cmd/lir), as a
site may send them to different places. */ -}}
{{- $id := "00000000-0000-4000-8000-000000000000" -}}
{{- $wants := list -}}
{{- range list "pools" "pools/ID" "pools/ID/supernets" "pools/ID/supernets/ID" "requests" "requests/ID" "requests/ID/cancel" "requests/ID/approve" "requests/ID/reject" "allocations" "allocations/ID" "allocations/ID/arin/retry" "allocations/ID/return-request" "allocations/ID/return-confirm" -}}
{{- $wants = append $wants (printf "/api/v1/lir/%s" (replace "ID" $id .)) -}}
{{- end -}}
{{- $result := list -}}
{{- range $host := keys $hosts | sortAlpha -}}
{{- $paths := get $hosts $host -}}
{{- $unread := list -}}
{{- $rest := list -}}
{{- $broad := 0 -}}
{{- range $p := $paths -}}
{{- $path := $p.path | default "" | toString -}}
{{- $bad := and (not (has ($p.pathType | default "") (list "Exact" "Prefix"))) (eq (include "dcim.lirReads" $path) "") -}}
{{- $own := false -}}
{{- if eq $p.backend "otter-go" -}}
{{- if $bad }}{{ $unread = append $unread $path }}{{ end -}}
{{- $hit := $bad -}}
{{- range $wants }}{{ if include "dcim.lirMatch" (dict "path" $p "want" .) }}{{ $hit = true }}{{ end }}{{ end -}}
{{- if $hit -}}
{{- /* Is the line for LIR only? One with another path as alternative is not. */ -}}
{{- $own = and (or (eq $path "/api/v1/lir") (hasPrefix "/api/v1/lir/" $path) (hasPrefix "/api/v1/lir(" $path)) (not (contains "|/" $path)) -}}
{{- if not $own }}{{ $broad = max $broad (len $path) | int }}{{ end -}}
{{- end -}}
{{- end -}}
{{- if not $own }}{{ $rest = append $rest $p }}{{ end -}}
{{- end -}}
{{- $lost := list -}}
{{- $add := false -}}
{{- range $want := $wants -}}
{{- $now := include "dcim.lirWinner" (dict "paths" $paths "want" $want) | fromJson -}}
{{- if eq $now.backend "otter-go" -}}
{{- $lost = append $lost $now.path | uniq -}}
{{- end -}}
{{- if ne (include "dcim.lirWinner" (dict "paths" $rest "want" $want) | fromJson).backend "lir" }}{{ $add = true }}{{ end -}}
{{- end -}}
{{- /* The longest path wins, so the new line must be longer than any for
otter-go that also covers other APIs. */ -}}
{{- $line := "" -}}
{{- if $add -}}
{{- $line = "- { path: /api/v1/lir, pathType: Prefix, backend: lir }" -}}
{{- if ge $broad (len "/api/v1/lir") -}}
{{- $long := "/api/v1/lir(/|$)(.*)" -}}
{{- if ge $broad (len $long) }}{{ $long = "/api/v1/lir/(pools|requests|allocations)(/|$)(.*)" }}{{ end -}}
{{- if ge $broad (len $long) }}{{ $long = printf "%s%s" $long (repeat (add 1 (div (sub $broad (len $long)) 4) | int) "(.*)") }}{{ end -}}
{{- $line = printf "- { path: '%s', pathType: ImplementationSpecific, backend: lir }" $long -}}
{{- end -}}
{{- end -}}
{{- $result = append $result (dict "host" $host "lost" $lost "remove" (lt (len $rest) (len $paths)) "line" $line "unread" ($unread | uniq)) -}}
{{- end -}}
{{- dict "wren" $wren "hosts" $result | toJson -}}
{{- end -}}

{{- /* "yes" if Go can read this regular expression, else nothing. The empty
alternative matches everything. Controllers may know more, such as lookaheads. */ -}}
{{- define "dcim.lirReads" -}}
{{- if regexMatch (printf "^(?:%s)|" .) "" }}yes{{ end -}}
{{- end -}}

{{- /* "yes" if the ingress path `path` covers the request path `want`. */ -}}
{{- define "dcim.lirMatch" -}}
{{- $path := .path.path | default "" | toString -}}
{{- $type := .path.pathType | default "" -}}
{{- $match := false -}}
{{- if eq $type "Exact" -}}
{{- $match = eq $path .want -}}
{{- else if eq $type "Prefix" -}}
{{- $match = hasPrefix (printf "%s/" (trimSuffix "/" $path)) (printf "%s/" .want) -}}
{{- else -}}
{{- /* What it means is up to the controller. Most take a regular expression. */ -}}
{{- $match = regexMatch (printf "^(?:%s)" $path) .want -}}
{{- end -}}
{{- if $match }}yes{{ end -}}
{{- end -}}

{{- /* The one of `paths` that `want` takes, as JSON: Exact before the longest,
and the first of equals. Only otter-go ever served LIR besides lir and finch,
so a host whose paths lead elsewhere, such as one for heron, has none to lose. */ -}}
{{- define "dcim.lirWinner" -}}
{{- $best := dict "backend" "" "path" "" "type" "" -}}
{{- $bestLen := -1 -}}
{{- $want := .want -}}
{{- range .paths -}}
{{- $path := .path | default "" | toString -}}
{{- $len := ternary 1000000 (len $path) (eq (.pathType | default "") "Exact") -}}
{{- if and (gt $len $bestLen) (include "dcim.lirMatch" (dict "path" . "want" $want)) -}}
{{- $best = dict "backend" .backend "path" $path "type" (.pathType | default "") -}}
{{- $bestLen = $len -}}
{{- end -}}
{{- end -}}
{{- $best | toJson -}}
{{- end -}}
