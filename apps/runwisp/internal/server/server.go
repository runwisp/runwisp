// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package server is the daemon's HTTP side: the REST API, the SSE streams and the
// embedded web UI, over TCP and the local Unix socket. Its callers are not trusted:
// they can read and trigger, never change a task definition.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"log/slog"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/runwisp/runwisp/apps/runwisp/internal/basepath"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/inapp"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/auth"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

type Server struct {
	opts          Options // as given to New, without the secrets; nil callbacks replaced by no-ops
	router        *chi.Mux
	api           huma.API
	appEvents     *appEventLog
	auth          *auth.Service
	viewerFromEnv bool // read-only password was operator-supplied, so it is never disclosed
	// trustedProxies is replaced whole on a reload; read it through proxies().
	trustedProxies atomic.Pointer[proxySet]
	runService     *runService
	stats          *statsProvider
	// cronChangedLast is the set of edited crontabs last announced, touched only
	// by onSample.
	cronChangedLast []string
	// configStaleLast is the last staleness broadcast, so only a flip is sent.
	// Touched only by onSample, on one goroutine.
	configStaleLast bool
	metrics         *MetricsCollector
	streams         *streamLimiter
	logins          *loginThrottle
	// apiTokenFailures is shared by every route that accepts an API token, so
	// they all feed one lockout.
	apiTokenFailures *failureLimiter
	proxyWarn        sync.Once // resolveClientIP's once-only untrusted-proxy warning
	httpServer       *http.Server
	unixServer       *http.Server
	metricsServer    *http.Server
	basePath         string
	// scheme only advertises the base URL in the OpenAPI document.
	scheme string
	// ready closes once every listener is bound, so readiness probes don't race a
	// slow boot.
	ready     chan struct{}
	readyOnce sync.Once
	// shutdownCtx ends SSE handlers (via withShutdown), whose request contexts
	// http.Server.Shutdown never cancels.
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
}

type Options struct {
	DB              storage.RunRepository
	NotificationDB  storage.NotificationRepository // required: /api/notifications routes are always registered
	NotificationHub *inapp.Hub                     // optional; nil disables live notification events on /api/events/stream
	TaskManager     runtime.TaskRunner
	// Tasks is read on every /api/daemon request, so a reload or a lifted cron
	// hold shows at once.
	Tasks *runtime.TaskRegistry
	// Scheduler is nil in station mode; pause and resume then answer 409 and
	// tasks report no next run.
	Scheduler           *runtime.Scheduler
	Host                string // Bind address (default: 127.0.0.1)
	Port                int
	BasePath            string // Public URL prefix (RUNWISP_BASE_PATH); empty serves at /
	NoHTTP              bool   // Serve only the Unix socket: no TCP listener, so no Web UI or remote API (`daemon --no-http`)
	DataDir             string // Resolved data directory; disclosed via GET /api/daemon/identity (local only)
	ConfigPath          string // Resolved runwisp.toml path; disclosed via GET /api/daemon/identity (local only)
	AppConfig           bool   // The config comes from an app (`daemon --app`); ConfigPath only anchors it
	SocketPath          string // Unix socket path for local CLI/TUI; empty disables socket listener
	LogDir              string
	EventBus            *events.Bus
	Password            string                                // Authentication password (required even with NoAuth — keeps the cookie/launch-ticket machinery alive)
	PasswordEphemeral   bool                                  // True when the daemon minted Password in memory at boot (no RUNWISP_PASSWORD)
	ViewerPassword      string                                // Optional read-only password (RUNWISP_VIEWER_PASSWORD); sessions opened with it cannot change anything
	SessionKey          []byte                                // session-token HMAC key (auth.DeriveSessionKey, in-memory)
	NoAuth              bool                                  // RUNWISP_AUTH=off: serve all /api/* routes over TCP without CHAP or a session token
	AllowAgentReplies   bool                                  // RUNWISP_ALLOW=agent-replies: with NoAuth, let network clients reply to agent chats too
	AgentChats          AgentChats                            // Chats whose agent is working right now (optional; nil reports none)
	TrustedProxies      []string                              // [daemon] trusted_proxies as config resolved it (RUNWISP_TRUSTED_PROXIES applied)
	APITokens           []string                              // [daemon] api_tokens: static bearer tokens with operator rights
	ViewerAPITokens     []string                              // [daemon] viewer_api_tokens: static bearer tokens, read-only
	OnSignedInVisit     func(baseURL string)                  // Called with the validated base URL of each browser password sign-in (optional; never with NoAuth)
	DetectedExternalURL func() string                         // Per-request Web UI address learned from sign-ins, reported by /api/daemon when external_url is unset (optional)
	DaemonInfo          *model.DaemonInfo                     // Static identity/config info for /api/daemon
	ConfigStale         func() bool                           // Per-request staleness probe for /api/daemon (optional; nil reports never-stale)
	ConfigWarnings      func() []string                       // Per-request live-config warnings for /api/daemon (optional; nil reports none)
	CronChanged         func() []string                       // Crontabs changed on disk since the config was loaded, for /api/daemon and the bell (optional; nil reports none)
	UpdateStatus        func() (bool, string)                 // Per-request update-availability probe for /api/daemon (optional; nil reports never-available)
	TaskUsage           func() map[string]model.ResourceUsage // Live CPU/memory per task (optional; nil reports none)
	RunUsage            func() map[string]model.ResourceUsage // Live CPU/memory per running run, by run ID (optional; nil reports none)
	RunOutputLines      func() map[string]int64               // Lines printed so far per running run, by run ID (optional; nil reports none)
	DaemonLogBuffer     *DaemonLogBuffer                      // Ring buffer for daemon log streaming (optional)
	MetricsEnabled      bool                                  // When false, /metrics is not mounted anywhere
	MetricsListen       string                                // When non-empty, bind /metrics on a separate listener (e.g. "127.0.0.1:9478")
	TLSCert             string                                // PEM cert path; when set with TLSKey the main listener (never the socket or the metrics listener) serves HTTPS
	TLSKey              string                                // PEM key path; paired with TLSCert
	Reload              func() (model.ReloadResult, error)    // Reconciles the live task set against runwisp.toml; nil disables POST /api/daemon/reload
	Apps                http.Handler                          // Serves app connections (sdk units) on the Unix socket only; nil disables GET /api/local/app

	// UsageChunks reads a run's CPU and memory history, UsageHistory the
	// machine's. nil reports none.
	UsageChunks  func(ctx context.Context, runID string) ([]model.UsageChunk, error)
	UsageHistory func(ctx context.Context, since, until time.Time) (model.UsageHistory, error)
	RecordUsage  func(model.MetricsSample)
}

