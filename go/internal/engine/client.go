// Package engine is a client for the screen-relay engine's NSL1 WebSocket.
//
// The bridge connects to the engine exactly like the bundled browser viewer:
// it opens /stream?take=1, receives video/cursor/clipboard messages, and sends
// ACKs plus input records back. It deliberately uses no engine RTC support;
// WebRTC is terminated in Go by the bridge.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/jixoai/desk/go/internal/nsli"
)

// ReadLimit is the largest message the engine may send (8 MiB access unit plus
// the 20-byte header).
const ReadLimit = 8 << 20

// Options configures one engine stream connection.
type Options struct {
	// Port is the engine's loopback HTTP port.
	Port int
	// Token is the session token; empty for loopback sessions without one.
	Token string
	// Grant is an optional watch grant. A grant dials as a spectator, which the engine
	// admits even while another viewer owns input; the owner token cannot do that.
	Grant string
	// TakeInput claims input ownership from any current owner.
	TakeInput bool
	// Clipboard asks for clipboard notices.
	Clipboard bool
	// View dials as a spectator. A watch grant requires it, and spectators never ask for
	// clipboard: the engine rejects a grant connection that does.
	View bool
	// Codec selects the engine video lane: "h264", "hevc" or "av1". Empty takes the
	// engine's default lane; set it whenever the viewer decodes a specific codec, since
	// each lane carries exactly one and the payload cannot be relabelled downstream.
	Codec string
	// Audio asks the engine to also send desktop audio (Opus, type 8) on this stream.
	Audio bool
}

// Clipboard reads the desktop clipboard through the engine's HTTP API.
// Clipboard is intentionally separate from the NSL1 stream: type 7 is only a
// change notification, while the text lives behind GET /clipboard.
func Clipboard(ctx context.Context, opts Options) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d/clipboard", opts.Port), nil)
	if err != nil {
		return "", err
	}
	setEngineAuth(request, opts.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("engine clipboard get: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", engineHTTPError(response)
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 256<<10)).Decode(&payload); err != nil {
		return "", fmt.Errorf("engine clipboard get: decode response: %w", err)
	}
	return payload.Text, nil
}

// SetClipboard writes UTF-8 text through POST /clipboard. The engine expects
// the body as application/octet-stream and does not emit a type-7 notice for
// writes made through this endpoint.
func SetClipboard(ctx context.Context, opts Options, text string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d/clipboard", opts.Port), strings.NewReader(text))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/octet-stream")
	setEngineAuth(request, opts.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("engine clipboard set: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return engineHTTPError(response)
	}
	return nil
}

func setEngineAuth(request *http.Request, token string) {
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
}

func engineHTTPError(response *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4<<10))
	detail := strings.TrimSpace(string(body))
	if detail == "" {
		detail = response.Status
	}
	return fmt.Errorf("engine clipboard: %s: %s", response.Status, detail)
}

// streamQuery builds the /stream query string in the one order the engine accepts.
//
// The engine parses flags as a strictly ascending sequence — view, take, clipboard,
// audio, video, codec — and rejects the whole target otherwise. url.Values.Encode sorts
// alphabetically (clipboard before take, codec before view), which silently produced a
// rejected dial; the symptom was a peer connection that reached ICE connected and then
// never received a frame.
func streamQuery(opts Options) string {
	flags := make([]string, 0, 5)
	if opts.View {
		flags = append(flags, "view=1")
	}
	if opts.TakeInput {
		flags = append(flags, "take=1")
	}
	if opts.Clipboard {
		flags = append(flags, "clipboard=1")
	}
	if opts.Audio {
		flags = append(flags, "audio=1")
	}
	if opts.Codec != "" {
		flags = append(flags, "codec="+opts.Codec)
	}
	return strings.Join(flags, "&")
}

// writeTimeout bounds one message write. Callers with a shorter context keep
// their own deadline; callers without one still cannot pin the write path
// forever on a wedged engine socket.
const writeTimeout = 10 * time.Second

// ctxMutex is a mutex whose acquisition can be cancelled by a context. Go's
// sync.Mutex cannot be abandoned, and the bridge's ownership transitions must
// not wait behind a frame-pump ACK stuck on a wedged socket: the remote lease
// is only 3s, while one blocked websocket write can take 10s.
type ctxMutex struct {
	once  sync.Once
	token chan struct{}
}

