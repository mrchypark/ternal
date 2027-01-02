{{- define "ternal.storageRoot" -}}
{{- $cluster := default "ternal" .Values.data.clusterID -}}
{{- $base := ternary "managed" "clusters" .Values.operator.enabled -}}
{{- $root := default (printf "%s/%s" $base $cluster) .Values.data.objectStore.prefix -}}
{{- if and .Values.operator.enabled (has "clusters" (splitList "/" $root)) -}}
{{- fail "managed object storage prefix must not contain the reserved clusters component" -}}
{{- end -}}
{{- $root -}}
{{- end -}}

{{- define "ternal.dataIdentity" -}}
{{- $data := default dict .Values.data -}}
{{- $mode := default "standalone" $data.mode -}}
{{- $clusterID := default "ternal" $data.clusterID -}}
{{- $schemaVersion := int $data.schemaVersion -}}
{{- $objectStore := default dict $data.objectStore -}}
{{- $prefix := include "ternal.storageRoot" . -}}
{{- $memberIDs := "" -}}
{{- $peerPort := 0 -}}
{{- if eq $mode "ha" -}}
{{- $clusterID = required "data.clusterID is required for data.mode=ha" $data.clusterID -}}
{{- $ha := default dict $data.ha -}}
{{- $memberIDs = printf "%s-0,%s-1,%s-2" .Release.Name .Release.Name .Release.Name -}}
{{- $peerPort = int (default 9090 $ha.peerPort) -}}
{{- end -}}

{{- $identity := dict
  "mode" $mode
  "clusterID" $clusterID
  "schemaVersion" $schemaVersion
  "memberIDs" $memberIDs
  "peerPort" $peerPort
  "objectStoreProvider" (default "" $objectStore.provider)
  "objectStoreEndpoint" (default "" $objectStore.endpoint)
  "objectStoreBucket" (default "" $objectStore.bucket)
  "objectStorePrefix" $prefix
  "objectStoreRegion" (default "" $objectStore.region)
  "objectStoreInsecure" ($objectStore.insecure | default false)
  "objectStoreDurability" (default "before-ack" $objectStore.durability)
  "secretName" (default .Release.Name .Values.secrets.existingSecret) -}}
{{- if eq (default "" $objectStore.provider) "azure" -}}
{{- $_ := set $identity "azureStorageAccount" (default "" (default dict $objectStore.azure).storageAccount) -}}
{{- $_ := set $identity "azureBlobEndpoint" (include "ternal.azureBlobEndpoint" .) -}}
{{- end -}}
{{- if eq $mode "local" -}}
{{- $_ := set $identity "localArchiveNamespace" (clean (printf "%s/%s/local/v1" $prefix $clusterID)) -}}
{{- $_ := set $identity "localStorageDomain" "ternal-local-v1" -}}
{{- end -}}
{{- $identity | toJson | sha256sum | trunc 32 -}}
{{- end -}}

{{- define "ternal.dataConfigMapName" -}}
{{- printf "%s-data-%s" (trunc 25 .Release.Name | trimSuffix "-") (include "ternal.dataIdentity" .) -}}
{{- end -}}

{{/* Data-only, direct values shared by Local recovery init and API. */}}
{{- define "ternal.localDataEnv" -}}
{{- $data := .Values.data -}}
{{- $objectStore := $data.objectStore -}}
- name: TERNAL_DATA_LOCAL
  value: "1"
- name: TERNAL_DATA_MULTI_NODE
  value: "0"
- name: TERNAL_DATA_DIR
  value: /data/ternal
- name: TERNAL_DATA_CLUSTER_ID
  value: {{ $data.clusterID | quote }}
- name: TERNAL_DATA_NODE_ID
  value: node-1
- name: TERNAL_LOCAL_PREFLIGHT_STAGING_DIR
  value: /staging
- name: TERNAL_LOCAL_PREFLIGHT_RECEIPT_FILE
  value: /staging/preflight.json
