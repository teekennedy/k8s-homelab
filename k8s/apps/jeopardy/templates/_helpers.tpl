{{- define "jeopardy.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "jeopardy.fullname" -}}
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

{{- define "jeopardy.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "jeopardy.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Release-wide. Select the game server with jeopardy.serverSelectorLabels, never
with this alone.
*/}}
{{- define "jeopardy.selectorLabels" -}}
app.kubernetes.io/name: {{ include "jeopardy.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}


{{- define "jeopardy.serverSelectorLabels" -}}
{{ include "jeopardy.selectorLabels" . }}
app.kubernetes.io/component: server
{{- end }}
