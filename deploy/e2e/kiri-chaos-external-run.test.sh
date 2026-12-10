#!/bin/sh
# shellcheck disable=SC2034,SC1091
set -eu
root=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT HUP INT TERM
mkdir "$work/bin"
check_pod_lifetimes() {
    [ "$(grep -Fxc '  activeDeadlineSeconds: 1800' "$1" || :)" = 1 ] || return 1
    [ "$(grep -Fxc '      command: ["/bin/sh", "-c", "exec sleep 1500"]' "$1" || :)" = 1 ] || return 1
    [ "$(grep -Fxc '  activeDeadlineSeconds: 1800' "$2" || :)" = 1 ] || return 1
    [ "$(grep -Fxc '          exec /payload/fixture/iroh-relay --config-path /config/relay.toml' "$2" || :)" = 1 ] || return 1
}
check_pod_lifetimes "$root/kiri-chaos-app-pod.yaml.tmpl" "$root/kiri-chaos-relay-pod.yaml.tmpl"
sed 's/exec sleep 1500/exec sleep 1100/' "$root/kiri-chaos-app-pod.yaml.tmpl" >"$work/short-app.yaml"
if check_pod_lifetimes "$work/short-app.yaml" "$root/kiri-chaos-relay-pod.yaml.tmpl"; then echo 'short app lifetime accepted' >&2; exit 1; fi
sed 's/activeDeadlineSeconds: 1800/activeDeadlineSeconds: 1200/' "$root/kiri-chaos-relay-pod.yaml.tmpl" >"$work/short-relay.yaml"
if check_pod_lifetimes "$root/kiri-chaos-app-pod.yaml.tmpl" "$work/short-relay.yaml"; then echo 'short relay lifetime accepted' >&2; exit 1; fi
echo 'Pod lifetime positive and negative controls passed'
cat >"$work/bin/kubectl" <<'EOF'
#!/bin/sh
set -eu
[ "${MOCK_FAIL:-}" != api ] || exit 1
action=''
for arg do
    case "$arg" in get|delete) action=$arg; break ;; esac
    shift
done
shift
case "$action" in
    get)
        resource=$1 name=$2
        [ -f "$MOCK_DIR/$name" ] || exit 0
        case "$*" in
            *'-o name'*) printf '%s/%s\n' "$resource" "$name" ;;
            *) uid=$(cat "$MOCK_DIR/$name"); jq -n --arg uid "$uid" '{metadata:{uid:$uid,labels:{"ternal.dev/run-id":"kiri-chaos-20261203"}}}' ;;
        esac ;;
    delete)
        case "$1" in --raw=*) name=${1##*/} ;; *) exit 1 ;; esac
        [ "$2" = -f ]
        actual=$(cat "$MOCK_DIR/$name")
        jq -e --arg uid "$actual" '.preconditions.uid == $uid' "$3" >/dev/null
        printf '%s\n' "$name" >>"$MOCK_DIR/deleted"
        rm "$MOCK_DIR/$name" ;;
    *) exit 1 ;;
