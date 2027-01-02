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
        validatingadmissionpolicy:ternal-managed-cluster-fixture) cat "$T/vap" ;;
        validatingadmissionpolicybinding:ternal-managed-cluster-fixture-binding) cat "$T/binding" ;;
        *) exit 2 ;;
    esac
    exit 0
fi
d=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
base=${1:?managed-trustguard fixture} live=${2:?managed-live-filters fixture}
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
    targetName:("rhiza-profile-"+("a"*40)),targetUID:"successor",targetRV:"42"}' >"$T/approval.json"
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
        jq -e '.[0].value=="21" and (.[1].value|contains("rhiza-profile-"))' "$T/out" >/dev/null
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
