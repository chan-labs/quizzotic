// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"strings"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/imagefile"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/markdown"
	"github.com/chan-labs/quizzotic/internal/platform"
)

// Images is what the pages need from the images feature. *images.Service
// implements it.
type Images interface {
	// Enabled reports whether a bucket is configured.
	Enabled() bool
	MaxBytes() int64
	QuotaBytes() int64
	Used(ctx context.Context, ownerID domain.ID) (int64, error)
	Lookup(ctx context.Context, ownerID domain.ID, ids []domain.ID) ([]images.Image, error)
}

// UseImages gives pages the sizes of uploaded images, the editor its upload
// control and Settings the storage used.
func (w *Web) UseImages(i Images) { w.images = i }

// renderFunc renders one Markdown text of a page.
type renderFunc func(src string) template.HTML

// markdownFor returns the renderer of a page that shows texts, having looked up
// all of their images in one query. A failed lookup only costs the page its
// image sizes and Pause buttons.
func (w *Web) markdownFor(ctx context.Context, owner domain.ID, texts ...string) renderFunc {
	found := map[domain.ID]images.Image{}
	if w.images != nil {
		var ids []domain.ID
		seen := map[domain.ID]bool{}
		for _, t := range texts {
			for _, d := range markdown.Parse(t).Destinations {
				ref, ok := d.Reference()
				if !ok {
					continue
				}
				if id, err := domain.ParseID(ref); err == nil && !seen[id] {
					seen[id], ids = true, append(ids, id)
				}
			}
		}
		if len(ids) > 0 {
			imgs, err := w.images.Lookup(ctx, owner, ids)
			if err != nil {
				w.cfg.Logger.ErrorContext(ctx, "look up page images", slog.String("error", err.Error()))
			}
			for _, i := range imgs {
				found[i.ID] = i
			}
		}
	}
	return func(src string) template.HTML { return renderMarkdown(src, uploaded(found)) }
}

// uploaded shows the image a reference names from the instance's own content
// path, with what found knows about it. An ID that is not in found still gets
// an <img>: the content request decides what the owner may see.
func uploaded(found map[domain.ID]images.Image) markdown.Uploaded {
	return func(ref string) (markdown.Image, bool) {
		id, err := domain.ParseID(ref)
		if err != nil {
			return markdown.Image{}, false
		}
		out := markdown.Image{Source: imageURL(id.String())}
		if img, ok := found[id]; ok {
			// PNG, JPEG and WebP files may keep an EXIF orientation that swaps
			// the stored width and height, and the row does not say. Only a
			// GIF never has one.
			if img.MediaType == imagefile.GIF {
				out.Width, out.Height = img.Width, img.Height
			}
			if img.Animated() {
				out.Still = out.Source + "?still=true"
			}
		}
		return out, true
	}
}

func imageURL(id string) string { return platform.APIPrefix + "/images/" + id + "/content" }

// referenceAnswer is an open problem's reference answer, or empty.
func referenceAnswer(payload json.RawMessage) string {
	var p struct {
		ReferenceAnswer string `json:"reference_answer"`
	}
	// Any other payload has no such text.
	_ = json.Unmarshal(payload, &p)
	return p.ReferenceAnswer
}

// imageUpload is what the editor's upload controls need.
type imageUpload struct{ MaxBytes int64 }

// uploadControl is nil when uploading is off.
func (w *Web) uploadControl() *imageUpload {
	if w.images == nil || !w.images.Enabled() {
		return nil
	}
	return &imageUpload{MaxBytes: w.images.MaxBytes()}
}

// imageStorage is the Settings page's line about stored images.
type imageStorage struct {
	Used, Quota string
	Enabled     bool
}

// imageStorage is nil when there is nothing to say: no images feature, or no
// bucket and nothing stored.
func (w *Web) imageStorage(ctx context.Context, owner domain.ID) *imageStorage {
	if w.images == nil {
		return nil
	}
	used, err := w.images.Used(ctx, owner)
	if err != nil {
		w.cfg.Logger.ErrorContext(ctx, "read image storage used", slog.String("error", err.Error()))
		return nil
	}
	if used == 0 && !w.images.Enabled() {
		return nil
	}
	return &imageStorage{Used: formatBytes(used), Quota: formatBytes(w.images.QuotaBytes()), Enabled: w.images.Enabled()}
}

// formatBytes writes a size in binary units with at most one decimal.
func formatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d bytes", n)
	}
	v, unit := float64(n)/1024, "KiB"
	for _, next := range []string{"MiB", "GiB", "TiB"} {
		// 1023.95 and up would print as 1024.0.
		if v < 1023.95 {
			break
		}
		v, unit = v/1024, next
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + " " + unit
}
