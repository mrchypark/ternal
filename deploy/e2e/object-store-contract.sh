#!/bin/sh
set -eu
exec 3>&2

usage() { printf '%s\n' 'usage: object-store-contract.sh [--plan] s3|gcs|azure' '       object-store-contract.sh --check-fixture LOG seed|verify VERSION false|true' >&2; exit 2; }
fixture_passed() {
  [ -f "$1" ] && [ -r "$1" ] || return 1
  case "$2:$3:$4" in seed:v0.21.2:false|verify:v0.30.2:false|verify:v0.30.2:true) ;; *) return 1 ;; esac
  passes=$(grep -Ec '^--- PASS: TestRhizaUpgradeFixture \([0-9]+([.][0-9]+)?s\)$' "$1" || true)
  [ "$passes" = 1 ] || return 1
  if grep -Eq '^--- (SKIP|FAIL): TestRhizaUpgradeFixture([ /]|$)|no tests to run' "$1"; then return 1; fi
  sentinel=$(sed -n 's/^[[:space:]]*rhiza_upgrade_test.go:[0-9][0-9]*: \(Ternal fixture .*\)$/\1/p' "$1")
  [ "$sentinel" = "Ternal fixture $2 passed: dependency=$3 Go=go1.27.4 cold=$4" ] || return 1
  grep -Fx PASS "$1" >/dev/null
}
if [ "${1-}" = --check-fixture ]; then
  [ "$#" -eq 5 ] || usage
  fixture_passed "$2" "$3" "$4" "$5"
  exit
fi
plan=0
if [ "${1-}" = --plan ]; then plan=1; shift; fi
[ "$#" -eq 1 ] || usage
provider=$1
engine=${TERNAL_CONTRACT_ENGINE:-docker}
case "$engine" in docker|apple) ;; *) usage ;; esac
case $(uname -m) in arm64|aarch64) arch=arm64 ;; x86_64|amd64) arch=amd64 ;; *) usage ;; esac
case "$provider:$arch" in
  s3:amd64) image=floci/floci@sha256:7ab87e9a83909072aceb33d7026f8127a5f5dd693a974e0d30a0474eafcf91b9; port=4566; hostport=56466 ;;
  s3:arm64) image=floci/floci@sha256:3df9677724e36251801f3828ea0bdcc2818afa96d8ec53f1741eaffdaeb990e1; port=4566; hostport=56466 ;;
  gcs:amd64) image=floci/floci-gcp@sha256:042c0c6d29b992691ea640bfce91554329d29004cfe4b68aa2093da23e06784f; port=4588; hostport=56488 ;;
  gcs:arm64) image=floci/floci-gcp@sha256:2799bd4688838420a8987d13383303714bc056eb013c27de9d1e98195390523f; port=4588; hostport=56488 ;;
  azure:amd64) image=floci/floci-az@sha256:10272631bd93144520cba0141c9e71beba72b6bccc1c5266a3a2cfdc164b2225; port=4577; hostport=56477 ;;
  azure:arm64) image=floci/floci-az@sha256:98afec5b0e41c58ebb7c4f17b876fac84f51b37bea7413064dd1d4f57cce9a30; port=4577; hostport=56477 ;;
  *) usage ;;
esac
if [ "$plan" -eq 1 ]; then
  printf 'provider=%s\nengine=%s\narch=%s\nimage=%s\nport=%s\n' "$provider" "$engine" "$arch" "$image" "$port"
  exit 0
fi

root=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd -P)
GO=${GO:-$(GOTOOLCHAIN=go1.27.4 go env GOROOT)/bin/go}
[ "$("$GO" version | cut -d ' ' -f 3)" = go1.27.4 ] || { printf '%s\n' 'Go 1.27.4 is required' >&2; exit 1; }
release_json=$(GOWORK=off "$GO" mod download -json github.com/mrchypark/rhiza@v0.30.2)
printf '%s\n' "$release_json" | jq -e \
  '.Path == "github.com/mrchypark/rhiza" and
   .Version == "v0.30.2" and
   .Sum == "h1:vJ6FpZ7HMDN9TRvqv7ctFdIopj3oEelQbLMCItcOhCQ=" and
   .GoModSum == "h1:USsyKNozfdR8dvhkyBMtndjy7zZKSfeBgzoouAvw5lY="' >/dev/null
