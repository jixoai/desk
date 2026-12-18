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
	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/idempotency"
	"github.com/jixoai/desk/go/internal/cu/profile"
	"github.com/jixoai/desk/go/internal/cu/secure"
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
	auth         *auth.Store
	idem         *idempotency.Store
	events       *Hub
	limiter      *auth.Limiter
	allowOrigins map[string]bool

	endpointPath string
	controlPath  string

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

	stateMu   sync.RWMutex
	stopped   bool
	stopEpoch int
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

	profileStore := profile.NewFileStore(cudirs.ProfilePath(stateDir))
	registry, err := profile.NewRegistry(profileStore, now)
	if err != nil {
		return nil, fmt.Errorf("open profile store: %w", err)
	}

	server := &Server{
		stateDir:     stateDir,
		configDir:    configDir,
		version:      version,
		now:          now,
		logger:       logger,
		profileStore: profileStore,
		profiles:     registry,
		auth:         auth.Open(cudirs.AuthPath(configDir), now),
		idem:         idempotency.Open(cudirs.IdempotencyPath(stateDir), now),
		events:       NewHub(now),
		limiter:      auth.NewLimiter(),
		allowOrigins: allowOrigins,
		endpointPath: cudirs.EndpointPath(stateDir),
		controlPath:  cudirs.ControlPath(stateDir),
		parent:       cfg.ParentPipe,
		port:         cfg.Port,
		done:         make(chan struct{}),
		served:       make(chan error, 1),
	}

	control := ReadControl(server.controlPath)
	server.stopped = control.Stopped
	server.stopEpoch = control.Epoch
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
		IdleTimeout:       60 * time.Second,
	}
	return server, nil
}

// Registry exposes the profile registry for the CLI and tests.
func (s *Server) Registry() *profile.Registry { return s.profiles }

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
		// Remove discovery before waiting for connections: a slow SSE handler
		// must not leave a "live" endpoint behind.
		RemoveEndpointIfOwned(s.endpointPath, os.Getpid(), s.startedAt)
		s.logger.Info("desk-cu stopping")
		if s.http != nil {
			shutdownErr = s.http.Shutdown(ctx)
		}
		s.logger.Info("desk-cu stopped")
	})
	return shutdownErr
}

// StopAI raises the global stop gate and publishes a stop event.
func (s *Server) StopAI() (Control, error) {
	control, err := RequestStop(s.controlPath)
	if err != nil {
		return Control{}, err
	}
	s.applyControl(control)
	return control, nil
}

// ResumeAI clears the stop gate.
func (s *Server) ResumeAI() (Control, error) {
	control, err := RequestResume(s.controlPath)
	if err != nil {
		return Control{}, err
	}
	s.applyControl(control)
	return control, nil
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
	defer controlTicker.Stop()
	defer profileTicker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-controlTicker.C:
			s.applyControl(ReadControl(s.controlPath))
		case <-profileTicker.C:
			if _, changed, err := s.profiles.Reload(); err != nil {
				s.logger.Warn("profile reload failed", "err", err)
			} else if changed {
				s.logger.Info("profile document reloaded")
			}
		}
	}
}

func (s *Server) applyControl(control Control) {
	s.stateMu.Lock()
	previousStopped := s.stopped
	previousEpoch := s.stopEpoch
	s.stopped = control.Stopped
	s.stopEpoch = control.Epoch
	s.stateMu.Unlock()

	if control.Stopped && (!previousStopped || previousEpoch != control.Epoch) {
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
