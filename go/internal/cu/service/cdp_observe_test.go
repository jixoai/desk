package service

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/profile"
)

// fakeServiceCDP is a minimal loopback Chrome debugging endpoint for the
// service-level integration tests. It implements /json/list and the three
// read-only CDP commands the observer uses.
type fakeServiceCDP struct {
	t      *testing.T
	server *httptest.Server
	wsBase string

	mu          sync.Mutex
	loaderID    string
	versionHits int
	listHits    int
	wsHits      int
	evalHits    int
	methods     []string
	contexts    map[int]string
	nextContext int
	conns       []*websocket.Conn
}

func newFakeServiceCDP(t *testing.T) *fakeServiceCDP {
	t.Helper()
	fake := &fakeServiceCDP{
		t:           t,
		loaderID:    "L-main-1",
		contexts:    map[int]string{},
		nextContext: 10,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.versionHits++
		fake.mu.Unlock()
		writeServiceJSON(w, map[string]any{"Browser": "Chrome/120.0"})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.listHits++
		wsBase := fake.wsBase
		fake.mu.Unlock()
		writeServiceJSON(w, []map[string]any{{
			"id": "tab-1", "title": "Example App", "url": "https://example.com/app", "type": "page",
			"webSocketDebuggerUrl": wsBase + "/devtools/page/tab-1",
		}})
	})
	mux.HandleFunc("/devtools/page/", fake.handleWebSocket)
	fake.server = httptest.NewServer(mux)
	fake.wsBase = "ws" + strings.TrimPrefix(fake.server.URL, "http")
	t.Cleanup(func() {
		fake.mu.Lock()
		for _, conn := range fake.conns {
			_ = conn.Close(websocket.StatusNormalClosure, "test complete")
		}
		fake.mu.Unlock()
		fake.server.Close()
	})
	return fake
}

func (f *fakeServiceCDP) endpoint() string { return f.server.URL }

func (f *fakeServiceCDP) setLoaderID(id string) {
	f.mu.Lock()
	f.loaderID = id
	f.mu.Unlock()
}

func (f *fakeServiceCDP) counts() (version, list, ws int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.versionHits, f.listHits, f.wsHits
}

func (f *fakeServiceCDP) methodsSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

func (f *fakeServiceCDP) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	f.mu.Lock()
	f.wsHits++
	f.conns = append(f.conns, conn)
	f.mu.Unlock()
	defer conn.Close(websocket.StatusNormalClosure, "done")
	for {
		_, raw, err := conn.Read(context.Background())
		if err != nil {
			return
		}
		var message struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(raw, &message); err != nil {
			return
		}
		f.mu.Lock()
		f.methods = append(f.methods, message.Method)
		loaderID := f.loaderID
		f.mu.Unlock()
		result := map[string]any{}
		switch message.Method {
		case "Page.getFrameTree":
			result = map[string]any{"frameTree": map[string]any{
				"frame": map[string]any{
					"id": "F-main", "loaderId": loaderID, "url": "https://example.com/app", "name": "main",
				},
				"childFrames": []any{map[string]any{"frame": map[string]any{
					"id": "F-child", "parentId": "F-main", "loaderId": "L-child-1",
					"url": "https://frames.example/widget", "name": "widget",
				}}},
			}}
		case "Page.createIsolatedWorld":
			var params struct {
				FrameID string `json:"frameId"`
			}
			_ = json.Unmarshal(message.Params, &params)
			f.mu.Lock()
			contextID := f.nextContext
			f.nextContext++
			f.contexts[contextID] = params.FrameID
			f.mu.Unlock()
			result = map[string]any{"executionContextId": contextID}
		case "Runtime.evaluate":
			var params struct {
				ContextID int `json:"contextId"`
			}
			_ = json.Unmarshal(message.Params, &params)
			f.mu.Lock()
			frameID := f.contexts[params.ContextID]
			f.evalHits++
			f.mu.Unlock()
			result = map[string]any{"result": map[string]any{"type": "object", "value": serviceEvalFor(frameID)}}
		}
		response, _ := json.Marshal(map[string]any{"id": message.ID, "result": result})
		if err := conn.Write(context.Background(), websocket.MessageText, response); err != nil {
			return
		}
	}
}

