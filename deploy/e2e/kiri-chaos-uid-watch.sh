#!/bin/sh
set -eu

context=kiri
namespace=ternal-kiri-chaos-20261203
run_id=kiri-chaos-20261203
node_name=kiri
app_name=ternal-kiri-chaos-app-20261203
relay_name=ternal-kiri-chaos-relay-20261203
service_name=kiri-relay
controller_name='chaos-controller-manager'
daemon_name='chaos-daemon-l5225'

usage() {
    echo "usage: $0 check|watch|wait-injected|wait-recovered [seconds] [watch-ready-file]" >&2
    echo 'owner must enforce monotonic whole-run and per-phase timeouts externally' >&2
    exit 2
}

mode=${1-}
case $mode in check|watch|wait-injected|wait-recovered) ;; *) usage ;; esac
duration=${2-1}
case $duration in ''|*[!0-9]*) usage ;; esac
[ "$duration" -ge 1 ] && [ "$duration" -le 1200 ] || usage
ready_file=${3-}
[ "$#" -le 3 ] || usage
if [ -n "$ready_file" ]; then
    [ "$mode" = watch ] && [ ! -e "$ready_file" ] && [ ! -L "$ready_file" ] || usage
fi

: "${EXPECTED_NAMESPACE_UID:?pin the existing test namespace UID}"
: "${EXPECTED_NODE_UID:?pin the approved Kiri node UID}"
: "${EXPECTED_SERVICE_UID:?pin the owned relay Service UID}"
: "${EXPECTED_SERVICE_IP:?pin the verified relay Service ClusterIP}"
: "${EXPECTED_APP_NETPOL_UID:?pin the owned app NetworkPolicy UID}"
: "${EXPECTED_RELAY_NETPOL_UID:?pin the owned relay NetworkPolicy UID}"
: "${EXPECTED_APP_POD_UID:?pin the app Pod UID}"
: "${EXPECTED_APP_POD_IP:?pin the app Pod IPv4 address}"
: "${EXPECTED_RELAY_POD_UID:?pin the relay Pod UID}"
: "${EXPECTED_CONTROLLER_DEPLOYMENT_UID:?pin the controller Deployment UID}"
: "${EXPECTED_CONTROLLER_POD_UID:?pin the controller Pod UID}"
: "${EXPECTED_CONTROLLER_POD_NAME:?pin the controller Pod name}"
: "${EXPECTED_DAEMON_POD_UID:?pin the daemon Pod UID}"
: "${EXPECTED_IMAGE_REF:?require the immutable digest-qualified image reference}"
: "${EXPECTED_IMAGE_MANIFEST_SHA256:?pin the arm64 OCI manifest digest}"
: "${EXPECTED_IMAGE_CONFIG_SHA256:?pin the OCI config digest}"
: "${EXPECTED_APP_IMAGE_ID:?pin the observed app container imageID}"
: "${EXPECTED_RELAY_IMAGE_ID:?pin the observed relay container imageID}"
: "${EXPECTED_APP_SPEC_FILE:?pin server-dry-run app Pod JSON}"
: "${EXPECTED_RELAY_SPEC_FILE:?pin server-dry-run relay Pod JSON}"
: "${EXPECTED_APP_SPEC_SHA256:?pin reviewed app Pod JSON hash}"
: "${EXPECTED_RELAY_SPEC_SHA256:?pin reviewed relay Pod JSON hash}"
: "${EXPECTED_APP_CONTAINER_ID:?pin the actual app container ID}"
: "${EXPECTED_RELAY_CONTAINER_ID:?pin the actual relay container ID}"
for image_hash in "$EXPECTED_IMAGE_MANIFEST_SHA256" "$EXPECTED_IMAGE_CONFIG_SHA256"; do
    printf '%s\n' "$image_hash" | grep -Eq '^[0-9a-f]{64}$' || { echo 'identity-watch: invalid image digest' >&2; exit 1; }
done
for spec_file in "$EXPECTED_APP_SPEC_FILE" "$EXPECTED_RELAY_SPEC_FILE"; do
    [ -f "$spec_file" ] && [ ! -L "$spec_file" ] || { echo 'identity-watch: expected spec must be a regular file' >&2; exit 1; }
