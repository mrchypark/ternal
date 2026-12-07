#!/bin/sh
set -eu
case $(basename "$0") in
  go|old.test|new.test)
    if [ -z "${CONTRACT_MOCK_DIR:-}" ]; then CONTRACT_MOCK_DIR=${GOMODCACHE%/cache}; fi
    if [ -z "${CONTRACT_MOCK_CASE:-}" ]; then IFS= read -r CONTRACT_MOCK_CASE < "$CONTRACT_MOCK_DIR/scenario"; fi
    ;;
esac
case $(basename "$0") in
  go)
    case "$1:${2-}" in
      version:) printf '%s\n' 'go version go1.27.4 mock' ;;
      version:-m)
        printf '%s: go1.27.4\n' "$3"
        case $(basename "$3") in
          old.test) printf '\tdep\tgithub.com/mrchypark/rhiza\tv0.21.2\th1:q1bAEo2pHpm7dBpSEGWZ4VjbQk++dtB62sB8BKu7dn0=\n' ;;
          new.test) printf '\tdep\tgithub.com/mrchypark/rhiza\tv0.30.0\th1:vmf8B9LqclLRC3HXr+Ktxp2vqYfWlYCU7OD45VJMB+I=\n' ;;
          *) exit 64 ;;
        esac
        ;;
      env:GOMODCACHE|env:GOCACHE) printf '%s\n' "$CONTRACT_MOCK_DIR/cache" ;;
      mod:download)
        [ "${3-}" = -json ] && [ "${4-}" = github.com/mrchypark/rhiza@v0.30.0 ] || exit 64
        printf '%s\n' '{"Path":"github.com/mrchypark/rhiza","Version":"v0.30.0","Sum":"h1:vmf8B9LqclLRC3HXr+Ktxp2vqYfWlYCU7OD45VJMB+I=","GoModSum":"h1:USsyKNozfdR8dvhkyBMtndjy7zZKSfeBgzoouAvw5lY="}'
        exit 0
        ;;
      test:*)
        output=''
        previous=''
        for argument do
          if [ "$previous" = -o ]; then output=$argument; fi
          previous=$argument
        done
        if [ -n "$output" ]; then ln -s "$0" "$output"
        else
          [ "$TERNAL_TEST_ENDPOINT" = http://127.0.0.1:56789 ]
          printf '%s\n' "$TERNAL_TEST_ENDPOINT" >> "$CONTRACT_MOCK_DIR/sdk-endpoints"
          jq -nc --arg p github.com/mrchypark/ternal/internal/store --arg t TestRhizaProviderContract/ternal-configured-before-ack-graceful-reopen-and-empty-cache-restore '
            {Package:$p,Test:$t,Action:"output",Output:"    rhiza_provider_contract_test.go:99: standalone cold lifecycle: close_ok=true open_ok=true\n"},
            {Package:$p,Test:$t,Action:"output",Output:"    rhiza_provider_contract_test.go:99: publisher observer first: purpose=publisher owner_hash=1234\n"},
            {Package:$p,Test:$t,Action:"output",Output:"    rhiza_provider_contract_test.go:99: publisher after cold Open outcome (read-only, not a readiness gate): {Status:absent}\n"},
            {Package:"wrong-package",Test:$t,Action:"output",Output:"    rhiza_provider_contract_test.go:99: publisher observer PRIVATE-OWNER-TOKEN-CAPABILITY\n"},
            {Package:$p,Test:"TestOther",Action:"output",Output:"    rhiza_provider_contract_test.go:99: publisher observer PRIVATE-OWNER-TOKEN-CAPABILITY\n"},
            {Package:$p,Test:$t,Action:"output",Output:"    other_test.go:99: publisher observer PRIVATE-OWNER-TOKEN-CAPABILITY\n"},
            {Package:$p,Test:$t,Action:"output",Output:"    rhiza_provider_contract_test.go:99: raw claim PRIVATE-OWNER-TOKEN-CAPABILITY\n"},
            {Package:$p,Test:$t,Action:"output",Output:"    rhiza_provider_contract_test.go:99: publisher observer first: purpose=publisher\nPRIVATE-OWNER-TOKEN-CAPABILITY\n"}'
          case "$CONTRACT_MOCK_CASE" in
            sdk-failure) printf '%s\n' '{"Package":"github.com/mrchypark/ternal/internal/store","Test":"TestRhizaProviderContract","Action":"fail"}'; exit 37 ;;
            diagnostic-malformed-json) printf '%s\n' '{'; exit 37 ;;
            diagnostic-output-format) printf '%s\n' '{"Package":"github.com/mrchypark/ternal/internal/store","Test":"TestRhizaProviderContract/ternal-configured-before-ack-graceful-reopen-and-empty-cache-restore","Action":"output","Output":7}' ;;
          esac
          printf '%s\n' '{"Test":"TestRhizaProviderContract","Action":"pass"}'
        fi
        ;;
      *) exit 64 ;;
    esac
    exit 0
    ;;
  old.test|new.test)
    case "$(basename "$0"):$TERNAL_UPGRADE_PHASE:$TERNAL_UPGRADE_EXPECTED_VERSION" in
      old.test:seed:v0.21.2|new.test:verify:v0.30.0) ;;
      *) exit 64 ;;
    esac
    cold=false
    [ "${TERNAL_UPGRADE_COLD:-0}" != 1 ] || cold=true
    printf '%s\n' '=== RUN   TestRhizaUpgradeFixture' \
      "    rhiza_upgrade_test.go:99: Ternal fixture $TERNAL_UPGRADE_PHASE passed: dependency=$TERNAL_UPGRADE_EXPECTED_VERSION Go=go1.27.4 cold=$cold" \
      '--- PASS: TestRhizaUpgradeFixture (0.01s)' PASS
    exit 0
    ;;
  git)
    [ "$1" = archive ] && [ "$2" = --format=tar ] && [ "$4" = 441415a8b1b6911afb5e405ae3f8611e5b98c5ab ]
    mkdir -p "$CONTRACT_MOCK_DIR/archive/internal/store"
    tar -cf "${3#--output=}" -C "$CONTRACT_MOCK_DIR/archive" internal
    exit 0
    ;;
  curl)
    printf '%s\n' "$*" >> "$CONTRACT_MOCK_DIR/curl-calls"
    [ "$1" = --noproxy ] && [ "$2" = '*' ]
    for argument do
      case "$argument" in http://*) case "$argument" in http://127.0.0.1:56789/*) ;; *) exit 64 ;; esac ;; esac
    done
    printf '%s\n' '{}'
    exit 0
    ;;
  docker)
    printf '%s\n' "$*" >> "$CONTRACT_MOCK_DIR/calls"
    case "$1:${2-}" in
      ps:-aq)
        name=${4#name=^/}; name=${name%\$}
        if [ "$CONTRACT_MOCK_CASE" = foreign ] && [ "${name%-proxy}" != "$name" ] && [ ! -f "$CONTRACT_MOCK_DIR/$name.json" ]; then
          jq -n --arg name "$name" '{name:$name,owner:"foreign-owner"}' > "$CONTRACT_MOCK_DIR/$name.json"
        fi
        if [ -f "$CONTRACT_MOCK_DIR/$name.json" ]; then printf '%s\n' "$name"; fi
        ;;
      network:ls)
        if [ "$CONTRACT_MOCK_CASE" = foreign-network ] && [ ! -f "$CONTRACT_MOCK_DIR/network.json" ]; then
          name=${5#name=^}; name=${name%\$}
          jq -n --arg name "$name" '{name:$name,owner:"foreign-owner"}' > "$CONTRACT_MOCK_DIR/network.json"
        fi
        if [ -f "$CONTRACT_MOCK_DIR/network.json" ]; then jq -r '.name' "$CONTRACT_MOCK_DIR/network.json"; fi
        ;;
      network:create)
        [ "$3" = --internal ] && [ "$4" = --label ]
        jq -n --arg name "$6" --arg owner "${5#ternal.contract.owner=}" '{name:$name,owner:$owner}' > "$CONTRACT_MOCK_DIR/network.json"
        [ "$CONTRACT_MOCK_CASE" != network-create-error ] || exit 17
        ;;
      network:connect)
        [ "$(jq -r '.name' "$CONTRACT_MOCK_DIR/network.json")" = "$3" ]
        [ -f "$CONTRACT_MOCK_DIR/$4.json" ]
        [ "$CONTRACT_MOCK_CASE" != connect-error ] || exit 23
        ;;
      network:inspect) jq -r '.owner' "$CONTRACT_MOCK_DIR/network.json" ;;
      network:rm)
        [ "$3" != bridge ]
        [ -z "$(find "$CONTRACT_MOCK_DIR" -maxdepth 1 -name 'tc-*.json' -type f -print)" ] || exit 32
        [ "$(jq -r '.name' "$CONTRACT_MOCK_DIR/network.json")" = "$3" ]
        unlink "$CONTRACT_MOCK_DIR/network.json"
        ;;
      run:*)
        shift
        name=''; network=''; label=''; publish=''; tmpfs=''; mount=''; readonly=0; user=''; caps=''; security=''; entrypoint=''; direct_env=''
        while [ "$#" -gt 0 ]; do
          case "$1" in
            --detach) shift ;;
            --read-only) readonly=1; shift ;;
            --name) name=$2; shift 2 ;;
            --network) network=$2; shift 2 ;;
            --label) label=$2; shift 2 ;;
            --publish) publish=$2; shift 2 ;;
            --tmpfs) tmpfs="$tmpfs $2"; shift 2 ;;
            --mount) mount=$2; shift 2 ;;
            --user) user=$2; shift 2 ;;
            --cap-drop) caps=$2; shift 2 ;;
            --security-opt) security=$2; shift 2 ;;
            --entrypoint) entrypoint=$2; shift 2 ;;
            --env) direct_env="$direct_env $2"; shift 2 ;;
            --platform) case "$2" in linux/amd64|linux/arm64) ;; *) exit 64 ;; esac; shift 2 ;;
            *) image=$1; shift; break ;;
          esac
        done
        [ "$user" = 1001:0 ] && [ "$caps" = ALL ]
        for setting in HTTP_PROXY= HTTPS_PROXY= ALL_PROXY= http_proxy= https_proxy= all_proxy= 'NO_PROXY=*' 'no_proxy=*'; do
          case "$direct_env " in *" $setting "*) ;; *) exit 64 ;; esac
        done
        owner=${label#ternal.contract.owner=}
        running=true
        mounts='[]'
        tmpfs_config='{}'
        case "$name" in
          *-proxy)
            role=proxy
            [ "$network" = bridge ] && [ "$publish" = 127.0.0.1::8080 ] && [ "$readonly" -eq 1 ] && [ "$security" = no-new-privileges ]
            [ "$entrypoint" = /usr/bin/caddy ]
            [ "$image" = docker.io/library/caddy:2.11.9-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0 ]
            for directory in data config tmp; do
              case "$tmpfs " in *" /$directory:rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700 "*) ;; *) exit 64 ;; esac
            done
            config=${mount#type=bind,src=}; config=${config%,dst=/etc/caddy/Caddyfile,readonly}
            [ -n "$(find "$config" -prune -type f -perm 0444 -print)" ]
            cp "$config" "$CONTRACT_MOCK_DIR/Caddyfile"
            mounts=$(jq -cn --arg source "$config" '[{Type:"bind",Source:$source,Destination:"/etc/caddy/Caddyfile",RW:false}]')
            tmpfs_config='{"/data":"rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700","/config":"rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700","/tmp":"rw,noexec,nosuid,size=1m,uid=1001,gid=0,mode=0700"}'
            case "$CONTRACT_MOCK_CASE" in
              tmpfs-missing) tmpfs_config=$(printf '%s\n' "$tmpfs_config" | jq -c 'del(."/data")') ;;
              tmpfs-size) tmpfs_config=$(printf '%s\n' "$tmpfs_config" | jq -c '."/config" = "rw,noexec,nosuid,size=64m,uid=1001,gid=0,mode=0700"') ;;
              tmpfs-permissions) tmpfs_config=$(printf '%s\n' "$tmpfs_config" | jq -c '."/tmp" = "rw,noexec,nosuid,size=1m,uid=0,gid=0,mode=0777"') ;;
              legacy-mounts-tmpfs)
                mounts=$(printf '%s\n' "$mounts" | jq -c '. + [{Type:"tmpfs",Destination:"/data"},{Type:"tmpfs",Destination:"/config"},{Type:"tmpfs",Destination:"/tmp"}]')
                tmpfs_config='{}'
                ;;
            esac
            if [ "$CONTRACT_MOCK_CASE" = anonymous-volume ]; then mounts='[{"Type":"volume","Destination":"/data"}]'; fi
            [ "$CONTRACT_MOCK_CASE" != proxy-exited ] || running=false
            ;;
          *)
            role=emulator
            [ "$network" = "$owner" ] && [ -z "$publish" ]
            case "$image" in floci/floci*@sha256:*) ;; *) exit 64 ;; esac
            [ "$CONTRACT_MOCK_CASE" != emulator-exited ] || running=false
            ;;
        esac
        jq -n --arg name "$name" --arg owner "$owner" --argjson running "$running" --argjson mounts "$mounts" --argjson tmpfs "$tmpfs_config" \
          '{name:$name,owner:$owner,state:{Running:$running,ExitCode:0},ports:{"8080/tcp":[{HostIp:"127.0.0.1",HostPort:"56789"}]},Mounts:$mounts,HostConfig:{Tmpfs:$tmpfs}}' > "$CONTRACT_MOCK_DIR/$name.json"
        case "$role:$CONTRACT_MOCK_CASE" in emulator:emulator-create-error) exit 17 ;; proxy:proxy-create-error) exit 19 ;; esac
        printf '%s\n' "$name"
        ;;
      inspect:--format)
        file="$CONTRACT_MOCK_DIR/$4.json"
        case "$3" in
          *'.Config.Labels'*) jq -r '.owner' "$file" ;;
          '{{.State.Running}}') jq -r '.state.Running' "$file" ;;
          *'.IPAddress}}') if [ "$CONTRACT_MOCK_CASE" = invalid-ip ]; then printf '%s\n' '172.19.0.2' 'unexpected'; else printf '%s\n' '172.19.0.2'; fi ;;
          '{{json .State}}') jq '.state' "$file" ;;
          '{{json .NetworkSettings.Ports}}') jq '.ports' "$file" ;;
          '{{json .Mounts}}') jq '.Mounts' "$file" ;;
          '{{json .HostConfig.Tmpfs}}')
            if [ "$CONTRACT_MOCK_CASE" = tmpfs-query-error ] && [ "${4%-proxy}" != "$4" ]; then exit 41; fi
            jq '.HostConfig.Tmpfs' "$file"
            ;;
          *) exit 64 ;;
        esac
        ;;
      port:*)
        [ "${2%-proxy}" != "$2" ] && [ "$3" = 8080/tcp ]
        case "$CONTRACT_MOCK_CASE" in missing-mapping) ;; external-mapping) printf '%s\n' 0.0.0.0:56789 ;; port-error) exit 29 ;; *) printf '%s\n' 127.0.0.1:56789 ;; esac
        ;;
      logs:*) printf '%s\n' 'mock startup diagnostic' ;;
      rm:--force)
        if [ "$CONTRACT_MOCK_CASE" = cleanup-error ] && [ "${3%-proxy}" != "$3" ]; then exit 31; fi
        [ "$(jq -r '.owner' "$CONTRACT_MOCK_DIR/$3.json")" != foreign-owner ]
        unlink "$CONTRACT_MOCK_DIR/$3.json"
        ;;
      *) exit 64 ;;
    esac
    exit 0
    ;;
  container)
    printf '%s\n' "$*" >> "$CONTRACT_MOCK_DIR/calls"
    case "$1:${2-}" in
      list:*) printf '%s\n' '[]' ;;
      network:list)
        if [ -f "$CONTRACT_MOCK_DIR/network.json" ]; then jq -s '.' "$CONTRACT_MOCK_DIR/network.json"; else printf '%s\n' '[]'; fi
        ;;
      network:create)
        shift 2
        label=''
        name=''
        while [ "$#" -gt 0 ]; do
          if [ "$1" = --label ]; then shift; label=$1; fi
          name=$1
          shift
        done
        case "$CONTRACT_MOCK_CASE" in
          owned) owner=${label#ternal.contract.owner=} ;;
          unknown) owner=foreign-owner ;;
          absent) exit 17 ;;
          *) exit 64 ;;
        esac
        jq -n --arg n "$name" --arg o "$owner" '{id:$n,configuration:{name:$n,labels:{"ternal.contract.owner":$o}}}' > "$CONTRACT_MOCK_DIR/network.json"
        exit 17
        ;;
      network:inspect)
        jq -e --arg n "$3" '.id==$n' "$CONTRACT_MOCK_DIR/network.json" >/dev/null
        jq -s '.' "$CONTRACT_MOCK_DIR/network.json"
        ;;
      network:delete)
        jq -e --arg n "$3" '.id==$n' "$CONTRACT_MOCK_DIR/network.json" >/dev/null
        rm -f "$CONTRACT_MOCK_DIR/network.json"
        ;;
      *) exit 64 ;;
    esac
    exit 0
    ;;