func serviceEvalFor(frameID string) map[string]any {
	element := map[string]any{
		"role": "button", "name": "Submit", "value": nil,
		"rect":    map[string]any{"x": 100, "y": 50, "width": 100, "height": 25},
		"states":  []string{"enabled", "focusable"},
		"actions": []string{"click"},
	}
	if frameID == "F-child" {
		element = map[string]any{
			"role": "link", "name": "More", "value": nil,
			"rect":    map[string]any{"x": 120, "y": 80, "width": 20, "height": 10},
			"states":  []string{"enabled", "focusable"},
			"actions": []string{"click"},
		}
	}
	focusIndex := 0
	if frameID != "F-main" {
		focusIndex = -1
	}
	return map[string]any{
		"url":   "https://example.com/app",
		"title": "Example App",
		"scroll": map[string]any{
			"x": 0, "y": 10, "viewport_width": 400, "viewport_height": 275,
			"document_width": 800, "document_height": 1200,
		},
		"metrics": map[string]any{
			"screen_x": 0, "screen_y": 0, "outer_width": 400, "outer_height": 300,
			"inner_width": 400, "inner_height": 275, "device_pixel_ratio": 2,
		},
		"focus_index": focusIndex,
		"elements":    []any{element},
		"truncated":   false,
	}
}

func writeServiceJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func startCDPServer(t *testing.T, fake *fakeServiceCDP) (*testServer, *fakeDesktop, *fakeInput) {
	t.Helper()
	desktop := newFakeDesktop()
	desktop.window.Exe = `C:\Apps\chrome.exe`
	desktop.window.Class = "Chrome_WidgetWin_1"
	desktop.window.Title = "Example App - Chrome"
	input := newFakeInput(desktop)
	s := startTestServer(t, func(config *Config) {
		config.Desktop = desktop
		config.Input = input
		config.CDP = cdp.Config{Endpoint: fake.endpoint()}
	})
	return s, desktop, input
}

func installBrowserProfile(t *testing.T, s *testServer) {
	t.Helper()
	registry := s.server.Registry()
	if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
		ID:      "browser",
		Match:   profile.Match{Exe: []string{"chrome.exe"}},
		Observe: []string{"cdp"},
		Act:     []string{"desk_input", "desk_macro"},
	}, registry.CurrentRevision(), "test", "", false); err != nil {
		t.Fatal(err)
	}
}

func observeBrowserBody(taskID string) map[string]any {
	body := observeBody(taskID)
	body["app"] = map[string]any{"exe": "chrome.exe"}
	return body
}

