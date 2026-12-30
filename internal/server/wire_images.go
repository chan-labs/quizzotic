// SPDX-License-Identifier: Apache-2.0

package server

import (
	"fmt"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/web"
)

func init() {
	addFeature(feature{
		Name: "images",
		Build: func(w *wiring) {
			if w.st != nil {
				w.images = images.NewService(w.st.Images(), store.ImagesTx(w.st), w.clock,
					domain.NewIDGenerator(w.clock), w.ho.images)
			}
		},
		// Register also installs the middleware that reads raw uploads; it
		// runs before the idempotency middleware, which Handler adds after
		// every feature's routes.
		Routes: func(w *wiring, rt *platform.Router) { images.NewHandler(w.images, w.logger).Register(rt) },
		Site: func(w *wiring, site *web.Web) {
			if w.images != nil {
				site.UseImages(w.images)
			}
		},
	})
}

// WithImages sets the image bucket and limits. Without it, or without a bucket
// in o, image upload and content answer 501.
func WithImages(o images.Options) HandlerOption {
	return func(ho *handlerOptions) { ho.images = o }
}

// imageOptions turns the images config block into the service's options. The
// bucket is not contacted.
func imageOptions(c config.Images) (images.Options, error) {
	o := images.Options{MaxBytes: c.MaxBytes, QuotaBytes: c.QuotaBytes}
	if c.Bucket == "" {
		return o, nil
	}
	b, err := bucket.New(bucket.Options{
		Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, Prefix: c.Prefix, PathStyle: c.PathStyle,
		AccessKeyID: string(c.AccessKeyID), SecretAccessKey: string(c.SecretAccessKey),
	})
	if err != nil {
		return images.Options{}, fmt.Errorf("images: %w", err)
	}
	o.Bucket = b
	return o, nil
}
