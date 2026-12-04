#!/bin/sh
# Isolated run only: all object creation and deletion is UID guarded.
set -eu
cd "$(dirname "$0")/../.."

if [ "${1-}" != --bounded ]; then
    exec gtimeout --kill-after=180s 900s /bin/sh "$0" --bounded
fi

: "${EXPECTED_SOURCE_COMMIT:?pin the source commit}"
: "${EXPECTED_SOURCE_TREE:?pin the source tree}"
: "${EXPECTED_IMAGE_MANIFEST_SHA256:?pin the fixture image manifest}"
: "${EXPECTED_IMAGE_CONFIG_SHA256:?pin the fixture image configuration}"
: "${EXPECTED_API_SHA256:?pin the API binary}"
: "${EXPECTED_AGENT_SHA256:?pin the agent binary}"
: "${EXPECTED_CLI_SHA256:?pin the CLI binary}"
: "${EXPECTED_OBSERVER_SHA256:?pin the observer binary}"
: "${EXPECTED_BRIDGE_SHA256:?pin the bridge binary}"
: "${EXPECTED_RELAY_SHA256:?pin the relay binary}"
: "${EXPECTED_APP_TEMPLATE_SHA256:?pin the app manifest template}"
: "${EXPECTED_RELAY_TEMPLATE_SHA256:?pin the relay manifest template}"
: "${EXPECTED_NETWORK_SHA256:?pin the network manifest}"
: "${EXPECTED_PARTITION_SHA256:?pin the partition manifest}"
: "${EXPECTED_RELAY_CONFIG_TEMPLATE_SHA256:?pin the relay config template}"
: "${EXPECTED_PROBE_SHA256:?pin the SSH probe}"
: "${EXPECTED_COMMON_SHA256:?pin the common fixture}"
: "${EXPECTED_APP_NETPOL_UID:?pin the existing app NetworkPolicy}"
: "${EXPECTED_RELAY_NETPOL_UID:?pin the existing relay NetworkPolicy}"
: "${EXPECTED_CONTROLLER_DEPLOYMENT_UID:?pin the controller Deployment}"
: "${EXPECTED_CONTROLLER_POD_UID:?pin the controller Pod}"
: "${EXPECTED_CONTROLLER_POD_NAME:?pin the controller Pod name}"
: "${EXPECTED_DAEMON_POD_UID:?pin the daemon Pod}"
: "${EXPECTED_DAEMONSET_UID:?pin the daemon DaemonSet}"
: "${EXPECTED_DAEMON_CONTRACT_SHA256:?pin the daemon contract}"
: "${EXPECTED_APP_IMAGE_ID:?pin the app image ID}"
: "${EXPECTED_RELAY_IMAGE_ID:?pin the relay image ID}"
for object_id in "$EXPECTED_SOURCE_COMMIT" "$EXPECTED_SOURCE_TREE"; do
    printf '%s\n' "$object_id" | grep -Eq '^[0-9a-f]{40}$' || { echo 'invalid source object ID' >&2; exit 1; }
done
for digest in "$EXPECTED_IMAGE_MANIFEST_SHA256" "$EXPECTED_IMAGE_CONFIG_SHA256" \
    "$EXPECTED_API_SHA256" "$EXPECTED_AGENT_SHA256" "$EXPECTED_CLI_SHA256" \
    "$EXPECTED_OBSERVER_SHA256" "$EXPECTED_BRIDGE_SHA256" "$EXPECTED_RELAY_SHA256" \
    "$EXPECTED_APP_TEMPLATE_SHA256" "$EXPECTED_RELAY_TEMPLATE_SHA256" "$EXPECTED_NETWORK_SHA256" \
    "$EXPECTED_PARTITION_SHA256" "$EXPECTED_RELAY_CONFIG_TEMPLATE_SHA256" "$EXPECTED_PROBE_SHA256" "$EXPECTED_DAEMON_CONTRACT_SHA256" "$EXPECTED_COMMON_SHA256"; do
    printf '%s\n' "$digest" | grep -Eq '^[0-9a-f]{64}$' || { echo 'invalid input digest' >&2; exit 1; }
