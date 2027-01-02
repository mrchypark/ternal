package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/mrchypark/rhiza"
	"github.com/mrchypark/rhiza/pkg/managedruntime"
	"github.com/mrchypark/rhiza/pkg/operator"
	"github.com/mrchypark/ternal/internal/core"
	"github.com/mrchypark/ternal/internal/operatoridentity"
)

const (
	schemaVersion              = 1
	sessionRevocationRetention = 10 * time.Minute
)

func sessionRevocationCleanupCutoff(now int64) int64 {
	return now - int64(sessionRevocationRetention/time.Second)
}

type Store struct {
	db   *rhizaSQL
	mu   ctxRWMutex
	path string
	// settleMu guards the trust settlement state Open publishes.  A store whose
	// anchored pair is not established yet stays alive but unready.
	settleMu         sync.Mutex
	settleCancel     context.CancelFunc
	reconcileCancel  context.CancelFunc
	reconcileDone    chan struct{}
	reconcileTrigger chan struct{}
	trustNeeded      bool
	trustSettled     bool
}

// trustReady reports whether this store may serve Ternal reads.  A configured
// trust anchor that has not settled withholds readiness instead of failing
// open on a pair this process cannot prove.
func (s *Store) trustReady() error {
	s.settleMu.Lock()
	defer s.settleMu.Unlock()
	if s.trustNeeded && !s.trustSettled {
		return fmt.Errorf("trust anchor is not settled")
	}
	return nil
}

// markTrustSettled publishes that the anchored pair is durable here.
func (s *Store) markTrustSettled() {
	s.settleMu.Lock()
	defer s.settleMu.Unlock()
	s.trustSettled = true
}

// settleInBackground keeps working on the anchored pair after Open returned.
// Exiting instead would remove this voter from the quorum that has to resolve
// the obligation, so the process stays alive and unready until it settles.
// The startup state is the foreground attempt's, so the reservation it
// already proposed stays this process's own fence instead of looking like an
// unprovable peer operation.
func (s *Store) settleInBackground(anchor *trustAnchor, state *trustStartup, cause error) {
	ctx, cancel := context.WithCancel(context.Background())
	s.settleMu.Lock()
	s.trustNeeded = true
	s.settleCancel = cancel
	s.settleMu.Unlock()
	go func() {
		defer cancel()
		if err := s.settleTrustAnchor(ctx, anchor, state); err != nil {
			return // Close ended the wait.
		}
		s.activateTrust(anchor)
	}()
	if cause != nil {
		log.Printf("trust anchor unsettled, Ternal readiness withheld until this node proves the pair: %v", cause)
	}
}

// trustReconcileInterval paces background reconciliation when an active cluster
// observes an unsettled pendingEpoch in the trust anchor ConfigMap.
var trustReconcileInterval = 5 * time.Second