esac
EOF
chmod 755 "$work/bin/kubectl"
sed -n '/^absent() {/,/^trap cleanup EXIT/{ /^trap cleanup EXIT/d; p; }' "$root/kiri-chaos-external-run.sh" >"$work/functions"
export PATH="$work/bin:$PATH" MOCK_DIR="$work"
run_cleanup() (
    ns=ternal-kiri-chaos-20261203 run=kiri-chaos-20261203
    app=app relay=relay chaos=chaos
    service_uid=service-uid app_uid=app-uid relay_uid=relay-uid chaos_uid=chaos-uid unknown=0
    watch_pid='' next_watch_pid='' app_pid='' fault_pid=''
    . "$root/kiri-chaos-install-guards.sh"
    . "$work/functions"
    cleanup
)
reset_fixture() {
    printf '%s\n' chaos-uid >"$work/chaos"
    printf '%s\n' app-uid >"$work/app"
    printf '%s\n' relay-uid >"$work/relay"
    printf '%s\n' service-uid >"$work/kiri-relay"
    rm -f "$work/deleted"
}
cleanup_resources_preserved() {
    [ ! -e "$1/deleted" ] || return 1
    [ -f "$1/chaos" ] || return 1
    [ -f "$1/app" ] || return 1
}
live_resources_preserved() {
    [ -e "$1/chaos.live" ] || return 1
    [ -e "$1/app.live" ] || return 1
}
fault_artifacts_absent() {
    [ ! -e "$1/chaos-fault.out" ] || return 1
    [ ! -e "$1/chaos-fault.err" ] || return 1
    [ ! -e "$1/fault-result.json" ] || return 1
    [ ! -e "$1/fault-exec-status.txt" ] || return 1
}
mkdir "$work/assertion-fixture"
assertion_fixture=$work/assertion-fixture
fault_artifacts_absent "$assertion_fixture"
touch "$assertion_fixture/chaos-fault.out"
if fault_artifacts_absent "$assertion_fixture"; then echo 'fault absence assertion missed leftover' >&2; exit 1; fi
rm "$assertion_fixture/chaos-fault.out"
touch "$assertion_fixture/chaos" "$assertion_fixture/app" "$assertion_fixture/chaos.live" "$assertion_fixture/app.live"
cleanup_resources_preserved "$assertion_fixture"
live_resources_preserved "$assertion_fixture"
touch "$assertion_fixture/deleted"
if cleanup_resources_preserved "$assertion_fixture"; then echo 'cleanup assertion missed unexpected delete' >&2; exit 1; fi
rm "$assertion_fixture/deleted" "$assertion_fixture/chaos"
if cleanup_resources_preserved "$assertion_fixture"; then echo 'cleanup assertion missed missing chaos' >&2; exit 1; fi
touch "$assertion_fixture/chaos"
rm "$assertion_fixture/app"
if cleanup_resources_preserved "$assertion_fixture"; then echo 'cleanup assertion missed missing app' >&2; exit 1; fi
rm "$assertion_fixture/chaos.live"
if live_resources_preserved "$assertion_fixture"; then echo 'live assertion missed missing chaos' >&2; exit 1; fi
touch "$assertion_fixture/chaos.live"
rm "$assertion_fixture/app.live"
if live_resources_preserved "$assertion_fixture"; then echo 'live assertion missed missing app' >&2; exit 1; fi
echo 'cleanup assertion controls rejected each missing or replaced condition'
reset_fixture
run_cleanup
[ "$(cat "$work/deleted")" = "$(printf 'chaos\napp\nrelay\nkiri-relay')" ]
reset_fixture
if MOCK_FAIL=api run_cleanup; then echo 'API error accepted' >&2; exit 1; fi
cleanup_resources_preserved "$work" || { echo 'API error did not preserve resources' >&2; exit 1; }
unset MOCK_FAIL
reset_fixture
printf '%s\n' replacement >"$work/chaos"
if run_cleanup; then echo 'replacement UID accepted' >&2; exit 1; fi
cleanup_resources_preserved "$work" || { echo 'UID replacement did not preserve resources' >&2; exit 1; }
echo 'orchestrator cleanup: normal, API error, and UID replacement passed'

sed -n '/^require_fresh_callbacks() {/,/^}/p' "$root/kiri-chaos-ssh-probe.sh" >"$work/callback-function"
. "$work/callback-function"
printf 'endpoint=server forwarded_status=200\n' >"$work/callback"
offset=$(($(wc -c <"$work/callback") + 1))
printf 'endpoint=client forwarded_status=200\n' >>"$work/callback"
if require_fresh_callbacks "$work/callback" "$offset" "$work/fresh" client server; then
    echo 'old server callback accepted as fresh' >&2; exit 1
fi
printf 'endpoint=server upstream_status=200\nendpoint=server forwarded_status=403\n' >>"$work/callback"
if require_fresh_callbacks "$work/callback" "$offset" "$work/fresh" client server; then
    echo 'failed server callback accepted' >&2; exit 1
fi
printf 'endpoint=server forwarded_status=200\n' >>"$work/callback"
require_fresh_callbacks "$work/callback" "$offset" "$work/fresh" client server
echo 'fresh client and server callbacks required'
sed -n '/^check_probe_identity() {/,/^run_id=/p' "$root/kiri-chaos-ssh-probe.sh" | sed '$d' >"$work/probe-guards"
. "$work/probe-guards"
valid_uid=01234567-89ab-cdef-0123-456789abcdef
check_probe_identity kiri-chaos-20261203 "$valid_uid"
if check_probe_identity wrong-run "$valid_uid"; then echo 'wrong run accepted' >&2; exit 1; fi
if check_probe_identity kiri-chaos-20261203 invalid; then echo 'invalid Pod UID accepted' >&2; exit 1; fi
require_unused "$work/unused-first" "$work/unused-second"
touch "$work/unused-first"
if require_unused "$work/unused-first" "$work/unused-second"; then echo 'existing first file accepted' >&2; exit 1; fi
rm "$work/unused-first"
touch "$work/unused-second"
if require_unused "$work/unused-first" "$work/unused-second"; then echo 'existing second file accepted' >&2; exit 1; fi
echo 'probe identity and both no-overwrite guards passed'

