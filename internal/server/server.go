// SPDX-License-Identifier: Apache-2.0

// Package server wires the HTTP service together: store, migrations, health
// probes, the API router, middleware and graceful shutdown.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/export"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/me"
	"github.com/chan-labs/quizzotic/internal/metrics"
	"github.com/chan-labs/quizzotic/internal/openapi"
	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/seed"
	"github.com/chan-labs/quizzotic/internal/seedrun"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/store/driver"
	"github.com/chan-labs/quizzotic/internal/tags"
	"github.com/chan-labs/quizzotic/internal/web"
)

// IdempotencySweepInterval is how often expired Idempotency-Key records are
// deleted. Records are ignored once expired, so this only bounds table size.
const IdempotencySweepInterval = time.Hour

// SessionSweepInterval is how often expired web sessions and login states
// are deleted. Both are refused once expired, so this only bounds table size
// and how long dead credentials are kept.
const SessionSweepInterval = time.Hour

// SnapshotInterval is how often the mastery snapshot scheduler checks whether
// a user's study day has turned over and needs its snapshot.
const SnapshotInterval = 5 * time.Minute

// ImageCollectionInterval is how often images that no problem has used for
// long enough are deleted. The graces are hours and days, so this need not be
// precise.
const ImageCollectionInterval = time.Hour

// ShutdownTimeout bounds how long in-flight requests get to finish.
const ShutdownTimeout = 15 * time.Second

// Connection limits of the HTTP server. There is deliberately no global write
// timeout: the MCP streamable-HTTP endpoint and /export may stream, so a
// handler that needs a write deadline sets its own with
// http.NewResponseController(w).SetWriteDeadline.
const (
	// ReadHeaderTimeout bounds reading the request line and headers.
	ReadHeaderTimeout = 10 * time.Second
	// ReadTimeout bounds reading the whole request, body included, so a
	// client cannot trickle a body indefinitely. Request bodies are capped in
	// size separately (platform.MaxBodyBytes).
	ReadTimeout = 30 * time.Second
	// IdleTimeout bounds how long an idle keep-alive connection is held.
	IdleTimeout = 120 * time.Second
	// MaxHeaderBytes caps the request line plus headers; larger requests get
	// 431 Request Header Fields Too Large.
	MaxHeaderBytes = 64 << 10
)

// Options tunes Run. The zero value is valid.
type Options struct {
	// Listener, when set, replaces listening on cfg.Server.Listen.
	Listener net.Listener
	// HTTPClient, when set, is used for calls to the identity provider.
	HTTPClient *http.Client
	// ReadTimeout, when positive, replaces the ReadTimeout constant (tests
	// use a short one).
	ReadTimeout time.Duration
	// SessionSweepInterval, when positive, replaces the SessionSweepInterval
	// constant (tests use a short one).
	SessionSweepInterval time.Duration
	// StillWriteTimeout, when positive, replaces the images package's time
	// limit for writing a GIF's still (tests use a short one).
	StillWriteTimeout time.Duration
	// ExportLimits, where positive, replaces the export package's time limits
	// (tests use short ones).
	ExportLimits export.Limits
	// ImageCollectionInterval, when positive, replaces the
	// ImageCollectionInterval constant, and ImageCollectionClock, when set,
	// the clock that decides which images are old enough (tests use both).
	ImageCollectionInterval time.Duration
	ImageCollectionClock    domain.Clock
	// SeedImageTimeout, when positive, replaces the time storage.seed may
	// spend uploading images (tests use a short one).
	SeedImageTimeout time.Duration
}

