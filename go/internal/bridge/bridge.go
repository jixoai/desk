// Package bridge terminates WebRTC for viewers and relays the engine's NSL1
// stream over it.
//
// A viewer posts an SDP offer, gets an answer, and receives one video media
// track. Input travels on the "input" data channel; cursor images and
// clipboard notifications travel on "events", while clipboard text uses the
// "clipboard" data channel and the engine's HTTP clipboard API. The engine
// connection is re-opened to satisfy PLI (its first frame after a connection
// is always a keyframe).
package bridge

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/remotestate"
	"github.com/jixoai/desk/go/internal/engine"
	"github.com/jixoai/desk/go/internal/nsli"
)

const (
	// rtpPayloadBudget keeps each packet under 1200 bytes. 1500 overflows the
	// SRTP write path, and is above the safe MTU of most paths.
	rtpPayloadBudget = 1200
	// defaultSessionIdleTimeout bounds how long a zombie session can hold an engine dial. A
	// viewer that crashes without DELETE leaves the peer connection parked in disconnected,
	// which never reports failed, so nothing else would ever release the slot.
	defaultSessionIdleTimeout = 120 * time.Second
	// disconnectedGrace is how long a peer may stay disconnected before it is torn down.
	disconnectedGrace = 20 * time.Second
	// reapInterval is how often the reaper scans; it is far below the idle timeout, so a
	// session is closed within one timeout plus one interval.
	reapInterval = 15 * time.Second
	// h264Fmtp matches what the engine's x264 encoder emits.
	h264Fmtp = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
	// h264ClockRate is the fixed RTP clock rate for video.
	h264ClockRate = 90000
	// h265ClockRate is the same 90 kHz video clock. H.265 keeps its parameter sets
	// in band, so the bridge needs no sprop in the fmtp line.
	h265ClockRate = 90000
	// h265Fmtp advertises Main profile 8-bit, which Chrome and Safari accept.
	h265Fmtp = "profile-id=1"
	// av1ClockRate is the same 90 kHz video clock. AV1 carries its sequence header in
	// band, so no fmtp line is required.
	av1ClockRate = 90000
	// audioSampleRate is the engine's desktop-audio sample rate, and therefore the
	// RTP clock for Opus.
	audioSampleRate = 48000
	// audioFmtp advertises one in-band Opus packet per 20 ms frame, matching the
	// engine's audio_pipeline frame size.
	audioFmtp = "minptime=10;useinbandfec=1"
	// audioFrameStep is 20 ms at 48 kHz, used when a capture timestamp cannot be
	// converted into an exact delta.
	audioFrameStep = audioSampleRate / 50
	// keyframeInterval rate-limits PLI-driven engine reconnects.
	keyframeInterval = 500 * time.Millisecond
	// reconnectPause keeps a failing engine from spinning the loop.
	reconnectPause = 300 * time.Millisecond
	// offerLimit caps the SDP body we accept.
	offerLimit = 1 << 20
	// watchGrantTTL outlives a probe comfortably; it is re-minted on every reconnect.
	watchGrantTTL = 10 * time.Minute
	// inputSendTimeout bounds one DataChannel record write to the loopback engine,
	// including waiting for the engine client's write lock. Release aborts the
	// stream first and then waits at most this long for the forwarder to drain,
	// so it must stay below the 3s remote lease.
	inputSendTimeout = time.Second
	// ackSendTimeout bounds one frame-pump ACK write. ACKs go to the loopback
	// engine; if one takes longer than this the engine's own 3s watchdog is
	// about to drop the stream anyway. Without the bound a wedged socket would
	// hold the engine client's write lock for its 10s write timeout.
	ackSendTimeout = 2 * time.Second
	// lockPollInterval is the poll slice for bounded TryLock waits. sync.Mutex
	// has no context-aware Lock, and these waits must not outlive their
	// fail-closed budgets.
	lockPollInterval = time.Millisecond
	// closeRemoteLockTimeout bounds how long terminal teardown waits for
	// remoteMu. A hung renewal can hold it indefinitely; input is already off,
	// and the 3s lease remains the fallback for the claim file.
	closeRemoteLockTimeout = time.Second
	// remoteHandlerLockTimeout bounds how long an HTTP claim/release handler
	// waits for remoteMu. One critical section can perform two store operations:
	// a claim failure path runs Claim then Release, and a late renewal runs
	// Heartbeat then Release to clear the refreshed lease. Each store operation
	// may wait up to 1s on the local lock and 1s on the file lock (~2s), so two
	// calls take ~4s plus icacls/fsync overhead. 5s covers that worst normal
	// hold with margin, so a normally slow claim or renewal still serializes
	// instead of returning a spurious 503. A permanently stuck holder yields an
	// explicit timeout instead of pinning the viewer request forever.
	remoteHandlerLockTimeout = 5 * time.Second
	// remoteHeartbeatBatchTimeout caps one parallel renewal round. It is shorter
	// than the 3s lease so a stuck session cannot delay every other session's
	// renewal past expiry.
	remoteHeartbeatBatchTimeout = 2 * time.Second
)

//go:embed viewer.html
var viewerHTML []byte

var (
	h264RtpMap = regexp.MustCompile(`a=rtpmap:([0-9]+) H264/90000`)
	h265RtpMap = regexp.MustCompile(`a=rtpmap:([0-9]+) H265/90000`)
	// Browsers spell AV1 as AV1/90000 in the SDP (the RTP payload is AV1 RTP).
	av1RtpMap         = regexp.MustCompile(`a=rtpmap:([0-9]+) AV1/90000`)
	audioRtpMap       = regexp.MustCompile(`(?mi)a=rtpmap:([0-9]+) opus/48000`)
	videoRTCPFeedback = []webrtc.RTCPFeedback{
		{Type: "ccm", Parameter: "fir"},
		{Type: "nack"},
		{Type: "nack", Parameter: "pli"},
	}
)

// Options configures the bridge server.
type Options struct {
	EnginePort int
	Token      string
	// Platform is the platform of the controlled desktop (darwin, win32, linux).
	// The viewer uses it to translate Cmd/Ctrl shortcuts in both directions.
	Platform string
	// TokenFile is re-read for every engine connection. The engine rotates this file when it
	// restarts, so a token captured at bridge start would be silently rejected afterwards.
	TokenFile        string
	ICEServers       []webrtc.ICEServer
	TURNSharedSecret string
	TURNUsername     string
	Log              *slog.Logger
	// SessionIdleTimeout is how long a session may go without a frame, an input record or an
	// event before it is reaped. Zero uses the default; negative disables reaping.
	SessionIdleTimeout time.Duration
	// AllowSoftwareCodecs offers every lane that is not hardware accelerated. Off by default:
	// software encoding trades CPU for bandwidth, which is only worth it when the operator
	// asks for it on a host with spare capacity.
	AllowSoftwareCodecs bool
	// ForcedCodecs are offered even without a hardware encoder, which is the "手动" setting
	// in the desk client: spend the host's spare CPU to give a weak client a lighter,
	// higher-quality codec instead of forcing it onto H.264.
	ForcedCodecs []string
	// StateDir is the desk state root shared with desk-cu (for example
	// ~/.local/state/fde2e-desk, not the cu/ subtree). The remote input claim is
	// written to <StateDir>/cu/remote-viewer.json. Empty falls back to
	// DESK_CU_STATE_DIR and then cudirs.StateDir(), matching the precedence used
	// by desk-rtc's CLI and by desk-cu.
	StateDir string
}

// token returns the engine session token, preferring the file so an engine restart is picked up.
func (o Options) token() string {
	if o.TokenFile == "" {
		return o.Token
	}
	raw, err := os.ReadFile(o.TokenFile)
	if err != nil {
		return o.Token
	}
	if token := strings.TrimSpace(string(raw)); token != "" {
		return token
	}
	return o.Token
}

// remoteClaimStore is the subset of remotestate.Store the bridge needs. An
// interface lets tests inject a deterministic store for claim/release races.
type remoteClaimStore interface {
	Active() (remotestate.Claim, bool, error)
	Claim(sessionID string, pid int) (remotestate.Claim, error)
	Heartbeat(sessionID string) (remotestate.Claim, error)
	Release(sessionID string) (bool, error)
}

// Server terminates WebRTC sessions for viewers.
type Server struct {
	opts Options
	api  *webrtc.API

	mu       sync.Mutex
	sessions map[string]*Session

	// codecsMu guards the advertised codec cache, which mirrors the engine's hardware
	// lanes. It is refreshed lazily so an engine restart (or a new lane) is picked up
	// without restarting the bridge.
	codecsMu    sync.Mutex
	codecs      []videoCodec
	codecsAt    time.Time
	codecsOnce  bool
	codecQuery  bool
	audioOutput bool

	// laneMu guards the per-lane frame counters used to answer "is this encoder actually
	// working right now". A cumulative counter never goes back to zero, so the only honest
	// signal is whether it grew between two samples.
	laneMu      sync.Mutex
	laneEncoded map[videoCodec]uint64
	laneSampled time.Time

	// remote is the desk-cu remote viewer input claim. It is shared through the
	// user-private state directory; the bridge is the only writer.
	remote          remoteClaimStore
	heartbeatOnce   sync.Once
	heartbeatStop   chan struct{}
	heartbeatWake   chan struct{}
	heartbeatClosed sync.Once
	// remoteHeartbeatTimeout overrides remoteHeartbeatBatchTimeout in tests. Zero
	// uses the production bound.
	remoteHeartbeatTimeout time.Duration
	// remoteHeartbeatInterval overrides DefaultHeartbeatInterval in tests. Zero
	// uses the production interval.
	remoteHeartbeatInterval time.Duration
	// remoteHandlerLockTimeout overrides remoteHandlerLockTimeout in tests. Zero
	// uses the production bound.
	remoteHandlerLockTimeout time.Duration
	// forwardCloseMu guards forwardCloseWG/forwardClosing. stopInputForwarding
	// starts an untracked CloseNow goroutine otherwise; Server.Close waits for
	// those goroutines so a graceful exit does not leave engine sockets
	// half-closed. Under the lock, Add can never race Wait.
	forwardCloseMu      sync.Mutex
	forwardCloseWG      sync.WaitGroup
	forwardCloseClosing bool
}

