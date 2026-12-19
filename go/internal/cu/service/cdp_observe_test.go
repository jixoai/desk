package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

	mu                sync.Mutex
	loaderID          string
	evalElementCount  int
	evalElementName   string
	evalSecondName    string
	frameTreeDelay    time.Duration
	worldDelay        time.Duration
	actionOutcomes    map[string]map[string]any
	actionError       string
	actionExpressions []string
	versionHits       int
	listHits          int
	wsHits            int
	evalHits          int
	methods           []string
	contexts          map[int]string
	nextContext       int
	conns             []*websocket.Conn
}

func newFakeServiceCDP(t *testing.T) *fakeServiceCDP {
	t.Helper()
	fake := &fakeServiceCDP{
		t:                t,
		loaderID:         "L-main-1",
		evalElementCount: 1,
		evalElementName:  "Submit",
		contexts:         map[int]string{},
		nextContext:      10,
		actionOutcomes:   map[string]map[string]any{},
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

func (f *fakeServiceCDP) setActionOutcome(frameID string, outcome map[string]any) {
	f.mu.Lock()
	f.actionOutcomes[frameID] = outcome
	f.mu.Unlock()
}

func (f *fakeServiceCDP) setActionError(message string) {
	f.mu.Lock()
	f.actionError = message
	f.mu.Unlock()
}

func (f *fakeServiceCDP) setWorldDelay(delay time.Duration) {
	f.mu.Lock()
	f.worldDelay = delay
	f.mu.Unlock()
}

func (f *fakeServiceCDP) actionCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.actionExpressions)
}

func (f *fakeServiceCDP) actionExpressionList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.actionExpressions...)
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
		delay := f.frameTreeDelay
		f.mu.Unlock()
		if message.Method == "Page.getFrameTree" && delay > 0 {
			time.Sleep(delay)
		}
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
			f.mu.Lock()
			worldDelay := f.worldDelay
			f.mu.Unlock()
			if worldDelay > 0 {
				time.Sleep(worldDelay)
			}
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
				ContextID  int    `json:"contextId"`
				Expression string `json:"expression"`
			}
			_ = json.Unmarshal(message.Params, &params)
			f.mu.Lock()
			frameID := f.contexts[params.ContextID]
			count := f.evalElementCount
			name := f.evalElementName
			secondName := f.evalSecondName
			f.evalHits++
			actionOutcome := f.actionOutcomes[frameID]
			actionError := f.actionError
			if strings.Contains(params.Expression, "DESK_CU_ACTION") {
				f.actionExpressions = append(f.actionExpressions, params.Expression)
			}
			f.mu.Unlock()
			if strings.Contains(params.Expression, "DESK_CU_ACTION") && actionError != "" {
				errorResponse, _ := json.Marshal(map[string]any{
					"id":    message.ID,
					"error": map[string]any{"code": -32000, "message": actionError},
				})
				if err := conn.Write(context.Background(), websocket.MessageText, errorResponse); err != nil {
					return
				}
				continue
			}
			if strings.Contains(params.Expression, "DESK_CU_ACTION") {
				if actionOutcome == nil {
					actionOutcome = map[string]any{"found": true, "matched": true, "injected": true, "ok": true, "pattern": "click"}
				}
				result = map[string]any{"result": map[string]any{"type": "object", "value": actionOutcome}}
				break
			}
			result = map[string]any{"result": map[string]any{"type": "object", "value": serviceEvalFor(frameID, count, name, secondName)}}
		}
		response, _ := json.Marshal(map[string]any{"id": message.ID, "result": result})
		if err := conn.Write(context.Background(), websocket.MessageText, response); err != nil {
			return
		}
	}
}

