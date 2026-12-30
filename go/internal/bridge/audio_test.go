package bridge

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/jixoai/desk/go/internal/nsli"
)

const opusAnswerSDP = "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2\r\na=fmtp:111 minptime=10;useinbandfec=1\r\n"

func TestOfferHasOpusAndNegotiatesAudioPayloadType(t *testing.T) {
	if !offerHasOpus([]byte("m=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2\r\n")) {
		t.Fatal("Opus offer was not recognised")
	}
	if offerHasOpus([]byte(h264Offer)) {
		t.Fatal("video-only offer must not advertise Opus")
	}
	pt, err := negotiateAudioPayloadType(opusAnswerSDP)
	if err != nil || pt != 111 {
		t.Fatalf("audio payload type = %d, %v; want 111", pt, err)
	}
	if _, err := negotiateAudioPayloadType(h264Offer); err == nil {
		t.Fatal("video-only SDP must not produce an audio payload type")
	}
}

// A viewer that offers Opus gets a send-only audio track alongside the video
// track; the answer must carry the Opus media section the browser decodes.
func TestOfferWithOpusNegotiatesAudioTrack(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"lanes":[{"codec":"h264","hardware":true}],"audio":true,"audio_info":{"output":true}}`)
	}))
	defer upstream.Close()

	server := New(Options{
		EnginePort: enginePortFromURL(t, upstream.URL),
		StateDir:   t.TempDir(),
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	handler := server.Handler()

	viewer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(viewer)
	if err := viewer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-time.After(10 * time.Second):
		t.Fatal("viewer ICE gathering did not finish")
	}
	local := viewer.LocalDescription()

	request := httptest.NewRequest(http.MethodPost, "/offer?codec=h264&view=watch", strings.NewReader(local.SDP))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("offer = %d: %s", recorder.Code, recorder.Body.String())
	}
	answer := recorder.Body.String()
	if !strings.Contains(answer, "m=audio") || !strings.Contains(strings.ToLower(answer), "opus/48000") {
		t.Fatalf("answer omitted the Opus audio section:\n%s", answer)
	}
	sessionID := recorder.Header().Get("X-Desk-RTC-Session")
	server.mu.Lock()
	session := server.sessions[sessionID]
	server.mu.Unlock()
	if session == nil || session.audio == nil {
		t.Fatal("session did not attach an audio track")
	}
	pt, err := negotiateAudioPayloadType(answer)
	if err != nil {
		t.Fatal(err)
	}
	if session.audioPayloadType != pt {
		t.Fatalf("session audio PT = %d, answer PT = %d", session.audioPayloadType, pt)
	}
}

// A browser that does not offer Opus still gets video and control channels.
func TestOfferWithoutOpusStaysVideoOnly(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"lanes":[{"codec":"h264","hardware":true}],"audio":true,"audio_info":{"output":true}}`)
	}))
	defer upstream.Close()

	server := New(Options{
		EnginePort: enginePortFromURL(t, upstream.URL),
		StateDir:   t.TempDir(),
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	handler := server.Handler()

	viewer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(viewer)
	if err := viewer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-time.After(10 * time.Second):
		t.Fatal("viewer ICE gathering did not finish")
	}
	local := viewer.LocalDescription()

	request := httptest.NewRequest(http.MethodPost, "/offer?codec=h264&view=watch", strings.NewReader(local.SDP))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("offer = %d: %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "m=audio") {
		t.Fatalf("video-only offer produced an audio section:\n%s", recorder.Body.String())
	}
	sessionID := recorder.Header().Get("X-Desk-RTC-Session")
	server.mu.Lock()
	session := server.sessions[sessionID]
	server.mu.Unlock()
	if session == nil || session.audio != nil {
		t.Fatal("video-only session must not attach an audio track")
	}
}

func TestAudioRTPTimelineAdvancesAcrossReconnect(t *testing.T) {
	var timeline audioRtpTimeline
	first := timeline.next(1_000_000)
	second := timeline.next(1_020_000)
	if got := second - first; got != audioFrameStep {
		t.Fatalf("audio timestamp delta = %d, want %d", got, audioFrameStep)
	}
	// The engine stream reconnects and restarts its capture clock: the session
	// timeline must keep advancing by one 20 ms frame, not jump or stall.
	afterReconnect := timeline.next(50_000)
	if got := afterReconnect - second; got != audioFrameStep {
		t.Fatalf("post-reconnect audio timestamp delta = %d, want %d", got, audioFrameStep)
	}
	missing := timeline.next(0)
	if got := missing - afterReconnect; got != audioFrameStep {
		t.Fatalf("audio timestamp without clock delta = %d, want %d", got, audioFrameStep)
	}
}

