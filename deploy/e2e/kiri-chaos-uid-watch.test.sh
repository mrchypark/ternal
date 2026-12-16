#!/bin/sh
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT HUP INT TERM
mkdir "$work/bin"
cat > "$work/bin/kubectl" <<'EOF'
#!/bin/sh
[ "${MOCK_API_ERROR:-0}" = 0 ] || exit 1
case "$*" in
  *'get namespace '*) file=namespace ;;
  *'get node '*) file=node ;;
  *'get deployment '*) file=deployment ;;
  *'get service '*) file=service ;;
  *'get networkpolicy kiri-chaos-app-network-fence'*) file=app-policy ;;
  *'get networkpolicy kiri-chaos-relay-network-fence'*) file=relay-policy ;;
  *'get networkchaos '*) file=chaos ;;
  *'get pod ternal-kiri-chaos-app-20261203'*) file=app ;;
  *'get pod ternal-kiri-chaos-relay-20261203'*) file=relay ;;
  *'get pod chaos-daemon-l5225'*) file=daemon ;;
  *'get pod controller-test'*) file=controller ;;
  *) exit 1 ;;
esac
cat "$FIXTURE_DIR/$file.json"
EOF
chmod 755 "$work/bin/kubectl"
export PATH="$work/bin:$PATH" FIXTURE_DIR="$work"
export EXPECTED_NAMESPACE_UID=ns EXPECTED_NODE_UID=node EXPECTED_SERVICE_UID=service EXPECTED_SERVICE_IP=10.0.0.1
export EXPECTED_APP_NETPOL_UID=app-policy EXPECTED_RELAY_NETPOL_UID=relay-policy
export EXPECTED_APP_POD_UID=app EXPECTED_APP_POD_IP=10.0.0.2 EXPECTED_RELAY_POD_UID=relay EXPECTED_RELAY_POD_IP=10.0.0.3
export EXPECTED_CONTROLLER_DEPLOYMENT_UID=deployment EXPECTED_CONTROLLER_POD_UID=controller EXPECTED_CONTROLLER_POD_NAME=controller-test EXPECTED_DAEMON_POD_UID=daemon
EXPECTED_IMAGE_MANIFEST_SHA256=$(printf '%064d' 1)
EXPECTED_IMAGE_CONFIG_SHA256=$(printf '%064d' 2)
export EXPECTED_IMAGE_MANIFEST_SHA256 EXPECTED_IMAGE_CONFIG_SHA256
export EXPECTED_IMAGE_REF="docker.io/library/ternal-kiri-payload@sha256:$EXPECTED_IMAGE_MANIFEST_SHA256"
export EXPECTED_APP_IMAGE_ID="$EXPECTED_IMAGE_REF" EXPECTED_RELAY_IMAGE_ID="$EXPECTED_IMAGE_REF"
EXPECTED_APP_CONTAINER_ID="containerd://$(printf '%064d' 1)"
EXPECTED_RELAY_CONTAINER_ID="containerd://$(printf '%064d' 2)"
export EXPECTED_APP_CONTAINER_ID EXPECTED_RELAY_CONTAINER_ID
export EXPECTED_APP_SPEC_FILE="$work/app-expected.json" EXPECTED_RELAY_SPEC_FILE="$work/relay-expected.json"
run=kiri-chaos-20261203
ns=ternal-kiri-chaos-20261203
jq -n --arg run "$run" '{metadata:{uid:"ns",labels:{"ternal.dev/run-id":$run},annotations:{"chaos-mesh.org/inject":"enabled"}}}' > "$work/namespace.json"
jq -n '{metadata:{uid:"node"},status:{conditions:[{type:"Ready",status:"True"}]}}' > "$work/node.json"
jq -n '{metadata:{uid:"deployment"},spec:{replicas:1},status:{readyReplicas:1,availableReplicas:1,updatedReplicas:1}}' > "$work/deployment.json"
for item in controller daemon; do jq -n --arg uid "$item" '{metadata:{uid:$uid},spec:{nodeName:"kiri"},status:{phase:"Running",conditions:[{type:"Ready",status:"True"}]}}' > "$work/$item.json"; done
jq -n --arg run "$run" '{metadata:{uid:"service",labels:{"ternal.dev/run-id":$run,"ternal.dev/role":"relay"}},spec:{type:"ClusterIP",clusterIP:"10.0.0.1",selector:{"ternal.dev/run-id":$run,"ternal.dev/role":"relay"},ports:[{protocol:"TCP",port:3340,targetPort:3340}]}}' > "$work/service.json"
for role in app relay; do
  if [ "$role" = app ]; then other=relay; ingress=24382; egress=3340; ip=10.0.0.2; cid=$EXPECTED_APP_CONTAINER_ID; else other=app; ingress=3340; egress=24382; ip=10.0.0.3; cid=$EXPECTED_RELAY_CONTAINER_ID; fi
  jq -n --arg run "$run" --arg role "$role" --arg other "$other" --argjson ingress "$ingress" --argjson egress "$egress" '{metadata:{uid:($role+"-policy"),labels:{"ternal.dev/run-id":$run}},spec:{podSelector:{matchLabels:{"ternal.dev/run-id":$run,"ternal.dev/role":$role}},policyTypes:["Ingress","Egress"],ingress:[{from:[{podSelector:{matchLabels:{"ternal.dev/run-id":$run,"ternal.dev/role":$other}}}],ports:[{protocol:"TCP",port:$ingress}]}],egress:[{to:[{podSelector:{matchLabels:{"ternal.dev/run-id":$run,"ternal.dev/role":$other}}}],ports:[{protocol:"TCP",port:$egress}]}]}}' > "$work/$role-policy.json"
  jq -n --arg run "$run" --arg role "$role" --arg ip "$ip" --arg cid "$cid" --arg image "$EXPECTED_IMAGE_REF" --arg manifest "$EXPECTED_IMAGE_MANIFEST_SHA256" --arg config "$EXPECTED_IMAGE_CONFIG_SHA256" '{metadata:{uid:$role,labels:{"ternal.dev/run-id":$run,"ternal.dev/role":$role},annotations:{"ternal.dev/expected-node-uid":"node","ternal.dev/image-manifest-sha256":$manifest,"ternal.dev/image-config-sha256":$config}},spec:{nodeName:"kiri",automountServiceAccountToken:false,volumes:[{name:"fixture",emptyDir:{}},{name:"work",emptyDir:{}}],initContainers:[{name:"stage",image:$image}],containers:[{name:$role,image:$image,imagePullPolicy:"Never",env:[{name:"RELAY_SERVICE_IPV4",value:"10.0.0.1"}],volumeMounts:[{name:"fixture",mountPath:"/fixture",readOnly:true}],securityContext:(if $role=="app" then {privileged:false,allowPrivilegeEscalation:false,capabilities:{add:["NET_ADMIN"]}} else {privileged:false,allowPrivilegeEscalation:false,capabilities:{drop:["ALL"]}} end)}]},status:{phase:"Running",podIP:$ip,conditions:[{type:"Ready",status:"True"}],containerStatuses:[{name:$role,imageID:$image,containerID:$cid}]}}' > "$work/$role.json"
  cp "$work/$role.json" "$work/$role-expected.json"