- name: TERNAL_LOCAL_PREFLIGHT_SCOPE
  valueFrom:
    fieldRef:
      apiVersion: v1
      fieldPath: metadata.uid
- name: TERNAL_LOCAL_WRITER_GC_QUIESCENCE_ACK
  value: "1"
- name: TERNAL_TRUST_ANCHOR_CONFIGMAP
  value: {{ $data.trustAnchorConfigMap | quote }}
- name: TERNAL_TRUST_ANCHOR_NAMESPACE
  value: {{ .Release.Namespace | quote }}
- name: TERNAL_OBJECT_STORE_PROVIDER
  value: {{ $objectStore.provider | quote }}
- name: TERNAL_OBJECT_STORE_ENDPOINT
  value: {{ default "" $objectStore.endpoint | quote }}
- name: TERNAL_OBJECT_STORE_BUCKET
  value: {{ $objectStore.bucket | quote }}
- name: TERNAL_OBJECT_STORE_PREFIX
  value: {{ default (printf "clusters/%s" $data.clusterID) $objectStore.prefix | quote }}
- name: TERNAL_OBJECT_STORE_REGION
  value: {{ default "" $objectStore.region | quote }}
- name: TERNAL_OBJECT_STORE_INSECURE
  value: {{ ternary "true" "false" ($objectStore.insecure | default false) | quote }}
- name: TERNAL_OBJECT_STORE_DURABILITY
  value: before-ack
{{ include "ternal.azurePublicEnv" . }}
{{- end -}}

{{/* Public configuration is direct env: an old runtime Secret cannot redirect it. */}}
{{- define "ternal.voterEnv" -}}
{{- $config := include (print .Template.BasePath "/configmap.yaml") . | fromYaml -}}
{{- range $name, $value := $config.data }}
- name: {{ $name }}
  value: {{ $value | toString | quote }}
{{- end }}
- name: TERNAL_DATA_LOCAL
  value: "0"
{{- if ne .Values.data.mode "ha" }}
- name: TERNAL_DATA_MULTI_NODE
  value: "0"
- name: TERNAL_DATA_NODE_ID
  value: node-1
- name: TERNAL_DATA_CLUSTER_MEMBERS
  value: ""
- name: TERNAL_DATA_EXPECTED_MEMBER_IDS
  value: ""
- name: TERNAL_DATA_BIND_ADDR
  value: "127.0.0.1:0"
- name: TERNAL_DATA_PEER_ADDR
  value: "127.0.0.1:0"
{{- end }}
- name: TERNAL_OBJECT_STORE_DIR
  value: ""
- name: TERNAL_OPERATOR_BIND
  value: ""
- name: TERNAL_TRUST_ANCHOR_CONFIGMAP
  value: {{ .Values.data.trustAnchorConfigMap | quote }}
- name: TERNAL_TRUST_ANCHOR_NAMESPACE
  value: {{ .Release.Namespace | quote }}
{{- end -}}

{{- define "ternal.azureBlobEndpoint" -}}
{{- $azure := default dict .Values.data.objectStore.azure -}}
{{- default (printf "https://%s.blob.core.windows.net" (default "" $azure.storageAccount)) $azure.blobEndpoint -}}
{{- end -}}

{{- define "ternal.objectStoreCredentialKeys" -}}
{{- if eq .Values.data.objectStore.provider "azure" -}}
{{- list "TERNAL_OBJECT_STORE_AZURE_STORAGE_ACCOUNT_KEY" "TERNAL_OBJECT_STORE_AZURE_CONNECTION_STRING" "TERNAL_OBJECT_STORE_AZURE_CLIENT_SECRET" | toJson -}}
{{- else -}}
{{- list "TERNAL_OBJECT_STORE_ACCESS_KEY" "TERNAL_OBJECT_STORE_SECRET_KEY" "TERNAL_OBJECT_STORE_SESSION_TOKEN" | toJson -}}
{{- end -}}
{{- end -}}