func (s *Store) activateTrust(anchor *trustAnchor) {
	s.settleMu.Lock()
	if s.reconcileCancel != nil {
		prevCancel := s.reconcileCancel
		prevDone := s.reconcileDone
		s.reconcileCancel = nil
		s.reconcileDone = nil
		s.settleMu.Unlock()
		prevCancel()
		if prevDone != nil {
			<-prevDone
		}
		s.settleMu.Lock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	trigger := make(chan struct{}, 1)
	done := make(chan struct{})
	interval := trustReconcileInterval
	s.reconcileCancel = cancel
	s.reconcileDone = done
	s.reconcileTrigger = trigger
	s.trustSettled = true
	s.settleMu.Unlock()

	s.db.setPendingTrustHandler(s.triggerTrustReconcile)
	s.db.enableTrust(anchor)
	go func() {
		defer close(done)
		s.runTrustReconciler(ctx, anchor, trigger, interval)
	}()
}

func (s *Store) triggerTrustReconcile() {
	s.settleMu.Lock()
	trigger := s.reconcileTrigger
	s.settleMu.Unlock()
	if trigger == nil {
		return
	}
	select {
	case trigger <- struct{}{}:
	default:
	}
}

// runTrustReconciler stays completely idle during healthy operation and only
// wakes when a read, write, or readiness check observes a pendingEpoch. It
// reconciles committed or definitively rejected pending writes safely via
// recoverPendingTrust and leaves unknown outcomes fail-closed.
func (s *Store) runTrustReconciler(ctx context.Context, anchor *trustAnchor, trigger <-chan struct{}, interval time.Duration) {
	var lastLog time.Time
	var lastErr string
	for {
		select {
		case <-ctx.Done():
			return
		case <-trigger:
		}
		for {
			done, err := s.reconcilePendingTrustOnce(ctx, anchor)
			if done {
				if lastErr != "" {
					log.Printf("trust anchor pending reconciliation settled")
					lastErr = ""
				}
				break
			}
			if err != nil {
				msg := err.Error()
				if msg != lastErr || time.Since(lastLog) >= 30*time.Second {
					log.Printf("trust anchor pending reconciliation deferred: %v", err)
					lastErr = msg
					lastLog = time.Now()
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(interval):
			}
		}
	}
}

func (s *Store) reconcilePendingTrustOnce(ctx context.Context, anchor *trustAnchor) (bool, error) {
	opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	unlock, ok := s.db.acquireTrustWrite(opCtx)
	if !ok {
		return false, opCtx.Err()
	}
	defer unlock()
	record, rv, err := anchor.get(opCtx)
	if err != nil {
		return false, err
	}
	if record.PendingEpoch == nil {
		return true, nil
	}
	if err := s.recoverPendingTrust(opCtx, anchor, record, rv); err != nil {
		return false, err
	}
	return true, nil
}

// acquireWrite blocks for the write lock, abandoning the wait with
// ok=false when ctx expires instead of defeating the caller's budget.
func (s *Store) acquireWrite(ctx context.Context) (release func(), ok bool) {
	if !s.mu.Lock(ctx) {
		return nil, false
	}
	return s.mu.Unlock, true
}

// acquireRead is acquireWrite for the read lock.
func (s *Store) acquireRead(ctx context.Context) (release func(), ok bool) {
	if !s.mu.RLock(ctx) {
		return nil, false
	}
	return s.mu.RUnlock, true
}

// OperatorHandler exposes the rhiza recovery and membership management
// endpoints. The operator drives them over TERNAL_OPERATOR_BIND; Ternal's own
// configuration stays TERNAL_* and never names the storage engine.
func (s *Store) OperatorHandler() http.Handler {
	if direct, ok := s.db.db.(*rhiza.DB); ok {
		return direct.OperatorHandler()
	}
	return http.NotFoundHandler()
}

// HandoffWait bounds both the SDK drain lease and the wait for verified Green
// targets. Allow one managed startup window, including archive restoration.
const HandoffWait = 5 * time.Minute

// WithLiveHandoff keeps the operator controls, write queue and forwarding in
// Rhiza. Direct apps have no guard and retain their router.
func (s *Store) WithLiveHandoff(next http.Handler) http.Handler {
	if app, ok := s.db.db.(managedruntime.App); ok {
		return managedruntime.WithLiveHandoff(next, app, managedruntime.LiveHandoffOptions{
			Wait:           HandoffWait,
			ReadinessPaths: []string{"/ready", "/health"},
		})
	}
	return next
}

type NewHost struct {
	Name       string            `json:"name"`
	EndpointID string            `json:"endpoint_id"`
	SSHUser    string            `json:"ssh_user,omitempty"`
	Tags       map[string]string `json:"tags,omitempty"`
	SSHPort    uint16            `json:"ssh_port,omitempty"`
	Status     string            `json:"status,omitempty"`
	Owner      string            `json:"owner,omitempty"`
	LastSeen   *int64            `json:"last_seen,omitempty"`
}

type NewPolicy struct {
	Name         string   `json:"name"`
	Principal    string   `json:"principal"`
	HostSelector string   `json:"host_selector"`
	SSHUsers     []string `json:"ssh_users"`
	ExpiresAt    *int64   `json:"expires_at,omitempty"`
}

type SshKey struct {
	ID          string `json:"id"`
	UserID      string `json:"user_id"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	CreatedAt   int64  `json:"created_at"`
}

type AccessRequest struct {
	ID        string `json:"id"`
	UserID    string `json:"user_id"`
	HostID    string `json:"host_id"`
	SSHUser   string `json:"ssh_user"`
	Status    string `json:"status"`
	CreatedAt int64  `json:"created_at"`
}

type AccessGrant struct {
	ID           string `json:"id"`
	RequestID    string `json:"request_id"`
	UserID       string `json:"user_id"`
	HostID       string `json:"host_id"`
	SSHUser      string `json:"ssh_user"`
	ExpiresAt    int64  `json:"expires_at"`
	EphemeralKey string `json:"ephemeral_key,omitempty"`
	KeyInstalled bool   `json:"key_installed"`
	CreatedAt    int64  `json:"created_at"`
}

type AuditEvent struct {
	ID         string          `json:"id"`
	Action     string          `json:"action"`
	Resource   string          `json:"resource"`
	ResourceID string          `json:"resource_id"`
	UserID     string          `json:"user_id,omitempty"`
	Before     json.RawMessage `json:"before,omitempty"`
	After      json.RawMessage `json:"after,omitempty"`
	CreatedAt  int64           `json:"created_at"`
}

type ManufacturingToken struct {
	ID        string `json:"id"`
	Token     string `json:"token,omitempty"`
	BatchID   string `json:"batch_id,omitempty"`
	ExpiresAt *int64 `json:"expires_at,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

type ManufacturingBatch struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	SerialPrefix string `json:"serial_prefix"`
	Status       string `json:"state"`
	ExpiresAt    int64  `json:"expires_at"`
	MaxDevices   int64  `json:"max_devices"`
	UsedCount    int64  `json:"used_count"`
	ClosedAt     *int64 `json:"closed_at,omitempty"`
	CreatedAt    int64  `json:"created_at"`
}

type Device struct {
	ID                    string `json:"id"`
	HostID                string `json:"host_id"`
	EndpointID            string `json:"endpoint_id"`
	SSHHostKeyFingerprint string `json:"ssh_host_key_fingerprint"`
	DevicePublicKey       string `json:"device_public_key"`
	State                 string `json:"state"`
	SerialNumber          string `json:"serial_number,omitempty"`
	Model                 string `json:"model,omitempty"`
	EnrolledAt            int64  `json:"enrolled_at"`
	LastSeenAt            *int64 `json:"last_seen_at,omitempty"`
}

type EndpointDiscovery struct {
	HostID          string   `json:"host_id"`
	DirectAddresses []string `json:"direct_addresses,omitempty"`
	RelayURLs       []string `json:"relay_urls,omitempty"`
	UpdatedAt       int64    `json:"updated_at"`
}

type RelayAccessGrant struct {
	ID               string `json:"id"`
	HostID           string `json:"host_id"`
	ClientEndpointID string `json:"client_endpoint_id"`
	ExpiresAt        int64  `json:"expires_at"`
	CreatedAt        int64  `json:"created_at"`
}

func Open(ctx context.Context, dataDir string) (*Store, error) {
	if expected := os.Getenv("TERNAL_DATA_SCHEMA_VERSION"); expected != "" && expected != fmt.Sprint(schemaVersion) {
		return nil, fmt.Errorf("TERNAL_DATA_SCHEMA_VERSION must be %d for this binary", schemaVersion)
	}
	config, err := rhizaConfigFromEnv(dataDir)
	if err != nil {
		return nil, err
	}
	if err := prepareLocalOpen(ctx, config); err != nil {
		return nil, fmt.Errorf("data mode preflight: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	dbPath := filepath.Join(dataDir, "ternal.db")
	db, err := openRhiza(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	return initializeStore(ctx, db, dbPath)
}

func initializeStore(ctx context.Context, db *rhizaSQL, dbPath string) (*Store, error) {
	startupCtx, cancelStartup := context.WithTimeout(ctx, 5*time.Minute)
	defer cancelStartup()
	if err := db.WaitReady(startupCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("wait for database readiness: %w", err)
	}
	s := &Store{db: db, path: dbPath}
	anchor, err := trustAnchorFromEnv()
	if err != nil {
		db.Close()
		return nil, err
	}
	if anchor == nil {
		if err := s.migrate(startupCtx); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
		return s, nil
	}
	// Serving Ternal data unfenced is the failure the anchor exists to prevent,
	// so the store stays closed until the pair is established here.
	db.requireTrust()
	// One startup state covers the foreground attempt and the background
	// continuation: the reservation this process proposes belongs to the
	// process, not to one attempt, so a foreground deadline or a lost CAS
	// response cannot hand this node's own fence to the background as a
	// stranger's operation it has no way to prove.
	state := &trustStartup{}
	// The fence has to be resolvable by this process before it can serve, but
	// waiting on a peer here would hold the pod in its startup probe until that
	// peer can commit.  A bounded attempt settles the common case; anything
	// longer continues in the background while the pod stays alive, serves its
	// data node, and reports unready.
	settleCtx, cancelSettle := context.WithTimeout(startupCtx, trustStartupBudget)
	err = s.settleTrustAnchor(settleCtx, anchor, state)
	cancelSettle()
	if err != nil {
		// A voter that cannot yet prove the anchored pair is not ready to serve
		// Ternal reads, but its data node is part of the quorum that has to
		// resolve the obligation.  Keep it running unready instead of exiting,
		// which would take away the very member the resolution needs.
		s.settleInBackground(anchor, state, err)
		return s, nil
	}
	s.activateTrust(anchor)
	return s, nil
}

func OpenFromEnv(ctx context.Context) (*Store, error) {
	if expected := os.Getenv("TERNAL_DATA_SCHEMA_VERSION"); expected != "" && expected != fmt.Sprint(schemaVersion) {
		return nil, fmt.Errorf("TERNAL_DATA_SCHEMA_VERSION must be %d for this binary", schemaVersion)
	}
	if os.Getenv("TERNAL_OPERATOR_BIND") != "" {
		return nil, fmt.Errorf("legacy operator listener is incompatible with the app runtime")
	}
	dir := envOr("TERNAL_DATA_DIR", "ternal-data")
	var app managedruntime.App
	var err error
	if operatoridentity.Managed() {
		if err := validateManagedStorage(); err != nil {
			return nil, err
		}
		app, err = managedruntime.OpenAppFromEnvironment(ctx)
	} else {
		if _, present := os.LookupEnv("TERNAL_GUARD_SERVICE"); present {
			return nil, fmt.Errorf("TERNAL_GUARD_SERVICE requires a managed identity")
		}
		config, configErr := rhizaConfigFromEnv(dir)
		if configErr != nil {
			return nil, configErr
		}
		if err := prepareLocalOpen(ctx, config); err != nil {
			return nil, fmt.Errorf("data mode preflight: %w", err)
		}
		app, err = operatoridentity.OpenDirect(ctx, config)
	}
	if err != nil {
		return nil, fmt.Errorf("open app runtime: %w", err)
	}
	return initializeStore(ctx, &rhizaSQL{db: app}, filepath.Join(dir, "ternal.db"))
}

// The operator supplies the physical generation and credentials. The external
// Ternal anchor binds the logical cluster and public archive root, never a
// second independently selected object store.
func validateManagedStorage() error {
	if os.Getenv("TERNAL_DATA_LOCAL") == "1" || os.Getenv("TERNAL_DATA_CLUSTER_MEMBERS") != "" ||
		os.Getenv("TERNAL_DATA_NODE_ID") != "" || os.Getenv("TERNAL_OBJECT_STORE_DIR") != "" {
		return fmt.Errorf("direct data settings cannot be used with a managed identity")
	}
	if os.Getenv("TERNAL_DATA_CLUSTER_ID") == "" || os.Getenv("TERNAL_OBJECT_STORE_BUCKET") == "" ||
		os.Getenv("TERNAL_OBJECT_STORE_PREFIX") == "" || os.Getenv("TERNAL_OBJECT_STORE_DURABILITY") != "before-ack" {
		return fmt.Errorf("managed runtime requires an explicit cluster, archive root and before-ack durability")
	}
	if _, err := trustAnchorFromEnv(); err != nil {
		return err
	}
	f, err := os.Open(operator.V1Alpha2ManagedRuntimeProfilePath)
	if err != nil {
		return fmt.Errorf("managed runtime profile unavailable: %w", err)
	}
	defer f.Close()
	p, err := operator.DecodeV1Alpha2RuntimeProfile(f)
	if err != nil {
		return fmt.Errorf("invalid managed runtime profile: %w", err)
	}
	return matchManagedStorage(p)
}

func matchManagedStorage(p operator.V1Alpha2RuntimeProfile) error {
	s := p.Storage
	c := recoveryStorageFromEnv()
	// Compare the logical root, not a generation's physical prefix. Rhiza
	// verifies that prefix against the live assignment and replacement pin.
	if p.ApplicationProtocol != "rhiza-managed-request-append-only/v1" ||
		s.ObjStoreDurability != "before-ack" || string(s.ObjStoreProvider) != c.Provider ||
		s.ObjStoreBucket != c.Bucket || s.ObjStorePrefix != c.Prefix ||
		s.ObjStoreInsecure != c.Insecure || s.ObjStoreRegion != c.Region {
		return fmt.Errorf("managed runtime protocol or archive differs from Ternal configuration")
	}
	if c.Provider == "azure" {
		// The SDK uses a suffix unless the connection string selects the
		// Blob service. Bind the effective URL, not the generic endpoint.
		profile := azureStorageConfig{
			Account:          s.ObjStoreAzureStorageAccount,
			ConnectionString: s.ObjStoreAzureConnectionString,
			Emulator:         c.Azure.Emulator,
			BlobEndpoint: azureEndpointFromRhiza(rhiza.Config{
				ObjStoreAzureStorageAccount:   s.ObjStoreAzureStorageAccount,
				ObjStoreAzureConnectionString: s.ObjStoreAzureConnectionString,
				ObjStoreEndpoint:              s.ObjStoreEndpoint,
			}),
		}
		if _, err := profile.normalized(); err != nil || c.azureErr != nil || profile.Account != c.Azure.Account || profile.BlobEndpoint != c.Azure.BlobEndpoint {
			return fmt.Errorf("managed Azure account or Blob endpoint differs from Ternal configuration")
		}
	} else if s.ObjStoreEndpoint != c.Endpoint {
		return fmt.Errorf("managed archive endpoint differs from Ternal configuration")
	}
	// Offline Helm rendering cannot inspect the private profile. Bind its
	// guard to the exact Service for which the chart restricts probe traffic.
	service, guarded := os.LookupEnv("TERNAL_GUARD_SERVICE")
	if guarded != p.HasGuardProfile() || (guarded && (service == "" || service != p.Service)) {
		return fmt.Errorf("managed guard service differs from Ternal configuration")
	}
	if p.HasGuardProfile() {
		if p.GuardVersion() != operator.BeforeAckVersion || p.Policy.AllowDataLoss {
			return fmt.Errorf("managed recovery requires embedded before-ack guard without data loss")
		}
		// The SDK authenticates a challenge with the runtime profile's admin
		// token. It must not also be a Ternal application credential.
		if len(s.AdminToken) < 32 || !operator.ValidGuardBearerToken(s.AdminToken) {
			return fmt.Errorf("managed recovery requires a dedicated bearer token of at least 32 bytes")
		}
		for _, key := range []string{"TERNAL_DATA_ADMIN_TOKEN", "TERNAL_SESSION_KEY", "TERNAL_OIDC_CLIENT_SECRET", "TERNAL_RELAY_ACCESS_TOKEN"} {
			if s.AdminToken == os.Getenv(key) {
				return fmt.Errorf("managed recovery credential must differ from %s", key)
			}
		}
	}
	return nil
}

func (s *Store) Close() error {
	s.settleMu.Lock()
	if s.settleCancel != nil {
		s.settleCancel()
		s.settleCancel = nil
	}
	reconcileCancel := s.reconcileCancel
	reconcileDone := s.reconcileDone
	s.reconcileCancel = nil
	s.reconcileDone = nil
	s.reconcileTrigger = nil
	s.settleMu.Unlock()
	s.db.setPendingTrustHandler(nil)
	if reconcileCancel != nil {
		reconcileCancel()
	}
	if reconcileDone != nil {
		<-reconcileDone
	}
	return s.db.Close()
}

// Ready verifies that the store can serve a linearizable read. This is stricter
// than process liveness and fails when the embedded data node cannot reach the
// consistency level required by API reads.
func (s *Store) Ready(ctx context.Context) error {
	if err := s.trustReady(); err != nil {
		return err
	}
	row := s.db.QueryRowContext(ctx, `SELECT 1`)
	var value int
	if err := row.Scan(&value); err != nil {
		return fmt.Errorf("readiness query: %w", err)
	}
	if value != 1 {
		return fmt.Errorf("readiness query returned %d", value)
	}
	return nil
}

// trustStartupRetryDelay paces the join-and-follow loop.  A voter whose peer
// holds the fence keeps its data node alive on this cadence instead of exiting
// and destroying the quorum the peer needs.
const trustStartupRetryDelay = 250 * time.Millisecond

// trustStartupBudget bounds the foreground settlement attempt.  A fence that
// is resolvable here settles well inside this; one that depends on a peer's
// commit continues in the background so the pod can start, stay alive, and
// report unready while its data node keeps the quorum reachable.
// It is a variable so a test can exercise the deadline path without waiting
// the budget out; the deadline only decides where settlement continues, never
// what this process still owes.
var trustStartupBudget = 30 * time.Second

// trustStartup records what one Open already did, so a retry after contention
// or after a partial attempt never repeats a completed obligation.
type trustStartup struct {
	// attempted is the reservation ID this Open proposed, minted once and
	// reused by every retry.  A CAS whose response never arrived may still have
	// been applied, so finding this ID in the anchor is proof the fence in it
	// is this Open's own reservation.  Minting a second ID on a retry discards
	// that proof while the first attempt is still in flight: the retry reads
	// the unchanged predecessor, and the delayed attempt then lands as a
	// reservation this process can no longer claim.
	attempted string
	// reserved is set only once the anchor is known to carry this Open's own
	// reservation.  A definite CAS loser keeps it false so it can still follow
	// the peer that won.
	reserved  bool
	pendingID string // the reservation this Open owns, empty before it reserves
}

// settleTrustAnchor drives one Open until the local database pair matches the
// external anchor.  The anchor is pre-created by deployment; this process
// never creates or deletes it.  Contention and an unresolved peer operation
// are retried here instead of ending the process: this data node is part of
// the quorum that has to resolve them.
func (s *Store) settleTrustAnchor(ctx context.Context, anchor *trustAnchor, state *trustStartup) error {
	for {
		err := s.settleTrustAnchorOnce(ctx, anchor, state)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("settle trust anchor: %w (last attempt: %v)", ctx.Err(), err)
		case <-time.After(trustStartupRetryDelay):
		}
	}
}

// settleTrustAnchorOnce runs one attempt.  An older local pair and an unknown
// request outcome withhold Ternal readiness; only a reservation this Open took
// creates the migration obligation, and it is never taken twice.
func (s *Store) settleTrustAnchorOnce(ctx context.Context, anchor *trustAnchor, state *trustStartup) error {
	record, rv, err := anchor.get(ctx)
	if err != nil {
		return err
	}
	if record.PendingEpoch != nil {
		if state.attempted != "" && record.PendingID == state.attempted {
			// Our own reservation: finish the obligation it created.  The ID
			// this Open proposed proves ownership even when the CAS that
			// published it lost its response.
			state.reserved = true
			state.pendingID = record.PendingID
			return s.finishMigrationFence(ctx, anchor, record)
		}
		if s.db.verifyDBTrust(ctx, *record.PendingEpoch, record.PendingID) == nil {
			// A peer's fence whose authorized write is already durable here.
			// This node owes the migration that write carried, not a second
			// reservation: taking one would advance the epoch the peer
			// already advanced.
			return s.convergeFence(ctx, anchor, record)
		}
		// A peer's operation whose outcome this node cannot prove yet.  The
		// trust row is never replayed from here: resolving an unknown outcome
		// by replaying only the trust update would fabricate the pair.
		return s.recoverPendingTrust(ctx, anchor, record, rv)
	}
	if !state.reserved {
		behind, err := s.migrationPending(ctx)
		if err != nil {
			return err
		}
		// Only a bootstrap fence is worth reserving.  The first finalization
		// consumes Bootstrap permanently, so once any voter has established
		// the pair, the others catch up by replication instead of advancing
		// the epoch a peer already advanced.
		if behind && record.Bootstrap {
			reserved, err := s.beginMigrationFence(ctx, anchor, record, rv, state)
			if err != nil {
				return err
			}
			return s.finishMigrationFence(ctx, anchor, reserved)
		}
		if behind {
			// The pair is established; this node is only behind on the schema
			// that fence authorized, which replication delivers.
			if err := s.catchUpMigration(ctx); err != nil {
				return err
			}
		}
	}
	return s.finishTrustStartup(ctx, anchor)
}

// finishMigrationFence drives a reserved fence to completion.  The write that
// commits the tail uses the reservation's own request ID, so it stays the one
// operation the anchor authorized, and it is safe to retry because the
// migration is idempotent and a durable tail only needs the finalization.
func (s *Store) finishMigrationFence(ctx context.Context, anchor *trustAnchor, pending trustAnchorRecord) error {
	if pending.PendingEpoch == nil {
		return fmt.Errorf("missing migration trust fence")
	}
	if s.db.verifyDBTrust(ctx, *pending.PendingEpoch, pending.PendingID) == nil {
		return s.convergeFence(ctx, anchor, pending)
	}
	if err := s.prepareMigrationTrustState(ctx, pending); err != nil {
		return err
	}
	if err := s.migrate(ctx); err != nil {
		return err
	}
	return s.completeMigrationFence(ctx, anchor, pending)
}

// convergeFence closes a fence whose authorized trust tail is already durable
// here.  The pending pair is unique to that one operation, so finding it in
// the replicated database is evidence the operation committed; this node only
// still owes the migration the fence was reserved for.  Anything short of
// that leaves the fence and Ternal readiness untouched.
func (s *Store) convergeFence(ctx context.Context, anchor *trustAnchor, pending trustAnchorRecord) error {
	if err := s.catchUpMigration(ctx); err != nil {
		return err
	}
	return s.finalizeTrustFence(ctx, anchor, pending)
}

// catchUpMigration finishes the migration a fence was reserved for on a node
// that did not reserve it.  The reservation is already consumed or is being
// consumed here, so this is catch-up work: it never advances the epoch and
// never leaves a second fence behind.  The durable marker is the proof, so a
// node that cannot migrate keeps withholding Ternal readiness instead of
// serving reads against tables it has not built.
func (s *Store) catchUpMigration(ctx context.Context) error {
	behind, err := s.migrationPending(ctx)
	if err != nil {
		return err
	}
	if behind {
		if err := s.migrate(ctx); err != nil {
			return err
		}
	}
	return s.requireMigrated(ctx)
}

// migrationPending reports whether this database still owes the schema
// migration this binary carries.  The durable marker decides, so a peer's
// completed fence and later epoch bumps are catch-up work rather than a new
// obligation to advance the epoch.
func (s *Store) migrationPending(ctx context.Context) (bool, error) {
	count, version, err := s.schemaMarker(ctx)
	if err != nil {
		return false, err
	}
	return count != 1 || version != schemaVersion, nil
}

// schemaMarker reads the durable migration marker.  A database without the
// marker table reports (0, 0), which counts as unmigrated.
func (s *Store) schemaMarker(ctx context.Context) (int, int, error) {
	exists, err := s.tableExists(ctx, "ternal_schema")
	if err != nil || !exists {
		return 0, 0, err
	}
	rows, err := s.db.queryRaw(ctx, `SELECT COUNT(*), COALESCE(MAX(version), 0) FROM ternal_schema`)
	if err != nil {
		return 0, 0, err
	}
	if !rows.Next() {
		return 0, 0, fmt.Errorf("read schema version")
	}
	var count, version int
	if err := rows.Scan(&count, &version); err != nil {
		return 0, 0, err
	}
	return count, version, nil
}

// requireMigrated proves the migration this binary carries is durable here,
// so a fence can only be finalized once its migration is really committed.
func (s *Store) requireMigrated(ctx context.Context) error {
	count, version, err := s.schemaMarker(ctx)
	if err != nil {
		return err
	}
	if count != 1 || version != schemaVersion {
		return fmt.Errorf("unsupported Ternal schema version")
	}
	return nil
}

func (s *Store) finishTrustStartup(ctx context.Context, anchor *trustAnchor) error {
	record, _, err := anchor.get(ctx)
	if err != nil {
		return err
	}
	if record.PendingEpoch != nil {
		return fmt.Errorf("trust anchor has unresolved pending write")
	}
	return s.db.verifyDBTrust(ctx, record.Epoch, record.Token)
}

func (s *Store) tableExists(ctx context.Context, name string) (bool, error) {
	count, err := s.countTables(ctx, name)
	if err != nil {
		return false, err
	}
	return count == 1, nil
}

// countTables counts how many of the named tables exist.  It reads through the
// raw path on purpose: schema introspection is not Ternal data and has to work
// while the anchored pair is still unsettled, which is when migrations run.
func (s *Store) countTables(ctx context.Context, names ...string) (int, error) {
	args := make([]any, len(names))
	for i, name := range names {
		args[i] = name
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")
	rows, err := s.db.queryRaw(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN (`+placeholders+`)`, args...)
	if err != nil {
		return 0, err
	}
	if !rows.Next() {
		return 0, fmt.Errorf("inspect tables")
	}
	var count int
	if err := rows.Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func (s *Store) trustStateExists(ctx context.Context) (bool, error) {
	return s.tableExists(ctx, "trust_state")
}

func (s *Store) prepareMigrationTrustState(ctx context.Context, pending trustAnchorRecord) error {
	exists, err := s.trustStateExists(ctx)
	if err != nil {
		return err
	}
	if exists {
		return s.db.verifyDBTrust(ctx, pending.Epoch, pending.Token)
	}
	if !pending.Bootstrap {
		return fmt.Errorf("database trust state is missing")
	}
	request := rhiza.ExecuteRequest{RequestID: uuid.NewString(), Statements: []rhiza.SQLStatement{{SQL: `CREATE TABLE trust_state (id INTEGER PRIMARY KEY CHECK(id=1), epoch INTEGER NOT NULL, token TEXT NOT NULL)`}, {SQL: `INSERT INTO trust_state (id, epoch, token) VALUES (1, ?, ?)`, Args: []any{pending.Epoch, pending.Token}}}}
	if err := rhiza.ValidateExecuteRequest(request); err != nil {
		return err
	}
	if _, err := s.db.execRaw(ctx, request); err != nil {
		return fmt.Errorf("bootstrap trust state: %w", err)
	}
	return s.db.verifyDBTrust(ctx, pending.Epoch, pending.Token)
}

// beginMigrationFence reserves the one bootstrap fence.  It reserves against
// the exact anchor record the caller decided on, so the bootstrap it observed
// is the bootstrap it reserves under: a peer that consumes Bootstrap in
// between makes this compare-and-swap conflict instead of letting this node
// reserve a second fence on an anchor that is already established.
func (s *Store) beginMigrationFence(ctx context.Context, anchor *trustAnchor, record trustAnchorRecord, rv string, state *trustStartup) (trustAnchorRecord, error) {
	if record.PendingEpoch != nil {
		return trustAnchorRecord{}, fmt.Errorf("trust anchor has unresolved pending write")
	}
	if !record.Bootstrap {
		return trustAnchorRecord{}, fmt.Errorf("trust anchor bootstrap is already consumed")
	}
	exists, err := s.trustStateExists(ctx)
	if err != nil {
		return trustAnchorRecord{}, err
	}
	if exists {
		if err := s.db.verifyDBTrust(ctx, record.Epoch, record.Token); err != nil {
			return trustAnchorRecord{}, err
		}
	}
	next := record.Epoch + 1
	pending := record
	pending.PendingEpoch = &next
	// One reservation identity per Open, minted before the first
	// compare-and-swap is issued and reused by every retry.  A CAS whose
	// response is lost may still be applied after the next read returns the
	// unchanged predecessor, and this ID is what proves the fence it published
	// is this process's own.  A peer that wins the race proposes an ID of its
	// own, so a stable ID never claims a peer's reservation.
	if state.attempted == "" {
		state.attempted = uuid.NewString()
	}
	pending.PendingID = state.attempted
	one := int64(1)
	if err := rhiza.ValidateExecuteRequest(rhiza.ExecuteRequest{RequestID: pending.PendingID, Statements: []rhiza.SQLStatement{{SQL: `UPDATE trust_state SET epoch=?, token=? WHERE id=1 AND epoch=? AND token=?`, Args: []any{next, pending.PendingID, record.Epoch, record.Token}, ExpectedRowsAffected: &one}}}); err != nil {
		return trustAnchorRecord{}, err
	}
	if _, err := anchor.cas(ctx, rv, pending); err != nil {
		return trustAnchorRecord{}, err
	}
	state.reserved = true
	state.pendingID = pending.PendingID
	return pending, nil
}

func (s *Store) completeMigrationFence(ctx context.Context, anchor *trustAnchor, pending trustAnchorRecord) error {
	if pending.PendingEpoch == nil {
		return fmt.Errorf("missing migration trust fence")
	}
	one := int64(1)
	request := rhiza.ExecuteRequest{RequestID: pending.PendingID, Statements: []rhiza.SQLStatement{{SQL: `UPDATE trust_state SET epoch=?, token=? WHERE id=1 AND epoch=? AND token=?`, Args: []any{*pending.PendingEpoch, pending.PendingID, pending.Epoch, pending.Token}, ExpectedRowsAffected: &one}}}
	if err := rhiza.ValidateExecuteRequest(request); err != nil {
		return err
	}
	if _, err := s.db.execRaw(ctx, request); err != nil {
		return fmt.Errorf("commit migration trust tail: %w", err)
	}
	return s.finalizeTrustFence(ctx, anchor, pending)
}

// finalizeTrustFence closes a reserved fence once both halves of the pair are
// durable: the trust tail this process wrote and the migration the fence was
// reserved for.  The anchor is re-read first so a competing process cannot
// make this one finalize an unrelated state.
func (s *Store) finalizeTrustFence(ctx context.Context, anchor *trustAnchor, pending trustAnchorRecord) error {
	current, rv, err := anchor.get(ctx)
	if err != nil {
		return err
	}
	if current.PendingEpoch == nil || *current.PendingEpoch != *pending.PendingEpoch || current.PendingID != pending.PendingID {
		return fmt.Errorf("migration trust fence changed")
	}
	if err := s.db.verifyDBTrust(ctx, *pending.PendingEpoch, pending.PendingID); err != nil {
		return err
	}
	if err := s.requireMigrated(ctx); err != nil {
		return err
	}
	final := current
	final.Epoch = *current.PendingEpoch
	final.Token = current.PendingID
	final.PendingEpoch = nil
	final.PendingID = ""
	final.Bootstrap = false
	_, err = anchor.cas(ctx, rv, final)
	return err
}

func (s *Store) recoverPendingTrust(ctx context.Context, anchor *trustAnchor, pending trustAnchorRecord, rv string) error {
	status, err := s.db.db.RequestStatus(ctx, rhiza.RequestStatusRequest{Kind: rhiza.RequestKindSQL, RequestID: pending.PendingID})
	if err != nil {
		return fmt.Errorf("read pending trust request: %w", err)
	}
	if status.State == string(rhiza.MutationCommitted) && pending.PendingEpoch != nil && s.db.verifyDBTrust(ctx, *pending.PendingEpoch, pending.PendingID) == nil {
		// Confirm the configured durability barrier (including before-ack
		// object-store archival) covers the committed pending write before
		// advancing the external trust anchor. Because Rhiza's QLog is strictly
		// ordered, a no-op conditional UPDATE that passes Execute proves the
		// entire prefix up to (pendingEpoch, pendingID) is durably archived.
		one := int64(1)
		barrierReq := rhiza.ExecuteRequest{
			RequestID: uuid.NewString(),
			Statements: []rhiza.SQLStatement{{
				SQL:                  `UPDATE trust_state SET epoch = epoch WHERE id = 1 AND epoch = ? AND token = ?`,
				Args:                 []any{*pending.PendingEpoch, pending.PendingID},
				ExpectedRowsAffected: &one,
			}},
		}
		if err := rhiza.ValidateExecuteRequest(barrierReq); err != nil {
			return fmt.Errorf("validate pending trust durability barrier: %w", err)
		}
		if _, err := s.db.execRaw(ctx, barrierReq); err != nil {
			return fmt.Errorf("confirm pending trust durability (epoch=%d pending_epoch=%d): %w", pending.Epoch, *pending.PendingEpoch, err)
		}
		final := pending
		final.Epoch = *pending.PendingEpoch
		final.Token = pending.PendingID
		final.PendingEpoch = nil
		final.PendingID = ""
		final.Bootstrap = false
		_, err := anchor.cas(ctx, rv, final)
		return err
	}
	if status.State == string(rhiza.MutationRejected) && s.db.verifyDBTrust(ctx, pending.Epoch, pending.Token) == nil {
		final := pending
		final.PendingEpoch = nil
		final.PendingID = ""
		_, err := anchor.cas(ctx, rv, final)
		return err
	}
	if pending.PendingEpoch != nil {
		return fmt.Errorf("trust anchor has unresolved pending write (epoch=%d pending_epoch=%d request_status=%s)", pending.Epoch, *pending.PendingEpoch, status.State)
	}
	return fmt.Errorf("trust anchor has unresolved pending write")
}

func (s *Store) migrate(ctx context.Context) error {
	// The schema inspection reads stay on the raw path: a migration runs while
	// the anchored pair is still unsettled, so the fenced read path is closed.
	schemaTables, err := s.countTables(ctx, "ternal_schema")
	if err != nil {
		return fmt.Errorf("inspect schema marker: %w", err)
	}
	legacyTables, err := s.countTables(ctx, "hosts", "policies", "access_grants", "devices", "relay_access_grants")
	if err != nil {
		return fmt.Errorf("inspect legacy schema: %w", err)
	}
	if schemaTables == 0 && legacyTables != 0 {
		return fmt.Errorf("unsupported pre-Go Ternal schema; use an empty greenfield data directory")
	}

	migrations := []string{
		`CREATE TABLE IF NOT EXISTS ternal_schema (
			version INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS hosts (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			endpoint_id TEXT NOT NULL,
			ssh_user TEXT NOT NULL DEFAULT 'root',
			tags TEXT NOT NULL DEFAULT '{}',
			ssh_port INTEGER NOT NULL DEFAULT 22,
			status TEXT NOT NULL DEFAULT 'unknown',
			owner TEXT NOT NULL DEFAULT '',
			last_seen INTEGER,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS policies (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			principal TEXT NOT NULL,
			host_selector TEXT NOT NULL,
			ssh_users TEXT NOT NULL DEFAULT '[]',
			expires_at INTEGER,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS ssh_keys (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			public_key TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS access_requests (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			host_id TEXT NOT NULL,
			ssh_user TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS access_grants (
			id TEXT PRIMARY KEY,
			request_id TEXT NOT NULL,
			user_id TEXT NOT NULL,
			host_id TEXT NOT NULL,
			ssh_user TEXT NOT NULL,
			expires_at INTEGER NOT NULL,
			ephemeral_key TEXT,
			key_installed INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS revoked_sessions (
			cookie_hash TEXT PRIMARY KEY,
			expires_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS revoked_sessions_expires_at ON revoked_sessions (expires_at)`,
		`CREATE TABLE IF NOT EXISTS audit_events (
			id TEXT PRIMARY KEY,
			action TEXT NOT NULL,
			resource TEXT NOT NULL,
			resource_id TEXT NOT NULL,
			user_id TEXT,
			before_json TEXT,
			after_json TEXT,
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS manufacturing_tokens (
			id TEXT PRIMARY KEY,
			token_hash TEXT NOT NULL UNIQUE,
			batch_id TEXT,
			expires_at INTEGER,
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS manufacturing_batches (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			serial_prefix TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,
			status TEXT NOT NULL DEFAULT 'open',
			expires_at INTEGER NOT NULL,
			max_devices INTEGER NOT NULL,
			used_count INTEGER NOT NULL DEFAULT 0,
			closed_at INTEGER,
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS devices (
			id TEXT PRIMARY KEY,
			host_id TEXT NOT NULL,
			endpoint_id TEXT NOT NULL,
			ssh_host_key_fingerprint TEXT NOT NULL,
			device_public_key TEXT NOT NULL UNIQUE,
			state TEXT NOT NULL DEFAULT 'manufactured',
			serial_number TEXT UNIQUE,
			model TEXT,
			enrolled_at INTEGER NOT NULL,
			last_seen_at INTEGER
		)`,
		`CREATE INDEX IF NOT EXISTS idx_access_grants_user ON access_grants (user_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_access_requests_user ON access_requests (user_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS endpoint_discovery (
			host_id TEXT PRIMARY KEY,
			direct_addresses TEXT NOT NULL DEFAULT '[]',
			relay_urls TEXT NOT NULL DEFAULT '[]',
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS relay_access_grants (
			id TEXT PRIMARY KEY,
			host_id TEXT NOT NULL,
			client_endpoint_id TEXT NOT NULL,
			expires_at INTEGER NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS authorized_keys_snapshots (
			host_id TEXT NOT NULL,
			ssh_user TEXT NOT NULL,
			generation INTEGER NOT NULL,
			digest TEXT NOT NULL,
			PRIMARY KEY (host_id, ssh_user)
		)`,
		`CREATE TABLE IF NOT EXISTS authorized_keys_snapshot_grants (
			host_id TEXT NOT NULL,
			ssh_user TEXT NOT NULL,
			grant_id TEXT NOT NULL,
			PRIMARY KEY (host_id, ssh_user, grant_id)
		)`,
		`INSERT INTO ternal_schema (version)
		 SELECT 1 WHERE NOT EXISTS (SELECT 1 FROM ternal_schema)`,
	}
	statements := make([]rhiza.SQLStatement, len(migrations))
	for i, migration := range migrations {
		statements[i] = rhiza.SQLStatement{SQL: migration}
	}
	if err := s.db.Migrate(ctx, []rhiza.Migration{{Version: schemaVersion, Name: "ternal-v1", Statements: statements}}); err != nil {
		return fmt.Errorf("execute migration: %w", err)
	}
	return s.requireMigrated(ctx)
}

func (s *Store) RevokeSession(ctx context.Context, cookie string, expiresAt int64) error {
	if cookie == "" || expiresAt <= nowUnix() {
		return fmt.Errorf("invalid session revocation")
	}
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	if _, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO revoked_sessions (cookie_hash, expires_at) VALUES (?, ?)`, hashSecret(cookie), expiresAt); err != nil {
		return err
	}
	_, _ = s.db.ExecContext(ctx,
		`DELETE FROM revoked_sessions WHERE cookie_hash IN (
			SELECT cookie_hash FROM revoked_sessions WHERE expires_at <= ? ORDER BY expires_at LIMIT 100
		)`, sessionRevocationCleanupCutoff(nowUnix()))
	return nil
}

func (s *Store) SessionRevoked(ctx context.Context, cookie string) (bool, error) {
	if cookie == "" {
		return false, nil
	}
	// Rhiza orders this read against revocations; avoid a non-cancellable wait
	// behind unrelated writes before entering the context-aware read barrier.
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM revoked_sessions WHERE cookie_hash = ? AND expires_at > ?`,
		hashSecret(cookie), nowUnix(),
	).Scan(&count)
	return count == 1, err
}

func newID() string {
	return uuid.New().String()
}

func nowUnix() int64 {
	return time.Now().Unix()
}

var (
	ErrValidation = errors.New("validation error")
	ErrConflict   = errors.New("conflict")
)

func validatePolicy(p NewPolicy) error {
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("%w: policy name is required", ErrValidation)
	}
	if strings.TrimSpace(p.Principal) == "" {
		return fmt.Errorf("%w: policy principal is required", ErrValidation)
	}
	if strings.TrimSpace(p.HostSelector) == "" {
		return fmt.Errorf("%w: policy host_selector is required", ErrValidation)
	}
	if len(p.SSHUsers) == 0 {
		return fmt.Errorf("%w: policy ssh_users must contain at least one user", ErrValidation)
	}
	for _, u := range p.SSHUsers {
		if strings.TrimSpace(u) == "" {
			return fmt.Errorf("%w: policy ssh_users must not contain empty entries", ErrValidation)
		}
	}
	return nil
}

func (s *Store) CreateHost(ctx context.Context, h NewHost, actor string) (*core.Host, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return nil, fmt.Errorf("audit actor is required")
	}
	id := newID()
	now := nowUnix()
	if h.SSHUser == "" {
		h.SSHUser = "root"
	}
	if !core.ValidHostName(h.Name) {
		return nil, fmt.Errorf("%w: invalid host name", ErrValidation)
	}
	if !core.ValidSSHUser(h.SSHUser) {
		return nil, fmt.Errorf("%w: invalid ssh user", ErrValidation)
	}
	if h.SSHPort == 0 {
		h.SSHPort = 22
	}
	if h.Status == "" {
		h.Status = "unknown"
	}
	tagsJSON, _ := json.Marshal(h.Tags)
	statement := rhiza.SQLStatement{SQL: `INSERT INTO hosts (id, name, endpoint_id, ssh_user, tags, ssh_port, status, owner, last_seen, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, Args: []any{id, h.Name, h.EndpointID, h.SSHUser, string(tagsJSON), h.SSHPort, h.Status, h.Owner, h.LastSeen, now, now}}
	_, err := s.db.ExecTransactionResult(ctx, statement,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) VALUES (?, 'host.created', 'host', ?, ?, ?)`, Args: []any{newID(), id, actor, now}})
	if err != nil {
		return nil, err
	}
	return &core.Host{
		ID: id, Name: h.Name, EndpointID: h.EndpointID, SSHUser: h.SSHUser,
		Tags: h.Tags, SSHPort: h.SSHPort, Status: h.Status, Owner: h.Owner, LastSeen: h.LastSeen,
	}, nil
}

func (s *Store) ListHosts(ctx context.Context) ([]core.Host, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, endpoint_id, ssh_user, tags, ssh_port, status, owner, last_seen FROM hosts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []core.Host
	for rows.Next() {
		var h core.Host
		var tagsJSON string
		if err := rows.Scan(&h.ID, &h.Name, &h.EndpointID, &h.SSHUser, &tagsJSON, &h.SSHPort, &h.Status, &h.Owner, &h.LastSeen); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(tagsJSON), &h.Tags)
		hosts = append(hosts, h)
	}
	return hosts, rows.Err()
}

func (s *Store) GetHost(ctx context.Context, id string) (*core.Host, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	var h core.Host
	var tagsJSON string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, endpoint_id, ssh_user, tags, ssh_port, status, owner, last_seen FROM hosts WHERE id = ?`, id,
	).Scan(&h.ID, &h.Name, &h.EndpointID, &h.SSHUser, &tagsJSON, &h.SSHPort, &h.Status, &h.Owner, &h.LastSeen)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(tagsJSON), &h.Tags)
	return &h, nil
}

func (s *Store) UpdateHost(ctx context.Context, id string, h NewHost, actor string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return fmt.Errorf("audit actor is required")
	}
	if h.SSHUser == "" {
		h.SSHUser = "root"
	}
	if h.SSHPort == 0 {
		h.SSHPort = 22
	}
	if !core.ValidHostName(h.Name) {
		return fmt.Errorf("%w: invalid host name", ErrValidation)
	}
	if !core.ValidSSHUser(h.SSHUser) {
		return fmt.Errorf("%w: invalid ssh user", ErrValidation)
	}
	tagsJSON, _ := json.Marshal(h.Tags)
	now := nowUnix()
	const changed = ` WHERE id=? AND (name IS NOT ? OR endpoint_id IS NOT ? OR ssh_user IS NOT ? OR tags IS NOT ? OR ssh_port IS NOT ? OR status IS NOT ? OR owner IS NOT ? OR last_seen IS NOT ?)`
	changedArgs := []any{id, h.Name, h.EndpointID, h.SSHUser, string(tagsJSON), h.SSHPort, h.Status, h.Owner, h.LastSeen}
	statement := rhiza.SQLStatement{SQL: `UPDATE hosts SET name=?, endpoint_id=?, ssh_user=?, tags=?, ssh_port=?, status=?, owner=?, last_seen=?, updated_at=?
		` + changed, Args: append([]any{h.Name, h.EndpointID, h.SSHUser, string(tagsJSON), h.SSHPort, h.Status, h.Owner, h.LastSeen, now}, changedArgs...)}
	_, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) SELECT ?, 'host.updated', 'host', ?, ?, ? FROM hosts` + changed, Args: append([]any{newID(), id, actor, now}, changedArgs...)},
		statement)
	return err
}

func (s *Store) DeleteHost(ctx context.Context, id, actor string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return fmt.Errorf("audit actor is required")
	}
	// Delete the complete binding atomically: devices, discovery, live
	// grants, and published snapshots die with the host, so no orphaned
	// device can authenticate and no serial stays ambiguous. History
	// (requests, audit) is kept. Reenrollment after delete gets a clean slate.
	_, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) SELECT ?, 'host.deleted', 'host', ?, ?, ? FROM hosts WHERE id=?`, Args: []any{newID(), id, actor, nowUnix(), id}},
		rhiza.SQLStatement{SQL: `DELETE FROM authorized_keys_snapshot_grants WHERE host_id = ?`, Args: []any{id}},
		rhiza.SQLStatement{SQL: `DELETE FROM authorized_keys_snapshots WHERE host_id = ?`, Args: []any{id}},
		rhiza.SQLStatement{SQL: `DELETE FROM access_grants WHERE host_id = ?`, Args: []any{id}},
		rhiza.SQLStatement{SQL: `DELETE FROM relay_access_grants WHERE host_id = ?`, Args: []any{id}},
		rhiza.SQLStatement{SQL: `DELETE FROM endpoint_discovery WHERE host_id = ?`, Args: []any{id}},
		rhiza.SQLStatement{SQL: `DELETE FROM devices WHERE host_id = ?`, Args: []any{id}},
		rhiza.SQLStatement{SQL: `DELETE FROM hosts WHERE id=?`, Args: []any{id}})
	return err
}

func (s *Store) CreatePolicy(ctx context.Context, p NewPolicy, actor string) (*core.Policy, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return nil, fmt.Errorf("audit actor is required")
	}
	if err := validatePolicy(p); err != nil {
		return nil, err
	}
	id := newID()
	now := nowUnix()
	sshUsersJSON, _ := json.Marshal(p.SSHUsers)
	statement := rhiza.SQLStatement{SQL: `INSERT INTO policies (id, name, principal, host_selector, ssh_users, expires_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, Args: []any{id, p.Name, p.Principal, p.HostSelector, string(sshUsersJSON), p.ExpiresAt, now, now}}
	_, err := s.db.ExecTransactionResult(ctx, statement,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) VALUES (?, 'policy.created', 'policy', ?, ?, ?)`, Args: []any{newID(), id, actor, now}})
	if err != nil {
		return nil, err
	}
	return &core.Policy{
		ID: id, Name: p.Name, Principal: p.Principal, HostSelector: p.HostSelector,
		SSHUsers: p.SSHUsers, ExpiresAt: p.ExpiresAt,
	}, nil
}

func (s *Store) ListPolicies(ctx context.Context) ([]core.Policy, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, principal, host_selector, ssh_users, expires_at FROM policies ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var policies []core.Policy
	for rows.Next() {
		var p core.Policy
		var sshUsersJSON string
		if err := rows.Scan(&p.ID, &p.Name, &p.Principal, &p.HostSelector, &sshUsersJSON, &p.ExpiresAt); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(sshUsersJSON), &p.SSHUsers)
		policies = append(policies, p)
	}
	return policies, rows.Err()
}

func (s *Store) UpdatePolicy(ctx context.Context, id string, p NewPolicy, actor string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return fmt.Errorf("audit actor is required")
	}
	if err := validatePolicy(p); err != nil {
		return err
	}
	sshUsersJSON, _ := json.Marshal(p.SSHUsers)
	now := nowUnix()
	const changed = ` WHERE id=? AND (name IS NOT ? OR principal IS NOT ? OR host_selector IS NOT ? OR ssh_users IS NOT ? OR expires_at IS NOT ?)`
	changedArgs := []any{id, p.Name, p.Principal, p.HostSelector, string(sshUsersJSON), p.ExpiresAt}
	statement := rhiza.SQLStatement{SQL: `UPDATE policies SET name=?, principal=?, host_selector=?, ssh_users=?, expires_at=?, updated_at=?
		` + changed, Args: append([]any{p.Name, p.Principal, p.HostSelector, string(sshUsersJSON), p.ExpiresAt, now}, changedArgs...)}
	_, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) SELECT ?, 'policy.updated', 'policy', ?, ?, ? FROM policies` + changed, Args: append([]any{newID(), id, actor, now}, changedArgs...)},
		statement)
	return err
}

func (s *Store) DeletePolicy(ctx context.Context, id, actor string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return fmt.Errorf("audit actor is required")
	}
	_, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) SELECT ?, 'policy.deleted', 'policy', ?, ?, ? FROM policies WHERE id=?`, Args: []any{newID(), id, actor, nowUnix(), id}},
		rhiza.SQLStatement{SQL: `DELETE FROM policies WHERE id=?`, Args: []any{id}})
	return err
}

func (s *Store) CreateSSHKey(ctx context.Context, userID, publicKey, fingerprint string) (*SshKey, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	id := newID()
	now := nowUnix()
	_, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `INSERT INTO ssh_keys (id, user_id, public_key, fingerprint, created_at) VALUES (?, ?, ?, ?, ?)`, Args: []any{id, userID, publicKey, fingerprint, now}},
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) VALUES (?, 'ssh_key.created', 'ssh_key', ?, ?, ?)`, Args: []any{newID(), id, userID, now}})
	if err != nil {
		return nil, err
	}
	return &SshKey{ID: id, UserID: userID, PublicKey: publicKey, Fingerprint: fingerprint, CreatedAt: now}, nil
}

func (s *Store) ListSSHKeys(ctx context.Context, userID string) ([]SshKey, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, public_key, fingerprint, created_at FROM ssh_keys WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []SshKey
	for rows.Next() {
		var k SshKey
		if err := rows.Scan(&k.ID, &k.UserID, &k.PublicKey, &k.Fingerprint, &k.CreatedAt); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// AuthorizedKeyEntry binds one installed public key to the latest expiry of
// the live grants covering it, so sshd can enforce the grant at the
// authentication boundary even when the agent is dead. Times are UTC;
// devices must run sshd with a UTC system clock.
type AuthorizedKeyEntry struct {
	Key       string
	ExpiresAt int64
}

// FormatAuthorizedKeys renders snapshot entries as sshd-enforced lines.
// One line per key, expiring with the longest covering grant (union
// semantics: the key stays valid while any grant is live). The trailing Z
// makes sshd read the deadline as UTC; without it sshd interprets the value
// in the device's local time zone, which would extend a UTC deadline by the
// device's offset. Requires OpenSSH 8.2 or newer (sshd_config(5):
// expiry-time accepts a YYYYMMDDHHMMSS[Z] timespec).
func FormatAuthorizedKeys(entries []AuthorizedKeyEntry) []string {
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, fmt.Sprintf("expiry-time=%q %s",
			time.Unix(e.ExpiresAt, 0).UTC().Format("20060102150405Z"), e.Key))
	}
	return lines
}

// MaxAuthorizedKeysBodyBytes bounds any published snapshot so the agent
// never receives more than it is willing to install. Oversized snapshots
// are refused instead of truncated: truncation would break the digest and
// wedge synchronization for the shared host/SSH account.
const MaxAuthorizedKeysBodyBytes = 1 << 20

func renderAuthorizedKeysBody(entries []AuthorizedKeyEntry) (string, error) {
	body := strings.Join(FormatAuthorizedKeys(entries), "\n")
	if body != "" {
		body += "\n"
	}
	if len(body) > MaxAuthorizedKeysBodyBytes {
		return "", fmt.Errorf("authorized_keys snapshot exceeds %d-byte budget", MaxAuthorizedKeysBodyBytes)
	}
	return body, nil
}

func (s *Store) AuthorizedKeysForHost(ctx context.Context, hostID, sshUser string) ([]AuthorizedKeyEntry, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	keys, _, err := s.authorizedKeysSnapshotForHost(ctx, hostID, sshUser)
	return keys, err
}

func (s *Store) AuthorizedKeysSnapshotForHost(ctx context.Context, hostID, sshUser string) ([]AuthorizedKeyEntry, []string, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, nil, ctx.Err()
	}
	defer unlock()
	return s.authorizedKeysSnapshotForHost(ctx, hostID, sshUser)
}

func (s *Store) authorizedKeysSnapshotForHost(ctx context.Context, hostID, sshUser string) ([]AuthorizedKeyEntry, []string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT k.public_key, MAX(g.expires_at)
		 FROM access_grants g
		 JOIN ssh_keys k ON k.user_id = g.user_id
		 JOIN hosts h ON h.id = g.host_id
		 JOIN devices d ON d.host_id = h.id
		 WHERE g.host_id = ? AND g.ssh_user = ? AND g.expires_at > ? AND h.status != 'revoked' AND d.state != 'revoked'
		 GROUP BY k.public_key
		 ORDER BY k.public_key`,
		hostID, sshUser, nowUnix(),
	)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var entries []AuthorizedKeyEntry
	var grants []string
	seenGrants := map[string]bool{}
	for rows.Next() {
		var entry AuthorizedKeyEntry
		if err := rows.Scan(&entry.Key, &entry.ExpiresAt); err != nil {
			return nil, nil, err
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	grantRows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT g.id
		 FROM access_grants g
		 JOIN hosts h ON h.id = g.host_id
		 JOIN devices d ON d.host_id = h.id
		 WHERE g.host_id = ? AND g.ssh_user = ? AND g.expires_at > ? AND h.status != 'revoked' AND d.state != 'revoked'
		 ORDER BY g.id`,
		hostID, sshUser, nowUnix(),
	)
	if err != nil {
		return nil, nil, err
	}
	defer grantRows.Close()
	for grantRows.Next() {
		var grant string
		if err := grantRows.Scan(&grant); err != nil {
			return nil, nil, err
		}
		if !seenGrants[grant] {
			seenGrants[grant] = true
			grants = append(grants, grant)
		}
	}
	return entries, grants, grantRows.Err()
}

// AuthorizedKeysGeneration stores one replicated snapshot containing the
// digest, monotonic generation, and exact grants represented by the body.
func (s *Store) AuthorizedKeysGeneration(ctx context.Context, hostID, sshUser, digest string, grants []string) (int64, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return 0, ctx.Err()
	}
	defer unlock()
	return s.publishAuthorizedKeysGeneration(ctx, hostID, sshUser, digest, grants)
}

// PublishAuthorizedKeysSnapshot captures the live key/grant set and
// publishes its generation in one critical section, so a concurrent
// grant change cannot slip between the read and the publication and bind
// a stale snapshot to a newer generation.
func (s *Store) PublishAuthorizedKeysSnapshot(ctx context.Context, hostID, sshUser string) (body, digest string, generation int64, err error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return "", "", 0, ctx.Err()
	}
	defer unlock()
	entries, grants, err := s.authorizedKeysSnapshotForHost(ctx, hostID, sshUser)
	if err != nil {
		return "", "", 0, err
	}
	body, err = renderAuthorizedKeysBody(entries)
	if err != nil {
		return "", "", 0, err
	}
	sum := sha256.Sum256([]byte(body))
	digest = hex.EncodeToString(sum[:])
	generation, err = s.publishAuthorizedKeysGeneration(ctx, hostID, sshUser, digest, grants)
	if err != nil {
		return "", "", 0, err
	}
	return body, digest, generation, nil
}

func (s *Store) publishAuthorizedKeysGeneration(ctx context.Context, hostID, sshUser, digest string, grants []string) (int64, error) {
	snapshotMarker := "snapshot:" + hashSecret(strings.Join(grants, "\n"))
	statements := []rhiza.SQLStatement{{SQL: `INSERT INTO authorized_keys_snapshots (host_id, ssh_user, generation, digest)
		 VALUES (?, ?, 1, ?)
		 ON CONFLICT(host_id, ssh_user) DO UPDATE SET
		 generation = CASE WHEN digest <> excluded.digest OR NOT EXISTS (
			 SELECT 1 FROM authorized_keys_snapshot_grants
			 WHERE host_id = ? AND ssh_user = ? AND grant_id = ?
		 ) THEN generation + 1 ELSE generation END,
		 digest = excluded.digest`, Args: []any{hostID, sshUser, digest, hostID, sshUser, snapshotMarker}}, {
		SQL: `DELETE FROM authorized_keys_snapshot_grants WHERE host_id = ? AND ssh_user = ?`, Args: []any{hostID, sshUser},
	}, {
		SQL: `INSERT INTO authorized_keys_snapshot_grants (host_id, ssh_user, grant_id) VALUES (?, ?, ?)`, Args: []any{hostID, sshUser, snapshotMarker},
	}}
	for _, grant := range grants {
		statements = append(statements, rhiza.SQLStatement{
			SQL:  `INSERT INTO authorized_keys_snapshot_grants (host_id, ssh_user, grant_id) VALUES (?, ?, ?)`,
			Args: []any{hostID, sshUser, grant},
		})
	}
	_, err := s.db.ExecTransactionResult(ctx, statements...)
	if err != nil {
		return 0, err
	}
	var generation int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT generation FROM authorized_keys_snapshots WHERE host_id = ? AND ssh_user = ? AND digest = ?`,
		hostID, sshUser, digest,
	).Scan(&generation); err != nil {
		return 0, err
	}
	return generation, nil
}

func (s *Store) AcknowledgeAuthorizedKeys(ctx context.Context, hostID, sshUser string, generation int64, digest string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	if generation < 1 || len(digest) != 64 {
		return fmt.Errorf("invalid authorized_keys acknowledgement")
	}
	response, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `UPDATE authorized_keys_snapshots SET digest = digest
			WHERE host_id = ? AND ssh_user = ? AND generation = ? AND digest = ?
			AND EXISTS (
				SELECT 1 FROM authorized_keys_snapshot_grants
				WHERE host_id = ? AND ssh_user = ? AND grant_id LIKE 'snapshot:%'
			)`, Args: []any{hostID, sshUser, generation, digest, hostID, sshUser}},
		rhiza.SQLStatement{SQL: `UPDATE access_grants SET key_installed = 1
			WHERE id IN (
				SELECT grant_id FROM authorized_keys_snapshot_grants
				WHERE host_id = ? AND ssh_user = ?
			)
			AND host_id = ? AND ssh_user = ? AND expires_at > ?
			AND EXISTS (SELECT 1 FROM ssh_keys WHERE ssh_keys.user_id = access_grants.user_id)
			AND EXISTS (
				SELECT 1 FROM authorized_keys_snapshots
				WHERE host_id = ? AND ssh_user = ? AND generation = ? AND digest = ?
			)`, Args: []any{hostID, sshUser, hostID, sshUser, nowUnix(), hostID, sshUser, generation, digest}},
	)
	if err != nil {
		return err
	}
	if response.RowsAffected < 1 {
		return fmt.Errorf("authorized_keys acknowledgement does not match current snapshot")
	}
	return nil
}

func (s *Store) DeleteSSHKey(ctx context.Context, id string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	_, err := s.db.ExecContext(ctx, `DELETE FROM ssh_keys WHERE id=?`, id)
	return err
}

func (s *Store) DeleteSSHKeyForUser(ctx context.Context, id, userID string, admin bool) (bool, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return false, ctx.Err()
	}
	defer unlock()
	if admin {
		response, err := s.db.ExecTransactionResult(ctx,
			rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) SELECT ?, 'ssh_key.deleted', 'ssh_key', ?, ?, ? FROM ssh_keys WHERE id=?`, Args: []any{newID(), id, userID, nowUnix(), id}},
			rhiza.SQLStatement{SQL: `DELETE FROM ssh_keys WHERE id = ?`, Args: []any{id}})
		return response.RowsAffected >= 1, err
	}
	response, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) SELECT ?, 'ssh_key.deleted', 'ssh_key', ?, ?, ? FROM ssh_keys WHERE id = ? AND user_id = ?`, Args: []any{newID(), id, userID, nowUnix(), id, userID}},
		rhiza.SQLStatement{SQL: `DELETE FROM ssh_keys WHERE id = ? AND user_id = ?`, Args: []any{id, userID}})
	return response.RowsAffected >= 1, err
}