done
[ "$(git rev-parse HEAD)" = "$EXPECTED_SOURCE_COMMIT" ] || { echo 'source commit mismatch' >&2; exit 1; }
[ "$(git rev-parse 'HEAD^{tree}')" = "$EXPECTED_SOURCE_TREE" ] || { echo 'source tree mismatch' >&2; exit 1; }

check_hash() {
    actual=$(shasum -a 256 "$2" | awk '{print $1}')
    [ "$actual" = "$1" ] || { echo "hash mismatch: $2" >&2; exit 1; }
}
check_hash "$EXPECTED_APP_TEMPLATE_SHA256" deploy/e2e/kiri-chaos-app-pod.yaml.tmpl
check_hash "$EXPECTED_RELAY_TEMPLATE_SHA256" deploy/e2e/kiri-chaos-relay-pod.yaml.tmpl
check_hash "$EXPECTED_NETWORK_SHA256" deploy/e2e/kiri-chaos-relay-network.yaml
check_hash "$EXPECTED_PARTITION_SHA256" deploy/e2e/kiri-chaos-partition.yaml
check_hash "$EXPECTED_PROBE_SHA256" deploy/e2e/kiri-chaos-ssh-probe.sh
check_hash "$EXPECTED_COMMON_SHA256" deploy/e2e/unified-relay-common.sh
check_hash "$EXPECTED_DAEMON_CONTRACT_SHA256" deploy/e2e/kiri-chaos-daemon-contract.jq
check_hash "$EXPECTED_RELAY_CONFIG_TEMPLATE_SHA256" deploy/e2e/unified-relay.toml
sh -n deploy/e2e/kiri-chaos-uid-watch.sh

