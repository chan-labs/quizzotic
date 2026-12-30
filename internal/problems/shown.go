// SPDX-License-Identifier: Apache-2.0

package problems

import (
	"context"
	"crypto/sha256"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// imageTextPage is how many versions ShownImages reads at once. A version can
// be about as large as a request body, so it is small.
const imageTextPage = 20

// ImageCache remembers, by the hash of a text, the images it shows, so that
// ShownImages parses each text once. The zero value is not usable; use make.
type ImageCache map[[sha256.Size]byte][]domain.ID

// ShownImages calls shown for every version of the owner's non-deleted
// problems that shows one of the images in want, found as a write finds them.
// It is how collection sees references that were never recorded. It fails
// rather than skip a version it cannot read.
func ShownImages(ctx context.Context, r Repo, ownerID domain.ID, want []domain.ID, cache ImageCache,
	shown func(problemID domain.ID, version int, imageID domain.ID),
) error {
	wanted := make(map[domain.ID]bool, len(want))
	for _, id := range want {
		wanted[id] = true
	}
	after, version := domain.Nil, 0
	for {
		page, err := r.ListImageTexts(ctx, ownerID, after, version, imageTextPage)
		if err != nil {
			return err
		}
		for _, v := range page {
			after, version = v.ProblemID, v.Version
			texts, err := imageFields(v.Type, v.Prompt, v.Explanation, v.Payload)
			if err != nil {
				return err
			}
			for _, t := range texts {
				key := sha256.Sum256([]byte(t.text))
				ids, ok := cache[key]
				if !ok {
					ids = imageScan{}.check("", t.text, "", nil).ids()
					cache[key] = ids
				}
				for _, id := range ids {
					if wanted[id] {
						shown(v.ProblemID, v.Version, id)
					}
				}
			}
		}
		if len(page) < imageTextPage {
			return nil
		}
	}
}