modcache=$("$GO" env GOMODCACHE)
gocache=$("$GO" env GOCACHE)
owner="tc-$provider-$$-$(date +%s)"
name=$owner
proxy="$owner-proxy"
proxy_image=docker.io/library/caddy:2.11.9-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0
network=$owner
umask 077
work=$(mktemp -d "${TMPDIR:-/tmp}/ternal-provider-$provider.XXXXXX")
work=$(CDPATH='' cd -- "$work" && pwd -P)
mkdir "$work/home" "$work/tmp"
container_owned=0
container_absent_before=0
proxy_owned=0
proxy_absent_before=0
network_owned=0
network_attempted=0
network_absent_before=0
remove_work() {
  find "$work" -type l -exec rm -f {} +
  find "$work" -type f -exec rm -f {} +
  find "$work" -depth -type d -exec rmdir {} +
  [ ! -e "$work" ]
}
export_provider_diagnostics() {
  jq -sr '
    .[] | select(.Package == "github.com/mrchypark/ternal/internal/store" and
      .Test == "TestRhizaProviderContract/ternal-configured-before-ack-graceful-reopen-and-empty-cache-restore" and .Action == "output") |
    if (.Output | type) != "string" then error("invalid diagnostic Output type") else
      .Output | capture("^[ \\t]*rhiza_provider_contract_test\\.go:[0-9]+: (?<message>(?:standalone cold lifecycle:|publisher observer |publisher after cold Open outcome)[^\\r\\n]*)\\n?$")? | .message
    end
  ' "$1" > "$2"
}
cleanup() {
  original=$?
  trap - EXIT INT TERM HUP
  set +e
  failed=0
  if [ "$engine" = docker ]; then
    for resource in "$proxy" "$name"; do
      if [ "$resource" = "$proxy" ]; then owned=$proxy_owned; absent=$proxy_absent_before; role=proxy
      else owned=$container_owned; absent=$container_absent_before; role=emulator; fi
      ids=$(docker ps -aq --filter "name=^/$resource$") || failed=1
      if [ -n "$ids" ]; then
        label=$(docker inspect --format '{{index .Config.Labels "ternal.contract.owner"}}' "$resource")
        if [ "$label" = "$owner" ] && [ "$owned" -eq 1 ] && [ "$absent" -eq 1 ]; then
          docker inspect --format '{{json .State}}' "$resource" > "$work/$role-state.log" || failed=1
          docker inspect --format '{{json .NetworkSettings.Ports}}' "$resource" > "$work/$role-ports.log" || failed=1
          docker inspect --format '{{json .Mounts}}' "$resource" > "$work/$role-mounts.log" || failed=1
          docker inspect --format '{{json .HostConfig.Tmpfs}}' "$resource" > "$work/$role-tmpfs.log" || failed=1
          docker logs "$resource" > "$work/$role.log" 2>&1 || failed=1
          docker rm --force "$resource" >/dev/null || failed=1
        else failed=1; fi
      fi
      ids=$(docker ps -aq --filter "name=^/$resource$") || failed=1
      [ -z "$ids" ] || failed=1
    done
    ids=$(docker network ls -q --filter "name=^$network$") || failed=1
    if [ -n "$ids" ]; then
      label=$(docker network inspect --format '{{index .Labels "ternal.contract.owner"}}' "$network")
      if [ "$label" = "$owner" ] && [ "$network_owned" -eq 1 ] && [ "$network_absent_before" -eq 1 ]; then docker network rm "$network" >/dev/null || failed=1; else failed=1; fi
    fi
    ids=$(docker network ls -q --filter "name=^$network$") || failed=1
    [ -z "$ids" ] || failed=1
  else
    all=$(container list --all --format json) || failed=1
    count=$(printf '%s' "$all" | jq --arg n "$name" '[.[]|select(.configuration.id==$n)]|length')
    if [ "$count" = 1 ]; then
      label=$(printf '%s' "$all" | jq -r --arg n "$name" '.[]|select(.configuration.id==$n)|.configuration.labels["ternal.contract.owner"]')
      state=$(printf '%s' "$all" | jq -r --arg n "$name" '.[]|select(.configuration.id==$n)|.status.state')
      if [ "$label" = "$owner" ] && [ "$container_owned" -eq 1 ]; then
        if [ "$original" -ne 0 ]; then container logs "$name" > "$work/emulator.log" 2>&1; fi
        if [ "$state" = running ]; then container stop --time 10 "$name" >/dev/null || failed=1; fi
        container delete "$name" >/dev/null || failed=1
      else failed=1; fi
    elif [ "$count" != 0 ]; then failed=1; fi
    all=$(container list --all --format json) || failed=1
    printf '%s' "$all" | jq -e --arg n "$name" '[.[]|select(.configuration.id==$n)]|length==0' >/dev/null || failed=1
    all=$(container network list --format json) || failed=1
    count=$(printf '%s' "$all" | jq --arg n "$network" '[.[]|select(.id==$n)]|length')
    if [ "$count" = 1 ]; then
      meta=$(container network inspect "$network") || failed=1
      label=$(printf '%s' "$meta" | jq -r '.[0].configuration.labels["ternal.contract.owner"]')
      if [ "$label" = "$owner" ] && [ "$network_attempted" -eq 1 ] && [ "$network_absent_before" -eq 1 ]; then
        container network delete "$network" >/dev/null || failed=1
      else failed=1; fi
    elif [ "$count" != 0 ]; then failed=1; fi
    all=$(container network list --format json) || failed=1
    printf '%s' "$all" | jq -e --arg n "$network" '[.[]|select(.id==$n)]|length==0' >/dev/null || failed=1
  fi
  diagnostics=$(mktemp -d "${TMPDIR:-/tmp}/ternal-provider-diagnostics-$provider.XXXXXX") || { remove_work; [ "$original" -eq 0 ] || exit "$original"; exit 1; }
  collector_failed=0
  for suite in normal race; do
    [ -f "$work/$suite.jsonl" ] || continue
    if ! export_provider_diagnostics "$work/$suite.jsonl" "$diagnostics/$suite-publisher.log" 2> "$work/$suite-export.stderr"; then
      collector_failed=1
      printf 'Sanitized provider log extraction failed: suite=%s\n' "$suite" >&3
    fi
    jq -sr '.[] | select(.Package == "github.com/mrchypark/ternal/internal/store" and (.Action == "fail" or .Action == "skip")) |
      select((.Test // "TestRhizaProviderContract") | test("^TestRhizaProviderContract(/[A-Za-z0-9_-]+)*$")) |
      "action=\(.Action) test=\(.Test // "TestRhizaProviderContract")"' "$work/$suite.jsonl" > "$diagnostics/$suite-outcomes.log" 2> "$work/$suite-outcomes.stderr" || collector_failed=1
  done
  # Preserve bounded structural/build summaries, never raw Go JSON or SDK logs.
  for file in emulator-state.log emulator-ports.log emulator-mounts.log emulator-tmpfs.log proxy-state.log proxy-ports.log proxy-mounts.log proxy-tmpfs.log old-build.txt new-build.txt; do
    [ -f "$work/$file" ] || continue
    tail -c 262144 "$work/$file" > "$diagnostics/$file" || collector_failed=1
  done
  # All files are generated under this private directory; never delete a caller path.
  remove_work || { failed=1; printf 'Temporary cleanup incomplete: %s\n' "$work" >&3; }
  printf 'owner=%s\ncontainer=%s\nnetwork=%s\nimage=%s\noriginal_exit=%s\ncleanup_failed=%s\ncollector_failed=%s\n' "$owner" "$name" "$network" "$image" "$original" "$failed" "$collector_failed" > "$diagnostics/run.txt" || collector_failed=1
  if [ "$engine" = docker ]; then printf 'proxy=%s\nproxy_image=%s\n' "$proxy" "$proxy_image" >> "$diagnostics/run.txt" || collector_failed=1; fi
  printf 'Provider diagnostics retained: %s\n' "$diagnostics" >&3
  if [ -n "${GITHUB_OUTPUT:-}" ]; then printf 'diagnostics_path=%s\n' "$diagnostics" >> "$GITHUB_OUTPUT" || collector_failed=1; fi
  [ "$original" -eq 0 ] || exit "$original"
  [ "$failed" -eq 0 ] && [ "$collector_failed" -eq 0 ] || exit 1
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

if [ "$engine" = docker ]; then
  ids=$(docker ps -aq --filter "name=^/$name$")
  [ -z "$ids" ]
  container_absent_before=1
  ids=$(docker ps -aq --filter "name=^/$proxy$")
  [ -z "$ids" ]
  proxy_absent_before=1
  ids=$(docker network ls -q --filter "name=^$network$")
  [ -z "$ids" ]
  network_absent_before=1
  network_owned=1
  docker network create --internal --label "ternal.contract.owner=$owner" "$network" >/dev/null
  container_owned=1
  docker run --detach --name "$name" --network "$network" --platform "linux/$arch" \
    --user 1001:0 --cap-drop ALL --label "ternal.contract.owner=$owner" \
    --env HTTP_PROXY= --env HTTPS_PROXY= --env ALL_PROXY= \
    --env http_proxy= --env https_proxy= --env all_proxy= --env 'NO_PROXY=*' --env 'no_proxy=*' \
    "$image" > "$work/container-id"
  running=$(docker inspect --format '{{.State.Running}}' "$name")
  [ "$running" = true ]
  emulator_ip=$(docker inspect --format "{{(index .NetworkSettings.Networks \"$network\").IPAddress}}" "$name")
  jq -en --arg ip "$emulator_ip" '
    ($ip | test("[^0-9.]") | not) and
    ($ip | split(".") | length == 4 and all(.[]; test("^[0-9]{1,3}$") and tonumber <= 255)) and
    ($ip | split(".") | map(tonumber) | .[0] == 10 or (.[0] == 172 and .[1] >= 16 and .[1] <= 31) or (.[0] == 192 and .[1] == 168))' >/dev/null
  cat > "$work/Caddyfile" <<EOF
{
  admin off
  auto_https off
  persist_config off
}
http://:8080 {
  log {
    output discard
  }
  reverse_proxy http://$emulator_ip:$port {
    transport http {
      compression off
    }
  }
}
EOF
  chmod 0444 "$work/Caddyfile"
  # An internal-only emulator cannot publish a host port; expose only this fixed HTTP hop.
  proxy_owned=1
  docker run --detach --name "$proxy" --network bridge --platform "linux/$arch" \
    --user 1001:0 --cap-drop ALL --security-opt no-new-privileges --read-only \
    --label "ternal.contract.owner=$owner" --publish 127.0.0.1::8080 \
    --env HTTP_PROXY= --env HTTPS_PROXY= --env ALL_PROXY= \
    --env http_proxy= --env https_proxy= --env all_proxy= --env 'NO_PROXY=*' --env 'no_proxy=*' \
    --tmpfs /data:rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700 \
    --tmpfs /config:rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700 \
    --tmpfs /tmp:rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700 \
    --mount "type=bind,src=$work/Caddyfile,dst=/etc/caddy/Caddyfile,readonly" \
    --entrypoint /usr/bin/caddy "$proxy_image" run --config /etc/caddy/Caddyfile --adapter caddyfile > "$work/proxy-id"
  docker network connect "$network" "$proxy"
  running=$(docker inspect --format '{{.State.Running}}' "$proxy")
  [ "$running" = true ]
  mounts=$(docker inspect --format '{{json .Mounts}}' "$proxy")
  printf '%s\n' "$mounts" | jq -e --arg config "$work/Caddyfile" '
    all(.[]; .Type != "volume") and
    any(.[]; .Source == $config and .Destination == "/etc/caddy/Caddyfile" and .Type == "bind" and .RW == false)' >/dev/null
  tmpfs=$(docker inspect --format '{{json .HostConfig.Tmpfs}}' "$proxy")
  printf '%s\n' "$tmpfs" | jq -e '. == {
    "/data": "rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700",
    "/config": "rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700",
    "/tmp": "rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700"
  }' >/dev/null
  mapping=$(docker port "$proxy" 8080/tcp)
  case "$mapping" in 127.0.0.1:*) hostport=${mapping#127.0.0.1:} ;; *) exit 1 ;; esac
  case "$hostport" in ''|*[!0-9]*) exit 1 ;; esac
  [ "$hostport" -ge 1 ] && [ "$hostport" -le 65535 ]
