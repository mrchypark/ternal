# Dedicated, initially empty namespace. Preserve every ordinary trustguard
# validation; substitute only the Local initializer rule for the managed SA.
def check($ok; $why): if $ok then . else error($why) end;
def pin: "ghcr.io/mrchypark/rhiza-operator@sha256:c7e6734e26f7d94c9ae7294e41944fbb548de95f4be8f2d7645c718ae12c972a";
def target: "^rhiza-dr-[0-9a-f]{40}$";
def sa: "rhiza-managed-host";
def vap: "ValidatingAdmissionPolicy";
def val($expr;$why): {expression:$expr,message:("managed trustguard: "+$why)};
def variable($name;$expr): {name:$name,expression:$expr};
def envpin($e;$path):
  $e.name as $n | "\($path).name == \($n|tojson) && " +
  (if $e.valueFrom.secretKeyRef then
    $e.valueFrom.secretKeyRef as $ref |
    "!has(\($path).value) && \($path).valueFrom.secretKeyRef.name == \($ref.name|tojson) && \($path).valueFrom.secretKeyRef.key == \($ref.key|tojson) && !has(\($path).valueFrom.secretKeyRef.optional)"
  else "!has(\($path).valueFrom) && (has(\($path).value) ? \($path).value : '') == \(($e.value // "")|tojson)" end);
def owner($kind;$api;$parent):
  "has(object.metadata.ownerReferences) && object.metadata.ownerReferences.size() == 1 && object.metadata.ownerReferences.all(o, o.controller == true && o.kind == '\($kind)' && o.apiVersion == '\($api)' && o.uid != '' && (\($parent)))";
def identity($pod;$op):
  if $pod then
    "request.userInfo.username == 'system:serviceaccount:kube-system:replicaset-controller' && (!has(request.subResource) || request.subResource == '') && " +
    owner("ReplicaSet";"apps/v1";"o.name.matches('^rhiza-[0-9a-f]{20}-g0-[a-z0-9]+$') && object.metadata.generateName == o.name + '-'")
  else
    "((request.resource.resource == 'deployments' && request.userInfo.username == \($op|tojson) && object.metadata.name.matches('^rhiza-[0-9a-f]{20}-g0$') && " +
    owner("RhizaCluster";"rhiza.mrchypark.dev/v1alpha2";"o.name == variables.clusterName && o.uid == variables.clusterUID") +
    ") || (request.resource.resource == 'replicasets' && request.userInfo.username == 'system:serviceaccount:kube-system:deployment-controller' && " +
    owner("Deployment";"apps/v1";"o.name.matches('^rhiza-[0-9a-f]{20}-g0$') && object.metadata.name.startsWith(o.name + '-')") + "))"
  end;
def common:
  "!has(c.envFrom) && !has(c.lifecycle) && !has(c.livenessProbe) && !has(c.startupProbe) && !has(c.restartPolicy) && !has(c.workingDir) && !has(c.volumeDevices) && !has(c.stdin) && !has(c.tty) && c.terminationMessagePath == '/dev/termination-log' && c.terminationMessagePolicy == 'File' && c.securityContext.allowPrivilegeEscalation == false && c.securityContext.readOnlyRootFilesystem && c.securityContext.capabilities.drop == ['ALL'] && !has(c.securityContext.capabilities.add) && !has(c.securityContext.privileged) && !has(c.securityContext.runAsUser) && !has(c.securityContext.runAsGroup) && !has(c.securityContext.runAsNonRoot) && !has(c.securityContext.procMount) && !has(c.securityContext.seccompProfile) && !has(c.securityContext.seLinuxOptions) && c.volumeMounts.all(m, !has(m.subPath) && !has(m.subPathExpr) && !has(m.mountPropagation) && !has(m.recursiveReadOnly))";
