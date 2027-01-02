#!/bin/sh
# Read-only, single observations. Use an explicit isolated context. Capture stdout:
#   verify-managed-pdb.sh CONTEXT NS present CR UID > source.json
# Repeat for the independently identified replacement CR before retiring source.
#   verify-managed-pdb.sh CONTEXT NS retiring source.json target.json
#   verify-managed-pdb.sh CONTEXT NS retired source.json target.json
#   verify-managed-pdb.sh CONTEXT NS retained target.json
# operator/v0.1.13 greenfield only. The retired CR is preserved; deploymentCleaned only covers the
# Deployment. Independently require both the old Deployment and PDB absent.
# Observations cannot distinguish GC from external deletion: no manual cleanup
# between observations. The harness owns any bounded wait/retry.
set -eu
fail() { echo "managed PDB: $*" >&2; exit 1; }
[ "$#" -ge 3 ] || fail "expected CONTEXT NS present|retained|retiring|retired"
context=$1 ns=$2 mode=$3
shift 3
[ -n "$context" ] && [ -n "$ns" ] || fail "explicit context and namespace required"
case "$mode" in
  present|retiring|retired) [ "$#" -eq 2 ] || fail "expected CR UID or source.json target.json" ;;
  retained) [ "$#" -eq 1 ] || fail "expected snapshot.json" ;;
  *) fail "unknown observation" ;;
esac