done
for spec_hash in "$EXPECTED_APP_SPEC_SHA256" "$EXPECTED_RELAY_SPEC_SHA256"; do
    printf '%s\n' "$spec_hash" | grep -Eq '^[0-9a-f]{64}$' || { echo 'identity-watch: invalid expected spec hash' >&2; exit 1; }
done
case "$EXPECTED_IMAGE_REF" in
    "ternal-kiri-payload@sha256:$EXPECTED_IMAGE_MANIFEST_SHA256"|"docker.io/library/ternal-kiri-payload@sha256:$EXPECTED_IMAGE_MANIFEST_SHA256") ;;
    *) echo 'identity-watch: unexpected image repository' >&2; exit 1 ;;
esac
for container_id in "$EXPECTED_APP_CONTAINER_ID" "$EXPECTED_RELAY_CONTAINER_ID"; do
    printf '%s\n' "$container_id" | grep -Eq '^containerd://[0-9a-f]{64}$' || { echo 'identity-watch: invalid container ID' >&2; exit 1; }
done
case "$EXPECTED_IMAGE_REF" in
    *@sha256:"$EXPECTED_IMAGE_MANIFEST_SHA256") ;;
    *) echo 'identity-watch: image reference is not pinned to the expected manifest' >&2; exit 1 ;;
esac

fail() { echo "identity-watch: $1" >&2; exit 1; }
get_json() { kubectl --context "$context" --request-timeout=5s "$@" -o json; }

check_service() {
    service=$(get_json -n "$namespace" get service "$service_name") || fail 'relay Service read failed'
    printf '%s\n' "$service" | jq -e \
        --arg uid "$EXPECTED_SERVICE_UID" --arg run "$run_id" --arg ip "$EXPECTED_SERVICE_IP" '
        .metadata.uid == $uid and
        .metadata.labels["ternal.dev/run-id"] == $run and
        .metadata.labels["ternal.dev/role"] == "relay" and
        .spec.type == "ClusterIP" and
        .spec.clusterIP == $ip and
        (.spec.clusterIP | test("^[0-9]+(\\.[0-9]+){3}$")) and
        .spec.selector == {"ternal.dev/run-id":$run,"ternal.dev/role":"relay"} and
        (.spec.ports | length) == 1 and
        .spec.ports[0].protocol == "TCP" and
        .spec.ports[0].port == 3340 and .spec.ports[0].targetPort == 3340
    ' >/dev/null || fail 'relay Service UID, selector, IP, or port drift'
}

check_network_policies() {
    app_policy=$(get_json -n "$namespace" get networkpolicy kiri-chaos-app-network-fence) || fail 'app NetworkPolicy read failed'
    printf '%s\n' "$app_policy" | jq -e --arg uid "$EXPECTED_APP_NETPOL_UID" --arg run "$run_id" '
        .metadata.uid == $uid and .metadata.labels["ternal.dev/run-id"] == $run and
        .spec.podSelector.matchLabels == {"ternal.dev/run-id":$run,"ternal.dev/role":"app"} and
        .spec.policyTypes == ["Ingress","Egress"] and
        .spec.ingress == [{"from":[{"podSelector":{"matchLabels":{"ternal.dev/run-id":$run,"ternal.dev/role":"relay"}}}],"ports":[{"protocol":"TCP","port":24382}]}] and
        .spec.egress == [{"to":[{"podSelector":{"matchLabels":{"ternal.dev/run-id":$run,"ternal.dev/role":"relay"}}}],"ports":[{"protocol":"TCP","port":3340}]}]
    ' >/dev/null || fail 'app NetworkPolicy UID/spec drift'

    relay_policy=$(get_json -n "$namespace" get networkpolicy kiri-chaos-relay-network-fence) || fail 'relay NetworkPolicy read failed'
    printf '%s\n' "$relay_policy" | jq -e --arg uid "$EXPECTED_RELAY_NETPOL_UID" --arg run "$run_id" '
        .metadata.uid == $uid and .metadata.labels["ternal.dev/run-id"] == $run and
        .spec.podSelector.matchLabels == {"ternal.dev/run-id":$run,"ternal.dev/role":"relay"} and
        .spec.policyTypes == ["Ingress","Egress"] and
        .spec.ingress == [{"from":[{"podSelector":{"matchLabels":{"ternal.dev/run-id":$run,"ternal.dev/role":"app"}}}],"ports":[{"protocol":"TCP","port":3340}]}] and
        .spec.egress == [{"to":[{"podSelector":{"matchLabels":{"ternal.dev/run-id":$run,"ternal.dev/role":"app"}}}],"ports":[{"protocol":"TCP","port":24382}]}]
    ' >/dev/null || fail 'relay NetworkPolicy UID/spec drift'
}

