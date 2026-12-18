package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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

	mu          sync.Mutex
	tabs        []targetInfo
	frameTree   frameTree
	evals       map[string]evalResult
	delay       time.Duration
	wsOverride  string
	versionHits int
	listHits    int
	wsHits      int
	methods     []string
	contexts    map[int]string
	nextContext int
	conns       []*websocket.Conn
}

func newFakeCDP(t *testing.T, frameTree frameTree, evals map[string]evalResult) *fakeCDP {
	t.Helper()
	fake := &fakeCDP{
		t:           t,
		frameTree:   frameTree,
		evals:       evals,
		contexts:    map[int]string{},
		nextContext: 100,
	}
	fake.tabs = []targetInfo{{
		ID: "tab-1", Title: "Example App", URL: "https://example.com/app", Type: "page",
	}}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.versionHits++
		fake.mu.Unlock()
		writeFakeJSON(w, map[string]any{
			"Browser":              "Chrome/120.0",
			"webSocketDebuggerUrl": fake.browserWS(),
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		fake.listHits++
		tabs := append([]targetInfo(nil), fake.tabs...)
		override := fake.wsOverride
		fake.mu.Unlock()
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
		tree := f.frameTree
		evals := f.evals
		f.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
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
				ContextID int `json:"contextId"`
			}
			_ = json.Unmarshal(message.Params, &params)
			f.mu.Lock()
			frameID := f.contexts[params.ContextID]
			eval := evals[frameID]
			f.mu.Unlock()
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
	if len(snapshot.Tabs) != 2 || !snapshot.Tabs[1].Selected || snapshot.Tabs[0].Selected {
		t.Fatalf("tabs = %+v", snapshot.Tabs)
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
	wantRefs := []string{"e1", "e2", "e3"}
	for index, want := range wantRefs {
		if snapshot.Elements[index].Ref != want {
			t.Fatalf("ref[%d] = %q, want %q", index, snapshot.Elements[index].Ref, want)
		}
	}
	if snapshot.Elements[0].FrameID != "F-main" || snapshot.Elements[2].FrameID != "F-child" {
		t.Fatalf("element frame ids = %+v", snapshot.Elements)
	}
	if snapshot.Focus == nil || snapshot.Focus.Ref != "e1" {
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
	if snapshot.Root == nil || snapshot.Root.Ref != "e0" || snapshot.Root.Name != "Example App" {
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
		if again.Elements[index].Bounds == nil || snapshot.Elements[index].Bounds == nil ||
			*again.Elements[index].Bounds != *snapshot.Elements[index].Bounds {
			t.Fatalf("bounds changed at %d", index)
		}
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
	if len(snapshot.Elements) != 2 {
		t.Fatalf("elements = %d", len(snapshot.Elements))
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
