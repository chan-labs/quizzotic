// SPDX-License-Identifier: Apache-2.0

package bucket

import "github.com/chan-labs/quizzotic/internal/config"

// FromConfig returns the bucket the images config block names, or a nil
// Bucket when it names none. The bucket is not contacted.
func FromConfig(c config.Images) (Bucket, error) {
	if c.Bucket == "" {
		return nil, nil //nolint:nilnil // no bucket configured is not an error
	}
	client, err := New(Options{
		Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, Prefix: c.Prefix, PathStyle: c.PathStyle,
		AccessKeyID: string(c.AccessKeyID), SecretAccessKey: string(c.SecretAccessKey),
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}
