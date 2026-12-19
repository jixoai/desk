package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/desktop"
)

type fakeDesktop struct {
	mu           sync.Mutex
	window       desktop.Window
	monitors     []desktop.Monitor
	foreground   bool
	version      int
	captureErr   error
	captures     int
	activateFn   func()
	foregroundFn func() bool
	onCapture    func()
}

func newFakeDesktop() *fakeDesktop {
	return &fakeDesktop{
		window: desktop.Window{
			ID: 4242, PID: 777, Exe: `C:\Apps\Fake.exe`, Class: "FakeWnd", Title: "Fake",
			Bounds: desktop.Rect{X: 100, Y: 50, W: 800, H: 600}, MonitorID: `\\.\DISPLAY1`, DPI: 96, Scale: 1,
		},
		monitors: []desktop.Monitor{{
			ID: `\\.\DISPLAY1`, Bounds: desktop.Rect{X: 0, Y: 0, W: 1920, H: 1080}, DPI: 96, Scale: 1, Primary: true,
		}},
		foreground: true,
	}
}

func (f *fakeDesktop) Available() bool { return true }
func (f *fakeDesktop) Foreground() (desktop.Window, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.window, nil
}
func (f *fakeDesktop) WindowByID(id uint64) (desktop.Window, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != f.window.ID {
		return desktop.Window{}, desktop.ErrUnavailable
	}
	return f.window, nil
}
func (f *fakeDesktop) WindowsByPID(pid uint32) ([]desktop.Window, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.window.PID != pid {
		return nil, nil
	}
	return []desktop.Window{f.window}, nil
}
func (f *fakeDesktop) TopLevelWindows() ([]desktop.Window, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []desktop.Window{f.window}, nil
}
func (f *fakeDesktop) Monitors() ([]desktop.Monitor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]desktop.Monitor(nil), f.monitors...), nil
}
func (f *fakeDesktop) MonitorForWindow(uint64) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.window.MonitorID, nil
}
func (f *fakeDesktop) VirtualBounds() desktop.Rect {
	return desktop.Rect{X: 0, Y: 0, W: 1920, H: 1080}
}
func (f *fakeDesktop) Capture(rect desktop.Rect, opts desktop.CaptureOptions) (desktop.Image, error) {
	// Mirror the real provider: capture clips to the virtual desktop and returns
	// the clipped rectangle in Image.Bounds.
	rect = clipTestRect(rect, f.VirtualBounds())
	if rect.Empty() {
		return desktop.Image{}, desktop.ErrUnavailable
	}
	f.mu.Lock()
	if f.captureErr != nil {
		err := f.captureErr
		f.mu.Unlock()
		return desktop.Image{}, err
	}
	hook := f.onCapture
	version := f.version
	f.captures++
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	pixels := make([]byte, rect.W*rect.H*4)
	red := byte(version * 37)
	green := byte(version * 91)
	blue := byte(version * 53)
	for index := 0; index < len(pixels); index += 4 {
		pixels[index] = red
		pixels[index+1] = green
		pixels[index+2] = blue
		pixels[index+3] = 255
	}
	image := desktop.Image{Bounds: rect, Width: rect.W, Height: rect.H, Pixels: pixels}
	if opts.Encode {
		encoded, outW, outH, mime, err := desktop.Encode(pixels, rect.W, rect.H, opts)
		if err != nil {
			return desktop.Image{}, err
		}
		image.Encoded = encoded
		image.EncW = outW
		image.EncH = outH
		image.MimeType = mime
		image.Format = opts.Format
	}
	return image, nil
}
func (f *fakeDesktop) IsForeground(uint64) bool {
	f.mu.Lock()
	fn := f.foregroundFn
	value := f.foreground
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return value
}
func (f *fakeDesktop) Activate(uint64) (bool, error) {
	f.mu.Lock()
	f.foreground = true
	fn := f.activateFn
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
	return true, nil
}
func (f *fakeDesktop) bump() {
	f.mu.Lock()
	f.version++
	f.mu.Unlock()
}

