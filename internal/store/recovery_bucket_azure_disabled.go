//go:build !azure

package store

import (
	"fmt"

	"github.com/thanos-io/objstore"
)

func (c recoveryStorage) azureBucket() (objstore.Bucket, error) {
	return nil, fmt.Errorf("azure recovery store is not compiled into this binary (rebuild with -tags azure)")
}
