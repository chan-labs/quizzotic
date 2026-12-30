// SPDX-License-Identifier: Apache-2.0

package platform

import "context"

type bufferedBodyKey struct{}

// WithBufferedBody records that middleware has already read the whole request
// body, under its own size limit. The idempotency middleware hashes these
// bytes instead of reading the body under MaxBodyBytes.
func WithBufferedBody(ctx context.Context, body []byte) context.Context {
	return context.WithValue(ctx, bufferedBodyKey{}, body)
}

// BufferedBody returns the bytes recorded by WithBufferedBody.
func BufferedBody(ctx context.Context) ([]byte, bool) {
	b, ok := ctx.Value(bufferedBodyKey{}).([]byte)
	return b, ok
}