func clipTestRect(rect, bounds desktop.Rect) desktop.Rect {
	x1 := rect.X
	if bounds.X > x1 {
		x1 = bounds.X
	}
	y1 := rect.Y
	if bounds.Y > y1 {
		y1 = bounds.Y
	}
	x2 := rect.X + rect.W
	if bounds.X+bounds.W < x2 {
		x2 = bounds.X + bounds.W
	}
	y2 := rect.Y + rect.H
	if bounds.Y+bounds.H < y2 {
		y2 = bounds.Y + bounds.H
	}
	if x2 <= x1 || y2 <= y1 {
		return desktop.Rect{}
	}
	return desktop.Rect{X: x1, Y: y1, W: x2 - x1, H: y2 - y1}
}

type fakeInput struct {
	desktop     *fakeDesktop
	mu          sync.Mutex
	clicks      int
	typeCalls   int
	presses     int
	scrolls     int
	calls       []string
	lastPoint   desktop.Point
	released    int
	blockDrag   bool
	dragStarted chan struct{}
	// blockRelease holds the action in its cleanup phase so tests can prove a
	// new AI action cannot acquire (and race ReleaseAll) while a preempted one
	// is still returning.
	blockRelease    bool
	releaseStarted  chan struct{}
	releaseGate     chan struct{}
	releaseOnce     sync.Once
	releaseGateOnce sync.Once
	failClick       error
	failType        error
	releaseErr      error
	keyError        error
	// noClickPixelChange lets tests model a click that has no visual effect.
	noClickPixelChange bool
}

func newFakeInput(fake *fakeDesktop) *fakeInput {
	return &fakeInput{
		desktop:        fake,
		dragStarted:    make(chan struct{}),
		releaseStarted: make(chan struct{}),
		releaseGate:    make(chan struct{}),
	}
}

