package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/idempotency"
	"github.com/jixoai/desk/go/internal/cu/macro"
	"github.com/jixoai/desk/go/internal/cu/profile"
	"github.com/jixoai/desk/go/internal/cu/remotestate"
	"github.com/jixoai/desk/go/internal/cu/secure"
	"github.com/jixoai/desk/go/internal/cu/uia"
)

// Config configures the CU service host.
type Config struct {
	StateDir     string
	ConfigDir    string
	Port         int
	Version      string
	Logger       *slog.Logger
	Now          func() time.Time
	ParentPipe   io.Reader
	AllowOrigins string

	// Desktop and Input default to the platform implementation. Tests inject
	// fakes so observe/act never touch a real desktop.
	Desktop      desktop.Provider
	Input        desktop.InputBackend
	InputMonitor desktop.InputMonitor
	// CDP configures the read-only browser semantic observer. It is lazy and
	// is only used when a Profile's observe chain explicitly contains "cdp".
	CDP cdp.Config
	// UIA configures the read-only Windows UI Automation observer. It is lazy
	// and is only used when a Profile's observe chain explicitly contains
	// "uia"; default, WeChat and unmatched Profiles never touch COM.
	UIA uia.Config
	// SemanticMemoryBudget bounds the aggregate semantic bytes retained by the
	// snapshot store. Defaults to 64 MiB and never drops below one snapshot cap.
	SemanticMemoryBudget int64
	// MaxObserveResponseBytes bounds the whole observe JSON response.
	MaxObserveResponseBytes int
	// DisableInputMonitor is used by tests and headless hosts.
	DisableInputMonitor bool
	// RemotePollInterval overrides how often the service notices a remote
	// viewer claim. Zero uses the default (100ms); negative disables polling
	// so tests can drive the transition explicitly.
	RemotePollInterval time.Duration
}

// Server is the desk-cu loopback service.
type Server struct {
	stateDir  string
	configDir string
	version   string
	now       func() time.Time
	logger    *slog.Logger

	profileStore *profile.FileStore
	profiles     *profile.Registry
	macros       *macro.Store
	auth         *auth.Store
	idem         *idempotency.Store
	events       *Hub
	limiter      *auth.Limiter
	allowOrigins map[string]bool

	desktop      desktop.Provider
	input        desktop.InputBackend
	inputMonitor desktop.InputMonitor
	cdp          *cdp.Provider
	uia          *uia.Provider
	snapshots    *snapshotStore
	frames       *frameStore
	ownership    *ownershipState
	actions      *actionRegistry
	unsubscribe  func()

	maxObserveResponseBytes int

	endpointPath string
	controlPath  string
	remote       *remotestate.Store

	remotePollInterval time.Duration
	remoteRefreshMu    sync.Mutex
	remoteMu           sync.Mutex
	remoteActive       bool
	remoteUnknown      bool
	// remoteAnnouncePending remembers a remote takeover transition that was
	// suppressed because a local takeover was latched; it is published once
	// resume clears the local latch.
	remoteAnnouncePending bool

	listener  net.Listener
	http      *http.Server
	port      int
	baseURL   string
	startedAt time.Time
	parent    io.Reader

	startMu sync.Mutex
	started bool
	done    chan struct{}
	served  chan error
	once    sync.Once

	bgMu     sync.Mutex
	bgClosed bool
	bg       sync.WaitGroup

	stateMu       sync.RWMutex
	stopped       bool
	stopEpoch     int
	resumeEpoch   int
	lastWindow    desktop.Window
	hasLastWindow bool
}

