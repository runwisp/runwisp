// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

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
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/inapp"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/auth"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// Server exposes the HTTP API and serves the UI.
type Server struct {
	router      *chi.Mux
	api         huma.API
	db          storage.RunRepository
	notifyRepo  storage.NotificationRepository
	notifyHub   *inapp.Hub
	taskManager runtime.TaskRunner
	scheduler   *runtime.Scheduler
	// tasks is the live task set, read per /api/daemon request so derived state that
	// changes while the daemon runs — a cron hold releasing itself, a reload adding
	// or removing tasks — is reported as it is now, not as it was at boot.
	tasks      *runtime.TaskRegistry
	host       string
	port       int
	dataDir    string
	configPath string
	appConfig  bool
	logDir     string
	eventBus   *events.Bus
	// appEvents is the single bus consumer behind the /api/events/stream SSE feed. It
	// assigns each event a monotonic id and retains a replay ring so a
	// reconnecting client resumes from Last-Event-ID without losing events.
	appEvents         *appEventLog
	auth              *auth.Service
	passwordEphemeral bool
	viewerFromEnv     bool // read-only password was operator-supplied, so it is never disclosed
	noAuth            bool
	onSignedInVisit   func(baseURL string)
	detectedURL       func() string
	// trustedProxies is swapped whole by SetTrustedProxies on a config reload;
	// readers go through proxies().
	trustedProxies  atomic.Pointer[proxySet]
	daemonLogBuffer *DaemonLogBuffer
	runService      *runService
	stats           *statsProvider
	configStale     func() bool
	configWarnings  func() []string
	// cronChanged names the crontabs edited since the config was loaded; nil
	// reports none. cronChangedLast is the set last announced in the bell,
	// touched only by the metrics onSample callback like configStaleLast.
	cronChanged     func() []string
	cronChangedLast []string
	// updateStatus reports (available, latestVersion) from the background update
	// checker. nil (station mode, or check disabled) reports never-available.
	updateStatus func() (bool, string)
	// runUsage reports live CPU/memory per running run.
	runUsage func() map[string]model.ResourceUsage
	// usageChunks reads a run's CPU/memory history.
	usageChunks func(ctx context.Context, runID string) ([]model.UsageChunk, error)
	// usageHistory reads the machine's CPU/memory history.
	usageHistory func(ctx context.Context, since, until time.Time) (model.UsageHistory, error)
	// runOutputLines reports how many lines each running run has printed.
	runOutputLines func() map[string]int64
	// configStaleLast tracks the last staleness value broadcast over the event
	// bus so the collector goroutine only emits an EventConfigStale when it
	// flips. Touched solely by the metrics onSample callback (single goroutine).
	configStaleLast bool
	metrics         *MetricsCollector
	streams         *streamLimiter
	logins          *loginThrottle
	// apiTokenFailures counts wrong API tokens per client IP, shared by every
	// route that accepts one so they all feed and honour one lockout.
	apiTokenFailures *failureLimiter
	proxyWarn        sync.Once // resolveClientIP's once-only untrusted-proxy warning
	httpServer       *http.Server
	unixServer       *http.Server
	metricsServer    *http.Server
	socketPath       string
	// tlsCert/tlsKey, when both set, switch the main TCP listener to HTTPS via
	// ServeTLS. Empty keeps the listener on plain HTTP. The Unix socket and the
	// metrics listener are never wrapped (local-only / loopback-scrape).
	tlsCert string
	tlsKey  string
	// scheme is "https" when tlsCert/tlsKey are set, else "http". It is only
	// used to advertise the right base URL in the OpenAPI document.
	scheme string
	// ready is closed once every listener (TCP + Unix [+ metrics]) is bound and
	// about to serve, so readiness probes don't race the bind on a slow boot.
	ready          chan struct{}
	readyOnce      sync.Once
	metricsEnabled bool
	metricsListen  string
	// noHTTP skips the TCP listener; the daemon serves only the Unix socket.
	noHTTP bool
	// reload re-reads runwisp.toml and reconciles the live task set. nil
	// outside standalone mode (station mode has no local scheduler to reconcile),
	// in which case POST /api/daemon/reload reports the operation is unavailable.
	reload func() (model.ReloadResult, error)
	apps   http.Handler
	// shutdownCtx is cancelled by Shutdown so SSE handlers (via withShutdown)
	// exit; http.Server.Shutdown never cancels a handler's request context.
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
}