// New builds a bridge server.
func New(opts Options) *Server {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	mediaEngine := &webrtc.MediaEngine{}
	// This payload type is only a fallback: the negotiated answer decides what
	// is actually written into RTP headers.
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:     webrtc.MimeTypeH264,
			ClockRate:    h264ClockRate,
			SDPFmtpLine:  h264Fmtp,
			RTCPFeedback: videoRTCPFeedback,
		},
		PayloadType: 102,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		panic(fmt.Sprintf("bridge: register H264: %v", err))
	}
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:     webrtc.MimeTypeH265,
			ClockRate:    h265ClockRate,
			SDPFmtpLine:  h265Fmtp,
			RTCPFeedback: videoRTCPFeedback,
		},
		PayloadType: 103,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		panic(fmt.Sprintf("bridge: register H265: %v", err))
	}
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:     webrtc.MimeTypeAV1,
			ClockRate:    av1ClockRate,
			RTCPFeedback: videoRTCPFeedback,
		},
		PayloadType: 104,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		panic(fmt.Sprintf("bridge: register AV1: %v", err))
	}
	// Desktop audio is a send-only Opus track. Browsers offer Opus/48000 and the
	// bridge packetizes the engine's 20 ms Opus frames without re-encoding.
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeOpus,
			ClockRate:   audioSampleRate,
			Channels:    2,
			SDPFmtpLine: audioFmtp,
		},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		panic(fmt.Sprintf("bridge: register Opus: %v", err))
	}
	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		// Match desk-rtc's CLI precedence even for programmatic callers.
		stateDir = strings.TrimSpace(os.Getenv("DESK_CU_STATE_DIR"))
	}
	if stateDir == "" {
		resolved, err := cudirs.StateDir()
		if err != nil {
			opts.Log.Warn("cannot resolve the desk state directory; remote input claims will fail closed", "err", err)
		} else {
			stateDir = resolved
		}
	}
	var remote remoteClaimStore
	if stateDir != "" {
		remote = remotestate.New(cudirs.RemoteOwnerPath(stateDir), time.Now)
	}
	return &Server{
		opts:          opts,
		api:           webrtc.NewAPI(webrtc.WithMediaEngine(mediaEngine)),
		sessions:      make(map[string]*Session),
		remote:        remote,
		heartbeatStop: make(chan struct{}),
		heartbeatWake: make(chan struct{}, 1),
	}
}

// Handler serves signaling, ICE configuration and the fallback viewer page.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /offer", s.handleOffer)
	// Remote viewers reach the bridge through the relay's HTTP tunnel, which cannot carry a
	// request body; the GET form takes the same offer as a base64url query parameter.
	mux.HandleFunc("GET /offer", s.handleOffer)
	mux.HandleFunc("GET /ice", s.handleICE)
	mux.HandleFunc("POST /sessions/{id}/claim", s.handleClaimInput)
	mux.HandleFunc("POST /sessions/{id}/release", s.handleReleaseInput)
	mux.HandleFunc("DELETE /sessions/{id}", s.handleCloseSession)
	mux.HandleFunc("GET /sessions", s.handleListSessions)
	// This records per-viewer engine video frames read and RTP frames written by the bridge.
	mux.HandleFunc("GET /sessions/{id}/stats", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		session := s.sessions[r.PathValue("id")]
		s.mu.Unlock()
		if session == nil {
			http.NotFound(w, r)
			return
		}
		diag := session.snapshotDiagnostics(r.Context())
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		payload := map[string]any{
			"framesSent": session.sentFrames.Load(), "bridgeFramesSent": session.sentFrames.Load(),
			"hostFramesReceived": session.receivedFrames.Load(), "sampledAtMs": time.Now().UnixMilli(),
			"bridgePayloadBytesSent": session.sentPayloadBytes.Load(),
			"elapsedMs":              time.Since(session.createdAt).Milliseconds(), "codec": session.codec,
			"bridgeWriteMsMax":          diag.bridgeWriteMsMax,
			"hostFrameGapMsMax":         diag.hostFrameGapMsMax,
			"captureFrameIntervalMsMax": diag.captureFrameIntervalMsMax,
		}
		if diag.engineMetrics != nil {
			payload["engineMetrics"] = diag.engineMetrics
		}
		_ = json.NewEncoder(w).Encode(payload)
	})
	mux.HandleFunc("GET /viewer", serveViewer)
	mux.HandleFunc("GET /{$}", serveViewer)
	// /codecs lets the viewer report which lanes this host can actually serve, and lets a
	// client ask for one explicitly (codec= query on /offer).
	mux.HandleFunc("GET /codecs", func(w http.ResponseWriter, _ *http.Request) {
		lanes := s.advertisedLanes()
		names := make([]string, 0, len(lanes))
		for _, lane := range lanes {
			names = append(names, lane.Name)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		// "codecs" stays a plain name list for the viewer; "lanes" carries the mechanism so a
		// client can show whether a lane is free or spending CPU.
		_ = json.NewEncoder(w).Encode(map[string]any{"codecs": names, "lanes": lanes})
	})
	// /version answers "which kernel is actually running here" without guessing from paths.
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version":  BuildVersion,
			"commit":   BuildCommit,
			"builtAt":  BuildBuiltAt,
			"platform": s.opts.Platform,
		})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		// Whether a remote viewer could ever reach this bridge, so the page can explain a
		// relay-only link instead of probing for ten seconds and reporting a mystery timeout.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":               true,
			"hasPublicAddress": hasPublicAddress(),
			"hasTurn":          hasTurnServer(s.opts.ICEServers),
			// STUN lets the bridge learn its NAT mapping, so a remote peer can still punch
			// through even though no interface holds a public address.
			"hasStun": hasStunServer(s.opts.ICEServers),
		})
	})

	// The agent forwards /__rtc/* from the relay tunnel; strip the prefix so one
	// route table serves both the proxied path and direct loopback access.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if trimmed, ok := strings.CutPrefix(r.URL.Path, "/__rtc"); ok {
			if trimmed == "/sessions" {
				http.NotFound(w, r)
				return
			}
			if trimmed == "" {
				trimmed = "/"
			}
			r.URL.Path = trimmed
		}
		mux.ServeHTTP(w, r)
	})
}

// handleClaimInput moves input ownership to a session once its viewer has cut over.
//
// The bridge streams view-only first: taking input would evict the WebSocket viewer still
// showing the picture, which restarts that stream and aborts the upgrade probe. After the
// cut-over the viewer has closed its stream, so this claim cannot disturb it.
//
// Ordering matters: the cross-process claim is written before the engine switches to input
// mode, so desk-cu can abort an active AI action before the viewer can inject. If the claim
// cannot be written, input is not taken (fail closed) rather than silently bypassing the
// machine-level ownership mutex.
func (s *Server) handleClaimInput(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	session := s.sessions[r.PathValue("id")]
	s.mu.Unlock()
	if session == nil {
		http.Error(w, "unknown session", http.StatusNotFound)
		return
	}
	if session.readOnly {
		http.Error(w, "view_only: this viewer cannot take control", http.StatusForbidden)
		return
	}
	// Start the renewal loop before the first claim so the loop is ready to
	// renew. Its first round cannot run during the claim itself: renewal takes
	// remoteMu, which the claim write and engine switch hold. The wake after a
	// successful claim therefore renews the new claim immediately instead of
	// waiting for the next tick.
	s.ensureRemoteHeartbeat()
	if err := session.claimRemoteInput(s.remote); err != nil {
		switch {
		case errors.Is(err, errSessionClosed):
			http.Error(w, "session_closed: the viewer session is closing", http.StatusConflict)
		case errors.Is(err, remotestate.ErrOwned):
			http.Error(w, "input_owned: input is controlled by another viewer session", http.StatusConflict)
		case errors.Is(err, errRemoteLockTimeout):
			http.Error(w, "remote_state_busy: timed out waiting for the remote input lock", http.StatusServiceUnavailable)
		default:
			http.Error(w, "remote_state_unavailable: cannot write the remote input claim", http.StatusServiceUnavailable)
		}
		return
	}
	s.wakeRemoteHeartbeat()
	w.WriteHeader(http.StatusNoContent)
}

// handleReleaseInput hands input ownership back without touching the peer connection, so a
// viewer can toggle control on a live session instead of renegotiating it.
//
// releaseRemoteInput closes the engine input connection first, then clears the shared claim.
// If the order were reversed, desk-cu could let AI resume while a stale input-capable engine
// dial still existed.
func (s *Server) handleReleaseInput(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	session := s.sessions[r.PathValue("id")]
	s.mu.Unlock()
	if session == nil {
		http.Error(w, "unknown session", http.StatusNotFound)
		return
	}
	if err := session.releaseRemoteInput(); err != nil {
		if errors.Is(err, errRemoteLockTimeout) {
			http.Error(w, "remote_state_busy: timed out waiting for the remote input lock", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "remote_state_unavailable: cannot clear the remote input claim", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// isPublicIP reports whether an IPv4 address can be dialed from the internet. Go counts
// RFC 1918 addresses as global unicast, so private ranges are excluded explicitly.
func isPublicIP(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil || !v4.IsGlobalUnicast() {
		return false
	}
	// RFC 1918, link-local, and the 100.64.0.0/10 carrier-grade NAT range.
	private := []net.IPNet{
		{IP: net.IPv4(10, 0, 0, 0), Mask: net.CIDRMask(8, 32)},
		{IP: net.IPv4(172, 16, 0, 0), Mask: net.CIDRMask(12, 32)},
		{IP: net.IPv4(192, 168, 0, 0), Mask: net.CIDRMask(16, 32)},
		{IP: net.IPv4(169, 254, 0, 0), Mask: net.CIDRMask(16, 32)},
		{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)},
	}
	for _, block := range private {
		if block.Contains(v4) {
			return false
		}
	}
	return true
}

// hasPublicAddress reports whether any interface holds an address a remote peer could dial.
func hasPublicAddress() bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		network, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		if isPublicIP(network.IP) {
			return true
		}
	}
	return false
}

// hasTurnServer reports whether a TURN URL was configured, which is what makes a NATed
// bridge reachable from a remote viewer.
func hasTurnServer(servers []webrtc.ICEServer) bool {
	return hasServerScheme(servers, "turn:", "turns:")
}

// hasStunServer reports whether STUN was configured, which is enough for ICE to learn the
// NAT mapping and attempt hole punching.
func hasStunServer(servers []webrtc.ICEServer) bool {
	return hasServerScheme(servers, "stun:", "stuns:")
}

func hasServerScheme(servers []webrtc.ICEServer, prefixes ...string) bool {
	for _, server := range servers {
		for _, url := range server.URLs {
			for _, prefix := range prefixes {
				if strings.HasPrefix(url, prefix) {
					return true
				}
			}
		}
	}
	return false
}

func serveViewer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_, _ = w.Write(viewerHTML)
}

func (s *Server) handleICE(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"iceServers": s.iceServers()})
}

