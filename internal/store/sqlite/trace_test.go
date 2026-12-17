// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/store"
)

func TestWithTxTracesStatements(t *testing.T) {
	s := open(t)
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

// A transaction that ends in an expected client error (not found) is not a
// failed span; one that ends in a real failure is.
func TestWithTxSpanStatusForClientErrors(t *testing.T) {
	s := open(t)
	exp := tracetest.NewInMemoryExporter()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	for _, c := range []struct {
		name string
		err  error
		want codes.Code
	}{
		{"not found", platform.NotFound("problem"), codes.Unset},
		{"real failure", errors.New("disk I/O error"), codes.Error},
	} {
		exp.Reset()
		if err := s.WithTx(t.Context(), func(store.Store) error { return c.err }); !errors.Is(err, c.err) {
			t.Fatalf("%s: WithTx = %v", c.name, err)
		}
		var got []codes.Code
		for _, sp := range exp.GetSpans() {
			if sp.Name == "db.transaction" {
				got = append(got, sp.Status.Code)
			}
		}
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: db.transaction statuses = %v, want [%v]", c.name, got, c.want)
		}
	}
}
