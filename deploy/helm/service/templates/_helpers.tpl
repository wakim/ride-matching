{{/* Chart name/version boilerplate. */}}
{{- define "service.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Required service name: k8s name = binary name = label "service". */}}
{{- define "service.name" -}}
{{- required "name is required (service name, e.g. ingest)" .Values.name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/* Common labels (labels.md/contracts: name, part-of, service). */}}
{{- define "service.labels" -}}
app.kubernetes.io/name: {{ include "service.name" . }}
app.kubernetes.io/part-of: ride-matching
service: {{ include "service.name" . }}
{{- end -}}

{{/* Selector labels: only the immutable identity. */}}
{{- define "service.selectorLabels" -}}
app.kubernetes.io/name: {{ include "service.name" . }}
{{- end -}}

{{/* Image reference, defaulting the repository to ridematching/<name>. */}}
{{- define "service.image" -}}
{{- $repo := .Values.image.repository | default (printf "ridematching/%s" (include "service.name" .)) -}}
{{- printf "%s:%s" $repo (.Values.image.tag | default "dev") -}}
{{- end -}}