func TestObserveBrowserProfileReturnsCDPSemanticSnapshot(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, _ := startCDPServer(t, fake)
	installBrowserProfile(t, s)
	token := s.token(t, auth.ScopeObserve)

	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBrowserBody("task-cdp"), nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	profilePayload, _ := payload["profile"].(map[string]any)
	if profilePayload["id"] != "browser" {
		t.Fatalf("profile = %+v", profilePayload)
	}
	observers, _ := payload["observers"].([]any)
	if len(observers) != 2 || observers[0] != "pixel" || observers[1] != "cdp" {
		t.Fatalf("observers = %+v", payload["observers"])
	}
	if payload["frame"] == nil {
		t.Fatal("the pixel provider must remain the frame source for a cdp-only profile")
	}
	semantic, ok := payload["semantic"].(map[string]any)
	if !ok || semantic == nil {
		t.Fatalf("semantic = %+v", payload["semantic"])
	}
	if semantic["provider"] != "cdp" || semantic["snapshot_id"] != payload["snapshot_id"] {
		t.Fatalf("semantic header = %+v", semantic)
	}
	if semantic["complete"] != true || semantic["truncated"] != false {
		t.Fatalf("complete/truncated = %+v/%+v", semantic["complete"], semantic["truncated"])
	}
	tabs, _ := semantic["tabs"].([]any)
	if len(tabs) != 1 {
		t.Fatalf("tabs = %+v", semantic["tabs"])
	}
	frames, _ := semantic["frames"].([]any)
	if len(frames) != 2 {
		t.Fatalf("frames = %+v", semantic["frames"])
	}
	scroll, _ := semantic["scroll"].(map[string]any)
	if scroll["y"] != float64(10) || scroll["document_height"] != float64(1200) {
		t.Fatalf("scroll = %+v", scroll)
	}
	elements, _ := semantic["elements"].([]any)
	if len(elements) != 2 {
		t.Fatalf("elements = %+v", semantic["elements"])
	}
	first, _ := elements[0].(map[string]any)
	if first["ref"] != "e1" || first["role"] != "button" || first["frame_id"] != "F-main" {
		t.Fatalf("element[0] = %+v", first)
	}
	bounds, _ := first["bounds"].(map[string]any)
	if bounds["space"] != "normalized_0_1" {
		t.Fatalf("bounds space = %+v", bounds)
	}
	assertBoundsFloat(t, "x", bounds["x"], 0.125)
	assertBoundsFloat(t, "y", bounds["y"], 1.0/6.0)
	assertBoundsFloat(t, "w", bounds["w"], 0.25)
	assertBoundsFloat(t, "h", bounds["h"], 1.0/12.0)
	focus, _ := semantic["focus"].(map[string]any)
	if focus["ref"] != "e1" {
		t.Fatalf("focus = %+v", semantic["focus"])
	}
	limitations, _ := semantic["limitations"].([]any)
	foundFileDialog := false
	for _, limitation := range limitations {
		if limitation == "file_dialog" {
			foundFileDialog = true
		}
	}
	if !foundFileDialog {
		t.Fatalf("limitations = %+v", limitations)
	}

	snapshotID := payload["snapshot_id"].(string)
	status, stored, _ := s.request(t, http.MethodGet, "/cu/v1/snapshots/"+snapshotID, token, nil, nil)
	if status != 200 {
		t.Fatalf("snapshot = %d %+v", status, stored)
	}
	storedSemantic, _ := stored["semantic"].(map[string]any)
	storedElements, _ := storedSemantic["elements"].([]any)
	if len(storedElements) != 2 {
		t.Fatalf("stored semantic = %+v", storedSemantic)
	}
	storedFirst, _ := storedElements[0].(map[string]any)
	if storedFirst["ref"] != "e1" {
		t.Fatalf("refs must stay stable within a snapshot: %+v", storedFirst)
	}

	if countMethodCall(fake.methodsSeen(), "Page.captureScreenshot") != 0 {
		t.Fatalf("unexpected screenshot command: %v", fake.methodsSeen())
	}
}

func TestObserveDefaultAndWechatNeverProbeCDP(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, desktop, _ := startCDPServer(t, fake)
	desktop.mu.Lock()
	desktop.window.Exe = `C:\Apps\Fake.exe`
	desktop.window.Title = "Fake"
	desktop.mu.Unlock()
	token := s.token(t, auth.ScopeObserve)

	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-default"), nil)
	if status != 200 || payload["semantic"] != nil {
		t.Fatalf("default observe = %d %+v", status, payload["semantic"])
	}
	observers, _ := payload["observers"].([]any)
	if len(observers) != 1 || observers[0] != "pixel" {
		t.Fatalf("default observers = %+v", payload["observers"])
	}

	desktop.mu.Lock()
	desktop.window.Exe = `C:\Apps\WeChat.exe`
	desktop.window.Title = "微信"
	desktop.mu.Unlock()
	registry := s.server.Registry()
	if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
		ID:      "wechat",
		Match:   profile.Match{Exe: []string{"WeChat.exe"}},
		Observe: []string{"pixel"},
		Act:     []string{"desk_input", "desk_macro"},
	}, registry.CurrentRevision(), "test", "", false); err != nil {
		t.Fatal(err)
	}
	body := observeBody("task-wechat")
	body["app"] = map[string]any{"exe": "WeChat.exe"}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 200 || payload["semantic"] != nil {
		t.Fatalf("wechat observe = %d %+v", status, payload["semantic"])
	}
	if profilePayload, _ := payload["profile"].(map[string]any); profilePayload["id"] != "wechat" {
		t.Fatalf("wechat profile = %+v", payload["profile"])
	}

	if version, list, ws := fake.counts(); version != 0 || list != 0 || ws != 0 {
		t.Fatalf("CDP was probed for a non-cdp profile: version=%d list=%d ws=%d", version, list, ws)
	}
}

