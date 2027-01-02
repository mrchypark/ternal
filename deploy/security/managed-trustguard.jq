# Dedicated, initially empty namespace. Preserve every ordinary trustguard
# validation; substitute only the Local initializer rule for the managed SA.
def check($ok; $why): if $ok then . else error($why) end;
def pin: "ghcr.io/mrchypark/rhiza-operator@sha256:6337f37d00fa8b36769416214e2bc44890c302173d4f7432276551ba4b130d9c";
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
# Only the GuardOnly application receives this operator-injected hook.
def guardLifecycle:
  "has(c.lifecycle) && !has(c.lifecycle.postStart) && !has(c.lifecycle.stopSignal) && " +
  "has(c.lifecycle.preStop) && !has(c.lifecycle.preStop.exec) && !has(c.lifecycle.preStop.httpGet) && " +
  "!has(c.lifecycle.preStop.tcpSocket) && has(c.lifecycle.preStop.sleep) && c.lifecycle.preStop.sleep.seconds == 5";
def common:
  "!has(c.envFrom) && !has(c.livenessProbe) && !has(c.startupProbe) && !has(c.restartPolicy) && !has(c.workingDir) && !has(c.volumeDevices) && !has(c.stdin) && !has(c.tty) && c.terminationMessagePath == '/dev/termination-log' && c.terminationMessagePolicy == 'File' && c.securityContext.allowPrivilegeEscalation == false && c.securityContext.readOnlyRootFilesystem && c.securityContext.capabilities.drop == ['ALL'] && !has(c.securityContext.capabilities.add) && !has(c.securityContext.privileged) && !has(c.securityContext.runAsUser) && !has(c.securityContext.runAsGroup) && !has(c.securityContext.runAsNonRoot) && !has(c.securityContext.procMount) && !has(c.securityContext.seccompProfile) && !has(c.securityContext.seLinuxOptions) && c.volumeMounts.all(m, !has(m.subPath) && !has(m.subPathExpr) && !has(m.mountPropagation) && !has(m.recursiveReadOnly))";
def fields($sdk):
  ($sdk.init[0].env | to_entries | map(
    "c.env[\(.key)]" as $e |
    "\($e).name == \(.value.name|tojson) && " +
    (if .key==3 then "\($e).value == variables.clusterName && !has(\($e).valueFrom)"
     else "!has(\($e).value) && \($e).valueFrom.fieldRef.fieldPath == \(.value.valueFrom.fieldRef.fieldPath|tojson)" end)) | join(" && "));
def argv($args;$uid):
  "[" + ($args | map(if .==$uid then "string(variables.clusterUID)" else tojson end) | join(",")) + "]";
def initializer($sdk;$i):
  $sdk.init[$i] as $a | $sdk.target[$i] as $b |
  "variables.localInitContainers[\($i)]" as $c |
  "\($c).name == \($a.name|tojson) && \($c).command == \($a.command|tojson) && \($c).args == " +
  (if $a.args==$b.args then argv($a.args;$sdk.uid)
   else "(variables.replacement ? \(argv($b.args;$sdk.uid)) : \(argv($a.args;$sdk.uid)))" end);
def mounts($pod;$extra):
  "c.volumeMounts.size() == \(1+$extra+(if $pod then 1 else 0 end)) && c.volumeMounts.exists(m, m.name == 'rhiza-data' && m.mountPath == '/var/lib/rhiza' && !has(m.readOnly))" +
  (if $pod then " && c.volumeMounts.exists(m, m.name == variables.serviceAccountVolumes[0].name && m.mountPath == '/var/run/secrets/kubernetes.io/serviceaccount' && m.readOnly)" else "" end);
