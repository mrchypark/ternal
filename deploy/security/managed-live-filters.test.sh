#!/bin/sh
# Reuse the approved Helm CR and TrustGuard fixtures in managed-trustguard.test.sh.
set -eu
d=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
base=${1:?managed-trustguard.test.sh fixture required}
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
source=source
budget='!has(object.spec.podDisruptionBudget)'
if [ "$#" = 2 ]; then source=explicit-source; budget=$2; fi
jq '.metadata.generation=1 | .metadata.annotations["rhiza.mrchypark.dev/upgrade-strategy"]="LiveBlueGreen" |
   .spec.failureGraceSeconds=30 | .spec.provisionalRetentionSeconds=120' "$base/$source" >"$t/before"
jq 'del(.status,.metadata.generation,.metadata.uid)' "$t/before" >"$t/cr"
sh "$d/render-managed-trustguard.sh" "$base/base" "$t/cr" "$base/profile" rhiza-operator kubernetes-admin >"$t/managed"
jq -e --slurpfile source "$t/before" --slurpfile service "$base/service" -f "$d/managed-recovery-opt-in.jq" "$t/managed" >"$t/preflight"
revision() {
  jq -e --slurpfile source "$1" --slurpfile service "$base/service" --slurpfile preflight "$t/preflight" \
    --arg installer kubernetes-admin --arg revision green-1 -f "$d/managed-live-revision.jq" "$t/managed"
}
revision "$t/before" >"$t/live"
jq -e --arg gate "$budget" '.policy[-1].value | contains("object.spec.provisionalRetentionSeconds == 120") and
  contains("object.spec.failureGraceSeconds == 30") and contains("object.spec.deletionPolicy == \"Orphan\"") and
  contains("oldObject.metadata.generation == 1") and contains(" && "+$gate+" && ") and
  contains("object.spec.workload.podTemplate.spec == oldObject.spec.workload.podTemplate.spec")' "$t/live" >/dev/null
for change in '.metadata.generation=2' '.status.replicaStep={}' '.status.authority.transition={}' 'del(.metadata.annotations)' \
  '.spec |= if has("podDisruptionBudget") then del(.podDisruptionBudget) else .podDisruptionBudget={enabled:true} end' \
  '.spec.podDisruptionBudget=null' '.spec.podDisruptionBudget={enabled:false}' '.spec.podDisruptionBudget={enabled:true,other:1}'; do
  jq "$change" "$t/before" >"$t/other"
  if revision "$t/other" >/dev/null 2>&1; then echo "accepted unapproved source: $change" >&2; exit 1; fi
done
echo "first revision and fixed managed fields verified"
sh "$d/authorize-managed-live.test.sh" "$base" "$t" "$budget"
