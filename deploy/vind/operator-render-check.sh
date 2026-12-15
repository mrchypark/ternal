#!/bin/sh
# Operator and recovery-anchor render checks for the Ternal chart.
set -eu

need() {
	command -v "$1" >/dev/null 2>&1 || { echo "missing required command: $1" >&2; exit 127; }
}

need helm
need yq
chart=${1:-deploy/helm/ternal}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ternal-operator-render.XXXXXX")
cleanup() {
	status=$?
	trap - EXIT INT TERM HUP
	find "$tmp" -depth -delete
	exit "$status"
}
trap cleanup EXIT INT TERM HUP

ha() {
	helm template ternal "$chart" \
		--set image.tag=render-check \
		--set data.mode=ha \
		--set-string data.clusterID=ternal-ha-a1 \
		--set data.objectStore.provider=s3 \
		--set-string data.trustAnchorConfigMap=ternal-trust-floor \
		--set-string serviceAccountName=ternal-trust-runtime \
		--set-string data.objectStore.endpoint=object-store.example.invalid:9000 \
		--set-string data.objectStore.bucket=ternal-ha \
		--set data.objectStore.insecure=true \
		--set-string secrets.existingSecret=ternal-runtime "$@"
}

# A legacy enabled flag is insufficient: a private managed profile is mandatory.
if ha --set operator.enabled=true >"$tmp/operator.yaml" 2>"$tmp/operator.err"; then
	echo 'managed HA was accepted without a profile' >&2
	exit 1
fi
grep -F 'operator.runtimeProfileSecret is required' "$tmp/operator.err" >/dev/null

managed() {
	ha --set operator.enabled=true --set-string operator.runtimeProfileSecret=ternal-profile \
		--set-string serviceAccountName=rhiza-managed-host \
		--set-string image.digest=sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef "$@"
}
managed >"$tmp/operator.yaml"
cr='select(.kind=="RhizaCluster")'
yq "$cr" "$tmp/operator.yaml" >"$tmp/cr.yaml"
test "$(yq '.apiVersion' "$tmp/cr.yaml")" = rhiza.mrchypark.dev/v1alpha2
test "$(yq '.spec.runtimeProfileRef.name' "$tmp/cr.yaml")" = ternal-profile
test "$(yq '.spec.applicationProtocol' "$tmp/cr.yaml")" = rhiza-managed-request-append-only/v1
test "$(yq '.spec.replicas' "$tmp/cr.yaml")" = 3
test "$(yq '.spec.automaticRecovery' "$tmp/cr.yaml")" = OFF
yq '.spec.workload.podTemplate.spec.containers[0]' "$tmp/cr.yaml" >"$tmp/app.yaml"
test "$(yq '.readinessProbe.httpGet.path' "$tmp/app.yaml")" = /ready
test "$(yq '.ports[] | select(.name=="peer-quic") | .containerPort' "$tmp/app.yaml")" = 9090
test "$(yq '.env[] | select(.name=="TERNAL_SESSION_KEY") | .valueFrom.secretKeyRef.name' "$tmp/app.yaml")" = ternal-runtime
test "$(yq '.env | map(.name) | unique | length' "$tmp/app.yaml")" = "$(yq '.env | length' "$tmp/app.yaml")"
if grep -Eq 'kind: (Deployment|StatefulSet|PodDisruptionBudget|PersistentVolumeClaim)|RHIZA_|TERNAL_DATA_CLUSTER_MEMBERS|envFrom:|kind: Secret' "$tmp/operator.yaml"; then
	echo 'managed workload duplicates controller-owned resources or injects unsafe variables' >&2
	exit 1
fi
test "$(yq '.env[] | select(.name=="TERNAL_OBJECT_STORE_PREFIX") | .value' "$tmp/app.yaml")" = managed/ternal-ha-a1
for bad in 'operator.automaticRecovery=true' 'operator.runtimeProfileSecret=ternal-runtime' 'serviceAccountName=default' 'data.ha.peerPort=3000' 'image.digest=' 'data.objectStore.prefix=old/clusters/existing'; do
	case "$bad" in operator.automaticRecovery=*) flag=--set ;; *) flag=--set-string ;; esac
	if managed "$flag" "$bad" >"$tmp/invalid.yaml" 2>&1; then
		echo "managed HA accepted $bad" >&2
		exit 1
	fi
done
if managed --is-upgrade >"$tmp/invalid.yaml" 2>&1; then
	echo 'managed HA accepted an in-place upgrade' >&2
	exit 1
fi

