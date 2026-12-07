{{- define "rrgp.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "rrgp.fullname" -}}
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

{{- define "rrgp.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{ include "rrgp.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "rrgp.selectorLabels" -}}
app.kubernetes.io/name: {{ include "rrgp.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "rrgp.cacheType" -}}
{{- .Values.config.cache.type | default "none" | lower }}
{{- end }}

{{/* Fails rendering for configurations that cannot work. */}}
{{- define "rrgp.validate" -}}
{{- if not .Values.config.local.urls }}
{{- fail "config.local.urls must list at least one rreading-glasses instance, e.g. --set 'config.local.urls={http://rreading-glasses:8788}'" }}
{{- end }}
{{- if and (gt (int .Values.replicaCount) 1) (eq (include "rrgp.cacheType" .) "sqlite") }}
{{- fail "the sqlite cache supports a single replica; use replicaCount: 1 or the redis cache" }}
{{- end }}
{{- end }}

{{/* The rendered config file. */}}
{{- define "rrgp.config" -}}
{{- $cfg := deepCopy .Values.config }}
{{- $_ := set $cfg "listen" (printf ":%d" (int .Values.service.port)) }}
{{- $_ := set $cfg "adminListen" (printf ":%d" (int .Values.service.metricsPort)) }}
{{- toYaml $cfg }}
{{- end }}
