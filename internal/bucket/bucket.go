// SPDX-License-Identifier: Apache-2.0

// Package bucket stores image files in an S3-compatible bucket. It uses only
// put, get and delete with standard headers, signed with AWS Signature
// Version 4, so any S3-compatible service should work.
//
// Callers tell the two failures apart with errors.Is: ErrNotFound means the
// object is not in a bucket that answered, and ErrUnavailable means the bucket
// could not be reached or refused the request. No error, span or printed value
// of this package holds the access keys.
package bucket

import (
	"context"
	"errors"
	"io"
)

// Bucket is where image files live. Keys are relative to the configured
// prefix, for example "<owner id>/<image id>".
type Bucket interface {
	// Put writes data under key, replacing any object already there.
	Put(ctx context.Context, key string, data []byte, contentType string) error
	// Get streams the object under key. The caller closes Object.Body.
	Get(ctx context.Context, key string) (Object, error)
	// Delete removes the object under key. A missing object is not an error.
	Delete(ctx context.Context, key string) error
}

// Object is a stored file being read.
type Object struct {
	// Body streams the content. A read error wraps ErrUnavailable.
	Body io.ReadCloser
	// Size is the length in bytes, or -1 when the service did not say.
	Size int64
}

var (
	// ErrNotFound reports that the bucket has no object under the key.
	ErrNotFound = errors.New("bucket: object not found")
	// ErrUnavailable reports that the bucket could not be reached, timed out
	// or refused the request (bad credentials, no such bucket, server error).
	ErrUnavailable = errors.New("bucket: unavailable")
)