get() { kubectl --context kiri --request-timeout=5s "$@" -o json; }
server=$(kubectl --context kiri --request-timeout=5s config view --raw --minify -o jsonpath='{.clusters[0].cluster.server}')
case "$server" in https://*) ;; *) echo 'unexpected API server URL' >&2; exit 1 ;; esac
hostport=${server#https://}
hostname=${hostport%%:*}
cert_sha=$(printf '' | gtimeout 5s openssl s_client -connect "$hostport" -servername "$hostname" -showcerts 2>/dev/null |
    openssl x509 -noout -fingerprint -sha256 2>/dev/null | sed 's/.*=//;s/://g' | tr '[:upper:]' '[:lower:]')
[ "$cert_sha" = 3a0a81903205a010a6d162df3ea08d752702b859283be01c28d2635a0d49c8c1 ] || {
    echo 'API server fingerprint mismatch or unavailable' >&2; exit 1;
}
get get node kiri | jq -e '
    .metadata.uid == "2386b3db-47b8-4161-a402-853a0fba6fe7" and
    any(.status.conditions[]?; .type == "Ready" and .status == "True")
' >/dev/null
get get namespace kube-system | jq -e '.metadata.uid == "52c82b67-35b0-4909-a7b7-1ad49fbf02df"' >/dev/null
get get namespace ternal-kiri-chaos-20261203 | jq -e '
    .metadata.uid == "3da80a3e-f06d-40fb-a34c-a3bfa098a320" and
    .metadata.labels["ternal.dev/run-id"] == "kiri-chaos-20261203" and
    .metadata.annotations["chaos-mesh.org/inject"] == "enabled"
' >/dev/null
get -n ternal-chaos-system get deployment chaos-controller-manager | jq -e --arg uid "$EXPECTED_CONTROLLER_DEPLOYMENT_UID" '.metadata.uid == $uid and .spec.replicas == 1 and .status.readyReplicas == 1 and .status.availableReplicas == 1 and .status.updatedReplicas == 1' >/dev/null
get -n ternal-chaos-system get pod "$EXPECTED_CONTROLLER_POD_NAME" | jq -e --arg uid "$EXPECTED_CONTROLLER_POD_UID" '.metadata.uid == $uid and .spec.nodeName == "kiri" and .status.phase == "Running" and any(.status.conditions[]?; .type == "Ready" and .status == "True")' >/dev/null
get -n ternal-chaos-system get pod chaos-daemon-l5225 | jq -e --arg uid "$EXPECTED_DAEMON_POD_UID" '.metadata.uid == $uid and .spec.nodeName == "kiri" and .status.phase == "Running" and any(.status.conditions[]?; .type == "Ready" and .status == "True")' >/dev/null
get -n ternal-chaos-system get daemonset chaos-daemon | jq -e --arg uid "$EXPECTED_DAEMONSET_UID" '.metadata.uid == $uid and .status.desiredNumberScheduled == 1 and .status.currentNumberScheduled == 1 and .status.numberReady == 1' >/dev/null
get -n ternal-chaos-system get daemonset chaos-daemon | jq -e --arg daemon_image 'cr.chaos-mesh.dev/chaos-mesh/chaos-daemon:v2.8.9@sha256:b6b487b0cc77866c20c39c33f9bff5be305f394fa73b4a59130f1e5b2bd5c46f' -f deploy/e2e/kiri-chaos-daemon-contract.jq >/dev/null
get -n ternal-chaos-system get pod chaos-daemon-l5225 | jq -e --arg uid "$EXPECTED_DAEMONSET_UID" 'any(.metadata.ownerReferences[]?; .kind == "DaemonSet" and .name == "chaos-daemon" and .uid == $uid and .controller == true)' >/dev/null
get -n ternal-kiri-chaos-20261203 get networkpolicies | jq -e --arg app "$EXPECTED_APP_NETPOL_UID" --arg relay "$EXPECTED_RELAY_NETPOL_UID" '
  (.items | length) == 2 and
  any(.items[]; .metadata.name == "kiri-chaos-app-network-fence" and .metadata.uid == $app and .metadata.labels["ternal.dev/run-id"] == "kiri-chaos-20261203" and
    .spec.podSelector.matchLabels == {"ternal.dev/run-id":"kiri-chaos-20261203","ternal.dev/role":"app"} and .spec.policyTypes == ["Ingress","Egress"] and
    .spec.ingress == [{"from":[{"podSelector":{"matchLabels":{"ternal.dev/run-id":"kiri-chaos-20261203","ternal.dev/role":"relay"}}}],"ports":[{"protocol":"TCP","port":24382}]}] and
    .spec.egress == [{"to":[{"podSelector":{"matchLabels":{"ternal.dev/run-id":"kiri-chaos-20261203","ternal.dev/role":"relay"}}}],"ports":[{"protocol":"TCP","port":3340}]}]) and
  any(.items[]; .metadata.name == "kiri-chaos-relay-network-fence" and .metadata.uid == $relay and .metadata.labels["ternal.dev/run-id"] == "kiri-chaos-20261203" and
    .spec.podSelector.matchLabels == {"ternal.dev/run-id":"kiri-chaos-20261203","ternal.dev/role":"relay"} and .spec.policyTypes == ["Ingress","Egress"] and
    .spec.ingress == [{"from":[{"podSelector":{"matchLabels":{"ternal.dev/run-id":"kiri-chaos-20261203","ternal.dev/role":"app"}}}],"ports":[{"protocol":"TCP","port":3340}]}] and
    .spec.egress == [{"to":[{"podSelector":{"matchLabels":{"ternal.dev/run-id":"kiri-chaos-20261203","ternal.dev/role":"app"}}}],"ports":[{"protocol":"TCP","port":24382}]}])' >/dev/null

EXPECTED_NAMESPACE_UID=3da80a3e-f06d-40fb-a34c-a3bfa098a320
EXPECTED_NODE_UID=2386b3db-47b8-4161-a402-853a0fba6fe7
EXPECTED_IMAGE_REF="ternal-kiri-payload@sha256:$EXPECTED_IMAGE_MANIFEST_SHA256"
export EXPECTED_NAMESPACE_UID EXPECTED_NODE_UID EXPECTED_IMAGE_REF
export EXPECTED_IMAGE_MANIFEST_SHA256 EXPECTED_IMAGE_CONFIG_SHA256
export EXPECTED_APP_NETPOL_UID EXPECTED_RELAY_NETPOL_UID
export EXPECTED_CONTROLLER_DEPLOYMENT_UID EXPECTED_CONTROLLER_POD_UID EXPECTED_CONTROLLER_POD_NAME EXPECTED_DAEMON_POD_UID
export EXPECTED_APP_IMAGE_ID EXPECTED_RELAY_IMAGE_ID
ns=ternal-kiri-chaos-20261203
run=kiri-chaos-20261203
app=ternal-kiri-chaos-app-20261203
relay=ternal-kiri-chaos-relay-20261203
chaos=ternal-app-relay-partition-30s
dir=$(mktemp -d "${TMPDIR:-/tmp}/ternal-chaos-run.XXXXXX")
chmod 700 "$dir"
echo "evidence=$dir"
# shellcheck disable=SC1091
. deploy/e2e/kiri-chaos-install-guards.sh
service_uid='' app_uid='' relay_uid='' chaos_uid='' unknown=0
watch_pid='' next_watch_pid='' app_pid='' fault_pid=''
absent() {
    result=$(kubectl --context kiri --request-timeout=5s -n "$ns" get "$1" "$2" --ignore-not-found -o name) || return 1
    [ -z "$result" ]
}
remove_owned() {
    resource=$1 name=$2 uid=$3 path=$4
    [ -n "$uid" ] || return 0
    (delete_owned_object_uid kiri "$resource" "$name" "$uid" "$path" "$run" "$ns") || return 1
    i=0
    while ! absent "$resource" "$name"; do
        i=$((i + 1)); [ "$i" -lt 30 ] || return 1
        sleep 1
    done
}
cleanup() {
    status=$?
    trap - EXIT HUP INT TERM
    for pid in $watch_pid $next_watch_pid $fault_pid $app_pid; do kill "$pid" 2>/dev/null || :; done
    for pid in $watch_pid $next_watch_pid $fault_pid $app_pid; do wait "$pid" 2>/dev/null || :; done
    if [ "$unknown" -ne 0 ]; then
        echo 'create result unknown; preserving all resources for inspection' >&2
        exit 1
    fi
    if ! remove_owned networkchaos "$chaos" "$chaos_uid" "/apis/chaos-mesh.org/v1alpha1/namespaces/$ns/networkchaos/$chaos" || ! absent networkchaos "$chaos"; then
        echo 'experiment absence not established; preserving fixture resources' >&2
        exit 1
    fi
    for item in "pod:$app:$app_uid" "pod:$relay:$relay_uid" "service:kiri-relay:$service_uid"; do
        old_ifs=$IFS; IFS=:
        # shellcheck disable=SC2086
        set -- $item
        IFS=$old_ifs
        [ "$#" -eq 3 ] || continue
        case $1 in pod) plural=pods ;; service) plural=services ;; esac
        if ! remove_owned "$1" "$2" "$3" "/api/v1/namespaces/$ns/$plural/$2"; then
            echo "cleanup failed: $1/$2; remaining resources preserved" >&2
            exit 1
        fi
    done
    exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
