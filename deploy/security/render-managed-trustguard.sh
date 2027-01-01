#!/bin/sh
# Provision this namespace-scoped overlay BEFORE creating a RhizaCluster.
# BASE is the original HA trustguard List generated with the single approved
# API digest and the rhiza-managed-host SA. CR is the trusted offline Helm CR.
# PROFILE is the existing immutable Secret (kubectl get secret ... -o json).
# Do not write or log the private input. Only names/digests enter admission.
set -eu
if [ "$#" -ne 5 ]; then
    echo "usage: $0 BASE.json CR.json PROFILE.json OPERATOR_SERVICE_ACCOUNT INSTALLER_USERNAME" >&2
    exit 2
fi
dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)
# Never publish a partial List when either validation stage fails. Keep the
# manifest off argv; it can exceed the kernel's per-argument size limit.
# Feed the private Secret through a pipe once. Only the public SDK contract
# and the offline CR reach the admission expression renderer.
contract=$(jq -ecn --slurpfile cr "$2" --slurpfile secret "$3" '
    if ($cr|length)==1 and ($secret|length)==1 then {cr:$cr[0],secret:$secret[0]}
    else error("one cluster and Secret required") end' | sh "$dir/../../scripts/managed-contract")
managed=$(jq -ec --slurpfile base "$1" --arg operator "$4" --arg installer "$5" -f "$dir/managed-trustguard.jq" <<EOF
$contract
EOF
)
namespace=$(jq -er '.items[0].metadata.name | strings' <<EOF
$managed
EOF
)
cluster=$(printf '%s' "$contract" | jq -er '.cr.metadata.name | strings')
exec jq -e --arg ns "$namespace" --arg operator "$4" --arg installer "$5" --arg cluster "$cluster" -f "$dir/managed-controller.jq" <<EOF
$managed
EOF