// RecordPolicyDenied records a decision made for an authenticated caller. It is
// intentionally not used for malformed or unauthenticated requests.
func (s *Store) RecordPolicyDenied(ctx context.Context, action, resourceID, userID string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	if userID == "" {
		return fmt.Errorf("audit actor is required")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO audit_events (id, action, resource, resource_id, user_id, after_json, created_at) VALUES (?, ?, 'host', ?, ?, '{"reason":"policy_denied"}', ?)`,
		newID(), action, resourceID, userID, nowUnix())
	return err
}

func (s *Store) CreateAccessRequest(ctx context.Context, userID, hostID, sshUser string) (*AccessRequest, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	id := newID()
	now := nowUnix()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO access_requests (id, user_id, host_id, ssh_user, status, created_at) VALUES (?, ?, ?, ?, 'pending', ?)`,
		id, userID, hostID, sshUser, now,
	)
	if err != nil {
		return nil, err
	}
	return &AccessRequest{ID: id, UserID: userID, HostID: hostID, SSHUser: sshUser, Status: "pending", CreatedAt: now}, nil
}

func (s *Store) ApproveAccessRequest(ctx context.Context, id string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	response, err := s.db.ExecContext(ctx, `UPDATE access_requests SET status = 'approved' WHERE id = ? AND status = 'pending'`, id)
	if err != nil {
		return err
	}
	if response.RowsAffected != 1 {
		return fmt.Errorf("access request was not pending")
	}
	return nil
}