for item in 'service kiri-relay' "pod $app" "pod $relay" "networkchaos $chaos"; do
    # Names in this fixed list contain no whitespace.
    # shellcheck disable=SC2086
    set -- $item
    absent "$1" "$2" || { echo "resource exists or cannot be read: $item" >&2; exit 1; }
done
create() {
    unknown=1
    kubectl --context kiri --request-timeout=10s -n "$ns" create -f "$1" -o json >"$2" || return 1
    uid=$(jq -er --arg run "$run" 'select(.metadata.labels["ternal.dev/run-id"] == $run) | .metadata.uid | select(type == "string" and length > 0)' "$2") || return 1
    unknown=0
}
wait_pod_ready() {
    pod_name=$1 pod_uid=$2 container_name=$3
    if kubectl --context kiri --request-timeout=90s -n "$ns" wait --for=condition=Ready "pod/$pod_name" --timeout=80s >/dev/null; then
        return 0
    else
        wait_status=$?
    fi
    current_uid=$(kubectl --context kiri --request-timeout=5s -n "$ns" get pod "$pod_name" -o jsonpath='{.metadata.uid}') || current_uid=''
    if [ "$current_uid" = "$pod_uid" ] && [ -n "$pod_uid" ]; then
        # The logs API cannot make the read atomic with these UID checks.
        if captured=$(kubectl --context kiri --request-timeout=5s -n "$ns" logs "$pod_name" -c "$container_name" --tail=80); then
            current_uid=$(kubectl --context kiri --request-timeout=5s -n "$ns" get pod "$pod_name" -o jsonpath='{.metadata.uid}') || current_uid=''
            if [ "$current_uid" = "$pod_uid" ]; then
                printf '%s\n' "$captured" >"$dir/$pod_name-$container_name.log"
            else
                echo "log discarded: Pod UID unavailable or changed for $pod_name" >&2
            fi
        else
            echo "log unavailable for $pod_name/$container_name" >&2
        fi
    else
        echo "log not collected: Pod UID unavailable or changed for $pod_name" >&2
    fi
    return "$wait_status"
}
jq -n --arg ns "$ns" --arg run "$run" '{apiVersion:"v1",kind:"Service",metadata:{name:"kiri-relay",namespace:$ns,labels:{"ternal.dev/run-id":$run,"ternal.dev/role":"relay"}},spec:{type:"ClusterIP",selector:{"ternal.dev/run-id":$run,"ternal.dev/role":"relay"},ports:[{name:"relay-http",protocol:"TCP",port:3340,targetPort:3340}]}}' >"$dir/service.json"
create "$dir/service.json" "$dir/service-created.json"
service_uid=$uid
EXPECTED_SERVICE_UID=$uid
EXPECTED_SERVICE_IP=$(jq -er '.spec.clusterIP | select(test("^([0-9]{1,3}\\.){3}[0-9]{1,3}$"))' "$dir/service-created.json")
export EXPECTED_SERVICE_UID EXPECTED_SERVICE_IP
sed -e "s/__RELAY_SERVICE_IPV4__/$EXPECTED_SERVICE_IP/g" -e "s/d8ce1e53485d12c62015ba5914f0d7f6d47eaee1876420c12c05fbaed618a0af/$EXPECTED_IMAGE_MANIFEST_SHA256/g" -e "s/6e9acdce6d377e6bc96088395b08d923d689750db0e395258324365ad62a1aa3/$EXPECTED_IMAGE_CONFIG_SHA256/g" deploy/e2e/kiri-chaos-app-pod.yaml.tmpl >"$dir/app.yaml"
kubectl --context kiri --request-timeout=10s -n "$ns" create --dry-run=server -f "$dir/app.yaml" -o json >"$dir/app-spec.json"
create "$dir/app.yaml" "$dir/app-created.json"
app_uid=$uid
EXPECTED_APP_POD_UID=$uid
wait_pod_ready "$app" "$app_uid" stage-fixture
app_json=$(get -n "$ns" get pod "$app")
EXPECTED_APP_POD_IP=$(printf '%s\n' "$app_json" | jq -er --arg uid "$app_uid" 'select(.metadata.uid == $uid) | .status.podIP')
EXPECTED_APP_CONTAINER_ID=$(printf '%s\n' "$app_json" | jq -er '.status.containerStatuses[0].containerID')
export EXPECTED_APP_POD_UID EXPECTED_APP_POD_IP EXPECTED_APP_CONTAINER_ID
printf '%s\n' "$EXPECTED_APP_POD_IP" | grep -Eq '^([0-9]{1,3}\.){3}[0-9]{1,3}$' || exit 1
sed "s|127.0.0.1:24382|$EXPECTED_APP_POD_IP:24382|" deploy/e2e/unified-relay.toml >"$dir/relay.toml"
EXPECTED_RELAY_CONFIG_SHA256=$(shasum -a 256 "$dir/relay.toml" | awk '{print $1}')
export EXPECTED_RELAY_CONFIG_SHA256
printf 'relay_config_sha256=%s\n' "$EXPECTED_RELAY_CONFIG_SHA256" >"$dir/resolved-config.txt"
sed -e "s/__APP_POD_IPV4__/$EXPECTED_APP_POD_IP/g" -e "s/d8ce1e53485d12c62015ba5914f0d7f6d47eaee1876420c12c05fbaed618a0af/$EXPECTED_IMAGE_MANIFEST_SHA256/g" -e "s/6e9acdce6d377e6bc96088395b08d923d689750db0e395258324365ad62a1aa3/$EXPECTED_IMAGE_CONFIG_SHA256/g" deploy/e2e/kiri-chaos-relay-pod.yaml.tmpl >"$dir/relay.yaml"
kubectl --context kiri --request-timeout=10s -n "$ns" create --dry-run=server -f "$dir/relay.yaml" -o json >"$dir/relay-spec.json"
create "$dir/relay.yaml" "$dir/relay-created.json"
relay_uid=$uid
EXPECTED_RELAY_POD_UID=$uid
wait_pod_ready "$relay" "$relay_uid" relay
relay_json=$(get -n "$ns" get pod "$relay")
EXPECTED_RELAY_POD_IP=$(printf '%s\n' "$relay_json" | jq -er --arg uid "$relay_uid" 'select(.metadata.uid == $uid) | .status.podIP')
EXPECTED_RELAY_CONTAINER_ID=$(printf '%s\n' "$relay_json" | jq -er '.status.containerStatuses[0].containerID')
EXPECTED_APP_SPEC_FILE=$dir/app-spec.json EXPECTED_RELAY_SPEC_FILE=$dir/relay-spec.json
EXPECTED_APP_SPEC_SHA256=$(shasum -a 256 "$EXPECTED_APP_SPEC_FILE" | awk '{print $1}')
EXPECTED_RELAY_SPEC_SHA256=$(shasum -a 256 "$EXPECTED_RELAY_SPEC_FILE" | awk '{print $1}')
export EXPECTED_RELAY_POD_UID EXPECTED_RELAY_POD_IP EXPECTED_RELAY_CONTAINER_ID
export EXPECTED_APP_SPEC_FILE EXPECTED_RELAY_SPEC_FILE EXPECTED_APP_SPEC_SHA256 EXPECTED_RELAY_SPEC_SHA256
watch() { sh deploy/e2e/kiri-chaos-uid-watch.sh "$@"; }
watch check
exec_app() { gtimeout --kill-after=5s 120s kubectl --context kiri --request-timeout=0 -n "$ns" exec "$app" -- "$@"; }
check_relay_files() {
    hashes=$(gtimeout --kill-after=5s 30s kubectl --context kiri --request-timeout=0 -n "$ns" exec "$relay" -- sha256sum /config/relay.toml /payload/fixture/iroh-relay) || return 1
    printf '%s\n' "$hashes" | grep -Fx "$EXPECTED_RELAY_CONFIG_SHA256  /config/relay.toml" >/dev/null &&
        printf '%s\n' "$hashes" | grep -Fx "$EXPECTED_RELAY_SHA256  /payload/fixture/iroh-relay" >/dev/null
}
check_relay_files
for pair in "$EXPECTED_API_SHA256:/work/ternal-api" "$EXPECTED_AGENT_SHA256:/work/ternal-agent" "$EXPECTED_CLI_SHA256:/work/ternalctl" "$EXPECTED_OBSERVER_SHA256:/work/observer" "$EXPECTED_BRIDGE_SHA256:/fixture/bridge" "$EXPECTED_RELAY_SHA256:/fixture/iroh-relay" "$EXPECTED_PROBE_SHA256:/fixture/kiri-chaos-ssh-probe.sh" "$EXPECTED_COMMON_SHA256:/work/unified-relay-common.sh"; do
    expected=${pair%%:*}; file=${pair#*:}
    actual=$(exec_app sha256sum "$file")
    [ "${actual%% *}" = "$expected" ] || { echo "fixture hash mismatch: $file" >&2; exit 1; }
done
exec_app grep -Fx "source_head=$EXPECTED_SOURCE_COMMIT" /work/source-provenance.txt >/dev/null
exec_app grep -Fx "source_tree=$EXPECTED_SOURCE_TREE" /work/source-provenance.txt >/dev/null
kubectl --context kiri --request-timeout=0 -n "$ns" exec "$app" -- /bin/sh /work/run.sh "$EXPECTED_SERVICE_IP" 600 >"$dir/app.log" 2>&1 & app_pid=$!
owner=$$
unset EXPECTED_NETWORKCHAOS_UID
monitor_watch() {
    sh deploy/e2e/kiri-chaos-uid-watch.sh watch 1200 "$2" >"$1" 2>&1 & child=$!
    trap 'kill "$child" 2>/dev/null || :; wait "$child" 2>/dev/null || :; exit 0' TERM HUP INT
    wait "$child" || :
    echo 'watcher exited unexpectedly' >&2
    kill -TERM "$owner" 2>/dev/null || :
}
wait_watch_ready() {
    ready_pid=$1 ready_path=$2 ready_uid=$3
    i=0
    until [ -f "$ready_path" ] && [ ! -L "$ready_path" ]; do
        kill -0 "$ready_pid" 2>/dev/null || return 1
        i=$((i + 1)); [ "$i" -lt 30 ] || return 1
        sleep 1
    done
    [ "$(cat "$ready_path")" = "$ready_uid" ] && kill -0 "$ready_pid" 2>/dev/null
}
monitor_watch "$dir/watch.log" "$dir/watch.ready" & watch_pid=$!
wait_watch_ready "$watch_pid" "$dir/watch.ready" none
i=0
until exec_app test -f /work/ready-for-chaos; do
    kill -0 "$app_pid" 2>/dev/null || exit 1
    i=$((i + 1)); [ "$i" -lt 300 ] || exit 1
    sleep 1
done
watch check
exec_app cat /work/result.log >"$dir/baseline-result.log"
if [ "$(grep -c '^wrong_ssh_status=' "$dir/baseline-result.log")" -ne 1 ] ||
    ! grep -Fx 'wrong_ssh_status=255' "$dir/baseline-result.log" >/dev/null ||
    ! grep -Fx 'wrong-ssh-key-denied-pass' "$dir/baseline-result.log" >/dev/null; then
    echo 'baseline wrong SSH key evidence missing or invalid' >&2; exit 1
fi
exec_app /bin/sh /fixture/kiri-chaos-ssh-probe.sh prepare "$EXPECTED_SERVICE_IP" >"$dir/prepare.log"
exec_app cat /work/chaos-probe/prepared.json >"$dir/prepared.json"
kubectl --context kiri --request-timeout=0 -n "$ns" exec "$app" -- /bin/sh /fixture/kiri-chaos-ssh-probe.sh fault-session "$EXPECTED_SERVICE_IP" >"$dir/fault.log" 2>&1 & fault_pid=$!
i=0
until exec_app test -f /work/chaos-probe/ssh-started.json; do
    if ! kill -0 "$fault_pid" 2>/dev/null; then
        if wait "$fault_pid"; then fault_exec_status=0; else fault_exec_status=$?; fi
        fault_pid=''
        current_uid=$(kubectl --context kiri --request-timeout=5s -n "$ns" get pod "$app" -o jsonpath='{.metadata.uid}') || current_uid=''
        if [ "$current_uid" = "$app_uid" ]; then
            out_tmp=$(mktemp "$dir/.fault-out.XXXXXX")
            err_tmp=$(mktemp "$dir/.fault-err.XXXXXX")
            result_tmp=$(mktemp "$dir/.fault-result.XXXXXX")
            out_ok=1 err_ok=1 result_ok=1
            exec_app cat /work/chaos-fault.out >"$out_tmp" || out_ok=0
            exec_app cat /work/chaos-fault.err >"$err_tmp" || err_ok=0
            exec_app cat /work/chaos-probe/fault-result.json >"$result_tmp" || result_ok=0
            current_uid=$(kubectl --context kiri --request-timeout=5s -n "$ns" get pod "$app" -o jsonpath='{.metadata.uid}') || current_uid=''
            if [ "$current_uid" = "$app_uid" ]; then
                if [ "$out_ok" -eq 1 ]; then mv "$out_tmp" "$dir/chaos-fault.out"; else rm "$out_tmp"; echo 'fault stdout unavailable' >&2; fi
                if [ "$err_ok" -eq 1 ]; then mv "$err_tmp" "$dir/chaos-fault.err"; else rm "$err_tmp"; echo 'fault stderr unavailable' >&2; fi
                if [ "$result_ok" -eq 1 ]; then mv "$result_tmp" "$dir/fault-result.json"; else rm "$result_tmp"; echo 'fault result unavailable; actual SSH exit unknown' >&2; fi
                printf '%s\n' "$fault_exec_status" >"$dir/fault-exec-status.txt"
            else
                rm "$out_tmp" "$err_tmp" "$result_tmp"
                echo 'fault diagnostics discarded: Pod UID changed or unreadable' >&2
            fi
        else
            echo 'fault diagnostics unavailable: Pod UID changed or unreadable' >&2
        fi
        echo 'fault SSH ended before its ready marker' >&2
        exit 1
    fi
    i=$((i + 1)); [ "$i" -lt 60 ] || exit 1
    sleep 1
done
watch check
create deploy/e2e/kiri-chaos-partition.yaml "$dir/chaos-created.json"
chaos_uid=$uid
EXPECTED_NETWORKCHAOS_UID=$uid
export EXPECTED_NETWORKCHAOS_UID
monitor_watch "$dir/chaos-watch.log" "$dir/chaos-watch.ready" & next_watch_pid=$!
wait_watch_ready "$next_watch_pid" "$dir/chaos-watch.ready" "$EXPECTED_NETWORKCHAOS_UID"
kill "$watch_pid" 2>/dev/null || :
wait "$watch_pid" || :
watch_pid=$next_watch_pid
next_watch_pid=''
watch wait-injected 20
# shellcheck disable=SC2016
injected_at=$(exec_app awk -F. 'NR == 1 {print $1; exit}' /proc/uptime)
case $injected_at in ''|*[!0-9]*) exit 1 ;; esac
i=0
until exec_app test -f /work/chaos-probe/fault-result.json; do
    kill -0 "$fault_pid" 2>/dev/null || exit 1
    i=$((i + 1)); [ "$i" -lt 25 ] || exit 1
    sleep 1
