#!/bin/sh
# Run only inside a disposable Linux container with a private network namespace.
# /work contains this script, relay.toml, observer, ternal-api, ternal-agent and ternalctl.
# /fixture contains the pinned bridge and iroh-relay; no live accounts or keys are used.
set -eu
umask 077
script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# The entry and library are staged together under /work at runtime.
# shellcheck disable=SC1091
. "$script_dir/unified-relay-common.sh"
if [ "${1:-}" = --check-server-audit ]; then
  [ "$#" -eq 7 ] || exit 1
  host_id=$3 server_id=$4 run_started=$5 renewal_boundary=$6 audit_now=$7
  printf '%s\n' "$host_id" | grep -Eq '^[a-f0-9-]{36}$' || exit 1
  printf '%s\n' "$server_id" | grep -Eq '^[a-f0-9]{64}$' || exit 1
  for value in "$run_started" "$renewal_boundary" "$audit_now"; do
    case "$value" in ''|*[!0-9]*) exit 1;; esac
  done
  server_audit_count "$2"
  exit $?
fi
if [ "${1:-}" = --check-provenance ]; then
  [ "$#" -eq 2 ] && check_provenance "$2"
  exit $?
fi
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
ipv4_default=$(ip route show default) || { echo 'cannot inspect IPv4 routes' >&2; exit 1; }
ipv6_default=$(ip -6 route show default) || { echo 'cannot inspect IPv6 routes' >&2; exit 1; }
[ -z "$ipv4_default" ] || { echo 'isolated container network required' >&2; exit 1; }
[ -z "$ipv6_default" ] || { echo 'isolated IPv6 network required' >&2; exit 1; }
awk '$2 == "/fixture" && "," $4 "," ~ /,ro,/ { found=1 } END { exit !found }' /proc/mounts || { echo 'read-only fixture mount required' >&2; exit 1; }
unexpected=$(find /work -mindepth 1 -maxdepth 1 ! -name run.sh ! -name unified-relay-common.sh ! -name relay.toml ! -name ternal-api ! -name ternal-agent ! -name ternalctl ! -name observer ! -name source-provenance.txt -print -quit) || { echo 'cannot inspect work directory' >&2; exit 1; }
[ -z "$unexpected" ] || { echo 'fresh work directory required' >&2; exit 1; }
for input in run.sh unified-relay-common.sh relay.toml ternal-api ternal-agent ternalctl observer source-provenance.txt; do
  [ -f "/work/$input" ] && [ ! -L "/work/$input" ] || { echo 'regular work inputs required' >&2; exit 1; }
done
run_unified docker 127.0.0.1 127.0.0.1