done
if command -v sha256sum >/dev/null 2>&1; then
  EXPECTED_APP_SPEC_SHA256=$(sha256sum "$EXPECTED_APP_SPEC_FILE" | awk '{print $1}')
  EXPECTED_RELAY_SPEC_SHA256=$(sha256sum "$EXPECTED_RELAY_SPEC_FILE" | awk '{print $1}')
else
  EXPECTED_APP_SPEC_SHA256=$(shasum -a 256 "$EXPECTED_APP_SPEC_FILE" | awk '{print $1}')
  EXPECTED_RELAY_SPEC_SHA256=$(shasum -a 256 "$EXPECTED_RELAY_SPEC_FILE" | awk '{print $1}')
fi
export EXPECTED_APP_SPEC_SHA256 EXPECTED_RELAY_SPEC_SHA256
jq -n --arg run "$run" --arg ns "$ns" '{metadata:{uid:"chaos",namespace:$ns,labels:{"ternal.dev/run-id":$run}},spec:{action:"partition",mode:"all",direction:"both",duration:"30s",selector:{namespaces:[$ns],labelSelectors:{"ternal.dev/run-id":$run,"ternal.dev/role":"app"}},target:{mode:"all",selector:{namespaces:[$ns],labelSelectors:{"ternal.dev/run-id":$run,"ternal.dev/role":"relay"}}}},status:{conditions:[{type:"Selected",status:"True"},{type:"AllInjected",status:"True"}],experiment:{desiredPhase:"Run",containerRecords:[{id:($ns+"/ternal-kiri-chaos-app-20261203"),selectorKey:".",phase:"Injected"},{id:($ns+"/ternal-kiri-chaos-relay-20261203"),selectorKey:".Target",phase:"Injected"}]}}}' > "$work/chaos.json"
sh "$root/kiri-chaos-uid-watch.sh" check >/dev/null
if EXPECTED_IMAGE_MANIFEST_SHA256=invalid sh "$root/kiri-chaos-uid-watch.sh" check >/dev/null 2>&1; then echo 'invalid image digest accepted' >&2; exit 1; fi
if MOCK_API_ERROR=1 sh "$root/kiri-chaos-uid-watch.sh" check >/dev/null 2>&1; then echo 'API error accepted' >&2; exit 1; fi
cp "$work/app.json" "$work/app-before-uid.json"
jq '.metadata.uid="replacement"' "$work/app-before-uid.json" > "$work/app.json"
if sh "$root/kiri-chaos-uid-watch.sh" check >/dev/null 2>&1; then echo 'replacement Pod accepted' >&2; exit 1; fi
mv "$work/app-before-uid.json" "$work/app.json"
cp "$EXPECTED_APP_SPEC_FILE" "$work/spec-original.json"
jq '.spec.containers[0].image="tampered"' "$work/spec-original.json" > "$EXPECTED_APP_SPEC_FILE"
if sh "$root/kiri-chaos-uid-watch.sh" check >/dev/null 2>&1; then echo 'altered expected spec accepted' >&2; exit 1; fi
mv "$work/spec-original.json" "$EXPECTED_APP_SPEC_FILE"
cp "$work/app.json" "$work/original-app.json"
jq --arg id "sha256:$EXPECTED_IMAGE_CONFIG_SHA256" '.status.containerStatuses[0].imageID=$id' "$work/original-app.json" > "$work/app.json"
EXPECTED_APP_IMAGE_ID="sha256:$EXPECTED_IMAGE_CONFIG_SHA256" sh "$root/kiri-chaos-uid-watch.sh" check >/dev/null
mv "$work/original-app.json" "$work/app.json"
export EXPECTED_NETWORKCHAOS_UID=chaos
sh "$root/kiri-chaos-uid-watch.sh" wait-injected 1 >/dev/null
for mutation in '.spec.volumes += [{name:"bad",hostPath:{path:"/"}}]' '.spec.containers += [.spec.containers[0]]' '.spec.containers[0].volumeMounts[0].readOnly=false' '.spec.containers[0].securityContext.capabilities.add += ["SYS_ADMIN"]' '.spec.initContainers[0].image="unsafe"' '.status.containerStatuses[0].imageID="evil@sha256:" + env.EXPECTED_IMAGE_MANIFEST_SHA256' '.status.containerStatuses[0].containerID="containerd://wrong"'; do
  cp "$work/app.json" "$work/original.json"
  jq "$mutation" "$work/original.json" > "$work/app.json"
  if sh "$root/kiri-chaos-uid-watch.sh" check >/dev/null 2>&1; then echo "unexpected acceptance: $mutation" >&2; exit 1; fi
  mv "$work/original.json" "$work/app.json"
