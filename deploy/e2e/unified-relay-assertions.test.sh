#!/bin/sh
set -eu
dir=$(mktemp -d "${TMPDIR:-/tmp}/ternal-assert-test.XXXXXX")
trap 'rm -rf "$dir"' EXIT HUP INT TERM
# shellcheck disable=SC1091
. "$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/unified-relay-common.sh"
if [ "${1:-}" = --check-forwarded-marker ]; then
  [ "$#" -eq 3 ] || exit 2
  validate_barrier_marker "$2" "$3"
  exit $?
fi
[ "$#" -eq 0 ] || exit 2
: >"$dir/empty"
endpoint=$(awk 'BEGIN { for (i = 0; i < 64; i++) printf "a" }')
challenge=$(awk 'BEGIN { for (i = 0; i < 64; i++) printf "b" }')
printf 'endpoint=%s\nchallenge=%s\nupstream_status=403\nforwarded_status=403\n' "$endpoint" "$challenge" >"$dir/expected-forwarded"
cp "$dir/expected-forwarded" "$dir/forwarded"
validate_barrier_marker "$dir/forwarded" "$dir/expected-forwarded"
validate_denial 1 1000 1 1 "$dir/empty" "$dir/absent" "$dir/forwarded" "$dir/expected-forwarded"
printf 'endpoint=%s\nchallenge=%s\nphase=release\n' "$endpoint" "$challenge" >"$dir/release-source"
publish_release_marker "$dir/release-source" "$dir/release"
validate_barrier_marker "$dir/release" "$dir/release-source"
if publish_release_marker "$dir/release-source" "$dir/release"; then exit 1; fi
validate_barrier_marker "$dir/release" "$dir/release-source"
printf unchanged >"$dir/symlink-target"
ln -s "$dir/symlink-target" "$dir/release-link"
if publish_release_marker "$dir/release-source" "$dir/release-link"; then exit 1; fi
assert_release_symlink_preserved() {
  [ -L "$1" ] || return 1
  [ "$(readlink "$1")" = "$2" ] || return 1
  [ -f "$2" ] || return 1
  [ ! -L "$2" ] || return 1
  [ "$(cat "$2")" = unchanged ] || return 1
}
assert_release_symlink_preserved "$dir/release-link" "$dir/symlink-target"
rm "$dir/release-link"
if assert_release_symlink_preserved "$dir/release-link" "$dir/symlink-target"; then exit 1; fi
ln -s "$dir/symlink-target" "$dir/release-link"
rm "$dir/release-link"
printf replacement >"$dir/release-link"
if assert_release_symlink_preserved "$dir/release-link" "$dir/symlink-target"; then exit 1; fi
[ "$(cat "$dir/symlink-target")" = unchanged ] || exit 1
rm "$dir/release-link"
ln -s "$dir/symlink-target" "$dir/release-link"
assert_release_symlink_preserved "$dir/release-link" "$dir/symlink-target"