func coturnCredentials(sharedSecret, usernamePrefix string, now time.Time) (string, string) {
	username := strconv.FormatInt(now.Add(time.Hour).Unix(), 10) + ":" + usernamePrefix
	mac := hmac.New(sha1.New, []byte(sharedSecret))
	_, _ = mac.Write([]byte(username))
	return username, base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) iceServers() []webrtc.ICEServer {
	// RTCPeerConnection rejects an explicit iceServers: null. JSON needs [] when
	// no STUN/TURN endpoints are configured.
	servers := append([]webrtc.ICEServer{}, s.opts.ICEServers...)
	if s.opts.TURNSharedSecret == "" || s.opts.TURNUsername == "" {
		return servers
	}
	username, credential := coturnCredentials(s.opts.TURNSharedSecret, s.opts.TURNUsername, time.Now())
	for index := range servers {
		if !hasServerScheme([]webrtc.ICEServer{servers[index]}, "turn:", "turns:") {
			continue
		}
		servers[index].Username = username
		servers[index].Credential = credential
		servers[index].CredentialType = webrtc.ICECredentialTypePassword
	}
	return servers
}

// readOffer accepts the SDP as a request body (POST) or as a base64url query parameter (GET).
func readOffer(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.Method != http.MethodGet {
		return io.ReadAll(http.MaxBytesReader(w, r.Body, offerLimit))
	}
	encoded := r.URL.Query().Get("sdp")
	if encoded == "" {
		return nil, errors.New("missing sdp query parameter")
	}
	offer, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode sdp: %w", err)
	}
	// A browser offer is around 8 KB, which overruns proxy request-line limits once base64
	// encoded; the deflate form keeps the URL short enough to pass through any front proxy.
	if r.URL.Query().Get("enc") == "deflate" {
		inflated, err := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(offer)), offerLimit))
		if err != nil {
			return nil, fmt.Errorf("inflate sdp: %w", err)
		}
		offer = inflated
	}
	if len(offer) > offerLimit {
		return nil, errors.New("offer too large")
	}
	return offer, nil
}

func (s *Server) handleOffer(w http.ResponseWriter, r *http.Request) {
	offer, err := readOffer(w, r)
	if err != nil {
		http.Error(w, "read offer: "+err.Error(), http.StatusBadRequest)
		return
	}

	requested := videoCodecFromQuery(r.URL.Query().Get("codec"))
	available := s.advertisedCodecs()
	codec, ok := bestCodec(requested, offer, available)
	// strictCodec only pins an explicit codec request; auto has no pin to enforce.
	if r.URL.Query().Get("strictCodec") == "1" && requested != codecAuto && codec != requested {
		ok = false
	}
	// A browser that cannot decode any served lane must be told so explicitly: a 500 from
	// AddTrack reads like a bridge fault and makes the viewer retry a hopeless offer.
	if !ok {
		w.Header().Set("X-Desk-RTC-Reason", "codec_unsupported")
		http.Error(w, "codec_unsupported: no compatible requested codec (host: "+strings.Join(codecNames(available), ",")+")", http.StatusUnsupportedMediaType)
		return
	}
	if codec != requested {
		s.opts.Log.Debug("serving fallback lane", "requested", requested, "codec", codec)
	}
	pc, err := s.api.NewPeerConnection(webrtc.Configuration{ICEServers: s.iceServers()})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	track, err := webrtc.NewTrackLocalStaticRTP(codec.capability(), "video", "desk")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := pc.AddTrack(track); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Audio is optional: a viewer that does not offer Opus (or a browser whose
	// audio codec is disabled) still gets the picture and control channels.
	// The engine must also report desktop audio output; advertising a track on a
	// host with audio disabled would leave the viewer waiting on silence.
	var audioTrack *webrtc.TrackLocalStaticRTP
	if offerHasOpus(offer) && s.audioAvailable() {
		audioTrack, err = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeOpus,
			ClockRate:   audioSampleRate,
			Channels:    2,
			SDPFmtpLine: audioFmtp,
		}, "audio", "desk")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := pc.AddTrack(audioTrack); err != nil {
			s.opts.Log.Warn("viewer offered Opus but the audio track was rejected; continuing video-only", "err", err)
			audioTrack = nil
		}
	}

	session := &Session{
		id:             newID(),
		codec:          codec,
		readOnly:       r.URL.Query().Get("view") == "watch" || r.URL.Query().Get("readonly") == "1" || r.URL.Query().Get("scope") == "watch",
		srv:            s,
		lastActivity:   time.Now(),
		createdAt:      time.Now(),
		viewerID:       r.Header.Get("X-Desk-Viewer-ID"),
		clientIP:       clientAddress(r),
		userAgent:      r.Header.Get("X-Desk-Client-User-Agent"),
		pc:             pc,
		video:          track,
		audio:          audioTrack,
		sequencer:      rtp.NewRandomSequencer(),
		ssrc:           randomSSRC(),
		audioSequencer: rtp.NewRandomSequencer(),
		audioSSRC:      randomSSRC(),
	}
	session.ctx, session.cancel = context.WithCancel(context.Background())

	pc.OnDataChannel(session.attachDataChannel)
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			s.opts.Log.Debug("peer connected", "session", session.id)
			session.touch()
			session.startStreams()
		case webrtc.PeerConnectionStateDisconnected:
			// Transient loss is normal on a flaky link, so allow a grace period before
			// treating it as gone.
			time.AfterFunc(disconnectedGrace, func() {
				if session.pc != nil && session.pc.ConnectionState() == webrtc.PeerConnectionStateDisconnected {
					s.opts.Log.Info("session disconnected past grace", "session", session.id)
					session.cancel()
				}
			})
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			session.cancel()
		}
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: string(offer)}); err != nil {
		http.Error(w, "set offer: "+err.Error(), http.StatusBadRequest)
		session.cancel()
		return
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		session.cancel()
		return
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		session.cancel()
		return
	}
	<-gathered

	local := pc.LocalDescription()
	payloadType, err := negotiatePayloadType(local.SDP, session.codec)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		session.cancel()
		return
	}
	session.payloadType = payloadType
	if session.audio != nil {
		audioPayloadType, audioErr := negotiateAudioPayloadType(local.SDP)
		if audioErr != nil {
			http.Error(w, audioErr.Error(), http.StatusInternalServerError)
			session.cancel()
			return
		}
		session.audioPayloadType = audioPayloadType
	}

	s.mu.Lock()
	s.sessions[session.id] = session
	s.mu.Unlock()
	s.opts.Log.Debug("offer answered", "session", session.id, "payload_type", payloadType, "remote", r.RemoteAddr)

	w.Header().Set("Content-Type", "application/sdp")
	w.Header().Set("Cache-Control", "no-store")
	// The viewer reports this in diagnostics: which lane a client landed on is not visible
	// from the browser side, and it is the first thing to check when RTC misbehaves.
	w.Header().Set("X-Desk-RTC-Codec", string(session.codec))
	w.Header().Set("X-Desk-RTC-Session", session.id)
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(local.SDP))

	go session.wait()
}

// BuildVersion and BuildCommit are stamped at link time:
//
//	go build -ldflags "-X github.com/jixoai/desk/go/internal/bridge.BuildVersion=0.2.0 \
//	                   -X github.com/jixoai/desk/go/internal/bridge.BuildCommit=$(git rev-parse --short HEAD)"
//
// They exist because a running bridge may be much older than the source tree: the desk app
// launches the globally installed CLI, while development runs a repo build. Without a stamp
// "it works on my machine" cannot be distinguished from "you are running an old kernel".
var (
	BuildVersion = "dev"
	BuildCommit  = "unknown"
	BuildBuiltAt = "unknown"
)

// codecRefreshInterval is how long the advertised codec set is reused. The engine's lane
// list only changes when it restarts, so a few seconds of staleness is harmless.
const codecRefreshInterval = 10 * time.Second

// advertisedCodecs reports the codecs this host can serve, newest read within the refresh
// window. Only hardware lanes are advertised unless software codecs were explicitly allowed:
// the engine happily builds a libsvtav1 lane on a host without AV1 hardware, but that lane
// cannot carry a real 4K stream.
// advertisedLane is one codec the host can serve and how it is encoded, which is what a
// client needs to tell "free" from "spending CPU".
type advertisedLane struct {
	Codec    videoCodec `json:"-"`
	Name     string     `json:"codec"`
	Hardware bool       `json:"hardware"`
	Forced   bool       `json:"forced"`
	Encoder  string     `json:"encoder,omitempty"`
	State    string     `json:"state,omitempty"`
	// Encoding reports whether this lane produced frames since the previous sample. It is false
	// while the screen is static even if a viewer is connected.
	Encoding bool `json:"encoding"`
	// Subscribers is the number of viewers decoding this lane; nil when the engine is too old
	// to report it, so clients can tell "nobody connected" from "not reported".
	Subscribers *uint64 `json:"subscribers,omitempty"`
	// InUse is the honest "this codec is working right now": someone is decoding it, or it is
	// actively producing frames. Configured-but-unused lanes stay false.
	InUse bool `json:"inUse"`
}

// laneInUse answers the one question the activity light exists for: is this codec doing work
// right now?
//
// Two independent facts qualify: the lane is emitting frames, or a viewer is decoding it. The
// second one matters because a connected viewer on a static desktop produces no frames, yet the
// lane is plainly engaged. A nil count means the engine did not report it (older build); we do
// not treat unknown as in-use, because claiming activity we never observed is the bug this
// signal replaced.
func laneInUse(encoding bool, subscribers *uint64) bool {
	if encoding {
		return true
	}
	return subscribers != nil && *subscribers > 0
}

func (s *Server) advertisedLanes() []advertisedLane {
	codecs := s.advertisedCodecs()
	hardware := make(map[videoCodec]bool, len(codecs))
	encoders := make(map[videoCodec]string, len(codecs))
	states := make(map[videoCodec]string, len(codecs))
	encoded := make(map[videoCodec]uint64, len(codecs))
	subscribers := make(map[videoCodec]uint64, len(codecs))
	var subscribersKnown bool
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if capabilities, err := engine.FetchCapabilities(ctx, s.opts.EnginePort, s.opts.token()); err == nil {
		// Single-stream engines report the selected codec through their top-level encoder.
		// Keep that mapping truthful for the desk-patched HEVC/AV1 encoders too.
		if len(capabilities.Lanes) == 0 {
			codec := videoCodec(capabilities.SingleCodec())
			hardware[codec] = capabilities.HardwareEncoder
			encoders[codec] = capabilities.Encoder
			states[codec] = normalizeEncoderState(capabilities.HardwareEncoder, capabilities.EncoderState)
		}
		for _, lane := range capabilities.Lanes {
			hardware[videoCodec(lane.Codec)] = lane.Hardware
			encoders[videoCodec(lane.Codec)] = lane.Encoder
			states[videoCodec(lane.Codec)] = normalizeEncoderState(lane.Hardware, lane.State)
			encoded[videoCodec(lane.Codec)] = lane.Encoded
			if lane.Subscribers != nil {
				subscribersKnown = true
				subscribers[videoCodec(lane.Codec)] = *lane.Subscribers
			}
		}
	}

	writing := s.lanesWriting(encoded)
	lanes := make([]advertisedLane, 0, len(codecs))
	for _, codec := range codecs {
		lane := advertisedLane{
			Codec:    codec,
			Name:     string(codec),
			Hardware: hardware[codec],
			Forced:   s.forcesCodec(codec),
			Encoder:  encoders[codec],
			State:    states[codec],
			Encoding: writing[codec],
		}
		if subscribersKnown {
			count := subscribers[codec]
			lane.Subscribers = &count
		}
		lane.InUse = laneInUse(lane.Encoding, lane.Subscribers)
		lanes = append(lanes, lane)
	}
	return lanes
}

