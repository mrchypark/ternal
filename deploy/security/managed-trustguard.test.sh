#!/bin/sh
# Exercise the opt-in overlay with the actual HA guard base and Helm workload.
set -eu
d=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
root=$(CDPATH='' cd -- "$d/../.." && pwd -P)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
digest=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
img=ghcr.io/mrchypark/ternal@$digest
python3 "$d/render_trustguard.py" --namespace fixture --service-account rhiza-managed-host \
  --anchor-service-account recovery --anchor-configmap trust --cluster-id fixture \
  --approved-api-image "$img" --data-mode ha --provider s3 --endpoint store.invalid:9000 \
  --bucket archive --prefix managed/fixture >"$tmp/base"
helm template ternal "$root/deploy/helm/ternal" --namespace fixture --show-only templates/operator-cluster.yaml \
  --set image.digest="$digest" --set data.mode=ha,data.clusterID=fixture,data.trustAnchorConfigMap=trust \
  --set data.objectStore.provider=s3,data.objectStore.endpoint=store.invalid:9000,data.objectStore.bucket=archive \
  --set secrets.existingSecret=app,serviceAccountName=rhiza-managed-host \
  --set operator.enabled=true,operator.guardOnly=true,operator.automaticRecovery=A,operator.runtimeProfileSecret=ternal-profile >"$tmp/helm"
yq -o=json . "$tmp/helm" >"$tmp/cr"
jq -n --arg image "$img" '{kind:"Secret",immutable:true,metadata:{name:"ternal-profile",namespace:"fixture"},data:{"runtime.json":({
  InitImage:"ghcr.io/mrchypark/rhiza-operator@sha256:6337f37d00fa8b36769416214e2bc44890c302173d4f7432276551ba4b130d9c",
  ApplicationProtocol:"rhiza-managed-request-append-only/v1",EvidenceFormat:"rhiza-managed-request-append-only/v1",
  PeerPort:9090,ProfileSecretName:"ternal-profile",Service:"ternal",WriterImage:$image,
  Policy:{failureGraceSeconds:60,cooldownSeconds:600,maxRecoveriesPerDay:1},
  Storage:{enable_reconfiguration:true,admin_token:"test-non-disclosure-long-credential-fixture-only",
    objstore_provider:"s3",objstore_endpoint:"store.invalid:9000",objstore_bucket:"archive",
    objstore_prefix:"managed/fixture",objstore_durability:"before-ack"}}|tojson|@base64)}}' >"$tmp/profile"
render() {
    sh "$d/render-managed-trustguard.sh" "$tmp/base" "$tmp/cr" "$1" "${2-rhiza-operator}" kubernetes-admin
}
render "$tmp/profile" >"$tmp/out"
jq -e '[.items[]|select(.kind=="ValidatingAdmissionPolicy" and .metadata.name=="ternal-managed-cluster-fixture")|
    .spec.validations[0].expression|select((contains("rhiza-operator")|not) and
        contains("!has(object.spec.podDisruptionBudget)"))]|length==1' "$tmp/out" >/dev/null
jq '.metadata.uid="11111111-1111-1111-1111-111111111111" |
    .status={applicationInit:{state:"Consumed"},authority:{pendingWrite:false}}' "$tmp/cr" >"$tmp/source"
jq '{kind:"Service",apiVersion:"v1",metadata:{namespace:.metadata.namespace,name:.metadata.name,
    uid:"22222222-2222-2222-2222-222222222222",annotations:{"rhiza.mrchypark.dev/embedded-guard-armed":("a"*64)}},
    spec:{selector:{"rhiza.mrchypark.dev/cluster-uid":.metadata.uid,"rhiza.mrchypark.dev/generation":"0"}}}' "$tmp/source" >"$tmp/service"
