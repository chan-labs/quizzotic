// SPDX-License-Identifier: Apache-2.0

package problems

import (
	"context"
	"fmt"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// imageTextPage is how many versions ShownImages reads at once. A version can
// be about as large as a request body, so it is small.
const imageTextPage = 20

// ShownImages calls shown for every version of the owner's non-deleted
// problems that shows one of the images in want, found as a write finds them.
// It is how collection sees references that were never recorded. It fails
// rather than skip a version it cannot read.
func ShownImages(ctx context.Context, r Repo, ownerID domain.ID, want []domain.ID,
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
				return fmt.Errorf("problem %s version %d: %w", v.ProblemID, v.Version, err)
			}
			for _, t := range texts {
				for _, id := range (imageScan{}).check("", t.text, "", nil).ids() {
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
