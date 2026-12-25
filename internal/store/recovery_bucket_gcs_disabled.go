//go:build !gcs

package store

import (
	"context"
	"fmt"

	"github.com/thanos-io/objstore"
)

func (c recoveryStorage) gcsBucket(context.Context) (objstore.Bucket, error) {
	return nil, fmt.Errorf("gcs recovery store is not compiled into this binary (rebuild with -tags gcs)")
}
