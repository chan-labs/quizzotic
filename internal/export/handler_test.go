// SPDX-License-Identifier: Apache-2.0

package export_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/export"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/store/sqlite"
	"github.com/chan-labs/quizzotic/internal/store/storetest"
)

// An export that fails after it has started, while the connection is fine and
// no deadline has passed, is cut off: the client gets an error, not a short
// body that ends normally. Only the handler's abort does that, which a time
// limit running out would hide.
func TestExportThatFailsMidStreamIsAborted(t *testing.T) {
	st, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	fx := storetest.RichFixture(t, st)
	b := storetest.NewMemoryBucket()
	imgs := storetest.AddExportImages(t, st, b, fx)

	svc := store.NewMastery(store.DefaultCards(), domain.SystemClock{}).
		ExportService(st, slog.New(slog.DiscardHandler), export.WithBucket(b))
	h := export.NewHandler(svc, slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(auth.WithPrincipal(r.Context(),
			auth.Principal{UserID: fx.Owner, Kind: auth.KindHuman}))
		defer cancel()
		// The export ends while the second file is being read, after the
		// document and the first file have gone out.
		b.OnGet = func(key string) {
			if key == imgs[1].Key() {
				cancel()
			}
		}
		h.Export(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)

	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export = %d", resp.StatusCode)
	}
	if body, err := io.ReadAll(resp.Body); err == nil {
		t.Errorf("a failed export ended normally after %d bytes", len(body))
	}
}
