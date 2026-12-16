#!/bin/sh
# Function-only library: entrypoints must validate their own isolation first.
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
server_audit_count() {
  xmllint --html --xpath "count(//tr[td[2]='device:TEST-UNIFIED' and td[3]='relay.grant.renewed' and td[4]='host / $host_id' and string-length(td[5])=36 and td[6]='$server_id' and number(td[7])>$audit_now and number(td[8])>=$run_started and number(td[8])>$renewal_boundary])" "$1" 2>/dev/null
}
udp_drops() {
  awk '$3 == "DROP" && ($4 == "udp" || $4 == "17") {n += $1} END {print n+0}' "$1"
}
validate_barrier_marker() {
  [ -f "$1" ] || return 1
  [ ! -L "$1" ] || return 1
  cmp -s "$1" "$2" || return 1
}
publish_release_marker() {
  source=$1
  target=$2
  [ -f "$source" ] && [ ! -L "$source" ] || return 1
  [ ! -e "$target" ] && [ ! -L "$target" ] || return 1
  release_stage="$target.stage.$$"
  [ ! -e "$release_stage" ] && [ ! -L "$release_stage" ] || { release_stage=''; return 1; }
  if ! (set -C; cat "$source" >"$release_stage"); then
    rm -f "$release_stage"
    release_stage=''
    return 1
  fi
  if ! ln "$release_stage" "$target"; then
    rm -f "$release_stage"
    release_stage=''
    return 1
  fi
  rm "$release_stage"
  release_stage=''
}
collect_barrier_diagnostics() (
  [ "$#" -eq 2 ] || return 2
  input=$1
  output=$2
  [ ! -L "$input" ] || return 1
  if [ -e "$input" ]; then [ -f "$input" ] || return 1; fi
  [ ! -e "$output" ] && [ ! -L "$output" ] || return 1
  (set -C; : >"$output") || return 1
  [ -e "$input" ] || return 0
  if grep -E '^[0-9/ :]+ endpoint=[a-f0-9]{64} barrier_wait=failed reason=(context_cancelled|deadline|release_mismatch|marker_io)$' "$input" >"$output"; then
    return 0
  else
    grep_status=$?
    [ "$grep_status" -eq 1 ] || return "$grep_status"
    return 0
  fi
)
validate_denial() {
  [ "$#" -eq 8 ] || return 2
  [ "$1" -eq 1 ] || return 1
  [ "$2" -lt 45000 ] || return 1
  [ "$3" -eq 1 ] || return 1
  [ "$4" -eq 1 ] || return 1
  [ -f "$5" ] || return 1
  [ ! -L "$5" ] || return 1
  [ ! -s "$5" ] || return 1
  [ ! -e "$6" ] || return 1
  [ ! -L "$6" ] || return 1
  validate_barrier_marker "$7" "$8" || return 1
}
validate_audits() {
  [ "$1" -ge 1 ] || return 1
  [ "$2" -ge 1 ] || return 1
}
validate_rejected_ssh() {
  [ "$1" -eq 255 ]
}
record_wrong_ssh_status() {
  [ "$#" -eq 1 ] || return 2
  validate_rejected_ssh "$1" || return 1
  printf 'wrong_ssh_status=%s\n' "$1" >>result.log
}
relay_socket_for() {
  root_pid=$1
  ss -H -tnp state established "( dst $relay_ip and dport = :3340 )" >"$2"
  # ss output supplies only numeric PIDs to this loop.
  # shellcheck disable=SC2013
  for pid in $(sed -n 's/.*pid=\([0-9][0-9]*\).*/\1/p' "$2"); do
    [ "$(readlink "/proc/$pid/exe" 2>/dev/null || true)" = /fixture/bridge ] || continue
    ancestor=$pid
    depth=0
    while [ "$ancestor" -gt 1 ] && [ "$depth" -lt 12 ]; do
      [ "$ancestor" != "$root_pid" ] || return 0
      ancestor=$(ps -o ppid= -p "$ancestor" | tr -d ' ') || break
      [ -n "$ancestor" ] || break
      depth=$((depth + 1))
    done
  done
  return 1
}
valid_hold_seconds() {
  case "$1" in ''|*[!0-9]*|????*|?|??) return 1;; esac
  [ "$1" -ge 300 ] && [ "$1" -le 600 ]
}
monotonic_seconds() {
  awk -F. 'NR == 1 { print $1; exit }' /proc/uptime
}
hold_for_chaos() {
  valid_hold_seconds "$1" || return 1
  [ ! -e "$2/owner-finish" ] && [ ! -L "$2/owner-finish" ] || return 1
  started=$(monotonic_seconds) || return 1
  case "$started" in ''|*[!0-9]*) return 1;; esac
  deadline=$((started + $1))
  printf 'run_id=%s\npod_uid=%s\nstarted_monotonic=%s\ndeadline_monotonic=%s\n' "$3" "$4" "$started" "$deadline" >"$2/ready-for-chaos.tmp"
  mv "$2/ready-for-chaos.tmp" "$2/ready-for-chaos"
  while :; do
    now_hold=$(monotonic_seconds) || return 1
    case "$now_hold" in ''|*[!0-9]*) return 1;; esac
    [ "$now_hold" -lt "$deadline" ] || { echo 'chaos hold expired' >&2; return 124; }
    for child in "$api_pid" "$agent_pid" "$observer_pid" "$sshd_pid"; do
      kill -0 "$child" 2>/dev/null || { echo 'fixture child exited during hold' >&2; return 1; }
    done
    if [ -e "$2/owner-finish" ] || [ -L "$2/owner-finish" ]; then
      [ -f "$2/owner-finish" ] && [ ! -L "$2/owner-finish" ] || return 1
      if [ "$(cat "$2/owner-finish")" = "$(printf 'run_id=%s\npod_uid=%s' "$3" "$4")" ]; then
        echo owner-finish-received >>"$2/result.log"
        printf 'chaos_hold_end_monotonic=%s reason=owner-finish\n' "$now_hold" >>"$2/result.log"
        return 0
      fi
    fi
    sleep 1
  done
}
cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  if [ -n "${release_stage:-}" ]; then rm -f "$release_stage" || true; fi
  pids="${denied_pid:-} ${outer_pid:-} ${agent_pid:-} ${relay_pid:-} ${observer_pid:-} ${api_pid:-} ${sshd_pid:-}"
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
  if [ "${scenario:-}" = k8s ]; then
    ended=$(monotonic_seconds 2>/dev/null) || ended=unavailable
    printf 'cleanup_monotonic=%s result=%s\n' "$ended" "$result" >> "${result_log:-result.log}"
  fi
  exit "$result"
}
install_cleanup() {
  denied_pid='' outer_pid='' agent_pid='' relay_pid='' observer_pid='' api_pid='' sshd_pid=''
  trap cleanup EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
}

