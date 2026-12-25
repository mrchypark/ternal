//go:build !s3

package store

import (
	"fmt"

	"github.com/thanos-io/objstore"
)

func (c recoveryStorage) s3Bucket() (objstore.Bucket, error) {
	return nil, fmt.Errorf("s3 recovery store is not compiled into this binary (rebuild with -tags s3)")
}
