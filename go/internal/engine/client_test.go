package engine

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jixoai/desk/go/internal/nsli"
)

func TestSingleCodecFromTopLevelEncoder(t *testing.T) {
	for _, tc := range []struct{ codec, encoder, want string }{
		{codec: "hevc", encoder: "videotoolbox", want: "hevc"},
		{encoder: "hevc_videotoolbox", want: "hevc"},
		{encoder: "h265_nvenc", want: "hevc"},
		{encoder: "av1_nvenc", want: "av1"},
		{encoder: "libsvtav1", want: "av1"},
		{encoder: "x264", want: "h264"},
		{encoder: "videotoolbox", want: "h264"},
		{encoder: "", want: "h264"},
	} {
		if got := (Capabilities{Codec: tc.codec, Encoder: tc.encoder}).SingleCodec(); got != tc.want {
			t.Errorf("SingleCodec(codec=%q, encoder=%q) = %q, want %q", tc.codec, tc.encoder, got, tc.want)
		}
	}
}

// The engine rejects any /stream target whose flags are not strictly ascending, so the
// exact order of this string is part of the protocol, not a formatting preference.
func TestStreamQueryKeepsEngineFlagOrder(t *testing.T) {
	cases := []struct {
		name string
		opts Options
		want string
	}{
		{"spectator", Options{View: true, Codec: "hevc"}, "view=1&codec=hevc"},
		{"owner without codec", Options{TakeInput: true, Clipboard: true}, "take=1&clipboard=1"},
		{"owner with codec", Options{TakeInput: true, Clipboard: true, Codec: "h264"}, "take=1&clipboard=1&codec=h264"},
		{"spectator without clipboard", Options{View: true}, "view=1"},
		{"audio sits between clipboard and codec", Options{TakeInput: true, Clipboard: true, Audio: true, Codec: "hevc"}, "take=1&clipboard=1&audio=1&codec=hevc"},
		{"spectator audio keeps audio before codec", Options{View: true, Audio: true, Codec: "h264"}, "view=1&audio=1&codec=h264"},
		{"nothing", Options{}, ""},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := streamQuery(test.opts); got != test.want {
				t.Errorf("streamQuery(%s) = %q, want %q", test.name, got, test.want)
			}
		})
	}
}

// A query the engine will parse must never repeat or descend; this catches a future edit
// that reintroduces alphabetical sorting.
func TestStreamQueryNeverDescends(t *testing.T) {
	order := map[string]int{"view=1": 0, "take=1": 1, "clipboard=1": 2}
	for _, opts := range []Options{
		{View: true, Codec: "hevc"},
		{TakeInput: true, Clipboard: true, Codec: "h264"},
		{TakeInput: true, Clipboard: true},
	} {
		query := streamQuery(opts)
		last := -1
		for _, flag := range splitFlags(query) {
			index, ok := order[flag]
			if !ok {
				index = 5
			}
			if index <= last {
				t.Fatalf("query %q has flags out of order at %q", query, flag)
			}
			last = index
		}
	}
}

func splitFlags(query string) []string {
	if query == "" {
		return nil
	}
	var flags []string
	start := 0
	for i := 0; i <= len(query); i++ {
		if i == len(query) || query[i] == '&' {
			flags = append(flags, query[start:i])
			start = i + 1
		}
	}
	return flags
}

func TestDialRetriesLegacyEngineWithoutDefaultH264Flag(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 2)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.RawQuery
		if strings.Contains(r.URL.RawQuery, "codec=") {
			http.Error(w, "unsupported stream flag", http.StatusBadRequest)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"nsl1"}})
		if err != nil {
			return
		}
		_ = conn.Close(websocket.StatusNormalClosure, "test complete")
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	port := listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, err := Dial(ctx, Options{Port: port, View: true, Codec: "h264"})
	if err != nil {
		t.Fatalf("Dial() legacy fallback: %v", err)
	}
	client.Close()

	if got := <-requests; got != "view=1&codec=h264" {
		t.Fatalf("first query = %q, want explicit H.264", got)
	}
	if got := <-requests; got != "view=1" {
		t.Fatalf("retry query = %q, want legacy default H.264", got)
	}
}