func TestPumpForwardsOpusAudioAndSkipsPCM(t *testing.T) {
	writer := &recordingTrackWriter{}
	trackContext := fakeTrackLocalContext{codec: webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeOpus, ClockRate: audioSampleRate, Channels: 2, SDPFmtpLine: audioFmtp,
		},
		PayloadType: 111,
	}, writer: writer}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeOpus, ClockRate: audioSampleRate, Channels: 2, SDPFmtpLine: audioFmtp,
	}, "audio", "desk")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := track.Bind(trackContext); err != nil {
		t.Fatal(err)
	}

	stream := &fakeEngineStream{messages: []nsli.Message{
		nsliMessage(nsli.TypeAudio, 0, 1, 1, audioPayload(1000, []byte{0xf8, 0xff, 0xfe})),
		nsliMessage(nsli.TypeAudio, nsli.FlagPCM, 1, 2, audioPayload(2000, []byte{1, 2, 3, 4})),
		nsliMessage(nsli.TypeAudio, 0, 1, 3, audioPayload(21000, []byte{0xaa, 0xbb})),
	}}
	session := &Session{
		id:               "audio-pump",
		srv:              &Server{opts: Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}},
		ctx:              contextWithCancel(t),
		audio:            track,
		audioPayloadType: 111,
		audioSequencer:   &fixedSequencer{next: 7},
		audioSSRC:        0x1234,
	}
	err = session.pump(stream)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("pump error = %v, want EOF sentinel", err)
	}
	if len(writer.packets) != 2 {
		t.Fatalf("forwarded audio packets = %d, want 2 (PCM frame skipped)", len(writer.packets))
	}
	first := writer.packets[0].packet
	if first.PayloadType != 111 || first.SSRC != 0x1234 || first.Timestamp != audioFrameStep || string(first.Payload) != string([]byte{0xf8, 0xff, 0xfe}) {
		t.Fatalf("first audio packet = %+v payload=%x", first, first.Payload)
	}
	second := writer.packets[1].packet
	if got := second.Timestamp - first.Timestamp; got != audioFrameStep {
		t.Fatalf("second audio timestamp delta = %d, want %d", got, audioFrameStep)
	}
	if first.SequenceNumber != 7 || !first.Marker {
		t.Fatalf("first audio header = %+v", first)
	}
}

func nsliMessage(typ uint8, flags uint16, generation, sequence uint32, payload []byte) nsli.Message {
	return nsli.Message{
		Header:  nsli.Header{Type: typ, Flags: flags, Generation: generation, Sequence: sequence, Length: uint32(len(payload))},
		Payload: payload,
	}
}

func audioPayload(timestampUS uint64, data []byte) []byte {
	payload := make([]byte, 8+len(data))
	for index := 0; index < 8; index++ {
		payload[7-index] = byte(timestampUS >> (8 * index))
	}
	copy(payload[8:], data)
	return payload
}

type fakeEngineStream struct {
	messages []nsli.Message
	index    int
}

func (f *fakeEngineStream) Read(context.Context) (nsli.Message, error) {
	if f.index >= len(f.messages) {
		return nsli.Message{}, io.EOF
	}
	message := f.messages[f.index]
	f.index++
	return message, nil
}

func (f *fakeEngineStream) Ack(context.Context, uint32, uint32) error { return nil }
func (f *fakeEngineStream) SendInput(context.Context, []byte) error   { return nil }
func (f *fakeEngineStream) CloseNow()                                 {}

type fixedSequencer struct{ next uint16 }

func (f *fixedSequencer) NextSequenceNumber() uint16 {
	value := f.next
	f.next++
	return value
}

func (f *fixedSequencer) RollOverCount() uint64 { return 0 }

type recordedPacket struct {
	packet rtp.Packet
}

type recordingTrackWriter struct {
	packets []recordedPacket
}

func (w *recordingTrackWriter) WriteRTP(header *rtp.Header, payload []byte) (int, error) {
	packet := rtp.Packet{Header: *header, Payload: append([]byte(nil), payload...)}
	w.packets = append(w.packets, recordedPacket{packet: packet})
	return len(payload), nil
}

func (w *recordingTrackWriter) Write(raw []byte) (int, error) {
	var packet rtp.Packet
	if err := packet.Unmarshal(raw); err != nil {
		return 0, err
	}
	w.packets = append(w.packets, recordedPacket{packet: packet})
	return len(raw), nil
}

type fakeTrackLocalContext struct {
	codec  webrtc.RTPCodecParameters
	writer webrtc.TrackLocalWriter
}

func (f fakeTrackLocalContext) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{f.codec}
}
func (f fakeTrackLocalContext) HeaderExtensions() []webrtc.RTPHeaderExtensionParameter { return nil }
func (f fakeTrackLocalContext) SSRC() webrtc.SSRC                                      { return 0x1234 }
func (f fakeTrackLocalContext) SSRCRetransmission() webrtc.SSRC                        { return 0 }
func (f fakeTrackLocalContext) SSRCForwardErrorCorrection() webrtc.SSRC                { return 0 }
func (f fakeTrackLocalContext) WriteStream() webrtc.TrackLocalWriter                   { return f.writer }
func (f fakeTrackLocalContext) ID() string                                             { return "audio-test" }
func (f fakeTrackLocalContext) RTCPReader() interceptor.RTCPReader                     { return nil }

