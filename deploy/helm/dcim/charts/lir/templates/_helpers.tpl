{{- define "lir.fullname" -}}
{{- printf "%s-lir" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "lir.workerFullname" -}}
{{- printf "%s-lir-worker" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "lir.selectorLabels" -}}
app.kubernetes.io/name: lir
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- /*
part-of is not `dcim` on purpose, for the API and the worker. Pods labelled
`dcim` get the default NetworkPolicy, which lets every namespace in on port
8000, and policies only add up. These have narrower ones in the umbrella.
*/ -}}
{{- define "lir.labels" -}}
{{ include "lir.selectorLabels" . }}
app.kubernetes.io/component: lir
app.kubernetes.io/part-of: dcim-lir
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- /* A name of its own, so the API's Service and PDB never match the worker. */ -}}
{{- define "lir.workerSelectorLabels" -}}
app.kubernetes.io/name: lir-worker
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "lir.workerLabels" -}}
{{ include "lir.workerSelectorLabels" . }}
app.kubernetes.io/component: lir-worker
app.kubernetes.io/part-of: dcim-lir
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "lir.image" -}}
{{ .Values.global.image.registry }}/dcim-lir:{{ .Values.global.image.tag }}
{{- end -}}

{{- /*
DSN for one process: its own if set, else the shared one, in the form pgx
accepts (see dcim.goDsn) and with a pool limit. Call with
(dict "ctx" . "pg" .Values.postgresql).
*/ -}}
{{- define "lir.dsn" -}}
{{- $dsn := regexReplaceAll "^postgresql\\+asyncpg" (.pg.dsn | default .ctx.Values.global.postgresql.dsn) "postgres" -}}
{{- if and (regexMatch "^postgres(ql)?://" $dsn) (not (contains "pool_max_conns=" $dsn)) -}}
{{- $dsn = printf "%s%spool_max_conns=%d" $dsn (ternary "&" "?" (contains "?" $dsn)) (int .pg.maxConns) -}}
{{- end -}}
{{- $dsn -}}
{{- end -}}
