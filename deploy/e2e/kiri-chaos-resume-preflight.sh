#!/bin/sh
set -eu

context=kiri
namespace=ternal-kiri-chaos-20261203
release_namespace=ternal-chaos-system
release_name=ternal-chaos-kiri
run_id=kiri-chaos-20261203
script_dir=$(CDPATH='' cd "$(dirname "$0")" && pwd)
# shellcheck source=deploy/e2e/kiri-chaos-preflight-lib.sh
# shellcheck disable=SC1091
. "$script_dir/kiri-chaos-preflight-lib.sh"
: "${EXPECTED_NAMESPACE_UID:?set the recorded owned namespace UID}"
: "${EXPECTED_KUBE_SYSTEM_UID:?set the independently approved kube-system UID}"
: "${EXPECTED_KIRI_NODE_UID:?set the independently approved Kiri node UID}"
: "${EXPECTED_API_CERT_SHA256:?set the approved API certificate SHA-256 without colons}"

actual_system_uid=$(kubectl --context "$context" get namespace kube-system -o jsonpath='{.metadata.uid}')
[ "$actual_system_uid" = "$EXPECTED_KUBE_SYSTEM_UID" ] || { echo 'kube-system UID mismatch' >&2; exit 1; }

nodes_json=$(kubectl --context "$context" get nodes -o json) || { echo 'cannot verify node inventory' >&2; exit 1; }
printf '%s\n' "$nodes_json" | jq -e --arg uid "$EXPECTED_KIRI_NODE_UID" '
    (.items | length) == 1 and
    .items[0].metadata.name == "kiri" and
    .items[0].metadata.uid == $uid and
    .items[0].status.nodeInfo.architecture == "arm64" and
    .items[0].status.nodeInfo.containerRuntimeVersion == "containerd://2.3.4-k3s1" and
    any(.items[0].status.conditions[]; .type == "Ready" and .status == "True")
' >/dev/null || { echo 'Kiri node identity/runtime/readiness mismatch' >&2; exit 1; }

server=$(kubectl --context "$context" config view --raw --minify -o jsonpath='{.clusters[0].cluster.server}')
hostport=${server#https://}
hostname=${hostport%%:*}
cert_sha=$(printf '' | openssl s_client -connect "$hostport" -servername "$hostname" -showcerts 2>/dev/null |
    openssl x509 -noout -fingerprint -sha256 2>/dev/null | sed 's/.*=//;s/://g' | tr '[:upper:]' '[:lower:]')
[ "$cert_sha" = "$(printf '%s' "$EXPECTED_API_CERT_SHA256" | tr '[:upper:]' '[:lower:]')" ] || {
    echo 'API server certificate fingerprint mismatch or unavailable' >&2
    exit 1
}

namespace_json=$(kubectl --context "$context" get namespace "$namespace" -o json) || {
    echo 'owned test namespace unavailable' >&2; exit 1;
}
printf '%s\n' "$namespace_json" | jq -e \
    --arg uid "$EXPECTED_NAMESPACE_UID" --arg run "$run_id" '
    .metadata.uid == $uid and
    .metadata.labels["ternal.dev/run-id"] == $run and
    .metadata.annotations["chaos-mesh.org/inject"] == "enabled"
' >/dev/null || { echo 'test namespace ownership identity mismatch' >&2; exit 1; }

namespace_must_be_absent "$context" "$release_namespace" || {
    echo "release namespace exists or absence could not be proven: $release_namespace" >&2; exit 1;
}

for name in awschaos azurechaos blockchaos dnschaos gcpchaos httpchaos iochaos jvmchaos kernelchaos networkchaos physicalmachinechaos physicalmachines podchaos podhttpchaos podiochaos podnetworkchaos remoteclusters schedules statuschecks stresschaos timechaos workflownodes workflows; do
    ensure_absent "$context" crd "$name.chaos-mesh.org" || exit 1
done
ensure_no_rbac_prefix "$context" "$release_name" || exit 1
ensure_no_rbac_prefix "$context" chaos-mesh || exit 1
for suffix in chaos-dashboard-cluster-level chaos-dashboard-target-namespace chaos-controller-manager-target-namespace chaos-controller-manager-cluster-level; do
    ensure_absent "$context" clusterrole "${release_name}-${suffix}" || exit 1
done
for suffix in chaos-dashboard-cluster-level chaos-controller-manager-cluster-level; do
    ensure_absent "$context" clusterrolebinding "${release_name}-${suffix}" || exit 1
done
ensure_absent "$context" mutatingwebhookconfiguration chaos-mesh-mutation || exit 1
for name in chaos-mesh-validation chaos-mesh-validation-auth; do
    ensure_absent "$context" validatingwebhookconfiguration "$name" || exit 1
done

helm_json=$(helm --kube-context "$context" list --all-namespaces --output json) || {
    echo 'cannot verify Helm release ownership' >&2; exit 1;
}
helm_releases=$(printf '%s\n' "$helm_json" | jq -r \
    --arg release "$release_name" --arg ns "$release_namespace" \
    '.[] | select(.name == $release or .namespace == $ns) | [.name, .namespace] | @tsv')
[ -z "$helm_releases" ] || { echo 'Helm release name/namespace collision' >&2; exit 1; }

ensure_absent_in_namespace "$context" "$namespace" pod kiri-containerd-socket-stat-20261203 || {
    echo 'socket probe name already exists or absence could not be proven' >&2; exit 1;
}
echo 'owned namespace resume identity and global install-collision checks passed; no cluster objects were changed'
