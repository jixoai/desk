// Package bridge terminates WebRTC for viewers and relays the engine's NSL1
// stream over it.
//
// A viewer posts an SDP offer, gets an answer, and receives one H.264 media
// track. Input travels on the "input" data channel; cursor images and
// clipboard notices travel on "events". The engine connection is re-opened to
// satisfy PLI (its first frame after a connection is always a keyframe).
package bridge

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"github.com/jixoai/desk/go/internal/engine"
	"github.com/jixoai/desk/go/internal/nsli"
)

const (
	// rtpPayloadBudget keeps each packet under 1200 bytes. 1500 overflows the
	// SRTP write path, and is above the safe MTU of most paths.
	rtpPayloadBudget = 1200
	// h264Fmtp matches what the engine's x264 encoder emits.
	h264Fmtp = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
	// h264ClockRate is the fixed RTP clock rate for video.
	h264ClockRate = 90000
	// keyframeInterval rate-limits PLI-driven engine reconnects.
	keyframeInterval = 500 * time.Millisecond
	// reconnectPause keeps a failing engine from spinning the loop.
	reconnectPause = 300 * time.Millisecond
	// offerLimit caps the SDP body we accept.
	offerLimit = 1 << 20
)

//go:embed viewer.html
var viewerHTML []byte

var h264RtpMap = regexp.MustCompile(`a=rtpmap:([0-9]+) H264/90000`)

// Options configures the bridge server.
type Options struct {
	EnginePort int
	Token      string
	ICEServers []webrtc.ICEServer
	Log        *slog.Logger
}

// Server terminates WebRTC sessions for viewers.
type Server struct {
	opts Options
	api  *webrtc.API

	mu       sync.Mutex
	sessions map[string]*Session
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
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   h264ClockRate,
			SDPFmtpLine: h264Fmtp,
		},
		PayloadType: 102,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		panic(fmt.Sprintf("bridge: register H264: %v", err))
	}
	return &Server{
		opts:     opts,
		api:      webrtc.NewAPI(webrtc.WithMediaEngine(mediaEngine)),
		sessions: make(map[string]*Session),
	}
}

// Handler serves signaling, ICE configuration and the fallback viewer page.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /offer", s.handleOffer)
	mux.HandleFunc("GET /ice", s.handleICE)
	mux.HandleFunc("GET /viewer", serveViewer)
	mux.HandleFunc("GET /{$}", serveViewer)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	// The agent forwards /__rtc/* from the relay tunnel; strip the prefix so one
	// route table serves both the proxied path and direct loopback access.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if trimmed, ok := strings.CutPrefix(r.URL.Path, "/__rtc"); ok {
			if trimmed == "" {
				trimmed = "/"
			}
			r.URL.Path = trimmed
		}
		mux.ServeHTTP(w, r)
	})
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
	_ = json.NewEncoder(w).Encode(map[string]any{"iceServers": s.opts.ICEServers})
}

func (s *Server) handleOffer(w http.ResponseWriter, r *http.Request) {
	offer, err := io.ReadAll(http.MaxBytesReader(w, r.Body, offerLimit))
	if err != nil {
		http.Error(w, "read offer: "+err.Error(), http.StatusBadRequest)
		return
	}

	pc, err := s.api.NewPeerConnection(webrtc.Configuration{ICEServers: s.opts.ICEServers})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
		MimeType:    webrtc.MimeTypeH264,
		ClockRate:   h264ClockRate,
		SDPFmtpLine: h264Fmtp,
	}, "video", "desk")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := pc.AddTrack(track); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	session := &Session{
		id:        newID(),
		srv:       s,
		pc:        pc,
		video:     track,
		sequencer: rtp.NewRandomSequencer(),
		ssrc:      randomSSRC(),
	}
	session.ctx, session.cancel = context.WithCancel(context.Background())

	pc.OnDataChannel(session.attachDataChannel)
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			s.opts.Log.Debug("peer connected", "session", session.id)
			session.startStreams()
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
	payloadType, err := negotiatePayloadType(local.SDP)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		session.cancel()
		return
	}
	session.payloadType = payloadType

	s.mu.Lock()
	s.sessions[session.id] = session
	s.mu.Unlock()
	s.opts.Log.Debug("offer answered", "session", session.id, "payload_type", payloadType, "remote", r.RemoteAddr)

	w.Header().Set("Content-Type", "application/sdp")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Desk-RTC-Session", session.id)
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(local.SDP))

	go session.wait()
}