func TestObserveSemanticNoneNeverProbesCDP(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, _ := startCDPServer(t, fake)
	installBrowserProfile(t, s)
	token := s.token(t, auth.ScopeObserve)
	body := observeBrowserBody("task-semantic-none")
	body["options"] = map[string]any{"frame": "none", "semantic": "none"}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 200 || payload["semantic"] != nil {
		t.Fatalf("semantic=none observe = %d %+v", status, payload["semantic"])
	}
	if version, list, ws := fake.counts(); version != 0 || list != 0 || ws != 0 {
		t.Fatalf("CDP was probed for semantic=none: version=%d list=%d ws=%d", version, list, ws)
	}
}

func TestObserveBrowserProfileCDPUnavailableIsGraceful(t *testing.T) {
	fake := newFakeServiceCDP(t)
	endpoint := fake.endpoint()
	fake.server.Close()
	desktop := newFakeDesktop()
	desktop.window.Exe = `C:\Apps\chrome.exe`
	input := newFakeInput(desktop)
	s := startTestServer(t, func(config *Config) {
		config.Desktop = desktop
		config.Input = input
		config.CDP = cdp.Config{Endpoint: endpoint, HTTPTimeout: 200 * time.Millisecond}
	})
	installBrowserProfile(t, s)
	token := s.token(t, auth.ScopeObserve)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBrowserBody("task-cdp-down"), nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	if payload["semantic"] != nil {
		t.Fatalf("semantic must be null when CDP is down: %+v", payload["semantic"])
	}
	observers, _ := payload["observers"].([]any)
	if len(observers) != 1 || observers[0] != "pixel" {
		t.Fatalf("observers = %+v", payload["observers"])
	}
	if payload["frame"] == nil {
		t.Fatal("the pixel frame must survive a CDP failure")
	}
}

func TestActRejectsSnapshotAfterCDPNavigation(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, input := startCDPServer(t, fake)
	installBrowserProfile(t, s)
	token := s.token(t)

	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBrowserBody("task-cdp-act"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	fake.setLoaderID("L-main-2")

	body := actBody("0c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-cdp-act", "task-cdp-act:step-1:click", snapshotID, version)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone {
		t.Fatalf("act after navigation = %d %+v", status, receipt)
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	if errorPayload["code"] != "stale_snapshot" {
		t.Fatalf("error = %+v", errorPayload)
	}
	details, _ := errorPayload["details"].(map[string]any)
	if details["reason"] != "semantic_generation_changed" {
		t.Fatalf("reason = %+v", details)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 0 {
		t.Fatalf("stale snapshot must not inject input: %d clicks", clicks)
	}
}

func countMethodCall(methods []string, wanted string) int {
	count := 0
	for _, method := range methods {
		if method == wanted {
			count++
		}
	}
	return count
}

func assertBoundsFloat(t *testing.T, name string, value any, want float64) {
	t.Helper()
	got, ok := value.(float64)
	if !ok {
		t.Fatalf("bounds %s is not a number: %+v", name, value)
	}
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("bounds %s = %f, want %f", name, got, want)
	}
}
