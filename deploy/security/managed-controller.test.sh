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
  (.items[:2] == $inputList.items) and (.items|length == 8) and
  ($policies|length == 3) and
  (all($policies[]; .spec.failurePolicy == "Fail" and
    .spec.matchConditions[0].expression == "request.namespace == \"fixture\"")) and
  ([.items[2:][]|select(.kind=="ValidatingAdmissionPolicyBinding" and .spec.validationActions==["Deny"])|.spec.policyName] == [$policies[].metadata.name]) and
  ([$policies[].spec.matchConstraints.resourceRules[].resources[]]|sort ==
    (["deployments","replicasets","statefulsets","daemonsets","pods","pods/ephemeralcontainers","deployments/scale","replicasets/scale","rhizaclusters/scale"]|sort)) and
  (["system:serviceaccount:kube-system:deployment-controller",
    "system:serviceaccount:kube-system:replicaset-controller","o.kind == \u0027Deployment\u0027",
    "o.kind == \u0027ReplicaSet\u0027","rhiza-operator@sha256:0925789631914b6eb31e2230c8fc27026bf34d0bdf28edaa0385de3811c687db",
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
echo "Managed controller overlay render checks passed"