# The same runner and watcher execute against an in-memory fake Kubernetes API.
mkdir "$work/full-bin"
cat >"$work/full-bin/openssl" <<'EOF'
#!/bin/sh
case $1 in
  s_client) exit 0 ;;
  x509) printf 'sha256 Fingerprint=3A:0A:81:90:32:05:A0:10:A6:D1:62:DF:3E:A0:8D:75:27:02:B8:59:28:3B:E0:1C:28:D2:63:5A:0D:49:C8:C1\n' ;;
  *) exit 1 ;;
esac
EOF
cat >"$work/full-bin/date" <<'EOF'
#!/bin/sh
if [ "${FAKE_CASE:-}" = exit0 ] && [ "${1:-}" = +%s ]; then
    if [ -e "$FAKE_STATE/date-called" ]; then printf '1400\n'; else touch "$FAKE_STATE/date-called"; printf '100\n'; fi
else exec /bin/date "$@"; fi
EOF
cat >"$work/full-bin/kubectl" <<'EOF'
#!/bin/sh
set -eu
while [ "$#" -gt 0 ]; do
  case $1 in --context|-n) shift 2 ;; --request-timeout=*) shift ;; *) break ;; esac
done
cmd=$1; shift
case $cmd in
  config) printf 'https://example.test:443' ;;
  get)
    resource=$1; shift
    case $resource in
      node) file=node ;;
      namespace) case $1 in kube-system) file=kube-system ;; *) file=namespace ;; esac ;;
      deployment) file=deployment ;;
      daemonset) file=daemonset ;;
      networkpolicies) file=policies ;;
      networkpolicy) case $1 in *app*) file=app-policy ;; *) file=relay-policy ;; esac ;;
      service) file=service ;;
      pod) case $1 in *app-20261203) file=app ;; *relay-20261203) file=relay ;; controller-test) file=controller ;; chaos-daemon-l5225) file=daemon ;; *) exit 1 ;; esac ;;
      networkchaos) file=chaos ;;
      *) exit 1 ;;
    esac
    if [ "$FAKE_CASE" = startup ] && [ "$file" = namespace ] && [ -e "$FAKE_STATE/ready" ]; then exit 1; fi
    case $file in service|app|relay|chaos)
      [ -e "$FAKE_STATE/$file.live" ] || exit 0
      if [ "$file" = chaos ] && [ "$FAKE_CASE" = handover ]; then jq '.metadata.uid="replacement"' "$FAKE_STATE/chaos.json"; exit; fi
      if [ "$file" = chaos ] && [ -e "$FAKE_STATE/recovery-done" ]; then
        [ "$FAKE_CASE" != api ] || exit 1
        if [ "$FAKE_CASE" = replacement ]; then jq '.metadata.uid="replacement"' "$FAKE_STATE/chaos.json"; exit; fi
      fi ;;
    esac
    case "$*" in *'-o name'*) printf '%s/%s\n' "$resource" "$1"; exit 0 ;; *'-o jsonpath={.metadata.uid}'*) if [ -e "$FAKE_STATE/fault-captured" ] && [ "$FAKE_CASE" = fault-early-uid ]; then echo replacement; exit 0; fi; if [ -e "$FAKE_STATE/log-read" ]; then case $FAKE_CASE in log-replacement) echo replacement; exit 0 ;; log-read-error) exit 1 ;; esac; fi; jq -r .metadata.uid "$FAKE_STATE/$file.json"; exit 0 ;; esac
    if [ "$file" = chaos ] && [ -e "$FAKE_STATE/fault-done" ]; then
      printf 'all-recovered\n' >>"$FAKE_STATE/events"
      jq '.status.conditions=[{type:"AllRecovered",status:"True"}] | .status.experiment.desiredPhase="Stop" | .status.experiment.containerRecords |= map(.phase="Not Injected")' "$FAKE_STATE/chaos.json"
    else cat "$FAKE_STATE/$file.json"; fi ;;
  create)
    dry=0 file=''
    while [ "$#" -gt 0 ]; do
      case $1 in --dry-run=server) dry=1 ;; -f) shift; file=$1 ;; esac
      shift
    done
    case $file in */service.json) object=service ;; */app.yaml) object=app ;; */relay.yaml) object=relay ;; *kiri-chaos-partition.yaml) object=chaos ;; *) exit 1 ;; esac
    if [ "$dry" -eq 0 ]; then
      touch "$FAKE_STATE/$object.live"
      printf 'create-%s\n' "$object" >>"$FAKE_STATE/events"
    fi
    cat "$FAKE_STATE/$object.json" ;;
  wait) case "$FAKE_CASE:$*" in init-failure:*|log-replacement:*|log-read-error:*|relay-failure:*relay-20261203*) exit 1 ;; *) exit 0 ;; esac ;;
  logs) printf '%s\n' "$*" >>"$FAKE_STATE/log-requests"; touch "$FAKE_STATE/log-read"; printf 'fixture failure evidence\n' ;;
  delete)
    case $1 in --raw=*) name=${1##*/} ;; *) exit 1 ;; esac
    case $name in ternal-app-relay-partition-30s) file=chaos ;; ternal-kiri-chaos-app-20261203) file=app ;; ternal-kiri-chaos-relay-20261203) file=relay ;; kiri-relay) file=service ;; *) exit 1 ;; esac
    [ "$2" = -f ]
    jq -e --arg uid "$(jq -r .metadata.uid "$FAKE_STATE/$file.json")" '.preconditions.uid == $uid' "$3" >/dev/null
    printf 'delete-%s\n' "$file" >>"$FAKE_STATE/events"
    rm "$FAKE_STATE/$file.live" ;;
  exec)
    pod=$1; shift
    [ "$1" = -- ]; shift
    case "$*" in
      'sha256sum /config/relay.toml /payload/fixture/iroh-relay') printf '%s  /config/relay.toml\n%s  /payload/fixture/iroh-relay\n' "$FAKE_CONFIG_SHA" "$EXPECTED_RELAY_SHA256" ;;
      sha256sum*)
        case $2 in */ternal-api) h=$EXPECTED_API_SHA256 ;; */ternal-agent) h=$EXPECTED_AGENT_SHA256 ;; */ternalctl) h=$EXPECTED_CLI_SHA256 ;; */observer) h=$EXPECTED_OBSERVER_SHA256 ;; */bridge) h=$EXPECTED_BRIDGE_SHA256 ;; */iroh-relay) h=$EXPECTED_RELAY_SHA256 ;; */kiri-chaos-ssh-probe.sh) h=$EXPECTED_PROBE_SHA256 ;; */unified-relay-common.sh) h=$EXPECTED_COMMON_SHA256 ;; *) exit 1 ;; esac
        printf '%s  %s\n' "$h" "$2" ;;
      grep*) exit 0 ;;
      '/bin/sh /work/run.sh '*)
        printf 'baseline\n' >>"$FAKE_STATE/events"; touch "$FAKE_STATE/ready"
        while [ ! -e "$FAKE_STATE/finish" ]; do /bin/sleep 0.1; done ;;
      'test -f /work/ready-for-chaos') test -e "$FAKE_STATE/ready" ;;
      'cat /work/result.log')
        case $FAKE_CASE in missing-marker) printf 'wrong_ssh_status=255\n' ;; wrong-status) printf 'wrong_ssh_status=1\nwrong-ssh-key-denied-pass\n' ;; *) printf 'wrong_ssh_status=255\nwrong-ssh-key-denied-pass\n' ;; esac ;;
      '/bin/sh /fixture/kiri-chaos-ssh-probe.sh prepare '*) printf 'prepare\n' >>"$FAKE_STATE/events" ;;
      'cat /work/chaos-probe/prepared.json') printf '{"server_grant":"old"}\n' ;;
      '/bin/sh /fixture/kiri-chaos-ssh-probe.sh fault-session '*)
        case $FAKE_CASE in fault-early|fault-early-uid|fault-early-no-result|fault-early-no-out|fault-early-no-err) exit 255 ;; esac
        printf 'ssh-start\n' >>"$FAKE_STATE/events"; touch "$FAKE_STATE/ssh-started"
        while [ ! -e "$FAKE_STATE/injected-observed" ]; do /bin/sleep 0.1; done
        touch "$FAKE_STATE/fault-done"; printf 'ssh-failure\n' >>"$FAKE_STATE/events"; exit 255 ;;
      'test -f /work/chaos-probe/ssh-started.json') test -e "$FAKE_STATE/ssh-started" ;;
      'cat /work/chaos-fault.out') [ "$FAKE_CASE" != fault-early-no-out ] || exit 1; printf 'not-ready\n' ;;
      'cat /work/chaos-fault.err') touch "$FAKE_STATE/fault-captured"; [ "$FAKE_CASE" != fault-early-no-err ] || exit 1; printf 'fixture SSH failed\n' ;;
      awk*) printf 'injected-observed\n' >>"$FAKE_STATE/events"; touch "$FAKE_STATE/injected-observed"; printf '10\n' ;;
      'test -f /work/chaos-probe/fault-result.json') test -e "$FAKE_STATE/fault-done" ;;
      'cat /work/chaos-probe/fault-result.json') [ "$FAKE_CASE" != fault-early-no-result ] || exit 1; printf '{"marker_received":true,"actual_ssh_exit":255,"ended_monotonic":20}\n' ;;
      '/bin/sh /fixture/kiri-chaos-ssh-probe.sh recover '*) printf 'fresh-grants-and-recovery\n' >>"$FAKE_STATE/events"; touch "$FAKE_STATE/recovery-done" ;;
      'cat /work/chaos-probe/recovery-result.json') printf '{"actual_ssh_exit":0,"client_callback":true,"server_callback":true,"client_audit":true,"server_audit":true,"key_installed":true,"relay_socket_observed":true,"udp_before":1,"udp_after":2}\n' ;;
      '/bin/sh -ec '*owner-finish*) printf 'atomic-finish\n' >>"$FAKE_STATE/events"; touch "$FAKE_STATE/finish" ;;
      *) echo "unexpected fake exec: $pod $*" >&2; exit 1 ;;
    esac ;;
  *) echo "unexpected fake kubectl: $cmd $*" >&2; exit 1 ;;