sh "$d/managed-live-filters.test.sh" "$tmp"
recovery() {
    jq -e --slurpfile source "$tmp/source" --slurpfile service "$1" -f "$d/managed-recovery-opt-in.jq" "$tmp/out"
}
budget_gate='has(object.spec.podDisruptionBudget) && has(object.spec.podDisruptionBudget.enabled) && object.spec.podDisruptionBudget.enabled == true'
jq '.spec.podDisruptionBudget={enabled:true}' "$tmp/cr" >"$tmp/explicit"
jq '.spec.podDisruptionBudget={enabled:true}' "$tmp/source" >"$tmp/explicit-source"
sh "$d/render-managed-trustguard.sh" "$tmp/base" "$tmp/explicit" "$tmp/profile" rhiza-operator kubernetes-admin >"$tmp/explicit-out"
jq -e --slurpfile source "$tmp/explicit-source" --slurpfile service "$tmp/service" \
    -f "$d/managed-recovery-opt-in.jq" "$tmp/explicit-out" >"$tmp/explicit-recovery"
jq -e --arg gate "$budget_gate" 'all(.policy[1].value.validations[0].expression,.policy[-1].value;
    contains(" && "+$gate+" && ") and (contains("!has(object.spec.podDisruptionBudget)")|not))' "$tmp/explicit-recovery" >/dev/null
sh "$d/managed-live-filters.test.sh" "$tmp" "$budget_gate"
for pair in "source explicit-out" "explicit-source out"; do
    if jq -e --slurpfile source "$tmp/${pair% *}" --slurpfile service "$tmp/service" \
        -f "$d/managed-recovery-opt-in.jq" "$tmp/${pair#* }" >"$tmp/partial" 2>/dev/null || test -s "$tmp/partial"; then
        echo "accepted drift from approved podDisruptionBudget" >&2
        exit 1
    fi
done
for budget in '{"enabled":false}' null '{}' true '[]' '{"enabled":"true"}' '{"enabled":true,"other":true}'; do
    jq --argjson budget "$budget" '.spec.podDisruptionBudget=$budget' "$tmp/cr" > "$tmp/budget-cr"
    jq --argjson budget "$budget" '.spec.podDisruptionBudget=$budget' "$tmp/source" > "$tmp/budget-source"
    if sh "$d/render-managed-trustguard.sh" "$tmp/base" "$tmp/budget-cr" "$tmp/profile" rhiza-operator kubernetes-admin >"$tmp/partial" 2>/dev/null || test -s "$tmp/partial"; then
        echo "accepted unsupported podDisruptionBudget in initial CR" >&2
        exit 1
    fi
    if jq -e --slurpfile source "$tmp/budget-source" --slurpfile service "$tmp/service" \
        -f "$d/managed-recovery-opt-in.jq" "$tmp/out" >"$tmp/partial" 2>/dev/null || test -s "$tmp/partial"; then
        echo "accepted unsupported podDisruptionBudget in recovery source" >&2
        exit 1
    fi
done
recovery "$tmp/service" | jq -e '.binding[-1].value=={name:"ternal",namespace:"fixture",parameterNotFoundAction:"Deny"} and
    (.policy[-1].value|contains("system:serviceaccount:fixture:rhiza-operator") and
     contains("!has(object.spec.podDisruptionBudget)") and
     contains("11111111-1111-1111-1111-111111111111") and contains("22222222-2222-2222-2222-222222222222") and
     contains("params.metadata.annotations[\u0027rhiza.mrchypark.dev/recovery-source\u0027] == \"11111111-1111-1111-1111-111111111111\"") and
     contains("object.metadata.annotations[\u0027rhiza.mrchypark.dev/recovery-source\u0027].substring(0,40)"))' >/dev/null
for change in '.spec.selector["rhiza.mrchypark.dev/cluster-uid"]=.metadata.uid' 'del(.metadata.annotations)' \
              '.metadata.annotations["rhiza.mrchypark.dev/recovery-cutover"]="unexpected"'; do
    jq "$change" "$tmp/service" >"$tmp/bad-service"
    if recovery "$tmp/bad-service" >"$tmp/partial" 2>/dev/null || test -s "$tmp/partial"; then
        echo "recovery opt-in accepted mismatched Service" >&2
        exit 1
    fi
