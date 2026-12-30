package bridge

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/webrtc/v4"

	"github.com/jixoai/desk/go/internal/engine"
	"github.com/jixoai/desk/go/internal/nsli"
)

// enginePortFromURL extracts the loopback port of a test engine.
func enginePortFromURL(t *testing.T, raw string) int {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	_, portText, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestICEEndpointSerializesNoServersAsArray(t *testing.T) {
	server := New(Options{EnginePort: 1, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/ice", nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"iceServers":[]`) {
		t.Fatalf("ICE response = %d %s, want an empty server array", recorder.Code, recorder.Body.String())
	}
}

// TestViewerOfferStillNegotiatesMediaAndDataChannels proves task 2.3 beyond
// route registration: a real viewer offer reaches the bridge, is answered with
// a sendonly video track and an SCTP data channel section, and the resulting
// session is visible and closable through the existing routes. Remote input
// ownership lives beside this path and must not disturb it.
func TestViewerOfferStillNegotiatesMediaAndDataChannels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"lanes":[{"codec":"h264","hardware":true}]}`)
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
	for _, label := range []string{"input", "events", "clipboard"} {
		if _, err := viewer.CreateDataChannel(label, nil); err != nil {
			t.Fatal(err)
		}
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
	if local == nil || local.SDP == "" {
		t.Fatal("viewer produced an empty offer")
	}

	request := httptest.NewRequest(http.MethodPost, "/offer?codec=h264&view=watch", strings.NewReader(local.SDP))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("offer = %d: %s", recorder.Code, recorder.Body.String())
	}
	answer := recorder.Body.String()
	if !strings.Contains(answer, "m=video") || !strings.Contains(answer, "H264/90000") {
		t.Fatalf("answer lost the video media section:\n%s", answer)
	}
	if !strings.Contains(answer, "m=application") {
		t.Fatalf("answer lost the data-channel media section:\n%s", answer)
	}
	if got := recorder.Header().Get("X-Desk-RTC-Session"); got == "" {
		t.Fatal("answer did not report a session id")
	}
	sessionID := recorder.Header().Get("X-Desk-RTC-Session")
	server.mu.Lock()
	session := server.sessions[sessionID]
	server.mu.Unlock()
	if session == nil || !session.readOnly {
		t.Fatal("watch-only offer did not create a read-only session")
	}
	claim := httptest.NewRecorder()
	handler.ServeHTTP(claim, httptest.NewRequest(http.MethodPost, "/sessions/"+sessionID+"/claim", nil))
	if claim.Code != http.StatusForbidden {
		t.Fatalf("watch-only claim = %d %s, want 403", claim.Code, claim.Body.String())
	}

	list := httptest.NewRecorder()
	handler.ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/sessions", nil))
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), sessionID) {
		t.Fatalf("session list = %d %s", list.Code, list.Body.String())
	}

	closeRecorder := httptest.NewRecorder()
	handler.ServeHTTP(closeRecorder, httptest.NewRequest(http.MethodDelete, "/sessions/"+sessionID, nil))
	if closeRecorder.Code != http.StatusNoContent {
		t.Fatalf("delete session = %d", closeRecorder.Code)
	}
}

// TestInputForwardingStopsAfterRelease exercises the real engine client: a
// record reaches an input-capable stream through the same callback body the
// DataChannel registers, and after release the detached connection cannot
// accept another record even though the callback is still registered. This is
// the stale-input guard from the ownership work.
func TestInputForwardingStopsAfterRelease(t *testing.T) {
	records := make(chan []byte, 4)
	websocketServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"nsl1"}})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "test done")
		// A generation-bearing message lets Client.SendInput address the stream.
		if err := conn.Write(r.Context(), websocket.MessageBinary,
			nsli.New(nsli.TypeVideo, 0, 7, 1, make([]byte, 12))); err != nil {
			return
		}
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			select {
			case records <- data:
			default:
			}
		}
	}))
	defer websocketServer.Close()

	conn, err := engine.Dial(context.Background(), engine.Options{Port: enginePortFromURL(t, websocketServer.URL)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if _, err := conn.Read(context.Background()); err != nil {
		t.Fatalf("read engine generation: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &Session{
		id:        "viewer-input",
		srv:       &Server{opts: Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}},
		ctx:       ctx,
		cancel:    cancel,
		wantInput: true,
	}
	if !session.installEngineConn(conn, true) {
		t.Fatal("input connection was not installed")
	}

	record := make([]byte, nsli.InputRecordSize)
	record[0] = nsli.InputKeyDown
	record[2] = 0x04 // HID usage "a"
	session.handleInputMessage(record)
	select {
	case data := <-records:
		message, err := nsli.Parse(data)
		if err != nil || message.Type != nsli.TypeInput || len(message.Payload) != len(record) {
			t.Fatalf("forwarded record = %+v err=%v", message, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("input record did not reach the engine")
	}

	session.releaseInput()
	session.handleInputMessage(record)
	select {
	case data := <-records:
		t.Fatalf("record was forwarded after release: %x", data)
	case <-time.After(200 * time.Millisecond):
	}
}
