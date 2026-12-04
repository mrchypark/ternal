#!/bin/sh
set -eu
dir=$(mktemp -d "${TMPDIR:-/tmp}/ternal-assert-test.XXXXXX")
trap 'rm -rf "$dir"' EXIT HUP INT TERM
# shellcheck disable=SC1091
. "$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/unified-relay-common.sh"
: >"$dir/empty"
endpoint=$(awk 'BEGIN { for (i = 0; i < 64; i++) printf "a" }')
challenge=$(awk 'BEGIN { for (i = 0; i < 64; i++) printf "b" }')
printf 'endpoint=%s\nchallenge=%s\nupstream_status=403\nforwarded_status=403\n' "$endpoint" "$challenge" >"$dir/expected-forwarded"
cp "$dir/expected-forwarded" "$dir/forwarded"
validate_barrier_marker "$dir/forwarded" "$dir/expected-forwarded"
validate_denial 1 1000 1 1 "$dir/empty" "$dir/absent" "$dir/forwarded" "$dir/expected-forwarded"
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
if validate_rejected_ssh 0; then exit 1; fi
if validate_rejected_ssh 124; then exit 1; fi
