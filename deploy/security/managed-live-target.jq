# Offline renderer for the platform approver. Run only after comparing both
# live immutable profiles with managed-contract in a trusted process.
$source[0] as $s | $checked[0] as $a | $target[0].metadata.name as $profile
| ($profile|sub("^rhiza-profile-";"rhiza-dr-")) as $name
| select(($profile|test("^rhiza-profile-[0-9a-f]{40}$")) and $target[0].immutable==true and
    $target[0].metadata.namespace==$s.metadata.namespace and $target[0].metadata.deletionTimestamp==null and
    ($target[0].metadata.uid | length)>0 and ($target[0].metadata.resourceVersion | length)>0 and
    .metadata.name==("ternal-managed-cluster-"+$s.metadata.namespace) and .spec.paramKind.kind=="Service" and
    .spec.failurePolicy=="Fail" and .spec.validations[0].expression==$previous[0].policy[-1].value)
| ($a.healthy+" && "+$a.fixed+" && request.operation == 'CREATE' && request.userInfo.username == "+
    (("system:serviceaccount:"+$s.metadata.namespace+":rhiza-operator")|tojson)+" && " +
    "request.name == \($name|tojson) && object.metadata.annotations['rhiza.mrchypark.dev/recovery-parent'] == \($s.metadata.name|tojson) && " +
    "object.metadata.annotations['rhiza.mrchypark.dev/recovery-parent-uid'] == \($s.metadata.uid|tojson) && " +
    "object.metadata.annotations['rhiza.mrchypark.dev/recovery-source'].matches('^\($profile|ltrimstr("rhiza-profile-"))[0-9a-f]{24}$') && " +
    "object.spec.runtimeProfileRef.name == \($profile|tojson) && object.spec.runtimeProfileRef.key == 'runtime.json' && " +
    "object.spec.workload.podTemplate.metadata.annotations == {'ternal.dev/revision':\($a.revision[-1].value["ternal.dev/revision"]|tojson)} && " +
    "object.spec.workload.podTemplate.spec.containers.size() == 1 && " +
    "object.spec.workload.podTemplate.spec.containers[0].image == \($s.spec.workload.podTemplate.spec.containers[0].image|tojson)") as $gate
| [{op:"test",path:"/metadata/resourceVersion",value:.metadata.resourceVersion},
   {op:"replace",path:"/spec/validations/0/expression",value:$gate}]
