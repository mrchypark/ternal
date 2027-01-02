# The reviewed target CR has now been created. Pin each generation to the
# exact observed UID and immutable Secret. Leave the other checks untouched.
$source[0] as $s | $green[0] as $g | $profile[0] as $p
| ($s.spec.runtimeProfileRef.name) as $blue
| ($p.metadata.name) as $secret
| select($g.metadata.namespace==$s.metadata.namespace and
   ($s.spec| (has("podDisruptionBudget")|not) or .podDisruptionBudget=={enabled:true}) and
   $g.metadata.name==($secret|sub("^rhiza-profile-";"rhiza-dr-")) and
   ($secret|test("^rhiza-profile-[a-f0-9]{40}$")) and
   $g.spec==($s.spec|.runtimeProfileRef.name=$secret) and
   $g.metadata.annotations["rhiza.mrchypark.dev/recovery-parent-uid"]==$s.metadata.uid and
   $p.immutable==true and $p.metadata.namespace==$s.metadata.namespace and $p.metadata.deletionTimestamp==null and
   $g.metadata.deletionTimestamp==null and $s.metadata.deletionTimestamp==null and
   $g.metadata.uid!=$s.metadata.uid and all($s.metadata.uid,$g.metadata.uid,$p.metadata.uid;test("^[0-9a-f-]{36}$")))
| [.spec.validations | to_entries[] | select(.value.message=="managed trustguard: unsafe managed volume source")] | select(length==1) | .[0]
| ("v.secret.secretName == "+($blue|tojson)) as $old
| (.value.expression|split($old)) as $parts | select(($parts|length)==2)
| ("((variables.clusterUID == \($s.metadata.uid|tojson) && variables.clusterName == \($s.metadata.name|tojson) && "+$old+") || " +
   "(variables.clusterUID == \($g.metadata.uid|tojson) && variables.clusterName == \($g.metadata.name|tojson) && v.secret.secretName == \($secret|tojson)))") as $both
| ("/spec/validations/"+(.key|tostring)+"/expression") as $path
| [{op:"test",path:$path,value:.value.expression},{op:"replace",path:$path,value:($parts|join($both))}]
