package vind

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/mrchypark/rhiza/pkg/operator"
)

// Validate the actual chart against the pinned controller, including the
// restricted template schema. No cluster, credentials or cloud I/O is needed.
func TestEmbeddedClusterRender(t *testing.T) {
	for _, tool := range []string{"helm", "yq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required to render the chart", tool)
		}
	}
	const data = `{
		"ApplicationProtocol":"rhiza-managed-request-append-only/v1",
		"EvidenceFormat":"rhiza-managed-request-append-only/v1",
		"InitImage":"ghcr.io/mrchypark/rhiza-operator@sha256:15874a016edd02688ff944788b2be1c42adc9a8e1676cb7d340e3eee07774edc",
		"ProfileSecretName":"ternal-profile","PeerPort":9090,
		"Service":"ternal",
		"WriterImage":"ghcr.io/mrchypark/ternal@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"Policy":{"failureGraceSeconds":60,"cooldownSeconds":600,"maxRecoveriesPerDay":1},
		"Storage":{"enable_reconfiguration":true,"admin_token":"fixture-only-do-not-use-in-an-actual-deployment",
			"objstore_provider":"s3","objstore_endpoint":"store.invalid:9000",
			"objstore_bucket":"archive","objstore_prefix":"managed/fixture","objstore_durability":"before-ack"}
	}`
	profile, err := operator.DecodeV1Alpha2RuntimeProfile(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	render := exec.CommandContext(t.Context(), "helm", "template", "ternal", "../helm/ternal",
		"--namespace", "fixture", "--show-only", "templates/operator-cluster.yaml",
		"--set", "image.digest=sha256:"+strings.Repeat("a", 64),
		"--set", "data.mode=ha,data.clusterID=fixture,data.trustAnchorConfigMap=trust",
		"--set", "data.objectStore.provider=s3,data.objectStore.endpoint=store.invalid:9000,data.objectStore.bucket=archive",
		"--set", "secrets.existingSecret=app,serviceAccountName=rhiza-managed-host,oidc.caConfigMap=issuer-ca",
		"--set", "operator.enabled=true,operator.guardOnly=true,operator.automaticRecovery=A,operator.runtimeProfileSecret=ternal-profile")
	yaml, err := render.CombinedOutput()
	if err != nil {
		t.Fatalf("helm: %v: %s", err, yaml)
	}
	convert := exec.CommandContext(t.Context(), "yq", "-o=json", ".", "-")
	convert.Stdin = bytes.NewReader(yaml)
	raw, err := convert.CombinedOutput()
	if err != nil {
		t.Fatalf("yq: %v: %s", err, raw)
	}
	cluster, err := operator.DecodeV1Alpha2Cluster(raw)
	if err != nil {
		t.Fatal(err)
	}
	s := cluster.Spec
	if s.ApplicationProtocol != profile.ApplicationProtocol || s.RuntimeProfileRef == nil || s.RuntimeProfileRef.Name != profile.ProfileSecretName {
		t.Fatal("cluster and embedded profile differ")
	}
	ref := operator.V1Alpha2ClusterRef{Name: "ternal", Namespace: "fixture", UID: "fixture-uid"}
	pod, err := operator.V1Alpha2ManagedSQLPodSpec(ref, profile, s.Workload.PodTemplate.Spec.Containers, s.RuntimeProfileRef.Key)
	if err != nil {
		t.Fatal(err)
	}
	if pod["serviceAccountName"] != "rhiza-managed-host" || pod["automountServiceAccountToken"] != true {
		t.Fatal("managed host lacks its expected ServiceAccount token for the trust anchor")
	}
	app := pod["containers"].([]map[string]any)[0]
	hook, err := json.Marshal(app["lifecycle"])
	if err != nil || string(hook) != `{"preStop":{"sleep":{"seconds":5}}}` {
		t.Fatal("guarded application lifecycle differs from the TrustGuard contract")
	}
	for _, init := range pod["initContainers"].([]map[string]any) {
		if _, ok := init["lifecycle"]; ok {
			t.Fatal("unexpected lifecycle on managed initializer")
		}
	}
	guards := 0
	for _, entry := range app["env"].([]any) {
		if env, ok := entry.(map[string]any); ok && env["name"] == operator.GenerationGuardEnv && env["value"] == operator.BeforeAckVersion {
			guards++
		}
	}
	if guards != 1 || app["image"] != profile.WriterImage || s.PersistentVolume != nil {
		t.Fatal("expected exactly one controller-injected guard and the pinned NoPVC application")
	}
	profile.WriterImage = "example.invalid/untrusted@sha256:" + strings.Repeat("b", 64)
	if _, err := operator.V1Alpha2ManagedSQLPodSpec(ref, profile, s.Workload.PodTemplate.Spec.Containers, s.RuntimeProfileRef.Key); err == nil {
		t.Fatal("guard accepted a different writer image")
	}
}
