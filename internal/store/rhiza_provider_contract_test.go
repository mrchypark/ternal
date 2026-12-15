package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/uuid"
	"github.com/mrchypark/rhiza"
	"github.com/mrchypark/rhiza/pkg/checkpoint"
	"github.com/mrchypark/rhiza/pkg/recovery"
	"github.com/thanos-io/objstore"
	"github.com/thanos-io/objstore/providers/filesystem"
)

func providerContractSetup(t *testing.T) (context.Context, objstore.Bucket) {
	t.Helper()
	provider := os.Getenv("TERNAL_TEST_PROVIDER")
	if provider == "" {
		t.Skip("set TERNAL_TEST_PROVIDER, TERNAL_TEST_ENDPOINT and TERNAL_TEST_BUCKET for local emulator coverage")
	}
	if provider != "s3" && provider != "gcs" && provider != "azure" {
		t.Fatalf("unsupported Ternal recovery provider %q", provider)
	}
	endpoint, err := url.Parse(os.Getenv("TERNAL_TEST_ENDPOINT"))
	if err != nil || endpoint.Scheme != "http" || endpoint.Hostname() != "127.0.0.1" || endpoint.Port() == "" || endpoint.Path != "" || endpoint.User != nil {
		t.Fatal("TERNAL_TEST_ENDPOINT must be an explicit http://127.0.0.1:PORT emulator")
	}
	bucketName := os.Getenv("TERNAL_TEST_BUCKET")
	if !strings.HasPrefix(bucketName, "ternal-contract-") || strings.ContainsAny(bucketName, "/\\ \t\r\n") {
		t.Fatal("TERNAL_TEST_BUCKET must be a disposable ternal-contract-* bucket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	for _, key := range []string{"TERNAL_DATA_CLUSTER_MEMBERS", "TERNAL_DATA_EXPECTED_MEMBER_IDS", "TERNAL_REQUIRE_DATA_ADMIN_TOKEN", "TERNAL_DATA_ADMIN_TOKEN", "TERNAL_DATA_SCHEMA_VERSION"} {
		t.Setenv(key, "")
	}
	t.Setenv("TERNAL_DATA_MULTI_NODE", "0")
	t.Setenv("TERNAL_DATA_LOCAL", "0")
	t.Setenv("TERNAL_DATA_BIND_ADDR", "127.0.0.1:0")
	t.Setenv("TERNAL_DATA_PEER_ADDR", "127.0.0.1:0")
	t.Setenv("TERNAL_DATA_CLUSTER_ID", "ternal-contract-"+provider)
	t.Setenv("TERNAL_DATA_NODE_ID", "node-1")
	t.Setenv("TERNAL_OBJECT_STORE_PROVIDER", provider)
	t.Setenv("TERNAL_OBJECT_STORE_BUCKET", bucketName)
	t.Setenv("TERNAL_OBJECT_STORE_PREFIX", "contract/"+uuid.NewString())
	t.Setenv("TERNAL_OBJECT_STORE_DURABILITY", "before-ack")
	t.Setenv("TERNAL_OBJECT_STORE_REGION", "")
	t.Setenv("TERNAL_OBJECT_STORE_INSECURE", "false")
	t.Setenv("TERNAL_OBJECT_STORE_ACCESS_KEY", "")
	t.Setenv("TERNAL_OBJECT_STORE_SECRET_KEY", "")
	t.Setenv("TERNAL_OBJECT_STORE_SESSION_TOKEN", "")
	for _, suffix := range []string{"STORAGE_ACCOUNT", "BLOB_ENDPOINT", "STORAGE_ACCOUNT_KEY", "CONNECTION_STRING", "TENANT_ID", "CLIENT_ID", "CLIENT_SECRET", "USER_ASSIGNED_ID", "EMULATOR"} {
		t.Setenv("TERNAL_OBJECT_STORE_AZURE_"+suffix, "")
	}
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	if provider == "s3" {
		t.Setenv("TERNAL_OBJECT_STORE_ENDPOINT", endpoint.Host)
		t.Setenv("TERNAL_OBJECT_STORE_INSECURE", "true")
		t.Setenv("TERNAL_OBJECT_STORE_REGION", "us-east-1")
		t.Setenv("TERNAL_OBJECT_STORE_ACCESS_KEY", "test")
		t.Setenv("TERNAL_OBJECT_STORE_SECRET_KEY", "test")
	} else if provider == "azure" {
		account := envOr("TERNAL_TEST_AZURE_STORAGE_ACCOUNT", "devstoreaccount1")
		key := os.Getenv("TERNAL_TEST_AZURE_STORAGE_ACCOUNT_KEY")
		if key == "" {
			t.Fatal("Azure emulator requires TERNAL_TEST_AZURE_STORAGE_ACCOUNT_KEY")
		}
		t.Setenv("TERNAL_OBJECT_STORE_ENDPOINT", "")
		t.Setenv("TERNAL_OBJECT_STORE_AZURE_STORAGE_ACCOUNT", account)
		t.Setenv("TERNAL_OBJECT_STORE_AZURE_BLOB_ENDPOINT", endpoint.String()+"/"+account)
		t.Setenv("TERNAL_OBJECT_STORE_AZURE_EMULATOR", "1")
		t.Setenv("TERNAL_OBJECT_STORE_AZURE_CONNECTION_STRING", "AccountName="+account+";AccountKey="+key+";BlobEndpoint="+endpoint.String()+"/"+account)
	} else {
		t.Setenv("TERNAL_OBJECT_STORE_ENDPOINT", "")
		t.Setenv("STORAGE_EMULATOR_HOST", endpoint.String())
		// Ternal uses ADC. Keep its token exchange local as well as its storage
		// requests; no real account or metadata endpoint is available here.
		tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"local-emulator-token","token_type":"Bearer","expires_in":3600}`)
		}))
		t.Cleanup(tokens.Close)
		credentials, err := json.Marshal(map[string]string{"type": "authorized_user", "client_id": "local", "client_secret": "local", "refresh_token": "local", "token_uri": tokens.URL})
		if err != nil {
			t.Fatal(err)
		}
		adc := filepath.Join(t.TempDir(), "emulator-adc.json")
		if err := os.WriteFile(adc, credentials, 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adc)
	}

	bucket, err := recoveryStorageFromEnv().bucket()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := bucket.Close(); err != nil {
			t.Error(err)
		}
	})
	return ctx, bucket
}

type providerObjectImage struct {
	Attributes objstore.ObjectAttributes
	Hash       [32]byte
}

func providerArchiveImage(t *testing.T, ctx context.Context, bucket objstore.Bucket, prefix string) map[string]providerObjectImage {
	t.Helper()
	objects := map[string]providerObjectImage{}
	err := bucket.Iter(ctx, prefix+"/", func(key string) error {
		attributes, err := bucket.Attributes(ctx, key)
		if err != nil {
			return err
		}
		reader, err := bucket.Get(ctx, key)
		if err != nil {
			return err
		}
		hash := sha256.New()
		_, readErr := io.Copy(hash, reader)
		closeErr := reader.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if attributes.Version == nil {
			t.Fatal("owned archive object has no provider version")
		}
		objects[key] = providerObjectImage{attributes, [32]byte(hash.Sum(nil))}
		return nil
	}, objstore.WithRecursiveIter())
	if err != nil || len(objects) == 0 {
		t.Fatalf("snapshot owned archive: count=%d error=%v", len(objects), err)
	}
	return objects
}

type providerFileImage struct {
	Mode     os.FileMode
	Size     int64
	Modified int64
	Hash     [32]byte
}

func providerDirectoryImage(t *testing.T, root string) map[string]providerFileImage {
	t.Helper()
	files := map[string]providerFileImage{}
	err := filepath.Walk(root, func(name string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		var hash [32]byte
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			hash = sha256.Sum256(data)
		} else if !info.IsDir() {
			t.Fatal("owned recovery fixture contains an unexpected special file")
		}
		files[name] = providerFileImage{info.Mode(), info.Size(), info.ModTime().UnixNano(), hash}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot owned recovery directories: %v", err)
	}
	return files
}

func providerCheckpointHost(ctx context.Context, bucket objstore.Bucket, prefix, work string, root *checkpoint.Checkpoint, hostID, wantName string) (matches bool, err error) {
	// The SDK exclusively creates download files; stale snapshots must not
	// leave those filenames behind for the next poll.
	dir, err := os.MkdirTemp(work, "checkpoint-")
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	manager := checkpoint.NewManager(readOnlyLocalBucket{bucket}, prefix, "", root.ConfigID)
	files, err := manager.DownloadAndVerifyRootFiles(ctx, root, dir)
	if err != nil {
		return false, err
	}
	var sqlFile string
	graph := false
	for _, file := range files {
		if file.Role == checkpoint.RoleSQLite {
			sqlFile = file.Path
		}
		graph = graph || file.Role == checkpoint.RoleGraphData
	}
	if sqlFile == "" || !graph {
		return false, errors.New("ordinary SQL checkpoint is missing its SQLite or Graph catalog snapshot")
	}
	// Read the downloaded checkpoint itself, not the live DB or its WAL.
	db, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: sqlFile, RawQuery: "mode=ro&immutable=1"}).String())
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var name string
	err = db.QueryRowContext(ctx, "SELECT name FROM hosts WHERE id = ?", hostID).Scan(&name)
	return err == nil && name == wantName, err
}

type providerPublisherDiagnostic struct {
	Status, Purpose, ConfigHash, OwnerHash string
	VersionHash, NextVersionHash           string
	VersionKind, NextVersionKind           int
	Generation, ReservedIndex, BoundIndex  uint64
	ObservedAtMS, LeaseUntilMS, TimeLeftMS int64
}

func providerDiagnosticHash(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}

func providerPublisherPurpose(value string) string {
	switch value {
	case "publisher", "generation", "maintenance":
		return value
	default:
		return "unrecognized"
	}
}

func readProviderPublisherDiagnostic(ctx context.Context, bucket objstore.Bucket, prefix string) providerPublisherDiagnostic {
	diagnostic := providerPublisherDiagnostic{Status: "attributes-before-error", VersionKind: -1, NextVersionKind: -1}
	key := path.Join(prefix, "checkpoint/PUBLISHER")
	before, err := bucket.Attributes(ctx, key)
	if err != nil {
		if bucket.IsObjNotFoundErr(err) {
			diagnostic.Status = "absent"
		}
		return diagnostic
	}
	if before.Version != nil {
		diagnostic.VersionKind = int(before.Version.Type)
		diagnostic.VersionHash = providerDiagnosticHash(fmt.Sprintf("%d:%s", before.Version.Type, before.Version.Value))
	}
	reader, err := bucket.Get(ctx, key)
	if err != nil {
		diagnostic.Status = "get-error"
		return diagnostic
	}
	const limit = 8 << 10
	data, readErr := io.ReadAll(io.LimitReader(reader, limit+1))
	closeErr := reader.Close()
	after, attributesErr := bucket.Attributes(ctx, key)
	if attributesErr != nil {
		diagnostic.Status = "attributes-after-error"
		return diagnostic
	}
	if after.Version != nil {
		diagnostic.NextVersionKind = int(after.Version.Type)
		diagnostic.NextVersionHash = providerDiagnosticHash(fmt.Sprintf("%d:%s", after.Version.Type, after.Version.Value))
	}
	if before.Version == nil || after.Version == nil {
		diagnostic.Status = "version-unavailable"
		return diagnostic
	}
	if !reflect.DeepEqual(before, after) {
		diagnostic.Status = "version-or-attributes-changed"
		return diagnostic
	}
	if readErr != nil || closeErr != nil {
		diagnostic.Status = "read-or-close-error"
		return diagnostic
	}
	if len(data) > limit {
		diagnostic.Status = "oversized"
		return diagnostic
	}
	var claim checkpoint.PublisherClaim
	if json.Unmarshal(data, &claim) != nil {
		diagnostic.Status = "malformed"
		return diagnostic
	}
	diagnostic.Status = "stable"
	diagnostic.Purpose = providerPublisherPurpose(claim.Purpose)
	diagnostic.ConfigHash = providerDiagnosticHash(fmt.Sprint(claim.ConfigID))
	diagnostic.OwnerHash = providerDiagnosticHash(claim.OwnerID)
	diagnostic.Generation, diagnostic.ReservedIndex, diagnostic.BoundIndex = claim.Generation, claim.ReservedIndex, claim.BoundIndex
	diagnostic.ObservedAtMS, diagnostic.LeaseUntilMS = time.Now().UnixMilli(), claim.LeaseUntilMS
	diagnostic.TimeLeftMS = claim.LeaseUntilMS - diagnostic.ObservedAtMS
	return diagnostic
}

func providerPublisherObservation(label string, event checkpoint.PublisherBusyObservation) string {
	phase := "unrecognized"
	switch event.Source {
	case "publisher_claim_active", "publisher_claim_conditional_exhausted", "generation_claim_active", "generation_claim_conditional_exhausted", "acquire_upload_ack", "acquire_confirmed", "renew_confirmed", "release_error", "release_fenced", "release_upload_ack":
		phase = event.Source
	}
	return fmt.Sprintf("publisher observer %s: phase=%s purpose=%s generation=%d reserved=%d bound=%d time_left_ms=%d observed_at_ms=%d owner_hash=%s owner_truncated=%t namespace_hash=%x version_hash=%x version_present=%t", label, phase, providerPublisherPurpose(event.Purpose), event.Generation, event.ReservedIndex, event.BoundIndex, event.LeaseRemainingMillis, event.ObservedAtMillis, providerDiagnosticHash(event.OwnerID), event.OwnerIDTruncated, event.NamespaceDigest, event.VersionDigest, event.VersionPresent)
}

type providerDiagnosticBucket struct {
	objstore.Bucket
	changeVersion bool
	getErr        error
	readErr       error
	attributes    int
}

func (b *providerDiagnosticBucket) Attributes(ctx context.Context, name string) (objstore.ObjectAttributes, error) {
	attributes, err := b.Bucket.Attributes(ctx, name)
	b.attributes++
	if b.changeVersion && b.attributes == 2 && attributes.Version != nil {
		version := *attributes.Version
		version.Value += "-changed"
		attributes.Version = &version
	}
	return attributes, err
}

func (b *providerDiagnosticBucket) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	if b.getErr != nil {
		return nil, b.getErr
	}
	if b.readErr != nil {
		return io.NopCloser(iotest.ErrReader(b.readErr)), nil
	}
	return b.Bucket.Get(ctx, name)
}

func TestProviderPublisherDiagnosticsAreReadOnlyAndSanitized(t *testing.T) {
	ctx := context.Background()
	const prefix = "owned-diagnostic"
	const poison = "must-not-log-owner-token-capability"
	if strings.Contains(providerPublisherObservation("test", checkpoint.PublisherBusyObservation{Source: poison, Purpose: poison, OwnerID: poison}), poison) {
		t.Fatal("observer output leaked unallowlisted metadata")
	}
	for _, test := range []struct {
		name, body, status           string
		changed, getError, readError bool
	}{
		{"stable", `{"config_id":1,"owner_id":"` + poison + `","purpose":"publisher","generation":2,"reserved_index":3,"bound_index":3,"lease_until_unix_ms":1234,"token":"` + poison + `","capabilities":"` + poison + `"}`, "stable", false, false, false},
		{"absent", "", "absent", false, false, false},
		{"changed", `{}`, "version-or-attributes-changed", true, false, false},
		{"malformed", `{`, "malformed", false, false, false},
		{"get-error", `{}`, "get-error", false, true, false},
		{"read-error", `{}`, "read-or-close-error", false, false, true},
		{"oversized", strings.Repeat("x", (8<<10)+1), "oversized", false, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			bucket := objstore.NewInMemBucket()
			if test.body != "" {
				if err := bucket.Upload(ctx, path.Join(prefix, "checkpoint/PUBLISHER"), strings.NewReader(test.body)); err != nil {
					t.Fatal(err)
				}
			}
			before, beforeErr := bucket.Attributes(ctx, path.Join(prefix, "checkpoint/PUBLISHER"))
			observed := &providerDiagnosticBucket{Bucket: bucket, changeVersion: test.changed}
			if test.getError {
				observed.getErr = errors.New(poison)
			}
			if test.readError {
				observed.readErr = errors.New(poison)
			}
			diagnostic := readProviderPublisherDiagnostic(ctx, readOnlyLocalBucket{observed}, prefix)
			if diagnostic.Status != test.status || strings.Contains(fmt.Sprint(diagnostic), poison) {
				t.Fatalf("diagnostic status or sanitization mismatch: status=%s", diagnostic.Status)
			}
			if test.status == "stable" && (diagnostic.OwnerHash != providerDiagnosticHash(poison) || diagnostic.ConfigHash != providerDiagnosticHash("1") || diagnostic.Purpose != "publisher") {
				t.Fatal("diagnostic did not preserve safe claim fields and identity hashes")
			}
			afterAttributes, afterErr := bucket.Attributes(ctx, path.Join(prefix, "checkpoint/PUBLISHER"))
			if !reflect.DeepEqual(before, afterAttributes) || (beforeErr != nil) != (afterErr != nil) {
				t.Fatal("diagnostic mutated the publisher version or attributes")
			}
			if test.body != "" {
				reader, err := bucket.Get(ctx, path.Join(prefix, "checkpoint/PUBLISHER"))
				if err != nil {
					t.Fatal(err)
				}
				after, readErr := io.ReadAll(reader)
				closeErr := reader.Close()
				if readErr != nil || closeErr != nil || string(after) != test.body {
					t.Fatal("diagnostic mutated the publisher object")
				}
			}
		})
	}
}

func assertProviderCheckpointHost(t *testing.T, ctx context.Context, bucket objstore.Bucket, config rhiza.Config, hostID, wantName string) *checkpoint.Checkpoint {
	t.Helper()
	prefix := path.Join(config.ObjStorePrefix, config.ClusterID)
	archive := recovery.NewManager(readOnlyLocalBucket{bucket}, prefix, 1)
	defer archive.Close()
	work := t.TempDir()
	checkpointCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var lastErr error
	var certified *checkpoint.Checkpoint
	err := waitUntilReady(checkpointCtx, func() bool {
		if lastErr = archive.Load(checkpointCtx); lastErr != nil {
			return false
		}
		seal, _, ok := archive.RecoveryBase()
		if !ok {
			return false
		}
		manager := checkpoint.NewManager(readOnlyLocalBucket{bucket}, prefix, "", seal.ConfigID)
		root, err := manager.OpenRoot(checkpointCtx, uint64(seal.Index), seal.RootHash)
		lastErr = err
		if err != nil {
			return false
		}
		if root.Hash != seal.StateHash {
			t.Fatal("published checkpoint does not match the certified state hash")
		}
		matches, err := providerCheckpointHost(checkpointCtx, bucket, prefix, work, root, hostID, wantName)
		lastErr = err
		if err == nil && matches {
			certified = root
		}
		return err == nil && matches
	})
	if err != nil {
		t.Fatalf("certified checkpoint lacks the updated application host: %v (last read: %v)", err, lastErr)
	}
	return certified
}

func TestProviderCheckpointHostRetriesStaleSnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	config := rhiza.Config{Local: true, NodeID: "checkpoint-retry", ClusterID: "checkpoint-retry", DataDir: t.TempDir(), ObjStoreProvider: "filesystem", ObjStoreDir: t.TempDir(), ObjStorePrefix: uuid.NewString(), CheckpointInterval: 20 * time.Millisecond}
	seed, err := openRhiza(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if seed != nil {
			if err := seed.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	if err := seed.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.ExecContext(ctx, "CREATE TABLE hosts (id TEXT PRIMARY KEY, name TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	bucket, err := filesystem.NewBucket(config.ObjStoreDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := bucket.Close(); err != nil {
			t.Error(err)
		}
	})
	var roots []*checkpoint.Checkpoint
	for _, mutation := range []struct{ name, sql string }{
		{"stale", "INSERT INTO hosts (id, name) VALUES ('retry-host', ?)"},
		{"fresh", "UPDATE hosts SET name = ? WHERE id = 'retry-host'"},
	} {
		response, err := seed.ExecContext(ctx, mutation.sql, mutation.name)
		if err != nil {
			t.Fatal(err)
		}
		var root *checkpoint.Checkpoint
		var lastErr error
		err = waitUntilReady(ctx, func() bool {
			archive, err := recovery.OpenLocalArchive(ctx, readOnlyLocalBucket{bucket}, localNamespace(config))
			lastErr = err
			if err != nil || archive.Snapshot() == nil || uint64(archive.Snapshot().Seal.Index) < response.Slot {
				return false
			}
			snapshot := archive.Snapshot()
			root, lastErr = checkpoint.NewManager(readOnlyLocalBucket{bucket}, localNamespace(config), "", snapshot.Seal.ConfigID).OpenRoot(ctx, uint64(snapshot.Seal.Index), snapshot.PortableRoot)
			return lastErr == nil
		})
		if err != nil {
			t.Fatalf("publish %s SQL checkpoint: %v (last read: %v)", mutation.name, err, lastErr)
		}
		roots = append(roots, root)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	seed = nil
	work := t.TempDir()
	attempts := 0
	err = waitUntilReady(ctx, func() bool {
		root := roots[min(attempts, 1)]
		attempts++
		matches, err := providerCheckpointHost(ctx, bucket, localNamespace(config), work, root, "retry-host", "fresh")
		if err != nil {
			t.Fatalf("checkpoint attempt %d: %v", attempts, err)
		}
		if attempts == 1 && matches {
			t.Fatal("stale snapshot unexpectedly contained the fresh SQL value")
		}
		if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
			t.Fatalf("checkpoint attempt %d retained downloads: count=%d error=%v", attempts, len(entries), err)
		}
		return matches
	})
	if err != nil || attempts != 2 {
		t.Fatalf("stale-to-fresh checkpoint retry: attempts=%d error=%v", attempts, err)
	}
}

// TestRhizaProviderContract runs only against an explicitly selected local
// emulator; an ordinary unit-test run must never discover cloud credentials.
func TestRhizaProviderContract(t *testing.T) {
	ctx, bucket := providerContractSetup(t)
	t.Run("actual-adapter-operations", func(t *testing.T) {
		name := "contract/" + uuid.NewString()
		if _, err := bucket.Get(ctx, name); !bucket.IsObjNotFoundErr(err) {
			t.Fatalf("missing-object classification: %v", err)
		}
		if err := bucket.Upload(ctx, name, strings.NewReader("first"), objstore.WithIfNotExists()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := bucket.Delete(cleanupCtx, name); err != nil && !bucket.IsObjNotFoundErr(err) {
				t.Errorf("clean up owned object %q: %v", name, err)
			}
		})
		if err := bucket.Upload(ctx, name, strings.NewReader("duplicate"), objstore.WithIfNotExists()); !bucket.IsConditionNotMetErr(err) {
			t.Fatalf("conditional-create conflict classification: %v", err)
		}
		attributes, err := bucket.Attributes(ctx, name)
		if err != nil || attributes.Size != 5 || attributes.Version == nil {
			t.Fatalf("attributes = %#v, error = %v", attributes, err)
		}
		if err := bucket.Upload(ctx, name, strings.NewReader("second"), objstore.WithIfMatch(attributes.Version)); err != nil {
			t.Fatal(err)
		}
		if err := bucket.Upload(ctx, name, strings.NewReader("stale"), objstore.WithIfMatch(attributes.Version)); !bucket.IsConditionNotMetErr(err) {
			t.Fatalf("stale-version conflict classification: %v", err)
		}
		reader, err := bucket.Get(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(reader)
		closeErr := reader.Close()
		if readErr != nil || closeErr != nil || string(body) != "second" {
			t.Fatalf("get = %q, read error = %v, close error = %v", body, readErr, closeErr)
		}
		reader, err = bucket.GetRange(ctx, name, 1, 3)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr = io.ReadAll(reader)
		closeErr = reader.Close()
		if readErr != nil || closeErr != nil || string(body) != "eco" {
			t.Fatalf("range get = %q, read error = %v, close error = %v", body, readErr, closeErr)
		}
		found := false
		if err := bucket.Iter(ctx, "contract/", func(entry string) error { found = found || entry == name; return nil }); err != nil || !found {
			t.Fatalf("list contains object = %v, error = %v", found, err)
		}
		if err := bucket.Delete(ctx, name); err != nil {
			t.Fatal(err)
		}
		if exists, err := bucket.Exists(ctx, name); err != nil || exists {
			t.Fatalf("exists after deletion = %v, error = %v", exists, err)
		}
	})

	// Graceful closes verify persistence and restore, not exact-ACK crash durability.
	t.Run("ternal-configured-before-ack-graceful-reopen-and-empty-cache-restore", func(t *testing.T) {
		var observerMu sync.Mutex
		var firstEvent, lastEvent checkpoint.PublisherBusyObservation
		var eventCount uint64
		ctx := checkpoint.WithPublisherBusyObserver(ctx, func(event checkpoint.PublisherBusyObservation) {
			observerMu.Lock()
			defer observerMu.Unlock()
			if eventCount == 0 {
				firstEvent = event
			}
			lastEvent = event
			eventCount++
		})
		t.Setenv("TERNAL_DATA_CHECKPOINT_INTERVAL", "20ms")
		t.Setenv("TERNAL_TRUST_ANCHOR_CONFIGMAP", "provider-contract")
		t.Setenv("TERNAL_TRUST_ANCHOR_NAMESPACE", "test")
		record := storageBindingFromEnv()
		record.Token, record.Bootstrap = uuid.NewString(), true
		anchor := &memoryAnchor{record: record}
		previous := kubernetesAnchorBackend
		kubernetesAnchorBackend = func(string, string) trustAnchorBackend { return anchor }
		t.Cleanup(func() { kubernetesAnchorBackend = previous })
		dir := t.TempDir()
		config, err := rhizaConfigFromEnv(dir)
		if err != nil || config.Local || config.ObjStoreDurability != rhiza.ObjectStoreDurabilityBeforeAck {
			t.Fatalf("production configuration: Local=%v durability=%q, error=%v", config.Local, config.ObjStoreDurability, err)
		}
		t.Setenv("TERNAL_DATA_DIR", dir)
		current, err := OpenFromEnv(ctx)
		if err != nil {
			t.Fatal(err)
		}
		assertReady := func() {
			t.Helper()
			if err := current.Ready(ctx); err != nil {
				t.Fatalf("standalone application readiness: %v", err)
			}
			if err := current.requireMigrated(ctx); err != nil {
				t.Fatalf("standalone application migrations: %v", err)
			}
			settled, _, err := anchor.Get(ctx)
			if err != nil || settled.Bootstrap || settled.PendingEpoch != nil || settled.StorageID != storageBindingFromEnv().StorageID {
				t.Fatal("standalone trust bootstrap was not settled against the configured archive")
			}
		}
		t.Cleanup(func() {
			if current != nil {
				if err := current.Close(); err != nil {
					t.Errorf("close owned store: %v", err)
				}
			}
		})
		assertReady()
		host, err := current.CreateHost(ctx, NewHost{Name: "provider-host", EndpointID: strings.Repeat("a", 64), SSHUser: "ops", SSHPort: 2222}, "provider-contract")
		if err != nil {
			t.Fatal(err)
		}
		if err := current.UpdateHost(ctx, host.ID, NewHost{Name: "provider-updated", EndpointID: host.EndpointID, SSHUser: "ops", SSHPort: 2222}, "provider-contract"); err != nil {
			t.Fatal(err)
		}
		expectedName := "provider-updated"
		for _, dataDir := range []string{dir, t.TempDir()} {
			certified := assertProviderCheckpointHost(t, ctx, bucket, config, host.ID, expectedName)
			closeStarted := time.Now()
			closeErr := current.Close()
			closeFinished, closeContextErr := time.Now(), ctx.Err()
			if closeErr != nil {
				t.Logf("standalone Close failed: started=%s finished=%s original_context_error=%v", closeStarted.UTC().Format(time.RFC3339Nano), closeFinished.UTC().Format(time.RFC3339Nano), closeContextErr)
				t.Fatal(closeErr)
			}
			if err := current.Ready(ctx); err == nil {
				t.Fatal("closed previous standalone writer still serves readiness")
			}
			current = nil
			t.Setenv("TERNAL_DATA_DIR", dataDir)
			openStarted := time.Now()
			current, err = OpenFromEnv(ctx)
			openFinished, openContextErr := time.Now(), ctx.Err()
			if dataDir != dir {
				// No network diagnostics precede Close or cold Open: preserve the
				// original release/admission timing and report its outcome first.
				observerMu.Lock()
				first, last, count := firstEvent, lastEvent, eventCount
				observerMu.Unlock()
				t.Logf("standalone cold lifecycle: close_started=%s close_finished=%s close_ok=%t close_context_error=%v open_started=%s open_finished=%s open_ok=%t open_context_error=%v certified_index=%d certified_generation=%d certified_config_hash=%s certified_root_hash=%x observer_events=%d observer_scope=open-context-derived", closeStarted.UTC().Format(time.RFC3339Nano), closeFinished.UTC().Format(time.RFC3339Nano), closeErr == nil, closeContextErr, openStarted.UTC().Format(time.RFC3339Nano), openFinished.UTC().Format(time.RFC3339Nano), err == nil, openContextErr, certified.Index, certified.Generation, providerDiagnosticHash(fmt.Sprint(certified.ConfigID)), certified.RootHash, count)
				if count > 0 {
					t.Log(providerPublisherObservation("first", first))
					t.Log(providerPublisherObservation("last", last))
				}
				diagnosticCtx, cancelDiagnostic := context.WithTimeout(context.Background(), 5*time.Second)
				diagnostic := readProviderPublisherDiagnostic(diagnosticCtx, readOnlyLocalBucket{bucket}, path.Join(config.ObjStorePrefix, config.ClusterID))
				cancelDiagnostic()
				t.Logf("publisher after cold Open outcome (read-only, not a readiness gate): %+v", diagnostic)
			}
			if err != nil {
				t.Fatal(err)
			}
			assertReady()
			loaded, err := current.GetHost(ctx, host.ID)
			if err != nil || loaded == nil || loaded.Name != expectedName {
				t.Fatalf("restored host = %#v, error=%v", loaded, err)
			}
			expectedName += "-reopened"
			if err := current.UpdateHost(ctx, host.ID, NewHost{Name: expectedName, EndpointID: host.EndpointID, SSHUser: "ops", SSHPort: 2222}, "provider-contract"); err != nil {
				t.Fatal(err)
			}
		}
		if err := current.DeleteHost(ctx, host.ID, "provider-contract"); err != nil {
			t.Fatal(err)
		}
		if loaded, err := current.GetHost(ctx, host.ID); err != nil || loaded != nil {
			t.Fatalf("deleted host = %#v, error=%v", loaded, err)
		}
	})

	t.Run("local-seeded-preflight-init-restore-write-reopen-and-total-loss", func(t *testing.T) {
		for _, name := range []string{"TERNAL_DATA_ADMIN_TOKEN", "TERNAL_DATA_BIND_ADDR", "TERNAL_DATA_PEER_ADDR", "TERNAL_DATA_CLUSTER_MEMBERS", "TERNAL_DATA_EXPECTED_MEMBER_IDS", "TERNAL_OPERATOR_BIND", "TERNAL_DATA_ENABLE_RECONFIGURATION", "TERNAL_DATA_LEARNER", "TERNAL_OBJECT_STORE_DIR"} {
			t.Setenv(name, "")
		}
		t.Setenv("TERNAL_DATA_LOCAL", "1")
		t.Setenv("TERNAL_REQUIRE_DATA_ADMIN_TOKEN", "0")
		t.Setenv("TERNAL_LOCAL_WRITER_GC_QUIESCENCE_ACK", "1")
		t.Setenv("TERNAL_LOCAL_PREFLIGHT_SCOPE", uuid.NewString())
		t.Setenv("TERNAL_OBJECT_STORE_PREFIX", "local-contract/"+uuid.NewString())
		t.Setenv("TERNAL_DATA_CHECKPOINT_INTERVAL", "15m")
		t.Setenv("TERNAL_TRUST_ANCHOR_CONFIGMAP", "local-provider-contract")
		t.Setenv("TERNAL_TRUST_ANCHOR_NAMESPACE", "test")
		root := t.TempDir()
		dataDir, stage := filepath.Join(root, "data"), filepath.Join(root, "stage")
		if err := os.Mkdir(stage, 0700); err != nil {
			t.Fatal(err)
		}
		receiptPath := filepath.Join(stage, "preflight.json")
		t.Setenv("TERNAL_DATA_DIR", dataDir)
		t.Setenv("TERNAL_LOCAL_PREFLIGHT_STAGING_DIR", stage)
		t.Setenv("TERNAL_LOCAL_PREFLIGHT_RECEIPT_FILE", receiptPath)
		config, err := rhizaConfigFromEnv(dataDir)
		if err != nil || !config.Local || config.BindAddr != "" || config.PeerAddr != "" || config.AdminToken != "" || config.PeerToken != "" || len(config.Members) != 0 || config.ObjStoreDurability != rhiza.ObjectStoreDurabilityBeforeAck {
			t.Fatalf("Local configuration has networking or incorrect durability: %v", err)
		}
		record := storageBindingFromEnv()
		record.Token, record.Bootstrap = uuid.NewString(), true
		anchor := &memoryAnchor{record: record}
		previous := kubernetesAnchorBackend
		kubernetesAnchorBackend = func(string, string) trustAnchorBackend { return anchor }
		t.Cleanup(func() { kubernetesAnchorBackend = previous })

		// Explicit manual fixture seeding uses the published SDK, not Ternal's
		// guarded startup. The seed writer is closed before preflight or main.
		seedConfig := config
		seedConfig.DataDir = filepath.Join(root, "manual-seed")
		seedConfig.CheckpointInterval = 20 * time.Millisecond
		seed, err := openRhiza(ctx, seedConfig)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if seed != nil {
				if err := seed.Close(); err != nil {
					t.Errorf("close owned manual seed: %v", err)
				}
			}
		})
		if err := seed.WaitReady(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.ExecContext(ctx, "CREATE TABLE provider_seed (id INTEGER PRIMARY KEY)"); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.ExecContext(ctx, "INSERT INTO provider_seed (id) VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		// The public SDK checkpoints on a timer. Wait for a certified snapshot
		// through a read-only view before closing the writer, then verify it again
		// after quiescence before starting either init phase.
		checkpointCtx, cancelCheckpoint := context.WithTimeout(ctx, 30*time.Second)
		var checkpointErr error
		err = waitUntilReady(checkpointCtx, func() bool {
			archive, err := recovery.OpenLocalArchive(checkpointCtx, readOnlyLocalBucket{bucket}, localNamespace(config))
			checkpointErr = err
			return err == nil && archive.Snapshot() != nil
		})
		cancelCheckpoint()
		if err != nil {
			t.Fatalf("manual seed checkpoint publication: %v (last archive read: %v)", err, checkpointErr)
		}
		if err := seed.Close(); err != nil {
			t.Fatal(err)
		}
		seed = nil
		archive, err := recovery.OpenLocalArchive(ctx, readOnlyLocalBucket{bucket}, localNamespace(config))
		if err != nil || archive.Snapshot() == nil {
			t.Fatalf("quiescent manual seed lacks a certified checkpoint: %v", err)
		}
		assertTrustRefused := func() {
			t.Helper()
			valid, rv := anchor.record, anchor.rv
			defer func() { anchor.record, anchor.rv = valid, rv }()
			localBefore := providerDirectoryImage(t, root)
			remoteBefore := providerArchiveImage(t, ctx, bucket, path.Join(config.ObjStorePrefix, config.ClusterID))
			for _, refusal := range []string{"pending", "wrong-binding"} {
				anchor.record = valid
				if refusal == "pending" {
					epoch := valid.Epoch + 1
					anchor.record.PendingEpoch, anchor.record.PendingID = &epoch, uuid.NewString()
				} else {
					anchor.record.StorageID = "wrong-" + valid.StorageID
				}
				refused := anchor.record
				for _, attempt := range []struct {
					name string
					run  func() error
				}{
					{"preflight", func() error { return LocalPreflightFromEnv(ctx) }},
					{"restore", func() error { return LocalRestoreFromEnv(ctx) }},
					{"main", func() error {
						opened, err := OpenFromEnv(ctx)
						if opened != nil {
							if closeErr := opened.Close(); closeErr != nil {
								t.Fatalf("close unexpectedly opened Local store: %v", closeErr)
							}
						}
						return err
					}},
				} {
					wantError := "pending application write"
					if refusal == "wrong-binding" {
						wantError = "invalid or mismatched trust anchor"
					}
					if err := attempt.run(); err == nil || !strings.Contains(err.Error(), wantError) {
						t.Fatalf("%s with %s authority: expected trust refusal, got %v", attempt.name, refusal, err)
					}
					if !reflect.DeepEqual(localBefore, providerDirectoryImage(t, root)) {
						t.Fatalf("%s with %s authority mutated the owned DataDir or staging tree", attempt.name, refusal)
					}
					if !reflect.DeepEqual(remoteBefore, providerArchiveImage(t, ctx, bucket, path.Join(config.ObjStorePrefix, config.ClusterID))) {
						t.Fatalf("%s with %s authority mutated archive names, versions or contents", attempt.name, refusal)
					}
					if !reflect.DeepEqual(anchor.record, refused) || anchor.rv != rv {
						t.Fatalf("%s with %s authority mutated the trust record", attempt.name, refusal)
					}
				}
			}
		}
		assertTrustRefused()
		before := providerArchiveImage(t, ctx, bucket, localNamespace(config))
		if err := LocalPreflightFromEnv(ctx); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(before, providerArchiveImage(t, ctx, bucket, localNamespace(config))) {
			t.Fatal("read-only preflight mutated archive object versions, contents or names")
		}
		if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
			t.Fatalf("preflight touched main DataDir: %v", err)
		}
		receipt, err := os.ReadFile(receiptPath)
		if err != nil {
			t.Fatal(err)
		}
		if entries, err := os.ReadDir(stage); err != nil || len(entries) != 1 || entries[0].Name() != "preflight.json" {
			t.Fatalf("preflight retained download/staging artifacts: %v %v", entries, err)
		}
		if err := LocalRestoreFromEnv(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dataDir, localModeMarker)); err != nil {
			t.Fatalf("init restore did not prepare shared DataDir: %v", err)
		}
		restored, err := openRhiza(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		tables, queryErr := restored.queryRaw(ctx, "SELECT name FROM sqlite_master WHERE name IN ('hosts', 'provider_seed') ORDER BY name")
		closeErr := restored.Close()
		if queryErr != nil || closeErr != nil || tables == nil || !reflect.DeepEqual(tables.rows, [][]any{{"provider_seed"}}) {
			t.Fatalf("init lost seed data or ran application migrations: tables=%#v query=%v close=%v", tables, queryErr, closeErr)
		}
		// Main must reopen the identical restored root and storage identity.
		current, err := OpenFromEnv(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if current != nil {
				if err := current.Close(); err != nil {
					t.Errorf("close owned Local store: %v", err)
				}
			}
		})
		var seedID int64
		if err := current.db.QueryRowContext(ctx, "SELECT id FROM provider_seed").Scan(&seedID); err != nil || seedID != 1 {
			t.Fatalf("valid authority did not recover original SQL row: id=%d error=%v", seedID, err)
		}
		host, err := current.CreateHost(ctx, NewHost{Name: "local-provider-host", EndpointID: strings.Repeat("c", 64), SSHUser: "ops", SSHPort: 2222}, "provider-contract")
		if err != nil {
			t.Fatal(err)
		}
		updatedName := "local-provider-updated"
		if err := current.UpdateHost(ctx, host.ID, NewHost{Name: updatedName, EndpointID: host.EndpointID, SSHUser: "ops", SSHPort: 2222}, "provider-contract"); err != nil {
			t.Fatal(err)
		}
		if err := current.Close(); err != nil {
			t.Fatal(err)
		}
		current = nil
		assertTrustRefused()
		// An app-container restart does not rerun init. Keep the identical
		// receipt while the same writer's archived history has advanced.
		if after, err := os.ReadFile(receiptPath); err != nil || !bytes.Equal(receipt, after) {
			t.Fatalf("main modified preflight receipt: %v", err)
		}
		current, err = OpenFromEnv(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := current.GetHost(ctx, host.ID); err != nil || got == nil || got.Name != updatedName {
			t.Fatalf("same-receipt restart lost host: %#v %v", got, err)
		}
		if err := current.Close(); err != nil {
			t.Fatal(err)
		}
		current = nil
		// Preserve the stopped root as evidence, then emulate a fresh Pod's
		// emptyDir without touching the independent archive or trust authority.
		if err := os.Rename(dataDir, dataDir+"-before-total-loss"); err != nil {
			t.Fatal(err)
		}
		if err := LocalRestoreFromEnv(ctx); err != nil {
			t.Fatal(err)
		}
		current, err = OpenFromEnv(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := current.Ready(ctx); err != nil {
			t.Fatalf("main was not ready after init restored a fresh DataDir: %v", err)
		}
		if got, err := current.GetHost(ctx, host.ID); err != nil || got == nil || got.Name != updatedName {
			t.Fatalf("init restore after total loss lost host: %#v %v", got, err)
		}
		if err := current.DeleteHost(ctx, host.ID, "provider-contract"); err != nil {
			t.Fatal(err)
		}
		if got, err := current.GetHost(ctx, host.ID); err != nil || got != nil {
			t.Fatalf("deleted Local host = %#v, error=%v", got, err)
		}
	})
}

func TestRecoveryStorageRejectsUnknownProvider(t *testing.T) {
	if _, err := (recoveryStorage{Provider: "unknown", Bucket: "ternal-contract-unsupported"}).bucket(); err == nil || !strings.Contains(err.Error(), "unsupported recovery object store provider") {
		t.Fatalf("unknown provider must remain explicitly unsupported, got %v", err)
	}
}