// Run serves until ctx is cancelled, then shuts down gracefully. It returns
// nil after a clean shutdown.
func Run(ctx context.Context, cfg *config.Config, logger *slog.Logger, opts Options) error {
	if err := cfg.ValidateForServe(); err != nil {
		return err
	}

	shutdownTracing, err := platform.SetupTracing(ctx)
	if err != nil {
		return fmt.Errorf("tracing: %w", err)
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
		defer cancel()
		if err := shutdownTracing(c); err != nil {
			logger.Warn("tracing shutdown", slog.String("error", err.Error()))
		}
	}()

	db, err := driver.Open(ctx, cfg.Storage.URL)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = db.Close() }()

	if cfg.Storage.AutoMigrate {
		applied, err := db.Migrate(ctx)
		if err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
		logger.Info("migrations checked", slog.Int("applied", len(applied)))
	}

	imageOpts, err := imageOptions(cfg.Images)
	if err != nil {
		return err
	}
	imageOpts.StillWriteTimeout = opts.StillWriteTimeout

	// storage.seed is keyed, so applying it on every start is safe.
	seedClock := domain.SystemClock{}
	skipped, err := seedrun.Startup{
		Specs: cfg.Storage.Seed,
		Images: images.NewService(db.Images(), store.ImagesTx(db), seedClock,
			domain.NewIDGenerator(seedClock), imageOpts),
		ImageTimeout: opts.SeedImageTimeout,
		Applied: func(spec string, r seed.Report) {
			logger.Info("seed applied", slog.String("source", spec),
				slog.Int("created", r.Tags.Created+r.Problems.Created+r.Quizzes.Created),
				slog.Int("updated", r.Tags.Updated+r.Problems.Updated+r.Quizzes.Updated))
		},
		Skipped: func(spec string, err error) {
			logger.Warn("seed pack skipped: its images cannot be uploaded; the next start tries again",
				slog.String("source", spec), slog.String("error", err.Error()))
		},
	}.Run(ctx, db)
	if err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	if skipped != nil {
		logger.Warn("seed skipped; run `quizzotic admin seed` or restart once it can pick an owner",
			slog.String("reason", skipped.Error()))
	}

	// The store is decided once, before any goroutine captures it: the sweeps,
	// the snapshotter and the handler all share st, and nothing reassigns it.
	// db stays the unwrapped store so the deferred Close reaches the driver.
	st := db
	var hopts []HandlerOption
	if cfg.Observability.MetricsEnabled {
		m := platform.NewMetrics()
		st = instrumentStore(db, m)
		hopts = append(hopts, WithMetrics(m))
	}

	// Expired idempotency records are ignored on read; the sweep reclaims them.
	sweepCtx, stopSweep := context.WithCancel(ctx)
	sweepDone := make(chan struct{})
	go func() {
		defer close(sweepDone)
		platform.SweepIdempotency(sweepCtx, st.Idempotency(), domain.SystemClock{}, IdempotencySweepInterval, logger)
	}()
	defer func() {
		stopSweep()
		<-sweepDone // finish before the deferred st.Close
	}()

	// Expired web sessions and login states are refused on read; this sweep
	// deletes them.
	sessionSweep := SessionSweepInterval
	if opts.SessionSweepInterval > 0 {
		sessionSweep = opts.SessionSweepInterval
	}
	sessCtx, stopSessSweep := context.WithCancel(ctx)
	sessDone := make(chan struct{})
	go func() {
		defer close(sessDone)
		auth.SweepSessions(sessCtx, st, domain.SystemClock{}, sessionSweep, logger)
	}()
	defer func() {
		stopSessSweep()
		<-sessDone // finish before the deferred st.Close
	}()

	// The daily mastery snapshots are written in-process: each pass ensures
	// every user has a snapshot for the study day they are in, so one lands
	// within SnapshotInterval of each user's rollover hour.
	snapCtx, stopSnap := context.WithCancel(ctx)
	snapDone := make(chan struct{})
	snapshotter := store.NewMastery(store.NewCards(cfg.Scheduling), domain.SystemClock{}).Snapshotter(st, logger)
	go func() {
		defer close(snapDone)
		snapshotter.Run(snapCtx, SnapshotInterval)
	}()
	defer func() {
		stopSnap()
		<-snapDone // finish before the deferred st.Close
	}()

	var provOpts []auth.Option
	if opts.HTTPClient != nil {
		provOpts = append(provOpts, auth.WithHTTPClient(opts.HTTPClient))
	}
	idp := auth.NewProvider(cfg.Auth.Issuers[0].Issuer, provOpts...)

	authOpts, err := authOptions(cfg, logger, st, idp, opts.HTTPClient)
	if err != nil {
		return err
	}
	hopts = append(hopts, authOpts...)
	hopts = append(hopts, WithScheduling(cfg.Scheduling))
	hopts = append(hopts, WithImages(imageOpts))
	hopts = append(hopts, WithExportLimits(opts.ExportLimits))

	// Unused images are collected in the background. Without a bucket the
	// collector does nothing, so rows and references stay.
	stopCollect := startImageCollection(ctx, st, imageOpts, logger, opts)
	defer stopCollect() // finishes before the deferred st.Close

	readTimeout := ReadTimeout
	if opts.ReadTimeout > 0 {
		readTimeout = opts.ReadTimeout
	}
	srv := &http.Server{
		Handler:           Handler(logger, st, idp, hopts...),
		ReadHeaderTimeout: min(ReadHeaderTimeout, readTimeout),
		ReadTimeout:       readTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		// In-flight requests must outlive the signal that starts shutdown.
		BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}

	ln := opts.Listener
	if ln == nil {
		ln, err = (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Server.Listen)
		if err != nil {
			return fmt.Errorf("listen: %w", err)
		}
	}
	logger.Info("listening", slog.String("addr", ln.Addr().String()))

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	logger.Info("stopped")
	return nil
}

