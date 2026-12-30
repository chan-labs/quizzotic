// SPDX-License-Identifier: Apache-2.0

package problems

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/markdown"
	"github.com/chan-labs/quizzotic/internal/platform"
)

// ImageRefs records which problem versions use which uploaded images, bound to
// the transaction that writes the version. images.References implements it.
type ImageRefs interface {
	// Lock locks the owner's images among ids until the transaction ends, so
	// none can be collected meanwhile, and returns the ones that may be
	// referenced. It must be the last lock the transaction waits for, but for
	// the owner's own.
	Lock(ctx context.Context, ownerID domain.ID, ids []domain.ID) (map[domain.ID]bool, error)
	// Add records that a version uses images Lock returned.
	Add(ctx context.Context, ownerID, problemID domain.ID, version int, ids []domain.ID) error
	// Release drops every reference of the problem's versions.
	Release(ctx context.Context, ownerID, problemID domain.ID, at time.Time) error
}

// imageScan remembers the images of each text, so that a text is parsed once
// and, where the caller can, before it opens a transaction: parsing hostile
// Markdown is slow and SQLite has one writer.
type imageScan map[string][]markdown.Image

func (s imageScan) images(text string) []markdown.Image {
	found, ok := s[text]
	if !ok {
		found = markdown.Images(text)
		s[text] = found
	}
	return found
}

// imageUse is one image: reference of a version. id is Nil when what follows
// image: is no ID.
type imageUse struct {
	field, ref string
	id         domain.ID
}

// versionImages is what a version says about images.
type versionImages struct {
	// errs are the invalid fields that need no look at the database.
	errs []platform.FieldError
	uses []imageUse
}

// check reads the images of a version's Markdown: the prompt, the explanation
// and an open problem's reference answer. MCQ choices and rubric points are
// plain text, and so are cloze accepted answers.
func (s imageScan) check(typ, prompt, explanation string, payload json.RawMessage) versionImages {
	var out versionImages
	add := func(field, detail string) {
		e := platform.FieldError{Field: field, Detail: detail}
		if !slices.Contains(out.errs, e) {
			out.errs = append(out.errs, e)
		}
	}
	seen := map[imageUse]bool{}
	scan := func(field, text string) {
		for _, img := range s.images(text) {
			if typ == TypeCloze && field == "prompt" &&
				(clozeMarker.MatchString(img.AltSource) || clozeMarker.MatchString(img.Alt)) {
				add(field, "a {{blank_id}} marker cannot be inside an image's alt text")
			}
			ref, ok := img.Reference()
			if !ok {
				continue
			}
			if strings.TrimSpace(img.Alt) == "" {
				add(field, "an image: reference needs alt text")
			}
			id, err := domain.ParseID(ref)
			if err != nil {
				id = domain.Nil
			}
			if u := (imageUse{field, ref, id}); !seen[u] {
				seen[u] = true
				out.uses = append(out.uses, u)
			}
		}
	}
	scan("prompt", prompt)
	scan("explanation", explanation)
	if typ == TypeOpen {
		var p OpenPayload
		if json.Unmarshal(payload, &p) == nil {
			scan("payload.reference_answer", p.ReferenceAnswer)
		}
	}
	return out
}

// ids are the distinct image IDs referenced, in ascending order.
func (v versionImages) ids() []domain.ID {
	var out []domain.ID
	for _, u := range v.uses {
		if !u.id.IsNil() {
			out = append(out, u.id)
		}
	}
	return sortIDs(out)
}

func sortIDs(ids []domain.ID) []domain.ID {
	slices.SortFunc(ids, func(a, b domain.ID) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(ids)
}

// maxShownRef bounds how much of a reference an error repeats.
const maxShownRef = 64

// unavailable lists the references that are not in ready. An unknown image,
// another user's and one that is not ready read the same.
func (v versionImages) unavailable(ready map[domain.ID]bool) []platform.FieldError {
	var out []platform.FieldError
	for _, u := range v.uses {
		if !u.id.IsNil() && ready[u.id] {
			continue
		}
		ref := u.ref
		if r := []rune(ref); len(r) > maxShownRef {
			ref = string(r[:maxShownRef]) + "..."
		}
		out = append(out, platform.FieldError{Field: u.field, Detail: markdown.ImageScheme + ref + " is not one of your uploaded images"})
	}
	return out
}

// lockImages locks ids, if there are any.
func lockImages(ctx context.Context, refs ImageRefs, ownerID domain.ID, ids []domain.ID) (map[domain.ID]bool, error) {
	if len(ids) == 0 {
		return nil, nil //nolint:nilnil // nothing to lock, nothing ready
	}
	return refs.Lock(ctx, ownerID, ids)
}

// addImages records the references of a stored version.
func addImages(ctx context.Context, refs ImageRefs, ownerID, problemID domain.ID, version int, ids []domain.ID) error {
	if len(ids) == 0 {
		return nil
	}
	return refs.Add(ctx, ownerID, problemID, version, ids)
}