esac
root=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd -P)
runner=$root/deploy/e2e/object-store-contract.sh
for provider in s3 gcs azure; do
  plan=$(sh "$runner" --plan "$provider")
  printf '%s\n' "$plan" | grep -Fx "provider=$provider" >/dev/null
  printf '%s\n' "$plan" | grep -E '^image=floci/floci(-gcp|-az)?@sha256:[0-9a-f]{64}$' >/dev/null
done
for provider in '' filesystem remote; do
  if sh "$runner" --plan "$provider" >/dev/null 2>&1; then exit 1; fi
done
if TERNAL_CONTRACT_ENGINE=unknown sh "$runner" --plan s3 >/dev/null 2>&1; then exit 1; fi
printf '%s\n' 'provider plan validation PASS'

umask 077
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ternal-contract-gates.XXXXXX")
tmp=$(CDPATH='' cd -- "$tmp" && pwd -P)
cleanup() {
  original=$?
  trap - EXIT INT TERM HUP
  if [ "$original" -ne 0 ]; then printf 'Gate diagnostics retained: %s\n' "$tmp" >&2; exit "$original"; fi
  find "$tmp" -type l -exec rm -f {} +
  find "$tmp" -type f -exec rm -f {} +
  find "$tmp" -depth -type d -exec rmdir {} +
  [ ! -e "$tmp" ]
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

write_valid_log() {
  printf '%s\n' '=== RUN   TestRhizaUpgradeFixture' \
    "    rhiza_upgrade_test.go:99: Ternal fixture $2 passed: dependency=$3 Go=go1.27.4 cold=$4" \
    '--- PASS: TestRhizaUpgradeFixture (0.01s)' PASS > "$1"
}
for spec in seed:v0.21.2:false verify:v0.30.0:false verify:v0.30.0:true; do
  phase=${spec%%:*}
  rest=${spec#*:}
  version=${rest%%:*}
  cold=${rest#*:}
  write_valid_log "$tmp/valid.log" "$phase" "$version" "$cold"
  sh "$runner" --check-fixture "$tmp/valid.log" "$phase" "$version" "$cold"
done
printf '' > "$tmp/empty.log"
printf '%s\n' 'testing: warning: no tests to run' PASS > "$tmp/no-test.log"
printf '%s\n' '=== RUN   TestRhizaUpgradeFixture' '--- SKIP: TestRhizaUpgradeFixture (0.00s)' PASS > "$tmp/skip.log"
write_valid_log "$tmp/wrong-phase.log" verify v0.21.2 false
write_valid_log "$tmp/wrong-version.log" seed v0.29.0 false
write_valid_log "$tmp/wrong-cold.log" seed v0.21.2 true
printf '%s\n' '    rhiza_upgrade_test.go:99: Ternal fixture seed passed: dependency=v0.21.2 Go=go1.27.4 cold=false' '--- PASS: TestOtherFixture (0.01s)' PASS > "$tmp/wrong-name.log"
for invalid in empty no-test skip wrong-phase wrong-version wrong-cold wrong-name; do
  if sh "$runner" --check-fixture "$tmp/$invalid.log" seed v0.21.2 false; then printf 'invalid fixture accepted: %s\n' "$invalid" >&2; exit 1; fi
done
write_valid_log "$tmp/stale-version.log" verify v0.29.0 false
if sh "$runner" --check-fixture "$tmp/stale-version.log" verify v0.30.0 false; then printf '%s\n' 'stale dependency version accepted' >&2; exit 1; fi
printf '%s\n' 'upgrade fixture pass/skip/sentinel gates PASS'

mkdir "$tmp/bin"
ln -s "$root/deploy/e2e/object-store-contract.test.sh" "$tmp/bin/go"
ln -s "$root/deploy/e2e/object-store-contract.test.sh" "$tmp/bin/container"
for scenario in owned unknown absent; do
  directory="$tmp/$scenario"
  mkdir "$directory" "$directory/tmp" "$directory/cache"
  status=0
  CONTRACT_MOCK_DIR="$directory" CONTRACT_MOCK_CASE="$scenario" PATH="$tmp/bin:$PATH" \
    GO="$tmp/bin/go" TMPDIR="$directory/tmp" TERNAL_CONTRACT_ENGINE=apple GITHUB_OUTPUT="$directory/github-output" \
    sh "$runner" s3 > "$directory/output.log" 2>&1 || status=$?
  [ "$status" -eq 17 ]
  diagnostics=$(sed -n 's/^diagnostics_path=//p' "$directory/github-output")
  [ -f "$diagnostics/run.txt" ]
  grep -F 'network create ' "$directory/calls" >/dev/null
  grep -F 'network list ' "$directory/calls" >/dev/null
  case "$scenario" in
    owned)
      [ ! -e "$directory/network.json" ]
      grep -F 'network delete ' "$directory/calls" >/dev/null
      grep -Fx 'cleanup_failed=0' "$diagnostics/run.txt" >/dev/null
      ;;
    unknown)
      [ -f "$directory/network.json" ]
      if grep -F 'network delete ' "$directory/calls" >/dev/null; then exit 1; fi
      grep -Fx 'cleanup_failed=1' "$diagnostics/run.txt" >/dev/null
      ;;
    absent)
      [ ! -e "$directory/network.json" ]
      if grep -F 'network delete ' "$directory/calls" >/dev/null; then exit 1; fi
      grep -Fx 'cleanup_failed=0' "$diagnostics/run.txt" >/dev/null
      ;;
  esac