func normalizeEncoderState(hardware bool, state string) string {
	if !hardware && state == "hardware_active" {
		return "software_active"
	}
	return state
}

// lanesWriting decides which lanes produced frames since the previous sample.
//
// The engine's per-lane `state` is not proof of activity: an idle lane still reports its
// mode (even software libsvtav1 calls itself "hardware_active"). The cumulative `encoded`
// counter never resets while the lane lives, so growth between two samples is the only
// honest "this encoder is working right now". A first-ever sample has no previous value:
// we mark everything idle rather than claim activity we have not observed.
func (s *Server) lanesWriting(encoded map[videoCodec]uint64) map[videoCodec]bool {
	s.laneMu.Lock()
	defer s.laneMu.Unlock()
	writing := make(map[videoCodec]bool, len(encoded))
	if s.laneEncoded == nil {
		s.laneEncoded = make(map[videoCodec]uint64, len(encoded))
	}
	for codec, current := range encoded {
		previous, seen := s.laneEncoded[codec]
		writing[codec] = seen && current > previous
		s.laneEncoded[codec] = current
	}
	return writing
}

// Old engines reject even an explicit H.264 query. Use their default stream.
func (s *Server) streamCodec(codec videoCodec) string {
	s.advertisedCodecs()
	s.codecsMu.Lock()
	defer s.codecsMu.Unlock()
	if !s.codecQuery {
		return ""
	}
	return string(codec)
}

func (s *Server) advertisedCodecs() []videoCodec {
	s.codecsMu.Lock()
	defer s.codecsMu.Unlock()
	if s.codecsOnce && time.Since(s.codecsAt) < codecRefreshInterval {
		return s.codecs
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	capabilities, err := engine.FetchCapabilities(ctx, s.opts.EnginePort, s.opts.token())
	if err != nil {
		// Keep whatever was known before; an unreachable engine must not silently turn
		// into "no codecs offered" and break sessions that are already working.
		s.opts.Log.Warn("engine capabilities unavailable", "err", err)
		if s.codecsOnce {
			return s.codecs
		}
		// Legacy engines have no lane query and default to H.264. Advertising HEVC here
		// selects a non-default stream the old parser cannot open, leaving RTC connected
		// with no frames.
		return []videoCodec{codecH264}
	}
	forced := s.forcedSet()
	codecs := make([]videoCodec, 0, len(capabilities.Lanes)+1)
	if len(capabilities.Lanes) == 0 {
		codec := videoCodec(capabilities.SingleCodec())
		if codec == codecH264 || capabilities.HardwareEncoder || s.opts.AllowSoftwareCodecs || forced[string(codec)] {
			codecs = append(codecs, codec)
		}
	}
	for _, lane := range capabilities.Lanes {
		if lane.Hardware || s.opts.AllowSoftwareCodecs || forced[strings.ToLower(lane.Codec)] {
			codecs = append(codecs, videoCodec(lane.Codec))
		}
	}
	if len(codecs) == 0 && len(capabilities.Lanes) == 0 && capabilities.Codec == "" && capabilities.Encoder == "" {
		// Capabilities-free legacy engines are known to stream default H.264.
		// A known single HEVC/AV1 engine that is disabled by policy has no lane;
		// claiming H.264 here would relabel its actual payload and produce silence.
		codecs = []videoCodec{codecH264}
	}
	if !s.codecsOnce || !sameCodecs(codecs, s.codecs) {
		s.opts.Log.Info("advertised codecs", "codecs", codecNames(codecs))
	}
	// Single-codec engines are configured with --encoder and emit that codec on
	// the default /stream endpoint. Only lane-aware engines route by query.
	s.codecQuery = len(capabilities.Lanes) > 0
	s.audioOutput = capabilities.AudioOutput()
	s.codecs = codecs
	s.codecsAt = time.Now()
	s.codecsOnce = true
	return codecs
}

// audioAvailable reports whether the engine advertised desktop audio output in
// the same capability snapshot that drives codec selection.
func (s *Server) audioAvailable() bool {
	s.advertisedCodecs()
	s.codecsMu.Lock()
	defer s.codecsMu.Unlock()
	return s.audioOutput
}

// forcedSet indexes the explicitly forced codecs.
func (s *Server) forcedSet() map[string]bool {
	forced := make(map[string]bool, len(s.opts.ForcedCodecs))
	for _, codec := range s.opts.ForcedCodecs {
		if trimmed := strings.ToLower(strings.TrimSpace(codec)); trimmed != "" {
			forced[trimmed] = true
		}
	}
	return forced
}

func (s *Server) forcesCodec(codec videoCodec) bool {
	return s.forcedSet()[strings.ToLower(string(codec))]
}

func sameCodecs(left, right []videoCodec) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func codecNames(codecs []videoCodec) []string {
	names := make([]string, 0, len(codecs))
	for _, codec := range codecs {
		names = append(names, string(codec))
	}
	return names
}

// bestCodec intersects the host lanes with the browser offer. An explicit pin wins
// when both sides support it; automatic mode prefers AV1, then HEVC, then H.264.
func bestCodec(requested videoCodec, offer []byte, available []videoCodec) (videoCodec, bool) {
	has := func(codec videoCodec) bool {
		for _, candidate := range available {
			if candidate == codec {
				return true
			}
		}
		return false
	}
	if requested != codecAuto && has(requested) && offerSupportsCodec(offer, requested) {
		return requested, true
	}
	for _, candidate := range []videoCodec{codecAV1, codecH265, codecH264} {
		if has(candidate) && offerSupportsCodec(offer, candidate) {
			return candidate, true
		}
	}
	return requested, false
}

// chooseSessionCodec picks the engine lane that suits the viewer's offer.
//
// The engine runs one lane per codec, so the bridge cannot relabel a payload: it has to
// dial the lane the browser can actually decode. An explicit request is honored when
// possible, and automatic selection uses the same preference order as the offer handler.
func chooseSessionCodec(requested videoCodec, offer []byte) (videoCodec, bool) {
	return bestCodec(requested, offer, []videoCodec{codecH264, codecH265, codecAV1})
}

// offerSupportsCodec reports whether the viewer's offer advertises the codec the session
// would carry. A browser without that decoder never puts it in the SDP, and AddTrack then
// fails with a pion error that reads like a bridge bug.
func offerSupportsCodec(offer []byte, codec videoCodec) bool {
	return codec.rtpMapPattern().Match(offer)
}

// offerHasOpus reports whether the viewer advertises an Opus audio section. Audio is
// optional so a browser that disables Opus still gets video and control channels.
func offerHasOpus(offer []byte) bool {
	return audioRtpMap.Match(offer)
}

// negotiatePayloadType reads the PT the answer actually assigned to H.264.
// Chrome commonly answers with a different dynamic PT than the one registered.
func negotiatePayloadType(sdp string, codec videoCodec) (uint8, error) {
	match := codec.rtpMapPattern().FindStringSubmatch(sdp)
	if len(match) != 2 {
		return 0, fmt.Errorf("bridge: answer contains no %s payload type", codec)
	}
	pt, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, fmt.Errorf("bridge: parse payload type: %w", err)
	}
	return uint8(pt), nil
}

// negotiateAudioPayloadType reads the PT the answer assigned to Opus/48000.
func negotiateAudioPayloadType(sdp string) (uint8, error) {
	match := audioRtpMap.FindStringSubmatch(sdp)
	if len(match) != 2 {
		return 0, errors.New("bridge: answer contains no Opus payload type")
	}
	pt, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, fmt.Errorf("bridge: parse audio payload type: %w", err)
	}
	return uint8(pt), nil
}

// videoCodec is the codec a session carries. codecAuto is only a request preference
// and must be resolved before constructing a media track or dialing an engine lane.
type videoCodec string

const (
	codecAuto videoCodec = "auto"
	codecH264 videoCodec = "h264"
	codecH265 videoCodec = "hevc"
	codecAV1  videoCodec = "av1"
)

// videoCodecFromQuery maps the optional codec query parameter onto a request preference.
func videoCodecFromQuery(raw string) videoCodec {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "hevc", "h265":
		return codecH265
	case "av1":
		return codecAV1
	case "h264":
		return codecH264
	default:
		// With no pin, intersect the full browser offer with the host's lanes
		// using the shared AV1, HEVC, H.264 preference order.
		return codecAuto
	}
}

// capability is the codec the bridge offers and packetizes.
func (c videoCodec) capability() webrtc.RTPCodecCapability {
	switch c {
	case codecH265:
		return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH265, ClockRate: h265ClockRate, SDPFmtpLine: h265Fmtp}
	case codecAV1:
		return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeAV1, ClockRate: av1ClockRate}
	default:
		return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: h264ClockRate, SDPFmtpLine: h264Fmtp}
	}
}

// clockRate is the RTP clock this codec timestamps with.
func (c videoCodec) clockRate() uint32 {
	switch c {
	case codecH265:
		return h265ClockRate
	case codecAV1:
		return av1ClockRate
	default:
		return h264ClockRate
	}
}

// rtpMapPattern is the SDP rtpmap line that proves an offer/answer carries this codec.
func (c videoCodec) rtpMapPattern() *regexp.Regexp {
	switch c {
	case codecH265:
		return h265RtpMap
	case codecAV1:
		return av1RtpMap
	default:
		return h264RtpMap
	}
}

// payloader packetizes the Annex B stream the engine sends into RTP payloads.
func (c videoCodec) payloader() rtp.Payloader {
	if c == codecH265 {
		return &codecs.H265Payloader{}
	}
	if c == codecAV1 {
		return &codecs.AV1Payloader{}
	}
	return &codecs.H264Payloader{}
}

// engineStream is the subset of engine.Client a viewer session drives. It is
// an interface so ownership tests can inject a pump/forwarder that blocks in a
// record write without a real engine socket.
type engineStream interface {
	Read(ctx context.Context) (nsli.Message, error)
	Ack(ctx context.Context, generation, sequence uint32) error
	SendInput(ctx context.Context, record []byte) error
	CloseNow()
}

