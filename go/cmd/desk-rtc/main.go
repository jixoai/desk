// Command desk-rtc bridges a screen-relay engine to browsers over WebRTC.
//
// It listens on loopback only; the desk agent proxies /__rtc/* from the relay
// tunnel to this port, so the viewer keeps the engine's origin, cookies and
// authentication and no new port is exposed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/jixoai/desk/go/internal/bridge"
	"github.com/jixoai/desk/go/internal/cu/cudirs"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

// splitList parses a comma-separated setting, ignoring empty entries.
func splitList(raw string) []string {
	var values []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			values = append(values, trimmed)
		}
	}
	return values
}

func buildICEServers(urls []string, username, credential, sharedSecret string) ([]webrtc.ICEServer, error) {
	servers := make([]webrtc.ICEServer, 0, len(urls))
	for _, raw := range urls {
		if raw == "" {
			continue
		}
		server := webrtc.ICEServer{URLs: []string{raw}}
		lower := strings.ToLower(raw)
		if strings.HasPrefix(lower, "turn:") || strings.HasPrefix(lower, "turns:") {
			if sharedSecret != "" {
				if username == "" {
					return nil, fmt.Errorf("TURN server %q requires DESK_TURN_USERNAME with DESK_TURN_SHARED_SECRET", raw)
				}
			} else if username == "" || credential == "" {
				return nil, fmt.Errorf("TURN server %q requires DESK_TURN_USERNAME and DESK_TURN_CREDENTIAL or DESK_TURN_SHARED_SECRET", raw)
			}
			if sharedSecret == "" {
				server.Username = username
				server.Credential = credential
				server.CredentialType = webrtc.ICECredentialTypePassword
			}
		}
		servers = append(servers, server)
	}
	return servers, nil
}

// resolveStateDir resolves the desk state root shared with desk-cu. Precedence:
// --state-dir, DESK_CU_STATE_DIR, then the same XDG/home fallback the CU
// service uses, so an existing invocation without either flag keeps working.
func resolveStateDir(explicit string, getenv func(string) string) (string, error) {
	if value := strings.TrimSpace(explicit); value != "" {
		return value, nil
	}
	if value := strings.TrimSpace(getenv("DESK_CU_STATE_DIR")); value != "" {
		return value, nil
	}
	return cudirs.StateDir()
}

func main() {
	var (
		enginePort = flag.Int("engine-port", 0, "loopback port of the screen-relay engine")
		token      = flag.String("token", "", "engine session token (optional for loopback sessions)")
		tokenFile  = flag.String("token-file", "", "file the engine rewrites when it restarts; re-read for every connection")
		platform   = flag.String("platform", "", "controlled desktop platform (darwin, win32, linux)")
		listen     = flag.String("listen", "127.0.0.1:18082", "signaling listen address")
		stateDir   = flag.String("state-dir", "", "desk state directory shared with desk-cu (default: DESK_CU_STATE_DIR or the XDG state dir)")
		debug      = flag.Bool("debug", false, "enable debug logging")
	)
	var iceServers stringList
	flag.Var(&iceServers, "ice-server", "ICE server URL such as stun:stun.l.google.com:19302 (repeatable)")
	flag.Parse()

	if *enginePort <= 0 {
		fmt.Fprintln(os.Stderr, "desk-rtc: --engine-port is required")
		os.Exit(2)
	}
	resolvedStateDir, err := resolveStateDir(*stateDir, os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "desk-rtc: resolve state directory:", err)
		os.Exit(2)
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	turnUsername := os.Getenv("DESK_TURN_USERNAME")
	turnSharedSecret := os.Getenv("DESK_TURN_SHARED_SECRET")
	servers, err := buildICEServers(
		iceServers,
		turnUsername,
		os.Getenv("DESK_TURN_CREDENTIAL"),
		turnSharedSecret,
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "desk-rtc:", err)
		os.Exit(2)
	}

	server := bridge.New(bridge.Options{
		EnginePort:       *enginePort,
		Token:            *token,
		TokenFile:        *tokenFile,
		Platform:         *platform,
		StateDir:         resolvedStateDir,
		ICEServers:       servers,
		TURNSharedSecret: turnSharedSecret,
		TURNUsername:     turnUsername,
		Log:              logger,
		// Software lanes are opt-in: a host without AV1 hardware would otherwise advertise
		// a libsvtav1 lane that cannot hold a 4K stream.
		AllowSoftwareCodecs: os.Getenv("DESK_RTC_ALLOW_SOFTWARE_CODECS") == "1",
		// Per-codec override from the desk client's "手动" setting: force these lanes on
		// even when the host has no hardware encoder for them.
		ForcedCodecs: splitList(os.Getenv("DESK_RTC_FORCE_CODECS")),
	})
	httpServer := &http.Server{
		Addr:              *listen,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Parent lifecycle: the agent spawns this bridge with a pipe on stdin and keeps it
	// open. EOF therefore means the agent is gone — including when it was killed with
	// SIGKILL and could not shut the bridge down itself.
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		logger.Info("stdin closed, exiting")
		// Release any remote input claim before the abrupt exit; otherwise
		// desk-cu would stay blocked until the lease expires.
		server.Close()
		os.Exit(0)
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	defer server.Close()
	// A viewer that crashes without DELETE leaves a peer connection parked in a state that
	// never reports failed; the reaper releases its engine dial and viewer slot.
	server.StartReaper(ctx)
	go func() {
		<-ctx.Done()
		server.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	logger.Info("desk-rtc listening", "addr", *listen, "engine_port", *enginePort, "ice_servers", len(servers))
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("desk-rtc listen failed", "err", err)
		os.Exit(1)
	}
}