def managed($c;$profile;$op;$pod;$sdk):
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
    val("variables.localInitContainers.size() == 2 && variables.localInitContainers.all(c, c.image == '\(pin)' && !has(c.readinessProbe) && !has(c.ports) && c.env.size() == 4 && \(fields($sdk)) && !has(c.lifecycle) && \(common) && \(mounts($pod;0)))";"invalid official initializer"),
    val(initializer($sdk;0)+" && "+initializer($sdk;1);"invalid initializer arguments"),
    val("variables.host.volumes.size() == \(3+($ca|length)+(if $pod then 1 else 0 end)) && variables.serviceAccountVolumes.size() == \(if $pod then 1 else 0 end) && variables.host.volumes.exists(v, v.name == 'rhiza-data' && has(v.emptyDir)) && variables.host.volumes.exists(v, v.name == 'tmp' && has(v.emptyDir)) && variables.host.volumes.exists(v, v.name == 'rhiza-runtime-profile' && v.secret.secretName == \($profile|tojson) && v.secret.defaultMode == 288 && v.secret.items.size() == 1 && v.secret.items[0].key == 'runtime.json' && v.secret.items[0].path == 'runtime.json' && !has(v.secret.optional))" +
      (if ($ca|length)==1 then " && variables.host.volumes.exists(v, v.name == 'oidc-ca' && v.configMap.name == \($ca[0].configMap.name|tojson) && !has(v.configMap.items))" else "" end);"unsafe managed volume source"),
    val("variables.host.containers.size() == 1 && variables.apiContainers.size() == 1 && variables.apiContainers.all(c, c.name == 'ternal-api' && c.image == \($app.image|tojson) && !has(c.command) && !has(c.args) && c.readinessProbe.httpGet.path == '/ready' && c.readinessProbe.httpGet.port == 3000 && !has(c.readinessProbe.httpGet.host) && !has(c.readinessProbe.httpGet.httpHeaders) && \(guardLifecycle) && \(common) && \(mounts($pod;2+($ca|length))) && c.volumeMounts.exists(m,m.name == 'tmp' && m.mountPath == '/tmp' && !has(m.readOnly)) && c.volumeMounts.exists(m,m.name == 'rhiza-runtime-profile' && m.mountPath == '/etc/rhiza/managed' && m.readOnly)" +
      (if ($ca|length)==1 then " && c.volumeMounts.exists(m,m.name == 'oidc-ca' && m.mountPath == '/etc/local-ca' && m.readOnly)" else "" end) + ")";"invalid managed application"),
    val("variables.apiContainers.all(c, c.env.size() == \(6+($app.env|length)) && \(fields($sdk)) && c.env[4].name == \($sdk.uidEnv.name|tojson) && c.env[4].value == variables.clusterUID && c.env[c.env.size()-1].name == \($sdk.guardEnv.name|tojson) && c.env[c.env.size()-1].value == \($sdk.guardEnv.value|tojson))";"invalid guard identity"),
    ($app.env | to_entries[] | val(envpin(.value;"variables.client.env[\(.key+5)]");"unexpected application configuration"))
  ] | map(.expression = "!variables.managed || (" + .expression + ")"));
def scope($id;$ns;$group;$version;$resource;$operations;$expr):
  {apiVersion:"admissionregistration.k8s.io/v1",kind:vap,metadata:{name:$id},
   spec:{failurePolicy:"Fail",matchConstraints:{resourceRules:[{apiGroups:[$group],apiVersions:[$version],operations:$operations,resources:[$resource],scope:"Namespaced"}]},
    matchConditions:[{name:"owned-namespace",expression:"request.namespace == \($ns|tojson)"}],
    validations:[val($expr;"protected managed resource")]}},
  {apiVersion:"admissionregistration.k8s.io/v1",kind:"ValidatingAdmissionPolicyBinding",metadata:{name:($id+"-binding")},spec:{policyName:$id,validationActions:["Deny"]}};
check(($base|length)==1;"one base required")
| . as $sdk | .cr as $c | $c.metadata.namespace as $ns
| (if ($c.spec|has("podDisruptionBudget")|not) then "!has(object.spec.podDisruptionBudget)"
   elif $c.spec.podDisruptionBudget=={enabled:true} then
     "has(object.spec.podDisruptionBudget) && has(object.spec.podDisruptionBudget.enabled) && object.spec.podDisruptionBudget.enabled == true"
   else error("invalid managed podDisruptionBudget") end) as $budget