esac
EOF
chmod 755 "$work/full-bin/openssl" "$work/full-bin/date" "$work/full-bin/kubectl"

# shellcheck disable=SC2016
sed -n '/^run=kiri-chaos-20261203$/,/^sh "\$root\/kiri-chaos-uid-watch.sh" check/{ /^sh "\$root\/kiri-chaos-uid-watch.sh" check/d; p; }' "$root/kiri-chaos-uid-watch.test.sh" >"$work/fixture-setup"
test_root=$work
export EXPECTED_SOURCE_COMMIT EXPECTED_SOURCE_TREE
EXPECTED_SOURCE_COMMIT=$(git -C "$root/../.." rev-parse HEAD)
EXPECTED_SOURCE_TREE=$(git -C "$root/../.." rev-parse 'HEAD^{tree}')
EXPECTED_IMAGE_MANIFEST_SHA256=$(printf '%064d' 1)
EXPECTED_IMAGE_CONFIG_SHA256=$(printf '%064d' 2)
EXPECTED_IMAGE_REF="ternal-kiri-payload@sha256:$EXPECTED_IMAGE_MANIFEST_SHA256"
EXPECTED_APP_IMAGE_ID=$EXPECTED_IMAGE_REF EXPECTED_RELAY_IMAGE_ID=$EXPECTED_IMAGE_REF
EXPECTED_APP_CONTAINER_ID="containerd://$(printf '%064d' 1)"
EXPECTED_RELAY_CONTAINER_ID="containerd://$(printf '%064d' 2)"
EXPECTED_API_SHA256=$(printf '%064d' 3)
EXPECTED_AGENT_SHA256=$EXPECTED_API_SHA256 EXPECTED_CLI_SHA256=$EXPECTED_API_SHA256
EXPECTED_OBSERVER_SHA256=$EXPECTED_API_SHA256 EXPECTED_BRIDGE_SHA256=$EXPECTED_API_SHA256 EXPECTED_RELAY_SHA256=$EXPECTED_API_SHA256
EXPECTED_CONTROLLER_DEPLOYMENT_UID=deployment EXPECTED_CONTROLLER_POD_UID=controller EXPECTED_CONTROLLER_POD_NAME=controller-test
EXPECTED_DAEMON_POD_UID=daemon EXPECTED_DAEMONSET_UID=daemonset
EXPECTED_APP_NETPOL_UID=app-policy EXPECTED_RELAY_NETPOL_UID=relay-policy
EXPECTED_APP_TEMPLATE_SHA256=$(shasum -a 256 "$root/kiri-chaos-app-pod.yaml.tmpl" | awk '{print $1}')
EXPECTED_RELAY_TEMPLATE_SHA256=$(shasum -a 256 "$root/kiri-chaos-relay-pod.yaml.tmpl" | awk '{print $1}')
EXPECTED_NETWORK_SHA256=$(shasum -a 256 "$root/kiri-chaos-relay-network.yaml" | awk '{print $1}')
EXPECTED_PARTITION_SHA256=$(shasum -a 256 "$root/kiri-chaos-partition.yaml" | awk '{print $1}')
EXPECTED_PROBE_SHA256=$(shasum -a 256 "$root/kiri-chaos-ssh-probe.sh" | awk '{print $1}')
EXPECTED_COMMON_SHA256=$(shasum -a 256 "$root/unified-relay-common.sh" | awk '{print $1}')
EXPECTED_DAEMON_CONTRACT_SHA256=$(shasum -a 256 "$root/kiri-chaos-daemon-contract.jq" | awk '{print $1}')
EXPECTED_RELAY_CONFIG_TEMPLATE_SHA256=$(shasum -a 256 "$root/unified-relay.toml" | awk '{print $1}')
FAKE_CONFIG_SHA=$(sed 's|127.0.0.1:24382|10.0.0.2:24382|' "$root/unified-relay.toml" | shasum -a 256 | awk '{print $1}')
export EXPECTED_IMAGE_MANIFEST_SHA256 EXPECTED_IMAGE_CONFIG_SHA256 EXPECTED_IMAGE_REF EXPECTED_APP_IMAGE_ID EXPECTED_RELAY_IMAGE_ID
export EXPECTED_APP_CONTAINER_ID EXPECTED_RELAY_CONTAINER_ID EXPECTED_API_SHA256 EXPECTED_AGENT_SHA256 EXPECTED_CLI_SHA256
export EXPECTED_OBSERVER_SHA256 EXPECTED_BRIDGE_SHA256 EXPECTED_RELAY_SHA256 EXPECTED_CONTROLLER_DEPLOYMENT_UID EXPECTED_CONTROLLER_POD_UID EXPECTED_CONTROLLER_POD_NAME
export EXPECTED_DAEMON_POD_UID EXPECTED_DAEMONSET_UID EXPECTED_APP_NETPOL_UID EXPECTED_RELAY_NETPOL_UID
export EXPECTED_APP_TEMPLATE_SHA256 EXPECTED_RELAY_TEMPLATE_SHA256 EXPECTED_NETWORK_SHA256 EXPECTED_PARTITION_SHA256 EXPECTED_PROBE_SHA256
export EXPECTED_DAEMON_CONTRACT_SHA256 EXPECTED_RELAY_CONFIG_TEMPLATE_SHA256 EXPECTED_COMMON_SHA256 FAKE_CONFIG_SHA

