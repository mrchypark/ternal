// Command managed-contract derives the public admission inputs from Rhiza.
// Never log SDK errors or serialize the profile, Secret or complete Pod.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"

	"github.com/mrchypark/rhiza/pkg/operator"
)

const uid = "pending-cluster-uid"

type input struct {
	CR        json.RawMessage
	Secret    profileSecret
	Successor *profileSecret
}

type profileSecret struct {
	Kind      string
	Immutable bool
	Metadata  struct {
		Name, Namespace, UID, ResourceVersion string
		DeletionTimestamp                     *string
	}
	Data map[string][]byte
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

func derive(in input) (contract, bool) {
	secret := in.Secret
	cluster, err := operator.DecodeV1Alpha2Cluster(in.CR)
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
	// Never calculate an operator plan. In the same-image first handoff the
	// observed immutable successor must differ only by its assigned name
	// and the exact approved typed template. Do not output either profile.
	if target := in.Successor; target != nil {
		m := target.Metadata
		if target.Kind != "Secret" || !target.Immutable || len(target.Data) != 1 ||
			m.Namespace != ref.Namespace || m.UID == "" || m.ResourceVersion == "" ||
			m.UID == secret.Metadata.UID || secret.Metadata.UID == "" ||
			m.DeletionTimestamp != nil || secret.Metadata.DeletionTimestamp != nil ||
			!regexp.MustCompile("^rhiza-profile-[0-9a-f]{40}$").MatchString(m.Name) ||
			p.CommittedPodTemplate != nil {
			return contract{}, false
		}
		got, err := operator.DecodeV1Alpha2RuntimeProfile(bytes.NewReader(target.Data[key.Key]))
		if err != nil || got.ProfileSecretName != m.Name || got.CommittedPodTemplate == nil {
			return contract{}, false
		}
		actual, err := json.Marshal(got.CommittedPodTemplate)
		approved, approveErr := json.Marshal(s.Workload.PodTemplate)
		got.ProfileSecretName, got.CommittedPodTemplate = p.ProfileSecretName, nil
		if err != nil || approveErr != nil || !bytes.Equal(actual, approved) || !reflect.DeepEqual(p, got) {
			return contract{}, false
		}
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