# An API error is never absence.
resources=rhizaclusters.rhiza.mrchypark.dev,poddisruptionbudgets.policy,deployments.apps
live=$(kubectl --context="$context" -n "$ns" --request-timeout=15s get "$resources" -o json)
observe() {
  printf '%s\n' "$live" | jq -ce --arg context "$context" --arg ns "$ns" \
    --arg cr "$1" --arg uid "$2" --arg mode "${3:-$mode}" '
    def one: if length==1 then .[0] else error("expected exactly one matching resource") end;
    def live_object: .metadata.namespace==$ns and .metadata.deletionTimestamp==null;
    {"rhiza.mrchypark.dev/cluster-uid":$uid,"rhiza.mrchypark.dev/generation":"0"} as $labels
    | ([.items[]|select(.kind=="RhizaCluster" and .metadata.name==$cr)] | one) as $c
    | select(($uid|test("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$")) and
        ($c|live_object) and $c.apiVersion=="rhiza.mrchypark.dev/v1alpha2" and
        $c.metadata.uid==$uid and ($mode=="quiesced" or $c.status.retired==null) and
        $c.spec.applicationProtocol=="rhiza-managed-request-append-only/v1")
    | ([.items[]|select(.kind=="Deployment" and .metadata.uid==$c.status.genesis.deploymentUID)] | one) as $w
    | $w.metadata.name as $dep | ($dep+"-pdb") as $name
    | select(($w|live_object) and $w.apiVersion=="apps/v1" and
        ($w.metadata.uid|strings|length>0) and ($dep|strings|length>0) and
        $w.spec.selector=={matchLabels:$labels} and
        ($w.metadata.ownerReferences|length)==1 and
        ($w.metadata.ownerReferences[0]|.controller==true and .apiVersion==$c.apiVersion and
          .kind==$c.kind and .name==$cr and .uid==$uid) and
        # Retired writers remain 0/N Ready until TTL GC, not necessarily scaled to zero.
        (if $mode=="quiesced" then
           $w.metadata.generation!=null and $w.status.observedGeneration==$w.metadata.generation and
           ($w.status.readyReplicas // 0)==0 and ($w.status.availableReplicas // 0)==0 and
           ($w.status.replicas // 0)==$w.spec.replicas and
           ($w.status.unavailableReplicas // 0)==$w.spec.replicas
         else $w.spec.replicas>0 and $w.status.readyReplicas==$w.spec.replicas end))
    | {context:$context,namespace:$ns,cluster:$cr,uid:$uid,deployment:$dep,deploymentUID:$w.metadata.uid,pdb:$name} as $id
    | [.items[]|select(.kind=="PodDisruptionBudget" and
        (.metadata.name==$name or
         .metadata.labels["rhiza.mrchypark.dev/cluster-uid"]==$uid or
         .spec.selector.matchLabels["rhiza.mrchypark.dev/cluster-uid"]==$uid or
         any(.metadata.ownerReferences[]?; .uid==$w.metadata.uid or .uid==$uid)))]
    | select($c.spec | type=="object" and
        ((has("podDisruptionBudget")|not) or .podDisruptionBudget=={enabled:true})) | one
    | select(live_object and .apiVersion=="policy/v1" and .metadata.name==$name and
        (.metadata.uid|strings|length>0) and .metadata.labels==$labels and
        .metadata.ownerReferences==[{apiVersion:"apps/v1",kind:"Deployment",name:$dep,uid:$w.metadata.uid,controller:true}] and
        .spec.selector=={matchLabels:$labels} and .spec.maxUnavailable==1 and
        (.spec|has("minAvailable")|not))
    | $id+{pdbUID:.metadata.uid,
        pdbForm:(if ($c.spec|has("podDisruptionBudget")) then "explicit" else "omitted" end)}'
}

snapshot() {
  jq -sce --arg context "$context" --arg ns "$ns" '
    select(length==1) | .[0] | select(.context==$context and .namespace==$ns and .pdb==(.deployment+"-pdb") and
      (.pdbForm=="omitted" or .pdbForm=="explicit") and
      all(.cluster,.uid,.deployment,.deploymentUID,.pdb,.pdbUID; type=="string" and length>0))' "$1"
}

if [ "$mode" = present ]; then
  observe "$1" "$2" || fail "live cluster did not satisfy $mode PDB contract"
  exit 0
fi
target=$(snapshot "$1") || fail "invalid snapshot"
if [ "$mode" = retired ] || [ "$mode" = retiring ]; then
  source=$target
  target=$(snapshot "$2") || fail "invalid replacement snapshot"
  old_uid=$(printf '%s' "$source" | jq -er '.uid|select(test("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$"))') || fail "invalid source UID"
  printf '%s\n' "$live" | jq -e --argjson old "$source" --argjson new "$target" --arg mode "$mode" '
    def instant: sub("\\.[0-9]+Z$";"Z") | fromdateiso8601;
    [.items[]|select(.kind=="RhizaCluster" and .metadata.uid==$old.uid)] as $sources
    | $sources[0] as $c | $c.status.retired as $r
    | ($sources|length)==1 and $c.apiVersion=="rhiza.mrchypark.dev/v1alpha2" and
    $c.metadata.namespace==$old.namespace and $c.metadata.name==$old.cluster and
    $c.status.genesis.deploymentUID==$old.deploymentUID and
    $old.pdbForm==$new.pdbForm and
    ($c.spec | type=="object" and
      (if $old.pdbForm=="explicit" then .podDisruptionBudget=={enabled:true}
       else has("podDisruptionBudget")|not end)) and
    $c.metadata.deletionTimestamp==null and $r.successorUID==$new.uid and
    ($r.retiredAt|instant)>0 and $old.deploymentUID!=$new.deploymentUID and
    $old.uid!=$new.uid and $old.pdbUID!=$new.pdbUID and $old.pdb!=$new.pdb and
    (if $mode=="retiring" then $r.deploymentCleaned==false and $r.cleanedAt==null
     else $r.deploymentCleaned==true and ($c.spec.provisionalRetentionSeconds // 172800)>0 and
    ($r.cleanedAt|instant)>=($r.retiredAt|instant)+($c.spec.provisionalRetentionSeconds // 172800) and
    all(.items[];
      if .kind=="RhizaCluster" then true
      elif .kind=="Deployment" then .metadata.name!=$old.deployment and .metadata.uid!=$old.deploymentUID
      elif .kind=="PodDisruptionBudget" then
        .metadata.name!=$old.pdb and .metadata.uid!=$old.pdbUID and
        .metadata.labels["rhiza.mrchypark.dev/cluster-uid"]!=$old.uid and
        .spec.selector.matchLabels["rhiza.mrchypark.dev/cluster-uid"]!=$old.uid and
        all(.metadata.ownerReferences[]?; .uid!=$old.uid and .uid!=$old.deploymentUID)
      else false end) end)' >/dev/null || fail "source retirement or successor mismatch"
  if [ "$mode" = retiring ]; then
    old_cr=$(printf '%s' "$source" | jq -er .cluster)
    preserved=$(observe "$old_cr" "$old_uid" quiesced) || fail "expected quiesced source with PDB"
    printf '%s\n' "$preserved" | jq -e --argjson old "$source" '.==$old' >/dev/null ||
      fail "source identity changed during retention"
  fi
fi
cr=$(printf '%s' "$target" | jq -er .cluster)
uid=$(printf '%s' "$target" | jq -er .uid)
actual=$(observe "$cr" "$uid") || fail "target PDB no longer valid"
printf '%s\n' "$actual" | jq -ce --argjson expected "$target" 'select(.==$expected)' ||
  fail "target PDB identity changed"