prepare_full_fixture() (
  work=$1
  mkdir "$work"
  EXPECTED_APP_SPEC_FILE="$work/app-expected.json" EXPECTED_RELAY_SPEC_FILE="$work/relay-expected.json"
  . "$test_root/fixture-setup"
  node=2386b3db-47b8-4161-a402-853a0fba6fe7
  jq --arg uid "$node" '.metadata.uid=$uid' "$work/node.json" >"$work/new"; mv "$work/new" "$work/node.json"
  jq '.metadata.uid="3da80a3e-f06d-40fb-a34c-a3bfa098a320"' "$work/namespace.json" >"$work/new"; mv "$work/new" "$work/namespace.json"
  printf '%s\n' '{"metadata":{"uid":"52c82b67-35b0-4909-a7b7-1ad49fbf02df"}}' >"$work/kube-system.json"
  jq '.metadata.ownerReferences=[{kind:"DaemonSet",name:"chaos-daemon",uid:"daemonset",controller:true}]' "$work/daemon.json" >"$work/new"; mv "$work/new" "$work/daemon.json"
  for role in app relay; do
    jq --arg node "$node" '.metadata.annotations["ternal.dev/expected-node-uid"]=$node' "$work/$role.json" >"$work/new"; mv "$work/new" "$work/$role.json"
    jq --arg name "kiri-chaos-$role-network-fence" '.metadata.name=$name' "$work/$role-policy.json" >"$work/new"; mv "$work/new" "$work/$role-policy.json"
  done
  jq -s '{items:.}' "$work/app-policy.json" "$work/relay-policy.json" >"$work/policies.json"
  jq -n '{metadata:{uid:"daemonset"},status:{desiredNumberScheduled:1,currentNumberScheduled:1,numberReady:1},spec:{template:{spec:{hostPID:true,hostNetwork:false,hostIPC:false,containers:[{name:"chaos-daemon",image:"cr.chaos-mesh.dev/chaos-mesh/chaos-daemon:v2.8.9@sha256:b6b487b0cc77866c20c39c33f9bff5be305f394fa73b4a59130f1e5b2bd5c46f",securityContext:{privileged:true},args:[],command:["/usr/local/bin/chaos-daemon","--runtime","containerd","--http-port","31766","--grpc-port","31767","--ca","/etc/chaos-daemon/cert/ca.crt","--cert","/etc/chaos-daemon/cert/tls.crt","--key","/etc/chaos-daemon/cert/tls.key","--runtime-socket-path","/host-run/containerd.sock"],resources:{requests:{cpu:"50m",memory:"64Mi"},limits:{cpu:"500m",memory:"256Mi"}},volumeMounts:[{name:"socket-path",mountPath:"/host-run"}]}],volumes:[{name:"socket-path",hostPath:{path:"/run/k3s/containerd"}},{name:"sys",hostPath:{path:"/sys"}},{name:"modules",hostPath:{path:"/lib/modules"}}]}}}}' >"$work/daemonset.json"
)

