package operatoridentity

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/mrchypark/rhiza"
	"github.com/mrchypark/rhiza/pkg/managedruntime"
)

// Managed never falls back to a direct writer on partial operator identity.
func Managed() bool {
	if mode, ok := os.LookupEnv("RHIZA_APP_MODE"); ok {
		return mode != "direct"
	}
	for _, key := range []string{"RHIZA_CLUSTER_NAME", "RHIZA_CLUSTER_UID", "POD_NAME", "POD_UID", "POD_NAMESPACE"} {
		if _, ok := os.LookupEnv(key); ok {
			return true
		}
	}
	return false
}

var startup sync.Mutex

// OpenDirect is called at process startup, before serving requests. The SDK
// accepts only environment input for a direct App. Project the validated
// Ternal configuration for that call alone; never inherit a different archive,
// membership, or data directory from an unrelated process environment.
func OpenDirect(ctx context.Context, c rhiza.Config) (managedruntime.App, error) {
	startup.Lock()
	defer startup.Unlock()
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "RHIZA_") && key != "RHIZA_APP_MODE" {
			return nil, fmt.Errorf("unexpected direct storage override %s", key)
		}
	}
	members, err := json.Marshal(c.Members)
	if err != nil {
		return nil, err
	}
	env := map[string]string{
		"RHIZA_CLUSTER_ID": c.ClusterID, "RHIZA_NODE_ID": c.NodeID, "RHIZA_DATA_DIR": c.DataDir,
		"RHIZA_LOCAL": strconv.FormatBool(c.Local), "RHIZA_BIND_ADDR": c.BindAddr, "RHIZA_PEER_ADDR": c.PeerAddr,
		"RHIZA_ADMIN_TOKEN": c.AdminToken, "RHIZA_PEER_TOKEN": c.PeerToken,
		"RHIZA_CHECKPOINT_INTERVAL": c.CheckpointInterval.String(),
		"RHIZA_OBJSTORE_PROVIDER":   c.ObjStoreProvider, "RHIZA_OBJSTORE_DIR": c.ObjStoreDir,
		"RHIZA_OBJSTORE_ENDPOINT": c.ObjStoreEndpoint, "RHIZA_OBJSTORE_BUCKET": c.ObjStoreBucket,
		"RHIZA_OBJSTORE_PREFIX": c.ObjStorePrefix, "RHIZA_OBJSTORE_REGION": c.ObjStoreRegion,
		"RHIZA_OBJSTORE_INSECURE":   strconv.FormatBool(c.ObjStoreInsecure),
		"RHIZA_OBJSTORE_ACCESS_KEY": c.ObjStoreAccessKey, "RHIZA_OBJSTORE_SECRET_KEY": c.ObjStoreSecretKey,
		"RHIZA_OBJSTORE_SESSION_TOKEN":             c.ObjStoreSessionToken,
		"RHIZA_OBJSTORE_AZURE_TENANT_ID":           c.ObjStoreAzureTenantID,
		"RHIZA_OBJSTORE_AZURE_CLIENT_ID":           c.ObjStoreAzureClientID,
		"RHIZA_OBJSTORE_AZURE_CLIENT_SECRET":       c.ObjStoreAzureClientSecret,
		"RHIZA_OBJSTORE_AZURE_STORAGE_ACCOUNT":     c.ObjStoreAzureStorageAccount,
		"RHIZA_OBJSTORE_AZURE_STORAGE_ACCOUNT_KEY": c.ObjStoreAzureStorageAccountKey,
		"RHIZA_OBJSTORE_AZURE_CONNECTION_STRING":   c.ObjStoreAzureConnectionString,
		"RHIZA_OBJSTORE_AZURE_USER_ASSIGNED_ID":    c.ObjStoreAzureUserAssignedID,
		"RHIZA_OBJSTORE_DURABILITY":                string(c.ObjStoreDurability),
		"RHIZA_OBJSTORE_SYNC_INTERVAL":             c.ObjStoreSyncInterval.String(),
		"RHIZA_OBJSTORE_BATCH_DELAY":               c.ObjStoreBatchDelay.String(),
	}
	if len(c.Members) > 0 {
		env["RHIZA_CLUSTER_MEMBERS"] = string(members)
	}
	if _, ok := os.LookupEnv("RHIZA_APP_MODE"); !ok {
		env["RHIZA_APP_MODE"] = "direct"
	}
	for name, value := range env {
		if value == "" {
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return nil, fmt.Errorf("project %s: %w", name, err)
		}
		defer os.Unsetenv(name)
	}
	return managedruntime.OpenAppFromEnvironment(ctx)
}
