// SPDX-License-Identifier: Apache-2.0

package bucket

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const (
	testKeyID  = "test-access-key-id"
	testSecret = "test-secret-access-key"
)

func testClient(t *testing.T, endpoint string, change ...func(*Options)) *Client {
	t.Helper()
	o := Options{
		Endpoint: endpoint, Region: "us-east-1", Bucket: "pics", PathStyle: true,
		AccessKeyID: testKeyID, SecretAccessKey: testSecret,
	}
	for _, f := range change {
		f(&o)
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func TestAddressing(t *testing.T) {
	for _, c := range []struct {
		name      string
		pathStyle bool
		prefix    string
		host, uri string
	}{
		{"path style", true, "", "s3.example.com:9000", "/pics/owner/image"},
		{"path style with prefix", true, "quiz/", "s3.example.com:9000", "/pics/quiz/owner/image"},
		{"virtual hosted", false, "", "pics.s3.example.com:9000", "/owner/image"},
		{"virtual hosted with prefix", false, "a b-", "pics.s3.example.com:9000", "/a%20b-owner/image"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := testClient(t, "http://s3.example.com:9000/", func(o *Options) {
				o.PathStyle, o.Prefix = c.pathStyle, c.prefix
			})
			var got *http.Request
			cl.http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				got = r
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}}, nil
			})
			if err := cl.Put(t.Context(), "owner/image", []byte("x"), "image/png"); err != nil {
				t.Fatal(err)
			}
			if got.URL.Host != c.host || got.URL.EscapedPath() != c.uri {
				t.Errorf("sent to %s%s, want %s%s", got.URL.Host, got.URL.EscapedPath(), c.host, c.uri)
			}
			if got.Header.Get("Content-Type") != "image/png" || got.ContentLength != 1 ||
				!strings.Contains(got.Header.Get("Authorization"), "SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date,") {
				t.Errorf("headers = %v, length %d", got.Header, got.ContentLength)
			}
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNotFoundAndUnavailable(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		want   error
	}{
		{404, "<Error><Code>NoSuchKey</Code></Error>", ErrNotFound},
		{404, "<Error><Code>NoSuchBucket</Code></Error>", ErrUnavailable},
		{404, "404 page not found", ErrUnavailable}, // a wrong endpoint, not a missing object
		{403, "<Error><Code>AccessDenied</Code></Error>", ErrUnavailable},
		{500, "", ErrUnavailable},
		{503, "<Error><Code>SlowDown</Code></Error>", ErrUnavailable},
		{307, "", ErrUnavailable},
	} {
		cl := testClient(t, serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "http://elsewhere.example.com/")
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, c.body)
		}))
		_, err := cl.Get(t.Context(), "k")
		if !errors.Is(err, c.want) || errors.Is(err, ErrNotFound) && errors.Is(err, ErrUnavailable) {
			t.Errorf("Get %d %q: %v, want %v", c.status, c.body, err, c.want)
		}
		err = cl.Delete(t.Context(), "k")
		if missing := errors.Is(c.want, ErrNotFound); missing && err != nil || !missing && !errors.Is(err, c.want) {
			t.Errorf("Delete %d %q: %v", c.status, c.body, err)
		}
		if err := cl.Put(t.Context(), "k", nil, ""); err == nil {
			t.Errorf("Put %d %q succeeded", c.status, c.body)
		}
	}

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	if _, err := testClient(t, closed.URL).Get(t.Context(), "k"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("unreachable: %v", err)
	}
}

func TestInvalidKeys(t *testing.T) {
	cl := testClient(t, serve(t, func(http.ResponseWriter, *http.Request) { t.Error("request sent") }))
	for _, key := range []string{"", "/a", "a/../b", "./a", ".."} {
		if err := cl.Delete(t.Context(), key); err == nil {
			t.Errorf("Delete(%q) succeeded", key)
		}
	}
}

func TestNewRejects(t *testing.T) {
	good := Options{Endpoint: "https://s3.example.com", Region: "r", Bucket: "b", AccessKeyID: "i", SecretAccessKey: "s"}
	for _, change := range []func(*Options){
		func(o *Options) { o.Endpoint = "" },
		func(o *Options) { o.Endpoint = "s3.example.com" },
		func(o *Options) { o.Endpoint = "https://user:hunter2@s3.example.com" },
		func(o *Options) { o.Endpoint = "https://s3.example.com/path" },
		func(o *Options) { o.Region = "" },
		func(o *Options) { o.Bucket = "" },
		func(o *Options) { o.AccessKeyID = "" },
		func(o *Options) { o.SecretAccessKey = "" },
	} {
		o := good
		change(&o)
		_, err := New(o)
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("New(%q): %v", o.Endpoint, err)
		}
	}
}