{{- define "ternal.azurePublicEnv" -}}
{{- if eq .Values.data.objectStore.provider "azure" -}}
{{- $azure := default dict .Values.data.objectStore.azure -}}
- name: TERNAL_OBJECT_STORE_AZURE_STORAGE_ACCOUNT
  value: {{ $azure.storageAccount | quote }}
- name: TERNAL_OBJECT_STORE_AZURE_BLOB_ENDPOINT
  value: {{ include "ternal.azureBlobEndpoint" . | quote }}
- name: TERNAL_OBJECT_STORE_AZURE_TENANT_ID
  value: {{ default "" $azure.tenantID | quote }}
- name: TERNAL_OBJECT_STORE_AZURE_CLIENT_ID
  value: {{ default "" $azure.clientID | quote }}
- name: TERNAL_OBJECT_STORE_AZURE_USER_ASSIGNED_ID
  value: {{ default "" $azure.userAssignedID | quote }}
- name: TERNAL_OBJECT_STORE_AZURE_EMULATOR
  value: "0"
{{- end -}}
{{- end -}}

{{- define "ternal.goauthyName" -}}
{{- printf "%s-goauthy" .Release.Name -}}
{{- end -}}

{{- define "ternal.goauthyIssuer" -}}
{{- $g := default dict .Values.goauthy -}}
{{- if $g.issuer -}}
{{- $g.issuer -}}
{{- else if (default dict $g.tls).secretName -}}
{{- printf "https://%s.%s.svc.cluster.local:%d" (include "ternal.goauthyName" .) .Release.Namespace (int (default 18181 $g.port)) -}}
{{- else -}}
{{- printf "http://127.0.0.1:%d" (int (default 18181 $g.port)) -}}
{{- end -}}
{{- end -}}

{{- define "ternal.oidcCAConfigMap" -}}
{{- $ca := default "" .Values.oidc.caConfigMap -}}
{{- if and (not $ca) ((default dict .Values.goauthy).enabled | default false) -}}
{{- $ca = default "" (default dict .Values.goauthy.tls).caConfigMap -}}
{{- end -}}
{{- $ca -}}
{{- end -}}