// withoutSecrets drops what the auth service keeps, so the server holds no second
// copy of a password, key or token.
func (o Options) withoutSecrets() Options {
	o.Password, o.ViewerPassword = "", ""
	o.SessionKey, o.APITokens, o.ViewerAPITokens = nil, nil, nil
	return o
}

func (o *Options) setNoopCallbacks() {
	if o.ConfigStale == nil {
		o.ConfigStale = neverStale
	}
	if o.RunUsage == nil {
		o.RunUsage = noUsage
	}
	if o.UsageChunks == nil {
		o.UsageChunks = noUsageChunks
	}
	if o.UsageHistory == nil {
		o.UsageHistory = noUsageHistory
	}
	if o.RunOutputLines == nil {
		o.RunOutputLines = noOutputLines
	}
	if o.AgentChats == nil {
		o.AgentChats = noAgentChats{}
	}
}

func neverStale() bool { return false }

func New(opts Options) (*Server, error) {
	if opts.Password == "" {
		return nil, errors.New("password must be provided to start the web server")
	}

	trustedProxies, err := parseTrustedProxies(opts.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("parse trusted proxies: %w", err)
	}
	basePath, err := basepath.Normalize(opts.BasePath)
	if err != nil {
		return nil, fmt.Errorf("RUNWISP_BASE_PATH: %w", err)
	}
	opts.BasePath = basePath

	router := chi.NewRouter()

	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())

	s := &Server{
		opts:           opts.withoutSecrets(),
		router:         router,
		shutdownCtx:    shutdownCtx,
		shutdownCancel: shutdownCancel,
		scheme:         schemeFor(opts.TLSCert, opts.TLSKey),
		basePath:       basePath,
		viewerFromEnv:  opts.ViewerPassword != "",
		ready:          make(chan struct{}),
	}
	s.opts.setNoopCallbacks()
	s.trustedProxies.Store(&trustedProxies)

	s.auth, err = auth.NewService(opts.Password, opts.SessionKey, func(r *http.Request) bool {
		return isFromTrustedProxy(r, s.proxies())
	})
	if err != nil {
		return nil, fmt.Errorf("init auth service: %w", err)
	}
	s.auth.SetBasePath(basePath)
	s.auth.SetViewerPassword(opts.ViewerPassword)
	s.auth.SetAPITokens(opts.APITokens, opts.ViewerAPITokens)

	s.appEvents = newAppEventLog(time.Now)
	// Exactly the forwarded types, not SubscribeAll, which keeps the hot log
	// events off this path.
	for _, t := range []events.EventType{
		events.EventRunCreated, events.EventRunStarted, events.EventRunCompleted,
		events.EventRunFailed, events.EventRunUpdated, events.EventRunDeleted,
		events.EventSystemSample, events.EventConfigStale, events.EventTasksChanged,
	} {
		opts.EventBus.Subscribe(t, s.appEvents.ingest)
	}

	s.runService = newRunService(opts.DB, opts.TaskManager, opts.Tasks, opts.Scheduler, opts.EventBus)
	if opts.TaskUsage != nil {
		s.runService.taskUsage = opts.TaskUsage
	}
	s.stats = newStatsProvider(opts.DaemonInfo, time.Now())
	s.metrics = NewMetricsCollector(120) // ~10 min at 5s intervals; sampling starts in Start()
	s.metrics.record = opts.RecordUsage
	s.stats.latest = s.metrics.Latest
	s.streams = newStreamLimiter(maxConcurrentStreams, maxStreamsPerIP)
	s.logins = newLoginThrottle(time.Now)
	s.apiTokenFailures = newFailureLimiter("API token")
	if err := s.setupRoutes(); err != nil {
		return nil, fmt.Errorf("setup routes: %w", err)
	}
	return s, nil
}