func contextWithCancel(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

// TestAudioFlowsFromEngineToViewerOverRTC drives the whole path: a viewer offers
// video+audio, the bridge answers with an Opus track, the session dials the fake
// engine with audio=1, and engine type-8 Opus frames arrive as RTP on the real
// viewer PeerConnection.
func TestAudioFlowsFromEngineToViewerOverRTC(t *testing.T) {
	fakeEngine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/capabilities":
			_, _ = io.WriteString(w, `{"lanes":[{"codec":"h264","hardware":true}],"audio":true,"audio_info":{"output":true}}`)
		case "/stream":
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"nsl1"}})
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "test done")
			for index := 0; index < 8; index++ {
				timestamp := uint64(1_000_000 + index*20_000)
				payload := audioPayload(timestamp, []byte{byte(0xf8 + index), 0xff, 0xfe})
				message := nsli.New(nsli.TypeAudio, 0, 5, uint32(index+1), payload)
				if err := conn.Write(r.Context(), websocket.MessageBinary, message); err != nil {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			// Hold the stream open until the session closes it.
			_, _, _ = conn.Read(r.Context())
		default:
			http.NotFound(w, r)
		}
	}))
	defer fakeEngine.Close()

	server := New(Options{
		EnginePort: enginePortFromURL(t, fakeEngine.URL),
		StateDir:   t.TempDir(),
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(server.Close)
	handler := server.Handler()

	viewer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	audioTrackChan := make(chan *webrtc.TrackRemote, 1)
	viewer.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if track.Kind() == webrtc.RTPCodecTypeAudio {
			select {
			case audioTrackChan <- track:
			default:
			}
		}
	})
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(viewer)
	if err := viewer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-time.After(10 * time.Second):
		t.Fatal("viewer ICE gathering did not finish")
	}
	local := viewer.LocalDescription()
	request := httptest.NewRequest(http.MethodPost, "/offer?codec=h264&view=watch", strings.NewReader(local.SDP))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("offer = %d: %s", recorder.Code, recorder.Body.String())
	}
	if err := viewer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: recorder.Body.String()}); err != nil {
		t.Fatal(err)
	}

	connected := make(chan struct{})
	go func() {
		for {
			if viewer.ConnectionState() == webrtc.PeerConnectionStateConnected {
				close(connected)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatalf("viewer did not connect: %s", viewer.ConnectionState())
	}
	var track *webrtc.TrackRemote
	select {
	case track = <-audioTrackChan:
	case <-time.After(10 * time.Second):
		t.Fatal("viewer never received the audio track")
	}
	type packetResult struct {
		packet *rtp.Packet
		err    error
	}
	packets := make(chan packetResult, 8)
	go func() {
		for {
			packet, _, err := track.ReadRTP()
			packets <- packetResult{packet: packet, err: err}
			if err != nil {
				return
			}
		}
	}()
	var first *rtp.Packet
	seen := 0
	deadline := time.After(10 * time.Second)
	for seen < 2 {
		select {
		case result := <-packets:
			if result.err != nil {
				t.Fatalf("read audio RTP: %v", result.err)
			}
			if seen == 0 {
				first = result.packet
			} else if delta := result.packet.Timestamp - first.Timestamp; delta != audioFrameStep {
				t.Fatalf("audio RTP timestamp delta = %d, want %d", delta, audioFrameStep)
			}
			seen++
		case <-deadline:
			t.Fatalf("received %d audio packets, want 2", seen)
		}
	}
	if first.PayloadType != uint8(track.Codec().PayloadType) || len(first.Payload) != 3 || first.Payload[0] != 0xf8 {
		t.Fatalf("first audio packet = %+v payload=%x", first, first.Payload)
	}
}

// An engine that reports audio disabled must not advertise an audio track: the
// viewer would show a live track that never produces packets.
func TestOfferWithOpusStaysVideoOnlyWhenEngineHasNoAudio(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"lanes":[{"codec":"h264","hardware":true}],"audio":false,"audio_info":{"output":false}}`)
	}))
	defer upstream.Close()

	server := New(Options{
		EnginePort: enginePortFromURL(t, upstream.URL),
		StateDir:   t.TempDir(),
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	handler := server.Handler()

	viewer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(viewer)
	if err := viewer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-time.After(10 * time.Second):
		t.Fatal("viewer ICE gathering did not finish")
	}
	request := httptest.NewRequest(http.MethodPost, "/offer?codec=h264&view=watch", strings.NewReader(viewer.LocalDescription().SDP))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("offer = %d: %s", recorder.Code, recorder.Body.String())
	}
	// Pion mirrors the offered audio m-section, but without AddTrack there is
	// no msid/ssrc and no bindable audio track: the viewer never sees a track.
	if strings.Contains(recorder.Body.String(), "a=msid:desk audio") {
		t.Fatalf("engine without audio still advertised an audio track:\n%s", recorder.Body.String())
	}
	sessionID := recorder.Header().Get("X-Desk-RTC-Session")
	server.mu.Lock()
	session := server.sessions[sessionID]
	server.mu.Unlock()
	if session == nil || session.audio != nil {
		t.Fatal("session attached audio even though the engine reported no audio output")
	}
}
