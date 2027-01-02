# Take the original reviewed managed List. Reuse the standard recovery
# preflight/Service binding, but never admit a recovery target at this stage.
# Only the installation identity can propose one exact annotation-only revision.
def check($test): if $test then . else error("invalid first live revision") end;
$source[0] as $s | $service[0] as $v
| "rhiza.mrchypark.dev/" as $k
| "ternal.dev/revision" as $a
| check(($revision|test("^[a-zA-Z0-9][a-zA-Z0-9.-]{0,62}$")) and
     $s.metadata.annotations[$k+"upgrade-strategy"]=="LiveBlueGreen" and
     $s.metadata.generation==1 and $s.spec.workload.podTemplate.metadata.annotations==null and
     $s.status.replicaStep==null and $s.status.authority.transition==null and
     ($installer|length)>0)
| $preflight[0] as $patch
| check($patch.policy[0].value==("ternal-managed-cluster-"+$s.metadata.namespace) and
    ($patch.policy[1].value.validations[0].expression|contains("request.userInfo.username == "+($installer|tojson)+" &&")) and
    ($patch.policy[1].value.validations[0].expression|contains("LiveBlueGreen")))
| ("params != null && params.metadata.uid == \($v.metadata.uid|tojson) && " +
   "params.spec.selector['rhiza.mrchypark.dev/cluster-uid'] == \($s.metadata.uid|tojson) && " +
   "params.spec.selector['rhiza.mrchypark.dev/generation'] == '0' && " +
   "params.metadata.annotations['rhiza.mrchypark.dev/embedded-guard-armed'] == \($v.metadata.annotations[$k+"embedded-guard-armed"]|tojson) && " +
   "!('rhiza.mrchypark.dev/quorum-lost-since' in params.metadata.annotations) && " +
   "!('rhiza.mrchypark.dev/recovery-cutover' in params.metadata.annotations) && " +
   "!('rhiza.mrchypark.dev/recovery-source' in params.metadata.annotations)") as $healthy
| (["adoptClusterID","anchorID","automatic","bootstrap","clusterDomain","container","httpPort","partitionReaders","peerPort","persistentVolume","podDisruptionBudget","policy","seedSource","statefulSet","voterPods"] |
   map("!has(object.spec."+.+")")|join(" && ")) as $absent
| (["logicalID","applicationProtocol","automaticRecovery","deletionPolicy","failureGraceSeconds","genesisIntent","provisionalRetentionSeconds","replicas"] |
   map(. as $field | if ($s.spec|has($field)) then "object.spec."+.+ " == "+($s.spec[$field]|tojson) else "!has(object.spec."+.+")" end)|join(" && ")) as $fixed
| $patch
| .policy[-1].value = ($healthy+" && request.operation == 'UPDATE' && request.userInfo.username == \($installer|tojson) && " +
    "request.name == \($s.metadata.name|tojson) && oldObject.metadata.uid == \($s.metadata.uid|tojson) && " +
    "oldObject.metadata.generation == 1 && object.metadata.annotations == oldObject.metadata.annotations && " +
    "object.spec.workload.podTemplate.spec == oldObject.spec.workload.podTemplate.spec && " +
    "object.spec.workload.podTemplate.metadata.labels == oldObject.spec.workload.podTemplate.metadata.labels && " +
    "object.spec.workload.podTemplate.metadata.annotations == {'ternal.dev/revision':\($revision|tojson)} && " +
    $fixed+" && "+$absent+" && " +
    "object.spec.runtimeProfileRef == oldObject.spec.runtimeProfileRef && !has(object.spec.persistentVolume)")
| .revision = [{op:"test",path:"/metadata/uid",value:$s.metadata.uid},
    {op:"test",path:"/metadata/generation",value:1},{op:"test",path:"/spec",value:$s.spec},
    {op:"add",path:"/spec/workload/podTemplate/metadata/annotations",value:{($a):$revision}}]
| .healthy=$healthy | .fixed=($fixed+" && "+$absent)
