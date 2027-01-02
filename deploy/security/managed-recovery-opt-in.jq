# Run once while the original source is healthy. Use only reviewed inputs.
def uid: type=="string" and test("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$");
def require($ok): if $ok then . else error("expected an armed original source and its stable Service") end;
require(($source|length)==1 and ($service|length)==1)
| $source[0] as $s | $service[0] as $v
| $s.metadata.namespace as $ns | $s.metadata.name as $name
| "rhiza.mrchypark.dev/" as $key
| require($s.apiVersion=="rhiza.mrchypark.dev/v1alpha2" and $s.kind=="RhizaCluster" and
    ($s.metadata.uid|uid) and $s.metadata.deletionTimestamp==null and
    ($name|startswith("rhiza-dr-")|not) and $s.spec.automaticRecovery=="A" and
    $s.spec.replicas==3 and $s.spec.persistentVolume==null and
    $s.spec.applicationProtocol=="rhiza-managed-request-append-only/v1" and
    $s.status.applicationInit.state=="Consumed" and $s.status.authority.pendingWrite==false and
    $s.status.authority.transition==null and ($s.status.recoveryHistory|length)==0 and
    $v.apiVersion=="v1" and $v.kind=="Service" and ($v.metadata.uid|uid) and
    $v.metadata.name==$name and $v.metadata.namespace==$ns and $v.metadata.deletionTimestamp==null and
    $v.spec.selector[$key+"cluster-uid"]==$s.metadata.uid and $v.spec.selector[$key+"generation"]=="0" and
    ($v.metadata.annotations[$key+"embedded-guard-armed"]|test("^[0-9a-f]{64}$")) and
    all(["recovery-source","recovery-cutover","quorum-lost-since"][]; $v.metadata.annotations[$key+.] == null))
| ("ternal-managed-cluster-"+$ns) as $id
| [.items[]|select(.kind=="ValidatingAdmissionPolicy" and .metadata.name==$id)] as $p
| [.items[]|select(.kind=="ValidatingAdmissionPolicyBinding" and .metadata.name==$id+"-binding")] as $b
| require(($p|length)==1 and ($b|length)==1 and $p[0].spec.failurePolicy=="Fail" and
    $b[0].spec.policyName==$id and $b[0].spec.validationActions==["Deny"] and
    $p[0].spec.paramKind==null and $b[0].spec.paramRef==null)
| $p[0].spec.validations[0].expression as $base
| require(($s.spec|has("podDisruptionBudget")|not) or
    ($s.spec.podDisruptionBudget|IN({enabled:true},{enabled:false})))
| (if $s.spec.podDisruptionBudget.enabled==false then
     "has(object.spec.podDisruptionBudget) && object.spec.podDisruptionBudget.enabled == false"
   else
     "(!has(object.spec.podDisruptionBudget) || object.spec.podDisruptionBudget.enabled == true)"
   end) as $budget
| require($base|contains(" && "+$budget+" && "))
| require(($base|contains("request.name == "+($name|tojson)+" && request.userInfo.username ==")) and
    ($base|endswith("object.spec.automaticRecovery == \"A\"")) and
    ($base|contains("object.spec.logicalID == "+($s.spec.logicalID|tojson)+" &&")) and
    ($base|contains("object.spec.runtimeProfileRef.name == "+($s.spec.runtimeProfileRef.name|tojson)+" &&")))
| ("request.operation == 'CREATE' && request.userInfo.username == \(("system:serviceaccount:"+$ns+":rhiza-operator")|tojson) && " +
   $budget+" && " +
   "params != null && params.metadata.uid == \($v.metadata.uid|tojson) && " +
   "params.spec.selector['rhiza.mrchypark.dev/cluster-uid'] == \($s.metadata.uid|tojson) && " +
   "params.spec.selector['rhiza.mrchypark.dev/generation'] == '0' && " +
   "params.metadata.annotations['rhiza.mrchypark.dev/embedded-guard-armed'] == \($v.metadata.annotations[$key+"embedded-guard-armed"]|tojson) && " +
   "'rhiza.mrchypark.dev/quorum-lost-since' in params.metadata.annotations && " +
   "!('rhiza.mrchypark.dev/recovery-cutover' in params.metadata.annotations) && " +
   # The Service records the source UID. The target instead carries the
   # operator's recovery request ID and its name encodes the ID prefix.
   "params.metadata.annotations['rhiza.mrchypark.dev/recovery-source'] == \($s.metadata.uid|tojson) && " +
   "object.metadata.annotations['rhiza.mrchypark.dev/recovery-source'].matches('^[0-9a-f]{64}$') && " +
   "object.metadata.annotations['rhiza.mrchypark.dev/recovery-parent'] == \($name|tojson) && " +
   "object.metadata.annotations['rhiza.mrchypark.dev/recovery-parent-uid'] == \($s.metadata.uid|tojson) && " +
   "request.name == 'rhiza-dr-' + object.metadata.annotations['rhiza.mrchypark.dev/recovery-source'].substring(0,40) && " +
   "object.spec.logicalID == \($s.spec.logicalID|tojson) && object.spec.runtimeProfileRef.name == \($s.spec.runtimeProfileRef.name|tojson) && " +
   "object.spec.runtimeProfileRef.key == 'runtime.json' && object.spec.applicationProtocol == 'rhiza-managed-request-append-only/v1' && " +
   "object.spec.genesisIntent == 'Create' && !has(object.spec.persistentVolume) && object.spec.replicas in [3,5] && object.spec.automaticRecovery == 'A'") as $gate
| ($p[0].spec | .matchConstraints |= ({matchPolicy:"Equivalent",namespaceSelector:{},objectSelector:{}} + .)) as $bootstrap
| {policy:[{op:"test",path:"/metadata/name",value:$id},{op:"test",path:"/spec",value:$bootstrap},
           {op:"add",path:"/spec/paramKind",value:{apiVersion:"v1",kind:"Service"}},
           {op:"replace",path:"/spec/validations/0/expression",value:$gate}],
   binding:[{op:"test",path:"/metadata/name",value:($id+"-binding")},{op:"test",path:"/spec",value:$b[0].spec},
            {op:"add",path:"/spec/paramRef",value:{name:$name,namespace:$ns,parameterNotFoundAction:"Deny"}}]}