func (srv *Server) Start() error {
	// So the first tick doesn't send a flip; clients read the initial value from
	// GET /api/daemon.
	srv.configStaleLast = srv.opts.ConfigStale()
	srv.metrics.onSample = srv.broadcastSample

	// Here rather than in New, so a Server built for a test starts no goroutine.
	srv.metrics.Start(5 * time.Second)

	host := srv.opts.Host
	if host == "" {
		host = "127.0.0.1"
	}
	srv.httpServer = newHTTPServer(srv.router, fmt.Sprintf("%s:%d", host, srv.opts.Port))

	unixErrCh, err := srv.startUnixListener()
	if err != nil {
		return err
	}
	metricsErrCh, err := srv.startMetricsListener()
	if err != nil {
		return err
	}

	// Bind explicitly, so readiness is signalled only once every listener is
	// bound. A bind failure returns here and never signals it.
	var tcpLn net.Listener
	if !srv.opts.NoHTTP {
		tcpLn, err = net.Listen("tcp", srv.httpServer.Addr)
		if err != nil {
			return fmt.Errorf("listen tcp %s: %w", srv.httpServer.Addr, err)
		}
	}
	srv.signalReady()

	if tcpLn != nil {
		if err := srv.serveMain(tcpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	if err := <-unixErrCh; err != nil {
		return err
	}
	return <-metricsErrCh
}

// Ready closes once all listeners are bound. It stays open on a bind failure,
// which Start returns.
func (srv *Server) Ready() <-chan struct{} {
	return srv.ready
}

func (srv *Server) signalReady() {
	srv.readyOnce.Do(func() { close(srv.ready) })
}

// serveMain switches to TLS when a certificate is configured. Plain HTTP on this
// port is then redirected (see sniffListener). The Unix and metrics listeners stay
// on plain HTTP.
func (srv *Server) serveMain(ln net.Listener) error {
	if srv.opts.TLSCert == "" || srv.opts.TLSKey == "" {
		return srv.httpServer.Serve(ln)
	}
	srv.httpServer.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return srv.httpServer.ServeTLS(newSniffListener(ln), srv.opts.TLSCert, srv.opts.TLSKey)
}

func schemeFor(certPath, keyPath string) string {
	if certPath != "" && keyPath != "" {
		return "https"
	}
	return "http"
}

// newHTTPServer sets the timeouts and header limits all our servers share.
func newHTTPServer(handler http.Handler, addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 16, // 64 KiB
	}
}

// startUnixListener serves the same routes on the Unix socket and tags every conn
// as local-trusted.
func (srv *Server) startUnixListener() (<-chan error, error) {
	unixLn, err := srv.openUnixListener()
	if err != nil {
		return nil, err
	}
	srv.unixServer = newHTTPServer(srv.router, "")
	srv.unixServer.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, localTrustedKey{}, true)
	}
	return serveAsync(srv.unixServer, unixLn), nil
}

