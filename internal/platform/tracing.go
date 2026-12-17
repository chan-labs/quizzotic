// SPDX-License-Identifier: Apache-2.0

package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "github.com/chan-labs/quizzotic"

// tracingEnabled reports whether the standard OTEL_* environment asks for a
// trace exporter. With nothing set (or OTEL_SDK_DISABLED=true, or the
// exporter set to "none") tracing stays a no-op and no exporter is started.
func tracingEnabled() bool {
	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") {
		return false
	}
	if e := strings.TrimSpace(os.Getenv("OTEL_TRACES_EXPORTER")); e != "" {
		return !strings.EqualFold(e, "none")
	}
	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" ||
		os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
}

// SetupTracing installs a global tracer provider configured only by standard
// OTEL_* environment variables. When none request an exporter it installs
// nothing and returns a no-op shutdown. Call the returned function on exit to
// flush spans.
func SetupTracing(ctx context.Context) (shutdown func(context.Context) error, err error) {
	noop := func(context.Context) error { return nil }
	// Always install the W3C propagator, so an incoming or inherited span
	// context is injected into outbound requests even with no exporter.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{}))
	if !tracingEnabled() {
		return noop, nil
	}
	exp, err := autoexport.NewSpanExporter(ctx)
	if err != nil {
		return noop, err
	}
	res, err := sdkresource.New(ctx,
		// The default service name goes first so OTEL_SERVICE_NAME wins.
		sdkresource.WithAttributes(semconv.ServiceName("quizzotic")),
		sdkresource.WithFromEnv(),
		sdkresource.WithTelemetrySDK(),
	)
	if err != nil {
		return noop, err
	}
	// The sampler comes from OTEL_TRACES_SAMPLER via the SDK defaults.
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// StartSpan starts a child span of the span in ctx using the global tracer
// provider. Stores and IdP clients use it for their outbound calls; callers
// must End the span.
func StartSpan(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return otel.GetTracerProvider().Tracer(tracerName).Start(ctx, name,
		trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
}

// RecordError marks span as failed when err is non-nil. Database errors that
// can quote argument values are reduced first (see redactDBError).
func RecordError(span trace.Span, err error) {
	if err != nil {
		err = redactDBError(err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
}

// redactDBError replaces an error whose message can quote a query argument or
// a stored row value. A Postgres server error (such as invalid input syntax)
// is reduced to its SQLSTATE, a pgx argument encoding error to a fixed
// message, and a database/sql or database/sql/driver scan or convert error
// (which quotes the value it failed to convert) to another fixed message. A
// number or time parse error from a driver decoding a stored value also
// quotes it, so those are matched by type. (JSON decode errors on stored
// columns are wrapped at the read site; see DecodeStored.)
func redactDBError(err error) error {
	var pg interface{ SQLState() string } // *pgconn.PgError
	if errors.As(err, &pg) {
		return fmt.Errorf("database error (SQLSTATE %s)", pg.SQLState())
	}
	if strings.Contains(err.Error(), "failed to encode args[") {
		return errors.New("database error: argument encoding failed")
	}
	if isValueParseError(err) {
		return errors.New("database error: decoding a value failed")
	}
	if isScanError(err.Error()) {
		return errors.New("database error: scanning a row value failed")
	}
	return err
}

// isScanError reports whether msg is a database/sql scan or conversion
// failure, whose text can contain the stored value.
func isScanError(msg string) bool {
	for _, marker := range []string{
		"sql: Scan error on column",
		"converting driver.Value type",
		"unsupported Scan, storing driver.Value",
		"sql/driver: couldn't convert",
		// driver.Int32 and the default converter echo the offending value.
		"overflows int32",
		"can't be converted to int32",
		"converting to int32",
		// database/sql wraps an argument conversion failure this way.
		"sql: converting argument",
		// pgx stdlib and pgtype scan failures name the column and the cause.
		"convert field",
		"can't scan into dest",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// isValueParseError reports whether err wraps a parse error that quotes the
// text it failed to parse: strconv (numbers) or time.
func isValueParseError(err error) bool {
	var num *strconv.NumError
	var tm *time.ParseError
	return errors.As(err, &num) || errors.As(err, &tm)
}

// Tracing is middleware creating a server span per request. A nil tp uses the
// global provider (a no-op until SetupTracing installs one). Place it outside
// RequestID so log lines carry trace and span IDs.
func Tracing(tp trace.TracerProvider) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			provider := tp
			if provider == nil {
				provider = otel.GetTracerProvider()
			}
			ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
			ctx, span := provider.Tracer(tracerName).Start(ctx, r.Method,
				trace.WithSpanKind(trace.SpanKindServer),
				trace.WithAttributes(
					semconv.HTTPRequestMethodKey.String(r.Method),
					semconv.URLPath(r.URL.Path),
				))
			defer span.End()
			sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(sw, r.WithContext(ctx))
			span.SetAttributes(semconv.HTTPResponseStatusCode(sw.status))
			if sw.status >= 500 {
				span.SetStatus(codes.Error, http.StatusText(sw.status))
			}
		})
	}
}

// TraceRoute wraps a ServeMux (the innermost handler) so the server span is
// named after the matched route pattern once routing has happened. The mux
// records the pattern on the request it receives, which is why this wraps the
// mux itself rather than sitting in the middleware chain.
func TraceRoute(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r)
		if r.Pattern != "" {
			span := trace.SpanFromContext(r.Context())
			span.SetName(r.Pattern)
			span.SetAttributes(semconv.HTTPRoute(r.Pattern))
		}
	})
}