type Options struct {
	DB              storage.RunRepository
	NotificationDB  storage.NotificationRepository // required: /api/notifications routes are always registered
	NotificationHub *inapp.Hub                     // optional; nil disables live notification events on /api/events/stream
	TaskManager     runtime.TaskRunner
	Tasks           *runtime.TaskRegistry
	// Scheduler is nil when scheduling is inactive (station mode); pause and
	// resume then answer 409 and tasks report no next run.
	Scheduler           *runtime.Scheduler
	Host                string // Bind address (default: 127.0.0.1)
	Port                int
	NoHTTP              bool   // Serve only the Unix socket: no TCP listener, so no Web UI or remote API (`daemon --no-http`)
	DataDir             string // Resolved data directory; disclosed via GET /api/daemon/identity (local only)
	ConfigPath          string // Resolved runwisp.toml path; disclosed via GET /api/daemon/identity (local only)
	AppConfig           bool   // The config comes from an app (`daemon --app`); ConfigPath only anchors it
	SocketPath          string // Unix socket path for local CLI/TUI; empty disables socket listener
	LogDir              string
	EventBus            *events.Bus
	Password            string                                                                        // Authentication password (required even with NoAuth — keeps the cookie/launch-ticket machinery alive)
	PasswordEphemeral   bool                                                                          // True when the daemon minted Password in memory at boot (no RUNWISP_PASSWORD)
	ViewerPassword      string                                                                        // Optional read-only password (RUNWISP_VIEWER_PASSWORD); sessions opened with it cannot change anything
	SessionKey          []byte                                                                        // session-token HMAC key (auth.DeriveSessionKey, in-memory)
	NoAuth              bool                                                                          // RUNWISP_AUTH=off: serve all /api/* routes over TCP without CHAP or a session token
	TrustedProxies      []string                                                                      // [daemon] trusted_proxies as config resolved it (RUNWISP_TRUSTED_PROXIES applied)
	APITokens           []string                                                                      // [daemon] api_tokens: static bearer tokens with operator rights
	ViewerAPITokens     []string                                                                      // [daemon] viewer_api_tokens: static bearer tokens, read-only
	OnSignedInVisit     func(baseURL string)                                                          // Called with the validated base URL of each browser password sign-in (optional; never with NoAuth)
	DetectedExternalURL func() string                                                                 // Per-request Web UI address learned from sign-ins, reported by /api/daemon when external_url is unset (optional)
	DaemonInfo          *model.DaemonInfo                                                             // Static identity/config info for /api/daemon
	ConfigStale         func() bool                                                                   // Per-request staleness probe for /api/daemon (optional; nil reports never-stale)
	ConfigWarnings      func() []string                                                               // Per-request live-config warnings for /api/daemon (optional; nil reports none)
	CronChanged         func() []string                                                               // Crontabs changed on disk since the config was loaded, for /api/daemon and the bell (optional; nil reports none)
	UpdateStatus        func() (bool, string)                                                         // Per-request update-availability probe for /api/daemon (optional; nil reports never-available)
	TaskUsage           func() map[string]model.ResourceUsage                                         // Live CPU/memory per task (optional; nil reports none)
	RunUsage            func() map[string]model.ResourceUsage                                         // Live CPU/memory per running run, by run ID (optional; nil reports none)
	UsageChunks         func(ctx context.Context, runID string) ([]model.UsageChunk, error)           // CPU/memory history of a run, empty when it has none (optional)
	UsageHistory        func(ctx context.Context, since, until time.Time) (model.UsageHistory, error) // the machine's CPU/memory history (optional; nil reports none)
	RecordUsage         func(model.MetricsSample)                                                     // gets every metrics sample, for the machine history (optional)
	RunOutputLines      func() map[string]int64                                                       // Lines printed so far per running run, by run ID (optional; nil reports none)
	DaemonLogBuffer     *DaemonLogBuffer                                                              // Ring buffer for daemon log streaming (optional)
	MetricsEnabled      bool                                                                          // When false, /metrics is not mounted anywhere
	MetricsListen       string                                                                        // When non-empty, bind /metrics on a separate listener (e.g. "127.0.0.1:9478")
	TLSCert             string                                                                        // PEM cert path; when set with TLSKey the main listener serves HTTPS
	TLSKey              string                                                                        // PEM key path; paired with TLSCert
	Reload              func() (model.ReloadResult, error)                                            // Reconciles the live task set against runwisp.toml; nil disables POST /api/daemon/reload
	Apps                http.Handler                                                                  // Serves app connections (sdk units) on the Unix socket only; nil disables GET /api/local/app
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

	router := chi.NewRouter()

	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())

	s := &Server{
		router:            router,
		shutdownCtx:       shutdownCtx,
		shutdownCancel:    shutdownCancel,
		db:                opts.DB,
		notifyRepo:        opts.NotificationDB,
		notifyHub:         opts.NotificationHub,
		taskManager:       opts.TaskManager,
		scheduler:         opts.Scheduler,
		tasks:             opts.Tasks,
		host:              opts.Host,
		port:              opts.Port,
		dataDir:           opts.DataDir,
		configPath:        opts.ConfigPath,
		appConfig:         opts.AppConfig,
		socketPath:        opts.SocketPath,
		tlsCert:           opts.TLSCert,
		tlsKey:            opts.TLSKey,
		scheme:            schemeFor(opts.TLSCert, opts.TLSKey),
		logDir:            opts.LogDir,
		eventBus:          opts.EventBus,
		passwordEphemeral: opts.PasswordEphemeral,
		viewerFromEnv:     opts.ViewerPassword != "",
		noAuth:            opts.NoAuth,
		onSignedInVisit:   opts.OnSignedInVisit,
		detectedURL:       opts.DetectedExternalURL,
		metricsEnabled:    opts.MetricsEnabled,
		metricsListen:     opts.MetricsListen,
		noHTTP:            opts.NoHTTP,
		reload:            opts.Reload,
		apps:              opts.Apps,
		ready:             make(chan struct{}),
	}
	s.trustedProxies.Store(&trustedProxies)

	s.auth, err = auth.NewService(opts.Password, opts.SessionKey, func(r *http.Request) bool {
		return isFromTrustedProxy(r, s.proxies())
	})
	if err != nil {
		return nil, fmt.Errorf("init auth service: %w", err)
	}
	s.auth.SetViewerPassword(opts.ViewerPassword)
	s.auth.SetAPITokens(opts.APITokens, opts.ViewerAPITokens)

	s.appEvents = newAppEventLog(time.Now)
	// Single consumer for the app-event SSE stream: subscribe to exactly the
	// forwarded types (not SubscribeAll, so hot log.line/log.region events
	// never touch this path). Permanent for the daemon's lifetime.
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
	s.configStale = opts.ConfigStale
	if s.configStale == nil {
		s.configStale = neverStale
	}
	s.configWarnings = opts.ConfigWarnings
	s.cronChanged = opts.CronChanged
	s.updateStatus = opts.UpdateStatus
	s.runUsage = opts.RunUsage
	if s.runUsage == nil {
		s.runUsage = noUsage
	}
	s.usageChunks = opts.UsageChunks
	if s.usageChunks == nil {
		s.usageChunks = noUsageChunks
	}
	s.usageHistory = opts.UsageHistory
	if s.usageHistory == nil {
		s.usageHistory = noUsageHistory
	}
	s.runOutputLines = opts.RunOutputLines
	if s.runOutputLines == nil {
		s.runOutputLines = noOutputLines
	}
	s.metrics = NewMetricsCollector(32) // ~2.5 min at 5s intervals; sampling starts in Start()
	s.metrics.record = opts.RecordUsage
	s.stats.latest = s.metrics.Latest
	s.daemonLogBuffer = opts.DaemonLogBuffer
	s.streams = newStreamLimiter(maxConcurrentStreams, maxStreamsPerIP)
	s.logins = newLoginThrottle(time.Now)
	s.apiTokenFailures = newFailureLimiter("API token")
	if err := s.setupRoutes(); err != nil {
		return nil, fmt.Errorf("setup routes: %w", err)
	}
	return s, nil
}

