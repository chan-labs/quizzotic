// SPDX-License-Identifier: Apache-2.0

// Package images stores a user's uploaded images: the rows in the database and
// the files in the bucket. The database decides what exists; the bucket only
// holds files.
//
// Layers: handler.go (HTTP only), service.go (rules and transactions), repo.go
// (the interface the store backends implement).
package images