func (f *fakeInput) Available() bool { return true }
func (f *fakeInput) ValidateKeys(keys []string) error {
	return f.keyError
}
func (f *fakeInput) Click(point desktop.Point, button string, count int) error {
	if f.failClick != nil {
		return f.failClick
	}
	f.mu.Lock()
	f.clicks += count
	f.calls = append(f.calls, "click")
	f.lastPoint = point
	noPixelChange := f.noClickPixelChange
	f.mu.Unlock()
	if !noPixelChange {
		f.desktop.bump()
	}
	return nil
}
func (f *fakeInput) TypeText(ctx context.Context, text string) error {
	if f.failType != nil {
		return f.failType
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	f.typeCalls++
	f.calls = append(f.calls, "type_text")
	f.mu.Unlock()
	f.desktop.bump()
	return nil
}
func (f *fakeInput) Press([]string) error {
	f.mu.Lock()
	f.presses++
	f.calls = append(f.calls, "press")
	f.mu.Unlock()
	f.desktop.bump()
	return nil
}
func (f *fakeInput) Hotkey([]string) error {
	f.mu.Lock()
	f.presses++
	f.calls = append(f.calls, "hotkey")
	f.mu.Unlock()
	f.desktop.bump()
	return nil
}
func (f *fakeInput) Scroll(desktop.Point, string, int) error {
	f.mu.Lock()
	f.scrolls++
	f.calls = append(f.calls, "scroll")
	f.mu.Unlock()
	f.desktop.bump()
	return nil
}
func (f *fakeInput) Drag(ctx context.Context, from, to desktop.Point, duration time.Duration) error {
	f.mu.Lock()
	f.calls = append(f.calls, "drag")
	f.mu.Unlock()
	if f.blockDrag {
		select {
		case <-f.dragStarted:
		default:
			close(f.dragStarted)
		}
		<-ctx.Done()
		return ctx.Err()
	}
	f.desktop.bump()
	return nil
}
func (f *fakeInput) ReleaseAll() error {
	if f.releaseErr != nil {
		return f.releaseErr
	}
	f.mu.Lock()
	f.released++
	block := f.blockRelease
	f.mu.Unlock()
	if block {
		f.releaseOnce.Do(func() { close(f.releaseStarted) })
		<-f.releaseGate
	}
	return nil
}

// setBlockRelease is the race-free way for tests to arm or disarm the cleanup
// block while a server goroutine may be inside ReleaseAll.
func (f *fakeInput) setBlockRelease(block bool) {
	f.mu.Lock()
	f.blockRelease = block
	f.mu.Unlock()
}

// unblockRelease lets a blocked ReleaseAll finish. It is idempotent so tests can
// register it in t.Cleanup and still unblock explicitly on the happy path.
func (f *fakeInput) unblockRelease() {
	f.releaseGateOnce.Do(func() { close(f.releaseGate) })
}

func startObserveActServer(t *testing.T) (*testServer, *fakeDesktop, *fakeInput) {
	t.Helper()
	fake := newFakeDesktop()
	input := newFakeInput(fake)
	s := startTestServer(t, func(config *Config) {
		config.Desktop = fake
		config.Input = input
	})
	return s, fake, input
}

func observeBody(taskID string) map[string]any {
	return map[string]any{
		"task_id": taskID,
		"app":     map[string]any{"exe": "Fake.exe"},
		"options": map[string]any{"frame": "file", "frame_format": "jpeg", "frame_quality": 80},
	}
}

func actBody(requestID, taskID, key, snapshotID string, version int64) map[string]any {
	return map[string]any{
		"request_id":       requestID,
		"task_id":          taskID,
		"idempotency_key":  key,
		"snapshot_id":      snapshotID,
		"snapshot_version": version,
		"action": map[string]any{
			"type":        "click",
			"button":      "left",
			"click_count": 1,
			"target": map[string]any{
				"kind": "bbox", "space": "normalized_0_1", "x": 0.5, "y": 0.5, "w": 0.1, "h": 0.1,
			},
			"expectation": map[string]any{
				"kind":              "pixel_changed",
				"bbox":              map[string]any{"space": "normalized_0_1", "x": 0.0, "y": 0.0, "w": 1.0, "h": 1.0},
				"min_changed_ratio": 0.01,
			},
		},
		"timeout_ms": 5000,
	}
}

func TestObserveReturnsRealFrameMetadataAndSnapshots(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	token := s.token(t, auth.ScopeObserve)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-observe"), nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	if payload["semantic"] != nil {
		t.Fatalf("default profile must return semantic=null: %+v", payload["semantic"])
	}
	observers, _ := payload["observers"].([]any)
	if len(observers) != 1 || observers[0] != "pixel" {
		t.Fatalf("observers = %+v", payload["observers"])
	}
	target, _ := payload["target"].(map[string]any)
	if target["window_id"] != float64(4242) || target["dpi"] != float64(96) {
		t.Fatalf("target = %+v", target)
	}
	frame, _ := payload["frame"].(map[string]any)
	if frame["mode"] != "file" || frame["mime"] != "image/jpeg" {
		t.Fatalf("frame = %+v", frame)
	}
	path, _ := frame["path"].(string)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("frame file missing: %v", err)
	}
	if int(info.Size()) != int(frame["bytes"].(float64)) {
		t.Fatalf("frame size mismatch: %v vs %v", info.Size(), frame["bytes"])
	}
	if frame["url"] != s.base+"/cu/v1/frames/"+payload["snapshot_id"].(string) {
		t.Fatalf("frame url = %v", frame["url"])
	}

	snapshotID := payload["snapshot_id"].(string)
	status, snapshot, _ := s.request(t, http.MethodGet, "/cu/v1/snapshots/"+snapshotID+"?frame=file", token, nil, nil)
	if status != 200 || snapshot["snapshot_id"] != snapshotID {
		t.Fatalf("snapshot = %d %+v", status, snapshot)
	}
	if snapshot["frame"] == nil {
		t.Fatal("snapshot frame=file must include metadata")
	}
	status, none, _ := s.request(t, http.MethodGet, "/cu/v1/snapshots/"+snapshotID, token, nil, nil)
	if status != 200 || none["frame"] != nil {
		t.Fatalf("snapshot default frame = %d %+v", status, none["frame"])
	}

	frameResponse, err := http.Get(s.base + "/cu/v1/frames/" + snapshotID)
	if err != nil {
		t.Fatal(err)
	}
	frameResponse.Body.Close()
	if frameResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated frame status = %d", frameResponse.StatusCode)
	}
	request, _ := http.NewRequest(http.MethodGet, s.base+"/cu/v1/frames/"+snapshotID, nil)
	request.Header.Set("Authorization", "Bearer "+token)
	frameResponse, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer frameResponse.Body.Close()
	if frameResponse.StatusCode != 200 {
		t.Fatalf("frame status = %d", frameResponse.StatusCode)
	}
	downloaded, _ := io.ReadAll(frameResponse.Body)
	onDisk, _ := os.ReadFile(path)
	if !bytes.Equal(downloaded, onDisk) {
		t.Fatal("downloaded frame differs from disk")
	}
}

