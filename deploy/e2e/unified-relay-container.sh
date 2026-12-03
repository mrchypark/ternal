#!/bin/sh
# Run only inside a disposable Linux container with a private network namespace.
# /work contains this script, relay.toml, observer, ternal-api, ternal-agent and ternalctl.
# /fixture contains the pinned bridge and iroh-relay; no live accounts or keys are used.
set -eu
umask 077
check_provenance() {
  [ -f "$1" ] || return 1
  awk '
    /^source_head=[0-9a-f]+$/ { head++; h=substr($0, 13) }
    /^source_tree=[0-9a-f]+$/ { tree++; t=substr($0, 13) }
    /^build_provenance=.+$/ { build++ }
    END { exit !(head == 1 && tree == 1 && build == 1 &&
      (length(h) == 40 || length(h) == 64) && length(t) == length(h)) }
  ' "$1"
}
if [ "${1:-}" = --check-provenance ]; then
  [ "$#" -eq 2 ] && check_provenance "$2"
  exit $?
fi
cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  pids="${agent_pid:-} ${relay_pid:-} ${observer_pid:-} ${api_pid:-} ${sshd_pid:-}"
  for pid in $pids; do kill "$pid" 2>/dev/null || true; done
  for phase in TERM KILL; do
    i=0
    while [ "$i" -lt 3 ]; do
      alive=0
      for pid in $pids; do
        if kill -0 "$pid" 2>/dev/null; then alive=1; fi
      done
      [ "$alive" -eq 1 ] || break
      sleep 1
      i=$((i + 1))
    done
    [ "$phase" = TERM ] || break
    for pid in $pids; do kill -KILL "$pid" 2>/dev/null || true; done
  done
  for pid in $pids; do
    if kill -0 "$pid" 2>/dev/null; then
      echo "cleanup_leftover_pid=$pid" >> "${result_log:-result.log}"
      [ "$result" -ne 0 ] || result=1
    else
      wait "$pid" 2>/dev/null || true
    fi
  done
  echo "result=$result" >> "${result_log:-result.log}"
  exit "$result"
}
install_cleanup() {
  trap cleanup EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
}
if [ "${1:-}" = --check-cleanup ]; then
  [ "$#" -eq 3 ] || exit 1
  result_log=$2
  install_cleanup
  if [ "$3" = signal ]; then
    (trap '' TERM; echo "child_ready=$$" >> "$result_log"; while :; do :; done) & agent_pid=$!
    echo "child_pid=$agent_pid" >> "$result_log"
    wait "$agent_pid"
  elif [ "$3" = exited ]; then
    (exit 0) & agent_pid=$!
    wait "$agent_pid"
  fi
  exit 0
