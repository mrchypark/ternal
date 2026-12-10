#!/bin/sh

# Return 0 only when every discovered namespaced resource is absent except the
# two Kubernetes-created defaults; return 1 for owned-scope contents, 2 on error.
namespace_has_only_defaults() {
    context=$1
    namespace=$2
    resources=$(kubectl --context "$context" --request-timeout=15s api-resources --verbs=list --namespaced -o name) || {
        echo 'namespace cleanup blocked: API discovery failed' >&2
        return 2
    }
    [ -n "$resources" ] || {
        echo 'namespace cleanup blocked: API discovery returned no resources' >&2
        return 2
    }
    resource_list=$(printf '%s\n' "$resources" | paste -sd, -) || return 2
    inventory=$(kubectl --context "$context" --request-timeout=20s get "$resource_list" -n "$namespace" -o json) || {
        echo 'namespace cleanup blocked: namespaced resource listing failed' >&2
        return 2
    }
    printf '%s\n' "$inventory" | jq -e --arg ns "$namespace" '
        has("items") and (.items | type == "array") and
        all(.items[];
            .metadata.namespace == $ns and
            ((.kind == "ServiceAccount" and .metadata.name == "default") or
             (.kind == "ConfigMap" and .metadata.name == "kube-root-ca.crt"))
        )
    ' >/dev/null || {
        echo 'namespace cleanup blocked: unexpected namespaced resource exists' >&2
        return 1
    }
}

# Re-read the object immediately before DELETE, then rely on the API's UID
# precondition to reject replacement races atomically.
delete_owned_object_uid() {
    context=$1
    resource=$2
    name=$3
    expected_uid=$4
    api_path=$5
    run_id=$6
    namespace=${7:-}
    if [ -n "$namespace" ]; then
        current=$(kubectl --context "$context" --request-timeout=15s get "$resource" "$name" -n "$namespace" -o json) || {
            echo "UID delete blocked: current object unreadable: $resource/$name" >&2
            return 2
        }
    else
        current=$(kubectl --context "$context" --request-timeout=15s get "$resource" "$name" -o json) || {
        echo "UID delete blocked: current object unreadable: $resource/$name" >&2
        return 2
        }
    fi
    printf '%s\n' "$current" | jq -e --arg uid "$expected_uid" --arg run "$run_id" '
        .metadata.uid == $uid and .metadata.labels["ternal.dev/run-id"] == $run
    ' >/dev/null || {
        echo "UID delete blocked: owner identity changed: $resource/$name" >&2
        return 1
    }
    options=$(mktemp "/tmp/kiri-chaos-deleteoptions.XXXXXX") || return 2
    chmod 600 "$options" || { rm -f "$options"; return 2; }
    jq -cn --arg uid "$expected_uid" \
        '{apiVersion:"v1",kind:"DeleteOptions",preconditions:{uid:$uid}}' >"$options" || {
        rm -f "$options"; return 2;
    }
    if kubectl --context "$context" delete --raw="$api_path" -f "$options"; then
        rc=0
    else
        rc=$?
    fi
    rm -f "$options"
    return "$rc"
}
