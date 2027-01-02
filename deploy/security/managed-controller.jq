# Append to the managed trustguard List. Install the official, digest-pinned
# v0.1.13 controller first in a fresh, dedicated namespace. Freeze that
# Deployment; the Deployment and ReplicaSet controllers may still reconcile
# their children. /status and normal controller writes are not /scale.
def policy($name; $rules; $conditions; $checks):
  ("ternal-managed-"+$name+"-"+$ns) as $id |
  {apiVersion:"admissionregistration.k8s.io/v1",kind:"ValidatingAdmissionPolicy",
   metadata:{name:$id},spec:{
    failurePolicy:"Fail",matchConstraints:{resourceRules:$rules},
    matchConditions:([{name:"dedicated-namespace",expression:("request.namespace == "+($ns|tojson))}]+$conditions),
    validations:[$checks[] | {expression:., message:("managed trustguard: unauthorized "+$name)}]}},
  {apiVersion:"admissionregistration.k8s.io/v1",kind:"ValidatingAdmissionPolicyBinding",
   metadata:{name:($id+"-binding")},spec:{policyName:$id,validationActions:["Deny"]}};
def rule($group;$version;$resources;$ops):
  {apiGroups:[$group],apiVersions:[$version],resources:$resources,operations:$ops,scope:"Namespaced"};
def uses($spec):
  "(has("+$spec+".serviceAccountName) && "+$spec+".serviceAccountName == "+($operator|tojson)+")";