def fields:
  "c.env[0].name == 'POD_UID' && c.env[0].valueFrom.fieldRef.fieldPath == 'metadata.uid' && c.env[1].name == 'POD_NAME' && c.env[1].valueFrom.fieldRef.fieldPath == 'metadata.name' && c.env[2].name == 'POD_NAMESPACE' && c.env[2].valueFrom.fieldRef.fieldPath == 'metadata.namespace' && c.env[3].name == 'RHIZA_CLUSTER_NAME' && c.env[3].value == variables.clusterName";
def mounts($pod;$extra):
  "c.volumeMounts.size() == \(1+$extra+(if $pod then 1 else 0 end)) && c.volumeMounts.exists(m, m.name == 'rhiza-data' && m.mountPath == '/var/lib/rhiza' && !has(m.readOnly))" +
  (if $pod then " && c.volumeMounts.exists(m, m.name == variables.serviceAccountVolumes[0].name && m.mountPath == '/var/run/secrets/kubernetes.io/serviceaccount' && m.readOnly)" else "" end);
def managed($c;$profile;$op;$pod):
  ($c.spec.workload.podTemplate.spec.containers[0]) as $app |
  ($c.spec.workload.podTemplate.spec.volumes // []) as $ca |
  (if $pod then "object.spec" else "object.spec.template.spec" end) as $ps |
  (if $pod then "object.metadata" else "object.spec.template.metadata" end) as $meta |
  .spec.variables += [
    variable("host";$ps),
    variable("managed";"has(variables.host.serviceAccountName) && variables.host.serviceAccountName == 'rhiza-managed-host'"),
    variable("clusterUID";"\($meta).labels['rhiza.mrchypark.dev/cluster-uid']"),
    variable("clusterName";"variables.localInitContainers[0].env[3].value"),
    variable("replacement";"variables.clusterName.matches('\(target)')"),
    variable("client";"variables.host.containers[0]")] |
  .spec.validations[-1] |= (check(.message|startswith("Local recovery requires"); "base guard contract changed") |
    .expression = "variables.managed || (" + .expression + ")") |
  .spec.validations += ([
    val(identity($pod;$op);"untrusted creator or controller owner chain"),
    val("variables.clusterUID.matches('^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$') && \($meta).labels['rhiza.mrchypark.dev/generation'] == '0' && (variables.clusterName == \($c.metadata.name|tojson) || variables.replacement)";"invalid managed identity"),
    val("variables.host.automountServiceAccountToken && !has(variables.host.hostNetwork) && !has(variables.host.hostIPC) && !has(variables.host.hostPID) && !has(variables.host.shareProcessNamespace) && !has(variables.host.hostAliases) && !has(variables.host.dnsConfig) && variables.host.dnsPolicy == 'ClusterFirst' && !has(variables.host.runtimeClassName) && !has(variables.host.ephemeralContainers) && variables.host.securityContext.runAsNonRoot && variables.host.securityContext.runAsUser == 65532 && variables.host.securityContext.runAsGroup == 65532 && variables.host.securityContext.fsGroup == 65532 && variables.host.securityContext.seccompProfile.type == 'RuntimeDefault' && !has(variables.host.securityContext.sysctls)";"unsafe managed pod settings"),
    val("variables.localInitContainers.size() == 2 && variables.localInitContainers[0].name == 'rhiza-prepare-identity' && variables.localInitContainers[1].name == 'rhiza-await-bootstrap-plan' && variables.localInitContainers.all(c, c.image == '\(pin)' && c.command == ['/usr/local/bin/rhiza-ha-init'] && !has(c.readinessProbe) && !has(c.ports) && c.env.size() == 4 && \(fields) && \(common) && \(mounts($pod;0)))";"invalid official initializer"),
    val("variables.localInitContainers[0].args == ['prepare-identity','--cr-uid',string(variables.clusterUID),'--generation','0','--pod-uid','$(POD_UID)','--identity-file','/var/lib/rhiza/identity.json','--termination-message','/dev/termination-log'] + (variables.replacement ? ['--verify-guard-pin-access'] : []) && variables.localInitContainers[1].args == ['await-bootstrap-plan','--cr-uid',string(variables.clusterUID),'--generation','0','--pod-uid','$(POD_UID)','--identity-file','/var/lib/rhiza/identity.json']";"invalid initializer arguments"),
    val("variables.host.volumes.size() == \(3+($ca|length)+(if $pod then 1 else 0 end)) && variables.serviceAccountVolumes.size() == \(if $pod then 1 else 0 end) && variables.host.volumes.exists(v, v.name == 'rhiza-data' && has(v.emptyDir)) && variables.host.volumes.exists(v, v.name == 'tmp' && has(v.emptyDir)) && variables.host.volumes.exists(v, v.name == 'rhiza-runtime-profile' && v.secret.secretName == \($profile|tojson) && v.secret.defaultMode == 288 && v.secret.items.size() == 1 && v.secret.items[0].key == 'runtime.json' && v.secret.items[0].path == 'runtime.json' && !has(v.secret.optional))" +
      (if ($ca|length)==1 then " && variables.host.volumes.exists(v, v.name == 'oidc-ca' && v.configMap.name == \($ca[0].configMap.name|tojson) && !has(v.configMap.items))" else "" end);"unsafe managed volume source"),
    val("variables.host.containers.size() == 1 && variables.apiContainers.size() == 1 && variables.apiContainers.all(c, c.name == 'ternal-api' && c.image == \($app.image|tojson) && !has(c.command) && !has(c.args) && c.readinessProbe.httpGet.path == '/ready' && c.readinessProbe.httpGet.port == 3000 && !has(c.readinessProbe.httpGet.host) && !has(c.readinessProbe.httpGet.httpHeaders) && \(common) && \(mounts($pod;2+($ca|length))) && c.volumeMounts.exists(m,m.name == 'tmp' && m.mountPath == '/tmp' && !has(m.readOnly)) && c.volumeMounts.exists(m,m.name == 'rhiza-runtime-profile' && m.mountPath == '/etc/rhiza/managed' && m.readOnly)" +
      (if ($ca|length)==1 then " && c.volumeMounts.exists(m,m.name == 'oidc-ca' && m.mountPath == '/etc/local-ca' && m.readOnly)" else "" end) + ")";"invalid managed application"),
    val("variables.apiContainers.all(c, c.env.size() == \(6+($app.env|length)) && \(fields) && c.env[4].name == 'RHIZA_CLUSTER_UID' && c.env[4].value == variables.clusterUID && c.env[c.env.size()-1].name == 'RHIZA_GENERATION_GUARD' && c.env[c.env.size()-1].value == 'before-ack-guard-v1')";"invalid guard identity"),
    ($app.env | to_entries[] | val(envpin(.value;"variables.client.env[\(.key+5)]");"unexpected application configuration"))
  ] | map(.expression = "!variables.managed || (" + .expression + ")"));
def scope($id;$ns;$group;$version;$resource;$operations;$expr):
  {apiVersion:"admissionregistration.k8s.io/v1",kind:vap,metadata:{name:$id},
   spec:{failurePolicy:"Fail",matchConstraints:{resourceRules:[{apiGroups:[$group],apiVersions:[$version],operations:$operations,resources:[$resource],scope:"Namespaced"}]},
    matchConditions:[{name:"owned-namespace",expression:"request.namespace == \($ns|tojson)"}],
    validations:[val($expr;"protected managed resource")]}},
  {apiVersion:"admissionregistration.k8s.io/v1",kind:"ValidatingAdmissionPolicyBinding",metadata:{name:($id+"-binding")},spec:{policyName:$id,validationActions:["Deny"]}};
check(($base|length)==1 and ($cr|length)==1 and ($secret|length)==1;"one input each required")
| $cr[0] as $c | $secret[0] as $s | $c.metadata.namespace as $ns
| (try ($s.data["runtime.json"] | @base64d | fromjson) catch error("invalid private runtime profile")) as $p
| $c.spec.workload.podTemplate.spec.containers[0] as $app
| check($c.apiVersion=="rhiza.mrchypark.dev/v1alpha2" and $c.kind=="RhizaCluster" and $c.spec.replicas==3 and $c.spec.genesisIntent=="Create" and ($c.metadata.name|startswith("rhiza-dr-")|not) and ($c.spec.workload.podTemplate.spec.containers|length)==1 and $app.name=="ternal-api" and ($app.image|test("^ghcr.io/mrchypark/ternal@sha256:[a-f0-9]{64}$")) and ($app.env|any(.name=="TERNAL_GUARD_SERVICE" and .value==$c.metadata.name)) and ($app.env|any(.name=="TERNAL_DATA_LOCAL" and .value=="1")|not) and (($c.spec.workload.podTemplate.spec.volumes // [])|length)<=1;"expected guarded Ternal cluster")
| check($s.immutable==true and $s.metadata.namespace==$ns and $s.metadata.name==$c.spec.runtimeProfileRef.name and $c.spec.runtimeProfileRef.key=="runtime.json" and $p.ProfileSecretName==$s.metadata.name and $p.EmbeddedRuntime==true and $p.InitImage==pin and $p.GuardOnly.WriterImage==$app.image and $p.GuardOnly.Service==$c.metadata.name and $p.GuardOnly.Version=="before-ack-guard-v1" and ($p.GuardOnly|has("SQLSecret")|not) and $p.Storage.objstore_durability=="before-ack";"expected immutable embedded BeforeAck profile")
| check(($operator|test("^[a-z0-9][-a-z0-9.]*$")) and $operator!=sa and ($installer|length)>0;"invalid identity")
| ("system:serviceaccount:"+$ns+":"+$operator) as $op
| $base[0] | check(.kind=="List" and .items[0].kind=="Namespace" and .items[0].metadata.name==$ns and .items[1].data.clusterID==$c.spec.logicalID and .items[3].subjects[0].name==sa and ([.items[]|select(.kind==vap and (.metadata.name|startswith("ternal-trustguard-api-")))]|length)==2;"expected dedicated HA guard base")
| check((.items[1].metadata.name as $anchor | $app.env | any(.name=="TERNAL_TRUST_ANCHOR_CONFIGMAP" and .value==$anchor)) and ($c.spec.automaticRecovery|IN("A","B","OFF")) and ($c.spec.persistentVolume==null) and ($c.spec.applicationProtocol=="rhiza-managed-request-append-only/v1"); "invalid trust or recovery policy")
| .items |= map(if .kind==vap and (.metadata.name|startswith("ternal-trustguard-api-")) then managed($c;$s.metadata.name;$op;(.metadata.name|startswith("ternal-trustguard-api-pods-"))) else . end)
| .items += [
    scope("ternal-managed-profile-"+$ns;$ns;"";"v1";"secrets";["CREATE","UPDATE","DELETE"];
       "request.name != \($s.metadata.name|tojson)"),
    scope("ternal-managed-cluster-"+$ns;$ns;"rhiza.mrchypark.dev";"v1alpha2";"rhizaclusters";["CREATE","UPDATE","DELETE"];
       "request.operation == 'CREATE' && object.spec.logicalID == \($c.spec.logicalID|tojson) && object.spec.runtimeProfileRef.name == \($s.metadata.name|tojson) && object.spec.runtimeProfileRef.key == 'runtime.json' && object.spec.replicas == 3 && object.spec.applicationProtocol == 'rhiza-managed-request-append-only/v1' && object.spec.genesisIntent == 'Create' && !has(object.spec.persistentVolume) && ((request.name == \($c.metadata.name|tojson) && request.userInfo.username == \($installer|tojson) && object.spec.automaticRecovery == \($c.spec.automaticRecovery|tojson)) || (request.name.matches('\(target)') && request.userInfo.username == \($op|tojson) && object.spec.automaticRecovery == 'OFF'))")
]
