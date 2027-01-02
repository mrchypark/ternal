// Command managed-contract derives the public admission inputs from Rhiza.
// Never log SDK errors or serialize the profile, Secret or complete Pod.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/mrchypark/rhiza/pkg/operator"
)

const uid = "pending-cluster-uid"

type input struct {
	CR     json.RawMessage
	Secret struct {
		Kind      string
		Immutable bool
		Metadata  struct{ Name, Namespace string }
		Data      map[string][]byte
	}
}

type contract struct {
	CR       json.RawMessage  `json:"cr"`
	Profile  string           `json:"profile"`
	UID      string           `json:"uid"`
	Init     []map[string]any `json:"init"`
	Target   []map[string]any `json:"target"`
	UIDEnv   any              `json:"uidEnv"`
	GuardEnv any              `json:"guardEnv"`
}

// Operator 0.1.13 owns this field; Core 0.57.0 rejects it. Strip it only
// from the SDK's copy. Admission still receives the original approved CR.
func sdkInput(raw json.RawMessage) (json.RawMessage, bool) {
	var cr, spec map[string]json.RawMessage
	if json.Unmarshal(raw, &cr) != nil || json.Unmarshal(cr["spec"], &spec) != nil {
		return nil, false
	}
	pdb, present := spec["podDisruptionBudget"]
	if !present {
		return raw, true
	}
	var compact bytes.Buffer
	if json.Compact(&compact, pdb) != nil {
		return nil, false
	}
	switch compact.String() {
	case `{"enabled":true}`, `{"enabled":false}`:
	default:
		return nil, false
	}
	delete(spec, "podDisruptionBudget")
	body, err := json.Marshal(spec)
	if err != nil {
		return nil, false
	}
	cr["spec"] = body
	out, err := json.Marshal(cr)
	return out, err == nil
}

func derive(in input) (contract, bool) {
	secret := in.Secret
	rawCR, ok := sdkInput(in.CR)
	if !ok {
		return contract{}, false
	}
	cluster, err := operator.DecodeV1Alpha2Cluster(rawCR)
	if err != nil || secret.Kind != "Secret" || !secret.Immutable {
		return contract{}, false
	}
	var ref operator.V1Alpha2ClusterRef
	if json.Unmarshal(cluster.Metadata["name"], &ref.Name) != nil || json.Unmarshal(cluster.Metadata["namespace"], &ref.Namespace) != nil ||
		ref.Name == "" || ref.Namespace == "" || ref.Namespace != secret.Metadata.Namespace {
		return contract{}, false
	}
	ref.UID = uid
	s := cluster.Spec
	key := s.RuntimeProfileRef
	if key == nil || key.Key != operator.V1Alpha2ManagedRuntimeProfileKey || key.Name != secret.Metadata.Name {
		return contract{}, false
	}
	raw := secret.Data[key.Key]
	p, err := operator.DecodeV1Alpha2RuntimeProfile(bytes.NewReader(raw))
	if err != nil || p.ProfileSecretName != key.Name || p.ApplicationProtocol != s.ApplicationProtocol ||
		!p.HasGuardProfile() || p.GuardVersion() != operator.BeforeAckVersion || p.Service != ref.Name ||
		p.Policy.AllowDataLoss || p.Storage.ObjStoreDurability != "before-ack" {
		return contract{}, false
	}
	containers := s.Workload.PodTemplate.Spec.Containers
	if len(containers) != 1 || p.WriterImage != containers[0].Image {
		return contract{}, false
	}
	peerPortOK := false
	for _, port := range containers[0].Ports {
		if port.Name == "peer-quic" && int(port.ContainerPort) == p.PeerPort {
			peerPortOK = true
			break
		}
	}
	if !peerPortOK {
		return contract{}, false
	}
	build := func(ref operator.V1Alpha2ClusterRef) ([]map[string]any, []any, bool) {
		pod, err := operator.V1Alpha2ManagedSQLPodSpec(ref, p, containers, key.Key)
		if err != nil || pod["serviceAccountName"] != operator.V1Alpha2ManagedHostServiceAccount {
			return nil, nil, false
		}
		init, _ := pod["initContainers"].([]map[string]any)
		apps, _ := pod["containers"].([]map[string]any)
		if len(init) != 2 || len(apps) != 1 {
			return nil, nil, false
		}
		env, ok := apps[0]["env"].([]any)
		return init, env, ok && len(env) == 6+len(containers[0].Env)
	}
	init, env, ok := build(ref)
	if !ok {
		return contract{}, false
	}
	ref.Name = "rhiza-dr-0000000000000000000000000000000000000000"
	target, _, ok := build(ref)
	if !ok {
		return contract{}, false
	}
	return contract{in.CR, key.Name, uid, init, target, env[4], env[len(env)-1]}, true
}

func main() {
	var in input
	d := json.NewDecoder(os.Stdin)
	if d.Decode(&in) == nil && d.Decode(new(any)) == io.EOF {
		if c, ok := derive(in); ok && json.NewEncoder(os.Stdout).Encode(c) == nil {
			return
		}
	}
	fmt.Fprintln(os.Stderr, "expected an immutable guarded embedded Rhiza profile matching the cluster")
	os.Exit(1)
}
