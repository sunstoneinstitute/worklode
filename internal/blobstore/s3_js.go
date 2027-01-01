package blobstore

import "errors"

// S3Config mirrors the real one (s3.go).
type S3Config struct {
	Endpoint, Bucket, Region, AccessKey, SecretKey string
}

// NewS3 refuses: a page has no network, and the S3 client is a tenth of the
// binary (internal/trypage).
func NewS3(S3Config) (Store, error) {
	return nil, errors.New("blobstore: no S3 in a page")
}
