#!/bin/sh
# Operator and recovery-anchor render checks for the Ternal chart.
set -eu

need() {
	command -v "$1" >/dev/null 2>&1 || { echo "missing required command: $1" >&2; exit 127; }
}

need helm
need yq
need jq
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
# Leave the default budget to Rhiza. Only explicit false needs the new field.
managed_default() {
	yq -o=json '.' "$1" | jq -se '
	  ([.[]|select(.kind=="PodDisruptionBudget")]|length==0) and
	  ([.[]|select(.kind=="RhizaCluster")|.spec|has("podDisruptionBudget")] == [false])' >/dev/null
}
managed_default "$tmp/operator.yaml"
managed --set operator.podDisruptionBudget.enabled=true >"$tmp/explicit-on.yaml"
managed_default "$tmp/explicit-on.yaml"
for guard in true false; do
	managed --set operator.guardOnly="$guard",operator.podDisruptionBudget.enabled=false >"$tmp/opt-out.yaml"
	yq -o=json '.' "$tmp/opt-out.yaml" | jq -se '
	  ([.[]|select(.kind=="RhizaCluster")|.spec.podDisruptionBudget] == [{"enabled":false}]) and
	  ([.[]|select(.kind=="PodDisruptionBudget")]|length==0)' >/dev/null
done
for invalid in 'null' 'false' '{}' '{"enabled":"false"}' '{"enabled":0}' '{"enabled":null}' '{"enabled":true,"other":false}'; do
	if managed --set-json "operator.podDisruptionBudget=$invalid" >"$tmp/bad-budget.log" 2>&1; then
		echo "accepted invalid managed PDB: $invalid" >&2
		exit 1
	fi
	grep -F 'operator.podDisruptionBudget requires' "$tmp/bad-budget.log" >/dev/null
done
if ha --set operator.podDisruptionBudget.enabled=false >"$tmp/bad-budget.log" 2>&1; then
	echo 'accepted managed budget override in direct HA' >&2
	exit 1
fi
grep -F 'operator.podDisruptionBudget requires' "$tmp/bad-budget.log" >/dev/null
managed --set transport.managedRelay.enabled=true,transport.managedRelay.access.enabled=true,transport.managedRelay.pdb.enabled=true >"$tmp/relay.yaml"
yq -o=json '.' "$tmp/relay.yaml" | jq -se '
  [.[]|select(.kind=="PodDisruptionBudget")|.spec.selector] ==
  [{"matchLabels":{"app.kubernetes.io/name":"ternal-relay","app.kubernetes.io/instance":"ternal"}}]' >/dev/null
cr='select(.kind=="RhizaCluster")'
yq "$cr" "$tmp/operator.yaml" >"$tmp/cr.yaml"
test "$(yq '.apiVersion' "$tmp/cr.yaml")" = rhiza.mrchypark.dev/v1alpha2
test "$(yq '.spec.runtimeProfileRef.name' "$tmp/cr.yaml")" = ternal-profile
test "$(yq '.spec.applicationProtocol' "$tmp/cr.yaml")" = rhiza-managed-request-append-only/v1
test "$(yq '.spec.replicas' "$tmp/cr.yaml")" = 3
affinity='.spec.workload.podTemplate.spec.affinity'
test "$(yq "$affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution[0].topologyKey" "$tmp/cr.yaml")" = kubernetes.io/hostname
custom='{"podAntiAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[{"topologyKey":"topology.kubernetes.io/zone","labelSelector":{"matchLabels":{"app.kubernetes.io/instance":"ternal"}}}]}}'
managed --set-json "affinity=$custom" >"$tmp/custom.yaml"
test "$(yq -o=json -I=0 "$cr | $affinity | sort_keys(..)" "$tmp/custom.yaml")" = "$(printf '%s' "$custom" | yq -p=json -o=json -I=0 'sort_keys(..)' -)"
managed --set-json 'affinity={}' >"$tmp/empty.yaml"
test "$(yq "$cr | .spec.workload.podTemplate.spec | has(\"affinity\")" "$tmp/empty.yaml")" = false
test "$(yq '.spec.automaticRecovery' "$tmp/cr.yaml")" = OFF
test "$(yq '[.spec.workload.podTemplate.spec.containers[0].env[] | select(.name=="TERNAL_GUARD_SERVICE")] | length' "$tmp/cr.yaml")" = 0
for recovery in A B OFF; do
	managed --set operator.guardOnly=true --set-string operator.automaticRecovery="$recovery" >"$tmp/guard.yaml"
	managed_default "$tmp/guard.yaml"
	test "$(yq "$cr | .spec.automaticRecovery" "$tmp/guard.yaml")" = "$recovery"
	test "$(yq "$cr | .spec.workload.podTemplate.spec.containers[0].env[] | select(.name==\"TERNAL_GUARD_SERVICE\") | .value" "$tmp/guard.yaml")" = ternal
	test "$(yq 'select(.kind=="NetworkPolicy") | .spec.ingress[0].from[0].podSelector.matchLabels."app.kubernetes.io/name"' "$tmp/guard.yaml")" = rhiza-operator
	test "$(yq 'select(.kind=="NetworkPolicy") | .spec.ingress[0].from | length' "$tmp/guard.yaml")" = 1
	if grep -Eq '^kind: (Service|HTTPRoute)$' "$tmp/guard.yaml"; then
		echo 'guarded release must not own a public route or generation Service' >&2
		exit 1
	fi
