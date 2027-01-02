#!/bin/sh
set -eu
# Fake kubectl: a closed GET-only fixture, never a real cluster.
if [ "${0##*/}" = kubectl ]; then
    [ "$6" = get ] || exit 1
    case "$7:$8" in
        configmap:ternal-handoff) exit 0 ;;
        service:ternal) cat "$T/service.json" ;;
        secret:ternal-profile) cat "$T/source-secret" ;;
        secret:rhiza-profile-*)
            if [ -f "$T/swap" ] && [ -f "$T/read" ]; then jq '.metadata.uid="changed"' "$T/target"
            else touch "$T/read"; cat "$T/target"; fi ;;
        rhizaclusters.rhiza.mrchypark.dev:ternal) cat "$T/current" ;;
        rhizaclusters.rhiza.mrchypark.dev:rhiza-dr-*) cat "$T/green" ;;
        namespace:fixture|validatingadmissionpolicy*:ternal-trustguard-api-*)
            if [ -f "$T/$8.seen" ] && [ -f "$T/$8.after" ]; then cat "$T/$8.after"
            else touch "$T/$8.seen"; cat "$T/$8"; fi ;;
        validatingadmissionpolicy:ternal-managed-cluster-fixture) cat "$T/vap" ;;
        validatingadmissionpolicybinding:ternal-managed-cluster-fixture-binding) cat "$T/binding" ;;
        *) exit 2 ;;
    esac
    exit 0
fi
d=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
base=${1:?managed-trustguard fixture} live=${2:?managed-live-filters fixture}
budget=${3:?expected budget guard}
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
cp "$0" "$T/kubectl"
chmod 700 "$T/kubectl"
export T PATH="$T:$PATH"
cp "$base/service" "$T/service.json"
cp "$live/managed" "$T/managed.json"
cp "$live/before" "$T/source.json"
jq '.metadata.uid="original"|.metadata.resourceVersion="10"' "$base/profile" >"$T/profile.json"
cp "$T/profile.json" "$T/source-secret"
jq -n '{context:"fixture",installer:"kubernetes-admin",revision:"green-1",
    targetName:("rhiza-profile-"+("a"*40)),targetUID:"33333333-3333-3333-3333-333333333333",targetRV:"42",
    greenUID:"44444444-4444-4444-4444-444444444444"}' >"$T/approval.json"
jq '.metadata.generation=2|.spec.workload.podTemplate.metadata.annotations={"ternal.dev/revision":"green-1"}' "$live/before" >"$T/current"
jq --slurpfile c "$T/current" --slurpfile a "$T/approval.json" '
  .metadata.name=$a[0].targetName | .metadata.uid=$a[0].targetUID | .metadata.resourceVersion="42" |
  .data["runtime.json"] |= (@base64d|fromjson|.ProfileSecretName=$a[0].targetName|
  .CommittedPodTemplate=$c[0].spec.workload.podTemplate|tojson|@base64)' "$T/profile.json" >"$T/target"
jq '{metadata:{name:.policy[0].value,resourceVersion:"21",generation:2},status:{observedGeneration:2},
     spec:(. as $l|.policy[1].value|.paramKind=$l.policy[2].value|.validations[0].expression=$l.policy[-1].value)}' "$live/live" >"$T/vap"
jq '{spec:(. as $l|.binding[1].value|.paramRef=$l.binding[-1].value)}' "$live/live" >"$T/binding"
check() {
    rm -f "$T/read"
    if sh "$d/authorize-managed-live.sh" target fixture "$T" >"$T/out" 2>"$T/err"; then
        [ "$1" = pass ] || exit 1
        jq -e --arg gate "$budget" '.[0].value=="21" and (.[1].value|contains("rhiza-profile-") and contains(" && "+$gate+" && "))' "$T/out" >/dev/null
    else
        [ "$1" = fail ] && [ ! -s "$T/out" ] || { cat "$T/err" >&2; exit 1; }
    fi
    if grep -Fq 'test-non-disclosure' "$T/out" "$T/err"; then exit 1; fi
}
check pass
cp "$T/target" "$T/original"
for change in '.immutable=false' 'del(.metadata.uid)' '.metadata.uid="replaced"' \
  '.data["runtime.json"]|=(@base64d|fromjson|.Storage.objstore_prefix="other"|tojson|@base64)'; do
    jq "$change" "$T/original" >"$T/target"
    check fail
