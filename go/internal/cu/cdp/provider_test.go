package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeCDP is a loopback HTTP + WebSocket endpoint that speaks just enough CDP
// for the read-only observer.
type fakeCDP struct {
	t      *testing.T
	server *httptest.Server
	wsBase string

	mu             sync.Mutex
	tabs           []targetInfo
	frameTree      frameTree
	evals          map[string]evalResult
	delay          time.Duration
	wsOverride     string
	versionBrowser string
	visibility     map[string]string
	focused        map[string]bool
	errorMethods   map[string]string
	methodDelays   map[string]time.Duration
	redirectList   string
	rawList        []byte
	actionOutcomes map[string]map[string]any
	actionRaws     map[string]json.RawMessage
	versionHits    int
	listHits       int
	wsHits         int
	methods        []string
	contexts       map[int]string
	nextContext    int
	conns          []*websocket.Conn
}

func newFakeCDP(t *testing.T, frameTree frameTree, evals map[string]evalResult) *fakeCDP {
	t.Helper()
	fake := &fakeCDP{
		t:              t,
		frameTree:      frameTree,
		evals:          evals,
		contexts:       map[int]string{},
		nextContext:    100,
		versionBrowser: "Chrome/120.0",
		visibility:     map[string]string{},
		focused:        map[string]bool{},
		errorMethods:   map[string]string{},
		methodDelays:   map[string]time.Duration{},
		actionOutcomes: map[string]map[string]any{},
		actionRaws:     map[string]json.RawMessage{},
	}
	fake.tabs = []targetInfo{{
		ID: "tab-1", Title: "Example App", URL: "https://example.com/app", Type: "page",
	}}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.versionHits++
		browser := fake.versionBrowser
		fake.mu.Unlock()
		writeFakeJSON(w, map[string]any{
			"Browser":              browser,
			"webSocketDebuggerUrl": fake.browserWS(),
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.listHits++
		tabs := append([]targetInfo(nil), fake.tabs...)
		override := fake.wsOverride
		redirect := fake.redirectList
		raw := append([]byte(nil), fake.rawList...)
		fake.mu.Unlock()
		if redirect != "" {
			http.Redirect(w, r, redirect, http.StatusFound)
			return
		}
		if raw != nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(raw)
			return
		}
		out := make([]map[string]any, 0, len(tabs))
		for _, tab := range tabs {
			wsURL := override
			if wsURL == "" {
				wsURL = fake.wsBase + "/devtools/page/" + tab.ID
			}
			out = append(out, map[string]any{
				"id":                   tab.ID,
				"title":                tab.Title,
				"url":                  tab.URL,
				"type":                 tab.Type,
				"webSocketDebuggerUrl": wsURL,
			})
		}
		writeFakeJSON(w, out)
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

func (f *fakeCDP) browserWS() string {
	return f.wsBase + "/devtools/browser/fake"
}

func (f *fakeCDP) endpoint() string { return f.server.URL }

func (f *fakeCDP) setTabs(tabs ...targetInfo) {
	f.mu.Lock()
	f.tabs = tabs
	f.mu.Unlock()
}

func (f *fakeCDP) setFrameTree(tree frameTree) {
	f.mu.Lock()
	f.frameTree = tree
	f.mu.Unlock()
}

func (f *fakeCDP) setLoaderID(id string) {
	f.mu.Lock()
	f.frameTree.Frame.LoaderID = id
	f.mu.Unlock()
}

func (f *fakeCDP) setDelay(delay time.Duration) {
	f.mu.Lock()
	f.delay = delay
	f.mu.Unlock()
}

func (f *fakeCDP) setWSOverride(raw string) {
	f.mu.Lock()
	f.wsOverride = raw
	f.mu.Unlock()
}

func (f *fakeCDP) setVersionBrowser(browser string) {
	f.mu.Lock()
	f.versionBrowser = browser
	f.mu.Unlock()
}

func (f *fakeCDP) setVisibility(tabID, visible string, focused bool) {
	f.mu.Lock()
	f.visibility[tabID] = visible
	f.focused[tabID] = focused
	f.mu.Unlock()
}

func (f *fakeCDP) setErrorMethod(method, message string) {
	f.mu.Lock()
	f.errorMethods[method] = message
	f.mu.Unlock()
}

func (f *fakeCDP) setMethodDelay(method string, delay time.Duration) {
	f.mu.Lock()
	f.methodDelays[method] = delay
	f.mu.Unlock()
}

func (f *fakeCDP) setRedirectTo(target string) {
	f.mu.Lock()
	f.redirectList = target
	f.mu.Unlock()
}

func (f *fakeCDP) setRawList(raw []byte) {
	f.mu.Lock()
	f.rawList = raw
	f.mu.Unlock()
}

func (f *fakeCDP) setEval(frameID string, eval evalResult) {
	f.mu.Lock()
	f.evals[frameID] = eval
	f.mu.Unlock()
}

func (f *fakeCDP) setActionOutcome(frameID string, outcome map[string]any) {
	f.mu.Lock()
	f.actionOutcomes[frameID] = outcome
	f.mu.Unlock()
}

func (f *fakeCDP) setActionRaw(frameID string, raw json.RawMessage) {
	f.mu.Lock()
	f.actionRaws[frameID] = raw
	f.mu.Unlock()
}

func (f *fakeCDP) counts() (version, list, ws int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.versionHits, f.listHits, f.wsHits
}

func (f *fakeCDP) methodCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

func (f *fakeCDP) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	tabID := strings.TrimPrefix(r.URL.Path, "/devtools/page/")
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
		delay := f.delay
		if methodDelay, ok := f.methodDelays[message.Method]; ok {
			delay = methodDelay
		}
		tree := f.frameTree
		evals := f.evals
		errorMessage := f.errorMethods[message.Method]
		visible := f.visibility[tabID]
		focused := f.focused[tabID]
		f.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		if errorMessage != "" {
			response, _ := json.Marshal(map[string]any{
				"id":    message.ID,
				"error": map[string]any{"code": -32000, "message": errorMessage},
			})
			_ = conn.Write(context.Background(), websocket.MessageText, response)
			continue
		}
		result := map[string]any{}
		switch message.Method {
		case "Page.getFrameTree":
			result = map[string]any{"frameTree": tree}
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
				ContextID  int    `json:"contextId"`
				Expression string `json:"expression"`
			}
			_ = json.Unmarshal(message.Params, &params)
			if params.ContextID == 0 {
				// Activity probe used by active-tab selection.
				result = map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{
					"visible": visible,
					"focused": focused,
				}}}
				break
			}
			f.mu.Lock()
			frameID := f.contexts[params.ContextID]
			eval := evals[frameID]
			action := f.actionOutcomes[frameID]
			actionRaw := f.actionRaws[frameID]
			f.mu.Unlock()
			if strings.Contains(params.Expression, "DESK_CU_ACTION") {
				if actionRaw != nil {
					result = map[string]any{"result": map[string]any{"type": "object", "value": actionRaw}}
					break
				}
				result = map[string]any{"result": map[string]any{"type": "object", "value": action}}
				break
			}
			result = map[string]any{"result": map[string]any{"type": "object", "value": eval}}
		}
		response, _ := json.Marshal(map[string]any{"id": message.ID, "result": result})
		if err := conn.Write(context.Background(), websocket.MessageText, response); err != nil {
			return
		}
	}
}

func writeFakeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func sampleFrameTree() frameTree {
	return frameTree{
		Frame: frameNode{
			ID: "F-main", LoaderID: "L-main-1", URL: "https://example.com/app", Name: "main",
		},
		ChildFrames: []frameTree{{
			Frame: frameNode{
				ID: "F-child", ParentID: "F-main", LoaderID: "L-child-1",
				URL: "https://frames.example/widget", Name: "widget",
			},
		}},
	}
}

func sampleEvals() map[string]evalResult {
	main := evalResult{Title: "Example App", URL: "https://example.com/app"}
	main.Scroll.X = 10
	main.Scroll.Y = 20
	main.Scroll.ViewportWidth = 400
	main.Scroll.ViewportHeight = 275
	main.Scroll.DocumentWidth = 800
	main.Scroll.DocumentHeight = 1200
	main.Metrics.ScreenX = 0
	main.Metrics.ScreenY = 0
	main.Metrics.OuterWidth = 400
	main.Metrics.OuterHeight = 300
	main.Metrics.InnerWidth = 400
	main.Metrics.InnerHeight = 275
	main.Metrics.DevicePixelRatio = 2
	main.FocusIndex = 0
	main.Elements = []evalElement{
		{
			Role: "button", Name: "Submit",
			Rect: evalRect{X: 100, Y: 50, Width: 100, Height: 25},
		},
		{
			Role: "textbox", Name: "Email", Value: stringPtr("a@b.example"),
			Rect: evalRect{X: 150, Y: 100, Width: 50, Height: 20},
		},
	}
	child := evalResult{Title: "Widget", URL: "https://frames.example/widget"}
	child.Scroll.X = 0
	child.Scroll.Y = 5
	child.Scroll.ViewportWidth = 400
	child.Scroll.ViewportHeight = 275
	child.Metrics = main.Metrics
	child.FocusIndex = -1
	child.Elements = []evalElement{{
		Role: "link", Name: "More",
		Rect: evalRect{X: 120, Y: 80, Width: 20, Height: 10},
	}}
	return map[string]evalResult{"F-main": main, "F-child": child}
}

