#!/bin/sh
# Read-only. No caller-supplied CEL patches, no automatic Kubernetes writes.
set -eu
[ "$#" = 3 ] || { echo "usage: $0 revision|target|workload CONTEXT APPROVED_DIR" >&2; exit 2; }
phase=$1 context=$2 a=$3
case "$phase" in revision|target|workload) ;; *) exit 2;; esac
[ -n "$context" ] || exit 2
dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
umask 077
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
trap 'exit 1' INT TERM HUP
exec 3>&2 2>/dev/null
finish() {
    rc=$?
    rm -rf "$t"
    if [ "$rc" -ne 0 ]; then echo "live approval rejected: $stage" >&3; fi
}
trap finish EXIT
stage=inputs
for f in approval source service profile managed; do
    jq -es 'select(length==1) | .[0] | select(type=="object")' "$a/$f.json" >"$t/$f"
done
jq -e --arg ctx "$context" '.context==$ctx and all(.installer,.revision;type=="string" and length>0)' "$t/approval" >/dev/null
installer=$(jq -er '.installer' "$t/approval")
revision=$(jq -er '.revision' "$t/approval")
ns=$(jq -er '.metadata.namespace|select(test("^[a-z0-9][-a-z0-9]*$"))' "$t/source")
cr=$(jq -er '.metadata.name|select(test("^[a-z0-9][-a-z0-9]*$"))' "$t/source")
profile=$(jq -er '.spec.runtimeProfileRef.name|select(test("^[a-z0-9][-a-z0-9.]*$"))' "$t/source")
id=ternal-managed-cluster-$ns
get() {
    kubectl --context "$context" --namespace "$ns" --request-timeout=15s get "$1" "$2" -o json
}
workload_policy() {
    name=$(jq -er --arg k "$1" '[.items[]|select(.kind=="ValidatingAdmissionPolicy" and
      (.metadata.name|startswith("ternal-trustguard-api-"+$k+"-")))]|select(length==1)|.[0].metadata.name' "$t/managed")
    get validatingadmissionpolicy "$name" >"$t/$1"
    get validatingadmissionpolicybinding "$name-binding" >"$t/$1.binding"
    # Default only the reviewed manifests; never repair missing live fields.
    jq -e --arg name "$name" --arg ns "$ns" --slurpfile n "$t/namespace" --slurpfile m "$t/managed" --slurpfile b "$t/$1.binding" '
      def approved($kind;$n):
        [$m[0].items[]|select(.kind==$kind and .metadata.name==$n)]|select(length==1)|.[0];
      def matches($expected):
        .apiVersion==$expected.apiVersion and .kind==$expected.kind and .metadata.name==$expected.metadata.name and
        .metadata.deletionTimestamp==null and all(.metadata.uid,.metadata.resourceVersion; type=="string" and length>0)
        and .spec==$expected.spec;
      {matchPolicy:"Equivalent",namespaceSelector:{},objectSelector:{}} as $defaults |
      (approved("ValidatingAdmissionPolicy";$name)|.spec.matchConstraints |= ($defaults+.)) as $p |
      (approved("ValidatingAdmissionPolicyBinding";$name+"-binding")|.spec.matchResources |= ($defaults+.)) as $binding |
      ($binding.spec.matchResources.namespaceSelector.matchLabels["ternal.dev/trustguard-scope"]) as $label |
      $p.spec.failurePolicy=="Fail" and $binding.spec.policyName==$name and $binding.spec.validationActions==["Deny"] and
      ($label|type=="string" and length>0) and $n[0].metadata.name==$ns and
      $n[0].metadata.labels["ternal.dev/trustguard-scope"]==$label and $n[0].metadata.deletionTimestamp==null and
      all($n[0].metadata.uid,$n[0].metadata.resourceVersion; type=="string" and length>0) and
      matches($p) and .metadata.generation!=null and .status.observedGeneration==.metadata.generation and
      (.status.typeChecking.expressionWarnings // [] | length)==0 and
      ($b|length)==1 and ($b[0]|matches($binding))' "$t/$1" >/dev/null
}
stage=preflight
jq -e --slurpfile source "$t/source" --slurpfile service "$t/service" \
    -f "$dir/managed-recovery-opt-in.jq" "$t/managed" >"$t/base"
jq -e --slurpfile source "$t/source" --slurpfile service "$t/service" --slurpfile preflight "$t/base" \
    --arg installer "$installer" --arg revision "$revision" -f "$dir/managed-live-revision.jq" "$t/managed" >"$t/live"