// negotiatePayloadType reads the PT the answer actually assigned to H.264.
// Chrome commonly answers with a different dynamic PT than the one registered.
func negotiatePayloadType(sdp string) (uint8, error) {
	match := h264RtpMap.FindStringSubmatch(sdp)
	if len(match) != 2 {
		return 0, errors.New("bridge: answer contains no H.264 payload type")
	}
	pt, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, fmt.Errorf("bridge: parse payload type: %w", err)
	}
	return uint8(pt), nil
}

// Session is one viewer peer connection.
type Session struct {
	id        string
	srv       *Server
	pc        *webrtc.PeerConnection
	video     *webrtc.TrackLocalStaticRTP
	sequencer rtp.Sequencer
	ssrc      uint32

	ctx    context.Context
	cancel context.CancelFunc

	payloadType uint8
	startOnce   sync.Once

	mu         sync.Mutex
	inputDC    *webrtc.DataChannel
	eventsDC   *webrtc.DataChannel
	engineConn *engine.Client
	lastKeyframe time.Time
}

func (s *Session) startStreams() {
	s.startOnce.Do(func() {
		go s.watchRTCP()
		go s.streamLoop()
	})
}

// wait tears the session down once its peer connection ends.
func (s *Session) wait() {
	<-s.ctx.Done()
	s.mu.Lock()
	if s.engineConn != nil {
		s.engineConn.Close()
		s.engineConn = nil
	}
	s.mu.Unlock()
	_ = s.pc.Close()
	s.srv.mu.Lock()
	delete(s.srv.sessions, s.id)
	s.srv.mu.Unlock()
}

func (s *Session) attachDataChannel(dc *webrtc.DataChannel) {
	switch dc.Label() {
	case "input":
		dc.OnMessage(func(message webrtc.DataChannelMessage) {
			if len(message.Data) != nsli.InputRecordSize {
				return
			}
			s.mu.Lock()
			conn := s.engineConn
			s.mu.Unlock()
			if conn == nil {
				return
			}
			_ = conn.SendInput(s.ctx, message.Data)
		})
		s.mu.Lock()
		s.inputDC = dc
		s.mu.Unlock()
	case "events":
		s.mu.Lock()
		s.eventsDC = dc
		s.mu.Unlock()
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
	// a new stream is always a keyframe.
	if conn != nil {
		conn.Close()
	}
}

func (s *Session) streamLoop() {
	backoff := 200 * time.Millisecond
	var lastLogged time.Time
	for {
		if s.ctx.Err() != nil {
			return
		}
		conn, err := engine.Dial(s.ctx, engine.Options{
			Port:      s.srv.opts.EnginePort,
			Token:     s.srv.opts.Token,
			TakeInput: true,
			Clipboard: true,
		})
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
		s.mu.Lock()
		s.engineConn = conn
		s.mu.Unlock()

		err = s.pump(conn)

		s.mu.Lock()
		if s.engineConn == conn {
			s.engineConn = nil
		}
		s.mu.Unlock()
		conn.Close()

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
func (s *Session) pump(conn *engine.Client) error {
	payloader := &codecs.H264Payloader{}
	var lastTimestamp uint32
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
			payloads := payloader.Payload(rtpPayloadBudget, video.Data)
			if len(payloads) == 0 {
				continue
			}
			timestamp := lastTimestamp + h264ClockRate/30
			if video.CaptureUS > 0 {
				timestamp = uint32(video.CaptureUS * 9 / 100)
			}
			lastTimestamp = timestamp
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
			}
			if err := conn.Ack(s.ctx, message.Generation, message.Sequence); err != nil {
				return err
			}
		case nsli.TypeCursor, nsli.TypeClipboard:
			s.sendEvent(message)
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
