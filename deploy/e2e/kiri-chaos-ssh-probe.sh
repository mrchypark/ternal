#!/bin/sh
# Usage: sh /fixture/kiri-chaos-ssh-probe.sh prepare|fault-session|recover RELAY_SERVICE_IPV4
# External owner verifies Pod identity, NetworkChaos status and cleanup independently.
set -eu
umask 077
[ "$#" -eq 2 ] || { echo 'expected mode and verified relay Service IPv4' >&2; exit 2; }
mode=$1
relay_ip=$2
jq -en --arg ip "$relay_ip" '($ip | split(".")) as $p | ($p | length == 4 and all(.[]; test("^[0-9]{1,3}$"))) and ([$p[] | tonumber] as $n | all($n[]; . >= 0 and . <= 255) and ($n[0] == 10 or ($n[0] == 172 and $n[1] >= 16 and $n[1] <= 31) or ($n[0] == 192 and $n[1] == 168)))' >/dev/null
cd /work
mkdir -p /work/chaos-probe
# The fixture library only defines functions; it has no execution side effects.
# shellcheck disable=SC1091
. /work/unified-relay-common.sh
export HOME=/work/client-home XDG_CONFIG_HOME=/work/agent-config
export TERNAL_SESSION_COOKIE=local-fixture TERNAL_CSRF_TOKEN=dev-csrf
export TERNAL_USER=fixture-user TERNAL_GROUPS=fixture-users
export TERNAL_DEV_HEADERS=1
export TERNAL_API_URL=http://127.0.0.1:24383 TERNAL_TRANSPORT_BIN=/fixture/bridge
admin() { curl --max-time 5 -fsS -H 'X-Ternal-User: local-admin' -H 'X-Ternal-Groups: ternal-admins' -H 'X-CSRF-Token: dev-csrf' "$@"; }
user_api() { curl --max-time 5 -fsS -H 'X-Ternal-User: fixture-user' -H 'X-Ternal-Groups: fixture-users' "$@"; }
field() { sed -n "s/^$1=//p" ready-for-chaos; }
require_fresh_callbacks() {
    tail -c +"$2" "$1" >"$3"
    grep -q "endpoint=$4 forwarded_status=200" "$3" &&
        grep -q "endpoint=$5 forwarded_status=200" "$3"
}
check_probe_identity() {
    [ "$1" = kiri-chaos-20261203 ] || return 1
    printf '%s\n' "$2" | grep -Eq '^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$'
}
require_unused() {
    for path do
        [ ! -e "$path" ] && [ ! -L "$path" ] || return 1
    done
}
ready_marker_seen() {
    grep -Fxq chaos-session-ready "$1"
}
write_fault_result() {
    jq -n --argjson status "$1" --argjson start "$2" --argjson finished "$3" --arg stderr "$4" --argjson marker "$5" '{actual_ssh_exit:$status,started_monotonic:$start,ended_monotonic:$finished,stderr_kind:$stderr,marker_received:$marker}'
}
run_id=$(field run_id); pod_uid=$(field pod_uid); deadline=$(field deadline_monotonic)
check_probe_identity "$run_id" "$pod_uid" || exit 1
case "$deadline" in ''|*[!0-9]*) exit 1;; esac
[ "$(monotonic_seconds)" -lt "$deadline" ]
host_id=$(awk -F '\t' '$1 == "device" {print $3}' enroll.log)
server_id=$(HOME=/work/agent-home ./ternalctl transport-identity)
client_id=$(./ternalctl transport-identity)
jq -en --arg host "$host_id" --arg server "$server_id" --arg client "$client_id" '($host | test("^[a-f0-9-]{36}$")) and ($server | test("^[a-f0-9]{64}$")) and ($client | test("^[a-f0-9]{64}$"))' >/dev/null
server_row="//tr[td[2]='device:TEST-UNIFIED' and td[3]='relay.grant.renewed' and td[4]='host / $host_id' and td[6]='$server_id']"
relay_url="http://$relay_ip:3340"
case "$mode" in
  prepare)
    require_unused chaos-probe/prepared.json chaos-probe/ssh-started.json || exit 1
    admin 'http://127.0.0.1:3000/?view=audit' >chaos-before-audit.html
    server_grant=$(xmllint --html --xpath "string(($server_row)[1]/td[5])" chaos-before-audit.html 2>/dev/null)
    client_grant=$(sed -n "s/.*grant=\([a-f0-9-]*\) host=$host_id endpoint=$client_id$/\1/p" callback.log | tail -n 1)
    jq -en --arg a "$server_grant" --arg b "$client_grant" 'all([$a,$b][]; test("^[a-f0-9-]{36}$"))' >/dev/null
    user_api http://127.0.0.1:3000/access/grants | jq '[.[].id]' >chaos-probe/ssh-grant-ids.json
    user_api http://127.0.0.1:3000/hosts | jq -er --arg host "$host_id" '. as $all | [.[] | select(.id == $host) | .name] | if length == 1 and .[0] != "" and (.[0] as $name | [$all[] | select(.name == $name)] | length == 1) then .[0] else error("host missing or ambiguous") end' >chaos-probe/host-name.txt
    callback_offset=$(wc -c <callback.log)
    audit_offset=$(wc -c <chaos-before-audit.html)
    jq -n --arg run "$run_id" --arg pod "$pod_uid" --arg host "$host_id" --arg server "$server_id" --arg client "$client_id" --arg sg "$server_grant" --arg cg "$client_grant" --argjson deadline "$deadline" --argjson cb "$callback_offset" --argjson audit "$audit_offset" --slurpfile ssh chaos-probe/ssh-grant-ids.json '{run_id:$run,pod_uid:$pod,host_id:$host,server_id:$server,client_id:$client,server_grant:$sg,client_grant:$cg,ssh_grant_ids:$ssh[0],deadline_monotonic:$deadline,callback_offset:$cb,audit_snapshot_bytes:$audit}' >chaos-probe/prepared.json
    printf 'snapshot=/work/chaos-probe/prepared.json\n'
    ;;
  fault-session)
    jq -e --arg run "$run_id" --arg pod "$pod_uid" --arg host "$host_id" --arg server "$server_id" --arg client "$client_id" '.run_id==$run and .pod_uid==$pod and .host_id==$host and .server_id==$server and .client_id==$client' chaos-probe/prepared.json >/dev/null
    require_unused chaos-probe/ssh-started.json chaos-probe/fault-result.json || exit 1
    start=$(monotonic_seconds)
    proxy="/work/ternalctl proxy $host_id $server_id:40226 --relay-url $relay_url"
    timeout 180 ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o HostKeyAlias=fixture -o UserKnownHostsFile=/work/known_hosts -o ServerAliveInterval=2 -o ServerAliveCountMax=3 -o "ProxyCommand=$proxy" -i /work/client-home/.ssh/id_ed25519 root@fixture 'printf "chaos-session-ready\n"; sleep 150' >chaos-fault.out 2>chaos-fault.err &
    child=$!
    trap 'kill "$child" 2>/dev/null || true; wait "$child" 2>/dev/null || true; exit 143' HUP INT TERM
    i=0
    while ! ready_marker_seen chaos-fault.out; do
      kill -0 "$child" 2>/dev/null || break
      [ "$i" -lt 600 ] || break
      i=$((i + 1)); sleep 0.1
    done
    if ready_marker_seen chaos-fault.out; then
      jq -n --arg run "$run_id" --arg pod "$pod_uid" --argjson started "$(monotonic_seconds)" '{run_id:$run,pod_uid:$pod,started_monotonic:$started}' >chaos-probe/ssh-started.tmp
      mv chaos-probe/ssh-started.tmp chaos-probe/ssh-started.json
    fi
    set +e; wait "$child"; status=$?; set -e
    trap - HUP INT TERM
    marker=false; [ ! -f chaos-probe/ssh-started.json ] || marker=true
    stderr_kind=empty; [ ! -s chaos-fault.err ] || stderr_kind=nonempty
    write_fault_result "$status" "$start" "$(monotonic_seconds)" "$stderr_kind" "$marker" >chaos-probe/fault-result.json
    exit "$status"
    ;;
  recover)
    jq -e --arg run "$run_id" --arg pod "$pod_uid" --arg host "$host_id" --arg server "$server_id" --arg client "$client_id" '.run_id==$run and .pod_uid==$pod and .host_id==$host and .server_id==$server and .client_id==$client' chaos-probe/prepared.json >/dev/null
    jq -e '.marker_received == true and .actual_ssh_exit == 255' chaos-probe/fault-result.json >/dev/null
    [ ! -e chaos-probe/recovery-result.json ]
    old_server=$(jq -er .server_grant chaos-probe/prepared.json)
    recovery_boundary=$(date +%s)
    callback_offset=$(($(wc -c <callback.log) + 1))
    iptables -C OUTPUT -p udp -j DROP; ip6tables -C OUTPUT -p udp -j DROP
    iptables -L OUTPUT -n -v -x >chaos-before-iptables.txt
    udp_before=$(udp_drops chaos-before-iptables.txt)
    i=0
    while :; do
      admin 'http://127.0.0.1:3000/?view=audit' >chaos-recovery-audit.html
      server_grant=$(xmllint --html --xpath "string((${server_row}[td[5]!='$old_server' and number(td[8])>$recovery_boundary and number(td[7])>$recovery_boundary])[1]/td[5])" chaos-recovery-audit.html 2>/dev/null)
      [ -z "$server_grant" ] || break
      i=$((i + 1)); [ "$i" -lt 30 ] && [ "$(monotonic_seconds)" -lt "$deadline" ] || exit 1
      sleep 1
    done
    jq -en --arg id "$server_grant" '$id | test("^[a-f0-9-]{36}$")' >/dev/null
    recovery_started=$(date +%s)
    printf '%s\n' "printf 'chaos-recovery-ok\\n'" 'exit 0' >chaos-recovery-command.txt
    timeout 60 ./ternalctl ssh "$(cat chaos-probe/host-name.txt)" <chaos-recovery-command.txt >chaos-recovery.out 2>chaos-recovery.err &
    child=$!
    trap 'kill "$child" 2>/dev/null || true; wait "$child" 2>/dev/null || true; exit 143' HUP INT TERM
    relay_seen=0; i=0
    while [ "$i" -lt 50 ]; do
      if relay_socket_for "$child" chaos-probe/recovery-relay-sockets.txt; then relay_seen=1; break; fi
      kill -0 "$child" 2>/dev/null || break
      i=$((i + 1)); sleep 0.1
    done
    set +e; wait "$child"; status=$?; set -e
    trap - HUP INT TERM
    [ "$status" -eq 0 ]
    [ "$relay_seen" -eq 1 ]
    printf 'chaos-recovery-ok\n' >chaos-recovery-expected.txt
    cmp chaos-recovery.out chaos-recovery-expected.txt
    require_fresh_callbacks callback.log "$callback_offset" chaos-recovery-callback.log "$client_id" "$server_id"
    client_grant=$(sed -n "s/.*grant=\([a-f0-9-]*\) host=$host_id endpoint=$client_id$/\1/p" chaos-recovery-callback.log | tail -n 1)
    jq -en --arg id "$client_grant" '$id | test("^[a-f0-9-]{36}$")' >/dev/null
    [ "$client_grant" != "$(jq -er .client_grant chaos-probe/prepared.json)" ]
    admin 'http://127.0.0.1:3000/?view=audit' >chaos-recovery-final-audit.html
    now=$(date +%s)
    client_audit=$(xmllint --html --xpath "count(//tr[td[3]='relay.grant.created' and td[4]='host / $host_id' and td[5]='$client_grant' and td[6]='$client_id' and number(td[7])>$now and number(td[8])>=$recovery_started])" chaos-recovery-final-audit.html 2>/dev/null)
    [ "$client_audit" -ge 1 ]
    user_api http://127.0.0.1:3000/access/grants | jq -e --arg host "$host_id" --slurpfile prior chaos-probe/ssh-grant-ids.json 'any(.[]; .host_id == $host and .key_installed == true and (.id as $id | ($prior[0] | index($id)) == null))' >/dev/null
    iptables -C OUTPUT -p udp -j DROP; ip6tables -C OUTPUT -p udp -j DROP
    iptables -L OUTPUT -n -v -x >chaos-after-iptables.txt
    udp_after=$(udp_drops chaos-after-iptables.txt)
    [ "$udp_after" -gt "$udp_before" ]
    [ "$(monotonic_seconds)" -lt "$deadline" ]
    output_sha=$(sha256sum chaos-recovery.out | awk '{print $1}')
    jq -n --argjson status "$status" --arg host "$host_id" --arg sg "$server_grant" --arg cg "$client_grant" --arg server "$server_id" --arg client "$client_id" --arg sha "$output_sha" --argjson before "$udp_before" --argjson after "$udp_after" '{actual_ssh_exit:$status,host_id:$host,new_server_grant:$sg,new_client_grant:$cg,server_id:$server,client_id:$client,output_sha256:$sha,client_callback:true,server_callback:true,client_audit:true,server_audit:true,key_installed:true,relay_socket_observed:true,udp_before:$before,udp_after:$after}' >chaos-probe/recovery-result.json
    ;;
  *) echo 'invalid mode' >&2; exit 2;;
esac
