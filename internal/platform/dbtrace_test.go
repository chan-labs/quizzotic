// SPDX-License-Identifier: Apache-2.0

package platform

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	_ "modernc.org/sqlite"
)

func TestSQLSummary(t *testing.T) {
	cases := []struct{ q, op, table string }{
		{"SELECT id FROM problems WHERE owner_id = ?", "SELECT", "problems"},
		{"  insert into attempts (a) values (?)", "INSERT", "attempts"},
		{"UPDATE cards SET due = ? WHERE id = ?", "UPDATE", "cards"},
		{"DELETE FROM tag_ops WHERE id = ?", "DELETE", "tag_ops"},
		{"WITH x AS (SELECT 1) SELECT * FROM mastery", "SELECT", "mastery"},
		{"SELECT pg_advisory_xact_lock(1)", "SELECT", ""},
		{"", "", ""},
	}
	for _, c := range cases {
		op, table := sqlSummary(c.q)
		if op != c.op || table != c.table {
			t.Errorf("sqlSummary(%q) = %q, %q; want %q, %q", c.q, op, table, c.op, c.table)
		}
	}
}

func TestTracedExecer(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	q := NewTracedExecer(db, "sqlite")
	ctx, root := StartSpan(t.Context(), "root")

	if _, err := q.ExecContext(ctx, `CREATE TABLE t (n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO t (n) VALUES (?)`, 4242); err != nil {
		t.Fatal(err)
	}
	rows, err := q.QueryContext(ctx, `SELECT n FROM t`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil { //nolint:sqlclosecheck // must release the single connection before the next query
		t.Fatal(err)
	}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT n FROM t WHERE n = ?`, 1).Scan(&n); err != sql.ErrNoRows {
		t.Fatalf("scan = %v, want ErrNoRows", err)
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO missing (n) VALUES (1)`); err == nil {
		t.Fatal("want an error")
	}
	root.End()

	spans := exp.GetSpans()
	byName := map[string]tracetest.SpanStub{}
	for _, s := range spans {
		byName[s.Name] = s
		if s.Name == "root" {
			continue
		}
		if s.Parent.SpanID() != root.SpanContext().SpanID() {
			t.Errorf("%s is not a child of root", s.Name)
		}
		for _, a := range s.Attributes {
			if a.Value.String() == "4242" {
				t.Errorf("%s records a query argument", s.Name)
			}
			if a.Key == "db.system.name" && a.Value.AsString() != "sqlite" {
				t.Errorf("db.system.name = %v", a.Value)
			}
		}
	}
	for _, name := range []string{"CREATE", "INSERT t", "SELECT t", "INSERT missing"} {
		if _, ok := byName[name]; !ok {
			t.Errorf("no span %q; have %d spans", name, len(spans))
		}
	}
	for _, s := range spans {
		if s.Name == "SELECT t" && s.Status.Code == codes.Error {
			t.Errorf("%s has error status", s.Name)
		}
	}
	if byName["INSERT missing"].Status.Code != codes.Error {
		t.Error("failed statement span has no error status")
	}
}

type pgLikeError struct{}

func (pgLikeError) Error() string    { return `invalid input syntax: "sentinel-9f3c" (SQLSTATE 22P02)` }
func (pgLikeError) SQLState() string { return "22P02" }

func TestTracedExecerAttributes(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	q := NewTracedExecer(db, "sqlite", attribute.String("server.address", "db.example.com"))
	const sentinel = "sentinel-9f3c"
	if _, err := q.ExecContext(t.Context(), "CREATE TABLE t\n\t(s TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.ExecContext(t.Context(), "INSERT INTO t (s)\n\t\tVALUES (?)", sentinel); err != nil {
		t.Fatal(err)
	}

	got := exp.GetSpans()[1]
	if got.Name != "INSERT t" {
		t.Errorf("name = %q", got.Name)
	}
	want := map[attribute.Key]string{
		"db.system.name":     "sqlite",
		"db.operation.name":  "INSERT",
		"db.collection.name": "t",
		"db.query.text":      "INSERT INTO t (s) VALUES (?)",
		"server.address":     "db.example.com",
	}
	for _, a := range got.Attributes {
		if v, ok := want[a.Key]; ok && a.Value.AsString() == v {
			delete(want, a.Key)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing %v in %v", want, got.Attributes)
	}
	noSentinel(t, exp.GetSpans(), sentinel)

	for _, e := range []error{
		fmt.Errorf("insert: %w", pgLikeError{}),
		errors.New("sql: converting argument $1 type: failed to encode args[0]: unable to encode " + sentinel),
	} {
		exp.Reset()
		_, span := StartSpan(t.Context(), "s")
		EndSpan(span, e)
		failed := exp.GetSpans()[0]
		if failed.Status.Code != codes.Error {
			t.Errorf("%v: status = %v", e, failed.Status)
		}
		noSentinel(t, exp.GetSpans(), sentinel)
	}
}

// noSentinel fails if value appears anywhere a span carries text.
func noSentinel(t *testing.T, spans tracetest.SpanStubs, value string) {
	t.Helper()
	for _, s := range spans {
		attrs := s.Attributes
		for _, ev := range s.Events {
			attrs = append(attrs, ev.Attributes...)
		}
		for _, a := range attrs {
			if strings.Contains(a.Value.String(), value) {
				t.Errorf("span %q attribute %s carries %q", s.Name, a.Key, value)
			}
		}
		if strings.Contains(s.Name+s.Status.Description, value) {
			t.Errorf("span %q name or status carries %q", s.Name, value)
		}
	}
}