// startImageCollection runs the image collector until ctx is done or the
// returned function is called, which waits for it.
func startImageCollection(ctx context.Context, st store.Store, o images.Options, logger *slog.Logger, opts Options) (stop func()) {
	interval := ImageCollectionInterval
	if opts.ImageCollectionInterval > 0 {
		interval = opts.ImageCollectionInterval
	}
	var clock domain.Clock = domain.SystemClock{}
	if opts.ImageCollectionClock != nil {
		clock = opts.ImageCollectionClock
	}
	collector := images.NewCollector(store.ImageCollection(st), o.Bucket, clock, logger)
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		collector.Run(ctx, interval)
	}()
	return func() {
		cancel()
		<-done
	}
}

// authOptions wires API and web authentication for the configured issuer:
// bearer tokens always, the session cookie when a web client is configured.
func authOptions(cfg *config.Config, logger *slog.Logger, st store.Store, idp *auth.Provider, httpClient *http.Client) ([]HandlerOption, error) {
	// v1 validates exactly one issuer (config.Validate), so Issuers[0] is it.
	issuer := cfg.Auth.Issuers[0]
	clock := domain.SystemClock{}
	ids := domain.NewIDGenerator(clock)
	authSvc := auth.NewService(store.AuthTx(st), clock, ids)

	// Bearer tokens: verified against the issuer, classified by client.
	clients, err := auth.NewClients(issuer.Clients)
	if err != nil {
		return nil, fmt.Errorf("auth clients: %w", err)
	}
	catalog, err := openapi.SpecScopes()
	if err != nil {
		return nil, fmt.Errorf("spec scopes: %w", err)
	}
	hopts := []HandlerOption{WithMCP(cfg.Server.PublicURL), WithTags(tags.NewService(store.NewMastery(store.NewCards(cfg.Scheduling), clock).TagsTx(st), clock, ids)), WithIdentity(me.NewService(authSvc, issuer.Issuer, cfg.Server.PublicURL, catalog)), WithAPIAuth(&auth.BearerAuthenticator{
		Verifier:  auth.NewVerifier(issuer.Issuer, idp),
		Audiences: issuer.Audiences,
		Resolver:  auth.NewResolver(clients, authSvc),
	})}

	if wc, ok := webClient(issuer); ok {
		svc := auth.NewLoginService(auth.LoginConfig{
			ClientID:     wc.ID,
			ClientSecret: wc.Secret,
			Scopes:       issuer.Scopes,
			PublicURL:    cfg.Server.PublicURL,
			SessionTTL:   cfg.Server.SessionTTL.Std(),
		}, st, idp, auth.NewVerifier(issuer.Issuer, idp), authSvc,
			clock, ids, httpClient)
		login := auth.NewLoginHandler(svc, logger)
		site, err := web.New(web.Config{Gate: login.RequireSessionOr(web.RedirectToLogin), Logger: logger})
		if err != nil {
			return nil, fmt.Errorf("web: %w", err)
		}
		hopts = append(hopts, WithWebLogin(login), WithWebsite(site), WithAPIAuth(auth.SessionAuthenticator{Login: login}))
	} else {
		logger.Warn("web login disabled: no human client with a secret under auth.issuers[0].clients")
	}
	return hopts, nil
}

// HandlerOption adds optional features to Handler.
type HandlerOption func(*handlerOptions)

type handlerOptions struct {
	web     *auth.LoginHandler
	images  images.Options
	export  export.Limits
	me      *me.Service
	tags    *tags.Service
	site    *web.Web
	auth    []auth.Authenticator
	metrics *platform.Metrics
	cards   *store.Cards
	mcp     bool
	mcpURL  string
	// extra operations and routes registered beside the spec's; set only by
	// tests, through the same router and guard as production routes.
	extraOps      []openapi.Operation
	extraRegister func(*platform.Router)
}

// tagsResolver is the tags service as a metrics.TagResolver, or a true nil
// interface when tags are not enabled.
func (o *handlerOptions) tagsResolver() metrics.TagResolver {
	if o.tags == nil {
		return nil
	}
	return o.tags
}

// WithIdentity enables GET /me and the protected-resource metadata. Without
// it both answer 404.
func WithIdentity(s *me.Service) HandlerOption {
	return func(o *handlerOptions) { o.me = s }
}

// WithTags enables the tag endpoints. Without it they answer 404.
func WithTags(s *tags.Service) HandlerOption {
	return func(o *handlerOptions) { o.tags = s }
}

// WithMetrics observes every request with m and serves GET /metrics from it.
func WithMetrics(m *platform.Metrics) HandlerOption {
	return func(o *handlerOptions) { o.metrics = m }
}

