package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/profile"
	"github.com/jixoai/desk/go/internal/cu/uia"
)

// fakeServiceUIA is an injectable UIA tree source. It counts every call so the
// negative assertions can prove that default/WeChat/unmatched Profiles never
// touch UIA.
type fakeServiceUIA struct {
	mu              sync.Mutex
	available       bool
	tree            *uia.Tree
	err             error
	generation      string
	generationErr   error
	generationDelay time.Duration
	observeCalls    int
	generationCalls int
	lastRequest     uia.Request

	actionsAvailable bool
	actionResult     *uia.ActionResult
	actionErr        error
	actionBlock      bool
	actionCalls      int
	lastAction       uia.ActionRequest
}

func newFakeServiceUIA() *fakeServiceUIA {
	return &fakeServiceUIA{available: true, tree: serviceUIATree(), generation: "uia_g1", actionsAvailable: true}
}

func (f *fakeServiceUIA) Available() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.available
}

func (f *fakeServiceUIA) Observe(_ context.Context, req uia.Request) (*uia.Tree, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.observeCalls++
	f.lastRequest = req
	if f.err != nil {
		return nil, f.err
	}
	return f.tree, nil
}

func (f *fakeServiceUIA) Generation(ctx context.Context, _ uia.Handle) (string, error) {
	f.mu.Lock()
	delay := f.generationDelay
	f.mu.Unlock()
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.generationCalls++
	if f.generationErr != nil {
		return "", f.generationErr
	}
	return f.generation, nil
}

func (f *fakeServiceUIA) setAvailable(available bool) {
	f.mu.Lock()
	f.available = available
	f.mu.Unlock()
}

func (f *fakeServiceUIA) setActionsAvailable(available bool) {
	f.mu.Lock()
	f.actionsAvailable = available
	f.mu.Unlock()
}

func (f *fakeServiceUIA) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *fakeServiceUIA) setGeneration(generation string) {
	f.mu.Lock()
	f.generation = generation
	f.mu.Unlock()
}

func (f *fakeServiceUIA) setGenerationErr(err error) {
	f.mu.Lock()
	f.generationErr = err
	f.mu.Unlock()
}

func (f *fakeServiceUIA) setGenerationDelay(delay time.Duration) {
	f.mu.Lock()
	f.generationDelay = delay
	f.mu.Unlock()
}

func (f *fakeServiceUIA) counts() (observe, generation int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.observeCalls, f.generationCalls
}

func (f *fakeServiceUIA) request() uia.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastRequest
}

func serviceUIATree() *uia.Tree {
	text := "hello"
	secret := "correct horse battery staple"
	return &uia.Tree{
		Root: uia.Node{Role: "window", Name: "Untitled - Notepad", States: []string{"enabled"}},
		Nodes: []uia.Node{
			{
				Role: "edit", Name: "Text editor", Value: &text,
				AutomationID: "15", ClassName: "Edit",
				Bounds:  &uia.Rect{X: 200, Y: 150, W: 400, H: 100},
				States:  []string{"enabled", "focusable", "focused"},
				Actions: []string{"set_value"},
				Depth:   1,
			},
			{
				Role: "button", Name: "Save",
				AutomationID: "1", ClassName: "Button",
				Bounds:  &uia.Rect{X: 700, Y: 100, W: 100, H: 50},
				States:  []string{"enabled", "focusable"},
				Actions: []string{"invoke"},
				Depth:   1,
			},
			{
				Role: "edit", Name: "Password", Value: &secret, Sensitive: true,
				AutomationID: "16", ClassName: "Edit",
				Bounds:  &uia.Rect{X: 200, Y: 300, W: 200, H: 30},
				States:  []string{"enabled", "focusable"},
				Actions: []string{"set_value"},
				Depth:   1,
			},
		},
		Generation: "uia_g1",
	}
}

func startUIAServer(t *testing.T, fake *fakeServiceUIA, mutate func(*Config)) (*testServer, *fakeDesktop, *fakeInput) {
	t.Helper()
	desktop := newFakeDesktop()
	desktop.window.Exe = `C:\Apps\notepad.exe`
	desktop.window.Title = "Untitled - Notepad"
	desktop.window.Class = "Notepad"
	input := newFakeInput(desktop)
	s := startTestServer(t, func(config *Config) {
		config.Desktop = desktop
		config.Input = input
		config.UIA = uia.Config{Source: fake}
		if mutate != nil {
			mutate(config)
		}
	})
	return s, desktop, input
}