func TestObserveRejectsOutOfBoundsAndUnknownFields(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	token := s.token(t, auth.ScopeObserve)
	body := observeBody("task-region")
	body["region"] = map[string]any{"space": "normalized_0_1", "x": 0.8, "y": 0.1, "w": 0.5, "h": 0.2}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 400 || errorCode(payload) != "invalid_argument" {
		t.Fatalf("out-of-bounds region = %d %+v", status, payload)
	}
	body = observeBody("task-region")
	body["options"] = map[string]any{"frame": "file", "bogus": true}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 400 || errorCode(payload) != "invalid_argument" {
		t.Fatalf("unknown option = %d %+v", status, payload)
	}
}

func TestObserveDefaultWechatDoesNotProbeUIA(t *testing.T) {
	s, fake, _ := startObserveActServer(t)
	fake.mu.Lock()
	fake.window.Exe = `C:\Apps\WeChat.exe`
	fake.mu.Unlock()
	token := s.token(t, auth.ScopeObserve)
	body := observeBody("task-wechat")
	body["app"] = map[string]any{"exe": "WeChat.exe"}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	if payload["semantic"] != nil {
		t.Fatalf("wechat semantic must be null: %+v", payload["semantic"])
	}
	profilePayload, _ := payload["profile"].(map[string]any)
	if profilePayload["id"] != "default" {
		t.Fatalf("profile = %+v", profilePayload)
	}
}

func TestActClickVerificationIdempotencyAndStaleSnapshot(t *testing.T) {
	s, fake, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-act"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	requestID := "9a1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d"
	body := actBody(requestID, "task-act", "task-act:step-1:click", snapshotID, version)

	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	if receipt["delivery"] != "delivered_verified" || receipt["effect"] != "confirmed" {
		t.Fatalf("delivery/effect = %+v", receipt)
	}
	if receipt["action_id"] != requestID {
		t.Fatalf("action_id = %v", receipt["action_id"])
	}
	target, _ := receipt["target"].(map[string]any)
	resolved, _ := target["resolved"].(map[string]any)
	if resolved["x"] != float64(500) || resolved["y"] != float64(350) || resolved["w"] != float64(80) || resolved["h"] != float64(60) {
		t.Fatalf("resolved = %+v", resolved)
	}
	input.mu.Lock()
	if input.clicks != 1 || input.lastPoint != (desktop.Point{X: 540, Y: 380}) {
		t.Fatalf("input clicks=%d point=%+v", input.clicks, input.lastPoint)
	}
	input.mu.Unlock()

	// Same key + same body replays the cached receipt without a second click.
	status, replay, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || replay["idempotent_replay"] != true {
		t.Fatalf("replay = %d %+v", status, replay)
	}
	input.mu.Lock()
	if input.clicks != 1 {
		t.Fatalf("replay injected again: %d clicks", input.clicks)
	}
	input.mu.Unlock()

	conflicting := actBody(requestID, "task-act", "task-act:step-1:click", snapshotID, version)
	conflicting["action"].(map[string]any)["click_count"] = 2
	status, conflict, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, conflicting, nil)
	if status != 409 || errorCode(conflict) != "idempotency_conflict" {
		t.Fatalf("conflict = %d %+v", status, conflict)
	}

	stale := actBody("11111111-2222-4333-8444-555555555555", "task-act", "task-act:step-2:click", snapshotID, version+1)
	status, stalePayload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, stale, nil)
	if status != 410 || errorCode(stalePayload) != "stale_snapshot" {
		t.Fatalf("version mismatch = %d %+v", status, stalePayload)
	}
	_ = fake
}

