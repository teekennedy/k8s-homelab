{{/*
Expand the name of the chart.
*/}}
{{- define "wizarr.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "wizarr.fullname" -}}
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
{{- define "wizarr.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "wizarr.labels" -}}
helm.sh/chart: {{ include "wizarr.chart" . }}
{{ include "wizarr.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "wizarr.selectorLabels" -}}
app.kubernetes.io/name: {{ include "wizarr.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "wizarr.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "wizarr.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
A wizard step file as JSON: optional YAML front matter between --- lines
(title, category, requires, require_interaction), then the markdown.
Takes a dict with "path" and "content".
*/}}
{{- define "wizarr.wizardStep" -}}
{{- $meta := dict }}
{{- $body := .content }}
{{- if hasPrefix "---\n" .content }}
{{- $rest := trimPrefix "---\n" .content }}
{{- if not (contains "\n---\n" $rest) }}
{{- fail (printf "%s: the front matter has no closing ---" .path) }}
{{- end }}
{{- $parts := splitn "\n---\n" 2 $rest }}
{{- $meta = fromYaml $parts._0 }}
{{- if hasKey $meta "Error" }}
{{- fail (printf "%s: the front matter is not valid YAML: %s" .path $meta.Error) }}
{{- end }}
{{- $unknown := without (keys $meta) "title" "category" "requires" "require_interaction" }}
{{- if $unknown }}
{{- fail (printf "%s: unknown front matter keys %s" .path ($unknown | sortAlpha | join ", ")) }}
{{- end }}
{{- $body = $parts._1 }}
{{- end }}
{{- dict "file" .path "title" (index $meta "title") "category" (index $meta "category") "requires" (index $meta "requires") "require_interaction" (index $meta "require_interaction") "markdown" $body | toJson }}
{{- end }}