{{- define "ternal.workloadValidations" -}}
{{- $imageTag := default "" .Values.image.tag -}}
{{- $imageDigest := default "" .Values.image.digest -}}
{{- if $imageDigest -}}
{{- if not (regexMatch "^sha256:[a-f0-9]{64}$" $imageDigest) -}}
{{- fail "image.digest must be a sha256 digest" -}}
{{- end -}}
{{- else -}}
{{- $imageTag = required "image.tag is required" $imageTag -}}
{{- end -}}
{{- $data := default dict .Values.data -}}
{{- $dataMode := default "standalone" $data.mode -}}
{{- $haMode := eq $dataMode "ha" -}}
{{- $localMode := eq $dataMode "local" -}}
{{- $local := default dict $data.local -}}
{{- $singleNode := default dict $data.singleNode -}}
{{- $singleNodeEnabled := $singleNode.enabled | default false -}}
{{- $operator := default dict .Values.operator -}}
{{- $operatorEnabled := $operator.enabled | default false -}}
{{- if or (not (kindIs "bool" $operator.liveBlueGreen)) (and $operator.liveBlueGreen (not (and $operatorEnabled $haMode $operator.guardOnly (eq $operator.automaticRecovery "A")))) -}}
{{- fail "operator.liveBlueGreen requires managed GuardOnly HA and automaticRecovery=A" -}}
{{- end -}}
{{- if .Release.IsUpgrade -}}
{{- if $operatorEnabled -}}
{{- fail "managed RhizaCluster is install-only; use the official Rhiza upgrade procedure, not an in-place Helm conversion" -}}
{{- else if .Capabilities.APIVersions.Has "rhiza.mrchypark.dev/v1alpha2/RhizaCluster" -}}
{{- if lookup "rhiza.mrchypark.dev/v1alpha2" "RhizaCluster" .Release.Namespace .Release.Name -}}
{{- fail "cannot replace a managed RhizaCluster with a direct workload" -}}
{{- end -}}
{{- end -}}
{{- $otherKind := ternary "StatefulSet" "Deployment" (eq $dataMode "standalone") -}}
{{- if (lookup "apps/v1" $otherKind .Release.Namespace .Release.Name) -}}
{{- fail "data mode is immutable across workload kinds; create a new Helm release for a greenfield cluster" -}}
{{- end -}}
{{- end -}}
{{- if and (not $imageDigest) (eq $imageTag "latest") -}}
{{- fail "image.tag must not be latest; use an immutable build tag" -}}
{{- end -}}
{{- if .Values.persistence.enabled -}}
{{- fail "PVC persistence is unsupported; use Rhiza object storage and keep persistence.enabled=false" -}}
{{- end -}}
{{- if $singleNodeEnabled -}}
{{- if not (and (kindIs "bool" $singleNode.enabled) (eq $dataMode "standalone")) -}}
{{- fail "data.singleNode.enabled requires data.mode=standalone and a boolean enabled value" -}}
{{- end -}}
{{- if not (and (kindIs "bool" $data.requireObjectStore) $data.requireObjectStore) -}}
{{- fail "data.singleNode requires data.requireObjectStore=true" -}}
{{- end -}}
{{- if or $operatorEnabled ((default dict .Values.anchor).enabled | default false) -}}
{{- fail "data.singleNode requires operator.enabled=false and anchor.enabled=false" -}}
{{- end -}}
{{- if not (and $imageDigest .Values.secrets.existingSecret) -}}
{{- fail "data.singleNode requires image.digest and secrets.existingSecret" -}}
{{- end -}}
{{- end -}}
{{- if and $haMode (not .Values.secrets.existingSecret) -}}
{{- fail "data.mode=ha requires secrets.existingSecret" -}}
{{- end -}}
{{- if and $operatorEnabled (not $haMode) -}}
{{- fail "operator.enabled requires data.mode=ha" -}}
{{- end -}}
{{- if hasKey $operator "podDisruptionBudget" -}}
{{- if or (not $operatorEnabled) (not (deepEqual $operator.podDisruptionBudget (dict "enabled" true))) -}}
{{- fail "operator.podDisruptionBudget requires managed HA and exactly enabled: true" -}}
{{- end -}}
{{- end -}}
{{- if or (not (kindIs "bool" $operator.guardOnly)) (not (has $operator.automaticRecovery (list "OFF" "A" "B"))) -}}
{{- fail "operator.guardOnly must be boolean and operator.automaticRecovery must be OFF, A or B" -}}
{{- end -}}
{{- if and (ne $operator.automaticRecovery "OFF") (not $operator.guardOnly) -}}
{{- fail "automatic recovery requires operator.guardOnly=true" -}}
{{- end -}}
{{- if or (not (kindIs "bool" $operator.trustedGuardProxy)) (and $operator.trustedGuardProxy (not $operator.guardOnly)) -}}
{{- fail "operator.trustedGuardProxy requires GuardOnly and an explicit boolean" -}}
{{- end -}}
{{- if $operator.guardOnly -}}
{{- if ne (int .Values.service.port) 3000 -}}
{{- fail "GuardOnly requires service.port=3000" -}}
{{- end -}}
{{- if not $operatorEnabled -}}
{{- fail "operator.guardOnly requires operator.enabled=true" -}}
{{- end -}}
{{- if or .Values.gateway.enabled .Values.transport.managedRelay.enabled -}}
{{- fail "GuardOnly requires private HTTP and independent service routing; disable gateway and bundled relay" -}}
{{- end -}}
{{- if not (regexMatch "^[a-z]([-a-z0-9]*[a-z0-9])?$" .Release.Name) -}}
{{- fail "GuardOnly requires a DNS service label as the release name" -}}
{{- end -}}
{{- end -}}
{{- if $localMode -}}
{{- if not $imageDigest -}}
{{- fail "data.mode=local requires an approved immutable image.digest" -}}
{{- end -}}
{{- if or $operatorEnabled ((default dict .Values.anchor).enabled | default false) -}}
{{- fail "data.mode=local requires operator.enabled=false and anchor.enabled=false" -}}
{{- end -}}
{{- if ne (int $local.replicas) 1 -}}
{{- fail "data.mode=local requires data.local.replicas=1" -}}
{{- end -}}
{{- if not (and (kindIs "bool" $local.writerGCQuiescenceAcknowledged) $local.writerGCQuiescenceAcknowledged) -}}
{{- fail "data.mode=local requires explicit data.local.writerGCQuiescenceAcknowledged=true; acknowledgement is not fencing proof" -}}
{{- end -}}
{{- if ne (required "data.local.preflightReceiptFile is required" $local.preflightReceiptFile) "/staging/preflight.json" -}}
{{- fail "data.local.preflightReceiptFile must be /staging/preflight.json" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "ternal.podSpec" -}}
{{- $imageTag := default "" .Values.image.tag -}}
{{- $imageDigest := default "" .Values.image.digest -}}
{{- $secretName := .Values.secrets.existingSecret | default .Release.Name -}}
{{- $managedRelay := default dict .Values.transport.managedRelay -}}
{{- $data := default dict .Values.data -}}
{{- $dataMode := default "standalone" $data.mode -}}
{{- $haMode := eq $dataMode "ha" -}}
{{- $localMode := eq $dataMode "local" -}}
{{- $local := default dict $data.local -}}
{{- $durableVoter := and (not $localMode) $data.objectStore.provider -}}
{{- $ha := default dict $data.ha -}}
{{- $trustAnchor := default "" $data.trustAnchorConfigMap -}}
{{- $caConfigMap := include "ternal.oidcCAConfigMap" . -}}
{{- with .Values.serviceAccountName }}
serviceAccountName: {{ . | quote }}
{{- end }}
{{- if $trustAnchor }}
automountServiceAccountToken: true
{{- end }}
securityContext:
  fsGroup: 65532
  seccompProfile:
    type: RuntimeDefault
{{- if and $haMode (not (hasKey .Values "affinity")) }}
affinity:
  podAntiAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      - topologyKey: kubernetes.io/hostname
        labelSelector:
          matchLabels:
            app.kubernetes.io/name: {{ .Chart.Name }}
            app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}
{{- with .Values.image.pullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- if $localMode }}
initContainers:
  - name: ternal-local-restore
    image: "{{ .Values.image.repository }}{{ if $imageDigest }}@{{ $imageDigest }}{{ else }}:{{ $imageTag }}{{ end }}"
    imagePullPolicy: {{ .Values.image.pullPolicy }}
    command: ["/usr/local/bin/ternal-api"]
    args: ["local-restore"]
    securityContext:
      allowPrivilegeEscalation: false
      privileged: false
      capabilities:
        drop: ["ALL"]
      readOnlyRootFilesystem: true
      runAsNonRoot: true
      runAsUser: 65532
      runAsGroup: 65532
    env:
      {{- include "ternal.localDataEnv" . | nindent 6 }}
      {{- range $key := include "ternal.objectStoreCredentialKeys" . | fromJsonArray }}
      - name: {{ $key }}
        valueFrom:
          secretKeyRef:
            name: {{ $secretName }}
            key: {{ $key }}
            optional: true
      {{- end }}
    volumeMounts:
      - name: local-staging
        mountPath: /staging
      - name: data
        mountPath: /data
{{- end }}
containers:
  - name: ternal-api
    image: "{{ .Values.image.repository }}{{ if $imageDigest }}@{{ $imageDigest }}{{ else }}:{{ $imageTag }}{{ end }}"
    imagePullPolicy: {{ .Values.image.pullPolicy }}
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop:
          - ALL
      readOnlyRootFilesystem: true
      runAsNonRoot: true
      runAsUser: 65532
      {{- if $localMode }}
      runAsGroup: 65532
      {{- end }}
    ports:
      - name: http
        containerPort: 3000
{{- if $haMode }}
      - name: data-peer
        containerPort: {{ default 9090 $ha.peerPort }}
        protocol: UDP
{{- end }}
{{- if ($managedRelay.enabled | default false) }}
      - name: relay-access
        containerPort: 3001
{{- end }}
    readinessProbe:
      httpGet:
        path: /ready
        port: http
    startupProbe:
      httpGet:
        path: /health
        port: http
      periodSeconds: 5
      failureThreshold: 60
    livenessProbe:
      httpGet:
        path: /health
        port: http
    envFrom:
      - configMapRef:
          name: {{ include "ternal.dataConfigMapName" . }}
      - secretRef:
          name: {{ $secretName }}
    env:
      {{- include "ternal.directMode" . | nindent 6 }}
      {{- if $caConfigMap }}
      - name: SSL_CERT_FILE
        value: /etc/local-ca/ca-certificates.crt
      {{- end }}
      {{- if $durableVoter }}
      {{- include "ternal.voterEnv" . | nindent 6 }}
      {{- else if $localMode }}
      {{- include "ternal.localDataEnv" . | nindent 6 }}
      - name: TERNAL_REQUIRE_DATA_ADMIN_TOKEN
        value: "0"
      - name: TERNAL_OPERATOR_BIND
        value: ""
      {{- else if $trustAnchor }}
      - name: TERNAL_TRUST_ANCHOR_CONFIGMAP
        value: {{ $trustAnchor | quote }}
      - name: TERNAL_TRUST_ANCHOR_NAMESPACE
        value: {{ .Release.Namespace | quote }}
      {{- end }}
      {{- if $haMode }}
      - name: TERNAL_DATA_MULTI_NODE
        value: "1"
      - name: TERNAL_DATA_NODE_ID
        valueFrom:
          fieldRef:
            fieldPath: metadata.name
      - name: TERNAL_DATA_EXPECTED_MEMBER_IDS
        value: {{ printf "%s-0,%s-1,%s-2" .Release.Name .Release.Name .Release.Name | quote }}
      - name: TERNAL_DATA_BIND_ADDR
        value: {{ printf "0.0.0.0:%d" (int (default 9090 $ha.peerPort)) | quote }}
      - name: TERNAL_DATA_PEER_ADDR
        value: {{ printf "0.0.0.0:%d" (int (default 9090 $ha.peerPort)) | quote }}
      - name: TERNAL_DATA_CLUSTER_MEMBERS
        valueFrom:
          secretKeyRef:
            name: {{ $secretName }}
            key: TERNAL_DATA_CLUSTER_MEMBERS
      {{- end }}
    volumeMounts:
      - name: data
        mountPath: /data
      {{- if $localMode }}
      - name: local-staging
        mountPath: /staging
        readOnly: true
      {{- end }}
      {{- if $caConfigMap }}
      - name: oidc-ca
        mountPath: /etc/local-ca
        readOnly: true
      {{- end }}
volumes:
  - name: data
    emptyDir: {}
  {{- if $localMode }}
  - name: local-staging
    emptyDir:
      sizeLimit: {{ required "data.local.stagingSizeLimit is required" $local.stagingSizeLimit }}
  {{- end }}
  {{- if $caConfigMap }}
  - name: oidc-ca
    configMap:
      name: {{ $caConfigMap }}
  {{- end }}
{{- end -}}