func TestActSnapshotExpiryUsesServerClock(t *testing.T) {
	fake := newFakeDesktop()
	input := newFakeInput(fake)
	var offset atomic.Int64
	s := startTestServer(t, func(config *Config) {
		config.Desktop = fake
		config.Input = input
		config.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load()) * time.Second) }
	})
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-expire"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	offset.Store(31)
	body := actBody("22222222-3333-4444-8555-666666666666", "task-expire", "task-expire:step-1:click",
		observed["snapshot_id"].(string), int64(observed["snapshot_version"].(float64)))
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 410 || errorCode(payload) != "stale_snapshot" {
		t.Fatalf("expired snapshot = %d %+v", status, payload)
	}
}

func TestActStopGateAndResume(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-stop"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	if _, err := s.server.StopAI(); err != nil {
		t.Fatal(err)
	}
	body := actBody("33333333-4444-4555-8666-777777777777", "task-stop", "task-stop:step-1:click",
		observed["snapshot_id"].(string), int64(observed["snapshot_version"].(float64)))
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 409 || errorCode(payload) != "stopped" {
		t.Fatalf("stopped act = %d %+v", status, payload)
	}
	if _, err := s.server.ResumeAI(); err != nil {
		t.Fatal(err)
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("resumed act = %d %+v", status, payload)
	}
}

func TestActBackendRoutingRejectsUnimplementedChains(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-backend"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))

	setValue := map[string]any{
		"request_id":      "44444444-5555-4666-8777-888888888888",
		"task_id":         "task-backend",
		"idempotency_key": "task-backend:step-set",
		"snapshot_id":     snapshotID,
		"action": map[string]any{
			"type":   "set_value",
			"target": map[string]any{"kind": "ref", "ref": "e1"},
			"text":   "hello",
		},
	}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, setValue, nil)
	if status != 400 || errorCode(payload) != "unsupported_capability" {
		t.Fatalf("set_value = %d %+v", status, payload)
	}

	explicit := actBody("55555555-6666-4777-8888-999999999999", "task-backend", "task-backend:step-explicit", snapshotID, version)
	explicit["backend"] = "cdp"
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, explicit, nil)
	if status != 403 || errorCode(payload) != "backend_not_allowed" {
		t.Fatalf("backend_not_allowed = %d %+v", status, payload)
	}

	explicit["backend"] = "desk_macro"
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, explicit, nil)
	if status != 400 || errorCode(payload) != "unsupported_capability" {
		t.Fatalf("incompatible backend = %d %+v", status, payload)
	}
}

func TestEventsOnlyAllowsGet(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	token := s.token(t)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/events", token, nil, nil)
	if status != 400 || errorCode(payload) != "invalid_argument" {
		t.Fatalf("POST events = %d %+v", status, payload)
	}
}

func TestPairingClaimRejectsEmptyScopes(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	code, _, err := s.server.AuthStore().CreatePairing("keel", auth.AllScopes, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"code": code, "client": map[string]any{"name": "keel"}, "scopes": []string{}}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/pair/claim", "", body, nil)
	if status != 400 || errorCode(payload) != "invalid_argument" {
		t.Fatalf("empty scopes = %d %+v", status, payload)
	}
}

func rawJSONRequest(client *http.Client, method, url string, token string, body any) (int, map[string]any, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, url, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Desk-CU-Contract", "1")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	payload := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			return response.StatusCode, nil, fmt.Errorf("non-JSON response: %s", raw)
		}
	}
	return response.StatusCode, payload, nil
}