done
cp "$work/relay.json" "$work/original-relay.json"
jq '.spec.volumes += [{name:"injected-config",configMap:{name:"unexpected"}}]' "$work/original-relay.json" > "$work/relay.json"
if sh "$root/kiri-chaos-uid-watch.sh" check >/dev/null 2>&1; then echo 'unexpected relay config accepted' >&2; exit 1; fi
mv "$work/original-relay.json" "$work/relay.json"
cp "$work/chaos.json" "$work/original.json"
jq '.status.experiment.containerRecords[1].id="unrelated/pod"' "$work/original.json" > "$work/chaos.json"
if sh "$root/kiri-chaos-uid-watch.sh" wait-injected 1 >/dev/null 2>&1; then echo 'unrelated record accepted' >&2; exit 1; fi
jq '.status.experiment.containerRecords[1].selectorKey="."' "$work/original.json" > "$work/chaos.json"
if sh "$root/kiri-chaos-uid-watch.sh" wait-injected 1 >/dev/null 2>&1; then echo 'wrong selector accepted' >&2; exit 1; fi
jq '.status.conditions=[{type:"AllRecovered",status:"True"}] | .status.experiment.desiredPhase="Stop" | .status.experiment.containerRecords |= map(.phase="Not Injected")' "$work/original.json" > "$work/chaos.json"
sh "$root/kiri-chaos-uid-watch.sh" wait-recovered 1 >/dev/null
cp "$work/chaos.json" "$work/recovered.json"
jq '.status.experiment.containerRecords[0].id="unrelated/pod"' "$work/recovered.json" > "$work/chaos.json"
if sh "$root/kiri-chaos-uid-watch.sh" wait-recovered 1 >/dev/null 2>&1; then echo 'unrelated recovered record accepted' >&2; exit 1; fi
echo 'identity watcher self-check passed'