done
wait "$fault_pid" || fault_status=$?
fault_pid=
[ "${fault_status:-0}" -eq 255 ] || { echo 'SSH did not report its own transport failure' >&2; exit 1; }
exec_app cat /work/chaos-probe/fault-result.json >"$dir/fault-result.json"
jq -e --argjson injected "$injected_at" '.marker_received == true and .actual_ssh_exit == 255 and .ended_monotonic > $injected' "$dir/fault-result.json" >/dev/null
watch wait-recovered 90
check_relay_files
exec_app /bin/sh /fixture/kiri-chaos-ssh-probe.sh recover "$EXPECTED_SERVICE_IP" >"$dir/recover.log"
exec_app cat /work/chaos-probe/recovery-result.json >"$dir/recovery-result.json"
jq -e '.actual_ssh_exit == 0 and .client_callback and .server_callback and .client_audit and .server_audit and .key_installed and .relay_socket_observed and .udp_after > .udp_before' "$dir/recovery-result.json" >/dev/null
watch check
# shellcheck disable=SC2016
exec_app /bin/sh -ec 'umask 077; printf "run_id=%s\npod_uid=%s\n" "$1" "$2" > /work/owner-finish.tmp; mv /work/owner-finish.tmp /work/owner-finish' sh "$run" "$app_uid"
wait "$app_pid"; app_pid=
echo 'IPv6 UDP packet traffic was not established; IPv6 coverage is unverified.'
echo 'baseline, injected SSH failure, and fresh-grant recovery passed'
