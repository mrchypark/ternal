#!/bin/sh
set -eu
umask 077
dir=$(mktemp -d "${TMPDIR:-/tmp}/ternal-oidc-contract-test.XXXXXXXX")
trap 'rm -r "$dir"' EXIT HUP INT TERM
source_file=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/client-flow.sh
block=$dir/contract-block.sh
awk '
  /^for file in invalid-credentials-http-status invalid-credentials-marker bad-interaction-http-status bad-interaction-marker; do$/ { if (!seen++) copy=1 }
  copy { print }
  copy && /^: >"\$evidence"$/ { done=1; exit }
  END { if (!done) exit 1 }
' "$source_file" >"$block"
contract=$dir/contract
evidence=$dir/evidence
export contract evidence
mkdir "$contract"
write_values() {
  printf '%s' "$1" >"$contract/invalid-credentials-http-status"
  printf '%s' "$2" >"$contract/invalid-credentials-marker"
  printf '%s' "$3" >"$contract/bad-interaction-http-status"
  printf '%s' "$4" >"$contract/bad-interaction-marker"
}
run_contract() { sh -eu "$block" >/dev/null 2>&1; }
expect_fail() { if run_contract; then echo "unexpected pass: $1" >&2; exit 1; fi; }
write_values 401 'Invalid user credentials' 403 'Invalid login request'
run_contract || { echo 'no-LF valid contract failed' >&2; exit 1; }
write_values "$(printf '401\nx')" "$(printf 'Invalid user credentials\nx')" "$(printf '403\nx')" "$(printf 'Invalid login request\nx')"
for file in "$contract"/*; do sed '$d' "$file" >"$file.tmp"; mv "$file.tmp" "$file"; done
run_contract || { echo 'LF valid contract failed' >&2; exit 1; }
write_values 401 '' 403 marker
expect_fail empty-marker
for status_input in 429 500 503 '' 200 100 302 invalid; do
  write_values "$status_input" marker 403 marker
  expect_fail "invalid-credentials-status-${status_input:-empty}"
  write_values 401 marker "$status_input" marker
  expect_fail "bad-interaction-status-${status_input:-empty}"
done
write_values 403 marker 403 marker
expect_fail wrong-invalid-credentials-status
write_values 401 marker 401 marker
expect_fail wrong-invalid-interaction-status
write_values "$(printf '401\n403')" marker 403 marker
expect_fail multiline-status
write_values 401 "$(printf 'one\ntwo')" 403 marker
expect_fail multiline-marker
write_values 401 "$(printf 'bad\rmarker')" 403 marker
expect_fail control-character
echo 'contract scalar tests passed'