done
printf '%s\n' 'Apple create-then-error ownership/absence gates PASS'

for command in docker curl git; do ln -s "$root/deploy/e2e/object-store-contract.test.sh" "$tmp/bin/$command"; done
for specification in s3:healthy:0 gcs:healthy:0 azure:healthy:0 s3:emulator-exited:1 s3:proxy-exited:1 s3:missing-mapping:1 s3:external-mapping:1 s3:anonymous-volume:1 s3:tmpfs-missing:1 s3:tmpfs-size:1 s3:tmpfs-permissions:1 s3:tmpfs-query-error:41 s3:legacy-mounts-tmpfs:1 s3:invalid-ip:1 s3:foreign:1 s3:foreign-network:1 s3:network-create-error:17 s3:emulator-create-error:17 s3:proxy-create-error:19 s3:connect-error:23 s3:port-error:29 s3:sdk-failure:37 s3:diagnostic-malformed-json:37 s3:diagnostic-output-format:1 s3:cleanup-error:1; do
  provider=${specification%%:*}
  rest=${specification#*:}
  scenario=${rest%:*}
  expected=${rest##*:}
  directory="$tmp/docker-$provider-$scenario"
  mkdir "$directory" "$directory/tmp" "$directory/cache"
  printf '%s\n' "$scenario" > "$directory/scenario"
  status=0
  CONTRACT_MOCK_DIR="$directory" CONTRACT_MOCK_CASE="$scenario" PATH="$tmp/bin:$PATH" \
    GO="$tmp/bin/go" TMPDIR="$directory/tmp" TERNAL_CONTRACT_ENGINE=docker GITHUB_OUTPUT="$directory/github-output" \
    HTTP_PROXY=http://must-not-be-used.invalid:8888 HTTPS_PROXY=http://must-not-be-used.invalid:8888 ALL_PROXY=http://must-not-be-used.invalid:8888 \
    http_proxy=http://must-not-be-used.invalid:8888 https_proxy=http://must-not-be-used.invalid:8888 all_proxy=http://must-not-be-used.invalid:8888 NO_PROXY= no_proxy= \
    sh "$runner" "$provider" > "$directory/output.log" 2>&1 || status=$?
  if [ "$status" -ne "$expected" ]; then printf 'Docker scenario %s expected %s got %s; diagnostics: %s\n' "$scenario" "$expected" "$status" "$directory" >&2; exit 1; fi
  if [ "$scenario" = foreign ]; then
    if grep -E '^run |^rm ' "$directory/calls" >/dev/null; then exit 1; fi
    [ -n "$(find "$directory" -maxdepth 1 -name 'tc-*-proxy.json' -type f -print)" ]
  elif [ "$scenario" = foreign-network ]; then
    if grep -E '^run |^network rm ' "$directory/calls" >/dev/null; then exit 1; fi
    [ -f "$directory/network.json" ]
  elif [ "$scenario" = cleanup-error ]; then
    [ -n "$(find "$directory" -maxdepth 1 -name 'tc-*-proxy.json' -type f -print)" ]
  else
    [ -z "$(find "$directory" -maxdepth 1 -name 'tc-*.json' -type f -print)" ]
    [ ! -f "$directory/network.json" ]
  fi
  if grep -Fx 'network rm bridge' "$directory/calls" >/dev/null; then exit 1; fi
  if [ "$scenario" = healthy ]; then
    for marker in 'suite=normal' 'suite=race' 'upgrade=v0.21.2-to-v0.30.0 mode=warm' 'upgrade=v0.21.2-to-v0.30.0 mode=cold'; do
      grep -Fx "provider=$provider $marker PASS" "$directory/output.log" >/dev/null
    done
    case "$provider" in s3) port=4566 ;; gcs) port=4588 ;; azure) port=4577 ;; esac
    grep -Fx "  reverse_proxy http://172.19.0.2:$port {" "$directory/Caddyfile" >/dev/null
    for setting in '  admin off' '  auto_https off' '  persist_config off' '    output discard' '      compression off'; do grep -Fx "$setting" "$directory/Caddyfile" >/dev/null; done
    [ "$(grep -Fxc http://127.0.0.1:56789 "$directory/sdk-endpoints")" -eq 2 ]
  fi
  diagnostics=$(sed -n 's/^diagnostics_path=//p' "$directory/github-output")
  [ -f "$diagnostics/run.txt" ]
  case "$scenario" in foreign|foreign-network|cleanup-error|tmpfs-query-error) cleanup_failed=1 ;; *) cleanup_failed=0 ;; esac
  grep -Fx "cleanup_failed=$cleanup_failed" "$diagnostics/run.txt" >/dev/null
  case "$scenario" in diagnostic-malformed-json|diagnostic-output-format) collector_failed=1 ;; *) collector_failed=0 ;; esac
  grep -Fx "collector_failed=$collector_failed" "$diagnostics/run.txt" >/dev/null
  if [ -f "$directory/Caddyfile" ]; then
    [ -f "$diagnostics/proxy-state.log" ] && [ -f "$diagnostics/proxy-ports.log" ] && [ -f "$diagnostics/proxy-mounts.log" ] && [ -f "$diagnostics/proxy-tmpfs.log" ]
  fi
  [ -z "$(find "$diagnostics" -name '*.jsonl' -o -name '*.stderr')" ]
  if grep -R 'PRIVATE-OWNER-TOKEN-CAPABILITY' "$diagnostics" >/dev/null; then exit 1; fi
  case "$scenario" in healthy|sdk-failure|diagnostic-output-format)
    for marker in 'standalone cold lifecycle:' 'publisher observer ' 'publisher after cold Open outcome'; do
      grep -F "$marker" "$diagnostics/normal-publisher.log" >/dev/null
    done
    ;;
  esac
  case "$scenario" in
    sdk-failure)
      grep -Fx 'original_exit=37' "$diagnostics/run.txt" >/dev/null
      grep -Fx 'action=fail test=TestRhizaProviderContract' "$diagnostics/normal-outcomes.log" >/dev/null
      ;;
    diagnostic-malformed-json) grep -Fx 'original_exit=37' "$diagnostics/run.txt" >/dev/null ;;
    diagnostic-output-format) grep -Fx 'original_exit=0' "$diagnostics/run.txt" >/dev/null ;;
  esac
  printf 'Docker topology/cleanup case provider=%s scenario=%s exit=%s PASS\n' "$provider" "$scenario" "$status"
done