| $c.spec.workload.podTemplate.spec.containers[0] as $app
| check($c.apiVersion=="rhiza.mrchypark.dev/v1alpha2" and $c.kind=="RhizaCluster" and $c.spec.replicas==3 and $c.spec.genesisIntent=="Create" and ($c.metadata.name|startswith("rhiza-dr-")|not) and ($c.spec.workload.podTemplate.spec.containers|length)==1 and $app.name=="ternal-api" and ($app.image|test("^ghcr.io/mrchypark/ternal@sha256:[a-f0-9]{64}$")) and ($app.env|any(.name=="TERNAL_GUARD_SERVICE" and .value==$c.metadata.name)) and ($app.env|any(.name=="TERNAL_DATA_LOCAL" and .value=="1")|not) and (($c.spec.workload.podTemplate.spec.volumes // [])|length)<=1;"expected guarded Ternal cluster")
| check(($sdk.init|length)==2 and ($sdk.target|length)==2 and $sdk.uidEnv.value==$sdk.uid and
    ($sdk.init[0].env|length)==4 and $sdk.init[0].env[3].value==$c.metadata.name and
    $sdk.init[0].args!=$sdk.target[0].args and $sdk.init[1].args==$sdk.target[1].args and
    all(range(2); . as $i | $sdk.init[$i] as $a | $sdk.target[$i] as $b |
      $a.image==pin and $b.image==pin and $a.name==$b.name and $a.command==$b.command and
      $a.env==$sdk.init[0].env and $b.env==$sdk.target[0].env and
      ($a.env[:3]==$b.env[:3]) and $a.env[3].name==$b.env[3].name and
      all($a.args,$b.args; ([.[]|select(.==$sdk.uid)]|length)==1));"unexpected SDK initializer contract")
| check(($operator|test("^[a-z0-9][-a-z0-9.]*$")) and $operator!=sa and ($installer|length)>0;"invalid identity")
| ("system:serviceaccount:"+$ns+":"+$operator) as $op
| "rhiza.mrchypark.dev/upgrade-strategy" as $strategy
| ($c.metadata.annotations[$strategy]=="LiveBlueGreen") as $live
| check(($c.metadata.annotations[$strategy]==null or $live) and
    (if $live then $c.spec.automaticRecovery=="A" and $c.spec.workload.podTemplate.metadata.annotations==null else true end);
    "expected a fresh guarded first revision")
| $base[0] | check(.kind=="List" and .items[0].kind=="Namespace" and .items[0].metadata.name==$ns and .items[1].data.clusterID==$c.spec.logicalID and .items[3].subjects[0].name==sa and ([.items[]|select(.kind==vap and (.metadata.name|startswith("ternal-trustguard-api-")))]|length)==2;"expected dedicated HA guard base")
| check((.items[1].metadata.name as $anchor | $app.env | any(.name=="TERNAL_TRUST_ANCHOR_CONFIGMAP" and .value==$anchor)) and ($c.spec.automaticRecovery|IN("A","B","OFF")) and ($c.spec.persistentVolume==null) and ($c.spec.applicationProtocol=="rhiza-managed-request-append-only/v1"); "invalid trust or recovery policy")
| .items |= map(if .kind==vap and (.metadata.name|startswith("ternal-trustguard-api-")) then managed($c;$sdk.profile;$op;(.metadata.name|startswith("ternal-trustguard-api-pods-"));$sdk) else . end)
| .items += [
    scope("ternal-managed-profile-"+$ns;$ns;"";"v1";"secrets";["CREATE","UPDATE","DELETE"];
       "request.name != \($sdk.profile|tojson)" +
       (if $live then
         " && (!request.name.startsWith('rhiza-profile-') || (request.operation == 'CREATE' && request.userInfo.username == \($op|tojson) && request.name.matches('^rhiza-profile-[0-9a-f]{40}$') && object.immutable == true && object.data.size() == 1 && 'runtime.json' in object.data && !has(object.metadata.ownerReferences)))"
        else "" end)),
    scope("ternal-managed-cluster-"+$ns;$ns;"rhiza.mrchypark.dev";"v1alpha2";"rhizaclusters";["CREATE","UPDATE","DELETE"];
       # Bootstrap allows only the source. Bind live Service evidence and
       # the initial UID before permitting any GuardOnly recovery target.
       "request.operation == 'CREATE' && object.spec.logicalID == \($c.spec.logicalID|tojson) && object.spec.runtimeProfileRef.name == \($sdk.profile|tojson) && object.spec.runtimeProfileRef.key == 'runtime.json' && object.spec.applicationProtocol == 'rhiza-managed-request-append-only/v1' && object.spec.genesisIntent == 'Create' && !has(object.spec.persistentVolume) && " +
       $budget +
       (if $live then " && object.metadata.annotations['rhiza.mrchypark.dev/upgrade-strategy'] == 'LiveBlueGreen'"
        else " && (!has(object.metadata.annotations) || !('rhiza.mrchypark.dev/upgrade-strategy' in object.metadata.annotations))" end) +
       " && object.spec.replicas == 3 && request.name == \($c.metadata.name|tojson) && request.userInfo.username == \($installer|tojson) && object.spec.automaticRecovery == \($c.spec.automaticRecovery|tojson)")
]