// WithScheduling sets the scheduling configuration of the card projection:
// default desired retention and learning steps. Without it the built-in
// configuration defaults are used.
func WithScheduling(c config.Scheduling) HandlerOption {
	return func(o *handlerOptions) { cards := store.NewCards(c); o.cards = &cards }
}

// WithAPIAuth adds an authenticator for the API, tried after those already
// added (see auth.Chain). With none, every scoped operation answers 401.
func WithAPIAuth(a auth.Authenticator) HandlerOption {
	return func(o *handlerOptions) { o.auth = append(o.auth, a) }
}

// NewAPIRouter returns the API router with every feature registered and the
// scope guard installed, so each request is authorized against the spec
// operation of the pattern the router matched. Features are registered with no
// services, which is enough to list and authorize routes. It panics if the
// embedded spec cannot be parsed (a build-time invariant covered by tests).
func NewAPIRouter(a auth.Authenticator) (*platform.Router, *auth.ScopeGuard) {
	return newAPIRouter(a, &wiring{ho: &handlerOptions{}, clock: domain.SystemClock{}})
}

// newAPIRouter registers openapi's own routes and then every feature's routes
// from w, behind the scope guard.
func newAPIRouter(a auth.Authenticator, w *wiring, gopts ...auth.GuardOption) (*platform.Router, *auth.ScopeGuard) {
	ops, err := openapi.SpecOperations()
	if err != nil {
		panic("server: embedded OpenAPI spec: " + err.Error())
	}
	guard := auth.NewScopeGuard(a, append(ops, w.ho.extraOps...), gopts...)
	rt := platform.NewRouter()
	rt.SetAuthorizer(guard.Authorize)
	openapi.Register(rt)
	w.registerRoutes(rt)
	if w.ho.extraRegister != nil {
		w.ho.extraRegister(rt)
	}
	return rt, guard
}

// WithWebLogin mounts /auth/login, /auth/callback and /auth/logout.
func WithWebLogin(h *auth.LoginHandler) HandlerOption {
	return func(o *handlerOptions) { o.web = h }
}

// WithWebsite mounts the server-rendered website at the root.
func WithWebsite(w *web.Web) HandlerOption {
	return func(o *handlerOptions) { o.site = w }
}

// webClient picks the confidential human client used for browser login: the
// first human client that has a secret.
func webClient(is config.Issuer) (config.Client, bool) {
	for _, c := range is.Clients {
		if c.Kind == "human" && c.Secret != "" {
			return c, true
		}
	}
	return config.Client{}, false
}

// Handler builds Tracing(RequestID(Metrics(TraceRoute(mux)))) with the health probes
// at the root and the API router under /api/v1, whose authenticated requests
// pass through the Idempotency-Key middleware. Each feature registers its
// routes on the router here as it lands.
func Handler(logger *slog.Logger, st store.Store, idp *auth.Provider, opts ...HandlerOption) http.Handler {
	var ho handlerOptions
	for _, o := range opts {
		o(&ho)
	}
	health := platform.NewHealth(logger)
	health.AddCheck("jwks", idp.Ready)
	health.AddCheck("store", func(ctx context.Context) error {
		// A no-op transaction proves a connection can be acquired.
		return st.WithTx(ctx, func(store.Store) error { return nil })
	})

	clock := domain.SystemClock{}
	w := &wiring{ho: &ho, logger: logger, st: st, clock: clock}
	w.build()
	rt, _ := newAPIRouter(auth.Chain(ho.auth), w, auth.WithGuardLogger(logger))
	// After the scope guard has authenticated the request: replays are per user.
	rt.UseAfterAuth(platform.Idempotency(st.Idempotency(), clock, func(ctx context.Context) (domain.ID, bool) {
		p, ok := auth.PrincipalFrom(ctx)
		return p.UserID, ok
	}))

	mux := http.NewServeMux()
	health.Register(mux)
	rt.Mount(mux)
	w.registerRoot(mux)
	if ho.web != nil {
		ho.web.Register(mux)
	}
	if ho.site != nil {
		w.useSite(ho.site)
		ho.site.Register(mux)
	}

	if ho.metrics != nil {
		ho.metrics.Register(mux)
	}

	final := platform.Tracing(nil)(platform.RequestID(logger)(ho.metrics.Middleware(platform.TraceRoute(mux))))
	if ho.mcp {
		// Tool calls re-enter final, so they pass the same auth and scope checks.
		mh, err := mcpHandler(auth.Chain(ho.auth), ho.mcpURL, func() http.Handler { return final })
		if err != nil {
			panic("server: " + err.Error()) // only a malformed embedded spec fails
		}
		mux.Handle("/mcp", mh)
	}
	return final
}