// Session is one viewer peer connection.
type Session struct {
	id        string
	srv       *Server
	pc        *webrtc.PeerConnection
	video     *webrtc.TrackLocalStaticRTP
	sequencer rtp.Sequencer
	ssrc      uint32
	// audio is nil when the viewer did not offer Opus. A non-nil track is fed
	// from NSL1 type 8 Opus frames.
	audio            *webrtc.TrackLocalStaticRTP
	audioPayloadType uint8
	audioSequencer   rtp.Sequencer
	audioSSRC        uint32
	audioTimeline    audioRtpTimeline

	ctx    context.Context
	cancel context.CancelFunc

	payloadType uint8
	codec       videoCodec
	readOnly    bool
	startOnce   sync.Once

	mu sync.Mutex
	// remoteMu serializes the whole remote-input lifecycle: claim write + engine
	// switch, release (engine off then claim clear), heartbeat checks and session
	// teardown. Lock order is remoteMu -> mu; no path takes mu then remoteMu.
	remoteMu sync.Mutex
	// wantInput is set once the viewer cut over and released its WebSocket stream.
	wantInput bool
	// remoteClaimed reports whether this session owns (or must still clear) the
	// cross-process remote input claim. It is cleared only after a successful
	// store.Release; a failed release keeps it set so the heartbeat retries,
	// with the 3s lease as the final fallback. Guarded by mu.
	remoteClaimed bool
	// renewInFlight admits at most one renewal goroutine per session. A store
	// call that hangs forever would otherwise add one goroutine every tick.
	renewInFlight atomic.Bool
	inputDC       *webrtc.DataChannel
	eventsDC      *webrtc.DataChannel
	clipboardDC   *webrtc.DataChannel
	engineConn    engineStream
	// engineConnInput reports whether engineConn was dialed with TakeInput.
	// Guarded by mu. Forwarding requires both wantInput and this flag, so a
	// spectator connection installed during a claim cannot absorb records.
	engineConnInput bool
	// inputSendMu serializes DataChannel forwarding with the ownership flip in
	// releaseInput. It is never held while remoteMu is taken. A forwarder holds
	// it for at most inputSendTimeout now that the engine write lock honours the
	// caller's context; releaseInput additionally polls it with a deadline.
	inputSendMu   sync.Mutex
	clipboardMu   sync.Mutex
	lastClipboard string
	hasClipboard  bool
	lastKeyframe  time.Time
	// lastActivity is the last proof of life from the viewer side; the reaper closes
	// sessions that never show one.
	lastActivity              time.Time
	createdAt                 time.Time
	viewerID                  string
	clientIP                  string
	userAgent                 string
	timeline                  rtpTimeline
	sentFrames                atomic.Uint64
	sentPayloadBytes          atomic.Uint64
	receivedFrames            atomic.Uint64
	diagMu                    sync.Mutex
	lastFrameAt               time.Time
	lastCaptureUS             uint64
	maxHostFrameGapUs         int64
	maxCaptureFrameIntervalUs uint64
	maxBridgeWriteUs          int64
}

type sessionDiagnostics struct {
	bridgeWriteMsMax          *float64
	hostFrameGapMsMax         *float64
	captureFrameIntervalMsMax *float64
	engineMetrics             *engine.Metrics
}

func (s *Session) recordFrameTiming(captureUS uint64, receivedAt time.Time, writeDuration time.Duration) {
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	writeUs := writeDuration.Microseconds()
	if writeUs > s.maxBridgeWriteUs {
		s.maxBridgeWriteUs = writeUs
	}
	if !s.lastFrameAt.IsZero() {
		gapUs := receivedAt.Sub(s.lastFrameAt).Microseconds()
		if gapUs > s.maxHostFrameGapUs {
			s.maxHostFrameGapUs = gapUs
		}
	}
	s.lastFrameAt = receivedAt
	if captureUS > 0 {
		if s.lastCaptureUS > 0 && captureUS > s.lastCaptureUS {
			intervalUs := captureUS - s.lastCaptureUS
			if intervalUs > s.maxCaptureFrameIntervalUs {
				s.maxCaptureFrameIntervalUs = intervalUs
			}
		}
		s.lastCaptureUS = captureUS
	}
}

func (s *Session) snapshotDiagnostics(ctx context.Context) sessionDiagnostics {
	s.diagMu.Lock()
	writeUs := s.maxBridgeWriteUs
	gapUs := s.maxHostFrameGapUs
	captureIntervalUs := s.maxCaptureFrameIntervalUs
	s.maxBridgeWriteUs = 0
	s.maxHostFrameGapUs = 0
	s.maxCaptureFrameIntervalUs = 0
	s.diagMu.Unlock()

	var out sessionDiagnostics
	if writeUs > 0 {
		value := float64(writeUs) / 1000.0
		out.bridgeWriteMsMax = &value
	}
	if gapUs > 0 {
		value := float64(gapUs) / 1000.0
		out.hostFrameGapMsMax = &value
	}
	if captureIntervalUs > 0 {
		value := float64(captureIntervalUs) / 1000.0
		out.captureFrameIntervalMsMax = &value
	}
	if s.srv != nil && s.srv.opts.EnginePort > 0 {
		metricsCtx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
		defer cancel()
		if metrics, err := engine.FetchMetrics(metricsCtx, s.srv.opts.EnginePort, s.srv.opts.token()); err == nil {
			out.engineMetrics = &metrics
		}
	}
	return out
}

type sessionSummary struct {
	ID        string `json:"id"`
	ViewerID  string `json:"viewerId"`
	Codec     string `json:"codec"`
	IP        string `json:"ip"`
	UserAgent string `json:"userAgent"`
	OpenedAt  int64  `json:"openedAt"`
	Peer      string `json:"peer"`
}

func clientAddress(r *http.Request) string {
	if value := r.Header.Get("X-Desk-Client-IP"); value != "" {
		return value
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func (s *Server) handleListSessions(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	rows := make([]sessionSummary, 0, len(s.sessions))
	for _, session := range s.sessions {
		rows = append(rows, sessionSummary{ID: session.id, ViewerID: session.viewerID, Codec: string(session.codec),
			IP: session.clientIP, UserAgent: session.userAgent, OpenedAt: session.createdAt.UnixMilli(),
			Peer: session.clientIP})
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"sessions": rows})
}

// rtpTimeline survives engine stream reconnects within a peer session. Starting a
// new capture-time base for each stream makes RTP timestamps jump backwards at the
// exact moment a viewer claims control or the bridge requests a keyframe.
type rtpTimeline struct {
	lastCaptureUS uint64
	lastTimestamp uint32
}

func (t *rtpTimeline) next(captureUS uint64, clockRate uint32) uint32 {
	step := clockRate / 30
	if step == 0 {
		step = 1
	}
	if captureUS > 0 && t.lastCaptureUS > 0 && captureUS > t.lastCaptureUS {
		delta := (captureUS - t.lastCaptureUS) * uint64(clockRate) / 1_000_000
		if delta > 0 {
			step = uint32(delta)
		}
	}
	t.lastTimestamp += step
	t.lastCaptureUS = captureUS
	return t.lastTimestamp
}

// audioRtpTimeline advances an Opus RTP timestamp (48 kHz) without jumping when
// the engine stream reconnects and its capture clock restarts. Opus frames are
// fixed at 20 ms, so a missing or resetting capture clock still advances by
// audioFrameStep rather than stalling or running backwards.
type audioRtpTimeline struct {
	lastCaptureUS uint64
	lastTimestamp uint32
}

func (t *audioRtpTimeline) next(captureUS uint64) uint32 {
	step := uint32(audioFrameStep)
	if captureUS > 0 && t.lastCaptureUS > 0 && captureUS > t.lastCaptureUS {
		delta := (captureUS - t.lastCaptureUS) * uint64(audioSampleRate) / 1_000_000
		if delta > 0 {
			step = uint32(delta)
		}
	}
	t.lastTimestamp += step
	t.lastCaptureUS = captureUS
	return t.lastTimestamp
}

// touch records viewer-side activity. Video frames count: a viewer that only watches still
// receives them, so a passive session stays alive.
func (s *Session) touch() {
	s.mu.Lock()
	s.lastActivity = time.Now()
	s.mu.Unlock()
}

// idleFor reports how long the session has gone without activity.
func (s *Session) idleFor(now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastActivity.IsZero() {
		return 0
	}
	return now.Sub(s.lastActivity)
}

// StartReaper closes sessions that stopped showing signs of life. A viewer that crashes or
// loses its network without sending DELETE leaves a peer connection parked in a state that
// never reports failed, and its engine dial would otherwise hold a viewer slot forever.
func (s *Server) StartReaper(ctx context.Context) {
	timeout := s.opts.SessionIdleTimeout
	if timeout < 0 {
		return
	}
	if timeout == 0 {
		timeout = defaultSessionIdleTimeout
	}
	ticker := time.NewTicker(reapInterval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				s.reapIdle(now, timeout)
			}
		}
	}()
}

// ensureRemoteHeartbeat starts the lease renewal loop on the first claim. The
// loop renews only sessions that still own a claim and exits on Close.
func (s *Server) ensureRemoteHeartbeat() {
	if s.remote == nil {
		return
	}
	s.heartbeatOnce.Do(func() {
		go s.remoteHeartbeatLoop()
	})
}

// wakeRemoteHeartbeat asks the loop to renew now. It never blocks: one pending
// wake is enough, and a full channel already guarantees a renewal.
func (s *Server) wakeRemoteHeartbeat() {
	select {
	case s.heartbeatWake <- struct{}{}:
	default:
	}
}

func (s *Server) remoteHeartbeatLoop() {
	interval := s.remoteHeartbeatInterval
	if interval <= 0 {
		interval = remotestate.DefaultHeartbeatInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.heartbeatStop:
			return
		case <-s.heartbeatWake:
			s.heartbeatRemoteClaims()
		case <-ticker.C:
			s.heartbeatRemoteClaims()
		}
	}
}