func (s *Store) CreateAccessGrant(ctx context.Context, requestID, userID, hostID, sshUser string, expiresAt int64, ephemeralKey string) (*AccessGrant, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	id := newID()
	now := nowUnix()
	response, err := s.db.ExecContext(ctx,
		`INSERT INTO access_grants (id, request_id, user_id, host_id, ssh_user, expires_at, ephemeral_key, key_installed, created_at)
		 SELECT ?, ?, ?, ?, ?, ?, ?, 0, ?
		 WHERE EXISTS (SELECT 1 FROM hosts h JOIN devices d ON d.host_id = h.id WHERE h.id = ? AND h.status != 'revoked' AND d.state != 'revoked')`,
		id, requestID, userID, hostID, sshUser, expiresAt, ephemeralKey, now, hostID,
	)
	if err != nil {
		return nil, err
	}
	if response.RowsAffected != 1 {
		return nil, fmt.Errorf("host unavailable")
	}
	return &AccessGrant{
		ID: id, RequestID: requestID, UserID: userID, HostID: hostID,
		SSHUser: sshUser, ExpiresAt: expiresAt, EphemeralKey: ephemeralKey, CreatedAt: now,
	}, nil
}

// IssueSSHAccess records the approved request, short-lived key grant, and audit
// event in one replicated data transaction. An access grant is never visible
// without its corresponding decision record.
func (s *Store) IssueSSHAccess(ctx context.Context, userID, hostID, sshUser string, expiresAt int64) (string, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return "", ctx.Err()
	}
	defer unlock()
	requestID := newID()
	grantID := newID()
	auditID := newID()
	now := nowUnix()
	after, _ := json.Marshal(map[string]any{"request_id": requestID, "grant_id": grantID, "expires_at": expiresAt})
	response, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `INSERT INTO access_requests (id, user_id, host_id, ssh_user, status, created_at) SELECT ?, ?, ?, ?, 'approved', ? WHERE EXISTS (SELECT 1 FROM hosts h JOIN devices d ON d.host_id = h.id WHERE h.id = ? AND h.status != 'revoked' AND d.state != 'revoked')`, Args: []any{requestID, userID, hostID, sshUser, now, hostID}},
		rhiza.SQLStatement{SQL: `INSERT INTO access_grants (id, request_id, user_id, host_id, ssh_user, expires_at, ephemeral_key, key_installed, created_at) SELECT ?, ?, ?, ?, ?, ?, '', 0, ? WHERE EXISTS (SELECT 1 FROM access_requests WHERE id = ?)`, Args: []any{grantID, requestID, userID, hostID, sshUser, expiresAt, now, requestID}},
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, before_json, after_json, created_at) SELECT ?, 'access.approved', 'host', ?, ?, NULL, ?, ? WHERE EXISTS (SELECT 1 FROM access_grants WHERE id = ?)`, Args: []any{auditID, hostID, userID, string(after), now, grantID}},
	)
	if err != nil {
		return "", err
	}
	if response.RowsAffected != 3 {
		return "", fmt.Errorf("host unavailable")
	}
	return grantID, nil
}

func (s *Store) GetAccessGrant(ctx context.Context, id string) (*AccessGrant, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	var g AccessGrant
	err := s.db.QueryRowContext(ctx,
		`SELECT id, request_id, user_id, host_id, ssh_user, expires_at, ephemeral_key, key_installed, created_at FROM access_grants WHERE id = ?`, id,
	).Scan(&g.ID, &g.RequestID, &g.UserID, &g.HostID, &g.SSHUser, &g.ExpiresAt, &g.EphemeralKey, &g.KeyInstalled, &g.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// userHistoryLimit caps principal-scoped history reads; no UI paginates
// beyond recent activity, and unbounded scans wedge shared hosts.
const userHistoryLimit = 1000

func (s *Store) ListAccessGrants(ctx context.Context) ([]AccessGrant, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, request_id, user_id, host_id, ssh_user, expires_at, ephemeral_key, key_installed, created_at FROM access_grants ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []AccessGrant
	for rows.Next() {
		var g AccessGrant
		if err := rows.Scan(&g.ID, &g.RequestID, &g.UserID, &g.HostID, &g.SSHUser, &g.ExpiresAt, &g.EphemeralKey, &g.KeyInstalled, &g.CreatedAt); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

func (s *Store) ListAccessRequests(ctx context.Context) ([]AccessRequest, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, host_id, ssh_user, status, created_at FROM access_requests ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var requests []AccessRequest
	for rows.Next() {
		var r AccessRequest
		if err := rows.Scan(&r.ID, &r.UserID, &r.HostID, &r.SSHUser, &r.Status, &r.CreatedAt); err != nil {
			return nil, err
		}
		requests = append(requests, r)
	}
	return requests, rows.Err()
}

// ListUserAccessGrants returns the newest grants for one principal without
// scanning other users' history.
func (s *Store) ListUserAccessGrants(ctx context.Context, userID string) ([]AccessGrant, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, request_id, user_id, host_id, ssh_user, expires_at, ephemeral_key, key_installed, created_at FROM access_grants WHERE user_id = ? ORDER BY created_at DESC LIMIT ?`, userID, userHistoryLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []AccessGrant
	for rows.Next() {
		var g AccessGrant
		if err := rows.Scan(&g.ID, &g.RequestID, &g.UserID, &g.HostID, &g.SSHUser, &g.ExpiresAt, &g.EphemeralKey, &g.KeyInstalled, &g.CreatedAt); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

// ListUserAccessRequests returns the newest requests for one principal
// without scanning other users' history.
func (s *Store) ListUserAccessRequests(ctx context.Context, userID string) ([]AccessRequest, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, host_id, ssh_user, status, created_at FROM access_requests WHERE user_id = ? ORDER BY created_at DESC LIMIT ?`, userID, userHistoryLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var requests []AccessRequest
	for rows.Next() {
		var r AccessRequest
		if err := rows.Scan(&r.ID, &r.UserID, &r.HostID, &r.SSHUser, &r.Status, &r.CreatedAt); err != nil {
			return nil, err
		}
		requests = append(requests, r)
	}
	return requests, rows.Err()
}

func (s *Store) CreateAuditEvent(ctx context.Context, action, resource, resourceID, userID string, before, after interface{}) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	var beforeJSON, afterJSON []byte
	if before != nil {
		beforeJSON, _ = json.Marshal(before)
	}
	if after != nil {
		afterJSON, _ = json.Marshal(after)
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO audit_events (id, action, resource, resource_id, user_id, before_json, after_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		newID(), action, resource, resourceID, userID, string(beforeJSON), string(afterJSON), nowUnix(),
	)
	return err
}

func (s *Store) ListAuditEvents(ctx context.Context, limit int) ([]AuditEvent, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, action, resource, resource_id, user_id, before_json, after_json, created_at FROM audit_events ORDER BY created_at DESC LIMIT ?`, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []AuditEvent
	for rows.Next() {
		var e AuditEvent
		var beforeStr, afterStr sql.NullString
		if err := rows.Scan(&e.ID, &e.Action, &e.Resource, &e.ResourceID, &e.UserID, &beforeStr, &afterStr, &e.CreatedAt); err != nil {
			return nil, err
		}
		if beforeStr.Valid {
			e.Before = json.RawMessage(beforeStr.String)
		}
		if afterStr.Valid {
			e.After = json.RawMessage(afterStr.String)
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

func (s *Store) UpdateEndpointDiscovery(ctx context.Context, hostID string, directAddresses, relayURLs []string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	addrsJSON, _ := json.Marshal(directAddresses)
	relaysJSON, _ := json.Marshal(relayURLs)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO endpoint_discovery (host_id, direct_addresses, relay_urls, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(host_id) DO UPDATE SET direct_addresses=excluded.direct_addresses, relay_urls=excluded.relay_urls, updated_at=excluded.updated_at`,
		hostID, string(addrsJSON), string(relaysJSON), nowUnix(),
	)
	return err
}

func (s *Store) GetEndpointDiscovery(ctx context.Context, hostID string) (*EndpointDiscovery, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	var d EndpointDiscovery
	var addrsJSON, relaysJSON string
	err := s.db.QueryRowContext(ctx,
		`SELECT d.host_id, d.direct_addresses, d.relay_urls, d.updated_at
		 FROM endpoint_discovery d
		 JOIN hosts h ON h.id = d.host_id
		 JOIN devices device ON device.host_id = h.id
		 WHERE d.host_id = ? AND h.status != 'revoked' AND device.state != 'revoked'`, hostID,
	).Scan(&d.HostID, &addrsJSON, &relaysJSON, &d.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(addrsJSON), &d.DirectAddresses)
	json.Unmarshal([]byte(relaysJSON), &d.RelayURLs)
	return &d, nil
}

func (s *Store) CreateRelayAccessGrant(ctx context.Context, hostID, clientEndpointID, userID string, ttlSeconds int64) (*RelayAccessGrant, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	id := newID()
	auditID := newID()
	now := nowUnix()
	after, _ := json.Marshal(map[string]any{"grant_id": id, "endpoint_id": clientEndpointID, "expires_at": now + ttlSeconds})
	response, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `INSERT INTO relay_access_grants (id, host_id, client_endpoint_id, expires_at, created_at) SELECT ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM hosts h JOIN devices d ON d.host_id = h.id WHERE h.id = ? AND h.status != 'revoked' AND d.state != 'revoked')`, Args: []any{id, hostID, clientEndpointID, now + ttlSeconds, now, hostID}},
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, before_json, after_json, created_at) SELECT ?, 'relay.grant.created', 'host', ?, ?, NULL, ?, ? WHERE EXISTS (SELECT 1 FROM relay_access_grants WHERE id = ?)`, Args: []any{auditID, hostID, userID, string(after), now, id}},
	)
	if err != nil {
		return nil, err
	}
	if response.RowsAffected != 2 {
		return nil, fmt.Errorf("host unavailable")
	}
	return &RelayAccessGrant{ID: id, HostID: hostID, ClientEndpointID: clientEndpointID, ExpiresAt: now + ttlSeconds, CreatedAt: now}, nil
}

func (s *Store) RenewRelayAccessGrant(ctx context.Context, hostID, endpointID, actorID string, ttlSeconds int64) (*RelayAccessGrant, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	id := newID()
	auditID := newID()
	now := nowUnix()
	after, _ := json.Marshal(map[string]any{"grant_id": id, "endpoint_id": endpointID, "expires_at": now + ttlSeconds})
	response, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `DELETE FROM relay_access_grants WHERE host_id = ? AND client_endpoint_id = ? AND EXISTS (SELECT 1 FROM hosts h JOIN devices d ON d.host_id = h.id WHERE h.id = ? AND h.status != 'revoked' AND d.state != 'revoked')`, Args: []any{hostID, endpointID, hostID}},
		rhiza.SQLStatement{SQL: `INSERT INTO relay_access_grants (id, host_id, client_endpoint_id, expires_at, created_at) SELECT ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM hosts h JOIN devices d ON d.host_id = h.id WHERE h.id = ? AND h.status != 'revoked' AND d.state != 'revoked')`, Args: []any{id, hostID, endpointID, now + ttlSeconds, now, hostID}},
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, before_json, after_json, created_at) SELECT ?, 'relay.grant.renewed', 'host', ?, ?, NULL, ?, ? WHERE EXISTS (SELECT 1 FROM relay_access_grants WHERE id = ?)`, Args: []any{auditID, hostID, actorID, string(after), now, id}},
	)
	if err != nil {
		return nil, err
	}
	if response.RowsAffected < 2 {
		return nil, fmt.Errorf("host unavailable")
	}
	return &RelayAccessGrant{ID: id, HostID: hostID, ClientEndpointID: endpointID, ExpiresAt: now + ttlSeconds, CreatedAt: now}, nil
}

func (s *Store) RelayEndpointAllowed(ctx context.Context, endpointID string) (bool, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return false, ctx.Err()
	}
	defer unlock()
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*)
		 FROM relay_access_grants g
		 JOIN hosts h ON h.id = g.host_id
		 JOIN devices d ON d.host_id = h.id
		 WHERE g.client_endpoint_id = ? AND g.expires_at > ? AND h.status != 'revoked' AND d.state != 'revoked'`,
		endpointID, nowUnix(),
	).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *Store) CreateManufacturingToken(ctx context.Context, batchID string, expiresAt *int64, actor string) (*ManufacturingToken, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return nil, fmt.Errorf("audit actor is required")
	}
	now := nowUnix()
	if expiresAt != nil && *expiresAt <= now {
		return nil, fmt.Errorf("manufacturing token expired")
	}
	id := newID()
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return nil, err
	}
	token := base64.RawURLEncoding.EncodeToString(random)
	tokenHash := hashSecret(token)
	statement := rhiza.SQLStatement{SQL: `INSERT INTO manufacturing_tokens (id, token_hash, batch_id, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`, Args: []any{id, tokenHash, batchID, expiresAt, now}}
	expectedOne := int64(1)
	if batchID != "" {
		statement = rhiza.SQLStatement{SQL: `INSERT INTO manufacturing_tokens (id, token_hash, batch_id, expires_at, created_at)
			SELECT ?, ?, ?, ?, ? WHERE EXISTS (
				SELECT 1 FROM manufacturing_batches WHERE id = ? AND status = 'open' AND expires_at > ? AND used_count < max_devices
			)`, Args: []any{id, tokenHash, batchID, expiresAt, now, batchID, now}, ExpectedRowsAffected: &expectedOne}
	}
	_, err := s.db.ExecTransactionResult(ctx, statement,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) VALUES (?, 'manufacturing.token.created', 'manufacturing_token', ?, ?, ?)`, Args: []any{newID(), id, actor, now}})
	if err != nil {
		return nil, err
	}
	return &ManufacturingToken{ID: id, Token: token, BatchID: batchID, ExpiresAt: expiresAt, CreatedAt: now}, nil
}

func (s *Store) ListManufacturingTokens(ctx context.Context) ([]ManufacturingToken, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, batch_id, expires_at, created_at FROM manufacturing_tokens ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []ManufacturingToken
	for rows.Next() {
		var t ManufacturingToken
		if err := rows.Scan(&t.ID, &t.BatchID, &t.ExpiresAt, &t.CreatedAt); err != nil {
			return nil, err
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

func (s *Store) GetManufacturingToken(ctx context.Context, token string) (*ManufacturingToken, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	var t ManufacturingToken
	err := s.db.QueryRowContext(ctx,
		`SELECT id, batch_id, expires_at, created_at FROM manufacturing_tokens WHERE token_hash = ?`, hashSecret(token),
	).Scan(&t.ID, &t.BatchID, &t.ExpiresAt, &t.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Store) CreateManufacturingBatch(ctx context.Context, name, serialPrefix string, expiresAt, maxDevices int64, actor string) (*ManufacturingBatch, string, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, "", ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return nil, "", fmt.Errorf("audit actor is required")
	}
	if name == "" || serialPrefix == "" || expiresAt <= nowUnix() || maxDevices < 1 || maxDevices > 10000 {
		return nil, "", fmt.Errorf("invalid manufacturing batch")
	}
	if !core.ValidHostName(serialPrefix + "-000001") {
		return nil, "", fmt.Errorf("invalid serial prefix")
	}
	id := newID()
	now := nowUnix()
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return nil, "", err
	}
	token := base64.RawURLEncoding.EncodeToString(random)
	statement := rhiza.SQLStatement{SQL: `INSERT INTO manufacturing_batches (id, name, serial_prefix, token_hash, status, expires_at, max_devices, used_count, created_at) VALUES (?, ?, ?, ?, 'open', ?, ?, 0, ?)`, Args: []any{id, name, serialPrefix, hashSecret(token), expiresAt, maxDevices, now}}
	_, err := s.db.ExecTransactionResult(ctx, statement,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) VALUES (?, 'manufacturing.batch.created', 'manufacturing_batch', ?, ?, ?)`, Args: []any{newID(), id, actor, now}})
	if err != nil {
		return nil, "", err
	}
	return &ManufacturingBatch{ID: id, Name: name, SerialPrefix: serialPrefix, Status: "open", ExpiresAt: expiresAt, MaxDevices: maxDevices, CreatedAt: now}, token, nil
}

