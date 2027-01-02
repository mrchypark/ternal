# Input: the trusted rendered managed List; --slurpfile source and --slurpfile
# writer are the live, reviewed source CR and its Deployment, respectively.
# Emit a guarded JSON Patch only for the namespace's fixed-scale policy.
def uid: type=="string" and test("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$");
def require($ok): if $ok then . else error("expected a single initialized source and its managed writer") end;
require(($source|length)==1 and ($writer|length)==1)
| $source[0] as $s | $writer[0] as $w | $s.metadata.namespace as $ns
| require($s.apiVersion=="rhiza.mrchypark.dev/v1alpha2" and $s.kind=="RhizaCluster" and
    ($s.metadata.uid|uid) and $s.metadata.deletionTimestamp==null and
    $s.spec.replicas==3 and $s.status.applicationInit.state=="Consumed" and
    ($s.spec| (has("podDisruptionBudget")|not) or .podDisruptionBudget=={enabled:true}) and
    $s.status.bootstrapPlan.reconfiguration==true and $s.spec.persistentVolume==null and
    $w.apiVersion=="apps/v1" and $w.kind=="Deployment" and $w.metadata.namespace==$ns and
    ($w.metadata.name|test("^rhiza-[0-9a-f]{20}-g0$")) and $w.metadata.deletionTimestamp==null and
    ($w.metadata.uid|uid) and $w.metadata.uid==$s.status.genesis.deploymentUID and
    $w.spec.replicas==3 and $w.status.readyReplicas==3 and
    $w.spec.template.spec.serviceAccountName=="rhiza-managed-host" and
    ($w.metadata.ownerReferences|length)==1 and
    ($w.metadata.ownerReferences[0] | .controller==true and .apiVersion==$s.apiVersion and
      .kind==$s.kind and .name==$s.metadata.name and .uid==$s.metadata.uid))
| ("ternal-managed-fixed-scale-"+$ns) as $name
| [.items[] | select(.kind=="ValidatingAdmissionPolicy" and .metadata.name==$name)] as $p
| require(($p|length)==1 and $p[0].spec.failurePolicy=="Fail" and ($p[0].spec.validations|length)==1)
| $p[0].spec.validations[0].expression as $base
| require($base|contains("request.name == "+($s.metadata.name|tojson)+" && request.userInfo.username =="))
| ("request.resource.group == 'apps' && request.resource.resource == 'deployments' && request.subResource == 'scale' && " +
   "request.operation == 'UPDATE' && request.namespace == \($ns|tojson) && " +
   "request.userInfo.username == \(("system:serviceaccount:"+$ns+":rhiza-operator")|tojson) && " +
   "request.name == \($w.metadata.name|tojson) && object.metadata.name == request.name && " +
   "oldObject.metadata.uid == \($w.metadata.uid|tojson) && object.metadata.uid == oldObject.metadata.uid && " +
   "oldObject.spec.replicas in [3, 4, 5] && object.spec.replicas in [3, 4, 5] && " +
   "object.spec.replicas in [oldObject.spec.replicas - 1, oldObject.spec.replicas + 1]") as $step
| "/spec/validations/0/expression" as $path
| [{op:"test",path:"/metadata/name",value:$name},
   {op:"test",path:$path,value:$base},
   {op:"replace",path:$path,value:("("+$base+") || ("+$step+")")}]