else
  all=$(container network list --format json)
  printf '%s' "$all" | jq -e --arg n "$network" '[.[]|select(.id==$n)]|length==0' >/dev/null
  network_absent_before=1
  network_attempted=1
  container network create --internal --label "ternal.contract.owner=$owner" "$network" >/dev/null
  network_owned=1
  container_owned=1
  container run --detach --name "$name" --network "$network" --memory 1G --cpus 2 \
    --user 1001:0 --cap-drop ALL --no-dns --label "ternal.contract.owner=$owner" \
    --publish "127.0.0.1:$hostport:$port" "docker.io/$image" > "$work/container-id"
fi
case "$hostport" in ''|*[!0-9]*) exit 1 ;; esac
endpoint="http://127.0.0.1:$hostport"
bucket="ternal-contract-$owner"
attempt=0
while [ "$attempt" -lt 30 ]; do
  if curl --noproxy '*' --fail --silent --show-error --max-time 2 "$endpoint/health" > "$work/health.json" 2>/dev/null; then break; fi
  attempt=$((attempt + 1))
  sleep 1
done
curl --noproxy '*' --fail --silent --show-error --max-time 2 "$endpoint/health" > "$work/health.json"
case "$provider" in
  s3) curl --noproxy '*' --fail --silent --show-error --max-time 5 -X PUT "$endpoint/$bucket" > "$work/provision.json" ;;
  gcs) curl --noproxy '*' --fail --silent --show-error --max-time 5 -H 'Content-Type: application/json' --data "{\"name\":\"$bucket\"}" "$endpoint/storage/v1/b?project=ternal-contract" > "$work/provision.json" ;;
  azure) curl --noproxy '*' --fail --silent --show-error --max-time 5 -X PUT -H 'x-ms-version: 2023-11-03' "$endpoint/devstoreaccount1/$bucket?restype=container" > "$work/provision.json" ;;