// New prepares directories, stores and the HTTP handler. It does not bind.
func New(cfg Config) (*Server, error) {
	stateDir := cfg.StateDir
	if stateDir == "" {
		resolved, err := cudirs.StateDir()
		if err != nil {
			return nil, fmt.Errorf("resolve state directory: %w", err)
		}
		stateDir = resolved
	}
	configDir := cfg.ConfigDir
	if configDir == "" {
		resolved, err := cudirs.ConfigDir()
		if err != nil {
			return nil, fmt.Errorf("resolve config directory: %w", err)
		}
		configDir = resolved
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	version := cfg.Version
	if version == "" {
		version = DefaultVersion
	}
	allowOrigins, err := parseOriginAllowlist(cfg.AllowOrigins)
	if err != nil {
		return nil, err
	}

	if err := secure.EnsurePrivateDir(cudirs.CUStateDir(stateDir)); err != nil {
		return nil, err
	}
	if err := secure.EnsurePrivateDir(cudirs.CUConfigDir(configDir)); err != nil {
		return nil, err
	}
	if err := secure.EnsurePrivateDir(cudirs.FramesDir(stateDir)); err != nil {
		return nil, err
	}
	if err := secure.EnsurePrivateDir(cudirs.MacrosDir(stateDir)); err != nil {
		return nil, err
	}

	profileStore := profile.NewFileStore(cudirs.ProfilePath(stateDir))
	registry, err := profile.NewRegistry(profileStore, now)
	if err != nil {
		return nil, fmt.Errorf("open profile store: %w", err)
	}
	cdpProvider, err := cdp.New(cfg.CDP)
	if err != nil {
		return nil, fmt.Errorf("configure CDP provider: %w", err)
	}
	uiaProvider, err := uia.New(cfg.UIA)
	if err != nil {
		return nil, fmt.Errorf("configure UIA provider: %w", err)
	}
	semanticBudget := cfg.SemanticMemoryBudget
	if semanticBudget <= 0 {
		semanticBudget = defaultSemanticMemoryBudget
	}
	if semanticBudget < cdp.DefaultMaxResponseBytes {
		// A single snapshot is allowed to reach the per-snapshot cap.
		semanticBudget = cdp.DefaultMaxResponseBytes
	}
	maxObserveResponseBytes := cfg.MaxObserveResponseBytes
	if maxObserveResponseBytes <= 0 {
		maxObserveResponseBytes = defaultObserveResponseBytes
	}
	remotePollInterval := cfg.RemotePollInterval
	if remotePollInterval == 0 {
		remotePollInterval = defaultRemotePollInterval
	}

	server := &Server{
		stateDir:     stateDir,
		configDir:    configDir,
		version:      version,
		now:          now,
		logger:       logger,
		profileStore: profileStore,
		profiles:     registry,
		macros:       macro.NewStore(cudirs.MacrosPath(stateDir), now),
		auth:         auth.Open(cudirs.AuthPath(configDir), now),
		idem:         idempotency.Open(cudirs.IdempotencyPath(stateDir), now),
		events:       NewHub(now),
		limiter:      auth.NewLimiter(),
		allowOrigins: allowOrigins,
		desktop:      cfg.Desktop,
		input:        cfg.Input,
		inputMonitor: cfg.InputMonitor,
		cdp:          cdpProvider,
		uia:          uiaProvider,
		snapshots:    newSnapshotStore(now, semanticBudget),
		frames:       newFrameStore(cudirs.FramesDir(stateDir), now),
		ownership:    newOwnershipState(),
		actions:      newActionRegistry(now),
		endpointPath: cudirs.EndpointPath(stateDir),
		controlPath:  cudirs.ControlPath(stateDir),
		remote:       remotestate.New(cudirs.RemoteOwnerPath(stateDir), now),

		remotePollInterval: remotePollInterval,

		parent: cfg.ParentPipe,
		port:   cfg.Port,
		done:   make(chan struct{}),
		served: make(chan error, 1),

		maxObserveResponseBytes: maxObserveResponseBytes,
	}
	if server.desktop == nil {
		server.desktop = desktop.NewProvider()
	}
	if server.input == nil {
		server.input = desktop.NewInput()
	}
	if validator, ok := server.input.(desktop.KeyValidator); ok {
		server.macros.WithKeyValidator(validator)
	}
	if server.inputMonitor == nil && !cfg.DisableInputMonitor {
		server.inputMonitor = desktop.NewInputMonitor()
	}

	control := ReadControl(server.controlPath)
	server.stopped = control.Stopped
	server.stopEpoch = control.Epoch
	server.resumeEpoch = control.ResumeEpoch
	if server.idem.Unavailable() {
		logger.Warn("idempotency store is unavailable; mutation requests will fail closed",
			"path", server.idem.Path())
	}

	registry.SetListener(func(event profile.ChangeEvent) {
		server.publishProfileChange(event)
	})

	server.http = &http.Server{
		Handler:           server,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return server, nil
}

// Registry exposes the profile registry for the CLI and tests.
func (s *Server) Registry() *profile.Registry { return s.profiles }

// Macros exposes the macro store for the CLI and tests.
func (s *Server) Macros() *macro.Store { return s.macros }

// AuthStore exposes the auth store for the CLI and tests.
func (s *Server) AuthStore() *auth.Store { return s.auth }

// Idempotency exposes the idempotency store for tests.
func (s *Server) Idempotency() *idempotency.Store { return s.idem }

// Events exposes the event hub for tests.
func (s *Server) Events() *Hub { return s.events }

// Port returns the bound loopback port.
func (s *Server) Port() int { return s.port }

// BaseURL returns the loopback base URL.
func (s *Server) BaseURL() string { return s.baseURL }

// EndpointPath returns the discovery file location.
func (s *Server) EndpointPath() string { return s.endpointPath }

// ControlPath returns the local control file location.
func (s *Server) ControlPath() string { return s.controlPath }

// Stopped reports the current AI stop gate.
func (s *Server) Stopped() bool {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.stopped
}

// StopEpoch returns the monotonically increasing stop epoch.
func (s *Server) StopEpoch() int {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.stopEpoch
}

// Start binds 127.0.0.1, writes endpoint.json and begins serving.
func (s *Server) Start() error {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.started {
		return errors.New("desk-cu: server already started")
	}
	if s.port < 0 || s.port > 65535 {
		return fmt.Errorf("desk-cu: invalid port %d", s.port)
	}

	s.startedAt = s.now().UTC().Truncate(time.Second)
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(s.port))
	if err != nil {
		return fmt.Errorf("desk-cu: listen on loopback: %w", err)
	}
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !address.IP.IsLoopback() {
		_ = listener.Close()
		return errors.New("desk-cu: refused to bind a non-loopback address")
	}
	s.listener = listener
	s.port = address.Port
	s.baseURL = "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(s.port))

	if err := WriteEndpoint(s.endpointPath, s.baseURL, os.Getpid(), s.startedAt); err != nil {
		_ = listener.Close()
		return fmt.Errorf("desk-cu: write endpoint file: %w", err)
	}

	s.started = true
	if s.inputMonitor != nil {
		unsubscribe, err := s.inputMonitor.Subscribe(s.handleUserInput)
		if err != nil {
			s.logger.Warn("input takeover monitor unavailable", "err", err)
		} else {
			s.unsubscribe = unsubscribe
		}
	}
	// Apply a claim left by a running bridge before serving: a restarted CU
	// service must not briefly believe it owns input.
	s.refreshRemote(false)
	go s.pollLoop()
	go s.serveLoop()
	s.watchParent()

	s.logger.Info("desk-cu listening", "addr", s.baseURL, "state_dir", s.stateDir, "stopped", s.Stopped())
	return nil
}

// Serve starts (if needed) and blocks until shutdown.
func (s *Server) Serve() error {
	if err := s.Start(); err != nil {
		return err
	}
	return s.Wait()
}

// Wait blocks until the HTTP server exits.
func (s *Server) Wait() error {
	err, ok := <-s.served
	if !ok {
		return nil
	}
	return err
}

// Shutdown stops accepting connections, closes SSE streams and removes the
// discovery file if it still belongs to this process.
func (s *Server) Shutdown(ctx context.Context) error {
	var shutdownErr error
	s.once.Do(func() {
		close(s.done)
		s.events.CloseAll()
		s.interruptActions("stopped")
		s.frames.cleanup()
		s.snapshots.pruneExpired()
		if s.unsubscribe != nil {
			s.unsubscribe()
			s.unsubscribe = nil
		}
		// Remove discovery before waiting for connections: a slow SSE handler
		// must not leave a "live" endpoint behind.
		RemoveEndpointIfOwned(s.endpointPath, os.Getpid(), s.startedAt)
		s.logger.Info("desk-cu stopping")
		if s.http != nil {
			shutdownErr = s.http.Shutdown(ctx)
		}
		// Background auth touches write the config-dir auth store. Tests remove
		// their TempDir as soon as Shutdown returns, so wait for those writes to
		// finish instead of leaving them racing the cleanup.
		s.bgMu.Lock()
		s.bgClosed = true
		s.bgMu.Unlock()
		bgDone := make(chan struct{})
		go func() {
			s.bg.Wait()
			close(bgDone)
		}()
		select {
		case <-bgDone:
		case <-ctx.Done():
			if shutdownErr == nil {
				shutdownErr = ctx.Err()
			}
		}
		s.logger.Info("desk-cu stopped")
	})
	return shutdownErr
}

// StopAI raises the global stop gate, interrupts active actions and publishes a
// stop event.
func (s *Server) StopAI() (Control, error) {
	s.interruptActions("stopped")
	control, err := RequestStop(s.controlPath)
	if err != nil {
		return Control{}, err
	}
	s.applyControl(control)
	return control, nil
}

// ResumeAI clears the stop gate and the user takeover latch. A still-live
// remote viewer claim is deliberately not cleared here: after resume the AI
// remains denied with ownership "remote" until the viewer releases control.
func (s *Server) ResumeAI() (Control, error) {
	control, err := RequestResume(s.controlPath)
	if err != nil {
		return Control{}, err
	}
	s.ownership.ClearTakeover()
	// Use the announcing refresh: if a remote transition was suppressed while
	// the local takeover was latched, resume publishes it now.
	s.refreshRemote(true)
	s.applyControl(control)
	return control, nil
}

// handleUserInput is invoked by the low-level input monitor for physical input.
// It latches a takeover when AI or a remote viewer currently owns input. Local
// user input wins over both, but the remote claim is kept so it still protects
// input after the local takeover is resumed or released.
func (s *Server) handleUserInput() {
	if !s.ownership.HasAIOwner() && !s.remoteActiveNow() {
		return
	}
	if s.ownership.TakeoverActive() {
		// Physical input often arrives as a burst; publish the takeover once.
		return
	}
	s.ownership.MarkTakeover()
	s.interruptActions("user_takeover")
	windowID := uint64(0)
	if window, err := s.desktop.Foreground(); err == nil {
		windowID = window.ID
	}
	s.events.Publish("user_takeover", map[string]any{
		"scope":     "machine",
		"reason":    "user_input",
		"window_id": windowID,
	})
}

func (s *Server) interruptActions(reason string) {
	s.actions.cancelAll(reason)
}

func (s *Server) serveLoop() {
	err := s.http.Serve(s.listener)
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	if err != nil {
		s.logger.Error("desk-cu serve failed", "err", err)
	}
	s.served <- err
	close(s.served)
}

func (s *Server) watchParent() {
	if s.parent == nil {
		return
	}
	go func() {
		_, _ = io.Copy(io.Discard, s.parent)
		s.logger.Info("stdin closed, shutting down")
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	}()
}

func (s *Server) pollLoop() {
	controlTicker := time.NewTicker(250 * time.Millisecond)
	profileTicker := time.NewTicker(time.Second)
	windowTicker := time.NewTicker(500 * time.Millisecond)
	cleanupTicker := time.NewTicker(time.Minute)
	defer controlTicker.Stop()
	defer profileTicker.Stop()
	defer windowTicker.Stop()
	defer cleanupTicker.Stop()

	// A negative interval disables the remote poll (used by focused tests that
	// drive applyRemote explicitly). The startup refresh already ran in Start.
	var remoteC <-chan time.Time
	if s.remotePollInterval > 0 {
		remoteTicker := time.NewTicker(s.remotePollInterval)
		defer remoteTicker.Stop()
		remoteC = remoteTicker.C
	}

	for {
		select {
		case <-s.done:
			return
		case <-controlTicker.C:
			s.applyControl(ReadControl(s.controlPath))
		case <-remoteC:
			s.refreshRemote(true)
		case <-profileTicker.C:
			if event, changed, err := s.profiles.Reload(); err != nil {
				s.logger.Warn("profile reload failed", "err", err)
			} else if changed {
				s.logger.Info("profile document reloaded")
				_ = s.idem.InvalidateProfileEverywhere(event.ChangedIDs...)
			}
		case <-windowTicker.C:
			s.pollWindowEvents()
		case <-cleanupTicker.C:
			s.frames.cleanup()
			s.snapshots.pruneExpired()
		}
	}
}

func (s *Server) pollWindowEvents() {
	window, err := s.desktop.Foreground()
	if err != nil || window.ID == 0 {
		return
	}
	previous := s.lastWindow
	changed := !s.hasLastWindow ||
		window.ID != previous.ID ||
		window.PID != previous.PID ||
		window.Class != previous.Class ||
		window.Title != previous.Title ||
		window.Bounds != previous.Bounds
	if !changed {
		return
	}
	previousID := previous.ID
	s.lastWindow = window
	s.hasLastWindow = true
	s.events.Publish("window", map[string]any{
		"window": map[string]any{
			"window_id":    window.ID,
			"pid":          window.PID,
			"exe":          exeName(window.Exe),
			"window_class": window.Class,
			"window_title": window.Title,
			"bounds":       rectWire(window.Bounds),
		},
		"previous_window_id": previousID,
	})
	if previousID != window.ID || previous.ID == 0 {
		s.events.Publish("focus", map[string]any{
			"window_id": window.ID,
			"focused":   true,
			"source":    "poll",
		})
	}
}

func (s *Server) applyControl(control Control) {
	s.stateMu.Lock()
	previousStopped := s.stopped
	previousEpoch := s.stopEpoch
	previousResume := s.resumeEpoch
	s.stopped = control.Stopped
	s.stopEpoch = control.Epoch
	s.resumeEpoch = control.ResumeEpoch
	s.stateMu.Unlock()

	if control.ResumeEpoch > previousResume {
		// `desk-cu resume` is the production path that mirrors ResumeAI: it
		// clears the user-takeover latch even when no HTTP caller ran.
		s.ownership.ClearTakeover()
	}

	if control.Stopped && (!previousStopped || previousEpoch != control.Epoch) {
		s.interruptActions("stopped")
		s.events.Publish("stop", map[string]any{
			"reason": "user",
			"epoch":  control.Epoch,
		})
	}
}

func (s *Server) publishProfileChange(event profile.ChangeEvent) {
	for _, id := range event.ChangedIDs {
		version := 0
		removed := true
		if id == "default" {
			version = event.Document.Default.Version
			removed = false
		} else if app, ok := event.Document.FindApp(id); ok {
			version = app.Version
			removed = false
		}
		s.events.Publish("profile_changed", map[string]any{
			"profile_id": id,
			"version":    version,
			"revision":   event.Revision,
			"updated_by": event.ChangedBy,
			"removed":    removed,
		})
	}
}

func parseOriginAllowlist(raw string) (map[string]bool, error) {
	allowed := map[string]bool{}
	for _, entry := range strings.Split(raw, ",") {
		origin := strings.TrimSpace(entry)
		if origin == "" {
			continue
		}
		if origin == "*" || strings.Contains(origin, "*") {
			return nil, errors.New("DESK_CU_ALLOW_ORIGIN does not accept wildcards")
		}
		parsed, err := url.Parse(origin)
		if err != nil {
			return nil, fmt.Errorf("DESK_CU_ALLOW_ORIGIN %q: %w", origin, err)
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return nil, fmt.Errorf("DESK_CU_ALLOW_ORIGIN %q must use http or https", origin)
		}
		if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
			return nil, fmt.Errorf("DESK_CU_ALLOW_ORIGIN %q must be an origin only", origin)
		}
		host := strings.ToLower(parsed.Hostname())
		switch host {
		case "127.0.0.1", "localhost", "::1":
		default:
			return nil, fmt.Errorf("DESK_CU_ALLOW_ORIGIN %q is not loopback", origin)
		}
		normalized := parsed.Scheme + "://" + host
		if port := parsed.Port(); port != "" {
			normalized += ":" + port
		}
		allowed[normalized] = true
	}
	return allowed, nil
}
