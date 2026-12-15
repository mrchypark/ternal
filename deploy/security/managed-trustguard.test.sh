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
  EmbeddedRuntime:true, InitImage:"ghcr.io/mrchypark/rhiza-operator@sha256:c7e6734e26f7d94c9ae7294e41944fbb548de95f4be8f2d7645c718ae12c972a",
  ProfileSecretName:"ternal-profile", GuardOnly:{Version:"before-ack-guard-v1",Service:"ternal",WriterImage:$image},
  Storage:{admin_token:"test-non-disclosure",objstore_durability:"before-ack"}}|tojson|@base64)}}' >"$tmp/profile"
render() {
    sh "$d/render-managed-trustguard.sh" "$tmp/base" "$tmp/cr" "$1" "${2-rhiza-operator}" kubernetes-admin
}
render "$tmp/profile" >"$tmp/out"
jq -e '([.items[] | select(.kind=="ValidatingAdmissionPolicy" and (.metadata.name | startswith("ternal-trustguard-api-"))) |
    .spec.validations | map(.expression) | join(" ") |
    select(contains("rhiza-prepare-identity") and contains("rhiza-await-bootstrap-plan") and
      ([scan("string[(]variables[.]clusterUID[)]")]|length)==2 and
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
for change in '.immutable=false' '.metadata.name="alternate"' '.data["runtime.json"] |= (@base64d|fromjson|.InitImage="untrusted"|tojson|@base64)' '.data["runtime.json"] |= (@base64d|fromjson|.GuardOnly.WriterImage="untrusted"|tojson|@base64)'; do
    jq "$change" "$tmp/profile" >"$tmp/bad"
    if render "$tmp/bad" >"$tmp/partial" 2>/dev/null || test -s "$tmp/partial"; then
        echo "accepted invalid managed profile: $change" >&2
        exit 1
    fi
done
echo 'Managed trustguard render checks passed'
