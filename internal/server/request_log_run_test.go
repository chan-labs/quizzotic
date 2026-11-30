// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/server"
	"github.com/chan-labs/quizzotic/internal/testsupport/serverrun"
)

// syncBuffer is a bytes.Buffer safe for the server's concurrent writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// requestLines runs server.Run from the example config with logging.level
// set to level and the logger cmd/quizzotic builds, sends each request (with
// its path as the X-Request-ID, so lines can be matched to requests), stops
// the server so every handler has returned, and returns the "request" log
// lines keyed by request_id along with each response status.
func requestLines(t *testing.T, level string, paths []string) (map[string]map[string]any, map[string]int) {
	t.Helper()
	data, err := os.ReadFile("../../quizzotic.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(data, []string{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Storage.URL = "sqlite://" + filepath.Join(t.TempDir(), "q.db")
	cfg.Logging.Level = level
	// A web client secret mounts /auth/login; the IdP below advertises no
	// authorization endpoint, so starting a login fails with a 5xx.
	cfg.Auth.Issuers[0].Clients[0].Secret = "s3cret"
	var idp *httptest.Server
	idp = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			fmt.Fprintf(w, `{"issuer":%q,"jwks_uri":%q}`, idp.URL, idp.URL+"/jwks")
		case "/jwks":
			fmt.Fprint(w, `{"keys":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(idp.Close)
	cfg.Auth.Issuers[0].Issuer = idp.URL

	var logs syncBuffer
	logger := platform.NewLogger(&logs, cfg.Logging)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, cfg, logger, server.Options{Listener: ln}) }()

	base := "http://" + ln.Addr().String()
	statuses := map[string]int{}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, p := range paths {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(platform.RequestIDHeader, p)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		resp.Body.Close()
		statuses[p] = resp.StatusCode
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("server.Run: %v", err)
		}
	case <-time.After(serverrun.ShutdownWait):
		t.Fatal("server did not shut down")
	}

	lines := map[string]map[string]any{}
	for _, l := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		m := map[string]any{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %q: %v", l, err)
		}
		if m["msg"] != "request" {
			continue
		}
		id, _ := m["request_id"].(string)
		if _, dup := lines[id]; dup {
			t.Errorf("two request lines for %q", id)
		}
		lines[id] = m
	}
	return lines, statuses
}

// /metrics is left out: it is a RootRoute (covered in internal/platform), and
// enabling it here would trip a pre-existing race in Run.
var requestLogPaths = []string{"/healthz", "/readyz", "/api/v1/openapi.yaml", "/auth/login"}

func TestRequestLogQuietAtDefaultLevel(t *testing.T) {
	lines, statuses := requestLines(t, "info", requestLogPaths)
	if statuses["/api/v1/openapi.yaml"] != http.StatusOK || statuses["/healthz"] != http.StatusOK {
		t.Fatalf("statuses = %v", statuses)
	}
	if statuses["/auth/login"] < 500 {
		t.Fatalf("/auth/login status = %d, want a 5xx", statuses["/auth/login"])
	}
	for _, p := range []string{"/healthz", "/readyz", "/api/v1/openapi.yaml"} {
		if l, ok := lines[p]; ok {
			t.Errorf("GET %s logged at info level: %v", p, l)
		}
	}
	l, ok := lines["/auth/login"]
	if !ok {
		t.Fatalf("5xx not logged; lines = %v", lines)
	}
	if l["level"] != "ERROR" || l["request_id"] != "/auth/login" || l["status"] != float64(statuses["/auth/login"]) {
		t.Errorf("5xx line = %v, want ERROR with request_id and status", l)
	}
}

func TestRequestLogDebugLevel(t *testing.T) {
	lines, statuses := requestLines(t, "debug", requestLogPaths)
	for _, p := range []string{"/healthz", "/readyz"} {
		if l, ok := lines[p]; ok {
			t.Errorf("probe GET %s logged at debug level: %v", p, l)
		}
	}
	l, ok := lines["/api/v1/openapi.yaml"]
	if !ok || statuses["/api/v1/openapi.yaml"] != http.StatusOK {
		t.Fatalf("successful GET not logged at debug (status %d); lines = %v", statuses["/api/v1/openapi.yaml"], lines)
	}
	if l["level"] != "DEBUG" || l["method"] != "GET" || l["path"] != "/api/v1/openapi.yaml" || l["status"] != float64(200) {
		t.Errorf("debug line = %v", l)
	}
	if l := lines["/auth/login"]; l == nil || l["level"] != "ERROR" {
		t.Errorf("5xx line at debug = %v, want ERROR", l)
	}
}