check_pod() {
    role=$1 name=$2 expected_uid=$3 expected_ip=$4
    if [ "$role" = app ]; then expected_spec=$EXPECTED_APP_SPEC_FILE; spec_hash=$EXPECTED_APP_SPEC_SHA256; container_id=$EXPECTED_APP_CONTAINER_ID; else expected_spec=$EXPECTED_RELAY_SPEC_FILE; spec_hash=$EXPECTED_RELAY_SPEC_SHA256; container_id=$EXPECTED_RELAY_CONTAINER_ID; fi
    [ -f "$expected_spec" ] && [ ! -L "$expected_spec" ] || fail "$role expected spec is not a regular file"
    if command -v sha256sum >/dev/null 2>&1; then actual_hash=$(sha256sum "$expected_spec") || fail "$role expected spec hash failed"; else actual_hash=$(shasum -a 256 "$expected_spec") || fail "$role expected spec hash failed"; fi
    [ "${actual_hash%% *}" = "$spec_hash" ] || fail "$role expected spec hash drift"
    pod=$(get_json -n "$namespace" get pod "$name") || fail "$role Pod read failed"
    printf '%s\n' "$pod" | jq -e \
        --slurpfile expected "$expected_spec" \
        --arg uid "$expected_uid" --arg run "$run_id" --arg role "$role" \
        --arg node "$node_name" --arg node_uid "$EXPECTED_NODE_UID" --arg ip "$expected_ip" \
        --arg relay_ip "$EXPECTED_SERVICE_IP" \
        --arg image "$EXPECTED_IMAGE_REF" \
        --arg manifest "$EXPECTED_IMAGE_MANIFEST_SHA256" \
        --arg config "$EXPECTED_IMAGE_CONFIG_SHA256" \
        --arg container_id "$container_id" \
        --arg image_id "$(if [ "$role" = app ]; then printf '%s' "$EXPECTED_APP_IMAGE_ID"; else printf '%s' "$EXPECTED_RELAY_IMAGE_ID"; fi)" '
        ($expected | length) == 1 and ($expected[0].spec | type) == "object" and
        .spec == $expected[0].spec and
        .metadata.uid == $uid and
        .metadata.labels["ternal.dev/run-id"] == $run and
        .metadata.labels["ternal.dev/role"] == $role and
        .metadata.annotations["ternal.dev/expected-node-uid"] == $node_uid and
        .metadata.annotations["ternal.dev/image-manifest-sha256"] == $manifest and
        .metadata.annotations["ternal.dev/image-config-sha256"] == $config and
        .spec.nodeName == $node and
        .spec.automountServiceAccountToken == false and
        (.spec.hostNetwork // false) == false and
        (.spec.hostPID // false) == false and (.spec.hostIPC // false) == false and
        ([.spec.volumes[]? | select(has("hostPath"))] | length) == 0 and
        all(.spec.volumes[]?; has("emptyDir") or has("downwardAPI") or has("configMap")) and
        .status.phase == "Running" and
        any(.status.conditions[]?; .type == "Ready" and .status == "True") and
        .status.podIP == $ip and
        (.spec.containers | length) == 1 and
        (.status.containerStatuses | length) == 1 and .status.containerStatuses[0].name == $role and
        .spec.containers[0].image == $image and
        .spec.containers[0].imagePullPolicy == "Never" and
        (if $role == "app" then
            any(.spec.containers[0].env[]?; .name == "RELAY_SERVICE_IPV4" and .value == $relay_ip)
         else true end) and
        .status.containerStatuses[0].imageID == $image_id and
        .status.containerStatuses[0].containerID == $container_id and
        (.status.containerStatuses[0].imageID == ("docker.io/library/ternal-kiri-payload@sha256:" + $manifest) or
         .status.containerStatuses[0].imageID == ("ternal-kiri-payload@sha256:" + $manifest) or
         .status.containerStatuses[0].imageID == ("sha256:" + $config)) and
        .spec.containers[0].securityContext.privileged == false and
        .spec.containers[0].securityContext.allowPrivilegeEscalation == false and
        (if $role == "app" then
            .spec.containers[0].securityContext.capabilities.add == ["NET_ADMIN"] and
            ((.spec.containers[0].securityContext.capabilities.drop // []) | index("ALL") == null)
         else
            ((.spec.containers[0].securityContext.capabilities.add // []) | length) == 0 and
            .spec.containers[0].securityContext.capabilities.drop == ["ALL"]
         end)
    ' >/dev/null || fail "$role Pod UID/spec/image/network-safety drift"
}

check_networkchaos() {
    expected_uid=${EXPECTED_NETWORKCHAOS_UID:?pin the exact NetworkChaos UID}
    chaos=$(get_json -n "$namespace" get networkchaos ternal-app-relay-partition-30s) || fail 'NetworkChaos read failed'
    printf '%s\n' "$chaos" | jq -e --arg uid "$expected_uid" --arg run "$run_id" --arg ns "$namespace" '
        .metadata.uid == $uid and .metadata.namespace == $ns and
        .metadata.labels["ternal.dev/run-id"] == $run and
        .spec.action == "partition" and .spec.mode == "all" and
        .spec.direction == "both" and .spec.duration == "30s" and
        .spec.selector.namespaces == [$ns] and
        .spec.selector.labelSelectors == {"ternal.dev/run-id":$run,"ternal.dev/role":"app"} and
        .spec.target.mode == "all" and
        .spec.target.selector.namespaces == [$ns] and
        .spec.target.selector.labelSelectors == {"ternal.dev/run-id":$run,"ternal.dev/role":"relay"}
    ' >/dev/null || fail 'NetworkChaos UID/spec drift'
    case "$mode" in
        wait-injected)
            printf '%s\n' "$chaos" | jq -e --arg ns "$namespace" --arg app "$app_name" --arg relay "$relay_name" '
                ([.status.experiment.containerRecords[]? | {id,selectorKey}] | sort_by(.selectorKey,.id)) ==
                  ([{id:($ns + "/" + $app),selectorKey:"."},{id:($ns + "/" + $relay),selectorKey:".Target"}] | sort_by(.selectorKey,.id)) and
                any(.status.conditions[]?; .type == "Selected" and .status == "True") and
                any(.status.conditions[]?; .type == "AllInjected" and .status == "True") and
                ((.status.experiment.containerRecords // []) | length) > 0 and
                all(.status.experiment.containerRecords[]; .phase == "Injected")
            ' >/dev/null || return 1 ;;
        wait-recovered)
            printf '%s\n' "$chaos" | jq -e --arg ns "$namespace" --arg app "$app_name" --arg relay "$relay_name" '
                ([.status.experiment.containerRecords[]? | {id,selectorKey}] | sort_by(.selectorKey,.id)) ==
                  ([{id:($ns + "/" + $app),selectorKey:"."},{id:($ns + "/" + $relay),selectorKey:".Target"}] | sort_by(.selectorKey,.id)) and
                .status.experiment.desiredPhase == "Stop" and
                any(.status.conditions[]?; .type == "AllRecovered" and .status == "True") and
                ((.status.experiment.containerRecords // []) | length) > 0 and
                all(.status.experiment.containerRecords[]; .phase == "Not Injected")
            ' >/dev/null || return 1 ;;
    esac
}

check_control_plane() {
    node=$(get_json get node "$node_name") || fail 'Kiri node read failed'
    printf '%s\n' "$node" | jq -e --arg uid "$EXPECTED_NODE_UID" '
        .metadata.uid == $uid and
        any(.status.conditions[]?; .type == "Ready" and .status == "True")
    ' >/dev/null || fail 'Kiri node UID/readiness drift'

    deployment=$(get_json -n ternal-chaos-system get deployment "$controller_name") || fail 'controller Deployment read failed'
    printf '%s\n' "$deployment" | jq -e --arg uid "$EXPECTED_CONTROLLER_DEPLOYMENT_UID" '
        .metadata.uid == $uid and .spec.replicas == 1 and
        .status.readyReplicas == 1 and .status.availableReplicas == 1 and
        .status.updatedReplicas == 1
    ' >/dev/null || fail 'controller Deployment identity/readiness drift'

    controller=$(get_json -n ternal-chaos-system get pod "$EXPECTED_CONTROLLER_POD_NAME") || fail 'controller Pod read failed'
    printf '%s\n' "$controller" | jq -e --arg uid "$EXPECTED_CONTROLLER_POD_UID" --arg node "$node_name" '
        .metadata.uid == $uid and .spec.nodeName == $node and
        .status.phase == "Running" and
        any(.status.conditions[]?; .type == "Ready" and .status == "True")
    ' >/dev/null || fail 'controller Pod UID/readiness drift'

    daemon=$(get_json -n ternal-chaos-system get pod "$daemon_name") || fail 'daemon Pod read failed'
    printf '%s\n' "$daemon" | jq -e --arg uid "$EXPECTED_DAEMON_POD_UID" --arg node "$node_name" '
        .metadata.uid == $uid and .spec.nodeName == $node and
        .status.phase == "Running" and
        any(.status.conditions[]?; .type == "Ready" and .status == "True")
    ' >/dev/null || fail 'daemon Pod UID/readiness drift'
}

check_once() {
    ns=$(get_json get namespace "$namespace") || fail 'test namespace read failed'
    printf '%s\n' "$ns" | jq -e --arg uid "$EXPECTED_NAMESPACE_UID" --arg run "$run_id" '
        .metadata.uid == $uid and
        .metadata.labels["ternal.dev/run-id"] == $run and
        .metadata.annotations["chaos-mesh.org/inject"] == "enabled"
    ' >/dev/null || fail 'test namespace UID/ownership drift'
    check_control_plane
    check_service
    check_network_policies
    check_pod app "$app_name" "$EXPECTED_APP_POD_UID" "$EXPECTED_APP_POD_IP"
    check_pod relay "$relay_name" "$EXPECTED_RELAY_POD_UID" "${EXPECTED_RELAY_POD_IP:?pin the relay Pod IPv4 address}"
    if [ -n "${EXPECTED_NETWORKCHAOS_UID-}" ]; then
        if ! check_networkchaos; then
            case "$mode" in wait-injected|wait-recovered) : ;; *) fail 'NetworkChaos status condition missing' ;; esac
        fi
    fi
    echo "identity-watch: stable namespace=$EXPECTED_NAMESPACE_UID service=$EXPECTED_SERVICE_UID app=$EXPECTED_APP_POD_UID relay=$EXPECTED_RELAY_POD_UID node=$EXPECTED_NODE_UID"
}

check_once
if [ "$mode" = watch ]; then
    if [ -n "$ready_file" ]; then
        umask 077
        (set -C; printf '%s\n' "${EXPECTED_NETWORKCHAOS_UID:-none}" >"$ready_file.tmp") || fail 'cannot write watcher readiness'
        mv "$ready_file.tmp" "$ready_file" || fail 'cannot publish watcher readiness'
    fi
    end=$(( $(date +%s) + duration ))
    while [ "$(date +%s)" -lt "$end" ]; do
        sleep 1
        check_once
    done
fi
if [ "$mode" = wait-injected ] || [ "$mode" = wait-recovered ]; then
    : "${EXPECTED_NETWORKCHAOS_UID:?pin the exact NetworkChaos UID}"
    end=$(( $(date +%s) + duration ))
    while [ "$(date +%s)" -lt "$end" ]; do
        check_once
        if check_networkchaos; then
            echo "identity-watch: ${mode#wait-} condition verified"
            exit 0
        fi
        sleep 1
    done
    fail "timed out waiting for ${mode#wait-} condition"
fi