for FAKE_CASE in normal api replacement exit0 startup handover missing-marker wrong-status init-failure relay-failure log-replacement log-read-error fault-early fault-early-uid fault-early-no-result fault-early-no-out fault-early-no-err normal-again; do
  FAKE_STATE="$test_root/full-$FAKE_CASE"
  prepare_full_fixture "$FAKE_STATE"
  export FAKE_STATE FAKE_CASE
  if PATH="$test_root/full-bin:$PATH" TMPDIR="$FAKE_STATE" gtimeout --kill-after=5s 90s sh "$root/kiri-chaos-external-run.sh" >"$FAKE_STATE/runner.log" 2>&1; then rc=0; else rc=$?; fi
  case $FAKE_CASE in normal|normal-again) [ "$rc" -eq 0 ] ;; *) [ "$rc" -ne 0 ] ;; esac || { cat "$FAKE_STATE/runner.log" >&2; echo "unexpected runner exit $FAKE_CASE: $rc" >&2; exit 1; }
  case $FAKE_CASE in
    fault-early|fault-early-uid|fault-early-no-result|fault-early-no-out|fault-early-no-err)
      set -- "$FAKE_STATE"/ternal-chaos-run.*
      if [ "$FAKE_CASE" != fault-early-uid ]; then
        if [ "$FAKE_CASE" = fault-early-no-out ]; then [ ! -e "$1/chaos-fault.out" ] || exit 1; grep -F 'fault stdout unavailable' "$FAKE_STATE/runner.log" >/dev/null; else grep -Fx 'not-ready' "$1/chaos-fault.out" >/dev/null; fi
        if [ "$FAKE_CASE" = fault-early-no-err ]; then [ ! -e "$1/chaos-fault.err" ] || exit 1; grep -F 'fault stderr unavailable' "$FAKE_STATE/runner.log" >/dev/null; else grep -Fx 'fixture SSH failed' "$1/chaos-fault.err" >/dev/null; fi
        grep -Fx 255 "$1/fault-exec-status.txt" >/dev/null
        if [ "$FAKE_CASE" = fault-early-no-result ]; then
          [ ! -e "$1/fault-result.json" ] || { echo 'missing result unexpectedly published' >&2; exit 1; }
          grep -F 'fault result unavailable; actual SSH exit unknown' "$FAKE_STATE/runner.log" >/dev/null
        fi
      else
        fault_artifacts_absent "$1" || { echo 'untrusted fault artifacts published' >&2; exit 1; }
        grep -F 'fault diagnostics discarded: Pod UID changed or unreadable' "$FAKE_STATE/runner.log" >/dev/null
      fi
      grep -F 'fault SSH ended before its ready marker' "$FAKE_STATE/runner.log" >/dev/null
      if grep -q '^create-chaos$' "$FAKE_STATE/events"; then echo 'early SSH failure reached fault injection' >&2; exit 1; fi
      [ "$(sed -n '/^delete-/p' "$FAKE_STATE/events")" = "$(printf 'delete-app\ndelete-relay\ndelete-service')" ]
      continue ;;
    init-failure|relay-failure|log-replacement|log-read-error)
      set -- "$FAKE_STATE"/ternal-chaos-run.*
      case $FAKE_CASE in
        init-failure) grep -Fx 'fixture failure evidence' "$1/ternal-kiri-chaos-app-20261203-stage-fixture.log" >/dev/null; grep -F -- '-c stage-fixture' "$FAKE_STATE/log-requests" >/dev/null ;;
        relay-failure) grep -Fx 'fixture failure evidence' "$1/ternal-kiri-chaos-relay-20261203-relay.log" >/dev/null; grep -F -- '-c relay' "$FAKE_STATE/log-requests" >/dev/null ;;
        log-replacement|log-read-error) [ ! -e "$1/ternal-kiri-chaos-app-20261203-stage-fixture.log" ]; grep -F 'log discarded: Pod UID unavailable or changed' "$FAKE_STATE/runner.log" >/dev/null ;;
      esac
      if grep -q '^create-chaos$' "$FAKE_STATE/events"; then echo 'init failure reached fault injection' >&2; exit 1; fi
      if [ "$FAKE_CASE" = relay-failure ]; then expected_deletes=$(printf 'delete-app\ndelete-relay\ndelete-service'); else expected_deletes=$(printf 'delete-app\ndelete-service'); fi
      [ "$(sed -n '/^delete-/p' "$FAKE_STATE/events")" = "$expected_deletes" ]
      continue ;;
    exit0|startup|missing-marker|wrong-status)
      if grep -q '^create-chaos$' "$FAKE_STATE/events"; then echo "$FAKE_CASE progressed without a live ready watcher" >&2; exit 1; fi
      deletes=$(sed -n '/^delete-/p' "$FAKE_STATE/events")
      [ "$deletes" = "$(printf 'delete-app\ndelete-relay\ndelete-service')" ]
      if [ "$FAKE_CASE" = exit0 ]; then grep -F 'watcher exited unexpectedly' "$FAKE_STATE/runner.log" >/dev/null; fi
      if [ "$FAKE_CASE" = startup ]; then
        set -- "$FAKE_STATE"/ternal-chaos-run.*
        grep -F 'test namespace read failed' "$1/watch.log" >/dev/null
        [ ! -e "$1/watch.ready" ]
      fi
      case $FAKE_CASE in missing-marker|wrong-status) grep -F 'baseline wrong SSH key evidence missing or invalid' "$FAKE_STATE/runner.log" >/dev/null ;; esac
      continue ;;
    handover)
      grep -Fx create-chaos "$FAKE_STATE/events" >/dev/null
      if grep -q '^delete-' "$FAKE_STATE/events"; then echo 'replacement UID was deleted' >&2; exit 1; fi
      live_resources_preserved "$FAKE_STATE" || { echo 'handover did not preserve resources' >&2; exit 1; }
      set -- "$FAKE_STATE"/ternal-chaos-run.*
      grep -F 'NetworkChaos UID/spec drift' "$1/chaos-watch.log" >/dev/null
      [ ! -e "$1/chaos-watch.ready" ]
      continue ;;
  esac
  for event in create-service create-app create-relay baseline prepare ssh-start create-chaos injected-observed ssh-failure all-recovered fresh-grants-and-recovery; do
    grep -Fx "$event" "$FAKE_STATE/events" >/dev/null || { cat "$FAKE_STATE/runner.log" >&2; echo "missing $event in $FAKE_CASE" >&2; exit 1; }
  done
  awk 'BEGIN {split("create-service create-app create-relay baseline prepare ssh-start create-chaos injected-observed ssh-failure all-recovered fresh-grants-and-recovery", expected); i=1} $0 == expected[i] {i++} END {exit i != 12}' "$FAKE_STATE/events"
  case $FAKE_CASE in
    normal|normal-again)
      grep -Fx atomic-finish "$FAKE_STATE/events" >/dev/null
      deletes=$(sed -n '/^delete-/p' "$FAKE_STATE/events")
      [ "$deletes" = "$(printf 'delete-chaos\ndelete-app\ndelete-relay\ndelete-service')" ] ;;
    *)
      if grep -q '^delete-' "$FAKE_STATE/events"; then echo "$FAKE_CASE deleted an unverified resource" >&2; exit 1; fi
      live_resources_preserved "$FAKE_STATE" || { echo "$FAKE_CASE did not preserve resources" >&2; exit 1; } ;;
  esac
done
echo 'full fake runner: normal, API error, UID replacement, watcher exit, startup, handover, and repeat passed'