observe() {
    get rhizaclusters.rhiza.mrchypark.dev "$cr" >"$t/current"
    get service "$cr" >"$t/svc"
    get secret "$profile" >"$t/blue"
    get validatingadmissionpolicy "$id" >"$t/vap"
    get validatingadmissionpolicybinding "$id-binding" >"$t/binding"
    kubectl --context "$context" --namespace "$ns" --request-timeout=15s get configmap "$cr-handoff" --ignore-not-found -o name >"$t/external"
    test ! -s "$t/external"
    jq -e --slurpfile s "$t/source" --arg phase "$phase" --arg rev "$revision" '
      .metadata.uid==$s[0].metadata.uid and .metadata.annotations==$s[0].metadata.annotations and
      .metadata.deletionTimestamp==null and .status.authority.pendingWrite==false and .status.replicaStep==null and
      ($phase=="workload" or .status.authority.transition==null) and
      (if $phase=="revision" then .metadata.generation==1 and .spec==$s[0].spec else
       .metadata.generation==2 and .spec==($s[0].spec|.workload.podTemplate.metadata.annotations={"ternal.dev/revision":$rev}) end)' "$t/current" >/dev/null
    jq -e --slurpfile v "$t/service" '.metadata.uid==$v[0].metadata.uid and .metadata.deletionTimestamp==null and
      .spec.selector==$v[0].spec.selector and .metadata.annotations==$v[0].metadata.annotations' "$t/svc" >/dev/null
    jq -e --slurpfile p "$t/profile" '.==$p[0] and .immutable==true and .metadata.deletionTimestamp==null and
        all(.metadata.uid,.metadata.resourceVersion; type=="string" and length>0)' "$t/blue" >/dev/null
    jq -e --slurpfile p "$t/live" --arg phase "$phase" --slurpfile b "$t/binding" '
      $p[0] as $x | .metadata.deletionTimestamp==null and $b[0].metadata.deletionTimestamp==null and
      (.metadata.resourceVersion|type=="string" and length>0) and
      (.status.typeChecking.expressionWarnings // [] | length)==0 and
      .status.observedGeneration==.metadata.generation and
      (if $phase=="revision" then .spec==$x.policy[1].value and $b[0].spec==$x.binding[1].value
       else $b[0].spec==($x.binding[1].value|.paramRef=$x.binding[-1].value) and
         (.spec|.validations[0].expression=null)==($x.policy[1].value|.paramKind=$x.policy[2].value|.validations[0].expression=null)
       end)' "$t/vap" >/dev/null
    if [ "$phase" != revision ]; then
        get secret "$target" >"$t/successor"
        jq -e --slurpfile a "$t/approval" '.metadata.uid==$a[0].targetUID and .metadata.name==$a[0].targetName and
           .metadata.resourceVersion==$a[0].targetRV and .immutable==true and .metadata.deletionTimestamp==null' "$t/successor" >/dev/null
    fi
}
if [ "$phase" != revision ]; then
    target=$(jq -er '.targetName|select(test("^rhiza-profile-[a-f0-9]{40}$"))' "$t/approval")
fi
stage=observation
observe
stage=sdk
if [ "$phase" = revision ]; then
    printf 'null\n' >"$t/successor"
else
    jq -e 'type=="object" and (.metadata.uid|type=="string" and length>0)' "$t/successor" >/dev/null
fi
jq -n --slurpfile a "$t/blue" --slurpfile b "$t/successor" --slurpfile c "$t/current" \
    '{cr:($c[0]|del(.status)|.metadata|={name,namespace}),secret:$a[0],successor:$b[0]}' >"$t/input"
sh "$dir/../../scripts/managed-contract" <"$t/input" >/dev/null
stage=render
case "$phase" in
    revision) jq -e '{policy,binding,revision}' "$t/live" >"$t/result" ;;
    target)
        jq -e --slurpfile previous "$t/live" --slurpfile checked "$t/live" --slurpfile source "$t/source" \
            --slurpfile target "$t/successor" -f "$dir/managed-live-target.jq" "$t/vap" >"$t/result" ;;
    workload)
        # Reconstruct the expected target expression from our trusted inputs.
        jq --slurpfile x "$t/live" '.spec.validations[0].expression=$x[0].policy[-1].value' "$t/vap" >"$t/prior"
        jq -e --slurpfile previous "$t/live" --slurpfile checked "$t/live" --slurpfile source "$t/source" \
            --slurpfile target "$t/successor" -f "$dir/managed-live-target.jq" "$t/prior" >"$t/expected"
        jq -e --slurpfile x "$t/expected" '.spec.validations[0].expression==$x[0][-1].value' "$t/vap" >/dev/null
        green=rhiza-dr-${target#rhiza-profile-}
        get rhizaclusters.rhiza.mrchypark.dev "$green" >"$t/green"
        jq -e --slurpfile a "$t/approval" '.metadata.uid==$a[0].greenUID' "$t/green" >/dev/null
        get namespace "$ns" >"$t/namespace"
        for kind in pods workloads; do
            workload_policy "$kind"
            jq -e --slurpfile source "$t/current" --slurpfile green "$t/green" --slurpfile profile "$t/successor" \
                -f "$dir/managed-live-workload.jq" "$t/$kind" >"$t/$kind.patch"
            jq -e --slurpfile patch "$t/$kind.patch" 'select(.metadata.resourceVersion|length>0) |
              [{op:"test",path:"/metadata/uid",value:.metadata.uid},
               {op:"test",path:"/metadata/resourceVersion",value:.metadata.resourceVersion}]+$patch[0]' "$t/$kind" >"$t/$kind.cas"
        done
        jq -n --slurpfile pods "$t/pods.cas" --slurpfile workloads "$t/workloads.cas" \
            '{pods:$pods[0],workloads:$workloads[0]}' >"$t/result" ;;
esac
stage=postcheck
for f in vap binding successor; do cp "$t/$f" "$t/$f.old"; done
observe
for f in vap binding successor; do cmp -s "$t/$f.old" "$t/$f"; done
if [ "$phase" = workload ]; then
    get rhizaclusters.rhiza.mrchypark.dev "$green" >"$t/after"
    jq -e --slurpfile g "$t/green" '.metadata.uid==$g[0].metadata.uid and .spec==$g[0].spec and .metadata.deletionTimestamp==null' "$t/after" >/dev/null
    get namespace "$ns" >"$t/namespace.after"
    cmp -s "$t/namespace" "$t/namespace.after"
    for kind in pods workloads; do
        mv "$t/$kind" "$t/$kind.old"
        mv "$t/$kind.binding" "$t/$kind.binding.old"
        workload_policy "$kind"
        cmp -s "$t/$kind.old" "$t/$kind"
        cmp -s "$t/$kind.binding.old" "$t/$kind.binding"
    done
fi
cat "$t/result"