func TestActSerializesOwnershipCancelAndTakeover(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-owner"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	input.blockDrag = true

	dragID := "66666666-7777-4888-8999-aaaaaaaaaaaa"
	drag := map[string]any{
		"request_id":      dragID,
		"task_id":         "task-owner",
		"idempotency_key": "task-owner:step-drag",
		"snapshot_id":     snapshotID,
		"action": map[string]any{
			"type":        "drag",
			"from":        map[string]any{"space": "normalized_0_1", "x": 0.2, "y": 0.2},
			"to":          map[string]any{"space": "normalized_0_1", "x": 0.4, "y": 0.4},
			"duration_ms": 2000,
		},
		"timeout_ms": 10000,
	}
	client := &http.Client{Timeout: 20 * time.Second}
	type result struct {
		status  int
		payload map[string]any
		err     error
	}
	results := make(chan result, 1)
	go func() {
		status, payload, err := rawJSONRequest(client, http.MethodPost, s.base+"/cu/v1/act", token, drag)
		results <- result{status: status, payload: payload, err: err}
	}()

	select {
	case <-input.dragStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("drag did not start")
	}

	// A second AI action must not inject concurrently.
	second := actBody("77777777-8888-4999-8aaa-bbbbbbbbbbbb", "task-owner", "task-owner:step-2:click", snapshotID, version)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, second, nil)
	if status != 409 || errorCode(payload) != "input_denied" {
		t.Fatalf("parallel act = %d %+v", status, payload)
	}
	details, _ := payload["error"].(map[string]any)["details"].(map[string]any)
	if details["ownership"] != "ai" {
		t.Fatalf("ownership details = %+v", details)
	}

	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act/"+dragID+"/cancel", token, nil, nil)
	if status != 202 || payload["cancel_requested"] != true {
		t.Fatalf("cancel = %d %+v", status, payload)
	}
	if _, exists := payload["released"]; exists {
		t.Fatalf("202 must not claim released: %+v", payload)
	}

	select {
	case result := <-results:
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.status != 200 || result.payload["ok"] != false {
			t.Fatalf("cancelled receipt = %d %+v", result.status, result.payload)
		}
		failure, _ := result.payload["error"].(map[string]any)
		if failure["code"] != "cancelled" || failure["category"] != "cancelled" {
			t.Fatalf("cancel error = %+v", failure)
		}
		if result.payload["delivery"] != "delivery_uncertain" {
			t.Fatalf("cancel delivery = %+v", result.payload["delivery"])
		}
		detail, _ := result.payload["detail"].(map[string]any)
		if detail["released"] != true {
			t.Fatalf("cancel released = %+v", detail)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled act did not return")
	}
	input.mu.Lock()
	released := input.released
	input.mu.Unlock()
	if released == 0 {
		t.Fatal("input was not released")
	}

	// Replaying the cancelled key returns the cancelled receipt, not a new drag.
	status, replay, _ := rawJSONRequest(client, http.MethodPost, s.base+"/cu/v1/act", token, drag)
	if status != 200 || replay["idempotent_replay"] != true {
		t.Fatalf("cancelled replay = %d %+v", status, replay)
	}

	// After the cancel, a fresh action can acquire ownership again.
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, second, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("post-cancel act = %d %+v", status, payload)
	}
}

func TestEnsureNoOpReceiptIsInvalidatedByLaterProfileChange(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	token := s.token(t)

	status, payload, _ := s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(0, "put-key-0001", "ensure"), nil)
	if status != 200 || payload["changed"] != true || payload["revision"] != float64(1) {
		t.Fatalf("first put = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(1, "put-key-0002", "ensure"), nil)
	if status != 200 || payload["changed"] != false || payload["revision"] != float64(1) {
		t.Fatalf("ensure no-op = %d %+v", status, payload)
	}
	// A real write makes the cached no-op receipt stale.
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(1, "put-key-0003", "apply"), nil)
	if status != 200 || payload["revision"] != float64(2) {
		t.Fatalf("apply = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(1, "put-key-0002", "ensure"), nil)
	if status != 409 || errorCode(payload) != "revision_conflict" {
		t.Fatalf("stale ensure replay = %d %+v", status, payload)
	}
}

func TestBadTokensCannotRateLimitAValidToken(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	token := s.token(t)
	for attempt := 0; attempt < 6; attempt++ {
		status, _, _ := s.request(t, http.MethodGet, "/cu/v1/meta", "dcu1_bogus_0000000000", nil, nil)
		if attempt < 5 && status != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", attempt, status)
		}
		if attempt == 5 && status != http.StatusTooManyRequests {
			t.Fatalf("attempt %d = %d, want 429", attempt, status)
		}
	}
	status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/meta", token, nil, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("valid token after failures = %d %+v", status, payload)
	}
}