func stringPtr(value string) *string { return &value }

func TestObserveBuildsTabsFramesScrollRefsAndBounds(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setTabs(
		targetInfo{ID: "tab-1", Title: "Other", URL: "https://other.example/", Type: "page"},
		targetInfo{ID: "tab-2", Title: "Example App", URL: "https://example.com/app", Type: "page"},
	)
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	request := Request{
		SnapshotID: "snap_test",
		URL:        "https://example.com/app",
		CaptureX:   100, CaptureY: 50, CaptureW: 800, CaptureH: 600,
		MaxNodes: 100,
	}
	snapshot, err := provider.Observe(context.Background(), request)
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if snapshot.Provider != "cdp" || snapshot.SnapshotID != "snap_test" || snapshot.Generation == "" {
		t.Fatalf("snapshot header = %+v", snapshot)
	}
	if !snapshot.Complete || snapshot.Truncated {
		t.Fatalf("complete/truncated = %v/%v", snapshot.Complete, snapshot.Truncated)
	}
	if len(snapshot.Tabs) != 2 || snapshot.Tabs[0].Active || snapshot.Tabs[1].Active {
		t.Fatalf("tabs = %+v", snapshot.Tabs)
	}
	if snapshot.Handle == nil || snapshot.Handle.TargetID != "tab-2" {
		t.Fatalf("selected target = %+v", snapshot.Handle)
	}
	if len(snapshot.Frames) != 2 {
		t.Fatalf("frames = %+v", snapshot.Frames)
	}
	if !snapshot.Frames[0].Main || snapshot.Frames[1].Main || snapshot.Frames[1].ParentID != "F-main" {
		t.Fatalf("frame tree = %+v", snapshot.Frames)
	}
	if !snapshot.Frames[0].Observed || !snapshot.Frames[1].Observed {
		t.Fatalf("frames not observed = %+v", snapshot.Frames)
	}
	if snapshot.Scroll == nil || snapshot.Scroll.X != 10 || snapshot.Scroll.Y != 20 ||
		snapshot.Scroll.DocumentHeight != 1200 {
		t.Fatalf("scroll = %+v", snapshot.Scroll)
	}
	if len(snapshot.Elements) != 3 {
		t.Fatalf("elements = %+v", snapshot.Elements)
	}
	wantRefs := []string{"snap_test:e1", "snap_test:e2", "snap_test:e3"}
	for index, want := range wantRefs {
		if snapshot.Elements[index].Ref != want {
			t.Fatalf("ref[%d] = %q, want %q", index, snapshot.Elements[index].Ref, want)
		}
	}
	if snapshot.Elements[0].FrameID != "F-main" || snapshot.Elements[2].FrameID != "F-child" {
		t.Fatalf("element frame ids = %+v", snapshot.Elements)
	}
	if snapshot.Focus == nil || snapshot.Focus.Ref != "snap_test:e1" {
		t.Fatalf("focus = %+v", snapshot.Focus)
	}
	bounds := snapshot.Elements[0].Bounds
	if bounds == nil || bounds.Space != "normalized_0_1" {
		t.Fatalf("bounds = %+v", bounds)
	}
	assertClose(t, "x", bounds.X, 0.125)
	assertClose(t, "y", bounds.Y, 1.0/6.0)
	assertClose(t, "w", bounds.W, 0.25)
	assertClose(t, "h", bounds.H, 1.0/12.0)
	if snapshot.Root == nil || snapshot.Root.Ref != "snap_test:e0" || snapshot.Root.Name != "Example App" {
		t.Fatalf("root = %+v", snapshot.Root)
	}
	if snapshot.NodesObserved != 4 {
		t.Fatalf("nodes observed = %d", snapshot.NodesObserved)
	}

	methods := fake.methodCalls()
	for _, method := range methods {
		if method == "Page.captureScreenshot" || method == "Page.captureSnapshot" {
			t.Fatalf("observer must not capture images: %v", methods)
		}
	}

	// A repeated observation of the same DOM uses stable refs and bounds.
	again, err := provider.Observe(context.Background(), request)
	if err != nil {
		t.Fatalf("second observe: %v", err)
	}
	for index := range snapshot.Elements {
		if again.Elements[index].Ref != snapshot.Elements[index].Ref {
			t.Fatalf("refs changed: %q vs %q", again.Elements[index].Ref, snapshot.Elements[index].Ref)
		}
		firstBounds := snapshot.Elements[index].Bounds
		secondBounds := again.Elements[index].Bounds
		if (firstBounds == nil) != (secondBounds == nil) {
			t.Fatalf("bounds presence changed at %d", index)
		}
		if firstBounds != nil && *firstBounds != *secondBounds {
			t.Fatalf("bounds changed at %d", index)
		}
	}
	if snapshot.Elements[2].Bounds != nil {
		t.Fatalf("iframe element must be frame-local without global bounds: %+v", snapshot.Elements[2])
	}
	if !contains(snapshot.Elements[2].States, "frame_local") {
		t.Fatalf("iframe element states = %+v", snapshot.Elements[2].States)
	}
}

