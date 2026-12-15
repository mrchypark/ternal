#!/bin/sh
# Read a single live source RhizaCluster JSON on stdin. Emit only a new
# independent Service for review; never apply it or overwrite a cutover.
set -eu
test "$#" -eq 2 || { echo 'usage: render-guard-service.sh NAMESPACE RELEASE < source.json' >&2; exit 2; }
jq -es --arg ns "$1" --arg name "$2" '
  if length != 1 then error("expected exactly one source") else .[0] end
  | select(.apiVersion == "rhiza.mrchypark.dev/v1alpha2" and .kind == "RhizaCluster"
      and .metadata.namespace == $ns and .metadata.name == $name and .metadata.deletionTimestamp == null
      and (.metadata.uid | test("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$"))
      and .spec.replicas == 3 and .spec.genesisIntent == "Create"
      and .spec.applicationProtocol == "rhiza-managed-request-append-only/v1"
      and .spec.persistentVolume == null
      and (.spec.workload.podTemplate.spec.containers | length) == 1
      and .spec.workload.podTemplate.spec.containers[0].name == "ternal-api"
      and .spec.workload.podTemplate.spec.containers[0].readinessProbe.httpGet.port == 3000)
  | {apiVersion:"v1",kind:"Service",metadata:{namespace:$ns,name:$name},
     spec:{type:"ClusterIP",selector:{"rhiza.mrchypark.dev/cluster-uid":.metadata.uid,
                                    "rhiza.mrchypark.dev/generation":"0"},
           ports:[{name:"http",protocol:"TCP",port:3000,targetPort:"http"}]}}
'