// heartbeatRemoteClaims renews every active session in parallel.
//
// A single slow store call (cross-process lock, icacls, fsync) must not delay
// renewals for unrelated sessions, so each target gets its own goroutine. The
// round waits at most remoteHeartbeatBatchTimeout; any target still pending at
// that point has its input forwarding disabled immediately (fail closed). A
// renewal that returns after the deadline normally rechecks the gate and clears
// the claim it just refreshed. That recheck races the fail-closed gate flip: if
// the flip wins s.mu first, the renewal sees wantInput false and clears
// immediately. Only if the recheck reads wantInput true before the flip does
// the refreshed lease survive to the next round (one heartbeat interval later),
// which then sees the gate is off and clears it; input is already off in that
// window, so the delay is not a safety gap. Only a call that never returns is
// left to the 3s lease. Any store error fails closed inside renewRemoteClaim.
//
// A per-session in-flight flag admits at most one renewal goroutine per
// session: when a store call hangs for good, later rounds skip that session
// instead of adding a goroutine every tick. The result channel is buffered, so
// a late goroutine exits without leaking even after the round returns or Close
// fires.
func (s *Server) heartbeatRemoteClaims() {
	s.mu.Lock()
	targets := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		session.mu.Lock()
		active := session.wantInput || session.remoteClaimed
		session.mu.Unlock()
		// Claim the renewal slot before spawning. A hung renewal keeps the slot
		// until it returns, so the next round skips this session.
		if active && session.renewInFlight.CompareAndSwap(false, true) {
			targets = append(targets, session)
		}
	}
	s.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	timeout := s.remoteHeartbeatTimeout
	if timeout <= 0 {
		timeout = remoteHeartbeatBatchTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	done := make(chan *Session, len(targets))
	for _, session := range targets {
		go func(session *Session) {
			// Clear the slot before reporting completion: the next round may start
			// as soon as the round receives this result.
			defer func() {
				session.renewInFlight.Store(false)
				done <- session
			}()
			session.renewRemoteClaim(s.remote)
		}(session)
	}
	pending := make(map[*Session]struct{}, len(targets))
	for _, session := range targets {
		pending[session] = struct{}{}
	}
	for len(pending) > 0 {
		select {
		case session := <-done:
			delete(pending, session)
		case <-s.heartbeatStop:
			// Shutdown wins: the loop must not hold Close past its deadline.
			s.stopPendingInputForwarding(pending)
			return
		case <-timer.C:
			// A renewal may have completed between the timer firing and this
			// select. Drain those results first so a successful renewal is not
			// reported as a deadline miss (fail-closed is safe, but a spurious
			// disable right after a fresh claim costs the viewer control).
			s.drainRenewalResults(done, pending)
			if len(pending) == 0 {
				return
			}
			s.opts.Log.Warn("remote heartbeat round exceeded its deadline",
				"timeout", timeout, "sessions", len(pending))
			// The renewal calls cannot be cancelled, but forwarding can be
			// disabled immediately: those sessions must not keep injecting while
			// their lease may have lapsed. A returning renewal clears the claim
			// itself; only a never-returning call relies on lease expiry.
			s.stopPendingInputForwarding(pending)
			return
		}
	}
}

// drainRenewalResults consumes already-sent completion results without waiting.
// It narrows (but cannot eliminate) the timer-vs-done select race; the
// remaining window only ever fails closed.
func (s *Server) drainRenewalResults(done <-chan *Session, pending map[*Session]struct{}) {
	for {
		select {
		case session := <-done:
			delete(pending, session)
		default:
			return
		}
	}
}

// stopPendingInputForwarding is the deadline fail-closed path. It flips the
// DataChannel gate and detaches the input stream for sessions whose renewal did
// not finish, without waiting for the stuck store call or the release lock.
// close is asynchronous so one bad connection cannot extend the heartbeat
// round; the gate is already off, so no record can be forwarded meanwhile.
func (s *Server) stopPendingInputForwarding(pending map[*Session]struct{}) {
	for session := range pending {
		session.stopInputForwarding()
	}
}

// stopInputForwarding is the immediate fail-closed step: it flips the gate,
// detaches the input stream and starts the abort. It returns the detached
// connection so release paths can bound the in-flight record drain without
// holding remoteMu.
func (s *Session) stopInputForwarding() engineStream {
	s.mu.Lock()
	was := s.wantInput
	s.wantInput = false
	s.engineConnInput = false
	var conn engineStream
	if was {
		conn = s.engineConn
		s.engineConn = nil
	}
	s.mu.Unlock()
	if was && conn != nil {
		s.srv.closeEngineAsync(conn)
	}
	return conn
}

// closeEngineAsync aborts one engine stream without blocking the caller.
// Server.Close waits for these goroutines (see waitAsyncEngineCloses) so a
// graceful shutdown does not leave sockets half-closed; once closing starts,
// CloseNow runs inline because Wait is already in progress and no new Add may
// race it.
func (s *Server) closeEngineAsync(conn engineStream) {
	if s == nil {
		go conn.CloseNow()
		return
	}
	s.forwardCloseMu.Lock()
	if s.forwardCloseClosing {
		s.forwardCloseMu.Unlock()
		conn.CloseNow()
		return
	}
	s.forwardCloseWG.Add(1)
	s.forwardCloseMu.Unlock()
	go func() {
		defer s.forwardCloseWG.Done()
		conn.CloseNow()
	}()
}

// waitAsyncEngineCloses blocks new tracked closes and waits for the ones
// already started.
func (s *Server) waitAsyncEngineCloses() {
	s.forwardCloseMu.Lock()
	s.forwardCloseClosing = true
	s.forwardCloseMu.Unlock()
	s.forwardCloseWG.Wait()
}

// Close stops renewal and closes active sessions. It releases the remote input
// claims that teardown can reach: each session waits at most
// closeRemoteLockTimeout for remoteMu, so a renewal stuck inside a store call
// may leave its claim to the 3s lease instead. Waiting for remoteMu is itself
// blocking: teardown may block for that budget, and if a concurrent claim
// re-enabled input before it acquires the lock, teardown also runs a
// synchronous CloseNow under remoteMu (claimInput/releaseInput/renew call
// CloseNow synchronously while holding remoteMu). Those synchronous calls are
// not covered by the tracked async-close wait. waitAsyncEngineCloses only waits
// for the tracked CloseNow goroutines started by stopInputForwarding; it does
// not wait for synchronous CloseNow calls made under remoteMu or by a session's
// own wait goroutine. desk-rtc calls Close on parent death or SIGTERM so a
// graceful bridge exit does not leave the machine blocked until the lease
// expires. It is safe to call twice.
func (s *Server) Close() {
	s.heartbeatClosed.Do(func() { close(s.heartbeatStop) })
	s.mu.Lock()
	sessions := make([]*Session, 0, len(s.sessions))
	for id, session := range s.sessions {
		delete(s.sessions, id)
		sessions = append(sessions, session)
	}
	s.mu.Unlock()
	for _, session := range sessions {
		session.close()
	}
	s.waitAsyncEngineCloses()
}

// reapIdle closes every session that has been idle past the timeout and reports how many.
func (s *Server) reapIdle(now time.Time, timeout time.Duration) int {
	s.mu.Lock()
	stale := make([]*Session, 0, len(s.sessions))
	for id, session := range s.sessions {
		if session.idleFor(now) > timeout {
			stale = append(stale, session)
			delete(s.sessions, id)
		}
	}
	s.mu.Unlock()
	for _, session := range stale {
		s.opts.Log.Info("reaping idle session", "session", session.id, "idle", session.idleFor(now).Round(time.Second))
		session.close()
	}
	return len(stale)
}

// handleCloseSession ends a session the viewer dropped, releasing its engine connection
// instead of waiting for the peer connection to time out.
func (s *Server) handleCloseSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	session := s.sessions[id]
	delete(s.sessions, id)
	s.mu.Unlock()
	if session != nil {
		session.close()
	}
	w.WriteHeader(http.StatusNoContent)
}

// close ends the peer connection and the engine dial behind it. It also drops
// this session's remote input claim; callers that removed the session from the
// map must not leave the machine blocked until the lease expires.
func (s *Session) close() {
	s.teardownRemoteInput()
	s.cancel()
	if s.pc != nil {
		_ = s.pc.Close()
	}
}

// teardownRemoteInput is the terminal fail-closed path shared by close and
// peer-close. Input is turned off and drained first; the wait for remoteMu is
// bounded because a hung renewal may hold the lock inside a store call. If the
// lock cannot be acquired within the budget the claim file is left to its 3s
// lease instead of blocking teardown forever.
func (s *Session) teardownRemoteInput() {
	s.stopAndDrainInput()
	if s.tryLockRemote(closeRemoteLockTimeout) {
		_ = s.releaseRemoteClaimLocked()
		s.remoteMu.Unlock()
		return
	}
	// A claim may have raced the bounded wait and re-enabled input; make sure
	// the gate is off even though the claim cannot be cleared now.
	s.stopInputForwarding()
	if s.srv != nil && s.srv.opts.Log != nil {
		s.srv.opts.Log.Warn("teardown could not acquire the remote lock; claim left to lease expiry", "session", s.id)
	}
}

// tryLockRemote waits up to timeout for the remote-input lock. It exists so
// terminal teardown is not pinned by a renewal stuck inside the store.
func (s *Session) tryLockRemote(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if s.remoteMu.TryLock() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(lockPollInterval)
	}
}

// remoteHandlerTimeout returns the HTTP claim/release budget, honoring the test
// override on the owning server.
func (s *Session) remoteHandlerTimeout() time.Duration {
	if s.srv != nil && s.srv.remoteHandlerLockTimeout > 0 {
		return s.srv.remoteHandlerLockTimeout
	}
	return remoteHandlerLockTimeout
}

// releaseInput gives input ownership up by restarting the engine connection read-only.
//
// The input gate is flipped and the input-capable connection detached under mu
// before anything can block, so no DataChannel callback can forward another
// record after this point. CloseNow then aborts the stream before waiting: it
// unblocks a record write the engine client is sitting on, so the bounded drain
// below cannot inherit a wedged socket (or a pump ACK that still holds the
// client's write lock). The drain is capped at inputSendTimeout because
// forwardInput's own write budget is context-cancellable; the engine client
// needs no WebSocket closing handshake, whose 5s write + 5s read would
// otherwise outlive the 3s remote lease.
func (s *Session) releaseInput() {
	s.mu.Lock()
	was := s.wantInput
	s.wantInput = false
	var conn engineStream
	if was {
		// Only an input-owned connection is detached and aborted here. A
		// view-only release must leave the spectator stream untouched.
		s.engineConnInput = false
		conn = s.engineConn
		s.engineConn = nil
	}
	s.mu.Unlock()
	if !was || conn == nil {
		return
	}
	// CloseNow precedes the drain on purpose: draining first could inherit a
	// wedged socket write, which would blow the lease budget before the abort.
	// The trade-off is that a record already queued inside the engine client
	// (for example a release-all on blur) may be dropped; loopback makes that
	// rare, and input is being turned off anyway. See docs/rtc-bridge.md.
	conn.CloseNow()
	// A forwardInput that passed the gate before the flip may still be inside
	// SendInput; wait for it to leave, but never past the fail-closed budget.
	if !s.waitInputSendIdle(inputSendTimeout) {
		s.warnStuckInputRecord()
	}
}

// warnStuckInputRecord reports a writer that outlived CloseNow and the drain
// budget. The record cannot be forwarded again (gate off, stream aborted), but
// the warning is the only trace of a future regression in that bound.
func (s *Session) warnStuckInputRecord() {
	if s.srv != nil && s.srv.opts.Log != nil {
		s.srv.opts.Log.Warn("input record did not drain after CloseNow", "session", s.id)
	}
}

// waitInputSendIdle waits up to timeout for an in-flight record to leave
// forwardInput. A slot that is free at the deadline counts as idle.
func (s *Session) waitInputSendIdle(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if s.inputSendMu.TryLock() {
			s.inputSendMu.Unlock()
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(lockPollInterval)
	}
}