func TestObserveRejectsNonLoopbackEndpointAndWebSocket(t *testing.T) {
	if _, err := New(Config{Endpoint: "http://10.0.0.1:9222"}); !errors.Is(err, ErrNotLoopback) {
		t.Fatalf("non-loopback endpoint error = %v", err)
	}
	if _, err := New(Config{Endpoint: "https://127.0.0.1:9222"}); !errors.Is(err, ErrNotLoopback) {
		t.Fatalf("https endpoint error = %v", err)
	}
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setWSOverride("ws://10.0.0.1:9222/devtools/page/tab-1")
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Observe(context.Background(), Request{CaptureW: 10, CaptureH: 10}); !errors.Is(err, ErrNotLoopback) {
		t.Fatalf("non-loopback websocket error = %v", err)
	}
}

func TestObserveRejectsNonLoopbackRedirect(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setRedirectTo("http://10.0.0.1:9222/json/list")
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Observe(context.Background(), Request{CaptureW: 10, CaptureH: 10}); !errors.Is(err, ErrNotLoopback) {
		t.Fatalf("redirect error = %v", err)
	}
}

func TestRedirectRequiresExplicitLoopbackPort(t *testing.T) {
	parsed, err := url.Parse("http://127.0.0.1/json/list")
	if err != nil {
		t.Fatal(err)
	}
	if err := validateLoopbackURL(parsed); !errors.Is(err, ErrNotLoopback) {
		t.Fatalf("portless redirect error = %v", err)
	}
}

func TestObservePayloadTooLarge(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	raw := make([]byte, (64<<10)+1024)
	for index := range raw {
		raw[index] = 'x'
	}
	fake.setRawList(raw)
	provider, err := New(Config{Endpoint: fake.endpoint(), MaxResponseBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Observe(context.Background(), Request{CaptureW: 10, CaptureH: 10}); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("payload error = %v", err)
	}
}

func TestObserveProtocolError(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setErrorMethod("Page.getFrameTree", "tree exploded")
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Observe(context.Background(), Request{CaptureW: 10, CaptureH: 10}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("protocol error = %v", err)
	}
}

func TestObserveMainFrameDomFailureReturnsError(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setErrorMethod("Runtime.evaluate", "dom unavailable")
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Observe(context.Background(), Request{
		SnapshotID: "snap-fail", CaptureX: 0, CaptureY: 0, CaptureW: 800, CaptureH: 600,
	}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("main DOM failure error = %v", err)
	}
}

func TestSelectTargetTitleNormalizationAndFailClosed(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setTabs(
		targetInfo{ID: "tab-1", Title: "Example App", URL: "https://example.com/app", Type: "page"},
		targetInfo{ID: "tab-2", Title: "Other", URL: "https://other.example/", Type: "page"},
	)
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := provider.Observe(context.Background(), Request{
		SnapshotID: "snap-title", Title: "Example App - Google Chrome", CaptureX: 0, CaptureY: 0, CaptureW: 800, CaptureH: 600,
	})
	if err != nil {
		t.Fatalf("title observe: %v", err)
	}
	if snapshot.Handle.TargetID != "tab-1" {
		t.Fatalf("title selected %s", snapshot.Handle.TargetID)
	}
	if _, err := provider.Observe(context.Background(), Request{
		SnapshotID: "snap-miss", Title: "Nonexistent Page", CaptureW: 800, CaptureH: 600,
	}); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("mismatched title error = %v", err)
	}
	snapshot, err = provider.Observe(context.Background(), Request{
		SnapshotID: "snap-domain", Domain: "other.example", CaptureX: 0, CaptureY: 0, CaptureW: 800, CaptureH: 600,
	})
	if err != nil {
		t.Fatalf("domain observe: %v", err)
	}
	if snapshot.Handle.TargetID != "tab-2" {
		t.Fatalf("domain selected %s", snapshot.Handle.TargetID)
	}
}