# The default remains operator-free and renders no operator resources.
ha >"$tmp/ha.yaml"
test "$(yq 'select(.kind=="StatefulSet") | .spec.template.spec.containers[0].env[] | select(.name=="RHIZA_APP_MODE") | .value' "$tmp/ha.yaml")" = direct
if grep -q 'rhiza-operator' "$tmp/ha.yaml"; then
	echo 'HA render contains operator resources while disabled' >&2
	exit 1
fi
if grep -q 'ternal-anchor' "$tmp/ha.yaml"; then
	echo 'HA render contains anchor resources while disabled' >&2
	exit 1
fi
helm template ternal "$chart" --set image.tag=render-check \
	--set-string secrets.existingSecret=fixture >"$tmp/standalone.yaml"
test "$(yq 'select(.kind=="Deployment") | .spec.template.spec.containers[0].env[] | select(.name=="RHIZA_APP_MODE") | .value' "$tmp/standalone.yaml")" = direct
if grep -Eq 'rhiza-operator|ternal-anchor' "$tmp/standalone.yaml"; then
	echo 'standalone render contains disabled recovery resources' >&2
	exit 1
fi

# Anchor is independently pinned to the external trust guard, and it never
# mounts application data or receives upstream operator state.
ha --set anchor.enabled=true \
	--set-string anchor.tlsSecretName=ternal-anchor-tls \
	--set-string anchor.tokenSecretName=ternal-anchor-token \
	--set-string anchor.tokenSecretKey=token \
	--set-string anchor.serviceAccountName=ternal-anchor >"$tmp/anchor.yaml"
anchor='select(.kind=="Deployment" and .metadata.name=="ternal-anchor")'
yq "$anchor | .spec.template.spec.containers[0].command | length" "$tmp/anchor.yaml" | grep -qx '1'
yq "$anchor | .spec.template.spec.containers[0].command[0]" "$tmp/anchor.yaml" | grep -qx '/usr/local/bin/ternal-anchor'
yq "$anchor | .spec.template.spec.serviceAccountName" "$tmp/anchor.yaml" | grep -qx 'ternal-anchor'
yq "$anchor | .spec.template.spec.containers[0].env[] | select(.name==\"TERNAL_RECOVERY_ANCHOR_ID\") | .value" "$tmp/anchor.yaml" | grep -qx 'ternal-trust-floor'
yq "$anchor | .spec.template.spec.containers[0].env[] | select(.name==\"TERNAL_TRUST_ANCHOR_CONFIGMAP\") | .value" "$tmp/anchor.yaml" | grep -qx 'ternal-trust-floor'
yq "$anchor | .spec.template.spec.containers[0].env[] | select(.name==\"TERNAL_TRUST_ANCHOR_NAMESPACE\") | .value" "$tmp/anchor.yaml" | grep -qx 'default'
yq "$anchor | .spec.template.spec.containers[0].env[] | select(.name==\"TMPDIR\") | .value" "$tmp/anchor.yaml" | grep -qx '/tmp'
yq "$anchor | .spec.template.spec.volumes[].emptyDir.sizeLimit" "$tmp/anchor.yaml" | grep -qx '512Mi'
if yq "$anchor" "$tmp/anchor.yaml" | grep -Eq 'RHIZA_|/data/ternal|claimName:'; then
	echo 'anchor carries operator or data-plane state' >&2
	exit 1
fi

# Anchor credentials and identity fail closed without reviving the operator.
for missing in \
	'--set anchor.enabled=true --set-string anchor.tokenSecretName=t --set-string anchor.tokenSecretKey=token' \
	'--set anchor.enabled=true --set-string anchor.tlsSecretName=t --set-string anchor.tokenSecretKey=token' \
	'--set anchor.enabled=true --set-string anchor.tlsSecretName=t --set-string anchor.tokenSecretName=t' \
	'--set anchor.enabled=true --set-string anchor.tlsSecretName=t --set-string anchor.tokenSecretName=t --set-string anchor.tokenSecretKey=token --set-string anchor.serviceAccountName=ternal-trust-runtime' \
	'--set anchor.enabled=true --set-string anchor.tlsSecretName=t --set-string anchor.tokenSecretName=t --set-string anchor.tokenSecretKey=token --set-string anchor.serviceAccountName=ternal-operator'; do
	# shellcheck disable=SC2086
	if ha $missing >"$tmp/invalid.yaml" 2>/dev/null; then
		echo "anchor accepted incomplete credentials: $missing" >&2
		exit 1
	fi
done

echo 'Operator render checks passed'
