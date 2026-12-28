{{- define "wren.fullname" -}}
{{- printf "%s-wren" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "wren.selectorLabels" -}}
app.kubernetes.io/name: wren
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- /*
part-of is not `dcim` on purpose. Pods labelled `dcim` get the default
NetworkPolicy, which lets every namespace in on port 8000, and policies only
add up. Wren has a narrower one of its own in the umbrella chart.
*/ -}}
{{- define "wren.labels" -}}
{{ include "wren.selectorLabels" . }}
app.kubernetes.io/component: wren
app.kubernetes.io/part-of: dcim-lir
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "wren.image" -}}
{{ .Values.global.image.registry }}/dcim-wren:{{ .Values.global.image.tag }}
{{- end -}}

{{- /* Fully qualified origin of a Service in this release. */ -}}
{{- define "wren.origin" -}}
{{- $svc := printf "%s-%s" .ctx.Release.Name .name | trunc 63 | trimSuffix "-" -}}
{{- printf "http://%s.%s.svc.%s:8000" $svc .ctx.Release.Namespace .ctx.Values.clusterDomain -}}
{{- end -}}