esac

go_env() {
  env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" GOMODCACHE="$modcache" GOCACHE="$gocache" \
    GOTOOLCHAIN=local GOWORK=off AWS_EC2_METADATA_DISABLED=true "$@"
}
test_env() {
  go_env env TERNAL_TEST_PROVIDER="$provider" TERNAL_TEST_ENDPOINT="$endpoint" TERNAL_TEST_BUCKET="$bucket" \
    TERNAL_TEST_AZURE_STORAGE_ACCOUNT_KEY='dGVzdC1lbXVsYXRvci1vbmx5LWtleS0wMTIzNDU2Nzg5MDE=' "$@"
}
cd "$root"
for race in normal race; do
  if [ "$race" = race ]; then set -- -race; else set --; fi
  test_env "$GO" test -mod=readonly "$@" -count=1 -timeout=10m -json -run '^TestRhizaProviderContract$' ./internal/store > "$work/$race.jsonl" 2> "$work/$race.stderr"
  jq -se 'any(.[]; .Test=="TestRhizaProviderContract" and .Action=="pass") and (all(.[]; .Action!="skip"))' "$work/$race.jsonl" >/dev/null
  printf 'provider=%s suite=%s PASS\n' "$provider" "$race"
done

baseline=441415a8b1b6911afb5e405ae3f8611e5b98c5ab
mkdir "$work/old"
git archive --format=tar --output="$work/baseline.tar" "$baseline"
tar -xf "$work/baseline.tar" -C "$work/old"
cp internal/store/rhiza_provider_contract_test.go internal/store/rhiza_upgrade_test.go "$work/old/internal/store/"
(cd "$work/old"; go_env "$GO" test -mod=readonly -c -o "$work/old.test" ./internal/store)
go_env "$GO" test -mod=readonly -c -o "$work/new.test" ./internal/store
go_env "$GO" version -m "$work/old.test" > "$work/old-build.txt"
go_env "$GO" version -m "$work/new.test" > "$work/new-build.txt"
grep -F 'go1.27.4' "$work/old-build.txt" "$work/new-build.txt"
grep -Fx "$(printf '\tdep\tgithub.com/mrchypark/rhiza\tv0.21.2\th1:q1bAEo2pHpm7dBpSEGWZ4VjbQk++dtB62sB8BKu7dn0=')" "$work/old-build.txt"
grep -Fx "$(printf '\tdep\tgithub.com/mrchypark/rhiza\tv0.30.2\th1:vJ6FpZ7HMDN9TRvqv7ctFdIopj3oEelQbLMCItcOhCQ=')" "$work/new-build.txt"
for mode in warm cold; do
  mkdir "$work/$mode"
  prefix="upgrade/$owner/$mode"
  test_env env TERNAL_UPGRADE_PHASE=seed TERNAL_UPGRADE_EXPECTED_VERSION=v0.21.2 TERNAL_UPGRADE_ROOT="$work/$mode" TERNAL_UPGRADE_PREFIX="$prefix" \
    "$work/old.test" -test.v -test.timeout=4m -test.run '^TestRhizaUpgradeFixture$' > "$work/$mode-old.log" 2>&1
  fixture_passed "$work/$mode-old.log" seed v0.21.2 false
  cold=0
  [ "$mode" != cold ] || cold=1
  test_env env TERNAL_UPGRADE_PHASE=verify TERNAL_UPGRADE_EXPECTED_VERSION=v0.30.2 TERNAL_UPGRADE_ROOT="$work/$mode" TERNAL_UPGRADE_PREFIX="$prefix" TERNAL_UPGRADE_COLD="$cold" \
    "$work/new.test" -test.v -test.timeout=4m -test.run '^TestRhizaUpgradeFixture$' > "$work/$mode-new.log" 2>&1
  cold_bool=false
  [ "$cold" -ne 1 ] || cold_bool=true
  fixture_passed "$work/$mode-new.log" verify v0.30.2 "$cold_bool"
  printf 'provider=%s upgrade=v0.21.2-to-v0.30.2 mode=%s PASS\n' "$provider" "$mode"
done