fi
[ -e /.dockerenv ] || { echo 'disposable Docker container required' >&2; exit 1; }
[ -z "$(ip route show default)" ] || { echo 'isolated container network required' >&2; exit 1; }
cd /work
check_provenance source-provenance.txt || { echo 'valid source-provenance.txt required' >&2; exit 1; }
{
  cat source-provenance.txt
  sha256sum /work/run.sh /work/relay.toml /work/ternal-api /work/ternal-agent /work/ternalctl /work/observer /fixture/bridge /fixture/iroh-relay "$(command -v ssh)" /usr/sbin/sshd
} > execution-provenance.log
mkdir -p data agent-home client-home/.ssh /run/sshd
install_cleanup
export TERNAL_DATA_LOCAL=0 TERNAL_DATA_DIR=/work/data TERNAL_DEV_HEADERS=1 TERNAL_BIND=127.0.0.1:3000 TERNAL_RELAY_BIND=127.0.0.1:24381
export TERNAL_RELAY_ACCESS_TOKEN=isolated-test-only-relay-secret-32-bytes TERNAL_API_URL=http://127.0.0.1:3000 TERNAL_TRANSPORT_BIN=/fixture/bridge
export TERNAL_SESSION_COOKIE=local-fixture TERNAL_CSRF_TOKEN=dev-csrf TERNAL_USER=local-admin TERNAL_GROUPS=ternal-admins
./ternal-api >api.log 2>&1 & api_pid=$!
i=0; until curl -fsS http://127.0.0.1:3000/ready >/dev/null 2>&1; do i=$((i+1)); [ "$i" -lt 60 ] || { echo api-not-ready; exit 1; }; sleep 1; done
admin() { curl -fsS -H 'X-Ternal-User: local-admin' -H 'X-Ternal-Groups: ternal-admins' -H 'X-CSRF-Token: dev-csrf' -H 'Content-Type: application/json' "$@"; }
ssh-keygen -q -t ed25519 -N '' -f /work/host-key
ssh-keygen -q -t ed25519 -N '' -f /work/client-home/.ssh/id_ed25519
fingerprint=$(ssh-keygen -E sha256 -lf /work/host-key.pub | awk '{print $2}')
expires=$(( $(date +%s) + 900 ))
admin -X POST -d "{\"expires_at\":$expires}" http://127.0.0.1:3000/manufacturing/tokens >token.json
jq -er .token token.json >token
export HOME=/work/agent-home XDG_CONFIG_HOME=/work/agent-config TERNAL_DEVICE_KEY_FILE=/work/device.key TERNAL_DEVICE_IDENTITY_FILE=/work/device-identity.json
export TERNAL_AGENT_STATUS_FILE=/work/agent-status.json TERNAL_AGENT_AUTHORIZED_KEYS_PATH=/work/authorized_keys TERNAL_AGENT_SSH_USER=root TERNAL_AGENT_SSH_PORT=40226
export TERNAL_AGENT_RELAY_URLS=http://127.0.0.1:3340 TERNAL_AGENT_HEARTBEAT_SECONDS=1 TERNAL_MANUFACTURING_TOKEN_FILE=/work/token
./ternal-agent device-keygen >device-keygen.log
./ternal-agent enroll "$fingerprint" TEST-UNIFIED >enroll.log
server_id=$(./ternalctl transport-identity)
host_id=$(awk -F '\t' '$1 == "device" {print $3}' enroll.log)
[ -n "$host_id" ] && [ -n "$server_id" ]
admin -X POST -d '{"name":"fixture-policy","principal":"groups=fixture-users","host_selector":"*","ssh_users":["root"]}' http://127.0.0.1:3000/policies/ >policy.json
export HOME=/work/client-home TERNAL_USER=fixture-user TERNAL_GROUPS=fixture-users
client_id=$(./ternalctl transport-identity)
./ternalctl submit-key /work/client-home/.ssh/id_ed25519.pub >submit-key.log
passwd -d root >/dev/null
/usr/sbin/sshd -D -e -f /dev/null -h /work/host-key -p 40226 -o ListenAddress=127.0.0.1 -o PermitRootLogin=yes -o StrictModes=no -o UsePAM=no -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no -o AuthorizedKeysFile=/work/authorized_keys -o PidFile=/work/sshd.pid >sshd.log 2>&1 & sshd_pid=$!
iptables -A OUTPUT -p udp -j DROP
/work/observer >callback.log 2>&1 & observer_pid=$!
IROH_RELAY_HTTP_BEARER_TOKEN="$TERNAL_RELAY_ACCESS_TOKEN" /fixture/iroh-relay --config-path /work/relay.toml >relay.log 2>&1 & relay_pid=$!
HOME=/work/agent-home ./ternal-agent run >agent.log 2>&1 & agent_pid=$!
sleep 5
printf 'fixture %s\n' "$(cat /work/host-key.pub)" >known_hosts
printf 'server=%s\nclient=%s\nhost=%s\n' "$server_id" "$client_id" "$host_id" >ids.log
proxy="/work/ternalctl proxy $host_id $server_id:40226 --relay-url http://127.0.0.1:3340"
set +e
dd if=/dev/zero bs=65536 count=32 2>/dev/null | timeout 45 ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o HostKeyAlias=fixture -o UserKnownHostsFile=/work/known_hosts -o "ProxyCommand=$proxy" -i /work/client-home/.ssh/id_ed25519 root@fixture 'cat; dd if=/dev/zero bs=65536 count=32 2>/dev/null; printf server-residual' >ssh.out 2>ssh.err
status=$?
set -e
echo "ssh_status=$status" >>result.log
iptables -L OUTPUT -n -v -x >iptables.log
awk '$3 == "DROP" && $4 == "udp" && $1 > 0 {found=1} END {exit !found}' iptables.log
curl -fsS -H 'X-Ternal-User: fixture-user' -H 'X-Ternal-Groups: fixture-users' http://127.0.0.1:3000/access/grants >grants.json
[ "$status" -eq 0 ]
[ "$(wc -c < ssh.out)" -eq 4194319 ]
dd if=/dev/zero bs=65536 count=64 2>/dev/null >expected.out
printf server-residual >>expected.out
cmp expected.out ssh.out
jq -e --arg host "$host_id" 'any(.[]; .host_id == $host and .key_installed == true)' grants.json >/dev/null
grep -q "endpoint=$server_id status=200" callback.log
grep -q "endpoint=$client_id status=200" callback.log
echo basic-client-eof-pass >>result.log

# Exercise the full CLI path separately from the raw ssh ProxyCommand path.
curl -fsS -H 'X-Ternal-User: fixture-user' -H 'X-Ternal-Groups: fixture-users' http://127.0.0.1:3000/hosts >outer-hosts.json
host_name=$(jq -er --arg host "$host_id" '. as $all | [.[] | select(.id == $host) | .name] | if length == 1 and .[0] != "" and (.[0] as $name | [$all[] | select(.name == $name)] | length == 1) then .[0] else error("host name missing or ambiguous") end' outer-hosts.json)
jq '[.[].id]' grants.json >outer-prior-grants.json
callback_offset=$(($(wc -c < callback.log) + 1))
udp_before=$(awk '$3 == "DROP" && $4 == "udp" {n += $1} END {print n+0}' iptables.log)
set +e
printf '%s\n' "printf 'ternal-ssh-outer-ok\\n'" 'exit 0' | timeout 60 ./ternalctl ssh "$host_name" >outer-ssh.out 2>outer-ssh.err
outer_status=$?
set -e
echo "outer_ssh_status=$outer_status" >>result.log
iptables -L OUTPUT -n -v -x >outer-iptables.log
udp_after=$(awk '$3 == "DROP" && $4 == "udp" {n += $1} END {print n+0}' outer-iptables.log)
tail -c +"$callback_offset" callback.log >outer-callback.log
curl -fsS -H 'X-Ternal-User: fixture-user' -H 'X-Ternal-Groups: fixture-users' http://127.0.0.1:3000/access/grants >outer-grants.json
[ "$outer_status" -eq 0 ]
printf 'ternal-ssh-outer-ok\n' >outer-expected.out
cmp outer-expected.out outer-ssh.out
[ "$udp_after" -gt "$udp_before" ]
jq -e --arg host "$host_id" --slurpfile prior outer-prior-grants.json 'any(.[]; .host_id == $host and .key_installed == true and (.id as $id | ($prior[0] | index($id)) == null))' outer-grants.json >/dev/null
grep -q "endpoint=$server_id status=200" callback.log
grep -q "endpoint=$client_id status=200" outer-callback.log
echo full-ternalctl-ssh-pass >>result.log
