// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// traceEnv is the real server with an in-memory span exporter installed
// globally.
type traceEnv struct {
	*probEnv
	exp *tracetest.InMemoryExporter
}

func newTraceEnv(t *testing.T) *traceEnv {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	e := newRunEnv(t)
	// The snapshotter's first pass runs in the background and ends with
	// PRAGMA optimize; wait for it so none of its spans land in a test.
	for deadline := time.Now().Add(10 * time.Second); !hasQuery(exp.GetSpans(), "PRAGMA optimize"); {
		if time.Now().After(deadline) {
			t.Fatal("startup snapshot pass did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	exp.Reset() // drop startup spans
	return &traceEnv{probEnv: e, exp: exp}
}

func hasQuery(spans tracetest.SpanStubs, q string) bool {
	for _, s := range spans {
		for _, a := range s.Attributes {
			if a.Key == "db.query.text" && a.Value.AsString() == q {
				return true
			}
		}
	}
	return false
}

// requestTrace is one request's spans, indexed by span ID.
type requestTrace struct {
	server tracetest.SpanStub
	byID   map[trace.SpanID]tracetest.SpanStub
}

// traceOf returns the trace of the server span whose url.path is path.
func (e *traceEnv) traceOf(t *testing.T, path string) requestTrace {
	t.Helper()
	var rt requestTrace
	found := false
	for _, s := range e.exp.GetSpans() {
		if s.SpanKind != trace.SpanKindServer {
			continue
		}
		for _, a := range s.Attributes {
			if a.Key == "url.path" && a.Value.AsString() == path {
				rt.server, found = s, true
			}
		}
	}
	if !found {
		t.Fatalf("no server span for %s in %d spans", path, len(e.exp.GetSpans()))
	}
	rt.byID = map[trace.SpanID]tracetest.SpanStub{}
	for _, s := range e.exp.GetSpans() {
		if s.SpanContext.TraceID() == rt.server.SpanContext.TraceID() {
			rt.byID[s.SpanContext.SpanID()] = s
		}
	}
	return rt
}

// chain returns the names of s's ancestors up to and including the server
// span, nearest first; it fails if the walk leaves the trace or misses the
// server span.
func (rt requestTrace) chain(t *testing.T, s tracetest.SpanStub) []string {
	t.Helper()
	var names []string
	for p := s.Parent.SpanID(); ; {
		parent, ok := rt.byID[p]
		if !ok {
			t.Fatalf("span %q is not below the server span (broken at parent %s)", s.Name, p)
		}
		names = append(names, parent.Name)
		if p == rt.server.SpanContext.SpanID() {
			return names
		}
		p = parent.Parent.SpanID()
	}
}

func isDB(t *testing.T, s tracetest.SpanStub) bool {
	t.Helper()
	db := false
	for _, a := range s.Attributes {
		if a.Key == "db.system.name" && a.Value.AsString() == "sqlite" {
			db = true
		}
	}
	return db
}

// requireChain asserts the trace holds the named service span directly below
// the server span (only other service spans may sit between), and that every
// db span of the trace sits below some service span.
func (rt requestTrace) requireChain(t *testing.T, service string) {
	t.Helper()
	var svc *tracetest.SpanStub
	dbSpans := 0
	for _, s := range rt.byID {
		if s.Name == service {
			s := s
			svc = &s
		}
		if !isDB(t, s) {
			continue
		}
		dbSpans++
		underService := false
		for _, n := range rt.chain(t, s) {
			if n != "db.transaction" && n != rt.server.Name {
				underService = true // any non-db, non-server ancestor is a service span
			}
		}
		if !underService {
			t.Errorf("db span %q has no service span above it: %v", s.Name, rt.chain(t, s))
		}
	}
	if svc == nil {
		t.Fatalf("no %q span in the trace", service)
	}
	if svc.SpanKind != trace.SpanKindInternal {
		t.Errorf("%s kind = %v, want internal", service, svc.SpanKind)
	}
	if len(svc.Attributes) != 0 {
		t.Errorf("%s carries attributes %v; service spans must carry none", service, svc.Attributes)
	}
	if got := rt.chain(t, *svc); got[len(got)-1] != rt.server.Name {
		t.Errorf("%s ancestors %v do not end at the server span", service, got)
	}
	if dbSpans == 0 {
		t.Fatal("no repo (db.system.name=sqlite) spans in the request's trace")
	}
}

// TestRepoCallsTracedUnderRequest runs the real server and checks that
// requests of two features each yield one trace: the HTTP server span, the
// feature's service span(s), and the repo's SQL spans below them.
func TestRepoCallsTracedUnderRequest(t *testing.T) {
	e := newTraceEnv(t)

	e.req(t, "GET", "/me", e.human, nil, nil)
	me := e.traceOf(t, "/api/v1/me")
	me.requireChain(t, "me.Me")
	me.requireChain(t, "auth.GetUser")

	e.exp.Reset()
	if r := e.req(t, "POST", "/problems", e.human, openBody("Traced prompt"), nil); r.code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", r.code, r.body)
	}
	create := e.traceOf(t, "/api/v1/problems")
	create.requireChain(t, "problems.Create")

	e.exp.Reset()
	if r := e.req(t, "GET", "/problems", e.human, nil, nil); r.code != http.StatusOK {
		t.Fatalf("list = %d (%s)", r.code, r.body)
	}
	e.traceOf(t, "/api/v1/problems").requireChain(t, "problems.List")

	// An expected client error (404) is not a failed service span.
	e.exp.Reset()
	e.req(t, "GET", "/problems/00000000-0000-4000-8000-000000000000", e.human, nil, nil)
	nf := e.traceOf(t, "/api/v1/problems/00000000-0000-4000-8000-000000000000")
	seen := false
	for _, s := range nf.byID {
		if s.Name == "problems.Get" {
			seen = true
			if s.Status.Code != 0 {
				t.Errorf("problems.Get 404 marked as %v", s.Status)
			}
		}
	}
	if !seen {
		t.Error("no problems.Get span for the 404 request")
	}

	// One route per remaining service family: lifecycle (publish), tag
	// operations, attempt reads and the metrics query service.
	e.exp.Reset()
	p := e.create(t, e.human, openBody("Traced publish prompt"))
	e.exp.Reset()
	if r := e.req(t, "POST", "/problems/"+p.ID.String()+"/publish", e.human, nil,
		map[string]string{"If-Match": p.ETag()}); r.code != http.StatusOK {
		t.Fatalf("publish = %d (%s)", r.code, r.body)
	}
	e.traceOf(t, "/api/v1/problems/"+p.ID.String()+"/publish").requireChain(t, "problems.Publish")

	for _, c := range []struct{ path, span string }{
		{"/tag-operations", "tags.ListOperationDetails"},
		{"/attempts", "attempts.List"},
		{"/metrics/overview", "metrics.QueryService.Overview"},
	} {
		e.exp.Reset()
		if r := e.req(t, "GET", c.path, e.human, nil, nil); r.code != http.StatusOK {
			t.Fatalf("GET %s = %d (%s)", c.path, r.code, r.body)
		}
		e.traceOf(t, "/api/v1"+c.path).requireChain(t, c.span)
	}
}

// requireOneTrace asserts every recorded span belongs to one trace and has a
// recorded parent, except the single root.
func requireOneTrace(t *testing.T, spans tracetest.SpanStubs) {
	t.Helper()
	ids := map[trace.SpanID]bool{}
	for _, s := range spans {
		ids[s.SpanContext.SpanID()] = true
	}
	var roots []string
	for _, s := range spans {
		if s.SpanContext.TraceID() != spans[0].SpanContext.TraceID() {
			t.Errorf("span %q is in another trace", s.Name)
		}
		switch {
		case !s.Parent.IsValid():
			roots = append(roots, s.Name)
		case !ids[s.Parent.SpanID()]:
			t.Errorf("span %q has a parent that was not recorded", s.Name)
		}
	}
	if len(roots) != 1 {
		t.Errorf("root spans = %v, want exactly one", roots)
	}
}

// TestEverySpanLinkedToRequest drives requests through the real server and
// checks that no span leaves the request's trace, and that query text is
// recorded without argument values.
func TestEverySpanLinkedToRequest(t *testing.T) {
	e := newTraceEnv(t)
	const sentinel = "sentinel-4b7d1e"

	check := func(t *testing.T) {
		t.Helper()
		spans := e.exp.GetSpans()
		requireOneTrace(t, spans)
		text := false
		for _, s := range spans {
			attrs := s.Attributes
			for _, ev := range s.Events {
				attrs = append(attrs, ev.Attributes...)
			}
			for _, a := range attrs {
				// The request's own URL is not a query argument.
				if a.Key != "url.path" && strings.Contains(a.Value.String(), sentinel) {
					t.Errorf("span %q attribute %s carries an argument value", s.Name, a.Key)
				}
				if a.Key == "db.query.text" && strings.Contains(a.Value.AsString(), "?") {
					text = true
				}
			}
		}
		if !text {
			t.Error("no db.query.text with placeholders")
		}
	}

	if r := e.req(t, "POST", "/problems", e.human, openBody(sentinel), nil); r.code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", r.code, r.body)
	}
	check(t)

	// An MCP tool call re-enters the server through an in-process request.
	cs := mcpHTTPSession(t, e.probEnv, e.agent)
	e.exp.Reset()
	res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "problems_list", Arguments: map[string]any{"q": sentinel}})
	if err != nil || res.IsError {
		t.Fatalf("problems_list: %v %+v", err, res)
	}
	// The HTTP client may return before the /mcp server span has ended.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		ended := false
		for _, s := range e.exp.GetSpans() {
			ended = ended || !s.Parent.IsValid()
		}
		if ended || time.Now().After(deadline) {
			break
		}
	}
	check(t)
}

