package store

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/thanos-io/objstore"
)

// TestRevokedRelayGrantArchiveRollback replays the archive, not the external
// authority. Each Open uses an empty cache, including the positive control.
func TestRevokedRelayGrantArchiveRollback(t *testing.T) {
	ctx := t.Context()
	var bucket objstore.Bucket
	if os.Getenv("TERNAL_TEST_PROVIDER") != "" {
		ctx, bucket = providerContractSetup(t)
	} else {
		t.Setenv("TERNAL_DATA_CLUSTER_ID", "rollback")
		t.Setenv("TERNAL_DATA_NODE_ID", "node-1")
		t.Setenv("TERNAL_OBJECT_STORE_PROVIDER", "filesystem")
		t.Setenv("TERNAL_OBJECT_STORE_DIR", t.TempDir())
		t.Setenv("TERNAL_OBJECT_STORE_PREFIX", "rollback/"+uuid.NewString())
		t.Setenv("TERNAL_OBJECT_STORE_DURABILITY", "before-ack")
		b, err := recoveryStorageFromEnv().bucket()
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		bucket = b
	}
	prefix := os.Getenv("TERNAL_OBJECT_STORE_PREFIX") + "/"
	t.Setenv("TERNAL_TRUST_ANCHOR_CONFIGMAP", "rollback")
	t.Setenv("TERNAL_TRUST_ANCHOR_NAMESPACE", "test")
	record := storageBindingFromEnv()
	record.Token, record.Bootstrap = uuid.NewString(), true
	var anchor trustAnchorBackend
	if ns := os.Getenv("TERNAL_TEST_ROLLBACK_NAMESPACE"); ns != "" {
		// Opt in only from a disposable Pod with get/update on this one
		// precreated ConfigMap. Never overwrite an existing anchor.
		actual, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
		if err != nil || !strings.HasPrefix(ns, "ternal-rb-") || string(actual) != ns || os.Getenv("TERNAL_TEST_PROVIDER") != "s3" {
			t.Fatal("expected isolated rollback namespace with a local S3 emulator")
		}
		t.Setenv("TERNAL_TRUST_ANCHOR_NAMESPACE", ns)
		k := newKubernetesTrustAnchor("rollback", ns)
		wire, rv, err := k.getWire(ctx)
		if err != nil || len(wire.Data) != 1 || wire.Data["fixture"] != ns {
			t.Fatalf("expected unused rollback fixture: %v", err)
		}
		if _, err := k.put(ctx, wire, rv, record); err != nil {
			t.Fatal(err)
		}
		anchor = k
	} else {
		anchor = &memoryAnchor{record: record}
		prior := kubernetesAnchorBackend
		kubernetesAnchorBackend = func(string, string) trustAnchorBackend { return anchor }
		defer func() { kubernetesAnchorBackend = prior }()
	}

	// Snapshot only this test's random prefix while the writer is closed.
	snapshot := func() map[string][]byte {
		t.Helper()
		objects := map[string][]byte{}
		err := bucket.Iter(ctx, prefix, func(key string) error {
			if !strings.HasPrefix(key, prefix) {
				return errors.New("unexpected archive prefix")
			}
			r, err := bucket.Get(ctx, key)
			if err != nil {
				return err
			}
			defer r.Close()
			objects[key], err = io.ReadAll(r)
			return err
		}, objstore.WithRecursiveIter())
		if err != nil || len(objects) == 0 {
			t.Fatalf("archive count=%d error=%v", len(objects), err)
		}
		return objects
	}
	restore := func(image map[string][]byte) {
		t.Helper()
		for key := range snapshot() {
			if _, keep := image[key]; !keep {
				if err := bucket.Delete(ctx, key); err != nil {
					t.Fatal(err)
				}
			}
		}
		for key, data := range image {
			if err := bucket.Upload(ctx, key, bytes.NewReader(data)); err != nil {
				t.Fatal(err)
			}
		}
		if !reflect.DeepEqual(snapshot(), image) {
			t.Fatal("archive replay differs from snapshot")
		}
	}
	withStore := func(check func(*Store)) {
		t.Helper()
		s, err := Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		}()
		check(s)
	}
	endpoint := strings.Repeat("f", 64)
	admission := func(s *Store, want bool) {
		t.Helper()
		if err := s.Ready(ctx); err != nil {
			t.Fatal(err)
		}
		if got, err := s.RelayEndpointAllowed(ctx, endpoint); err != nil || got != want {
			t.Fatalf("relay admission=%v want=%v err=%v", got, want, err)
		}
	}
	var deviceID string
	withStore(func(s *Store) {
		expires := time.Now().Add(time.Hour).Unix()
		token, err := s.CreateManufacturingToken(ctx, "", &expires, "system")
		if err != nil {
			t.Fatal(err)
		}
		public, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.EnrollDevice(ctx, token.Token, strings.Repeat("e", 64), "ROLLBACK", "test", "SHA256:"+strings.Repeat("D", 43), base64.StdEncoding.EncodeToString(public), "ops", 22, nil)
		if err != nil {
			t.Fatal(err)
		}
		deviceID = d.ID
		if _, err := s.CreateRelayAccessGrant(ctx, d.HostID, endpoint, "test", 3600); err != nil {
			t.Fatal(err)
		}
		admission(s, true)
	})
	old := snapshot()
	before, _, err := anchor.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	withStore(func(s *Store) {
		admission(s, true)
		if err := s.DeleteDevice(ctx, deviceID, "system"); err != nil {
			t.Fatal(err)
		}
		admission(s, false)
	})
	fresh := snapshot()
	after, rv, err := anchor.Get(ctx)
	if err != nil || after.Epoch <= before.Epoch || after.PendingEpoch != nil {
		t.Fatalf("revocation not finalized: %v", err)
	}
	restore(old)
	originalBudget := trustStartupBudget
	defer func() { trustStartupBudget = originalBudget }()
	trustStartupBudget = time.Second
	withStore(func(s *Store) {
		if err := s.db.verifyDBTrust(ctx, before.Epoch, before.Token); err != nil {
			t.Fatalf("not the valid pre-revocation database: %v", err)
		}
		if err := s.Ready(ctx); err == nil {
			t.Fatal("stale database ready")
		}
		if allowed, err := s.RelayEndpointAllowed(ctx, endpoint); allowed || !errors.Is(err, errTrustUnsettled) {
			t.Fatalf("stale admission=%v err=%v", allowed, err)
		}
	})
	trustStartupBudget = originalBudget
	if got, version, err := anchor.Get(ctx); err != nil || version != rv || !reflect.DeepEqual(got, after) {
		t.Fatal("rollback changed independent authority")
	}
	restore(fresh)
	withStore(func(s *Store) { admission(s, false) })
	t.Logf("grant admitted then revoked; stale archive (%d objects, epoch %d) refused under epoch %d; fresh archive (%d objects) ready and denied", len(old), before.Epoch, after.Epoch, len(fresh))
}