func installNotepadProfile(t *testing.T, s *testServer) {
	t.Helper()
	registry := s.server.Registry()
	if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
		ID:      "notepad-uia",
		Match:   profile.Match{Exe: []string{"notepad.exe"}},
		Observe: []string{"uia"},
		Act:     []string{"desk_input"},
	}, registry.CurrentRevision(), "test", "", false); err != nil {
		t.Fatal(err)
	}
}

func observeUIABody(taskID string) map[string]any {
	return map[string]any{
		"task_id": taskID,
		"app":     map[string]any{"exe": "notepad.exe"},
		"options": map[string]any{"frame": "file", "frame_format": "jpeg", "frame_quality": 80},
	}
}

func TestObserveNotepadUIAProfileReturnsSemanticSnapshot(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, _ := startUIAServer(t, fake, nil)
	installNotepadProfile(t, s)
	token := s.token(t, auth.ScopeObserve)

	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia"), nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	profilePayload, _ := payload["profile"].(map[string]any)
	if profilePayload["id"] != "notepad-uia" {
		t.Fatalf("profile = %+v", profilePayload)
	}
	observers, _ := payload["observers"].([]any)
	if len(observers) != 2 || observers[0] != "pixel" || observers[1] != "uia" {
		t.Fatalf("observers = %+v", payload["observers"])
	}
	if payload["frame"] == nil {
		t.Fatal("the pixel provider must remain the frame source for a uia-only profile")
	}
	snapshotID := payload["snapshot_id"].(string)
	semantic, ok := payload["semantic"].(map[string]any)
	if !ok || semantic == nil {
		t.Fatalf("semantic = %+v", payload["semantic"])
	}
	if semantic["provider"] != "uia" || semantic["snapshot_id"] != snapshotID {
		t.Fatalf("semantic header = %+v", semantic)
	}
	if semantic["complete"] != true || semantic["truncated"] != false {
		t.Fatalf("complete/truncated = %+v/%+v", semantic["complete"], semantic["truncated"])
	}
	root, _ := semantic["root"].(map[string]any)
	if root["ref"] != snapshotID+":e0" || root["role"] != "window" {
		t.Fatalf("root = %+v", root)
	}
	elements, _ := semantic["elements"].([]any)
	if len(elements) != 3 {
		t.Fatalf("elements = %+v", semantic["elements"])
	}
	first, _ := elements[0].(map[string]any)
	if first["ref"] != snapshotID+":e1" || first["role"] != "edit" || first["name"] != "Text editor" {
		t.Fatalf("element[0] = %+v", first)
	}
	bounds, _ := first["bounds"].(map[string]any)
	if bounds["space"] != "normalized_0_1" {
		t.Fatalf("bounds = %+v", bounds)
	}
	assertBoundsFloat(t, "x", bounds["x"], 0.125)
	assertBoundsFloat(t, "y", bounds["y"], 100.0/600.0)
	assertBoundsFloat(t, "w", bounds["w"], 0.5)
	assertBoundsFloat(t, "h", bounds["h"], 100.0/600.0)
	password, _ := elements[2].(map[string]any)
	if password["value"] != nil {
		t.Fatalf("password value must be nil: %+v", password)
	}
	states, _ := password["states"].([]any)
	foundSensitive := false
	for _, state := range states {
		if state == "sensitive" {
			foundSensitive = true
		}
	}
	if !foundSensitive {
		t.Fatalf("password must be marked sensitive: %+v", states)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "correct horse battery staple") {
		t.Fatal("secret text leaked into the observe response")
	}
	focus, _ := semantic["focus"].(map[string]any)
	if focus["ref"] != snapshotID+":e1" {
		t.Fatalf("focus = %+v", semantic["focus"])
	}

	request := fake.request()
	if request.WindowID != 4242 || request.CaptureX != 100 || request.CaptureY != 50 ||
		request.CaptureW != 800 || request.CaptureH != 600 {
		t.Fatalf("UIA request = %+v", request)
	}

	status, stored, _ := s.request(t, http.MethodGet, "/cu/v1/snapshots/"+snapshotID, token, nil, nil)
	if status != 200 {
		t.Fatalf("snapshot = %d %+v", status, stored)
	}
	storedSemantic, _ := stored["semantic"].(map[string]any)
	storedElements, _ := storedSemantic["elements"].([]any)
	if len(storedElements) != 3 {
		t.Fatalf("stored semantic = %+v", storedSemantic)
	}
	storedFirst, _ := storedElements[0].(map[string]any)
	if storedFirst["ref"] != snapshotID+":e1" {
		t.Fatalf("refs must stay stable within a snapshot: %+v", storedFirst)
	}
	if observe, _ := fake.counts(); observe != 1 {
		t.Fatalf("UIA observe calls = %d", observe)
	}
}

