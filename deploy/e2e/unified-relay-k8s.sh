#!/bin/sh
# The external owner must validate and watch namespace, Pod/node UIDs, labels,
# image, mounts, capabilities and NetworkPolicy before invoking this entry.
set -eu
umask 077
script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# The entry and library are staged together under /work at runtime.
# shellcheck disable=SC1091
. "$script_dir/unified-relay-common.sh"
[ "$#" -eq 2 ] || { echo 'expected verified relay Service IPv4 address and hold seconds (300..600)' >&2; exit 1; }
relay_ip=$1
hold_seconds=$2
valid_hold_seconds "$hold_seconds" || { echo 'hold seconds must be 300..600' >&2; exit 1; }
info=/var/run/ternal-podinfo
for key in namespace pod_uid pod_ip node_name run_id role; do
  [ -f "$info/$key" ] && [ ! -L "$info/$key" ] || { echo 'downward identity missing' >&2; exit 1; }
done
namespace=$(cat "$info/namespace")
pod_uid=$(cat "$info/pod_uid")
pod_ip=$(cat "$info/pod_ip")
node_name=$(cat "$info/node_name")
run_id=$(cat "$info/run_id")
role=$(cat "$info/role")
[ "$namespace" = ternal-kiri-chaos-20261203 ] && [ "$run_id" = kiri-chaos-20261203 ] && [ "$role" = app ] || { echo 'unexpected Pod identity' >&2; exit 1; }
printf '%s\n' "$pod_uid" | grep -Eq '^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$' || exit 1
printf '%s\n' "$node_name" | grep -Eq '^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$' || exit 1
for address in "$pod_ip" "$relay_ip"; do
  jq -en --arg ip "$address" '($ip | split(".")) as $p | ($p | length == 4 and all(.[]; test("^[0-9]{1,3}$"))) and ([$p[] | tonumber] as $n | all($n[]; . >= 0 and . <= 255) and ($n[0] == 10 or ($n[0] == 172 and $n[1] >= 16 and $n[1] <= 31) or ($n[0] == 192 and $n[1] == 168)))' >/dev/null || { echo 'private IPv4 address required' >&2; exit 1; }
done
[ "$pod_ip" != "$relay_ip" ] || { echo 'relay Service must be separate' >&2; exit 1; }
ip -o -4 addr show | awk '{split($4, a, "/"); print a[1]}' | grep -Fx "$pod_ip" >/dev/null || { echo 'Pod address is not local' >&2; exit 1; }
[ ! -e /var/run/secrets/kubernetes.io/serviceaccount/token ] || { echo 'service account token must not be mounted' >&2; exit 1; }
awk '$2 == "/fixture" && "," $4 "," ~ /,ro,/ { found=1 } END { exit !found }' /proc/mounts || { echo 'read-only fixture mount required' >&2; exit 1; }
unexpected=$(find /work -mindepth 1 -maxdepth 1 ! -name run.sh ! -name unified-relay-common.sh ! -name relay.toml ! -name ternal-api ! -name ternal-agent ! -name ternalctl ! -name observer ! -name source-provenance.txt -print -quit) || exit 1
[ -z "$unexpected" ] || { echo 'fresh work directory required' >&2; exit 1; }
for input in run.sh unified-relay-common.sh relay.toml ternal-api ternal-agent ternalctl observer source-provenance.txt; do
  [ -f "/work/$input" ] && [ ! -L "/work/$input" ] || { echo 'regular work inputs required' >&2; exit 1; }
done
run_unified k8s "$relay_ip" "$pod_ip" "$hold_seconds" "$run_id" "$pod_uid"