func (s *Store) ListManufacturingBatches(ctx context.Context) ([]ManufacturingBatch, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, serial_prefix, status, expires_at, max_devices, used_count, closed_at, created_at FROM manufacturing_batches ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batches []ManufacturingBatch
	for rows.Next() {
		var b ManufacturingBatch
		if err := rows.Scan(&b.ID, &b.Name, &b.SerialPrefix, &b.Status, &b.ExpiresAt, &b.MaxDevices, &b.UsedCount, &b.ClosedAt, &b.CreatedAt); err != nil {
			return nil, err
		}
		batches = append(batches, b)
	}
	return batches, rows.Err()
}

func (s *Store) CloseManufacturingBatch(ctx context.Context, id, actor string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return fmt.Errorf("audit actor is required")
	}
	now := nowUnix()
	statement := rhiza.SQLStatement{SQL: `UPDATE manufacturing_batches SET status='closed', closed_at=? WHERE id=? AND status='open'`, Args: []any{now, id}}
	_, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) SELECT ?, 'manufacturing.batch.closed', 'manufacturing_batch', ?, ?, ? FROM manufacturing_batches WHERE id=? AND status='open'`, Args: []any{newID(), id, actor, now, id}},
		statement)
	return err
}

func (s *Store) EnrollDevice(ctx context.Context, token, endpointID, serialNumber, model, fingerprint, devicePublicKey, sshUser string, sshPort uint16, tags map[string]string) (*Device, error) {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	if devicePublicKey == "" {
		return nil, fmt.Errorf("device public key is required")
	}
	// Idempotent replay: the device public key is the durable idempotency
	// identity. A retry after response loss presents the same key and must
	// recover the committed enrollment without consuming another token.
	// The same key with a different fingerprint or serial is a different
	// device and is rejected; a different key stays on the token-checked
	// path below.
	var replay Device
	replayErr := s.db.QueryRowContext(ctx,
		`SELECT id, host_id, endpoint_id, ssh_host_key_fingerprint, device_public_key, state, serial_number, model, enrolled_at, last_seen_at FROM devices WHERE device_public_key = ?`, devicePublicKey,
	).Scan(&replay.ID, &replay.HostID, &replay.EndpointID, &replay.SSHHostKeyFingerprint, &replay.DevicePublicKey, &replay.State, &replay.SerialNumber, &replay.Model, &replay.EnrolledAt, &replay.LastSeenAt)
	if replayErr != nil && replayErr != sql.ErrNoRows {
		return nil, replayErr
	}
	if replayErr == nil {
		if fingerprint != replay.SSHHostKeyFingerprint || (serialNumber != "" && serialNumber != replay.SerialNumber) {
			return nil, fmt.Errorf("device key already enrolled with a different identity")
		}
		return &replay, nil
	}
	mt, err := s.getManufacturingTokenByToken(ctx, token)
	if err != nil {
		return nil, err
	}
	var batch *ManufacturingBatch
	if mt != nil {
		if mt.BatchID != "" {
			batch, err = s.getManufacturingBatchByID(ctx, mt.BatchID)
			if err != nil {
				return nil, err
			}
			if batch == nil {
				return nil, fmt.Errorf("manufacturing token batch is unavailable")
			}
		}
	} else {
		batch, err = s.getManufacturingBatchByToken(ctx, token)
		if err != nil {
			return nil, err
		}
	}
	if mt == nil && batch == nil {
		return nil, fmt.Errorf("invalid manufacturing token")
	}
	if mt != nil && mt.ExpiresAt != nil && *mt.ExpiresAt <= nowUnix() {
		return nil, fmt.Errorf("manufacturing token expired")
	}
	expectedOne := int64(1)
	now := nowUnix()
	var consume []rhiza.SQLStatement
	if batch != nil {
		if batch.Status != "open" || batch.ExpiresAt <= now || batch.UsedCount >= batch.MaxDevices {
			return nil, fmt.Errorf("manufacturing batch is closed")
		}
		expectedSerial := fmt.Sprintf("%s-%06d", batch.SerialPrefix, batch.UsedCount+1)
		if serialNumber != "" && serialNumber != expectedSerial {
			return nil, fmt.Errorf("serial does not match manufacturing batch")
		}
		serialNumber = expectedSerial
		consume = append(consume, rhiza.SQLStatement{
			SQL:                  `UPDATE manufacturing_batches SET used_count = used_count + 1, status = CASE WHEN used_count + 1 >= max_devices THEN 'closed' ELSE status END, closed_at = CASE WHEN used_count + 1 >= max_devices THEN ? ELSE closed_at END WHERE id = ? AND status = 'open' AND expires_at > ? AND used_count = ? AND used_count < max_devices`,
			Args:                 []any{now, batch.ID, now, batch.UsedCount},
			ExpectedRowsAffected: &expectedOne,
		})
		if mt != nil {
			consume = append(consume, rhiza.SQLStatement{SQL: `DELETE FROM manufacturing_tokens WHERE id = ? AND token_hash = ? AND (expires_at IS NULL OR expires_at > ?)`, Args: []any{mt.ID, hashSecret(token), now}, ExpectedRowsAffected: &expectedOne})
		}
	} else {
		if serialNumber == "" {
			return nil, fmt.Errorf("serial number is required")
		}
		consume = append(consume, rhiza.SQLStatement{
			SQL:                  `DELETE FROM manufacturing_tokens WHERE id = ? AND token_hash = ? AND (expires_at IS NULL OR expires_at > ?)`,
			Args:                 []any{mt.ID, hashSecret(token), now},
			ExpectedRowsAffected: &expectedOne,
		})
	}
	if !core.ValidHostName(serialNumber) {
		return nil, fmt.Errorf("invalid serial number")
	}
	id := newID()
	hostID := newID()
	// Serials must stay unambiguous for device authentication: at most one
	// live device per serial (same-key retries already returned above).
	if serialNumber != "" {
		var clash string
		clashErr := s.db.QueryRowContext(ctx, `SELECT device_public_key FROM devices WHERE serial_number = ?`, serialNumber).Scan(&clash)
		if clashErr != nil && clashErr != sql.ErrNoRows {
			return nil, clashErr
		}
		if clashErr == nil {
			return nil, fmt.Errorf("serial number already enrolled")
		}
	}
	if sshUser == "" {
		sshUser = "root"
	}
	if !core.ValidSSHUser(sshUser) {
		return nil, fmt.Errorf("invalid ssh user")
	}
	if sshPort == 0 {
		sshPort = 22
	}
	tagsJSON, _ := json.Marshal(tags)
	statements := append(consume,
		rhiza.SQLStatement{
			SQL:                  `INSERT INTO hosts (id, name, endpoint_id, ssh_user, tags, ssh_port, status, owner, last_seen, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, 'manufactured', 'manufacturing', NULL, ?, ?)`,
			Args:                 []any{hostID, serialNumber, endpointID, sshUser, string(tagsJSON), sshPort, now, now},
			ExpectedRowsAffected: &expectedOne,
		},
		rhiza.SQLStatement{
			SQL:                  `INSERT INTO devices (id, host_id, endpoint_id, ssh_host_key_fingerprint, device_public_key, state, serial_number, model, enrolled_at, last_seen_at) VALUES (?, ?, ?, ?, ?, 'manufactured', ?, ?, ?, NULL)`,
			Args:                 []any{id, hostID, endpointID, fingerprint, devicePublicKey, serialNumber, model, now},
			ExpectedRowsAffected: &expectedOne,
		},
	)
	_, err = s.db.ExecTransactionResult(ctx, statements...)
	if err != nil {
		return nil, fmt.Errorf("enroll device atomically: %w", err)
	}
	return &Device{ID: id, HostID: hostID, EndpointID: endpointID, SSHHostKeyFingerprint: fingerprint, DevicePublicKey: devicePublicKey, State: "manufactured", SerialNumber: serialNumber, Model: model, EnrolledAt: now}, nil
}

func (s *Store) getManufacturingBatchByToken(ctx context.Context, token string) (*ManufacturingBatch, error) {
	var b ManufacturingBatch
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, serial_prefix, status, expires_at, max_devices, used_count, closed_at, created_at FROM manufacturing_batches WHERE token_hash = ?`,
		hashSecret(token),
	).Scan(&b.ID, &b.Name, &b.SerialPrefix, &b.Status, &b.ExpiresAt, &b.MaxDevices, &b.UsedCount, &b.ClosedAt, &b.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) getManufacturingBatchByID(ctx context.Context, id string) (*ManufacturingBatch, error) {
	var b ManufacturingBatch
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, serial_prefix, status, expires_at, max_devices, used_count, closed_at, created_at FROM manufacturing_batches WHERE id = ?`, id,
	).Scan(&b.ID, &b.Name, &b.SerialPrefix, &b.Status, &b.ExpiresAt, &b.MaxDevices, &b.UsedCount, &b.ClosedAt, &b.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (s *Store) getManufacturingTokenByToken(ctx context.Context, token string) (*ManufacturingToken, error) {
	var t ManufacturingToken
	err := s.db.QueryRowContext(ctx,
		`SELECT id, batch_id, expires_at, created_at FROM manufacturing_tokens WHERE token_hash = ?`, hashSecret(token),
	).Scan(&t.ID, &t.BatchID, &t.ExpiresAt, &t.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func hashSecret(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (s *Store) ListDevices(ctx context.Context) ([]Device, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	rows, err := s.db.QueryContext(ctx, `SELECT id, host_id, endpoint_id, ssh_host_key_fingerprint, device_public_key, state, serial_number, model, enrolled_at, last_seen_at FROM devices ORDER BY enrolled_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var devices []Device
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.HostID, &d.EndpointID, &d.SSHHostKeyFingerprint, &d.DevicePublicKey, &d.State, &d.SerialNumber, &d.Model, &d.EnrolledAt, &d.LastSeenAt); err != nil {
			return nil, err
		}
		devices = append(devices, d)
	}
	return devices, rows.Err()
}