func TestObserveDefaultWechatUnmatchedAndSemanticNoneNeverProbeUIA(t *testing.T) {
	fake := newFakeServiceUIA()
	s, desktop, _ := startUIAServer(t, fake, nil)
	token := s.token(t, auth.ScopeObserve)

	// Unmatched application -> default profile.
	desktop.mu.Lock()
	desktop.window.Exe = `C:\Apps\Random.exe`
	desktop.window.Title = "Random"
	desktop.mu.Unlock()
	body := observeUIABody("task-unmatched")
	body["app"] = map[string]any{"exe": "Random.exe"}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 200 || payload["semantic"] != nil {
		t.Fatalf("default observe = %d %+v", status, payload["semantic"])
	}
	if observe, generation := fake.counts(); observe != 0 || generation != 0 {
		t.Fatalf("default profile probed UIA: observe=%d generation=%d", observe, generation)
	}

	// Explicit pixel-only WeChat profile.
	registry := s.server.Registry()
	if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
		ID:      "wechat",
		Match:   profile.Match{Exe: []string{"WeChat.exe"}},
		Observe: []string{"pixel"},
		Act:     []string{"desk_input", "desk_macro"},
	}, registry.CurrentRevision(), "test", "", false); err != nil {
		t.Fatal(err)
	}
	desktop.mu.Lock()
	desktop.window.Exe = `C:\Apps\WeChat.exe`
	desktop.window.Title = "微信"
	desktop.mu.Unlock()
	body = observeUIABody("task-wechat")
	body["app"] = map[string]any{"exe": "WeChat.exe"}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 200 || payload["semantic"] != nil {
		t.Fatalf("wechat observe = %d %+v", status, payload["semantic"])
	}
	if profilePayload, _ := payload["profile"].(map[string]any); profilePayload["id"] != "wechat" {
		t.Fatalf("wechat profile = %+v", payload["profile"])
	}
	if observe, generation := fake.counts(); observe != 0 || generation != 0 {
		t.Fatalf("wechat profile probed UIA: observe=%d generation=%d", observe, generation)
	}

	// UIA-enabled Profile with semantic=none.
	installNotepadProfile(t, s)
	desktop.mu.Lock()
	desktop.window.Exe = `C:\Apps\notepad.exe`
	desktop.window.Title = "Untitled - Notepad"
	desktop.mu.Unlock()
	body = observeUIABody("task-semantic-none")
	body["options"] = map[string]any{"frame": "none", "semantic": "none"}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 200 || payload["semantic"] != nil {
		t.Fatalf("semantic=none observe = %d %+v", status, payload["semantic"])
	}
	if observe, generation := fake.counts(); observe != 0 || generation != 0 {
		t.Fatalf("semantic=none probed UIA: observe=%d generation=%d", observe, generation)
	}
}

func TestObserveUIAUnavailableIsGraceful(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setAvailable(false)
	s, _, _ := startUIAServer(t, fake, nil)
	installNotepadProfile(t, s)
	token := s.token(t, auth.ScopeObserve)

	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia-down"), nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	if payload["semantic"] != nil {
		t.Fatalf("semantic must be null when UIA is unavailable: %+v", payload["semantic"])
	}
	observers, _ := payload["observers"].([]any)
	if len(observers) != 1 || observers[0] != "pixel" {
		t.Fatalf("observers = %+v", payload["observers"])
	}
	if payload["frame"] == nil {
		t.Fatal("the pixel frame must survive a UIA failure")
	}
	if observe, generation := fake.counts(); observe != 0 || generation != 0 {
		t.Fatalf("unavailable UIA was probed: observe=%d generation=%d", observe, generation)
	}
}