def controller($pod):
  (if $pod then "spec" else "spec.template.spec" end) as $path |
  ("object."+$path) as $ps |
  (if $pod then "object.metadata" else "object.spec.template.metadata" end) as $meta |
  (if $pod then "replicaset-controller" else "deployment-controller" end) as $actor |
  (if $pod then "o.kind == 'ReplicaSet' && o.name.matches('^rhiza-operator-[a-z0-9]+$') && object.metadata.generateName == o.name + '-'"
   else "o.kind == 'Deployment' && o.name == 'rhiza-operator' && object.metadata.name.matches('^rhiza-operator-[a-z0-9]+$')" end) as $owner |
  "ghcr.io/mrchypark/rhiza-operator" as $repo |
  "@sha256:6337f37d00fa8b36769416214e2bc44890c302173d4f7432276551ba4b130d9c" as $digest |
  ([$repo+$digest,$repo+":v0.1.13"+$digest]|tojson) as $images |
  policy((if $pod then "operator-pod" else "operator-workload" end);
    [(if $pod then rule("";"v1";["pods","pods/ephemeralcontainers"];["CREATE","UPDATE"])
      else rule("apps";"v1";["deployments","replicasets","statefulsets","daemonsets"];["CREATE","UPDATE"]) end)];
    [{name:"operator-identity",expression:(
      uses($ps)+" || (oldObject != null && "+uses("oldObject."+$path)+")"+
      (if $pod then "" else " || (request.resource.resource == 'deployments' && object.metadata.name == 'rhiza-operator')" end))}];
    [
      "request.userInfo.username == 'system:serviceaccount:kube-system:"+$actor+"' && (!has(request.subResource) || request.subResource == '') && request.resource.resource == '"+(if $pod then "pods" else "replicasets" end)+"' && "+uses($ps),
      "has(object.metadata.ownerReferences) && object.metadata.ownerReferences.size() == 1 && object.metadata.ownerReferences.all(o, o.controller == true && o.apiVersion == 'apps/v1' && o.uid != '' && "+$owner+")",
      $meta+".labels['app.kubernetes.io/name'] == 'rhiza-operator' && !has("+$ps+".initContainers) && !has("+$ps+".ephemeralContainers) && !has("+$ps+".hostNetwork) && !has("+$ps+".hostPID) && !has("+$ps+".hostIPC) && !has("+$ps+".hostAliases) && !has("+$ps+".dnsConfig) && "+$ps+".dnsPolicy == 'ClusterFirst' && !has("+$ps+".shareProcessNamespace) && !has("+$ps+".runtimeClassName)",
      $ps+".securityContext.runAsNonRoot && "+$ps+".securityContext.fsGroup == 65532 && "+$ps+".securityContext.seccompProfile.type == 'RuntimeDefault' && !has("+$ps+".securityContext.sysctls)",
      $ps+".containers.size() == 1 && "+$ps+".containers.all(c, c.name == 'operator' && c.image in "+$images+" && !has(c.command) && c.args == ['--namespace=$(POD_NAMESPACE)','--watch-namespaces=$(POD_NAMESPACE)'] && !has(c.lifecycle) && !has(c.envFrom) && c.env.size() == 2 && c.env[0].name == 'POD_NAMESPACE' && c.env[0].valueFrom.fieldRef.fieldPath == 'metadata.namespace' && c.env[1].name == 'POD_NAME' && c.env[1].valueFrom.fieldRef.fieldPath == 'metadata.name' && !has(c.startupProbe) && c.livenessProbe.httpGet.path == '/healthz' && c.readinessProbe.httpGet.path == '/readyz' && !has(c.livenessProbe.httpGet.host) && !has(c.readinessProbe.httpGet.host) && c.securityContext.allowPrivilegeEscalation == false && c.securityContext.readOnlyRootFilesystem && c.securityContext.capabilities.drop == ['ALL'] && !has(c.securityContext.capabilities.add) && !has(c.securityContext.privileged) && !has(c.securityContext.seccompProfile) && !has(c.volumeDevices))",
      $ps+".volumes.size() == "+(if $pod then "2" else "1" end)+" && "+$ps+".volumes.exists(v,v.name == 'tmp' && has(v.emptyDir)) && "+$ps+".containers.all(c,c.volumeMounts.size() == "+(if $pod then "2" else "1" end)+" && c.volumeMounts.exists(m,m.name == 'tmp' && m.mountPath == '/tmp') && c.volumeMounts.all(m,!has(m.subPath) && !has(m.subPathExpr) && !has(m.mountPropagation)))",
      (if $pod then $ps+".volumes.exists(v,has(v.projected) && v.projected.sources.size() == 3 && v.projected.sources.exists(s,has(s.serviceAccountToken) && s.serviceAccountToken.path == 'token' && !has(s.serviceAccountToken.audience)) && v.projected.sources.exists(s,has(s.configMap) && s.configMap.name == 'kube-root-ca.crt') && v.projected.sources.exists(s,has(s.downwardAPI)) && "+$ps+".containers[0].volumeMounts.exists(m,m.name == v.name && m.readOnly && m.mountPath == '/var/run/secrets/kubernetes.io/serviceaccount'))" else empty end)
    ]);
if $operator != "rhiza-operator" or ($ns|test("^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")|not) or ($ns|length)>63
  or .kind!="List" or .items[0].kind!="Namespace" or .items[0].metadata.name!=$ns
  or ([.items[]|select(.kind=="ValidatingAdmissionPolicy" and .metadata.name==("ternal-managed-cluster-"+$ns))]|length)!=1
  or any(.items[];.metadata.name==("ternal-managed-operator-pod-"+$ns))
then error("expected a single matching guarded namespace and official operator")
else .items += [
  controller(false),controller(true),
  policy("fixed-scale";
    [rule("apps";"v1";["deployments/scale","replicasets/scale"];["UPDATE"]),
     rule("rhiza.mrchypark.dev";"v1alpha2";["rhizaclusters/scale"];["UPDATE"])];
    [];["request.resource.group == 'rhiza.mrchypark.dev' && request.resource.resource == 'rhizaclusters' && request.subResource == 'scale' && request.name == \($cluster|tojson) && request.userInfo.username == \($installer|tojson) && object.spec.replicas in [3, 5]"])
] end