func TestSelectTargetPrefersActiveTab(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setTabs(
		targetInfo{ID: "tab-1", Title: "One", URL: "https://one.example/", Type: "page"},
		targetInfo{ID: "tab-2", Title: "Two", URL: "https://two.example/", Type: "page"},
	)
	fake.setVisibility("tab-1", "hidden", false)
	fake.setVisibility("tab-2", "visible", true)
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := provider.Observe(context.Background(), Request{
		SnapshotID: "snap-active", CaptureX: 0, CaptureY: 0, CaptureW: 800, CaptureH: 600,
	})
	if err != nil {
		t.Fatalf("active observe: %v", err)
	}
	if snapshot.Handle.TargetID != "tab-2" {
		t.Fatalf("active selected %s", snapshot.Handle.TargetID)
	}
	if !snapshot.Tabs[1].Active || snapshot.Tabs[0].Active {
		t.Fatalf("active flags = %+v", snapshot.Tabs)
	}
}

func TestDiscoverSelectsBrowserEndpointByExe(t *testing.T) {
	chrome := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	chrome.setVersionBrowser("Chrome/120.0")
	chrome.setTabs(targetInfo{ID: "tab-chrome", Title: "Chrome App", URL: "https://chrome.example/", Type: "page"})
	edge := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	edge.setVersionBrowser("Edg/120.0")
	edge.setTabs(targetInfo{ID: "tab-edge", Title: "Edge App", URL: "https://edge.example/", Type: "page"})

	ports := []int{portOfEndpoint(t, chrome.server.URL), portOfEndpoint(t, edge.server.URL)}
	provider, err := New(Config{Ports: ports})
	if err != nil {
		t.Fatal(err)
	}
	chromeSnapshot, err := provider.Observe(context.Background(), Request{
		Exe: "chrome.exe", SnapshotID: "snap-chrome", CaptureX: 0, CaptureY: 0, CaptureW: 800, CaptureH: 600,
	})
	if err != nil {
		t.Fatalf("chrome observe: %v", err)
	}
	if chromeSnapshot.Tabs[0].Title != "Chrome App" {
		t.Fatalf("chrome endpoint = %+v", chromeSnapshot.Tabs)
	}
	edgeSnapshot, err := provider.Observe(context.Background(), Request{
		Exe: "msedge.exe", SnapshotID: "snap-edge", CaptureX: 0, CaptureY: 0, CaptureW: 800, CaptureH: 600,
	})
	if err != nil {
		t.Fatalf("edge observe: %v", err)
	}
	if edgeSnapshot.Tabs[0].Title != "Edge App" {
		t.Fatalf("edge endpoint = %+v", edgeSnapshot.Tabs)
	}
	onlyEdge, err := New(Config{Ports: []int{portOfEndpoint(t, edge.server.URL)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := onlyEdge.Observe(context.Background(), Request{
		Exe: "chrome.exe", SnapshotID: "snap-wrong", CaptureW: 800, CaptureH: 600,
	}); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("cross-browser fail-closed error = %v", err)
	}
}

func TestDiscoverExplicitEndpointSkipsVersionProbe(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Observe(context.Background(), Request{
		SnapshotID: "snap-explicit", CaptureX: 0, CaptureY: 0, CaptureW: 800, CaptureH: 600,
	}); err != nil {
		t.Fatal(err)
	}
	if version, _, _ := fake.counts(); version != 0 {
		t.Fatalf("explicit endpoint must not probe /json/version, got %d", version)
	}
}

func portOfEndpoint(t *testing.T, raw string) int {
	t.Helper()
	index := strings.LastIndex(raw, ":")
	if index < 0 {
		t.Fatalf("endpoint has no port: %s", raw)
	}
	port, err := strconv.Atoi(raw[index+1:])
	if err != nil {
		t.Fatalf("endpoint port: %v", err)
	}
	return port
}

func TestObserveUnavailableIsFastAndTyped(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	endpoint := fake.endpoint()
	fake.server.Close()
	provider, err := New(Config{Endpoint: endpoint, HTTPTimeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = provider.Observe(context.Background(), Request{CaptureW: 100, CaptureH: 100})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("observe error = %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("unavailable observe took %s", elapsed)
	}
}

func TestObserveTimeoutMapsToErrTimeout(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setDelay(400 * time.Millisecond)
	provider, err := New(Config{
		Endpoint:       fake.endpoint(),
		CommandTimeout: 50 * time.Millisecond,
		ObserveTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = provider.Observe(context.Background(), Request{CaptureW: 100, CaptureH: 100})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("observe error = %v", err)
	}
}

func TestObserveTruncatesNodeBudget(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := provider.Observe(context.Background(), Request{
		CaptureX: 0, CaptureY: 0, CaptureW: 800, CaptureH: 600, MaxNodes: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Elements) != 1 {
		t.Fatalf("elements = %d, want 1 (root reserves one node)", len(snapshot.Elements))
	}
	if snapshot.NodesObserved != 2 {
		t.Fatalf("nodes observed = %d", snapshot.NodesObserved)
	}
	if !snapshot.Truncated || snapshot.Complete {
		t.Fatalf("truncated/complete = %v/%v", snapshot.Truncated, snapshot.Complete)
	}
}

func TestGenerationChangesOnNavigation(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := provider.Observe(context.Background(), Request{CaptureW: 100, CaptureH: 100})
	if err != nil {
		t.Fatal(err)
	}
	first := snapshot.Handle.Generation
	evalsBefore := countMethod(fake.methodCalls(), "Runtime.evaluate")
	fake.setLoaderID("L-main-2")
	second, err := provider.Generation(context.Background(), *snapshot.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("generation did not change after navigation: %s", first)
	}
	if countMethod(fake.methodCalls(), "Runtime.evaluate") != evalsBefore {
		t.Fatal("generation check must not evaluate the DOM")
	}
}

func TestSnapshotWireShape(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := provider.Observe(context.Background(), Request{
		SnapshotID: "snap_wire", CaptureX: 100, CaptureY: 50, CaptureW: 800, CaptureH: 600, MaxNodes: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		`"provider":"cdp"`, `"snapshot_id":"snap_wire"`, `"complete"`, `"truncated"`,
		`"nodes_observed"`, `"generation"`, `"root"`, `"elements"`, `"tabs"`, `"frames"`,
		`"scroll"`, `"focus"`, `"limitations"`,
	} {
		if !strings.Contains(string(raw), field) {
			t.Fatalf("semantic payload missing %s: %s", field, raw)
		}
	}
	if strings.Contains(string(raw), `"web_socket_url"`) {
		t.Fatalf("internal WebSocket URL leaked: %s", raw)
	}
}

func TestExecuteRunsStructuredDOMAction(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setActionOutcome("F-main", map[string]any{
		"found": true, "matched": true, "injected": true, "ok": true,
		"pattern": "click", "role": "button", "sensitive": false,
	})
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.Execute(context.Background(), ActionRequest{
		Handle: Handle{
			Endpoint:     fake.endpoint(),
			TargetID:     "tab-1",
			WebSocketURL: fake.wsBase + "/devtools/page/tab-1",
		},
		FrameID:  "F-main",
		Ref:      "snap:e1",
		Ordinal:  0,
		Action:   "click",
		Expected: ActionIdentity{Role: "button", Name: "Submit"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Injected || result.Pattern != "click" || result.Backend != "cdp" {
		t.Fatalf("result = %+v", result)
	}
	if countMethod(fake.methodCalls(), "Runtime.evaluate") == 0 {
		t.Fatal("the DOM action must be evaluated")
	}
	if countMethod(fake.methodCalls(), "Page.captureScreenshot") != 0 {
		t.Fatal("the DOM action must not capture a screenshot")
	}
}

func TestExecuteElementMissingAndUnsupportedAreTyped(t *testing.T) {
	cases := []struct {
		name    string
		outcome map[string]any
		want    error
	}{
		{"missing", map[string]any{"found": false, "matched": false, "ok": false}, ErrNoTarget},
		{"changed", map[string]any{"found": true, "matched": false, "ok": false}, ErrNoTarget},
		{"unsupported", map[string]any{"found": true, "matched": true, "ok": false, "reason": "unsupported"}, ErrNotSupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
			fake.setActionOutcome("F-main", tc.outcome)
			provider, err := New(Config{Endpoint: fake.endpoint()})
			if err != nil {
				t.Fatal(err)
			}
			_, err = provider.Execute(context.Background(), ActionRequest{
				Handle: Handle{
					Endpoint:     fake.endpoint(),
					TargetID:     "tab-1",
					WebSocketURL: fake.wsBase + "/devtools/page/tab-1",
				},
				FrameID: "F-main",
				Ref:     "snap:e1",
				Ordinal: 0,
				Action:  "click",
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestExecuteRejectsNonLoopbackWebSocketAndMissingFrame(t *testing.T) {
	provider, err := New(Config{Endpoint: "http://127.0.0.1:9222"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Execute(context.Background(), ActionRequest{
		Handle:  Handle{WebSocketURL: "ws://evil.example:9222/devtools/page/1"},
		FrameID: "F-main",
		Action:  "click",
	}); !errors.Is(err, ErrNotLoopback) {
		t.Fatalf("non-loopback err = %v", err)
	}
	if _, err := provider.Execute(context.Background(), ActionRequest{
		Handle:  Handle{WebSocketURL: "ws://127.0.0.1:1/devtools/page/1"},
		FrameID: "",
		Action:  "click",
	}); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("missing frame err = %v", err)
	}
}

func TestExecuteMalformedResultIsPossiblyInjected(t *testing.T) {
	fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
	fake.setActionRaw("F-main", json.RawMessage(`"not-an-object"`))
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.Execute(context.Background(), ActionRequest{
		Handle:   Handle{Endpoint: fake.endpoint(), TargetID: "tab-1", WebSocketURL: fake.wsBase + "/devtools/page/tab-1"},
		FrameID:  "F-main",
		Ref:      "snap:e1",
		Action:   "click",
		Expected: ActionIdentity{Role: "button", Name: "Submit"},
	})
	if !errors.Is(err, ErrProtocol) {
		t.Fatalf("err = %v", err)
	}
	if result == nil || !result.Injected {
		t.Fatalf("malformed result must be possibly injected: %+v", result)
	}
}

func TestExecuteDisabledAndReadonlyAreUnsupported(t *testing.T) {
	for _, reason := range []string{"disabled", "readonly"} {
		t.Run(reason, func(t *testing.T) {
			fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
			fake.setActionOutcome("F-main", map[string]any{
				"found": true, "matched": true, "injected": false, "ok": false, "reason": reason,
			})
			provider, err := New(Config{Endpoint: fake.endpoint()})
			if err != nil {
				t.Fatal(err)
			}
			result, err := provider.Execute(context.Background(), ActionRequest{
				Handle:   Handle{Endpoint: fake.endpoint(), TargetID: "tab-1", WebSocketURL: fake.wsBase + "/devtools/page/tab-1"},
				FrameID:  "F-main",
				Ref:      "snap:e1",
				Action:   "click",
				Expected: ActionIdentity{Role: "button", Name: "Submit"},
			})
			if !errors.Is(err, ErrNotSupported) {
				t.Fatalf("err = %v", err)
			}
			if result == nil || result.Injected {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestExecuteWorldSetupFailureIsNotInjected(t *testing.T) {
	t.Run("protocol", func(t *testing.T) {
		fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
		fake.setErrorMethod("Page.createIsolatedWorld", "no such frame")
		provider, err := New(Config{Endpoint: fake.endpoint()})
		if err != nil {
			t.Fatal(err)
		}
		result, err := provider.Execute(context.Background(), ActionRequest{
			Handle:   Handle{Endpoint: fake.endpoint(), TargetID: "tab-1", WebSocketURL: fake.wsBase + "/devtools/page/tab-1"},
			FrameID:  "F-main",
			Ref:      "snap:e1",
			Action:   "click",
			Expected: ActionIdentity{Role: "button", Name: "Submit"},
		})
		if !errors.Is(err, ErrNoTarget) {
			t.Fatalf("err = %v", err)
		}
		if result == nil || result.Injected {
			t.Fatalf("world setup failure must not be injected: %+v", result)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		fake := newFakeCDP(t, sampleFrameTree(), sampleEvals())
		fake.setMethodDelay("Page.createIsolatedWorld", 500*time.Millisecond)
		provider, err := New(Config{Endpoint: fake.endpoint(), CommandTimeout: 50 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		result, err := provider.Execute(context.Background(), ActionRequest{
			Handle:   Handle{Endpoint: fake.endpoint(), TargetID: "tab-1", WebSocketURL: fake.wsBase + "/devtools/page/tab-1"},
			FrameID:  "F-main",
			Ref:      "snap:e1",
			Action:   "click",
			Expected: ActionIdentity{Role: "button", Name: "Submit"},
		})
		if !errors.Is(err, ErrTimeout) {
			t.Fatalf("err = %v", err)
		}
		if result == nil || result.Injected {
			t.Fatalf("world setup timeout must not be injected: %+v", result)
		}
	})
}

func TestActionScriptEmbedsTextSafelyAndMarksItself(t *testing.T) {
	script := buildActionScript(ActionRequest{
		Ordinal:  3,
		Action:   "set_value",
		Text:     `a"b`,
		Expected: ActionIdentity{Role: "textbox", Name: "Search"},
	})
	if !strings.Contains(script, "DESK_CU_ACTION") {
		t.Fatal("action script is not identifiable")
	}
	if !strings.Contains(script, `"a\"b"`) {
		t.Fatalf("text was not JSON-escaped: %s", script)
	}
}

func TestObservePreservesOrdinalAfterDroppedElement(t *testing.T) {
	evals := map[string]evalResult{
		"F-main": {
			Title: "Example App",
			URL:   "https://example.com/app",
			Metrics: evalMetrics{
				ScreenX: 0, ScreenY: 0, OuterWidth: 400, OuterHeight: 320,
				InnerWidth: 400, InnerHeight: 300, DevicePixelRatio: 1,
			},
			Elements: []evalElement{
				{Role: "button", Name: "Save", Rect: evalRect{X: -5000, Y: 10, Width: 100, Height: 20}},
				{Role: "button", Name: "Save", Rect: evalRect{X: 20, Y: 20, Width: 100, Height: 20}},
			},
		},
	}
	// Only the main frame is returned.
	tree := frameTree{Frame: frameNode{ID: "F-main", LoaderID: "L1", URL: "https://example.com/app", Name: "main"}}
	fake := newFakeCDP(t, tree, evals)
	provider, err := New(Config{Endpoint: fake.endpoint()})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := provider.Observe(context.Background(), Request{
		SnapshotID: "snap_ord", CaptureX: 0, CaptureY: 0, CaptureW: 400, CaptureH: 300, MaxNodes: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Elements) != 1 {
		t.Fatalf("elements = %+v", snapshot.Elements)
	}
	element := snapshot.Elements[0]
	if element.Ordinal != 1 {
		t.Fatalf("ordinal = %d, want the original visible-DOM index 1", element.Ordinal)
	}
	if element.Ref != "snap_ord:e1" || element.Role != "button" || element.Name != "Save" {
		t.Fatalf("element = %+v", element)
	}
	if snapshot.Complete {
		t.Fatal("dropping a visible element must not report complete=true")
	}
	script := buildActionScript(ActionRequest{Ordinal: element.Ordinal, Action: "click", Expected: ActionIdentity{Role: element.Role, Name: element.Name}})
	if !strings.Contains(script, "var ORDINAL = 1;") {
		t.Fatalf("action script did not use the preserved ordinal: %s", script)
	}
}

func assertClose(t *testing.T, name string, got, want float64) {
	t.Helper()
	delta := got - want
	if delta < 0 {
		delta = -delta
	}
	if delta > 1e-6 {
		t.Fatalf("%s = %f, want %f", name, got, want)
	}
}

func countMethod(methods []string, wanted string) int {
	count := 0
	for _, method := range methods {
		if method == wanted {
			count++
		}
	}
	return count
}