done
cp "$T/original" "$T/target"
touch "$T/swap"
check fail
rm "$T/swap"
jq '.metadata.uid="replaced"' "$T/profile.json" >"$T/source-secret"
check fail
echo "live target SDK comparison, UID and reread checks passed"
cp "$T/profile.json" "$T/source-secret"
check pass
jq --slurpfile patch "$T/out" '.spec.validations[0].expression=$patch[0][-1].value' "$T/vap" >"$T/approved"
mv "$T/approved" "$T/vap"
jq --slurpfile a "$T/approval.json" '.metadata.annotations["rhiza.mrchypark.dev/recovery-parent-uid"]=.metadata.uid |
  .metadata.uid=$a[0].greenUID | .metadata.name=($a[0].targetName|sub("rhiza-profile";"rhiza-dr")) |
  .spec.runtimeProfileRef.name=$a[0].targetName' "$T/current" >"$T/green"
jq '.items[0]|.metadata.uid="ns"|.metadata.resourceVersion="1"' "$T/managed.json" >"$T/fixture"
for kind in pods workloads; do
    jq --arg k "$kind" '.items[]|select(.kind=="ValidatingAdmissionPolicy" and
      (.metadata.name|startswith("ternal-trustguard-api-"+$k+"-"))) |
      .metadata += {uid:$k,resourceVersion:"12",generation:2} | .status.observedGeneration=2 |
      .spec.matchConstraints += {matchPolicy:"Equivalent",objectSelector:{},namespaceSelector:{}}' "$T/managed.json" >"$T/$kind"
    name=$(jq -er .metadata.name "$T/$kind")
    cp "$T/$kind" "$T/$name"
    jq --arg n "$name-binding" '.items[]|select(.metadata.name==$n) |
      .metadata += {uid:$n,resourceVersion:"13"} |
      .spec.matchResources += {matchPolicy:"Equivalent",objectSelector:{}}' "$T/managed.json" >"$T/$name-binding"
done
workload() {
    rm -f "$T"/*.seen
    if sh "$d/authorize-managed-live.sh" workload fixture "$T" >"$T/out" 2>"$T/err"; then
        [ "$1" = pass ] || exit 1
        jq -e 'all(.pods,.workloads; .[0].path=="/metadata/uid" and .[1].value=="12")' "$T/out" >/dev/null
    else
        [ "$1" = fail ] && [ ! -s "$T/out" ] || { cat "$T/err" >&2; exit 1; }
    fi
}
workload pass
cp "$T/green" "$T/original-green"
jq '.spec |= if has("podDisruptionBudget") then del(.podDisruptionBudget) else .podDisruptionBudget={enabled:true} end' "$T/original-green" >"$T/green"
workload fail
mv "$T/original-green" "$T/green"
for kind in pods workloads; do
    name=$(jq -er .metadata.name "$T/$kind")
    mv "$T/$name-binding" "$T/original-binding"
    workload fail
    jq '.spec.validationActions=["Warn"]' "$T/original-binding" >"$T/$name-binding"
    workload fail
    mv "$T/original-binding" "$T/$name-binding"
    jq '.spec.matchConstraints.resourceRules[0].operations=["CREATE"]' "$T/$kind" >"$T/$name"
    workload fail
    cp "$T/$kind" "$T/$name"
    for f in "$name" "$name-binding"; do
        for change in '.metadata.uid="replacement"' '.metadata.resourceVersion="999"'; do
            jq "$change" "$T/$f" >"$T/$f.after"
            workload fail
        done
        rm "$T/$f.after"
    done
done
jq 'del(.metadata.labels)' "$T/fixture" >"$T/fixture.after"
workload fail
echo "workload and Pod policy scope, binding and identity checks passed"
