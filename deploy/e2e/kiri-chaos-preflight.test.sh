#!/bin/sh
set -eu

# shellcheck source=deploy/e2e/kiri-chaos-preflight-lib.sh
. "$(dirname "$0")/kiri-chaos-preflight-lib.sh"

kubectl() {
    [ "$1" = --context ] && [ "$2" = kiri ] && [ "$3" = get ] || return 99
    case "${MOCK_KUBECTL_MODE:?}" in
        notfound)
            if [ "$4" = clusterroles,clusterrolebindings ]; then [ "$5" = -o ] && [ "$6" = json ] || return 99; printf '{"items":[]}\n'; return 0; fi
            [ "$6" = --ignore-not-found ] || return 99
            return 0
            ;;
        existing)
            if [ "$4" = clusterroles,clusterrolebindings ]; then
                [ "$5" = -o ] && [ "$6" = json ] || return 99
                printf '{"items":[{"kind":"ClusterRole","metadata":{"name":"%s-orphan"}}]}\n' "$MOCK_RBAC_PREFIX"
                return 0
            fi
            [ "$6" = --ignore-not-found ] || return 99
            printf '{"metadata":{"name":"fixture"}}\n'
            return 0
            ;;
        api-error) echo 'mock API unavailable' >&2; return 1 ;;
        forbidden) echo 'mock Forbidden' >&2; return 1 ;;
        *) return 99 ;;
    esac
}

expect_namespace_rc() {
    expected=$1
    mode=$2
    MOCK_KUBECTL_MODE=$mode
    set +e
    namespace_must_be_absent kiri fixture
    actual=$?
    set -e
    [ "$actual" -eq "$expected" ] || { echo "$mode: expected $expected, got $actual" >&2; exit 1; }
}

expect_namespace_rc 0 notfound
expect_namespace_rc 1 existing
expect_namespace_rc 2 api-error
expect_namespace_rc 2 forbidden

expect_object_rc() {
    expected=$1
    mode=$2
    MOCK_KUBECTL_MODE=$mode
    set +e
    ensure_absent kiri crd networkchaos.chaos-mesh.org >/dev/null 2>&1
    actual=$?
    set -e
    [ "$actual" -eq "$expected" ] || { echo "cluster object $mode: expected $expected, got $actual" >&2; exit 1; }
}

expect_object_rc 0 notfound
expect_object_rc 1 existing
expect_object_rc 2 api-error
expect_object_rc 2 forbidden

expect_rbac_prefix_rc() {
    expected=$1
    mode=$2
    MOCK_KUBECTL_MODE=$mode
    MOCK_RBAC_PREFIX=$3
    set +e
    ensure_no_rbac_prefix kiri "$3" >/dev/null 2>&1
    actual=$?
    set -e
    [ "$actual" -eq "$expected" ] || { echo "RBAC prefix $mode: expected $expected, got $actual" >&2; exit 1; }
}

expect_rbac_prefix_rc 0 notfound ternal-chaos-kiri
expect_rbac_prefix_rc 1 existing ternal-chaos-kiri
expect_rbac_prefix_rc 1 existing chaos-mesh
expect_rbac_prefix_rc 2 api-error ternal-chaos-kiri
expect_rbac_prefix_rc 2 forbidden ternal-chaos-kiri
echo 'namespace, cluster-object, and release-prefix fail-closed cases passed'