func (m *ctxMutex) lock(ctx context.Context) error {
	m.once.Do(func() {
		m.token = make(chan struct{}, 1)
		m.token <- struct{}{}
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-m.token:
	}
	// The deadline may have fired while the token was already available; do not
	// let a cancelled caller proceed just because select chose the token case.
	if err := ctx.Err(); err != nil {
		m.token <- struct{}{}
		return err
	}
	return nil
}

func (m *ctxMutex) unlock() { m.token <- struct{}{} }

// Client is one open engine /stream connection.
type Client struct {
	conn *websocket.Conn

	// writeLock serializes the frame pump's ACKs with viewer input. Unlike a
	// sync.Mutex, acquisition honours the caller's context, so a release can
	// give up instead of inheriting a stuck pump write.
	writeLock ctxMutex
	// generation is the stream generation learned from engine messages. The
	// pump writes it while DataChannel callbacks read it, so it must be atomic.
	// Zero means "not learned yet"; the engine never sends generation zero.
	generation atomic.Uint32
}

// Dial opens the engine stream.
func Dial(ctx context.Context, opts Options) (*Client, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Older engines reject flags they do not know. Audio is optional for the
	// viewer, so drop it first; H.264 is the legacy default lane, so drop its
	// explicit codec flag second. A non-default codec must fail instead of
	// silently relabelling frames.
	for attempt := 0; ; attempt++ {
		conn, resp, err := dialStream(dialCtx, opts)
		if err == nil {
			conn.SetReadLimit(ReadLimit)
			return &Client{conn: conn}, nil
		}
		retry := false
		if resp != nil && resp.StatusCode == http.StatusBadRequest && attempt < 2 {
			if opts.Audio {
				opts.Audio = false
				retry = true
			} else if opts.Codec == "h264" {
				opts.Codec = ""
				retry = true
			}
		}
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if !retry {
			if resp != nil {
				return nil, fmt.Errorf("engine dial: %w (HTTP %s)", err, resp.Status)
			}
			return nil, fmt.Errorf("engine dial: %w", err)
		}
	}
}

func dialStream(ctx context.Context, opts Options) (*websocket.Conn, *http.Response, error) {
	endpoint := fmt.Sprintf("ws://127.0.0.1:%d/stream?%s", opts.Port, streamQuery(opts))
	subprotocols := []string{"nsl1"}
	credential := opts.Token
	if opts.Grant != "" {
		credential = opts.Grant
	}
	if credential != "" {
		subprotocols = append(subprotocols, "bearer."+credential)
	}
	return websocket.Dial(ctx, endpoint, &websocket.DialOptions{Subprotocols: subprotocols})
}

// Read returns the next engine message. The payload aliases an internal buffer
// owned by the caller until the next Read.
func (c *Client) Read(ctx context.Context) (nsli.Message, error) {
	kind, data, err := c.conn.Read(ctx)
	if err != nil {
		return nsli.Message{}, err
	}
	if kind != websocket.MessageBinary {
		return nsli.Message{}, errors.New("engine: unexpected text message")
	}
	msg, err := nsli.Parse(data)
	if err != nil {
		return nsli.Message{}, err
	}
	if msg.Generation != 0 {
		// First generation wins. A later stream must not relabel records already
		// addressed to the original generation.
		c.generation.CompareAndSwap(0, msg.Generation)
	}
	return msg, nil
}

// Generation returns the connection generation learned from engine messages.
func (c *Client) Generation() (uint32, bool) {
	generation := c.generation.Load()
	return generation, generation != 0
}

// Ack credits one video frame so the engine keeps sending.
func (c *Client) Ack(ctx context.Context, generation, sequence uint32) error {
	return c.write(ctx, nsli.Ack(generation, sequence, 0))
}

// SendInput forwards one 16-byte input record to the engine.
func (c *Client) SendInput(ctx context.Context, record []byte) error {
	if len(record) != nsli.InputRecordSize {
		return fmt.Errorf("engine: input record must be %d bytes, got %d", nsli.InputRecordSize, len(record))
	}
	generation, ok := c.Generation()
	if !ok {
		return errors.New("engine: stream generation not known yet")
	}
	return c.write(ctx, nsli.Input(generation, record))
}

func (c *Client) write(ctx context.Context, message []byte) error {
	// Writes come from the frame pump (ACKs) and the input path concurrently.
	// The lock wait shares the caller's deadline: forwardInput only budgets
	// inputSendTimeout, and must not turn into a 10s wait just because a pump
	// ACK already holds the lock.
	writeCtx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := c.writeLock.lock(writeCtx); err != nil {
		return fmt.Errorf("engine: wait for write: %w", err)
	}
	defer c.writeLock.unlock()
	return c.conn.Write(writeCtx, websocket.MessageBinary, message)
}

// Close closes the stream with a normal-closure handshake. It is safe to call
// more than once.
func (c *Client) Close() {
	_ = c.conn.Close(websocket.StatusNormalClosure, "bridge closing")
}

// CloseNow aborts the stream without a closing handshake.
//
// Ownership transitions call this while holding the remote-input lock. The
// coder/websocket close handshake can wait up to 5s to write the close frame and
// another 5s for the peer's reply, which would outlive the 3s remote lease;
// CloseNow tears the underlying connection down immediately instead.
func (c *Client) CloseNow() {
	_ = c.conn.CloseNow()
}
