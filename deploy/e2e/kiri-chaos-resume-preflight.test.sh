#!/bin/sh
set -eu
# shellcheck source=deploy/e2e/kiri-chaos-preflight-lib.sh
# shellcheck disable=SC1091
. "$(dirname "$0")/kiri-chaos-preflight-lib.sh"

kubectl() {
    [ "$1" = --context ] && [ "$2" = kiri ] && [ "$3" = -n ] &&
        [ "$4" = ternal-kiri-chaos-20261203 ] && [ "$5" = get ] &&
        [ "$6" = pod ] && [ "$7" = kiri-containerd-socket-stat-20261203 ] &&
        [ "$8" = --ignore-not-found ] && [ "$9" = -o ] && [ "${10}" = json ] || return 99
    case "${MOCK_MODE:?}" in
        empty) return 0 ;;
        target-existing) printf '{"metadata":{"namespace":"ternal-kiri-chaos-20261203"}}\n'; return 0 ;;
        api-error) echo 'mock API unavailable' >&2; return 1 ;;
        forbidden) echo 'mock Forbidden' >&2; return 1 ;;
        *) return 99 ;;
    esac
}

expect_rc() {
    expected=$1
    MOCK_MODE=$2
    set +e
    ensure_absent_in_namespace kiri ternal-kiri-chaos-20261203 pod kiri-containerd-socket-stat-20261203 >/dev/null 2>&1
    actual=$?
    set -e
    [ "$actual" -eq "$expected" ] || { echo "$MOCK_MODE: expected $expected, got $actual" >&2; exit 1; }
}

# A same-name object in default cannot satisfy this namespaced query; an object
# in the actual target namespace must stop the probe.
expect_rc 0 empty
expect_rc 1 target-existing
expect_rc 2 api-error
expect_rc 2 forbidden
echo 'namespace-scoped absence and fail-closed cases passed'