// claimInput switches the engine connection to input ownership by restarting it.
func (s *Session) claimInput() {
	s.mu.Lock()
	if s.wantInput {
		// Idempotent re-claim: keep the already input-capable connection.
		s.mu.Unlock()
		return
	}
	s.wantInput = true
	s.engineConnInput = false
	conn := s.engineConn
	s.engineConn = nil
	s.mu.Unlock()
	if conn == nil {
		return
	}
	// Closing the stream ends pump(); its reconnect loop then dials with TakeInput.
	// CloseNow avoids a closing handshake while remoteMu is held.
	conn.CloseNow()
}

var (
	// errSessionClosed means the viewer session ended before its claim could be
	// installed; the caller surfaces a conflict and never enables input.
	errSessionClosed = errors.New("bridge: viewer session is closing")
	// errRemoteStateUnavailable means the shared claim store is unusable.
	errRemoteStateUnavailable = errors.New("bridge: remote input state is unavailable")
	// errRemoteLockTimeout means another remote-input operation held remoteMu
	// past the HTTP handler budget. The handler answers 503 and must not clear
	// the claim: the in-flight claim/renewal remains authoritative.
	errRemoteLockTimeout = errors.New("bridge: timed out waiting for the remote input lock")
)

// claimRemoteInput installs the cross-process claim and switches the engine to
// input mode as one serialized sequence. It never leaves wantInput enabled
// without a live claim: any failure first drops input. Waiting for remoteMu is
// bounded so a stuck renewal cannot pin the viewer's HTTP request; a timeout
// returns errRemoteLockTimeout without touching state.
func (s *Session) claimRemoteInput(store remoteClaimStore) error {
	if !s.tryLockRemote(s.remoteHandlerTimeout()) {
		return errRemoteLockTimeout
	}
	defer s.remoteMu.Unlock()
	if store == nil {
		s.dropRemoteInputLocked(nil)
		return errRemoteStateUnavailable
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		s.dropRemoteInputLocked(store)
		return errSessionClosed
	}
	if _, err := store.Claim(s.id, os.Getpid()); err != nil {
		s.dropRemoteInputLocked(store)
		return err
	}
	s.mu.Lock()
	s.remoteClaimed = true
	s.mu.Unlock()
	// The session may have closed while the claim write was in flight.
	if s.ctx != nil && s.ctx.Err() != nil {
		s.dropRemoteInputLocked(store)
		return errSessionClosed
	}
	s.claimInput()
	return nil
}

// releaseRemoteInput serializes with claim/heartbeat and always turns engine
// input off before clearing the shared claim. A view-only session owns no
// claim, so it must not touch the store: closing a spectator must stay a
// no-op even when the state directory is unavailable. Returning an error means
// the file could not be cleared: input is already off, the ownership flag is
// kept so the heartbeat retries, and the lease still expires as the final
// fallback. The remoteMu wait is bounded; a timeout fails closed again and
// returns errRemoteLockTimeout.
func (s *Session) releaseRemoteInput() error {
	// Fail closed before waiting for remoteMu: a heartbeat may be inside a slow
	// store call while holding it, and the viewer must stop injecting now
	// rather than after that call returns. The bounded drain happens outside
	// remoteMu too, so a stuck writer cannot delay claim/heartbeat work.
	s.stopAndDrainInput()
	if !s.tryLockRemote(s.remoteHandlerTimeout()) {
		// The lock holder may have been a claim that re-enabled input while we
		// waited. Stop forwarding again without the lock; the claim file is left
		// to the heartbeat (which sees the gate off) or its lease.
		s.stopInputForwarding()
		return errRemoteLockTimeout
	}
	defer s.remoteMu.Unlock()
	return s.releaseRemoteClaimLocked()
}

// stopAndDrainInput turns forwarding off, aborts the input stream and waits at
// most inputSendTimeout for an in-flight record to leave forwardInput.
func (s *Session) stopAndDrainInput() {
	stopped := s.stopInputForwarding()
	if stopped != nil && !s.waitInputSendIdle(inputSendTimeout) {
		s.warnStuckInputRecord()
	}
}

// releaseRemoteClaimLocked turns input off again (a claim may have serialized
// ahead of the pre-flip) and clears the shared claim. The caller must hold
// remoteMu.
func (s *Session) releaseRemoteClaimLocked() error {
	s.releaseInput()
	var store remoteClaimStore
	if s.srv != nil {
		store = s.srv.remote
	}
	return s.clearRemoteClaimLocked(store, "failed to release the remote input claim")
}

// clearRemoteClaimLocked drops the shared claim after input is already off.
// The caller must hold remoteMu. On a store error the ownership flag stays set
// so the next heartbeat (or close) retries the release; the 3s lease remains
// the final fallback. A nil store has nothing to release, so the flag is
// cleared locally.
func (s *Session) clearRemoteClaimLocked(store remoteClaimStore, warning string) error {
	s.mu.Lock()
	hadClaim := s.remoteClaimed
	s.mu.Unlock()
	if !hadClaim {
		return nil
	}
	if store == nil {
		s.mu.Lock()
		s.remoteClaimed = false
		s.mu.Unlock()
		return nil
	}
	if _, err := store.Release(s.id); err != nil {
		if s.srv != nil && s.srv.opts.Log != nil {
			s.srv.opts.Log.Warn(warning, "session", s.id, "err", err)
		}
		return err
	}
	s.mu.Lock()
	s.remoteClaimed = false
	s.mu.Unlock()
	return nil
}

// dropRemoteInputLocked fails closed while remoteMu is held: input goes off
// before the claim is cleared. It is used for claim errors and closed sessions.
func (s *Session) dropRemoteInputLocked(store remoteClaimStore) {
	s.releaseInput()
	_ = s.clearRemoteClaimLocked(store, "failed to clear a stale remote input claim")
}

// renewRemoteClaim is the heartbeat's fail-closed check. It is called for every
// session with wantInput or remoteClaimed set; any inconsistent state or store
// error immediately drops engine input and requires a fresh claim.
func (s *Session) renewRemoteClaim(store remoteClaimStore) {
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	s.mu.Lock()
	wantInput := s.wantInput
	claimed := s.remoteClaimed
	s.mu.Unlock()
	if !wantInput && !claimed {
		return
	}
	if store == nil || !wantInput || !claimed {
		s.failClosedRemoteLocked(store, "input is active without a valid remote claim")
		return
	}
	if _, err := store.Heartbeat(s.id); err != nil {
		s.failClosedRemoteLocked(store, err.Error())
		return
	}
	// The heartbeat may have succeeded after a release or a round deadline
	// already turned input off (stopInputForwarding does not take remoteMu).
	// Clear the refreshed lease now instead of leaving it for another round.
	// This recheck narrows but cannot eliminate the race with the fail-closed
	// flip: if the flip wins s.mu first we clear here, but if we read wantInput
	// true just before it, the refreshed lease survives to the next round, which
	// then sees the gate off and clears it with input already off in between.
	s.mu.Lock()
	stillWanted := s.wantInput
	s.mu.Unlock()
	if !stillWanted {
		_ = s.clearRemoteClaimLocked(store, "failed to clear the remote input claim after a late renewal")
	}
}

func (s *Session) failClosedRemoteLocked(store remoteClaimStore, reason string) {
	s.releaseInput()
	_ = s.clearRemoteClaimLocked(store, "failed to clear the remote input claim after loss")
	s.srv.opts.Log.Warn("remote input claim lost; stopping viewer input", "session", s.id, "reason", reason)
}

func (s *Session) startStreams() {
	s.startOnce.Do(func() {
		go s.watchRTCP()
		go s.streamLoop()
	})
}

// installEngineConn rejects a dial made for an input mode that changed while the
// handshake was in flight. Otherwise a claim/release arriving during Dial can be
// lost because there was no connection yet for claimInput/releaseInput to close.
func (s *Session) installEngineConn(conn engineStream, dialingInput bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wantInput != dialingInput {
		return false
	}
	s.engineConn = conn
	s.engineConnInput = dialingInput
	return true
}

// detachEngineConn clears the session's pointer to conn, including its input
// mode flag, so the DataChannel gate stops forwarding immediately.
func (s *Session) detachEngineConn(conn engineStream) {
	s.mu.Lock()
	if s.engineConn == conn {
		s.engineConn = nil
		s.engineConnInput = false
	}
	s.mu.Unlock()
}

// wait tears the session down once its peer connection ends.
func (s *Session) wait() {
	<-s.ctx.Done()
	// Peer-close path uses the same ordering as an explicit release: engine
	// input goes off before the shared claim is cleared.
	s.teardownRemoteInput()
	s.mu.Lock()
	conn := s.engineConn
	s.engineConn = nil
	s.engineConnInput = false
	s.mu.Unlock()
	if conn != nil {
		conn.CloseNow()
	}
	_ = s.pc.Close()
	s.srv.mu.Lock()
	delete(s.srv.sessions, s.id)
	s.srv.mu.Unlock()
}

func (s *Session) attachDataChannel(dc *webrtc.DataChannel) {
	switch dc.Label() {
	case "input":
		dc.OnMessage(func(message webrtc.DataChannelMessage) {
			s.handleInputMessage(message.Data)
		})
		s.mu.Lock()
		s.inputDC = dc
		s.mu.Unlock()
	case "events":
		s.mu.Lock()
		s.eventsDC = dc
		s.mu.Unlock()
	case "clipboard":
		dc.OnMessage(func(message webrtc.DataChannelMessage) {
			s.handleClipboardMessage(message.Data)
		})
		s.mu.Lock()
		s.clipboardDC = dc
		s.mu.Unlock()
	}
}

// handleInputMessage is the DataChannel callback body, kept separate so tests
// exercise the same path the browser triggers (activity touch + forwarding).
func (s *Session) handleInputMessage(record []byte) {
	s.touch()
	s.forwardInput(record)
}

// forwardInput sends one record only while this session both wants input and
// has an input-capable engine connection installed. The second check after
// acquiring inputSendMu closes the race with releaseInput: a release flips
// wantInput and detaches the connection before it waits for in-flight writes,
// so a stale DataChannel cannot forward records after ownership is dropped.
// The engine client's write lock honours sendCtx, so this critical section is
// bounded by inputSendTimeout even when a pump ACK is stuck.
func (s *Session) forwardInput(record []byte) {
	if len(record) != nsli.InputRecordSize {
		return
	}
	s.inputSendMu.Lock()
	defer s.inputSendMu.Unlock()
	s.mu.Lock()
	conn := s.engineConn
	allowed := s.wantInput && s.engineConnInput
	s.mu.Unlock()
	if !allowed || conn == nil {
		return
	}
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	sendCtx, cancel := context.WithTimeout(ctx, inputSendTimeout)
	defer cancel()
	_ = conn.SendInput(sendCtx, record)
}

type clipboardRequest struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
	Text string `json:"text,omitempty"`
}

