// SPDX-License-Identifier: Apache-2.0

package postgres

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/store"
)

func TestWithTxTracesStatements(t *testing.T) {
	s := newSchemaStore(t)
	if _, err := s.DB().Exec(`CREATE TABLE t (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	exp := tracetest.NewInMemoryExporter()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	ctx, root := platform.StartSpan(t.Context(), "root")
	err := s.WithTx(ctx, func(tx store.Store) error {
		_, err := tx.(*Store).q.ExecContext(ctx, `INSERT INTO t (n) VALUES (?)`, 1)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	if err := s.WithTx(ctx, func(store.Store) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("WithTx = %v", err)
	}
	root.End()

	var txSpans, inserts int
	for _, sp := range exp.GetSpans() {
		switch sp.Name {
		case "db.transaction":
			txSpans++
			if sp.Parent.SpanID() != root.SpanContext().SpanID() {
				t.Error("transaction span is not a child of root")
			}
		case "INSERT t":
			inserts++
			parent := ""
			for _, o := range exp.GetSpans() {
				if o.SpanContext.SpanID() == sp.Parent.SpanID() {
					parent = o.Name
				}
			}
			if parent != "db.transaction" {
				t.Errorf("INSERT parent = %q, want db.transaction", parent)
			}
		}
	}
	if txSpans != 2 || inserts != 1 {
		t.Fatalf("got %d transaction spans and %d inserts, want 2 and 1", txSpans, inserts)
	}
	errSpans := 0
	for _, sp := range exp.GetSpans() {
		if sp.Name == "db.transaction" && sp.Status.Code == codes.Error {
			errSpans++
		}
	}
	if errSpans != 1 {
		t.Errorf("%d transaction spans with error status, want 1 (the rollback)", errSpans)
	}
}

func TestServerAttrs(t *testing.T) {
	got := serverAttrs("db.example.com", 5433)
	want := []attribute.KeyValue{attribute.String("server.address", "db.example.com"), attribute.Int("server.port", 5433)}
	if !slices.Equal(got, want) {
		t.Errorf("serverAttrs = %v, want %v", got, want)
	}
	if got := serverAttrs("/var/run/postgresql", 5432); got != nil {
		t.Errorf("unix socket = %v, want none", got)
	}
}

// A server error that quotes an argument is recorded as its SQLSTATE only.
func TestQueryErrorOmitsArgumentValue(t *testing.T) {
	s := newSchemaStore(t)
	exp := tracetest.NewInMemoryExporter()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	const sentinel = "sentinel-77aa"
	_, err := s.q.ExecContext(t.Context(), `SELECT ?::uuid`, sentinel)
	if err == nil {
		t.Fatal("want an error")
	}
	sp := exp.GetSpans()[0]
	attrs := sp.Attributes
	for _, ev := range sp.Events {
		attrs = append(attrs, ev.Attributes...)
	}
	for _, a := range attrs {
		if strings.Contains(a.Value.String(), sentinel) {
			t.Errorf("%s carries the argument value", a.Key)
		}
		if a.Key == "db.query.text" && a.Value.AsString() != "SELECT $1::uuid" {
			t.Errorf("db.query.text = %q", a.Value.AsString())
		}
	}
	if sp.Status.Code != codes.Error || strings.Contains(sp.Status.Description, sentinel) {
		t.Errorf("status = %+v", sp.Status)
	}
}
