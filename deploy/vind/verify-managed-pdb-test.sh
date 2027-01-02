#!/bin/sh
# Offline fixtures only. A shell function intercepts kubectl even on a host
# with a real default context. Each check runs in its own error-exiting shell.
set -eu
cd "$(dirname "$0")"
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
old=11111111-1111-1111-1111-111111111111
new=22222222-2222-2222-2222-222222222222
resource() {
  sum=$(printf '%s' "$2" | shasum -a 256)
  jq -n --arg cr "$1" --arg uid "$2" --arg pdb "$(printf 'rhiza-%.20s-g0-pdb' "$sum")" '
    {"rhiza.mrchypark.dev/cluster-uid":$uid,"rhiza.mrchypark.dev/generation":"0"} as $labels
    | {apiVersion:"rhiza.mrchypark.dev/v1alpha2",kind:"RhizaCluster",
        metadata:{name:$cr,uid:$uid,namespace:"test"},
        status:{genesis:{deploymentUID:("dep-"+$cr)}},
        spec:{applicationProtocol:"rhiza-managed-request-append-only/v1",deletionPolicy:"Orphan"}} as $c
    | {apiVersion:"apps/v1",kind:"Deployment",
        metadata:{name:($pdb|rtrimstr("-pdb")),namespace:"test",uid:$c.status.genesis.deploymentUID,
          ownerReferences:[{apiVersion:$c.apiVersion,kind:$c.kind,name:$cr,uid:$uid,controller:true}]},
        spec:{replicas:3,selector:{matchLabels:$labels}},status:{readyReplicas:3}} as $w
    | {items:[$c,{apiVersion:"policy/v1",kind:"PodDisruptionBudget",
        metadata:{name:$pdb,namespace:"test",uid:("pdb-"+$cr),labels:$labels,
          ownerReferences:[{apiVersion:$w.apiVersion,kind:$w.kind,name:$w.metadata.name,uid:$w.metadata.uid,controller:true}]},
        spec:{maxUnavailable:1,selector:{matchLabels:$labels}}},$w]}'
}
resource source "$old" >"$d/old"
resource target "$new" >"$d/new"
check() {
  expected=$1
  shift
  rc=0
  FIXTURE="$d/live" sh -ec '
    kubectl() {
      resources=rhizaclusters.rhiza.mrchypark.dev,poddisruptionbudgets.policy,deployments.apps
      [ "$*" = "--context=fixture -n test --request-timeout=15s get $resources -o json" ] || return 88
      cat "$FIXTURE"
    }
    . ./verify-managed-pdb.sh
  ' fixture fixture test "$@" >"$d/out" 2>"$d/err" || rc=$?
  if [ "$rc" -ne "$expected" ]; then
    cat "$d/err" >&2
    echo "$*: expected $expected, got $rc" >&2
    exit 1
  fi
}
cp "$d/old" "$d/live"
check 0 present source "$old"
cp "$d/out" "$d/source"
for mutation in 'del(.items[1])' 'del(.items[1].metadata.ownerReferences)' \
  '.items[1].metadata.ownerReferences[0].uid="wrong"' \
  '.items[2].metadata.uid="different"' '.items[2].status.readyReplicas=0' \
  '.items[1].spec.selector.matchLabels.extra="wrong"' \
  '.items[1].metadata.deletionTimestamp="terminating"' '.items[1].spec.maxUnavailable=2'; do
  jq "$mutation" "$d/old" >"$d/live"
  check 1 present source "$old"
done
jq -s '{items:map(.items[]) }' "$d/old" "$d/new" >"$d/live"
check 0 present target "$new"
cp "$d/out" "$d/target"
check 0 retained "$d/source"
check 1 retired "$d/source" "$d/target"
check 1 retiring "$d/source" "$d/target"
jq --arg uid "$new" '.items[0].status.retired={retiredAt:"2026-01-01T10:00:00Z",
  successorUID:$uid,deploymentCleaned:false} | .items[2].spec.replicas=0 | .items[2].status={}' "$d/live" >"$d/retention"
cp "$d/retention" "$d/live"
check 0 retiring "$d/source" "$d/target"
check 1 retired "$d/source" "$d/target"
jq 'del(.items[1])' "$d/retention" >"$d/live"
check 1 retiring "$d/source" "$d/target"
for idx in 0 1; do
  jq -s --argjson i "$idx" '{items:[.[0].items[$i],.[1].items[]]}' "$d/old" "$d/new" >"$d/live"
  check 1 retired "$d/source" "$d/target"
done
cp "$d/new" "$d/live"
check 1 retired "$d/source" "$d/target"
jq -s --arg uid "$new" '{items:[.[0].items[0],.[1].items[]]}
  | .items[0].status.retired={retiredAt:"2026-01-01T10:00:00.123Z",successorUID:$uid,
      deploymentCleaned:true,cleanedAt:"2026-01-03T10:00:02Z"}' "$d/old" "$d/new" >"$d/retired"
cp "$d/retired" "$d/live"
check 0 retired "$d/source" "$d/target"
# $orig is provided by jq --slurpfile.
# shellcheck disable=SC2016
for mutation in '.items[0].status.retired.successorUID="other"' \
    '.items[0].status.retired.deploymentCleaned=false' \
    '.items[0].spec.provisionalRetentionSeconds=0' \
    '.items[0].status.retired.cleanedAt="2026-01-01T10:00:10Z"' \
    'del(.items[0].status.retired.cleanedAt)' \
    '.items[0].status.retired.retiredAt="2026-02-01T00:00:00Z"' \
    '.items[0].metadata.name="different"' \
    '.items[1].status.retired=.items[0].status.retired' \
    '.items[2].metadata.uid="recreated"' \
    '.items+=[$orig[0].items[1]]' \
    '.items+=[{kind:"Deployment",metadata:{name:($orig[0].items[1].metadata.name|rtrimstr("-pdb"))}}]'; do
  jq --slurpfile orig "$d/old" "$mutation" "$d/retired" >"$d/live"
  check 1 retired "$d/source" "$d/target"
done
cp "$d/retired" "$d/live"
check 1 retired "$d/target" "$d/target"
jq '.pdb="unrelated"' "$d/source" >"$d/bad"
check 1 retired "$d/bad" "$d/target"
check 1 retired "$d/missing" "$d/target"
jq 'del(.items[1])' "$d/old" >"$d/live"
check 1 opt-out "$d/source"
jq '.items[0].spec.podDisruptionBudget.enabled=false' "$d/old" >"$d/live"
check 1 opt-out "$d/source"
check 1 present source "$old"
jq 'del(.items[1]) | .items[0].spec.podDisruptionBudget.enabled=false' "$d/old" >"$d/live"
check 0 opt-out "$d/source"
check 0 opt-out source "$old"
echo "managed PDB owner, retention, GC and opt-out fixtures passed"
