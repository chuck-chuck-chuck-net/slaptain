{{/*
Expand the name of the chart.
*/}}
{{- define "operator.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "operator.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "operator.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "operator.labels" -}}
helm.sh/chart: {{ include "operator.chart" . }}
{{ include "operator.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "operator.selectorLabels" -}}
app.kubernetes.io/name: {{ include "operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "operator.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "operator.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
The namespaces the operator is confined to (ADR-053), comma-joined; empty
elements and duplicates are dropped, as the manager drops them from
WATCH_NAMESPACE. Empty means every namespace. The RoleBindings and WATCH_NAMESPACE are
both rendered from this one helper, so they cannot disagree.
*/}}
{{- define "operator.watchNamespaces" -}}
{{- $namespaces := .Values.watchNamespaces | default list }}
{{- if not (kindIs "slice" $namespaces) }}
{{- fail (printf "watchNamespaces must be a list of namespace names, got %v" $namespaces) }}
{{- end }}
{{- $names := list }}
{{- range $namespaces }}
{{- if not (kindIs "string" .) }}
{{- fail (printf "watchNamespaces: %v is not a string (--set-string reads it as one)" .) }}
{{- end }}
{{- with trim . }}
{{- $names = append $names . }}
{{- end }}
{{- end }}
{{- $names | uniq | join "," }}
{{- end }}