func TestDialDoesNotDropNonDefaultCodecOnBadRequest(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 2)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.RawQuery
		http.Error(w, "unsupported stream flag", http.StatusBadRequest)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	port := listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := Dial(ctx, Options{Port: port, View: true, Codec: "hevc"}); err == nil {
		t.Fatal("Dial() unexpectedly accepted a non-default codec")
	}
	if got := <-requests; got != "view=1&codec=hevc" {
		t.Fatalf("query = %q, want HEVC to remain explicit", got)
	}
}

func TestClipboardHTTPUsesEngineAPIAndBearerToken(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("authorization = %q, want bearer token", got)
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"remote text"}`))
		case http.MethodPost:
			if got := r.Header.Get("Content-Type"); got != "application/octet-stream" {
				t.Errorf("content type = %q", got)
			}
			body, _ := io.ReadAll(r.Body)
			if string(body) != "local text" {
				t.Errorf("clipboard body = %q", body)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"length":10}`))
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	port := listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	text, err := Clipboard(ctx, Options{Port: port, Token: "secret"})
	if err != nil || text != "remote text" {
		t.Fatalf("Clipboard() = %q, %v", text, err)
	}
	if err := SetClipboard(ctx, Options{Port: port, Token: "secret"}, "local text"); err != nil {
		t.Fatalf("SetClipboard() = %v", err)
	}
}

// A write waiting for the pump's ACK lock must honour its caller's deadline.
// Ownership releases budget one second; inheriting the websocket write timeout
// (10s) would make the remote-input fail-closed bound fictional.
func TestWriteLockAcquisitionHonoursContext(t *testing.T) {
	client := &Client{}
	// Simulate a pump ACK holding the write lock with a wedged socket.
	if err := client.writeLock.lock(context.Background()); err != nil {
		t.Fatalf("prime write lock: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := client.write(ctx, []byte{1})
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("write acquired a held lock after its context expired")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("write error = %v, want context deadline", err)
	}
	if elapsed > time.Second {
		t.Fatalf("write waited %s for the lock, want a context-bounded wait", elapsed)
	}
	client.writeLock.unlock()

	// A timed-out acquisition must not consume the token.
	if err := client.writeLock.lock(context.Background()); err != nil {
		t.Fatalf("lock after cancelled acquisition: %v", err)
	}
	client.writeLock.unlock()
}

// Concurrent engine reads and DataChannel-driven input writes share the
// generation field. Run under -race in CI: the first generation-bearing frame
// lands while SendInput is already reading the (not yet known) generation.
func TestConcurrentReadAndSendInputIsRaceFree(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	accepted := make(chan struct{})
	releaseFirst := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"nsl1"}})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "test complete")
		close(accepted)
		<-releaseFirst
		if err := conn.Write(r.Context(), websocket.MessageBinary,
			nsli.New(nsli.TypeVideo, 0, 42, 1, make([]byte, 12))); err != nil {
			return
		}
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, Options{Port: listener.Addr().(*net.TCPAddr).Port, View: true})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseNow()

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			if _, err := client.Read(ctx); err != nil {
				return
			}
		}
	}()
	<-accepted

	record := make([]byte, nsli.InputRecordSize)
	record[0] = nsli.InputKeyDown
	close(releaseFirst)
	// Hammer generation reads while the first frame lands. Errors before the
	// generation is learned are expected; the call still reads the field Read
	// is concurrently setting. Keep hammering until the CAS happened rather
	// than relying on a fixed sleep.
	deadline := time.Now().Add(2 * time.Second)
	for {
		_ = client.SendInput(ctx, record)
		if _, ok := client.Generation(); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("engine generation was not learned")
		}
	}
	if generation, ok := client.Generation(); !ok || generation != 42 {
		t.Fatalf("generation = %d ok=%v, want 42", generation, ok)
	}
	client.CloseNow()
	<-readDone
}
