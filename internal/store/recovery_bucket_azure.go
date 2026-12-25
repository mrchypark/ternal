//go:build azure

package store

import (
	"fmt"

	kitlog "github.com/go-kit/log"
	"github.com/thanos-io/objstore"
	"github.com/thanos-io/objstore/providers/azure"
)

func (a azureStorageConfig) bucketConfig(container string) azure.Config {
	c := azure.DefaultConfig
	c.StorageCreateContainer = false
	c.StorageAccountName, c.StorageAccountKey, c.StorageConnectionString = a.Account, a.AccountKey, a.ConnectionString
	c.AzTenantID, c.ClientID, c.ClientSecret, c.UserAssignedID = a.TenantID, a.ClientID, a.ClientSecret, a.UserAssignedID
	c.ContainerName = container
	c.Endpoint = a.sdkEndpoint()
	return c
}

func (c recoveryStorage) azureBucket() (objstore.Bucket, error) {
	if c.azureErr != nil {
		return nil, c.azureErr
	}
	if c.Bucket == "" || c.Endpoint != "" || c.Insecure {
		return nil, fmt.Errorf("Azure requires a container and rejects generic endpoint/insecure overrides")
	}
	a, err := c.Azure.normalized()
	if err != nil {
		return nil, err
	}
	bucket, err := azure.NewBucketWithConfig(kitlog.NewNopLogger(), a.bucketConfig(c.Bucket), "ternal-anchor", nil)
	if err != nil {
		return nil, fmt.Errorf("initialize Azure recovery store")
	}
	return bucket, nil
}