run_unified() {
scenario=$1
relay_ip=$2
callback_ip=$3
relay_url="http://$relay_ip:3340"
cd /work
check_provenance source-provenance.txt || { echo 'valid source-provenance.txt required' >&2; exit 1; }
run_started=$(date +%s)
{
  printf 'fixture_started_unix=%s\n' "$run_started"
  cat source-provenance.txt
  sha256sum /work/run.sh /work/unified-relay-common.sh /work/relay.toml /work/ternal-api /work/ternal-agent /work/ternalctl /work/observer /fixture/bridge "$(command -v ssh)" /usr/sbin/sshd
  if [ "$scenario" = docker ]; then sha256sum /fixture/iroh-relay; fi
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
export TERNAL_AGENT_RELAY_URLS="$relay_url" TERNAL_AGENT_HEARTBEAT_SECONDS=1 TERNAL_MANUFACTURING_TOKEN_FILE=/work/token
./ternal-agent device-keygen >device-keygen.log
./ternal-agent enroll "$fingerprint" TEST-UNIFIED >enroll.log
server_id=$(./ternalctl transport-identity)
host_id=$(awk -F '\t' '$1 == "device" {print $3}' enroll.log)
[ -n "$host_id" ]
[ -n "$server_id" ]
admin -X POST -d '{"name":"fixture-policy","principal":"groups=fixture-users","host_selector":"*","ssh_users":["root"]}' http://127.0.0.1:3000/policies/ >policy.json
export HOME=/work/client-home TERNAL_USER=fixture-user TERNAL_GROUPS=fixture-users
client_id=$(./ternalctl transport-identity)
jq -en --arg id "$host_id" --arg server "$server_id" --arg client "$client_id" '($id | test("^[a-f0-9-]{36}$")) and ($server | test("^[a-f0-9]{64}$")) and ($client | test("^[a-f0-9]{64}$"))' >/dev/null
./ternalctl submit-key /work/client-home/.ssh/id_ed25519.pub >submit-key.log
passwd -d root >/dev/null
/usr/sbin/sshd -D -e -f /dev/null -h /work/host-key -p 40226 -o ListenAddress=127.0.0.1 -o PermitRootLogin=yes -o StrictModes=no -o UsePAM=no -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no -o AuthorizedKeysFile=/work/authorized_keys -o PidFile=/work/sshd.pid >sshd.log 2>&1 & sshd_pid=$!
iptables -A OUTPUT -p udp -j DROP
ip6tables -A OUTPUT -p udp -j DROP
iptables -C OUTPUT -p udp -j DROP
ip6tables -C OUTPUT -p udp -j DROP
/work/observer --callback-bind="$callback_ip:24382" --admission-barrier-dir=/work/admission-barrier >callback.log 2>&1 & observer_pid=$!
i=0
until curl --max-time 2 -sS -o /dev/null "http://$callback_ip:24382/" && curl --max-time 2 -fsS http://127.0.0.1:24383/ready >/dev/null; do
  i=$((i + 1)); [ "$i" -lt 30 ] || { echo observer-not-ready >&2; exit 1; }; sleep 1
done
printf 'api-observer-ready\n' >app-ready
if [ "$scenario" = docker ]; then
  IROH_RELAY_HTTP_BEARER_TOKEN="$TERNAL_RELAY_ACCESS_TOKEN" /fixture/iroh-relay --config-path /work/relay.toml >relay.log 2>&1 & relay_pid=$!
fi
i=0
until curl --max-time 2 -sS -o /dev/null "$relay_url/"; do
  i=$((i + 1)); [ "$i" -lt 90 ] || { echo relay-not-ready >&2; exit 1; }; sleep 1
done
HOME=/work/agent-home ./ternal-agent run >agent.log 2>&1 & agent_pid=$!
sleep 5
admin http://127.0.0.1:3000/access/grants >policy-before.json
denied_status=$(curl -sS -o /dev/null -w '%{http_code}' -H 'X-Ternal-User: denied-user' -H 'X-Ternal-Groups: denied-users' -H 'X-CSRF-Token: dev-csrf' -H 'Content-Type: application/json' -d "{\"host_id\":\"$host_id\",\"ssh_user\":\"root\"}" http://127.0.0.1:3000/access/ssh)
admin http://127.0.0.1:3000/access/grants >policy-after.json
[ "$denied_status" = 404 ]
jq -S '[.[]? | .id] | sort' policy-before.json >policy-before-ids.json
jq -S '[.[]? | .id] | sort' policy-after.json >policy-after-ids.json
cmp policy-before-ids.json policy-after-ids.json
echo policy-denial-no-grant-pass >>result.log
ungranted_id=ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff
[ "$ungranted_id" != "$server_id" ]
[ "$ungranted_id" != "$client_id" ]
missing_status=$(curl -sS -o /dev/null -w '%{http_code}' -X POST -H "X-Iroh-Nodeid: $client_id" http://127.0.0.1:24381/internal/iroh-relay/access)
ungranted_status=$(printf 'header = "Authorization: Bearer %s"\n' "$TERNAL_RELAY_ACCESS_TOKEN" | curl -sS -K - -o /dev/null -w '%{http_code}' -X POST -H "X-Iroh-Nodeid: $ungranted_id" http://127.0.0.1:24381/internal/iroh-relay/access)
[ "$missing_status" = 401 ]
[ "$ungranted_status" = 403 ]
echo relay-callback-denial-pass >>result.log
printf 'fixture %s\n' "$(cat /work/host-key.pub)" >known_hosts
printf 'server=%s\nclient=%s\nhost=%s\n' "$server_id" "$client_id" "$host_id" >ids.log
proxy="/work/ternalctl proxy $host_id $server_id:40226 --relay-url $relay_url"
set +e
dd if=/dev/zero bs=65536 count=32 2>/dev/null | timeout 45 ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o HostKeyAlias=fixture -o UserKnownHostsFile=/work/known_hosts -o "ProxyCommand=$proxy" -i /work/client-home/.ssh/id_ed25519 root@fixture 'cat; dd if=/dev/zero bs=65536 count=32 2>/dev/null; printf server-residual' >ssh.out 2>ssh.err
status=$?
set -e
echo "ssh_status=$status" >>result.log
iptables -L OUTPUT -n -v -x >iptables.log
[ "$(udp_drops iptables.log)" -gt 0 ]
curl -fsS -H 'X-Ternal-User: fixture-user' -H 'X-Ternal-Groups: fixture-users' http://127.0.0.1:3000/access/grants >grants.json
[ "$status" -eq 0 ]
[ "$(wc -c < ssh.out)" -eq 4194319 ]
dd if=/dev/zero bs=65536 count=64 2>/dev/null >expected.out
printf server-residual >>expected.out
cmp expected.out ssh.out
jq -e --arg host "$host_id" 'any(.[]; .host_id == $host and .key_installed == true)' grants.json >/dev/null
grep -q "endpoint=$server_id forwarded_status=200" callback.log
grep -q "endpoint=$client_id forwarded_status=200" callback.log
echo basic-client-eof-pass >>result.log

ssh-keygen -q -t ed25519 -N '' -f /work/client-home/.ssh/wrong_ed25519
set +e
timeout 45 ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o HostKeyAlias=fixture -o UserKnownHostsFile=/work/known_hosts -o "ProxyCommand=$proxy" -i /work/client-home/.ssh/wrong_ed25519 root@fixture 'touch /work/forbidden-marker' >wrong-key.out 2>wrong-key.err
wrong_status=$?
set -e
grep -q 'Permission denied' wrong-key.err
[ ! -e /work/forbidden-marker ]
record_wrong_ssh_status "$wrong_status"
echo wrong-ssh-key-denied-pass >>result.log

# Exercise the full CLI path separately from the raw ssh ProxyCommand path.
root_home=$(awk -F: '$1 == "root" && $3 == 0 {print $6}' /etc/passwd)
[ "$root_home" = /root ] && [ ! -e /root/.ssh ] && [ ! -L /root/.ssh ] || { echo 'fresh root SSH home required' >&2; exit 1; }
mkdir -m 700 /root/.ssh
cp /work/client-home/.ssh/id_ed25519 /root/.ssh/id_ed25519
chmod 600 /root/.ssh/id_ed25519
curl -fsS -H 'X-Ternal-User: fixture-user' -H 'X-Ternal-Groups: fixture-users' http://127.0.0.1:3000/hosts >outer-hosts.json
host_name=$(jq -er --arg host "$host_id" '. as $all | [.[] | select(.id == $host) | .name] | if length == 1 and .[0] != "" and (.[0] as $name | [$all[] | select(.name == $name)] | length == 1) then .[0] else error("host name missing or ambiguous") end' outer-hosts.json)
jq '[.[].id]' grants.json >outer-prior-grants.json
callback_offset=$(($(wc -c < callback.log) + 1))
udp_before=$(udp_drops iptables.log)
renewal_boundary=$(date +%s)
i=0
while :; do
  admin 'http://127.0.0.1:3000/?view=audit' >pre-outer-audit.html
  audit_now=$(date +%s)
  server_audit=$(server_audit_count pre-outer-audit.html)
  [ "$server_audit" -lt 1 ] || break
  i=$((i + 1))
  [ "$i" -lt 15 ] || { echo 'fresh server renewal not observed' >&2; exit 1; }
  sleep 1
done
relay_socket_for "$agent_pid" server-relay-sockets.log || { echo 'server bridge relay connection not observed' >&2; exit 1; }
server_probe=$(printf 'header = "Authorization: Bearer %s"\n' "$TERNAL_RELAY_ACCESS_TOKEN" | curl -sS -K - -o /dev/null -w '%{http_code}' -X POST -H "X-Iroh-Nodeid: $server_id" http://127.0.0.1:24381/internal/iroh-relay/access)
[ "$server_probe" = 200 ] || { echo 'server admission probe denied' >&2; exit 1; }
outer_started=$(date +%s)
printf '%s\n' "printf 'ternal-ssh-outer-ok\\n'" 'sleep 5' 'exit 0' >outer-command.txt
TERNAL_API_URL=http://127.0.0.1:24383 timeout 60 ./ternalctl ssh "$host_name" <outer-command.txt >outer-ssh.out 2>outer-ssh.err & outer_pid=$!
relay_path_seen=0
i=0
while [ "$i" -lt 50 ]; do
  if relay_socket_for "$outer_pid" outer-relay-sockets.log; then relay_path_seen=1; fi
  [ "$relay_path_seen" -eq 0 ] || break
  kill -0 "$outer_pid" 2>/dev/null || break
  sleep 0.1
  i=$((i + 1))
done
set +e
wait "$outer_pid"
outer_status=$?
outer_pid=
set -e
echo "outer_ssh_status=$outer_status" >>result.log
iptables -L OUTPUT -n -v -x >outer-iptables.log
udp_after=$(udp_drops outer-iptables.log)
tail -c +"$callback_offset" callback.log >outer-callback.log
curl -fsS -H 'X-Ternal-User: fixture-user' -H 'X-Ternal-Groups: fixture-users' http://127.0.0.1:3000/access/grants >outer-grants.json
[ "$outer_status" -eq 0 ]
[ "$relay_path_seen" -eq 1 ]
printf 'ternal-ssh-outer-ok\n' >outer-expected.out
cmp outer-expected.out outer-ssh.out
[ "$udp_after" -gt "$udp_before" ]
jq -e --arg host "$host_id" --slurpfile prior outer-prior-grants.json 'any(.[]; .host_id == $host and .key_installed == true and (.id as $id | ($prior[0] | index($id)) == null))' outer-grants.json >/dev/null
grep -q "endpoint=$server_id forwarded_status=200" callback.log
grep -q "endpoint=$client_id forwarded_status=200" outer-callback.log
jq -en --arg id "$host_id" --arg server "$server_id" --arg client "$client_id" '($id | test("^[a-f0-9-]{36}$")) and ($server | test("^[a-f0-9]{64}$")) and ($client | test("^[a-f0-9]{64}$"))' >/dev/null
grep -Eq "grant=[a-f0-9-]+ host=$host_id endpoint=$client_id$" outer-callback.log
client_grant_id=$(sed -n "s/.*grant=\([a-f0-9-]*\) host=$host_id endpoint=$client_id$/\1/p" outer-callback.log | tail -n 1)
jq -en --arg grant "$client_grant_id" '$grant | test("^[a-f0-9-]{36}$")' >/dev/null
admin 'http://127.0.0.1:3000/?view=audit' >outer-audit.html
now=$(date +%s)
audit_now=$now
server_audit=$(server_audit_count outer-audit.html)
client_audit=$(xmllint --html --xpath "count(//tr[td[3]='relay.grant.created' and td[4]='host / $host_id' and td[5]='$client_grant_id' and td[6]='$client_id' and number(td[7])>$now and number(td[8])>=$outer_started])" outer-audit.html 2>/dev/null)
validate_audits "$server_audit" "$client_audit"
echo full-ternalctl-ssh-pass >>result.log

[ ! -e /work/ungranted-dir ]
ungranted_endpoint=$(./ternalctl transport-identity --key-dir /work/ungranted-dir)
jq -en --arg id "$ungranted_endpoint" --arg server "$server_id" --arg client "$client_id" '($id | test("^[a-f0-9]{64}$")) and $id != $server and $id != $client' >/dev/null
printf '%s' "$ungranted_endpoint" > /work/admission-barrier/endpoint
printf '%s\n' "$ungranted_endpoint" >ungranted-public-id.txt
denial_callback_offset=$(($(wc -c < callback.log) + 1))
denial_started=$(awk '{printf "%.0f", $1 * 1000}' /proc/uptime)
timeout 45 /fixture/bridge fly "$server_id" --key-dir /work/ungranted-dir --expected-id "$ungranted_endpoint" --relay-url "$relay_url" </dev/null >denied.out 2>denied.err & denied_pid=$!
denial_tcp=0
i=0
while [ "$i" -lt 400 ]; do
  if [ -f /work/admission-barrier/ready ] && [ ! -L /work/admission-barrier/ready ] && relay_socket_for "$denied_pid" denied-relay-sockets.log; then denial_tcp=1; break; fi
  kill -0 "$denied_pid" 2>/dev/null || break
  sleep 0.02
  i=$((i + 1))
done
[ "$denial_tcp" -eq 1 ] || { echo 'denial relay TCP not observed' >&2; return 1; }
challenge=$(sed -n 's/^challenge=//p' /work/admission-barrier/ready)
printf '%s\n' "$challenge" | grep -Eq '^[a-f0-9]{64}$' || { echo 'invalid denial challenge' >&2; return 1; }
printf 'endpoint=%s\nchallenge=%s\nphase=ready\n' "$ungranted_endpoint" "$challenge" >denial-ready-expected
validate_barrier_marker /work/admission-barrier/ready denial-ready-expected || { echo 'invalid denial ready marker' >&2; return 1; }
printf 'endpoint=%s\nchallenge=%s\nphase=release\n' "$ungranted_endpoint" "$challenge" >denial-release-marker
publish_release_marker denial-release-marker /work/admission-barrier/release || { echo 'denial release marker write failed' >&2; return 1; }
set +e
wait "$denied_pid"; denied_status=$?
denied_pid=
set -e
denial_ended=$(awk '{printf "%.0f", $1 * 1000}' /proc/uptime)
denial_elapsed=$((denial_ended - denial_started))
tail -c +"$denial_callback_offset" callback.log >denied-callback.log
grep -E '^[0-9/ :]+ endpoint=[a-f0-9]{64} barrier_wait=failed reason=(context_cancelled|deadline|release_mismatch|marker_io)$' denied-callback.log >denial-barrier-diagnostics.log || true
denial_callback=0
if grep -q "endpoint=$ungranted_endpoint upstream_status=403" denied-callback.log; then denial_callback=1; fi
printf 'endpoint=%s\nchallenge=%s\nupstream_status=403\nforwarded_status=403\n' "$ungranted_endpoint" "$challenge" >denial-forwarded-expected
denial_forwarded=0
if validate_barrier_marker /work/admission-barrier/forwarded denial-forwarded-expected; then denial_forwarded=1; fi
printf 'denied_endpoint=%s\ndenied_status=%s\ndenied_elapsed_ms=%s\ndenial_tcp=%s\ndenial_callback=%s\ndenial_forwarded=%s\n' "$ungranted_endpoint" "$denied_status" "$denial_elapsed" "$denial_tcp" "$denial_callback" "$denial_forwarded" >denial-result.log
validate_denial "$denied_status" "$denial_elapsed" "$denial_tcp" "$denial_callback" denied.out /work/denied-backend-marker /work/admission-barrier/forwarded denial-forwarded-expected
timeout 45 ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o HostKeyAlias=fixture -o UserKnownHostsFile=/work/known_hosts -o "ProxyCommand=$proxy" -i /work/client-home/.ssh/id_ed25519 root@fixture 'printf relay-neighbor-ok' >denial-neighbor.out 2>denial-neighbor.err
printf relay-neighbor-ok >denial-neighbor-expected.out
cmp denial-neighbor.out denial-neighbor-expected.out
curl --max-time 10 -fsS -H 'X-Ternal-User: fixture-user' -H 'X-Ternal-Groups: fixture-users' -H 'X-CSRF-Token: dev-csrf' -H 'Content-Type: application/json' -d "{\"host_id\":\"$host_id\",\"client_endpoint_id\":\"$ungranted_endpoint\",\"ssh_user\":\"root\",\"ttl\":300}" http://127.0.0.1:3000/access/relay-grants >causal-grant.json
jq -e --arg id "$ungranted_endpoint" --arg host "$host_id" '.client_endpoint_id == $id and .host_id == $host' causal-grant.json >/dev/null
[ "$(./ternalctl transport-identity --key-dir /work/ungranted-dir)" = "$ungranted_endpoint" ]
causal_offset=$(($(wc -c < callback.log) + 1))
causal_proxy="/fixture/bridge fly $server_id --key-dir /work/ungranted-dir --expected-id $ungranted_endpoint --relay-url $relay_url"
timeout 45 ssh -F /dev/null -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes -o GlobalKnownHostsFile=/dev/null -o HostKeyAlias=fixture -o UserKnownHostsFile=/work/known_hosts -o "ProxyCommand=$causal_proxy" -i /work/client-home/.ssh/id_ed25519 root@fixture 'printf same-endpoint-granted-ok' >causal.out 2>causal.err
tail -c +"$causal_offset" callback.log >causal-callback.log
grep -q "endpoint=$ungranted_endpoint forwarded_status=200" causal-callback.log
printf same-endpoint-granted-ok >causal-expected.out
cmp causal.out causal-expected.out
echo relay-same-endpoint-denied-then-granted-pass >>result.log
if [ "$scenario" = k8s ]; then
  hold_for_chaos "$4" /work "$5" "$6"
fi
}
