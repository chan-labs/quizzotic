// SPDX-License-Identifier: Apache-2.0

package problems

import (
	"context"
	"encoding/json"
	"fmt"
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
type imageScan map[string]markdown.Document

func (s imageScan) parse(text string) markdown.Document {
	found, ok := s[text]
	if !ok {
		found = markdown.Parse(text)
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
		doc := s.parse(text)
		if typ == TypeCloze && field == "prompt" {
			for _, alt := range doc.Alts {
				if clozeMarker.MatchString(alt.Source) || clozeMarker.MatchString(alt.Text) {
					add(field, "a {{blank_id}} marker cannot be inside an image's alt text")
					break
				}
			}
		}
		for _, d := range doc.Destinations {
			ref, ok := d.Reference()
			if !ok {
				continue
			}
			if d.BlankAlt {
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
	// An unreadable payload is refused elsewhere.
	texts, _ := imageFields(typ, prompt, explanation, payload)
	for _, t := range texts {
		scan(t.field, t.text)
	}
	return out
}

type imageField struct{ field, text string }

// imageFields are the Markdown texts of a version that can show images. With
// an error, the reference answer is missing from them.
func imageFields(typ, prompt, explanation string, payload json.RawMessage) ([]imageField, error) {
	out := []imageField{{"prompt", prompt}, {"explanation", explanation}}
	if typ == TypeOpen {
		var p OpenPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return out, fmt.Errorf("problems: open payload: %w", err)
		}
		out = append(out, imageField{"payload.reference_answer", p.ReferenceAnswer})
	}
	return out, nil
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

// A 422 repeats at most maxShownRef characters of a reference and names at most
// maxListedRefs of them, so it does not grow with what was sent.
const (
	maxShownRef   = 64
	maxListedRefs = 20
)

// unavailable lists up to limit of the references that are not in ready, then
// says how many more there are. An unknown image, another user's and one that
// is not ready read the same.
func (v versionImages) unavailable(ready map[domain.ID]bool, limit int) (errs []platform.FieldError, listed int) {
	more, moreField := 0, ""
	for _, u := range v.uses {
		if !u.id.IsNil() && ready[u.id] {
			continue
		}
		if listed == limit {
			if more == 0 {
				moreField = u.field
			}
			more++
			continue
		}
		listed++
		ref := u.ref
		if len(ref) > maxShownRef {
			ref = strings.ToValidUTF8(ref[:maxShownRef], "") + "..."
		}
		errs = append(errs, platform.FieldError{Field: u.field, Detail: markdown.ImageScheme + ref + " is not one of your uploaded images"})
	}
	if more > 0 {
		errs = append(errs, platform.FieldError{Field: moreField,
			Detail: fmt.Sprintf("%d more image: references are not your uploaded images", more)})
	}
	return errs, listed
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