func serviceEvalFor(frameID string, count int, name string, secondName string) map[string]any {
	if count < 1 {
		count = 1
	}
	elements := make([]any, 0, count)
	if frameID == "F-child" {
		elements = append(elements, map[string]any{
			"role": "link", "name": "More", "value": nil,
			"rect":    map[string]any{"x": 120, "y": 80, "width": 20, "height": 10},
			"states":  []string{"enabled", "focusable"},
			"actions": []string{"click"},
		})
	} else {
		elements = append(elements, map[string]any{
			"role": "button", "name": name, "value": nil,
			"rect":    map[string]any{"x": 100, "y": 50, "width": 100, "height": 25},
			"states":  []string{"enabled", "focusable"},
			"actions": []string{"click"},
		})
		for index := 1; index < count; index++ {
			extraRole := "generic"
			extraName := strings.Repeat("x", 400)
			if secondName != "" {
				extraRole = "button"
				extraName = secondName
			}
			elements = append(elements, map[string]any{
				"role": extraRole, "name": extraName, "value": nil,
				"rect":    map[string]any{"x": 100, "y": 60, "width": 100, "height": 25},
				"states":  []string{"enabled"},
				"actions": []string{"click"},
			})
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
		"elements":    elements,
		"truncated":   false,
	}
}

func (f *fakeServiceCDP) setEvalShape(count int, name string) {
	f.mu.Lock()
	f.evalElementCount = count
	f.evalElementName = name
	f.mu.Unlock()
}

func (f *fakeServiceCDP) setEvalSecondName(name string) {
	f.mu.Lock()
	f.evalSecondName = name
	f.mu.Unlock()
}

func (f *fakeServiceCDP) setFrameTreeDelay(delay time.Duration) {
	f.mu.Lock()
	f.frameTreeDelay = delay
	f.mu.Unlock()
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
	snapshotID := payload["snapshot_id"].(string)
	elements, _ := semantic["elements"].([]any)
	if len(elements) != 2 {
		t.Fatalf("elements = %+v", semantic["elements"])
	}
	first, _ := elements[0].(map[string]any)
	if first["ref"] != snapshotID+":e1" || first["role"] != "button" || first["frame_id"] != "F-main" {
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
	second, _ := elements[1].(map[string]any)
	if second["bounds"] != nil {
		t.Fatalf("iframe element must not expose a global bounds approximation: %+v", second)
	}
	states, _ := second["states"].([]any)
	foundFrameLocal := false
	for _, state := range states {
		if state == "frame_local" {
			foundFrameLocal = true
		}
	}
	if !foundFrameLocal {
		t.Fatalf("iframe element must be marked frame_local: %+v", second)
	}
	focus, _ := semantic["focus"].(map[string]any)
	if focus["ref"] != snapshotID+":e1" {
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
	if storedFirst["ref"] != snapshotID+":e1" {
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

func TestObserveCapturesPixelAfterSemantic(t *testing.T) {
	fake := newFakeServiceCDP(t)
	desktop := newFakeDesktop()
	desktop.window.Exe = `C:\Apps\chrome.exe`
	desktop.window.Title = "Example App - Chrome"
	input := newFakeInput(desktop)
	desktop.onCapture = func() {
		if _, list, _ := fake.counts(); list == 0 {
			t.Error("pixel frame was captured before the CDP semantic pass")
		}
	}
	s := startTestServer(t, func(config *Config) {
		config.Desktop = desktop
		config.Input = input
		config.CDP = cdp.Config{Endpoint: fake.endpoint()}
	})
	installBrowserProfile(t, s)
	token := s.token(t, auth.ScopeObserve)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBrowserBody("task-order"), nil)
	if status != 200 || payload["semantic"] == nil {
		t.Fatalf("observe = %d %+v", status, payload)
	}
}

func TestObserveFailClosedWhenCDPTargetHintMismatches(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, _ := startCDPServer(t, fake)
	installBrowserProfile(t, s)
	token := s.token(t, auth.ScopeObserve)
	body := observeBrowserBody("task-mismatch")
	body["app"] = map[string]any{"exe": "chrome.exe", "url": "https://no-such.example/page"}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	if payload["semantic"] != nil {
		t.Fatalf("a mismatched hint must fail closed to semantic=null: %+v", payload["semantic"])
	}
	observers, _ := payload["observers"].([]any)
	if len(observers) != 1 || observers[0] != "pixel" {
		t.Fatalf("observers = %+v", payload["observers"])
	}
}

func TestMetaAdvertisesCDPWithoutProbing(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, _ := startCDPServer(t, fake)
	token := s.token(t)
	status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/meta", token, nil, nil)
	if status != 200 {
		t.Fatalf("meta = %d %+v", status, payload)
	}
	capabilities, _ := payload["capabilities"].(map[string]any)
	observers, _ := capabilities["observers"].([]any)
	found := false
	for _, observer := range observers {
		if observer == "cdp" {
			found = true
		}
	}
	if !found {
		t.Fatalf("meta observers = %+v", observers)
	}
	if version, list, ws := fake.counts(); version != 0 || list != 0 || ws != 0 {
		t.Fatalf("meta must not probe CDP: version=%d list=%d ws=%d", version, list, ws)
	}
}

func TestObserveResponseBudgetTrimsSemantic(t *testing.T) {
	fake := newFakeServiceCDP(t)
	fake.setEvalShape(120, "Submit")
	desktop := newFakeDesktop()
	desktop.window.Exe = `C:\Apps\chrome.exe`
	desktop.window.Title = "Example App - Chrome"
	input := newFakeInput(desktop)
	const limit = 8 << 10
	s := startTestServer(t, func(config *Config) {
		config.Desktop = desktop
		config.Input = input
		config.CDP = cdp.Config{Endpoint: fake.endpoint()}
		config.MaxObserveResponseBytes = limit
	})
	installBrowserProfile(t, s)
	token := s.token(t, auth.ScopeObserve)
	body := observeBrowserBody("task-budget")
	body["options"] = map[string]any{"frame": "none", "semantic": "auto"}
	encoded, _ := json.Marshal(body)
	request, _ := http.NewRequest(http.MethodPost, s.base+"/cu/v1/observe", bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Desk-CU-Contract", "1")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode != 200 {
		t.Fatalf("observe = %d %s", response.StatusCode, raw)
	}
	if len(raw) > limit {
		t.Fatalf("observe response = %d bytes, limit %d", len(raw), limit)
	}
	payload := map[string]any{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	semantic, _ := payload["semantic"].(map[string]any)
	if semantic == nil || semantic["truncated"] != true {
		t.Fatalf("semantic must be trimmed and marked truncated: %+v", semantic)
	}
	elements, _ := semantic["elements"].([]any)
	if len(elements) >= 120 {
		t.Fatalf("semantic elements were not trimmed: %d", len(elements))
	}
}

func TestObserveResponseBudgetRejectsOversizedBase(t *testing.T) {
	fake := newFakeServiceCDP(t)
	desktop := newFakeDesktop()
	desktop.window.Exe = `C:\Apps\chrome.exe`
	input := newFakeInput(desktop)
	s := startTestServer(t, func(config *Config) {
		config.Desktop = desktop
		config.Input = input
		config.CDP = cdp.Config{Endpoint: fake.endpoint()}
		config.MaxObserveResponseBytes = 200
	})
	installBrowserProfile(t, s)
	token := s.token(t, auth.ScopeObserve)
	body := observeBrowserBody("task-budget-reject")
	body["options"] = map[string]any{"frame": "none", "semantic": "auto"}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != http.StatusRequestEntityTooLarge || errorCode(payload) != "payload_too_large" {
		t.Fatalf("observe = %d %+v", status, payload)
	}
}

func TestSnapshotStoreEnforcesSemanticBudget(t *testing.T) {
	fixed := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := newSnapshotStore(func() time.Time { return fixed }, 3000)
	for index := 0; index < 12; index++ {
		store.add(&snapshotRecord{
			ID:        fmt.Sprintf("snap-%02d", index),
			CreatedAt: fixed,
			Semantic: semanticFromCDP(&cdp.Snapshot{
				Provider: "cdp",
				Elements: []cdp.Element{{Ref: strings.Repeat("x", 500), Role: "button"}},
			}),
		})
	}
	if store.semanticBytes > 3000 {
		t.Fatalf("semantic bytes = %d, budget 3000", store.semanticBytes)
	}
	if len(store.records) >= 12 {
		t.Fatalf("records = %d, oldest snapshots were not evicted", len(store.records))
	}
	if _, ok := store.get("snap-00"); ok {
		t.Fatal("oldest snapshot must be evicted")
	}
	if _, ok := store.get("snap-11"); !ok {
		t.Fatal("newest snapshot must be retained")
	}
}

func TestActSucceedsForUnchangedCDPSnapshot(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, input := startCDPServer(t, fake)
	installBrowserProfile(t, s)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBrowserBody("task-ok"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	body := actBody("1c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-ok", "task-ok:step-1:click", snapshotID, version)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 1 {
		t.Fatalf("clicks = %d", clicks)
	}
}

func TestActRejectsSnapshotWhenCDPGenerationUnavailable(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, input := startCDPServer(t, fake)
	installBrowserProfile(t, s)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBrowserBody("task-down-act"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	fake.server.Close()

	body := actBody("2c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-down-act", "task-down-act:step-1:click", snapshotID, version)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	details, _ := errorPayload["details"].(map[string]any)
	if errorPayload["code"] != "stale_snapshot" || details["reason"] != "semantic_generation_unavailable" {
		t.Fatalf("error = %+v", errorPayload)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 0 {
		t.Fatalf("stale snapshot must not inject input: %d clicks", clicks)
	}
}

func TestActRejectsCrossSnapshotRef(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, input := startCDPServer(t, fake)
	installBrowserProfile(t, s)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBrowserBody("task-ref"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	body := actBody("3c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-ref", "task-ref:step-1:click", snapshotID, version)
	action := body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": "snap_other:e1"}
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	details, _ := errorPayload["details"].(map[string]any)
	if errorPayload["code"] != "stale_snapshot" || details["reason"] != "stale_ref" {
		t.Fatalf("error = %+v", errorPayload)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 0 {
		t.Fatalf("cross-snapshot ref must not inject input: %d clicks", clicks)
	}
}