// startMetricsListener binds the optional metrics_listen. The channel always
// delivers one value, nil when disabled or closed cleanly, so Start can drain it.
// It binds synchronously, so a taken port surfaces early.
func (srv *Server) startMetricsListener() (<-chan error, error) {
	if !srv.opts.MetricsEnabled || srv.opts.MetricsListen == "" {
		return closedNilErrCh(), nil
	}
	metricsLn, err := net.Listen("tcp", srv.opts.MetricsListen)
	if err != nil {
		return nil, fmt.Errorf("listen metrics %s: %w", srv.opts.MetricsListen, err)
	}
	metricsMux := http.NewServeMux()
	metricsMux.HandleFunc("/metrics", srv.handleOpenMetrics)
	srv.metricsServer = newHTTPServer(metricsMux, "")
	return serveAsync(srv.metricsServer, metricsLn), nil
}

// serveAsync's channel gets the serve error, or nil after a graceful shutdown.
func serveAsync(server *http.Server, ln net.Listener) <-chan error {
	errCh := make(chan error, 1)
	go func() {
		err := server.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()
	return errCh
}

// closedNilErrCh holds one nil, so callers need no check for a nil channel.
func closedNilErrCh() <-chan error {
	ch := make(chan error, 1)
	ch <- nil
	return ch
}

// openUnixListener binds the socket at 0600, after removing a stale file no daemon
// answers on.
func (srv *Server) openUnixListener() (net.Listener, error) {
	if srv.opts.SocketPath == "" {
		return nil, errors.New("socket path required")
	}

	if err := removeStaleSocket(srv.opts.SocketPath); err != nil {
		return nil, fmt.Errorf("remove stale socket %s: %w", srv.opts.SocketPath, err)
	}

	ln, err := net.Listen("unix", srv.opts.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", srv.opts.SocketPath, err)
	}
	if err := os.Chmod(srv.opts.SocketPath, 0600); err != nil {
		// Some bind mounts (Docker Desktop, network filesystems) refuse chmod on a
		// socket. The 0700 data dir and the peer UID check still guard it, so only
		// warn. Other errors, such as EPERM, stay fatal.
		if isUnsupportedChmod(err) {
			slog.Warn("could not chmod control socket; relying on data-dir perms + PEERCRED",
				"path", srv.opts.SocketPath, "err", err)
		} else {
			ln.Close()
			_ = os.Remove(srv.opts.SocketPath)
			return nil, fmt.Errorf("chmod socket: %w", err)
		}
	}
	return &peercredListener{Listener: ln, selfUID: uint32(os.Getuid())}, nil
}

// isUnsupportedChmod checks both ENOTSUP and EOPNOTSUPP, which differ on some
// BSDs.
func isUnsupportedChmod(err error) bool {
	return errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENOTSUP) ||
		errors.Is(err, syscall.EOPNOTSUPP)
}

// removeStaleSocket leaves the file when another daemon answers on it; the
// following net.Listen then fails with EADDRINUSE, the right error.
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	// A symlink or another kind of file means misuse or an attack, so never
	// remove it.
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing to remove", path)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket; refusing to remove", path)
	}
	conn, dialErr := net.DialTimeout("unix", path, 100*time.Millisecond)
	if dialErr == nil {
		conn.Close()
		return fmt.Errorf("another process is already listening on %s — a RunWisp daemon may already be running on this data dir; stop it or use a different --data/--socket", path)
	}
	return os.Remove(path)
}

// withShutdown's context also ends when the server shuts down, so a long-lived
// stream doesn't have to wait for its client. The caller must defer the cancel
// func.
func (srv *Server) withShutdown(ctx context.Context) (context.Context, context.CancelFunc) {
	merged, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(srv.shutdownCtx, cancel)
	return merged, func() {
		stop()
		cancel()
	}
}

func (srv *Server) Shutdown(ctx context.Context) error {
	srv.metrics.Stop()

	// First, since http.Server.Shutdown never interrupts SSE handlers.
	srv.shutdownCancel()

	var wg sync.WaitGroup
	var tcpErr, unixErr, metricsErr error

	if srv.httpServer != nil {
		wg.Go(func() { tcpErr = srv.httpServer.Shutdown(ctx) })
	}
	if srv.unixServer != nil {
		wg.Go(func() { unixErr = srv.unixServer.Shutdown(ctx) })
	}
	if srv.metricsServer != nil {
		wg.Go(func() { metricsErr = srv.metricsServer.Shutdown(ctx) })
	}
	wg.Wait()

	if srv.opts.SocketPath != "" {
		if err := os.Remove(srv.opts.SocketPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("Failed to remove socket file on shutdown", "path", srv.opts.SocketPath, "err", err)
		}
	}

	if tcpErr != nil {
		return tcpErr
	}
	if unixErr != nil {
		return unixErr
	}
	return metricsErr
}

func (srv *Server) API() huma.API {
	return srv.api
}