func (srv *Server) Start() error {
	// Seed the staleness baseline from the current value so the first sample
	// tick doesn't emit a spurious flip; clients get the initial value from the
	// one-shot GET /api/daemon.
	srv.configStaleLast = srv.configStale()
	srv.metrics.onSample = srv.broadcastSample

	// Begin sampling here rather than in New so construction stays pure — a
	// Server built for a unit test that never calls Start spawns no goroutine.
	srv.metrics.Start(5 * time.Second)

	host := srv.host
	if host == "" {
		host = "127.0.0.1"
	}
	srv.httpServer = newHTTPServer(srv.router, fmt.Sprintf("%s:%d", host, srv.port))

	unixErrCh, err := srv.startUnixListener()
	if err != nil {
		return err
	}
	metricsErrCh, err := srv.startMetricsListener()
	if err != nil {
		return err
	}

	// Bind the TCP listener explicitly (rather than ListenAndServe) so we can
	// signal readiness only once every listener is actually bound — the Unix
	// socket above is already serving by now. A bind failure returns here and
	// flows to the caller; readiness is never signalled, so probes fall through
	// to the fatal path instead of waiting out their timeout.
	var tcpLn net.Listener
	if !srv.noHTTP {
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

// Ready returns a channel that is closed once all listeners are bound and the
// server is about to serve. It never sends, only closes — safe to select on
// from multiple goroutines. On a bind failure it stays open (the caller's
// Start returns the error instead).
func (srv *Server) Ready() <-chan struct{} {
	return srv.ready
}

// signalReady closes the readiness channel exactly once.
func (srv *Server) signalReady() {
	srv.readyOnce.Do(func() { close(srv.ready) })
}

// serveMain serves the primary listener, switching to TLS when a cert/key pair
// is configured. ServeTLS sets up the *tls.Config from the files itself; we
// only pin the minimum protocol version. Plain-HTTP requests on this port are
// redirected to https (see sniffListener). The Unix and metrics listeners stay
// on plain HTTP regardless — they are local-only / loopback-scrape surfaces.
func (srv *Server) serveMain(ln net.Listener) error {
	if srv.tlsCert == "" || srv.tlsKey == "" {
		return srv.httpServer.Serve(ln)
	}
	srv.httpServer.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	return srv.httpServer.ServeTLS(newSniffListener(ln), srv.tlsCert, srv.tlsKey)
}

// schemeFor reports the advertised URL scheme for a cert/key configuration:
// "https" when both are set, "http" otherwise.
func schemeFor(certPath, keyPath string) string {
	if certPath != "" && keyPath != "" {
		return "https"
	}
	return "http"
}

// newHTTPServer builds the primary HTTP server with the timeouts and header
// limits that all in-process http.Servers share.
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

// startUnixListener binds the Unix socket and serves the chi mux on it,
// tagging every accepted conn as local-trusted via ConnContext so
// authOrLocalTrusted can short-circuit.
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

// startMetricsListener optionally binds a dedicated /metrics listener. The
// returned channel always delivers exactly one value — nil when metrics are
// disabled or the listener shuts down cleanly — so Start() can drain it
// unconditionally. Binding is synchronous so port-in-use or permission errors
// surface before httpServer starts blocking.
func (srv *Server) startMetricsListener() (<-chan error, error) {
	if !srv.metricsEnabled || srv.metricsListen == "" {
		return closedNilErrCh(), nil
	}
	metricsLn, err := net.Listen("tcp", srv.metricsListen)
	if err != nil {
		return nil, fmt.Errorf("listen metrics %s: %w", srv.metricsListen, err)
	}
	metricsMux := http.NewServeMux()
	metricsMux.HandleFunc("/metrics", srv.handleOpenMetrics)
	srv.metricsServer = newHTTPServer(metricsMux, "")
	return serveAsync(srv.metricsServer, metricsLn), nil
}

// serveAsync runs server.Serve(ln) in a goroutine and returns a buffered
// channel that receives the serve error, or nil for the expected
// ErrServerClosed graceful-shutdown signal.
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

// closedNilErrCh returns a buffered channel pre-loaded with a nil error so
// callers can drain it without a nil-channel guard.
func closedNilErrCh() <-chan error {
	ch := make(chan error, 1)
	ch <- nil
	return ch
}

// openUnixListener binds a Unix domain socket at srv.socketPath. A stale socket
// file from a previous (crashed) daemon is removed if no peer answers it. The
// socket is chmod'd to 0600 immediately after binding; PEERCRED is then the
// belt to that suspender.
func (srv *Server) openUnixListener() (net.Listener, error) {
	if srv.socketPath == "" {
		return nil, errors.New("socket path required")
	}

	if err := removeStaleSocket(srv.socketPath); err != nil {
		return nil, fmt.Errorf("remove stale socket %s: %w", srv.socketPath, err)
	}

	ln, err := net.Listen("unix", srv.socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", srv.socketPath, err)
	}
	if err := os.Chmod(srv.socketPath, 0600); err != nil {
		// Some bind-mounted filesystems (Docker Desktop's osxfs/virtiofs, some
		// network FS) let us bind the socket but reject chmod on it with
		// EINVAL/ENOTSUP. The chmod is belt-and-suspenders — the socket already
		// lives in a 0700 data dir and every accept verifies peer UID via
		// PEERCRED — so downgrade those to a warning and keep serving. Other
		// errors (e.g. EPERM) still mean something is wrong and stay fatal.
		if isUnsupportedChmod(err) {
			slog.Warn("could not chmod control socket; relying on data-dir perms + PEERCRED",
				"path", srv.socketPath, "err", err)
		} else {
			ln.Close()
			_ = os.Remove(srv.socketPath)
			return nil, fmt.Errorf("chmod socket: %w", err)
		}
	}
	return &peercredListener{Listener: ln, selfUID: uint32(os.Getuid())}, nil
}

// isUnsupportedChmod reports whether a chmod error means the filesystem simply
// doesn't support chmod-ing this socket (rather than a real permission fault),
// which is safe to tolerate. ENOTSUP and EOPNOTSUPP share a value on Linux but
// are distinct on some BSDs, so both are checked.
func isUnsupportedChmod(err error) bool {
	return errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENOTSUP) ||
		errors.Is(err, syscall.EOPNOTSUPP)
}

// removeStaleSocket unlinks an existing socket file iff no peer accepts on
// it. A live peer means another daemon owns the data dir; the caller will see
// EADDRINUSE on the subsequent net.Listen, which is the right error.
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	// Refuse to follow a symlink or operate on a non-socket file — both are
	// signs of misuse (or attack) and removing them blindly would be unsafe.
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing to remove", path)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket; refusing to remove", path)
	}
	// Probe: if Dial succeeds, another live daemon owns this socket.
	conn, dialErr := net.DialTimeout("unix", path, 100*time.Millisecond)
	if dialErr == nil {
		conn.Close()
		return fmt.Errorf("another process is already listening on %s — a RunWisp daemon may already be running on this data dir; stop it or use a different --data/--socket", path)
	}
	return os.Remove(path)
}

// withShutdown returns a context derived from ctx that is also cancelled the
// moment the server starts shutting down, plus a cancel func the caller must
// defer to release resources. SSE handlers use this instead of the raw
// request context so Shutdown can end a long-lived stream immediately rather
// than waiting for the client to disconnect.
func (srv *Server) withShutdown(ctx context.Context) (context.Context, context.CancelFunc) {
	merged, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(srv.shutdownCtx, cancel)
	return merged, func() {
		stop()
		cancel()
	}
}

// Shutdown gracefully stops the HTTP server and metrics collector.
func (srv *Server) Shutdown(ctx context.Context) error {
	srv.metrics.Stop()

	// Cancel every context handed out by withShutdown first, so active SSE
	// handler goroutines (see appStreamHandler, sseDaemonLogHandler,
	// registerLogSSE) start exiting immediately instead of only reacting to
	// http.Server.Shutdown below, which by itself never interrupts them.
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

	if srv.socketPath != "" {
		if err := os.Remove(srv.socketPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("Failed to remove socket file on shutdown", "path", srv.socketPath, "err", err)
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
