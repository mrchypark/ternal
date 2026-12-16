#!/bin/sh
set -eu
# shellcheck source=deploy/e2e/kiri-chaos-install-guards.sh
# shellcheck disable=SC1091
. "$(dirname "$0")/kiri-chaos-install-guards.sh"

namespace=ternal-chaos-system
run_id=kiri-chaos-20261203
expected_uid=11111111-2222-4333-8444-555555555555
delete_seen=0
delete_body_uid=
MOCK_DISCOVERY=ok
MOCK_LIST=ok
MOCK_INVENTORY=defaults
MOCK_CURRENT_UID=$expected_uid
MOCK_DELETE_UID=$expected_uid

kubectl() {
    [ "$1" = --context ] && [ "$2" = kiri ] || return 99
    shift 2
    case "$1" in
        --request-timeout=15s)
            shift
            if [ "$1" = api-resources ]; then
                [ "$MOCK_DISCOVERY" = error ] && return 1
                printf '%s\n' pods configmaps serviceaccounts customthings.example.com
                return 0
            elif [ "$1" = get ]; then
                if [ "$2" = crd ]; then
                    [ "$3" = networkchaos.chaos-mesh.org ] && [ "$4" = -o ] && [ "$5" = json ] || return 99
                elif [ "$2" = rolebinding ]; then
                    [ "$3" = owned-target-binding ] && [ "$4" = -n ] && [ "$5" = "$namespace" ] && [ "$6" = -o ] && [ "$7" = json ] || return 99
                else
                    return 99
                fi
                printf '{"metadata":{"name":"networkchaos.chaos-mesh.org","uid":"%s","labels":{"ternal.dev/run-id":"%s"}}}\n' "$MOCK_CURRENT_UID" "$run_id"
                return 0
            fi
            ;;
        --request-timeout=20s)
            shift
            [ "$1" = get ] && printf '%s' "$2" | rg -q 'customthings\.example\.com' &&
                [ "$3" = -n ] && [ "$4" = "$namespace" ] && [ "$5" = -o ] && [ "$6" = json ] || return 99
            [ "$MOCK_LIST" = error ] && return 1
            case "$MOCK_INVENTORY" in
                defaults)
                    printf '{"items":[{"kind":"ServiceAccount","metadata":{"name":"default","namespace":"%s"}},{"kind":"ConfigMap","metadata":{"name":"kube-root-ca.crt","namespace":"%s"}}]}\n' "$namespace" "$namespace"
                    ;;
                custom)
                    printf '{"items":[{"kind":"ServiceAccount","metadata":{"name":"default","namespace":"%s"}},{"kind":"ConfigMap","metadata":{"name":"kube-root-ca.crt","namespace":"%s"}},{"kind":"Widget","metadata":{"name":"owned-by-other","namespace":"%s"}}]}\n' "$namespace" "$namespace" "$namespace"
                    ;;
                *) return 99 ;;
            esac
            return 0
            ;;
        delete)
            case "$2" in
                --raw=/apis/apiextensions.k8s.io/v1/customresourcedefinitions/networkchaos.chaos-mesh.org|--raw=/apis/rbac.authorization.k8s.io/v1/namespaces/ternal-kiri-chaos-20261203/rolebindings/owned-target-binding) ;;
                *) return 99 ;;
            esac
            [ "$3" = -f ] || return 99
            delete_body_uid=$(jq -er '.preconditions.uid' "$4") || return 99
            jq -e --arg uid "$expected_uid" \
                '.apiVersion == "v1" and .kind == "DeleteOptions" and .preconditions.uid == $uid' "$4" >/dev/null || return 99
            delete_seen=1
            [ "$MOCK_DELETE_UID" = "$delete_body_uid" ] || return 1
            return 0
            ;;
        *) return 99 ;;
    esac
    return 99
}

expect_scope() {
    expected=$1
    set +e
    namespace_has_only_defaults kiri "$namespace" >/dev/null 2>&1
    actual=$?
    set -e
    [ "$actual" -eq "$expected" ] || { echo "namespace scope expected=$expected actual=$actual" >&2; exit 1; }
}

MOCK_INVENTORY=defaults expect_scope 0
MOCK_INVENTORY=custom expect_scope 1
MOCK_DISCOVERY=error expect_scope 2
MOCK_LIST=error expect_scope 2

delete_seen=0
MOCK_CURRENT_UID=99999999-2222-4333-8444-555555555555
set +e
delete_owned_object_uid kiri crd networkchaos.chaos-mesh.org "$expected_uid" \
    /apis/apiextensions.k8s.io/v1/customresourcedefinitions/networkchaos.chaos-mesh.org "$run_id" >/dev/null 2>&1
actual=$?
set -e
[ "$actual" -eq 1 ] && [ "$delete_seen" -eq 0 ] || { echo 'stale ownership unexpectedly reached DELETE' >&2; exit 1; }

delete_seen=0
MOCK_CURRENT_UID=$expected_uid
MOCK_DELETE_UID=99999999-2222-4333-8444-555555555555
set +e
delete_owned_object_uid kiri crd networkchaos.chaos-mesh.org "$expected_uid" \
    /apis/apiextensions.k8s.io/v1/customresourcedefinitions/networkchaos.chaos-mesh.org "$run_id" >/dev/null 2>&1
actual=$?
set -e
[ "$actual" -ne 0 ] && [ "$delete_seen" -eq 1 ] && [ "$delete_body_uid" = "$expected_uid" ] || {
    echo 'UID replacement race was not rejected by the DELETE precondition' >&2; exit 1;
}

delete_seen=0
MOCK_DELETE_UID=$expected_uid
delete_owned_object_uid kiri crd networkchaos.chaos-mesh.org "$expected_uid" \
    /apis/apiextensions.k8s.io/v1/customresourcedefinitions/networkchaos.chaos-mesh.org "$run_id" >/dev/null
[ "$delete_seen" -eq 1 ] && [ "$delete_body_uid" = "$expected_uid" ] || {
    echo 'matching-UID valid neighbor did not issue guarded DELETE' >&2; exit 1;
}

delete_seen=0
delete_owned_object_uid kiri rolebinding owned-target-binding "$expected_uid" \
    /apis/rbac.authorization.k8s.io/v1/namespaces/ternal-kiri-chaos-20261203/rolebindings/owned-target-binding \
    "$run_id" ternal-kiri-chaos-20261203 >/dev/null
[ "$delete_seen" -eq 1 ] && [ "$delete_body_uid" = "$expected_uid" ] || {
    echo 'namespaced UID-guarded delete did not use the requested namespace' >&2; exit 1;
}

echo 'dynamic namespace inventory and atomic UID-delete cases passed'