type clipboardResponse struct {
	Type  string `json:"type"`
	ID    string `json:"id,omitempty"`
	Text  string `json:"text,omitempty"`
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
}

// handleClipboardMessage is deliberately separate from the 16-byte input
// channel. Clipboard writes can take a few hundred milliseconds on Windows;
// serializing them here gives the viewer an acknowledgement before it sends
// the remote Ctrl/Cmd+V key chord.
func (s *Session) handleClipboardMessage(raw []byte) {
	var request clipboardRequest
	if err := json.Unmarshal(raw, &request); err != nil || request.ID == "" {
		return
	}
	if !s.canUseClipboard() {
		s.sendClipboardJSON(clipboardResponse{Type: request.Type + "Result", ID: request.ID, Error: "viewer does not hold input control"})
		return
	}
	go func() {
		if !s.canUseClipboard() {
			s.sendClipboardJSON(clipboardResponse{Type: request.Type + "Result", ID: request.ID, Error: "viewer does not hold input control"})
			return
		}
		ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		defer cancel()
		opts := engine.Options{Port: s.srv.opts.EnginePort, Token: s.srv.opts.token()}
		response := clipboardResponse{Type: request.Type + "Result", ID: request.ID}
		switch request.Type {
		case "set":
			response.OK = engine.SetClipboard(ctx, opts, request.Text) == nil
			if !response.OK {
				response.Error = "无法写入远端剪贴板"
			}
		case "get":
			text, err := engine.Clipboard(ctx, opts)
			if err != nil {
				response.Error = "无法读取远端剪贴板"
			} else {
				response.OK = true
				response.Text = text
			}
		default:
			return
		}
		s.sendClipboardJSON(response)
	}()
}

func (s *Session) canUseClipboard() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.readOnly && s.wantInput && s.remoteClaimed
}

func (s *Session) sendClipboardJSON(value clipboardResponse) {
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}
	s.mu.Lock()
	dc := s.clipboardDC
	s.mu.Unlock()
	if dc != nil && dc.ReadyState() == webrtc.DataChannelStateOpen {
		_ = dc.Send(raw)
	}
}

// watchRTCP turns viewer PLIs into a fresh keyframe by reconnecting the engine.
func (s *Session) watchRTCP() {
	senders := s.pc.GetSenders()
	if len(senders) == 0 {
		return
	}
	sender := senders[0]
	for {
		packets, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		for _, packet := range packets {
			if _, ok := packet.(*rtcp.PictureLossIndication); ok {
				s.requestKeyframe()
			}
		}
	}
}

func (s *Session) requestKeyframe() {
	s.mu.Lock()
	conn := s.engineConn
	if time.Since(s.lastKeyframe) < keyframeInterval {
		s.mu.Unlock()
		return
	}
	s.lastKeyframe = time.Now()
	s.mu.Unlock()

	// Closing the stream unblocks the pump, which reconnects; the first frame of
	// a new stream is always a keyframe. CloseNow avoids a closing handshake on
	// the hot PLI path.
	if conn != nil {
		conn.CloseNow()
	}
}

func (s *Session) streamLoop() {
	backoff := 200 * time.Millisecond
	var lastLogged time.Time
	for {
		if s.ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		wantInput := s.wantInput
		s.mu.Unlock()
		opts := engine.Options{
			Port:      s.srv.opts.EnginePort,
			Token:     s.srv.opts.token(),
			TakeInput: wantInput,
			Clipboard: true,
			Codec:     s.srv.streamCodec(s.codec),
			Audio:     s.audio != nil,
		}
		if !wantInput {
			// A spectator grant keeps the picture flowing while the WebSocket viewer still
			// owns input; dialing as owner here is refused for exactly that reason. The
			// engine admits a watch grant only on a spectator connection, and grants may
			// not request clipboard.
			if grant, grantErr := engine.MintWatchGrant(s.ctx, s.srv.opts.EnginePort, s.srv.opts.token(), watchGrantTTL); grantErr == nil {
				opts.Grant = grant.Token
				opts.View = true
				opts.Clipboard = false
			} else {
				s.srv.opts.Log.Warn("watch grant failed; dialing as owner", "session", s.id, "err", grantErr)
			}
		}
		conn, err := engine.Dial(s.ctx, opts)
		if err != nil {
			s.srv.opts.Log.Debug("engine dial (granted spectator) failed", "session", s.id, "err", err)
			// A grant is the reliable way in but it is not the only way: the engine also
			// admits a plain spectator connection, which needs no clipboard and no input.
			conn, err = engine.Dial(s.ctx, engine.Options{
				Port:  s.srv.opts.EnginePort,
				Token: s.srv.opts.token(),
				View:  true,
				Codec: opts.Codec,
				Audio: opts.Audio,
			})
			if err == nil && time.Since(lastLogged) > 3*time.Second {
				s.srv.opts.Log.Debug("streaming view-only over WebRTC", "session", s.id)
				lastLogged = time.Now()
			}
		}
		if err != nil {
			if time.Since(lastLogged) > 3*time.Second {
				s.srv.opts.Log.Warn("engine dial failed", "session", s.id, "err", err)
				lastLogged = time.Now()
			}
			select {
			case <-time.After(backoff):
			case <-s.ctx.Done():
				return
			}
			if backoff < 2*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 200 * time.Millisecond
		if !s.installEngineConn(conn, wantInput) {
			conn.CloseNow()
			continue
		}

		err = s.pump(conn)

		s.detachEngineConn(conn)
		conn.CloseNow()

		if s.ctx.Err() != nil {
			return
		}
		if err != nil {
			s.srv.opts.Log.Debug("engine stream ended", "session", s.id, "err", err)
		}
		select {
		case <-time.After(reconnectPause):
		case <-s.ctx.Done():
			return
		}
	}
}

// pump forwards engine messages until the stream ends.
func (s *Session) pump(conn engineStream) error {
	payloader := s.codec.payloader()
	var frames, events, audioEvents int
	s.srv.opts.Log.Info("rtc stream open", "session", s.id)
	defer func() {
		s.srv.opts.Log.Info("rtc stream closed", "session", s.id, "frames", frames, "events", events, "audio", audioEvents)
	}()
	for {
		message, err := conn.Read(s.ctx)
		if err != nil {
			return err
		}
		switch message.Type {
		case nsli.TypeVideo:
			video, err := nsli.ParseVideo(message.Payload)
			if err != nil {
				continue
			}
			receivedAt := time.Now()
			s.receivedFrames.Add(1)
			s.touch()
			payloads := payloader.Payload(rtpPayloadBudget, video.Data)
			if len(payloads) == 0 {
				continue
			}
			timestamp := s.timeline.next(video.CaptureUS, s.codec.clockRate())
			for index, payload := range payloads {
				packet := &rtp.Packet{
					Header: rtp.Header{
						Version:        2,
						PayloadType:    s.payloadType,
						SequenceNumber: s.sequencer.NextSequenceNumber(),
						Timestamp:      timestamp,
						SSRC:           s.ssrc,
						Marker:         index == len(payloads)-1,
					},
					Payload: payload,
				}
				if err := s.video.WriteRTP(packet); err != nil {
					return fmt.Errorf("write rtp: %w", err)
				}
				s.sentPayloadBytes.Add(uint64(len(payload)))
			}
			s.recordFrameTiming(video.CaptureUS, receivedAt, time.Since(receivedAt))
			frames++
			s.sentFrames.Add(1)
			if frames == 1 || frames%120 == 0 {
				s.srv.opts.Log.Info("rtc frame", "session", s.id, "count", frames, "bytes", len(video.Data),
					"parts", len(payloads), "pt", s.payloadType)
			}
			ackCtx, cancelAck := context.WithTimeout(s.ctx, ackSendTimeout)
			err = conn.Ack(ackCtx, message.Generation, message.Sequence)
			cancelAck()
			if err != nil {
				return err
			}
		case nsli.TypeAudio:
			audio, err := nsli.ParseAudio(message.Flags, message.Payload)
			if err != nil || len(audio.Data) == 0 {
				continue
			}
			// The bridge only negotiates Opus: PCM (flags bit 0) has no WebRTC
			// payload mapping here and would need a transcoder.
			if audio.PCM || s.audio == nil {
				continue
			}
			s.touch()
			timestamp := s.audioTimeline.next(audio.TimestampUS)
			if err := s.audio.WriteRTP(&rtp.Packet{
				Header: rtp.Header{
					Version:        2,
					PayloadType:    s.audioPayloadType,
					SequenceNumber: s.audioSequencer.NextSequenceNumber(),
					Timestamp:      timestamp,
					SSRC:           s.audioSSRC,
					Marker:         true,
				},
				Payload: audio.Data,
			}); err != nil {
				return fmt.Errorf("write audio rtp: %w", err)
			}
			if audioEvents == 0 || audioEvents%250 == 0 {
				s.srv.opts.Log.Debug("rtc audio", "session", s.id, "count", audioEvents+1, "bytes", len(audio.Data), "pt", s.audioPayloadType)
			}
			audioEvents++
		case nsli.TypeCursor, nsli.TypeClipboard, nsli.TypeAudioState:
			events++
			s.sendEvent(message)
			if message.Type == nsli.TypeClipboard {
				go s.forwardClipboard()
			}
		}
	}
}

// sendEvent forwards a cursor image or clipboard notice on the events channel.
func (s *Session) sendEvent(message nsli.Message) {
	s.mu.Lock()
	dc := s.eventsDC
	s.mu.Unlock()
	if dc == nil {
		return
	}
	raw := nsli.New(message.Type, message.Flags, message.Generation, message.Sequence, message.Payload)
	_ = dc.Send(raw)
}

// forwardClipboard resolves the type-7 notification into the actual text.
// screen-relay deliberately keeps type 7 empty, so a viewer must not mistake
// the notification itself for clipboard contents. Notifications may be
// coalesced or repeated; serialize reads and suppress identical text locally.
func (s *Session) forwardClipboard() {
	s.clipboardMu.Lock()
	defer s.clipboardMu.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	text, err := engine.Clipboard(ctx, engine.Options{
		Port:  s.srv.opts.EnginePort,
		Token: s.srv.opts.token(),
	})
	if err != nil {
		s.srv.opts.Log.Debug("读取远端剪贴板失败", "session", s.id, "err", err)
		return
	}
	s.mu.Lock()
	unchanged := s.hasClipboard && s.lastClipboard == text
	if !unchanged {
		s.lastClipboard = text
		s.hasClipboard = true
	}
	s.mu.Unlock()
	if unchanged {
		return
	}
	s.sendClipboardJSON(clipboardResponse{Type: "remote", Text: text, OK: true})
}

func newID() string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

func randomSSRC() uint32 {
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	value := uint32(buf[0])<<24 | uint32(buf[1])<<16 | uint32(buf[2])<<8 | uint32(buf[3])
	if value == 0 {
		value = 1
	}
	return value
}
