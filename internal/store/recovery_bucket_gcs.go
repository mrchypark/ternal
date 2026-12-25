//go:build gcs

package store

import (
	"context"
	"fmt"

	kitlog "github.com/go-kit/log"
	"github.com/thanos-io/objstore"
	"github.com/thanos-io/objstore/providers/gcs"
)

func (c recoveryStorage) gcsBucket(ctx context.Context) (objstore.Bucket, error) {
	if c.Bucket == "" {
		return nil, fmt.Errorf("TERNAL_OBJECT_STORE_BUCKET is required for a gcs recovery store")
	}
	config := gcs.DefaultConfig
	config.Bucket = c.Bucket
	return gcs.NewBucketWithConfig(ctx, kitlog.NewNopLogger(), config, "ternal-anchor", nil)
}