func TestActClientDisconnectCancelsAndCachesTerminalReceipt(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-disconnect"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	input.blockDrag = true
	body := map[string]any{
		"request_id":      "88888888-9999-4aaa-8bbb-cccccccccccc",
		"task_id":         "task-disconnect",
		"idempotency_key": "task-disconnect:step-drag",
		"snapshot_id":     snapshotID,
		"action": map[string]any{
			"type":        "drag",
			"from":        map[string]any{"space": "normalized_0_1", "x": 0.1, "y": 0.1},
			"to":          map[string]any{"space": "normalized_0_1", "x": 0.3, "y": 0.3},
			"duration_ms": 2000,
		},
		"timeout_ms": 10000,
	}
	encoded, _ := json.Marshal(body)
	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+"/cu/v1/act", bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 20 * time.Second}
	go func() {
		response, err := client.Do(request)
		if err == nil {
			response.Body.Close()
		}
	}()
	select {
	case <-input.dragStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("drag did not start")
	}
	cancel()

	deadline := time.Now().Add(5 * time.Second)
	for {
		input.mu.Lock()
		released := input.released
		input.mu.Unlock()
		if released > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("input was not released after disconnect")
		}
		time.Sleep(20 * time.Millisecond)
	}

	status, replay, err := rawJSONRequest(client, http.MethodPost, s.base+"/cu/v1/act", token, body)
	if err != nil {
		t.Fatal(err)
	}
	if status != 200 || replay["idempotent_replay"] != true {
		t.Fatalf("disconnect replay = %d %+v", status, replay)
	}
	failure, _ := replay["error"].(map[string]any)
	if failure["code"] != "cancelled" {
		t.Fatalf("disconnect receipt = %+v", replay)
	}
	input.mu.Lock()
	dragStarts := input.clicks
	input.mu.Unlock()
	if dragStarts != 0 {
		t.Fatalf("replay injected clicks: %d", dragStarts)
	}
}

func TestUserInputTakeoverCancelsAndLatchesUntilResume(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-takeover"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	subscriber, _, _, _ := s.server.Events().Subscribe("test", 0)
	defer s.server.Events().Unsubscribe(subscriber)

	input.blockDrag = true
	dragID := "99999999-aaaa-4bbb-8ccc-dddddddddddd"
	drag := map[string]any{
		"request_id":      dragID,
		"task_id":         "task-takeover",
		"idempotency_key": "task-takeover:step-drag",
		"snapshot_id":     snapshotID,
		"action": map[string]any{
			"type":        "drag",
			"from":        map[string]any{"space": "normalized_0_1", "x": 0.2, "y": 0.2},
			"to":          map[string]any{"space": "normalized_0_1", "x": 0.5, "y": 0.5},
			"duration_ms": 2000,
		},
		"timeout_ms": 10000,
	}
	client := &http.Client{Timeout: 20 * time.Second}
	type result struct {
		status  int
		payload map[string]any
		err     error
	}
	results := make(chan result, 1)
	go func() {
		status, payload, err := rawJSONRequest(client, http.MethodPost, s.base+"/cu/v1/act", token, drag)
		results <- result{status: status, payload: payload, err: err}
	}()
	select {
	case <-input.dragStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("drag did not start")
	}
	s.server.handleUserInput()

	select {
	case result := <-results:
		if result.err != nil {
			t.Fatal(result.err)
		}
		failure, _ := result.payload["error"].(map[string]any)
		if failure["code"] != "user_takeover" || failure["category"] != "user_takeover" {
			t.Fatalf("takeover receipt = %+v", result.payload)
		}
		if result.payload["delivery"] != "delivery_uncertain" {
			t.Fatalf("takeover delivery = %+v", result.payload["delivery"])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("takeover did not cancel the action")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		select {
		case event := <-subscriber.ch:
			if event.Type == "user_takeover" {
				goto takeoverEventSeen
			}
		case <-time.After(time.Until(deadline)):
			t.Fatal("user_takeover event not published")
		}
	}
takeoverEventSeen:

	next := actBody("aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "task-takeover", "task-takeover:step-2:click", snapshotID, version)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, next, nil)
	if status != 409 || errorCode(payload) != "user_takeover" {
		t.Fatalf("act after takeover = %d %+v", status, payload)
	}

	if _, err := s.server.ResumeAI(); err != nil {
		t.Fatal(err)
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, next, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("act after resume = %d %+v", status, payload)
	}
}