done
managed --set operator.guardOnly=true,operator.trustedGuardProxy=true >"$tmp/with-proxy.yaml"
if managed --set operator.guardOnly=true --api-versions rhiza.mrchypark.dev/v1alpha2/RhizaCluster >"$tmp/missing-secret.yaml" 2>&1; then
	echo 'guarded API discovery accepted a missing profile Secret' >&2
	exit 1
fi
grep -F 'existing immutable profile Secret' "$tmp/missing-secret.yaml" >/dev/null
service_renderer=$(dirname "$0")/render-guard-service.sh
uid=482e38e6-48a4-4892-a79f-e30f1886101e
yq -o=json "$cr" "$tmp/with-proxy.yaml" | jq --arg uid "$uid" '.metadata.uid=$uid' >"$tmp/source.json"
sh "$service_renderer" default ternal <"$tmp/source.json" >"$tmp/service.json"
jq -e --arg uid "$uid" '.spec.selector == {"rhiza.mrchypark.dev/cluster-uid":$uid,"rhiza.mrchypark.dev/generation":"0"}
  and .spec.ports == [{"name":"http","protocol":"TCP","port":3000,"targetPort":"http"}]' "$tmp/service.json" >/dev/null
if sh "$service_renderer" wrong-namespace ternal <"$tmp/source.json" >"$tmp/invalid-service.json"; then
	echo 'accepted a source from a different namespace' >&2
	exit 1
fi
test "$(yq 'select(.kind=="NetworkPolicy") | .spec.ingress[0].from[1].podSelector.matchLabels."ternal.dev/guard-proxy"' "$tmp/with-proxy.yaml")" = ternal
for bad in 'operator.trustedGuardProxy=true' 'operator.automaticRecovery=A' 'operator.guardOnly=true,gateway.enabled=true,gateway.host=example.invalid,gateway.parentRef.name=app' 'operator.guardOnly=true,transport.managedRelay.enabled=true' 'operator.guardOnly=true,operator.automaticRecovery=unknown'; do
	if managed --set "$bad" >"$tmp/invalid.yaml" 2>&1; then
		echo "guarded HA accepted $bad" >&2
		exit 1
	fi
done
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
yq -o=json '.' "$tmp/ha.yaml" | jq -se '
  [.[]|select(.kind=="PodDisruptionBudget")|.spec] ==
  [{"minAvailable":2,"selector":{"matchLabels":{"app.kubernetes.io/name":"ternal","app.kubernetes.io/instance":"ternal"}}}]' >/dev/null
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
yq -o=json '.' "$tmp/standalone.yaml" | jq -se '[.[]|select(.kind=="PodDisruptionBudget")]|length==0' >/dev/null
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
