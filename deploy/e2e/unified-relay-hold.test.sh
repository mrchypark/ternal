#!/bin/sh
set -eu
umask 077
dir=$(mktemp -d "${TMPDIR:-/tmp}/ternal-hold-test.XXXXXX")
worker=
cleanup_test() {
  if [ -n "$worker" ]; then kill "$worker" 2>/dev/null || true; wait "$worker" 2>/dev/null || true; fi
  rm -rf "$dir"
}
trap cleanup_test EXIT HUP INT TERM
script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# The test loads the adjacent function-only library.
# shellcheck disable=SC1091
. "$script_dir/unified-relay-common.sh"
for n in 0 299 601 1000 invalid; do
  if valid_hold_seconds "$n"; then echo "invalid hold accepted: $n" >&2; exit 1; fi
done
valid_hold_seconds 300
valid_hold_seconds 600
mkdir "$dir/finish" "$dir/expiry"
run_id=kiri-chaos-20261203 pod_uid=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa
api_pid=$$ agent_pid=$$ observer_pid=$$ sshd_pid=$$
export api_pid agent_pid observer_pid sshd_pid
clock_file=$dir/clock
monotonic_seconds() { cat "$clock_file"; }
printf '100\n' >"$clock_file"
(hold_for_chaos 300 "$dir/finish" "$run_id" "$pod_uid") & worker=$!
i=0
until [ -f "$dir/finish/ready-for-chaos" ]; do
  i=$((i + 1)); [ "$i" -lt 30 ] || exit 1; sleep 0.1
done
printf 'run_id=wrong\npod_uid=%s\n' "$pod_uid" >"$dir/finish/next"
mv "$dir/finish/next" "$dir/finish/owner-finish"
sleep 1.1
kill -0 "$worker" 2>/dev/null || { echo 'wrong run ID ended hold' >&2; exit 1; }
printf 'run_id=%s\npod_uid=wrong\n' "$run_id" >"$dir/finish/next"
mv "$dir/finish/next" "$dir/finish/owner-finish"
sleep 1.1
kill -0 "$worker" 2>/dev/null || { echo 'wrong Pod UID ended hold' >&2; exit 1; }
printf 'run_id=%s\npod_uid=%s\n' "$run_id" "$pod_uid" >"$dir/finish/next"
mv "$dir/finish/next" "$dir/finish/owner-finish"
wait "$worker"; worker=
grep -Fx owner-finish-received "$dir/finish/result.log" >/dev/null
grep -Fx 'chaos_hold_end_monotonic=100 reason=owner-finish' "$dir/finish/result.log" >/dev/null
(hold_for_chaos 300 "$dir/expiry" "$run_id" "$pod_uid") & worker=$!
i=0
until [ -f "$dir/expiry/ready-for-chaos" ]; do
  i=$((i + 1)); [ "$i" -lt 30 ] || exit 1; sleep 0.1
done
printf '400\n' >"$clock_file"
printf 'run_id=%s\npod_uid=%s\n' "$run_id" "$pod_uid" >"$dir/expiry/owner-finish"
if wait "$worker"; then echo 'expired hold succeeded' >&2; exit 1; else rc=$?; fi
worker=
[ "$rc" -eq 124 ]
sh "$script_dir/unified-relay-container.sh" --check-cleanup "$dir/cleanup.log" exited
grep -Fx result=0 "$dir/cleanup.log" >/dev/null
sh "$script_dir/unified-relay-container.sh" --check-cleanup "$dir/signal-cleanup.log" signal & worker=$!
i=0
until [ -s "$dir/signal-cleanup.log" ] && grep -q '^child_pid=' "$dir/signal-cleanup.log"; do
  i=$((i + 1)); [ "$i" -lt 30 ] || exit 1; sleep 0.1
done
child=$(sed -n 's/^child_pid=//p' "$dir/signal-cleanup.log")
kill -TERM "$worker"
if wait "$worker"; then echo 'signal cleanup returned success' >&2; exit 1; else rc=$?; fi
worker=
[ "$rc" -eq 143 ]
grep -Fx result=143 "$dir/signal-cleanup.log" >/dev/null
if kill -0 "$child" 2>/dev/null; then echo 'owned cleanup child remains' >&2; exit 1; fi
