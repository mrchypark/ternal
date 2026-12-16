#!/bin/sh

namespace_must_be_absent() {
    namespace_json=$(kubectl --context "$1" get namespace "$2" --ignore-not-found -o json) || return 2
    [ -z "$namespace_json" ] && return 0
    return 1
}

ensure_absent() {
    object=$(kubectl --context "$1" get "$2" "$3" --ignore-not-found -o name) || {
        echo "cannot verify $2/$3 absence" >&2
        return 2
    }
    [ -z "$object" ] || { echo "cluster-scoped collision: $2/$3" >&2; return 1; }
}

ensure_absent_in_namespace() {
    object=$(kubectl --context "$1" -n "$2" get "$3" "$4" --ignore-not-found -o json) || {
        echo "cannot verify $3/$4 absence in namespace $2" >&2
        return 2
    }
    [ -z "$object" ] || { echo "namespaced collision: $2/$3/$4" >&2; return 1; }
}

ensure_no_rbac_prefix() {
    rbac_json=$(kubectl --context "$1" get clusterroles,clusterrolebindings -o json) || {
        echo 'cannot verify cluster RBAC name inventory' >&2
        return 2
    }
    printf '%s\n' "$rbac_json" | jq -e 'has("items") and (.items | type == "array")' >/dev/null || return 2
    matches=$(printf '%s\n' "$rbac_json" | jq -r --arg prefix "$2-" \
        '.items[]? | select(.metadata.name | startswith($prefix)) | "\(.kind)/\(.metadata.name)"') || return 2
    [ -z "$matches" ] || { echo "orphan/prefix cluster RBAC collision: $matches" >&2; return 1; }
}
