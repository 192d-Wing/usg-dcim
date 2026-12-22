{{- define "dhcpSite.fullname" -}}
{{- $name := .Values.server.name | default .Release.Name -}}
{{- $full := ternary .Release.Name (printf "%s-%s" .Release.Name $name) (contains $name .Release.Name) -}}
{{- /* Kubernetes adds up to 11 characters for a StatefulSet's pod label. */ -}}
{{- $full | trunc 52 | trimSuffix "-" -}}
{{- end -}}

{{- define "dhcpSite.labels" -}}
app.kubernetes.io/name: dhcp-site
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/part-of: dcim
app.kubernetes.io/managed-by: {{ .Release.Service }}
dcim.io/dhcp-server-id: {{ .Values.server.id | quote }}
dcim.io/dhcp-server-name: {{ .Values.server.name | quote }}
dcim.io/fabric-id: {{ .Values.server.fabricId | quote }}
{{- end -}}

{{- define "dhcpSite.selectorLabels" -}}
app.kubernetes.io/name: dhcp-site
app.kubernetes.io/instance: {{ .Release.Name }}
dcim.io/dhcp-server-id: {{ .Values.server.id | quote }}
{{- end -}}

{{- /* 4 or 6; anything else stops the render. */}}
{{- define "dhcpSite.family" -}}
{{- $f := toString .Values.server.family -}}
{{- if not (has $f (list "4" "6")) -}}
{{- fail (printf "server.family must be 4 or 6, got %q" $f) -}}
{{- end -}}
{{- $f -}}
{{- end -}}

{{- /* Values of chart 0.1 that no longer do anything. */}}
{{- define "dhcpSite.checkRemovedValues" -}}
{{- if or .Values.ctrlAgent .Values.replicaCount .Values.image.ctrlAgent .Values.image.dhcp6 (hasKey .Values.server "dhcpv6") -}}
{{- fail "ctrlAgent, replicaCount, image.ctrlAgent, image.dhcp6 and server.dhcpv6 were removed in dhcp-site 0.2: see \"Upgrading from 0.1\" in the chart README" -}}
{{- end -}}
{{- end -}}

{{- /*
  The configuration a new volume starts with, as JSON. KEA_LISTEN is
  replaced at every start, by start.sh.
*/}}
{{- define "dhcpSite.keaConfig" -}}
{{- $family := include "dhcpSite.family" . -}}
{{- $name := printf "kea-dhcp%s" $family -}}
{{- $client := dict "user-file" "username" "password-file" "password" -}}
{{- $socket := dict
      "socket-type" "http"
      "socket-address" (ternary "0.0.0.0" "::" (eq $family "4"))
      "socket-port" (int .Values.api.port)
      "authentication" (dict "type" "basic" "realm" "kea" "directory" "/etc/kea-auth" "clients" (list $client)) -}}
{{- if .Values.api.tls.enabled -}}
{{- $_ := set $socket "cert-file" "/etc/kea-tls/tls.crt" -}}
{{- $_ := set $socket "key-file" "/etc/kea-tls/tls.key" -}}
{{- $_ := set $socket "trust-anchor" "/etc/kea-tls/ca.crt" -}}
{{- /* DCIM authenticates with the password, not a client certificate. */ -}}
{{- $_ := set $socket "cert-required" false -}}
{{- end -}}
{{- /* Exit rather than run without a DHCP socket; retry because an IPv6
       address is not usable in its first moments. */ -}}
{{- $interfaces := dict
      "interfaces" (list "KEA_LISTEN")
      "service-sockets-require-all" true
      "service-sockets-max-retries" 10
      "service-sockets-retry-wait-time" 1000 -}}
{{- $conf := dict
      "interfaces-config" $interfaces
      "control-sockets" (list $socket)
      "hooks-libraries" (list
        (dict "library" "/usr/lib/kea/hooks/libdhcp_subnet_cmds.so")
        (dict "library" "/usr/lib/kea/hooks/libdhcp_host_cmds.so"))
      "lease-database" (dict "type" "memfile" "persist" true "name" (printf "/var/lib/kea/%s-leases.csv" $name))
      (printf "subnet%s" $family) list
      "loggers" (list (dict "name" $name "severity" "INFO" "output-options" (list (dict "output" "stdout")))) -}}
{{- if eq $family "4" -}}
{{- /* Relayed unicast needs no raw sockets. */ -}}
{{- $_ := set $interfaces "dhcp-socket-type" "udp" -}}
{{- /* Clients renew directly with this address. The default is the pod's
       own, which they may not reach and which changes. */ -}}
{{- $v4 := list -}}
{{- range .Values.service.anycastIPs -}}
{{- if not (contains ":" .) -}}{{- $v4 = append $v4 . -}}{{- end -}}
{{- end -}}
{{- if $v4 -}}
{{- $_ := set $conf "option-data" (list (dict "name" "dhcp-server-identifier" "data" (first $v4))) -}}
{{- end -}}
{{- end -}}
{{- $conf = mergeOverwrite $conf (deepCopy .Values.kea.extraConfig) -}}
{{- dict (printf "Dhcp%s" $family) $conf | toPrettyJson -}}
{{- end -}}