func TestObserveUIAProviderErrorDegradesToNull(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setErr(errors.New("uia provider failed"))
	s, _, _ := startUIAServer(t, fake, nil)
	installNotepadProfile(t, s)
	token := s.token(t, auth.ScopeObserve)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia-err"), nil)
	if status != 200 || payload["semantic"] != nil {
		t.Fatalf("observe = %d %+v", status, payload["semantic"])
	}
	observers, _ := payload["observers"].([]any)
	if len(observers) != 1 || observers[0] != "pixel" {
		t.Fatalf("observers = %+v", payload["observers"])
	}
	if payload["frame"] == nil {
		t.Fatal("the pixel frame must survive a UIA provider error")
	}
	if observe, _ := fake.counts(); observe != 1 {
		t.Fatalf("UIA observe calls = %d", observe)
	}
}

func TestActRejectsCrossSnapshotUIARef(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, input := startUIAServer(t, fake, nil)
	installNotepadProfile(t, s)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia-ref"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	body := actBody("4c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-ref", "task-uia-ref:step-1:click", snapshotID, version)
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

func TestActRejectsStaleUIAGeneration(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, input := startUIAServer(t, fake, nil)
	installNotepadProfile(t, s)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia-gen"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	fake.setGeneration("uia_g2")

	body := actBody("5c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-gen", "task-uia-gen:step-1:click", snapshotID, version)
	action := body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":e1"}
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	details, _ := errorPayload["details"].(map[string]any)
	if errorPayload["code"] != "stale_snapshot" || details["reason"] != "semantic_generation_changed" {
		t.Fatalf("error = %+v", errorPayload)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 0 {
		t.Fatalf("stale snapshot must not inject input: %d clicks", clicks)
	}
}

func TestActRejectsUIAWhenGenerationUnavailable(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, input := startUIAServer(t, fake, nil)
	installNotepadProfile(t, s)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia-gen-down"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	fake.setGenerationErr(uia.ErrUnavailable)

	body := actBody("6c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-gen-down", "task-uia-gen-down:step-1:click", snapshotID, version)
	action := body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":e1"}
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

func TestActUIARefWithoutActionBackendIsUnsupported(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, input := startUIAServer(t, fake, nil)
	installNotepadProfile(t, s)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia-unsupported"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	body := actBody("7c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-unsupported", "task-uia-unsupported:step-1:click", snapshotID, version)
	action := body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":e1"}
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	details, _ := errorPayload["details"].(map[string]any)
	if errorPayload["code"] != "unsupported_capability" || details["provider"] != "uia" {
		t.Fatalf("error = %+v", errorPayload)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 0 {
		t.Fatalf("unsupported ref target must not inject input: %d clicks", clicks)
	}
}

func TestObserveUIACaptureBasisIsClippedToVirtualDesktop(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.mu.Lock()
	fake.tree = &uia.Tree{
		Root: uia.Node{Role: "window", Name: "Offscreen"},
		Nodes: []uia.Node{
			{
				Role: "button", Name: "Visible", Bounds: &uia.Rect{X: 100, Y: 50, W: 200, H: 100},
				States: []string{"enabled"}, Depth: 1,
			},
			{
				Role: "button", Name: "Partial", Bounds: &uia.Rect{X: -50, Y: 50, W: 100, H: 100},
				States: []string{"enabled"}, Depth: 1,
			},
		},
		Generation: "uia_off",
	}
	fake.mu.Unlock()
	s, windowDesktop, _ := startUIAServer(t, fake, nil)
	windowDesktop.mu.Lock()
	windowDesktop.window.Bounds = desktop.Rect{X: -400, Y: -300, W: 800, H: 600}
	windowDesktop.mu.Unlock()
	installNotepadProfile(t, s)
	token := s.token(t, auth.ScopeObserve)

	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia-offscreen"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	capture, _ := payload["capture_bounds"].(map[string]any)
	if capture["x"] != float64(0) || capture["y"] != float64(0) || capture["w"] != float64(400) || capture["h"] != float64(300) {
		t.Fatalf("capture_bounds = %+v", capture)
	}
	semantic, _ := payload["semantic"].(map[string]any)
	elements, _ := semantic["elements"].([]any)
	if len(elements) != 2 {
		t.Fatalf("elements = %+v", elements)
	}
	visible, _ := elements[0].(map[string]any)
	visibleBounds, _ := visible["bounds"].(map[string]any)
	assertBoundsFloat(t, "x", visibleBounds["x"], 0.25)
	assertBoundsFloat(t, "y", visibleBounds["y"], 50.0/300.0)
	assertBoundsFloat(t, "w", visibleBounds["w"], 0.5)
	assertBoundsFloat(t, "h", visibleBounds["h"], 100.0/300.0)
	partial, _ := elements[1].(map[string]any)
	partialBounds, _ := partial["bounds"].(map[string]any)
	assertBoundsFloat(t, "x", partialBounds["x"], 0)
	assertBoundsFloat(t, "w", partialBounds["w"], 0.125)
	request := fake.request()
	if request.CaptureX != 0 || request.CaptureY != 0 || request.CaptureW != 400 || request.CaptureH != 300 {
		t.Fatalf("UIA request must use the clipped capture bounds: %+v", request)
	}
}

func TestMetaAdvertisesUIAWithoutProbing(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, _ := startUIAServer(t, fake, nil)
	token := s.token(t)
	status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/meta", token, nil, nil)
	if status != 200 {
		t.Fatalf("meta = %d %+v", status, payload)
	}
	capabilities, _ := payload["capabilities"].(map[string]any)
	observers, _ := capabilities["observers"].([]any)
	found := false
	for _, observer := range observers {
		if observer == "uia" {
			found = true
		}
	}
	if !found {
		t.Fatalf("meta observers = %+v", observers)
	}
	if observe, generation := fake.counts(); observe != 0 || generation != 0 {
		t.Fatalf("meta must not probe UIA: observe=%d generation=%d", observe, generation)
	}
}

func TestObserveResponseBudgetTrimsUIASemantic(t *testing.T) {
	fake := newFakeServiceUIA()
	nodes := make([]uia.Node, 0, 200)
	for index := 0; index < 200; index++ {
		nodes = append(nodes, uia.Node{
			Role: "text", Name: strings.Repeat("x", 400),
			Bounds: &uia.Rect{X: 100, Y: 50, W: 10, H: 10}, Depth: 1,
		})
	}
	fake.mu.Lock()
	fake.tree = &uia.Tree{Root: uia.Node{Role: "window", Name: "Bulk"}, Nodes: nodes, Generation: "uia_bulk"}
	fake.mu.Unlock()
	const limit = 8 << 10
	s, _, _ := startUIAServer(t, fake, func(config *Config) {
		config.MaxObserveResponseBytes = limit
	})
	installNotepadProfile(t, s)
	token := s.token(t, auth.ScopeObserve)
	body := observeUIABody("task-uia-budget")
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
	if len(elements) >= 200 {
		t.Fatalf("semantic elements were not trimmed: %d", len(elements))
	}
}

func TestSnapshotStoreEnforcesUIASemanticBudget(t *testing.T) {
	fixed := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := newSnapshotStore(func() time.Time { return fixed }, 3000)
	for index := 0; index < 12; index++ {
		store.add(&snapshotRecord{
			ID:        fmt.Sprintf("snap-%02d", index),
			CreatedAt: fixed,
			Semantic: semanticFromUIA(&uia.Snapshot{
				Provider: "uia",
				Elements: []uia.Element{{Ref: strings.Repeat("y", 500), Role: "text"}},
			}),
		})
	}
	if store.semanticBytes > 3000 {
		t.Fatalf("semantic bytes = %d, budget 3000", store.semanticBytes)
	}
	if _, ok := store.get("snap-00"); ok {
		t.Fatal("oldest UIA snapshot must be evicted")
	}
	if _, ok := store.get("snap-11"); !ok {
		t.Fatal("newest UIA snapshot must be retained")
	}
}

func TestActStaleRefPrecedesUnimplementedUIABackend(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, input := startUIAServer(t, fake, nil)
	registry := s.server.Registry()
	if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
		ID:      "notepad-uia-pattern",
		Match:   profile.Match{Exe: []string{"notepad.exe"}},
		Observe: []string{"uia"},
		Act:     []string{"uia_pattern"},
	}, registry.CurrentRevision(), "test", "", false); err != nil {
		t.Fatal(err)
	}
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia-order"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	body := actBody("8c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-order", "task-uia-order:step-1:set", snapshotID, version)
	action := body["action"].(map[string]any)
	action["type"] = "set_value"
	action["text"] = "hello"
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
		t.Fatalf("stale ref must not inject input: %d clicks", clicks)
	}
}

