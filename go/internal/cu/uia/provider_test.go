package uia

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSource struct {
	available       bool
	tree            *Tree
	err             error
	generation      string
	generationErr   error
	blockUntilCtx   bool
	observeCalls    int32
	generationCalls int32
	lastRequest     Request
}

func (f *fakeSource) Available() bool { return f.available }

func (f *fakeSource) Observe(ctx context.Context, req Request) (*Tree, error) {
	atomic.AddInt32(&f.observeCalls, 1)
	f.lastRequest = req
	if f.blockUntilCtx {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.tree, nil
}

func (f *fakeSource) Generation(ctx context.Context, handle Handle) (string, error) {
	atomic.AddInt32(&f.generationCalls, 1)
	if f.blockUntilCtx {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if f.generationErr != nil {
		return "", f.generationErr
	}
	return f.generation, nil
}

func (f *fakeSource) calls() int { return int(atomic.LoadInt32(&f.observeCalls)) }

func newFakeProvider(t *testing.T, source TreeSource) *Provider {
	t.Helper()
	provider, err := New(Config{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func sampleTree() *Tree {
	value := "hello"
	return &Tree{
		Root: Node{Role: "window", Name: "Notepad", States: []string{"enabled", "focused"}},
		Nodes: []Node{
			{
				Role: "edit", Name: "Editor", Value: &value,
				AutomationID: "15", ClassName: "Edit",
				Bounds:  &Rect{X: 200, Y: 150, W: 400, H: 100},
				States:  []string{"enabled", "focusable", "focused"},
				Actions: []string{"set_value", "scroll"},
				Depth:   1,
			},
			{
				Role: "button", Name: "Save",
				AutomationID: "1", ClassName: "Button",
				Bounds:  &Rect{X: 700, Y: 100, W: 100, H: 50},
				States:  []string{"enabled", "focusable"},
				Actions: []string{"invoke"},
				Depth:   1,
			},
			{
				Role: "text", Name: "Status",
				Bounds:  &Rect{X: 1900, Y: 50, W: 100, H: 20},
				States:  []string{"enabled"},
				Actions: []string{},
				Depth:   2,
			},
		},
		Generation: "uia_abc",
	}
}

func sampleRequest() Request {
	return Request{
		SnapshotID: "snap_test",
		WindowID:   4242,
		Title:      "Untitled - Notepad",
		MaxNodes:   100,
		CaptureX:   100,
		CaptureY:   50,
		CaptureW:   800,
		CaptureH:   600,
	}
}

func TestObserveBuildsSemanticElements(t *testing.T) {
	source := &fakeSource{available: true, tree: sampleTree()}
	provider := newFakeProvider(t, source)

	snapshot, err := provider.Observe(context.Background(), sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Provider != "uia" || snapshot.SnapshotID != "snap_test" {
		t.Fatalf("snapshot identity = %+v", snapshot)
	}
	if !snapshot.Complete || snapshot.Truncated {
		t.Fatalf("complete/truncated = %v/%v", snapshot.Complete, snapshot.Truncated)
	}
	if snapshot.NodesObserved != 4 {
		t.Fatalf("nodes = %d", snapshot.NodesObserved)
	}
	if snapshot.Generation != "uia_abc" {
		t.Fatalf("generation = %q", snapshot.Generation)
	}
	if snapshot.Root == nil || snapshot.Root.Ref != "snap_test:e0" || snapshot.Root.Role != "window" || snapshot.Root.Name != "Notepad" {
		t.Fatalf("root = %+v", snapshot.Root)
	}
	if len(snapshot.Elements) != 3 {
		t.Fatalf("elements = %+v", snapshot.Elements)
	}
	first := snapshot.Elements[0]
	if first.Ref != "snap_test:e1" || first.Role != "edit" || first.Name != "Editor" {
		t.Fatalf("element[0] = %+v", first)
	}
	if first.Value == nil || *first.Value != "hello" {
		t.Fatalf("value = %+v", first.Value)
	}
	if first.Bounds == nil {
		t.Fatal("visible element must have bounds")
	}
	assertFloat(t, "x", first.Bounds.X, 0.125)
	assertFloat(t, "y", first.Bounds.Y, 100.0/600.0)
	assertFloat(t, "w", first.Bounds.W, 0.5)
	assertFloat(t, "h", first.Bounds.H, 100.0/600.0)
	if !contains(first.States, "focused") || !contains(first.Actions, "set_value") {
		t.Fatalf("states/actions = %+v/%+v", first.States, first.Actions)
	}
	second := snapshot.Elements[1]
	assertFloat(t, "x", second.Bounds.X, 0.75)
	assertFloat(t, "y", second.Bounds.Y, 50.0/600.0)
	if !contains(second.Actions, "invoke") {
		t.Fatalf("actions = %+v", second.Actions)
	}
	third := snapshot.Elements[2]
	if third.Bounds != nil || !contains(third.States, "offscreen") {
		t.Fatalf("outside-capture element must be offscreen without bounds: %+v", third)
	}
	if snapshot.Focus == nil || snapshot.Focus.Ref != "snap_test:e1" {
		t.Fatalf("focus = %+v", snapshot.Focus)
	}
	if !contains(snapshot.Limitations, "password_values_masked") {
		t.Fatalf("limitations = %+v", snapshot.Limitations)
	}
	if snapshot.Handle == nil || snapshot.Handle.WindowID != 4242 || snapshot.Handle.Generation != "uia_abc" {
		t.Fatalf("handle = %+v", snapshot.Handle)
	}
	if source.lastRequest.MaxNodes != 100 || source.lastRequest.CaptureW != 800 {
		t.Fatalf("request forwarded = %+v", source.lastRequest)
	}
}

func TestObserveMasksPasswordValues(t *testing.T) {
	value := "hunter2"
	source := &fakeSource{available: true, tree: &Tree{
		Root: Node{Role: "window", Name: "Login"},
		Nodes: []Node{{
			Role: "edit", Name: "Password", Value: &value, Sensitive: true,
			Bounds:  &Rect{X: 100, Y: 50, W: 200, H: 40},
			States:  []string{"enabled"},
			Actions: []string{"set_value"},
			Depth:   1,
		}},
		Generation: "uia_login",
	}}
	provider := newFakeProvider(t, source)
	snapshot, err := provider.Observe(context.Background(), sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Elements) != 1 {
		t.Fatalf("elements = %+v", snapshot.Elements)
	}
	element := snapshot.Elements[0]
	if element.Value != nil {
		t.Fatalf("sensitive value must be nil: %+v", *element.Value)
	}
	if !contains(element.States, "sensitive") {
		t.Fatalf("states = %+v", element.States)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hunter2") {
		t.Fatal("secret text leaked into the semantic payload")
	}
}

func TestObserveEnforcesNodeAndTextBudgets(t *testing.T) {
	nodes := make([]Node, 0, 10)
	value := strings.Repeat("v", 2000)
	for index := 0; index < 10; index++ {
		nodes = append(nodes, Node{
			Role: "text", Name: strings.Repeat("n", 2000), Value: &value,
			AutomationID: strings.Repeat("a", 2000), ClassName: strings.Repeat("c", 2000),
			Bounds: &Rect{X: 100, Y: 50, W: 10, H: 10}, Depth: 1,
		})
	}
	source := &fakeSource{available: true, tree: &Tree{
		Root: Node{Role: "window", Name: "Bulk"}, Nodes: nodes, Generation: "uia_bulk",
	}}
	provider := newFakeProvider(t, source)
	req := sampleRequest()
	req.MaxNodes = 4
	snapshot, err := provider.Observe(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Elements) != 3 || snapshot.NodesObserved != 4 {
		t.Fatalf("elements/nodes = %d/%d", len(snapshot.Elements), snapshot.NodesObserved)
	}
	if !snapshot.Truncated || snapshot.Complete {
		t.Fatalf("truncation flags = %v/%v", snapshot.Truncated, snapshot.Complete)
	}
	element := snapshot.Elements[0]
	if len([]rune(element.Name)) != maxTextChars {
		t.Fatalf("name length = %d", len([]rune(element.Name)))
	}
	if len([]rune(element.AutomationID)) != maxTextChars {
		t.Fatalf("automation id length = %d", len([]rune(element.AutomationID)))
	}
	if element.Value == nil || len([]rune(*element.Value)) != maxTextChars {
		t.Fatalf("value length = %d", len([]rune(*element.Value)))
	}
}

func TestOffscreenStateClearsIntersectingBounds(t *testing.T) {
	source := &fakeSource{available: true, tree: &Tree{
		Root: Node{Role: "window", Name: "Virtualized"},
		Nodes: []Node{{
			Role: "list_item", Name: "Offscreen row",
			Bounds: &Rect{X: 200, Y: 150, W: 400, H: 100},
			States: []string{"enabled", "offscreen"},
			Depth:  1,
		}},
		Generation: "uia_virtual",
	}}
	provider := newFakeProvider(t, source)
	snapshot, err := provider.Observe(context.Background(), sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Elements) != 1 {
		t.Fatalf("elements = %+v", snapshot.Elements)
	}
	element := snapshot.Elements[0]
	if element.Bounds != nil {
		t.Fatalf("offscreen element must not publish bounds: %+v", element.Bounds)
	}
	if !contains(element.States, "offscreen") {
		t.Fatalf("states = %+v", element.States)
	}
}

func TestElementReadErrorsSetCompleteWithoutTruncation(t *testing.T) {
	source := &fakeSource{available: true, tree: &Tree{
		Root: Node{Role: "window", Name: "Partial"},
		Nodes: []Node{{
			Role: "custom", Name: "Unreadable",
			Bounds: &Rect{X: 200, Y: 150, W: 10, H: 10}, Depth: 1,
		}},
		Generation: "uia_partial",
		Errors:     1,
	}}
	provider := newFakeProvider(t, source)
	snapshot, err := provider.Observe(context.Background(), sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Complete {
		t.Fatal("property read errors must mark the snapshot incomplete")
	}
	if snapshot.Truncated {
		t.Fatal("property read errors are not a node/depth/payload truncation")
	}
}

func TestSensitiveStateWithoutFlagMasksValue(t *testing.T) {
	value := "state-secret"
	source := &fakeSource{available: true, tree: &Tree{
		Root: Node{Role: "window", Name: "Login"},
		Nodes: []Node{{
			Role: "edit", Name: "Password", Value: &value,
			Bounds: &Rect{X: 100, Y: 50, W: 200, H: 40},
			States: []string{"enabled", "sensitive"},
			Depth:  1,
		}},
		Generation: "uia_login",
	}}
	provider := newFakeProvider(t, source)
	snapshot, err := provider.Observe(context.Background(), sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Elements[0].Value != nil {
		t.Fatalf("state-sensitive value leaked: %+v", *snapshot.Elements[0].Value)
	}
	raw, _ := json.Marshal(snapshot)
	if strings.Contains(string(raw), "state-secret") {
		t.Fatal("state-sensitive secret leaked into the payload")
	}
}

func TestObserveTimeoutIsTyped(t *testing.T) {
	source := &fakeSource{available: true, blockUntilCtx: true}
	provider, err := New(Config{Source: source, ObserveTimeout: 30 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = provider.Observe(context.Background(), sampleRequest())
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
}

func TestObserveUnavailableNeverCallsSource(t *testing.T) {
	source := &fakeSource{available: false}
	provider := newFakeProvider(t, source)
	_, err := provider.Observe(context.Background(), sampleRequest())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if source.calls() != 0 {
		t.Fatalf("unavailable source was called %d times", source.calls())
	}
}

func TestObserveRequiresWindowHandle(t *testing.T) {
	source := &fakeSource{available: true, tree: sampleTree()}
	provider := newFakeProvider(t, source)
	req := sampleRequest()
	req.WindowID = 0
	if _, err := provider.Observe(context.Background(), req); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("err = %v", err)
	}
	if source.calls() != 0 {
		t.Fatal("a missing window handle must not reach the source")
	}
}

func TestObservePayloadBudgetTrimsElements(t *testing.T) {
	nodes := make([]Node, 0, 2000)
	for index := 0; index < 2000; index++ {
		nodes = append(nodes, Node{
			Role: "text", Name: strings.Repeat("x", 512),
			Bounds: &Rect{X: 100, Y: 50, W: 10, H: 10}, Depth: 1,
		})
	}
	source := &fakeSource{available: true, tree: &Tree{
		Root: Node{Role: "window", Name: "Bulk"}, Nodes: nodes, Generation: "uia_bulk",
	}}
	provider, err := New(Config{Source: source, MaxNodes: 5000, MaxResponseBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	req := sampleRequest()
	req.MaxNodes = 5000
	snapshot, err := provider.Observe(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.SizeBytes > 64<<10 {
		t.Fatalf("size = %d", snapshot.SizeBytes)
	}
	if !snapshot.Truncated || snapshot.Complete {
		t.Fatalf("truncation flags = %v/%v", snapshot.Truncated, snapshot.Complete)
	}
	if len(snapshot.Elements) >= 2000 {
		t.Fatalf("elements were not trimmed: %d", len(snapshot.Elements))
	}
}

func TestGenerationDelegatesAndUsesHandle(t *testing.T) {
	source := &fakeSource{available: true, tree: sampleTree(), generation: "uia_abc"}
	provider := newFakeProvider(t, source)
	snapshot, err := provider.Observe(context.Background(), sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	generation, err := provider.Generation(context.Background(), *snapshot.Handle)
	if err != nil || generation != "uia_abc" {
		t.Fatalf("generation = %q err = %v", generation, err)
	}
	if atomic.LoadInt32(&source.generationCalls) != 1 {
		t.Fatalf("generation calls = %d", source.generationCalls)
	}
	source.generation = "uia_def"
	generation, err = provider.Generation(context.Background(), *snapshot.Handle)
	if err != nil || generation != "uia_def" {
		t.Fatalf("generation = %q err = %v", generation, err)
	}
}

func TestGenerationUnavailableIsTyped(t *testing.T) {
	source := &fakeSource{available: true, generationErr: ErrUnavailable}
	provider := newFakeProvider(t, source)
	_, err := provider.Generation(context.Background(), Handle{WindowID: 4242, Generation: "uia_abc"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnsupportedSourceIsUnavailable(t *testing.T) {
	provider := newFakeProvider(t, unsupportedSource{})
	if provider.Available() {
		t.Fatal("unsupported source must not be available")
	}
	if _, err := provider.Observe(context.Background(), sampleRequest()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestObserveWithoutSnapshotIDUsesPlainRefs(t *testing.T) {
	source := &fakeSource{available: true, tree: sampleTree()}
	provider := newFakeProvider(t, source)
	req := sampleRequest()
	req.SnapshotID = ""
	snapshot, err := provider.Observe(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Root.Ref != "e0" || snapshot.Elements[0].Ref != "e1" {
		t.Fatalf("refs = %q/%q", snapshot.Root.Ref, snapshot.Elements[0].Ref)
	}
}

func assertFloat(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("%s = %f, want %f", name, got, want)
	}
}

type fakeActionSource struct {
	available bool
	result    *ActionResult
	err       error
	block     bool
	calls     int32
	last      ActionRequest
}

func (f *fakeActionSource) ActionsAvailable() bool { return f.available }

func (f *fakeActionSource) Execute(ctx context.Context, req ActionRequest) (*ActionResult, error) {
	atomic.AddInt32(&f.calls, 1)
	f.last = req
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.result, f.err
}

func TestActionsAvailableRequiresActionSource(t *testing.T) {
	observeOnly := newFakeProvider(t, &fakeSource{available: true, tree: sampleTree()})
	if observeOnly.ActionsAvailable() {
		t.Fatal("a tree-only source must not advertise Pattern actions")
	}
	provider, err := New(Config{
		Source:       &fakeSource{available: true, tree: sampleTree()},
		ActionSource: &fakeActionSource{available: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !provider.ActionsAvailable() {
		t.Fatal("an action source must advertise Pattern actions")
	}
}

func TestExecuteDelegatesPatternRequest(t *testing.T) {
	source := &fakeActionSource{
		available: true,
		result:    &ActionResult{Backend: "uia_pattern", Pattern: "invoke", Injected: true},
	}
	provider, err := New(Config{
		Source:       &fakeSource{available: true, tree: sampleTree()},
		ActionSource: source,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.Execute(context.Background(), ActionRequest{
		WindowID: 4242,
		Ref:      "snap_test:e2",
		Index:    1,
		Action:   "invoke",
		Pattern:  "invoke",
		Expected: ActionIdentity{Role: "button", Name: "Save"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || !result.Injected || result.Pattern != "invoke" {
		t.Fatalf("result = %+v", result)
	}
	if source.last.WindowID != 4242 || source.last.Index != 1 || source.last.Expected.Name != "Save" {
		t.Fatalf("request forwarded = %+v", source.last)
	}
}

func TestExecuteTimeoutIsTypedAndDoesNotResetGate(t *testing.T) {
	source := &fakeActionSource{available: true, block: true}
	provider, err := New(Config{
		Source:        &fakeSource{available: true, tree: sampleTree()},
		ActionSource:  source,
		ActionTimeout: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = provider.Execute(context.Background(), ActionRequest{WindowID: 4242, Index: 0, Action: "click"})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if atomic.LoadInt32(&source.calls) != 1 {
		t.Fatalf("calls = %d", source.calls)
	}
}

func TestExecuteRejectsMissingWindowOrIndex(t *testing.T) {
	source := &fakeActionSource{available: true}
	provider, err := New(Config{
		Source:       &fakeSource{available: true, tree: sampleTree()},
		ActionSource: source,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Execute(context.Background(), ActionRequest{WindowID: 0, Action: "click"}); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("window err = %v", err)
	}
	if _, err := provider.Execute(context.Background(), ActionRequest{WindowID: 4242, Index: -1, Action: "click"}); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("index err = %v", err)
	}
	if atomic.LoadInt32(&source.calls) != 0 {
		t.Fatal("invalid requests must not reach the action source")
	}
}

func TestExecuteUnavailableNeverCallsSource(t *testing.T) {
	provider, err := New(Config{
		Source:       &fakeSource{available: false},
		ActionSource: &fakeActionSource{available: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Execute(context.Background(), ActionRequest{WindowID: 4242, Action: "click"}); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("err = %v", err)
	}
}

// TestHungActionFailsObservationClosed documents the shared single-flight gate:
// a hung Pattern call cannot be force-cancelled, but later observation fails
// closed at its own timeout instead of accumulating goroutines.
func TestHungActionFailsObservationClosed(t *testing.T) {
	source := &fakeActionSource{available: true, block: true}
	provider, err := New(Config{
		Source:         &fakeSource{available: true, tree: sampleTree()},
		ActionSource:   source,
		ActionTimeout:  10 * time.Second,
		ObserveTimeout: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = provider.Execute(ctx, ActionRequest{WindowID: 4242, Index: 0, Action: "click"})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&source.calls) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if atomic.LoadInt32(&source.calls) == 0 {
		t.Fatal("action did not start")
	}
	if _, err := provider.Observe(context.Background(), sampleRequest()); !errors.Is(err, ErrTimeout) {
		t.Fatalf("observe while action is hung = %v, want ErrTimeout", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("hung action did not release the gate after cancel")
	}
}