# Early no-ready marker_io, plus untrusted fields that must not be retained.
mkdir "$dir/no-ready"
[ ! -e "$dir/no-ready/ready" ] || exit 1
{
  printf '2026/12/04 05:55:13 endpoint=%s barrier_wait=failed reason=marker_io\n' "$endpoint"
  printf '2026/12/04 05:55:13 endpoint=%s barrier_wait=failed reason=deadline\n' "$endpoint"
  printf '2026/12/04 05:55:13 endpoint=%s barrier_wait=failed reason=unknown\n' "$endpoint"
  printf '2026/12/04 05:55:13 Authorization: synthetic-header-must-not-be-copied\n'
  printf '2026/12/04 05:55:13 endpoint=%s challenge=synthetic-nonce body=synthetic-body\n' "$endpoint"
} >"$dir/callback.log"
{
  printf '2026/12/04 05:55:13 endpoint=%s barrier_wait=failed reason=marker_io\n' "$endpoint"
  printf '2026/12/04 05:55:13 endpoint=%s barrier_wait=failed reason=deadline\n' "$endpoint"
} >"$dir/expected-diagnostics"
collect_barrier_diagnostics "$dir/callback.log" "$dir/collected-diagnostics"
cmp -s "$dir/collected-diagnostics" "$dir/expected-diagnostics"
if grep -Eq 'synthetic-header|synthetic-nonce|synthetic-body|unknown|forwarded_status' "$dir/collected-diagnostics"; then exit 1; fi
# The collector runs in a subshell so caller variables and options stay intact.
rc=0 input=caller-input output=caller-output
case $- in *e*) errexit_before=on;; *) errexit_before=off;; esac
collect_barrier_diagnostics "$dir/callback.log" "$dir/sentinel-found"
[ "$rc" = 0 ] || exit 1
[ "$input" = caller-input ] || exit 1
[ "$output" = caller-output ] || exit 1
case $- in *e*) errexit_after=on;; *) errexit_after=off;; esac
[ "$errexit_before" = "$errexit_after" ]
: >"$dir/empty-callback.log"
rc=0 input=empty-input output=empty-output
collect_barrier_diagnostics "$dir/empty-callback.log" "$dir/empty-existing-diagnostics"
[ "$rc" = 0 ] || exit 1
[ "$input" = empty-input ] || exit 1
[ "$output" = empty-output ] || exit 1
[ ! -s "$dir/empty-existing-diagnostics" ] || exit 1
rc=41 input=missing-input output=missing-output
collect_barrier_diagnostics "$dir/missing-callback.log" "$dir/empty-diagnostics"
[ ! -s "$dir/empty-diagnostics" ] || exit 1
[ "$rc" = 41 ] || exit 1
[ "$input" = missing-input ] || exit 1
[ "$output" = missing-output ] || exit 1
original_path=$PATH
mkdir "$dir/fakebin"
printf '#!/bin/sh\nexit 2\n' >"$dir/fakebin/grep"
chmod 700 "$dir/fakebin/grep"
PATH="$dir/fakebin:$PATH"
export PATH
rc=53 input=error-input output=error-output
if collect_barrier_diagnostics "$dir/callback.log" "$dir/grep-error-output"; then exit 1; else collector_status=$?; fi
[ "$collector_status" -eq 2 ] || exit 1
[ "$rc" = 53 ] || exit 1
[ "$input" = error-input ] || exit 1
[ "$output" = error-output ] || exit 1
[ -f "$dir/grep-error-output" ] || exit 1
[ ! -s "$dir/grep-error-output" ] || exit 1
PATH=$original_path
export PATH
test_outer_exit_status() {
  e2e_container_exit=$1
  e2e_collection_exit=0
  collect_barrier_diagnostics "$dir/missing-callback.log" "$dir/outer-$1-diagnostics" || e2e_collection_exit=$?
  [ "$e2e_container_exit" = "$1" ] || return 1
  [ "$e2e_collection_exit" -eq 0 ] || return 1
  [ "$e2e_container_exit" -eq 0 ] || return 1
  printf 'continued\n' >"$dir/outer-$1-continued"
}
test_outer_exit_status 0
[ -f "$dir/outer-0-continued" ] || exit 1
if test_outer_exit_status 7; then exit 1; fi
[ ! -e "$dir/outer-7-continued" ] || exit 1
for values in '0 1000 1 1' '2 1000 1 1' '101 1000 1 1' '124 1000 1 1' '137 1000 1 1' '1 45000 1 1' '1 1000 0 1' '1 1000 1 0'; do
  # shellcheck disable=SC2086
  if validate_denial $values "$dir/empty" "$dir/absent" "$dir/forwarded" "$dir/expected-forwarded"; then exit 1; fi
done
printf x >"$dir/nonempty"
if validate_denial 1 1000 1 1 "$dir/nonempty" "$dir/absent" "$dir/forwarded" "$dir/expected-forwarded"; then exit 1; fi
if validate_denial 1 1000 1 1 "$dir/absent" "$dir/absent-marker" "$dir/forwarded" "$dir/expected-forwarded"; then exit 1; fi
if validate_denial 1 1000 1 1 "$dir/empty" "$dir/nonempty" "$dir/forwarded" "$dir/expected-forwarded"; then exit 1; fi
if validate_denial 1 1000 1 1 "$dir/empty" "$dir/absent" "$dir/missing-forwarded" "$dir/expected-forwarded"; then exit 1; fi
ln -s "$dir/empty" "$dir/symlink-empty"
if validate_denial 1 1000 1 1 "$dir/symlink-empty" "$dir/absent-marker" "$dir/forwarded" "$dir/expected-forwarded"; then exit 1; fi
ln -s "$dir/no-target" "$dir/dangling-marker"
if validate_denial 1 1000 1 1 "$dir/empty" "$dir/dangling-marker" "$dir/forwarded" "$dir/expected-forwarded"; then exit 1; fi
printf 'endpoint=%s\nchallenge=%s\nupstream_status=403\nforwarded_status=504\n' "$endpoint" "$challenge" >"$dir/wrong-forwarded"
if validate_denial 1 1000 1 1 "$dir/empty" "$dir/absent" "$dir/wrong-forwarded" "$dir/expected-forwarded"; then exit 1; fi
ln -s "$dir/expected-forwarded" "$dir/symlink-forwarded"
if validate_barrier_marker "$dir/symlink-forwarded" "$dir/expected-forwarded"; then exit 1; fi
validate_audits 1 1
if validate_audits 0 1; then exit 1; fi
if validate_audits 1 0; then exit 1; fi
validate_rejected_ssh 255
for wrong_status in 0 1 2 101 124 254 256; do
  if validate_rejected_ssh "$wrong_status"; then exit 1; fi
done
(cd "$dir" && record_wrong_ssh_status 255)
grep -Fx 'wrong_ssh_status=255' "$dir/result.log" >/dev/null
for wrong_status in 0 1 124 254; do
  if (cd "$dir" && record_wrong_ssh_status "$wrong_status"); then exit 1; fi
done
[ "$(grep -c '^wrong_ssh_status=' "$dir/result.log")" -eq 1 ]