// TestReadPageAndErrorRequestsLinked extends the linkage check to a read path,
// an authenticated web page and a 4xx response: each is one trace with every
// parent recorded.
func TestReadPageAndErrorRequestsLinked(t *testing.T) {
	e := newTraceEnv(t)
	p := e.create(t, e.human, openBody("Linked read prompt"))
	web := e.webSession(t)

	cases := []struct {
		name string
		want int
		do   func() int
	}{
		{"api read", http.StatusOK, func() int { return e.req(t, "GET", "/problems/"+p.ID.String(), e.human, nil, nil).code }},
		{"api list", http.StatusOK, func() int { return e.req(t, "GET", "/problems", e.human, nil, nil).code }},
		{"web page", http.StatusOK, func() int { code, _ := web.page(t, "/tags"); return code }},
		{"4xx not found", http.StatusNotFound, func() int {
			return e.req(t, "GET", "/problems/00000000-0000-4000-8000-000000000000", e.human, nil, nil).code
		}},
		{"4xx unauthenticated", http.StatusUnauthorized, func() int { return e.req(t, "GET", "/problems", "bad-token", nil, nil).code }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e.exp.Reset()
			if got := c.do(); got != c.want {
				t.Fatalf("status = %d, want %d", got, c.want)
			}
			// The client may return before the server span has ended.
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				root := false
				for _, s := range e.exp.GetSpans() {
					root = root || !s.Parent.IsValid()
				}
				if root {
					break
				}
			}
			spans := e.exp.GetSpans()
			if len(spans) == 0 {
				t.Fatal("no spans recorded")
			}
			requireOneTrace(t, spans)
		})
	}
}