done
jq -e '[
    .items[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name | startswith("ternal-trustguard-api-"))) |
    .spec.validations as $v |
    ([$v[] | select(.message=="managed trustguard: invalid official initializer") |
      .expression | select(contains("!has(c.lifecycle)"))] | length)==1 and
    ([$v[] | select(.message=="managed trustguard: invalid managed application") |
      .expression | select(contains("has(c.lifecycle) && !has(c.lifecycle.postStart) && !has(c.lifecycle.stopSignal) && has(c.lifecycle.preStop) && !has(c.lifecycle.preStop.exec) && !has(c.lifecycle.preStop.httpGet) && !has(c.lifecycle.preStop.tcpSocket) && has(c.lifecycle.preStop.sleep) && c.lifecycle.preStop.sleep.seconds == 5 && !has(c.envFrom)"))] | length)==1
  ] == [true,true]' "$tmp/out" >/dev/null
jq -e '([.items[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name | startswith("ternal-trustguard-api-"))) |
    .spec.validations | map(.expression) | join(" ") |
    select(contains("rhiza-prepare-identity") and contains("rhiza-await-bootstrap-plan") and
      ([scan("string[(]variables[.]clusterUID[)]")]|length)==3 and
      contains("request.userInfo.username") and contains("--verify-guard-pin-access") and
      contains("variables.localInitContainers.size() == 2") and contains("rhiza-managed-host"))] | length)==2
    and (tostring|contains("test-non-disclosure")|not)
    and (["operator-pod","operator-workload","fixed-scale"] as $guards |
      .items as $items | all($guards[]; ("ternal-managed-"+.+"-fixture") as $n |
        ([$items[] | select(.kind=="ValidatingAdmissionPolicy" and .metadata.name==$n and .spec.failurePolicy=="Fail")]|length)==1 and
        ([$items[] | select(.kind=="ValidatingAdmissionPolicyBinding" and .spec.policyName==$n and .spec.validationActions==["Deny"])]|length)==1))' "$tmp/out" >/dev/null
if render "$tmp/profile" wrong-operator >"$tmp/partial" 2>/dev/null || test -s "$tmp/partial"; then
    echo "operator overlay failure did not fail closed" >&2
    exit 1
fi
for change in '.immutable=false' '.metadata.name="alternate"' '.data["runtime.json"] |= (@base64d|fromjson|.InitImage="untrusted"|tojson|@base64)' '.data["runtime.json"] |= (@base64d|fromjson|.WriterImage="untrusted"|tojson|@base64)' \
    '.data["runtime.json"] |= (@base64d|fromjson|.PeerPort=3000|tojson|@base64)' \
    '.data["runtime.json"] |= (@base64d|fromjson|.Storage.objstore_durability="async"|tojson|@base64)' \
    '.data["runtime.json"] |= (@base64d|fromjson|del(.Storage.objstore_durability)|tojson|@base64)' \
    '.data["runtime.json"] |= (@base64d|fromjson|.EmbeddedRuntime=true|tojson|@base64)' \
    '.data["runtime.json"] |= (@base64d|fromjson|.GuardOnly={}|tojson|@base64)' \
    '.data["runtime.json"] |= (@base64d|fromjson|.Unsupported=true|tojson|@base64)'; do
    jq "$change" "$tmp/profile" >"$tmp/bad"
    if render "$tmp/bad" >"$tmp/partial" 2>"$tmp/error" || test -s "$tmp/partial" || grep -q test-non-disclosure "$tmp/error"; then
        echo "accepted invalid managed profile: $change" >&2
        exit 1
    fi
done
echo 'Managed trustguard render checks passed'