// Writes give up, a stalled download gives up, and a download that is merely
// long, or read slowly, is not cut off.
func TestTimeouts(t *testing.T) {
	if WriteTimeout > 10*time.Minute {
		t.Fatalf("WriteTimeout %v is not well under an hour", WriteTimeout)
	}
	release := make(chan struct{})
	hang := testClient(t, serve(t, func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release) }) // runs before the server's Close
	hang.writeTimeout = 50 * time.Millisecond
	for op, err := range map[string]error{
		"Put":    hang.Put(t.Context(), "k", []byte("x"), ""),
		"Delete": hang.Delete(t.Context(), "k"),
	} {
		if !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v", op, err)
		}
	}

	stalled := make(chan struct{})
	cl := testClient(t, serve(t, func(w http.ResponseWriter, r *http.Request) {
		f := w.(http.Flusher)
		for range 6 {
			_, _ = io.WriteString(w, "chunk")
			f.Flush()
			if strings.HasSuffix(r.URL.Path, "/stall") {
				<-stalled
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}))
	t.Cleanup(func() { close(stalled) })
	cl.readIdleTimeout = 200 * time.Millisecond

	obj, err := cl.Get(t.Context(), "slow") // 300ms in all, longer than the idle limit
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // a reader that pauses is not idle upstream
	if b, err := io.ReadAll(obj.Body); err != nil || len(b) != 30 {
		t.Errorf("slow download: %d bytes, %v", len(b), err)
	}
	_ = obj.Body.Close()

	obj, err = cl.Get(t.Context(), "stall")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = obj.Body.Close() }()
	if _, err := io.ReadAll(obj.Body); !errors.Is(err, ErrUnavailable) {
		t.Errorf("stalled download: %v", err)
	}
}

// A service that repeats the credentials in its error must not get them into an
// error, a span, a log line or a printed client; no span holds the object key.
func TestKeysNeverLeak(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	const objectKey = "owner-1234/image-5678"
	refusing := testClient(t, serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s %s %s</Message></Error>",
			testSecret, r.Header.Get("Authorization"), testKeyID, testSecret)
	}))
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	var seen strings.Builder
	for _, cl := range []*Client{refusing, testClient(t, closed.URL)} {
		_, getErr := cl.Get(t.Context(), objectKey)
		for _, err := range []error{cl.Put(t.Context(), objectKey, []byte("x"), ""), getErr, cl.Delete(t.Context(), objectKey)} {
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), objectKey) {
				t.Errorf("object key in error: %v", err)
			}
			fmt.Fprintln(&seen, err)
		}
		fmt.Fprintf(&seen, "%v %+v %#v %s\n", cl, cl, cl, cl)
		slog.New(slog.NewJSONHandler(&seen, nil)).Info("client", "client", cl)
		slog.New(slog.NewTextHandler(&seen, nil)).Info("client", "client", cl)
	}

	names := map[string]int{}
	for _, s := range rec.Ended() {
		names[s.Name()]++
		if s.Status().Code != codes.Error {
			t.Errorf("span %s status = %v", s.Name(), s.Status())
		}
		var dump strings.Builder
		fmt.Fprintln(&dump, s.Name(), s.Status().Description)
		for _, a := range s.Attributes() {
			fmt.Fprintln(&dump, a.Key, a.Value.String())
		}
		for _, e := range s.Events() {
			for _, a := range e.Attributes {
				fmt.Fprintln(&dump, a.Key, a.Value.String())
			}
		}
		if strings.Contains(dump.String(), "image-5678") {
			t.Errorf("object key in span:\n%s", dump.String())
		}
		seen.WriteString(dump.String())
	}
	if names["bucket.put"] != 2 || names["bucket.get"] != 2 || names["bucket.delete"] != 2 {
		t.Errorf("spans = %v", names)
	}
	for _, secret := range []string{testKeyID, testSecret} {
		if strings.Contains(seen.String(), secret) {
			t.Errorf("%q leaked:\n%s", secret, seen.String())
		}
	}
}

// A missing object is an expected answer, not a failed span.
func TestNotFoundSpan(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	cl := testClient(t, serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "<Error><Code>NoSuchKey</Code></Error>")
	}))
	if _, err := cl.Get(t.Context(), "k"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if spans := rec.Ended(); len(spans) != 1 || spans[0].Status().Code == codes.Error {
		t.Errorf("spans = %v", spans)
	}
}
