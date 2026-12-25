//go:build s3

package store

import (
	"fmt"

	kitlog "github.com/go-kit/log"
	"github.com/thanos-io/objstore"
	"github.com/thanos-io/objstore/providers/s3"
)

func (c recoveryStorage) s3Bucket() (objstore.Bucket, error) {
	if c.Bucket == "" {
		return nil, fmt.Errorf("TERNAL_OBJECT_STORE_BUCKET is required for an s3 recovery store")
	}
	return s3.NewBucketWithConfig(kitlog.NewNopLogger(), s3.Config{
		Bucket: c.Bucket, Endpoint: c.Endpoint, Region: c.Region, Insecure: c.Insecure,
		AWSSDKAuth: c.AccessKey == "", AccessKey: c.AccessKey, SecretKey: c.SecretKey, SessionToken: c.SessionToken,
	}, "ternal-anchor", nil)
}
