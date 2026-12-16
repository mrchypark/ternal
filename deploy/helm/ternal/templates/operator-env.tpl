{{/* Explicit mode only for workloads owned by this chart. The official
controller supplies identity and the profile for managed application Pods. */}}
{{- define "ternal.directMode" -}}
- name: RHIZA_APP_MODE
  value: direct
{{- end -}}
