#!/bin/sh
# Structural regression only. The isolated API-server suite must separately
# exercise the CEL expressions with real admission identities and defaults.
set -eu
d=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
fixture='{"kind":"List","items":[{"kind":"Namespace","metadata":{"name":"fixture"}},{"kind":"ValidatingAdmissionPolicy","metadata":{"name":"ternal-managed-cluster-fixture"}}]}'
overlay() {
  jq -e --arg operator "$1" --arg ns "$2" --arg installer fixture-admin --arg cluster ternal -f "$d/managed-controller.jq"
}
out=$(printf '%s\n' "$fixture" | overlay rhiza-operator fixture)
printf '%s\n' "$out" | jq -e --argjson inputList "$fixture" '
  (.items[2:] | map(select(.kind=="ValidatingAdmissionPolicy"))) as $policies |
  ([$policies[].spec.validations[].expression]|join(" ")) as $all |
  "ghcr.io/mrchypark/rhiza-operator" as $repo |
  "@sha256:6337f37d00fa8b36769416214e2bc44890c302173d4f7432276551ba4b130d9c" as $digest |
  ($all | contains("c.image in "+([$repo+$digest,$repo+":v0.1.13"+$digest]|tojson))) and
  (.items[:2] == $inputList.items) and (.items|length == 8) and
  ($policies|length == 3) and
  (all($policies[]; .spec.failurePolicy == "Fail" and
    .spec.matchConditions[0].expression == "request.namespace == \"fixture\"")) and
  ([.items[2:][]|select(.kind=="ValidatingAdmissionPolicyBinding" and .spec.validationActions==["Deny"])|.spec.policyName] == [$policies[].metadata.name]) and
  ([$policies[].spec.matchConstraints.resourceRules[].resources[]]|sort ==
    (["deployments","replicasets","statefulsets","daemonsets","pods","pods/ephemeralcontainers","deployments/scale","replicasets/scale","rhizaclusters/scale"]|sort)) and
  (["system:serviceaccount:kube-system:deployment-controller",
    "system:serviceaccount:kube-system:replicaset-controller","o.kind == \u0027Deployment\u0027",
    "o.kind == \u0027ReplicaSet\u0027",
    "!has(c.command)", "!has(c.envFrom)", "request.name == \"ternal\"", "request.resource.group",
    "request.userInfo.username == \"fixture-admin\"", "object.spec.replicas in [3, 5]"] |
    all(.[]; . as $needle | $all | contains($needle)))
' >/dev/null
reject() {
  if printf '%s\n' "$1" | overlay "$2" "$3" >/dev/null 2>&1; then
    echo "unexpected managed-controller acceptance" >&2
    exit 1
  fi
}
reject "$fixture" rhiza-managed-host fixture
reject "$fixture" rhiza-operator other
reject "$out" rhiza-operator fixture
reject '{"kind":"List","items":[{"kind":"Namespace","metadata":{"name":"fixture"}}]}' rhiza-operator fixture
# The optional second stage can only extend the original expression for one
# live writer. Actual CEL decisions require the isolated Kubernetes suite.
source_cr='[{"apiVersion":"rhiza.mrchypark.dev/v1alpha2","kind":"RhizaCluster","metadata":{"name":"ternal","namespace":"fixture","uid":"11111111-1111-1111-1111-111111111111"},"spec":{"replicas":3},"status":{"applicationInit":{"state":"Consumed"},"bootstrapPlan":{"reconfiguration":true},"genesis":{"deploymentUID":"22222222-2222-2222-2222-222222222222"}}}]'
writer='[{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"namespace":"fixture","name":"rhiza-0123456789abcdefabcd-g0","uid":"22222222-2222-2222-2222-222222222222","ownerReferences":[{"controller":true,"apiVersion":"rhiza.mrchypark.dev/v1alpha2","kind":"RhizaCluster","name":"ternal","uid":"11111111-1111-1111-1111-111111111111"}]},"spec":{"replicas":3,"template":{"spec":{"serviceAccountName":"rhiza-managed-host"}}},"status":{"readyReplicas":3}}]'
scale_patch() {
  printf '%s\n' "$out" | jq -e --argjson source "$source_cr" --argjson writer "$1" -f "$d/managed-scale-opt-in.jq"
}
patch=$(scale_patch "$writer")
# The /scale subresource cannot change the budget. Reject malformed source
# specs before authorizing it, and keep the same constraints for explicit true.
original_cr=$source_cr
source_cr=$(printf '%s\n' "$original_cr" | jq '.[0].spec.podDisruptionBudget={enabled:true}')
test "$(scale_patch "$writer")" = "$patch"
for budget in null '{"enabled":false}' '{"enabled":true,"other":1}'; do
  source_cr=$(printf '%s\n' "$original_cr" | jq --argjson b "$budget" '.[0].spec.podDisruptionBudget=$b')
  if scale_patch "$writer" >/dev/null 2>&1; then
    echo "invalid scale source budget accepted" >&2
    exit 1
  fi
done
source_cr=$original_cr
printf '%s\n' "$patch" | jq -e '
  .[1].value as $base | .[2].value as $new |
  length==3 and .[0]=={op:"test",path:"/metadata/name",value:"ternal-managed-fixed-scale-fixture"} and
  .[1].op=="test" and .[1].path==.[2].path and .[2].op=="replace" and
  ($base|contains("system:serviceaccount:fixture:rhiza-operator")|not) and
  ($new|startswith("("+$base+") || (")) and
  (["request.resource.resource == \u0027deployments\u0027","request.subResource == \u0027scale\u0027",
    "request.userInfo.username == \"system:serviceaccount:fixture:rhiza-operator\"",
    "request.name == \"rhiza-0123456789abcdefabcd-g0\"","oldObject.metadata.uid == \"22222222-2222-2222-2222-222222222222\"",
    "object.metadata.uid == oldObject.metadata.uid","oldObject.spec.replicas in [3, 4, 5]",
    "object.spec.replicas in [3, 4, 5]","object.spec.replicas in [oldObject.spec.replicas - 1, oldObject.spec.replicas + 1]"] |
    all(.[]; . as $needle | $new | contains($needle)))' >/dev/null
for change in '.[0].metadata.uid="33333333-3333-3333-3333-333333333333"' '.[0].metadata.ownerReferences[0].uid="other"' '.[0].metadata.namespace="other"' '.[0].metadata.name="rhiza-operator"' '.[0].status.readyReplicas=2' '.+.'; do
  if scale_patch "$(printf '%s\n' "$writer" | jq "$change")" >/dev/null 2>&1; then
    echo "unsafe writer accepted: $change" >&2
    exit 1
  fi
done
echo "Managed controller overlay render checks passed"