func (s *Store) GetDeviceByHostID(ctx context.Context, hostID string) (*Device, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	var d Device
	err := s.db.QueryRowContext(ctx,
		`SELECT id, host_id, endpoint_id, ssh_host_key_fingerprint, device_public_key, state, serial_number, model, enrolled_at, last_seen_at FROM devices WHERE host_id = ? ORDER BY enrolled_at DESC LIMIT 1`,
		hostID,
	).Scan(&d.ID, &d.HostID, &d.EndpointID, &d.SSHHostKeyFingerprint, &d.DevicePublicKey, &d.State, &d.SerialNumber, &d.Model, &d.EnrolledAt, &d.LastSeenAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) GetDeviceBySerial(ctx context.Context, serial string) (*Device, error) {
	unlock, ok := s.acquireRead(ctx)
	if !ok {
		return nil, ctx.Err()
	}
	defer unlock()
	var d Device
	err := s.db.QueryRowContext(ctx,
		`SELECT id, host_id, endpoint_id, ssh_host_key_fingerprint, device_public_key, state, serial_number, model, enrolled_at, last_seen_at FROM devices WHERE serial_number = ?`, serial,
	).Scan(&d.ID, &d.HostID, &d.EndpointID, &d.SSHHostKeyFingerprint, &d.DevicePublicKey, &d.State, &d.SerialNumber, &d.Model, &d.EnrolledAt, &d.LastSeenAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) TouchDevice(ctx context.Context, id, hostID, endpointID, fingerprint, status string, directAddresses, relayURLs []string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	now := nowUnix()
	addrsJSON, _ := json.Marshal(directAddresses)
	relaysJSON, _ := json.Marshal(relayURLs)
	response, err := s.db.ExecTransactionResult(ctx,
		rhiza.SQLStatement{SQL: `UPDATE devices SET last_seen_at = ? WHERE id = ? AND host_id = ? AND endpoint_id = ? AND ssh_host_key_fingerprint = ? AND state != 'revoked'`, Args: []any{now, id, hostID, endpointID, fingerprint}},
		rhiza.SQLStatement{SQL: `UPDATE hosts SET status = ?, last_seen = ?, updated_at = ? WHERE id = ? AND EXISTS (SELECT 1 FROM devices WHERE id = ? AND host_id = ? AND state != 'revoked')`, Args: []any{status, now, now, hostID, id, hostID}},
		rhiza.SQLStatement{SQL: `INSERT INTO endpoint_discovery (host_id, direct_addresses, relay_urls, updated_at) SELECT ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM devices WHERE id = ? AND host_id = ? AND state != 'revoked') ON CONFLICT(host_id) DO UPDATE SET direct_addresses=excluded.direct_addresses, relay_urls=excluded.relay_urls, updated_at=excluded.updated_at`, Args: []any{hostID, string(addrsJSON), string(relaysJSON), now, id, hostID}},
	)
	if err != nil {
		return err
	}
	if response.RowsAffected != 3 {
		return fmt.Errorf("device identity mismatch or device revoked")
	}
	return nil
}

func (s *Store) DeleteDevice(ctx context.Context, id, actor string) error {
	unlock, ok := s.acquireWrite(ctx)
	if !ok {
		return ctx.Err()
	}
	defer unlock()
	if actor == "" {
		return fmt.Errorf("audit actor is required")
	}
	var hostID, state string
	if err := s.db.QueryRowContext(ctx, `SELECT host_id, state FROM devices WHERE id = ?`, id).Scan(&hostID, &state); err != nil {
		return err
	}
	if state == "revoked" {
		return nil
	}
	now := nowUnix()
	statements := []rhiza.SQLStatement{
		{SQL: `INSERT INTO audit_events (id, action, resource, resource_id, user_id, created_at) SELECT ?, 'device.revoked', 'device', ?, ?, ? FROM devices WHERE id=? AND state != 'revoked'`, Args: []any{newID(), id, actor, now, id}},
		{SQL: `UPDATE devices SET state = 'revoked', last_seen_at = ? WHERE id = ? AND state != 'revoked'`, Args: []any{now, id}},
	}
	statements = append(statements,
		rhiza.SQLStatement{SQL: `UPDATE hosts SET status = 'revoked', last_seen = ?, updated_at = ? WHERE id = ?`, Args: []any{now, now, hostID}},
		rhiza.SQLStatement{SQL: `UPDATE access_grants SET expires_at = ? WHERE host_id = ? AND expires_at > ?`, Args: []any{now, hostID, now}},
		rhiza.SQLStatement{SQL: `DELETE FROM relay_access_grants WHERE host_id = ?`, Args: []any{hostID}})
	return s.db.ExecTransaction(ctx, statements...)
}

type rhizaEventEngine interface {
	WatchTables(tables ...string) (<-chan uint64, func(), error)
	EphemeralPublish(ctx context.Context, topic string, payload []byte) error
	EphemeralSubscribe(topic string) (<-chan []byte, func(), error)
	EphemeralDrops() uint64
}

func (s *Store) eventEngine() (rhizaEventEngine, bool) {
	if s == nil || s.db == nil || s.db.db == nil {
		return nil, false
	}
	eng, ok := s.db.db.(rhizaEventEngine)
	return eng, ok
}

type rhizaObjectStoreStatsEngine interface {
	ObjectStoreStats() (rhiza.ObjectStoreStats, bool)
}

// ObjectStoreStats reports cumulative Rhiza object-store metrics when available.
func (s *Store) ObjectStoreStats() (rhiza.ObjectStoreStats, bool) {
	if s == nil || s.db == nil || s.db.db == nil {
		return rhiza.ObjectStoreStats{}, false
	}
	eng, ok := s.db.db.(rhizaObjectStoreStatsEngine)
	if !ok {
		return rhiza.ObjectStoreStats{}, false
	}
	return eng.ObjectStoreStats()
}

// WatchTables subscribes to zero-consensus table-scoped commit wakeups from Rhiza v0.57.2.
func (s *Store) WatchTables(tables ...string) (<-chan uint64, func(), error) {
	eng, ok := s.eventEngine()
	if !ok {
		return nil, nil, rhiza.ErrNotReady
	}
	return eng.WatchTables(tables...)
}

// EphemeralPublish broadcasts a best-effort non-replicated message across QUIC peers.
func (s *Store) EphemeralPublish(ctx context.Context, topic string, payload []byte) error {
	eng, ok := s.eventEngine()
	if !ok {
		return rhiza.ErrNotReady
	}
	return eng.EphemeralPublish(ctx, topic, payload)
}

// EphemeralSubscribe receives best-effort non-replicated messages from local/peer QUIC broadcasts.
func (s *Store) EphemeralSubscribe(topic string) (<-chan []byte, func(), error) {
	eng, ok := s.eventEngine()
	if !ok {
		return nil, nil, rhiza.ErrNotReady
	}
	return eng.EphemeralSubscribe(topic)
}

// EphemeralDrops returns the count of dropped ephemeral messages due to full buffers.
func (s *Store) EphemeralDrops() uint64 {
	eng, ok := s.eventEngine()
	if !ok {
		return 0
	}
	return eng.EphemeralDrops()
}