func TestActProfileMismatchPrecedesStaleUIARef(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, _ := startUIAServer(t, fake, nil)
	installNotepadProfile(t, s)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeUIABody("task-uia-priority"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	body := actBody("9c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-priority", "task-uia-priority:step-1:set", snapshotID, version)
	body["profile_id"] = "some-other-profile"
	action := body["action"].(map[string]any)
	action["type"] = "set_value"
	action["text"] = "hello"
	action["target"] = map[string]any{"kind": "ref", "ref": "snap_other:e1"}
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusConflict {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	if errorPayload["code"] != "profile_mismatch" {
		t.Fatalf("error = %+v", errorPayload)
	}
}

func TestSemanticSnapshotAcceptsRefFailsClosedWithoutPrefix(t *testing.T) {
	snapshot := semanticFromUIA(&uia.Snapshot{Provider: "uia"})
	if snapshot.acceptsRef("e1") {
		t.Fatal("an empty ref prefix must not accept refs")
	}
	if snapshot.acceptsRef("snap_test:e1") {
		t.Fatal("an empty ref prefix must not accept any ref")
	}
	if !(*semanticSnapshot)(nil).acceptsRef("e1") {
		t.Fatal("a nil semantic payload is handled as unsupported by resolveTarget")
	}
}

func TestObserveFullyOffscreenTargetKeepsPriorBehavior(t *testing.T) {
	fake := newFakeServiceUIA()
	s, windowDesktop, _ := startUIAServer(t, fake, nil)
	windowDesktop.mu.Lock()
	windowDesktop.window.Exe = `C:\Apps\Random.exe`
	windowDesktop.window.Title = "Offscreen"
	windowDesktop.window.Bounds = desktop.Rect{X: 3000, Y: 3000, W: 400, H: 300}
	windowDesktop.mu.Unlock()
	token := s.token(t, auth.ScopeObserve)

	body := observeUIABody("task-offscreen-none")
	body["app"] = map[string]any{"exe": "Random.exe"}
	body["options"] = map[string]any{"frame": "none", "semantic": "none"}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 200 {
		t.Fatalf("frame=none observe = %d %+v", status, payload)
	}
	capture, _ := payload["capture_bounds"].(map[string]any)
	if capture["x"] != float64(3000) || capture["y"] != float64(3000) ||
		capture["w"] != float64(400) || capture["h"] != float64(300) {
		t.Fatalf("fully offscreen frame=none capture_bounds = %+v", capture)
	}

	body = observeUIABody("task-offscreen-file")
	body["app"] = map[string]any{"exe": "Random.exe"}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != http.StatusServiceUnavailable || errorCode(payload) != "backend_unavailable" {
		t.Fatalf("fully offscreen frame capture = %d %+v", status, payload)
	}
}

func TestObserveMixedSemanticChainComposesProviders(t *testing.T) {
	t.Run("uia-first", func(t *testing.T) {
		uiaFake := newFakeServiceUIA()
		cdpFake := newFakeServiceCDP(t)
		windowDesktop := newFakeDesktop()
		windowDesktop.window.Exe = `C:\Apps\chrome.exe`
		windowDesktop.window.Title = "Example App - Chrome"
		input := newFakeInput(windowDesktop)
		s := startTestServer(t, func(config *Config) {
			config.Desktop = windowDesktop
			config.Input = input
			config.UIA = uia.Config{Source: uiaFake}
			config.CDP = cdp.Config{Endpoint: cdpFake.endpoint()}
		})
		registry := s.server.Registry()
		if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
			ID:      "mixed-uia-first",
			Match:   profile.Match{Exe: []string{"chrome.exe"}},
			Observe: []string{"uia", "cdp"},
			Act:     []string{"desk_input"},
		}, registry.CurrentRevision(), "test", "", false); err != nil {
			t.Fatal(err)
		}
		token := s.token(t, auth.ScopeObserve)
		body := observeBody("task-mixed-uia")
		body["app"] = map[string]any{"exe": "chrome.exe"}
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		semantic, _ := payload["semantic"].(map[string]any)
		if semantic["provider"] != "uia" || semantic["composed"] != true {
			t.Fatalf("semantic provider/composed = %+v", semantic)
		}
		snapshotID := payload["snapshot_id"].(string)
		providerPayloads, _ := semantic["provider_payloads"].(map[string]any)
		firstPayload, _ := providerPayloads["uia"].(map[string]any)
		if firstPayload == nil {
			t.Fatalf("provider_payloads = %+v", providerPayloads)
		}
		assertV1SemanticMatchesFirst(t, semantic, firstPayload)
		if semantic["generation"] != "uia_g1" {
			t.Fatalf("v1 generation must keep the first contributor generation: %+v", semantic["generation"])
		}
		providers, _ := semantic["providers"].([]any)
		if len(providers) != 2 || providers[0] != "uia" || providers[1] != "cdp" {
			t.Fatalf("providers = %+v", providers)
		}
		if semantic["unavailable_providers"] != nil {
			t.Fatalf("unavailable providers = %+v", semantic["unavailable_providers"])
		}
		elements, _ := semantic["elements"].([]any)
		if len(elements) != 3 {
			t.Fatalf("v1 elements must be the UIA contributor only: %+v", elements)
		}
		first, _ := elements[0].(map[string]any)
		if first["ref"] != snapshotID+":uia:e1" || first["source"] != nil {
			t.Fatalf("v1 element[0] = %+v", first)
		}
		if semantic["nodes_observed"] != float64(4) {
			t.Fatalf("v1 nodes_observed = %+v", semantic["nodes_observed"])
		}
		for _, key := range []string{"tabs", "frames", "scroll"} {
			if semantic[key] != nil {
				t.Fatalf("v1 %s must not come from the second contributor: %+v", key, semantic[key])
			}
		}

		allElements, _ := semantic["all_elements"].([]any)
		if len(allElements) != 5 {
			t.Fatalf("all_elements = %+v", allElements)
		}
		foundCDP := false
		for _, raw := range allElements {
			element, _ := raw.(map[string]any)
			if element["source"] == "cdp" && element["ref"] == snapshotID+":cdp:e1" {
				foundCDP = true
			}
		}
		if !foundCDP {
			t.Fatalf("all_elements lost the CDP provider attribution: %+v", allElements)
		}
		roots, _ := semantic["roots"].([]any)
		if len(roots) != 2 {
			t.Fatalf("roots = %+v", roots)
		}
		focuses, _ := semantic["focuses"].([]any)
		if len(focuses) != 2 {
			t.Fatalf("focuses = %+v", focuses)
		}
		allLimitations, _ := semantic["all_limitations"].([]any)
		hasFileDialog := false
		hasSecureDesktop := false
		for _, raw := range allLimitations {
			switch raw {
			case "file_dialog":
				hasFileDialog = true
			case "secure_desktop":
				hasSecureDesktop = true
			}
		}
		if !hasFileDialog || !hasSecureDesktop {
			t.Fatalf("all_limitations = %+v", allLimitations)
		}
		providerLimitations, _ := semantic["provider_limitations"].(map[string]any)
		if providerLimitations["cdp"] == nil || providerLimitations["uia"] == nil {
			t.Fatalf("provider_limitations = %+v", providerLimitations)
		}
		generations, _ := semantic["generations"].(map[string]any)
		if generations["cdp"] == nil || generations["uia"] == nil {
			t.Fatalf("generations = %+v", generations)
		}
		secondPayload, _ := providerPayloads["cdp"].(map[string]any)
		if secondPayload == nil {
			t.Fatalf("provider_payloads must include the second contributor: %+v", providerPayloads)
		}
		if secondElements, _ := secondPayload["elements"].([]any); len(secondElements) != 2 {
			t.Fatalf("second provider payload elements = %+v", secondPayload["elements"])
		}
		for _, raw := range roots {
			root, _ := raw.(map[string]any)
			if root["source"] != "uia" && root["source"] != "cdp" {
				t.Fatalf("root source attribution = %+v", root)
			}
		}
		for _, raw := range focuses {
			focus, _ := raw.(map[string]any)
			if focus["source"] != "uia" && focus["source"] != "cdp" {
				t.Fatalf("focus source attribution = %+v", focus)
			}
		}
		if semantic["total_nodes_observed"] != float64(7) || semantic["all_complete"] != true || semantic["any_truncated"] != false {
			t.Fatalf("additive aggregate = %+v", semantic)
		}
		observers, _ := payload["observers"].([]any)
		if len(observers) != 3 || observers[0] != "pixel" || observers[1] != "uia" || observers[2] != "cdp" {
			t.Fatalf("observers = %+v", observers)
		}
		if observe, _ := uiaFake.counts(); observe != 1 {
			t.Fatalf("UIA calls = %d", observe)
		}
		if _, list, ws := cdpFake.counts(); list == 0 || ws == 0 {
			t.Fatalf("CDP must contribute: list=%d ws=%d", list, ws)
		}
	})

	t.Run("cdp-first", func(t *testing.T) {
		uiaFake := newFakeServiceUIA()
		cdpFake := newFakeServiceCDP(t)
		windowDesktop := newFakeDesktop()
		windowDesktop.window.Exe = `C:\Apps\chrome.exe`
		windowDesktop.window.Title = "Example App - Chrome"
		input := newFakeInput(windowDesktop)
		s := startTestServer(t, func(config *Config) {
			config.Desktop = windowDesktop
			config.Input = input
			config.UIA = uia.Config{Source: uiaFake}
			config.CDP = cdp.Config{Endpoint: cdpFake.endpoint()}
		})
		registry := s.server.Registry()
		if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
			ID:      "mixed-cdp-first",
			Match:   profile.Match{Exe: []string{"chrome.exe"}},
			Observe: []string{"cdp", "uia"},
			Act:     []string{"desk_input"},
		}, registry.CurrentRevision(), "test", "", false); err != nil {
			t.Fatal(err)
		}
		token := s.token(t, auth.ScopeObserve)
		body := observeUIABody("task-mixed-cdp")
		body["app"] = map[string]any{"exe": "chrome.exe"}
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		semantic, _ := payload["semantic"].(map[string]any)
		if semantic["provider"] != "cdp" || semantic["composed"] != true {
			t.Fatalf("semantic provider/composed = %+v", semantic)
		}
		snapshotID := payload["snapshot_id"].(string)
		providerPayloads, _ := semantic["provider_payloads"].(map[string]any)
		firstPayload, _ := providerPayloads["cdp"].(map[string]any)
		if firstPayload == nil {
			t.Fatalf("provider_payloads = %+v", providerPayloads)
		}
		assertV1SemanticMatchesFirst(t, semantic, firstPayload)
		if generation, _ := semantic["generation"].(string); generation == "" {
			t.Fatalf("v1 generation must be the first contributor generation: %+v", semantic["generation"])
		}
		providers, _ := semantic["providers"].([]any)
		if len(providers) != 2 || providers[0] != "cdp" || providers[1] != "uia" {
			t.Fatalf("providers = %+v", providers)
		}
		elements, _ := semantic["elements"].([]any)
		if len(elements) != 2 {
			t.Fatalf("v1 elements must be the CDP contributor only: %+v", elements)
		}
		first, _ := elements[0].(map[string]any)
		if first["ref"] != snapshotID+":cdp:e1" || first["source"] != nil {
			t.Fatalf("v1 element[0] = %+v", first)
		}
		if semantic["nodes_observed"] != float64(3) {
			t.Fatalf("v1 nodes_observed = %+v", semantic["nodes_observed"])
		}
		if tabs, _ := semantic["tabs"].([]any); len(tabs) != 1 {
			t.Fatalf("v1 tabs = %+v", semantic["tabs"])
		}
		if frames, _ := semantic["frames"].([]any); len(frames) != 2 {
			t.Fatalf("v1 frames = %+v", semantic["frames"])
		}
		if semantic["scroll"] == nil {
			t.Fatal("v1 scroll must come from the first CDP contributor")
		}
		allElements, _ := semantic["all_elements"].([]any)
		if len(allElements) != 5 {
			t.Fatalf("all_elements = %+v", allElements)
		}
		if roots, _ := semantic["roots"].([]any); len(roots) != 2 {
			t.Fatalf("roots = %+v", semantic["roots"])
		}
		if focuses, _ := semantic["focuses"].([]any); len(focuses) != 2 {
			t.Fatalf("focuses = %+v", semantic["focuses"])
		}
		if semantic["total_nodes_observed"] != float64(7) {
			t.Fatalf("total_nodes_observed = %+v", semantic["total_nodes_observed"])
		}
		if observe, _ := uiaFake.counts(); observe != 1 {
			t.Fatalf("UIA calls = %d", observe)
		}
		if _, list, _ := cdpFake.counts(); list == 0 {
			t.Fatal("CDP should have been used")
		}
	})
}

func assertV1SemanticMatchesFirst(t *testing.T, semantic, first map[string]any) {
	t.Helper()
	for _, key := range []string{
		"provider", "generation", "snapshot_id", "elements", "nodes_observed",
		"complete", "truncated", "limitations", "root", "focus", "tabs", "frames", "scroll",
	} {
		if !reflect.DeepEqual(semantic[key], first[key]) {
			t.Fatalf("v1 field %s = %#v, want first contributor %#v", key, semantic[key], first[key])
		}
	}
}
