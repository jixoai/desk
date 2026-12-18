package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/desktop"
)

func TestPreInjectionInputDeniedDoesNotCacheTerminal(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-preinject"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	body := actBody("10000000-0000-4000-8000-000000000001", "task-preinject", "task-preinject:step-1:click",
		observed["snapshot_id"].(string), int64(observed["snapshot_version"].(float64)))
	input.failClick = &desktop.InjectionError{Err: fmt.Errorf("%w: SendInput blocked", desktop.ErrInputDenied), Injected: false}

	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("pre-injection failure = %d %+v", status, payload)
	}
	input.mu.Lock()
	if input.clicks != 0 {
		t.Fatalf("input was injected: %d clicks", input.clicks)
	}
	input.mu.Unlock()

	// The failed request must not have left a terminal receipt.
	input.failClick = nil
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || payload["ok"] != true || payload["idempotent_replay"] == true {
		t.Fatalf("retry after pre-injection failure = %d %+v", status, payload)
	}
	input.mu.Lock()
	if input.clicks != 1 {
		t.Fatalf("retry clicks = %d", input.clicks)
	}
	input.mu.Unlock()
}

func TestInvalidKeysRejectedBeforeInjection(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-keys"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	input.keyError = errors.New(`desktop: unsupported key "nope"`)
	press := map[string]any{
		"request_id":      "10000000-0000-4000-8000-000000000002",
		"task_id":         "task-keys",
		"idempotency_key": "task-keys:step-press",
		"snapshot_id":     snapshotID,
		"action":          map[string]any{"type": "press", "keys": []string{"nope"}},
	}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, press, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_argument" {
		t.Fatalf("invalid key = %d %+v", status, payload)
	}
	if input.clicks != 0 {
		t.Fatalf("input was injected for invalid key")
	}
	// Not cached: after fixing the key the same idempotency key is accepted.
	input.keyError = nil
	press["action"] = map[string]any{"type": "press", "keys": []string{"enter"}}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, press, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("valid retry = %d %+v", status, payload)
	}
}

func TestReleaseErrorIsReportedTruthfully(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-release"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	body := actBody("10000000-0000-4000-8000-000000000003", "task-release", "task-release:step-1:click",
		observed["snapshot_id"].(string), int64(observed["snapshot_version"].(float64)))
	input.releaseErr = errors.New("release refused")
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("act = %d %+v", status, payload)
	}
	detail, _ := payload["detail"].(map[string]any)
	if detail["released"] != false {
		t.Fatalf("released = %+v", detail)
	}
	if detail["release_error"] != "release refused" {
		t.Fatalf("release_error = %+v", detail)
	}
}

func TestStopDuringPrepareForegroundIsNotMissed(t *testing.T) {
	s, fake, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-stop-prepare"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	body := actBody("10000000-0000-4000-8000-000000000004", "task-stop-prepare", "task-stop-prepare:step-1:click",
		observed["snapshot_id"].(string), int64(observed["snapshot_version"].(float64)))
	fake.mu.Lock()
	fake.foreground = false
	fake.activateFn = func() {
		_, _ = s.server.StopAI()
	}
	fake.mu.Unlock()

	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || payload["ok"] != false {
		t.Fatalf("act during stop = %d %+v", status, payload)
	}
	failure, _ := payload["error"].(map[string]any)
	if failure["code"] != "stopped" {
		t.Fatalf("stop error = %+v", failure)
	}
	if payload["delivery"] != "not_delivered" {
		t.Fatalf("stop delivery = %+v", payload["delivery"])
	}
	input.mu.Lock()
	if input.clicks != 0 {
		t.Fatalf("input was injected after stop: %d", input.clicks)
	}
	input.mu.Unlock()
}

func TestTypeTextRechecksForegroundImmediatelyBeforeInjection(t *testing.T) {
	s, fake, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-foreground"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	body := map[string]any{
		"request_id":      "10000000-0000-4000-8000-000000000005",
		"task_id":         "task-foreground",
		"idempotency_key": "task-foreground:step-type",
		"snapshot_id":     observed["snapshot_id"].(string),
		"action":          map[string]any{"type": "type_text", "text": "hello"},
	}
	var calls int32
	fake.foregroundFn = func() bool {
		return atomic.AddInt32(&calls, 1) == 1
	}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("foreground loss = %d %+v", status, payload)
	}
	input.mu.Lock()
	if input.typeCalls != 0 {
		t.Fatalf("text was injected after foreground loss")
	}
	input.mu.Unlock()
}

func TestCoordinateEdgesAreRejectedStrictly(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-coords"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	cases := []map[string]any{
		{"type": "click", "target": map[string]any{"kind": "point", "space": "normalized_0_1", "x": 1.0, "y": 1.0}},
		{"type": "click", "target": map[string]any{"kind": "bbox", "space": "normalized_0_1", "x": 0.9999, "y": 0.1, "w": 0.0005, "h": 0.001}},
		{"type": "click", "target": map[string]any{"kind": "point", "space": "pixels", "x": 800, "y": 300}},
	}
	for index, action := range cases {
		body := map[string]any{
			"request_id":       fmt.Sprintf("10000000-0000-4000-8000-00000000001%d", index),
			"task_id":          "task-coords",
			"idempotency_key":  fmt.Sprintf("task-coords:step-%d", index),
			"snapshot_id":      snapshotID,
			"snapshot_version": version,
			"action":           action,
		}
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(payload) != "invalid_argument" {
			t.Fatalf("case %d = %d %+v", index, status, payload)
		}
	}
}

func TestProductionResumeClearsTakeoverLatch(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-resume-control"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	input.blockDrag = true
	drag := map[string]any{
		"request_id":      "10000000-0000-4000-8000-000000000020",
		"task_id":         "task-resume-control",
		"idempotency_key": "task-resume-control:step-drag",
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
	go func() {
		_, _, _ = rawJSONRequest(client, http.MethodPost, s.base+"/cu/v1/act", token, drag)
	}()
	select {
	case <-input.dragStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("drag did not start")
	}
	s.server.handleUserInput()
	deadline := time.Now().Add(3 * time.Second)
	for s.server.ownership.HasAIOwner() {
		if time.Now().After(deadline) {
			t.Fatal("takeover did not release the action")
		}
		time.Sleep(10 * time.Millisecond)
	}

	next := actBody("10000000-0000-4000-8000-000000000021", "task-resume-control", "task-resume-control:step-2:click", snapshotID, version)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, next, nil)
	if status != http.StatusConflict || errorCode(payload) != "user_takeover" {
		t.Fatalf("act while taken over = %d %+v", status, payload)
	}

	// Production CLI path: write control.json, no in-process ResumeAI call.
	if _, err := RequestResume(s.server.ControlPath()); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for s.server.ownership.TakeoverActive() {
		if time.Now().After(deadline) {
			t.Fatal("RequestResume did not clear the takeover latch")
		}
		time.Sleep(20 * time.Millisecond)
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, next, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("act after RequestResume = %d %+v", status, payload)
	}
}

func TestCancelFromAnotherTokenReturns404(t *testing.T) {
	s, _, input := startObserveActServer(t)
	tokenA := s.token(t)
	tokenB := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", tokenA, observeBody("task-cross-cancel"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	input.blockDrag = true
	actionID := "10000000-0000-4000-8000-000000000030"
	drag := map[string]any{
		"request_id":      actionID,
		"task_id":         "task-cross-cancel",
		"idempotency_key": "task-cross-cancel:step-drag",
		"snapshot_id":     observed["snapshot_id"].(string),
		"action": map[string]any{
			"type":        "drag",
			"from":        map[string]any{"space": "normalized_0_1", "x": 0.2, "y": 0.2},
			"to":          map[string]any{"space": "normalized_0_1", "x": 0.3, "y": 0.3},
			"duration_ms": 2000,
		},
		"timeout_ms": 10000,
	}
	client := &http.Client{Timeout: 20 * time.Second}
	results := make(chan error, 1)
	go func() {
		_, _, err := rawJSONRequest(client, http.MethodPost, s.base+"/cu/v1/act", tokenA, drag)
		results <- err
	}()
	select {
	case <-input.dragStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("drag did not start")
	}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act/"+actionID+"/cancel", tokenB, nil, nil)
	if status != http.StatusNotFound || errorCode(payload) != "not_found" {
		t.Fatalf("other token cancel = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act/"+actionID+"/cancel", tokenA, nil, nil)
	if status != http.StatusAccepted {
		t.Fatalf("owner cancel = %d %+v", status, payload)
	}
	select {
	case err := <-results:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled action did not return")
	}
}

func TestDuplicateRequestIDIsNotOverwritten(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-dup-id"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	requestID := "10000000-0000-4000-8000-000000000040"
	first := actBody(requestID, "task-dup-id", "task-dup-id:step-1:click", snapshotID, version)
	if status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, first, nil); status != 200 || payload["ok"] != true {
		t.Fatalf("first act = %d %+v", status, payload)
	}
	second := actBody(requestID, "task-dup-id", "task-dup-id:step-2:click", snapshotID, version)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, second, nil)
	if status != http.StatusConflict || errorCode(payload) != "idempotency_conflict" {
		t.Fatalf("duplicate request id = %d %+v", status, payload)
	}
	input.mu.Lock()
	if input.clicks != 1 {
		t.Fatalf("clicks = %d", input.clicks)
	}
	input.mu.Unlock()
}

func TestWindowEventsIncludeTitleAndGeometryChanges(t *testing.T) {
	s, fake, _ := startObserveActServer(t)
	subscriber, _, _, _ := s.server.Events().Subscribe("test", -1)
	defer s.server.Events().Unsubscribe(subscriber)
	s.server.pollWindowEvents()
	types := drainEventTypes(subscriber, 2)
	if len(types) == 0 || types[0] != "window" {
		t.Fatalf("first events = %+v", types)
	}
	fake.mu.Lock()
	fake.window.Title = "Fake changed"
	fake.window.Bounds.W = 900
	fake.mu.Unlock()
	s.server.pollWindowEvents()
	events := drainEventTypes(subscriber, 2)
	if len(events) == 0 || events[0] != "window" {
		t.Fatalf("title/geometry change events = %+v", events)
	}
}

func drainEventTypes(subscriber *Subscriber, limit int) []string {
	types := []string{}
	for index := 0; index < limit; index++ {
		select {
		case event := <-subscriber.ch:
			types = append(types, event.Type)
		case <-time.After(200 * time.Millisecond):
			return types
		}
	}
	return types
}

func TestChangedRatioRejectsDimensionMismatch(t *testing.T) {
	before := make([]byte, 4*4*4)
	after := make([]byte, 2*2*4)
	ratio, failure := changedRatio(before, after, desktop.Rect{W: 4, H: 4}, desktop.Rect{W: 2, H: 2}, desktop.Rect{W: 4, H: 4}, nil)
	if failure == "" || ratio != 0 {
		t.Fatalf("dimension mismatch = %v %q", ratio, failure)
	}
}

func TestPinnedProfileMatchRejectsDifferentTarget(t *testing.T) {
	s, fake, _ := startObserveActServer(t)
	token := s.token(t)
	body := profileBody(0, "put-pin-match", "apply", "wechat", []string{"pixel"}, []string{"desk_input"})
	body["profile"].(map[string]any)["match"] = map[string]any{"exe": "WeChat.exe"}
	if status, payload, _ := s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, body, nil); status != 200 {
		t.Fatalf("put profile = %d %+v", status, payload)
	}
	fake.mu.Lock()
	fake.window.Exe = `C:\Apps\WeChat.exe`
	fake.mu.Unlock()
	observe := observeBody("task-pin-match")
	observe["app"] = map[string]any{"exe": "WeChat.exe"}
	if status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observe, nil); status != 200 {
		t.Fatalf("observe pinned = %d %+v", status, payload)
	}
	fake.mu.Lock()
	fake.window.Exe = `C:\Apps\Other.exe`
	fake.mu.Unlock()
	other := observeBody("task-pin-match")
	other["app"] = map[string]any{"exe": "Other.exe"}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, other, nil)
	if status != http.StatusConflict || errorCode(payload) != "profile_mismatch" {
		t.Fatalf("pinned target mismatch = %d %+v", status, payload)
	}
}

func TestLastEventIDZeroResumes(t *testing.T) {
	hub := NewHub(time.Now)
	first, _, resume, gap := hub.Subscribe("t", -1)
	if resume || gap {
		t.Fatalf("fresh subscription = resume %v gap %v", resume, gap)
	}
	hub.Unsubscribe(first)
	event := hub.Publish("window", map[string]any{"window": map[string]any{}})
	if event.Seq != 1 {
		t.Fatalf("seq = %d", event.Seq)
	}
	second, missed, resume, gap := hub.Subscribe("t", 0)
	defer hub.Unsubscribe(second)
	if !resume || gap {
		t.Fatalf("id 0 = resume %v gap %v", resume, gap)
	}
	if len(missed) != 1 || missed[0].Seq != 1 {
		t.Fatalf("missed = %+v", missed)
	}
}

func TestFrameStoreCleansExpiredFramesPeriodically(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := newFrameStore(dir, func() time.Time { return now })
	meta, err := store.write("snap_test", "jpeg", []byte("jpeg"), 10, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(meta.Path); err != nil {
		t.Fatal(err)
	}
	now = now.Add(11 * time.Minute)
	store.cleanup()
	if _, ok := store.get("snap_test"); ok {
		t.Fatal("expired frame still registered")
	}
	if _, err := os.Stat(filepath.Join(dir, "snap_test.jpg")); !os.IsNotExist(err) {
		t.Fatalf("expired frame file still present: %v", err)
	}
}

func TestShutdownInterruptsInFlightActionAndReturnsReceipt(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-shutdown"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	input.blockDrag = true
	drag := map[string]any{
		"request_id":      "10000000-0000-4000-8000-000000000050",
		"task_id":         "task-shutdown",
		"idempotency_key": "task-shutdown:step-drag",
		"snapshot_id":     observed["snapshot_id"].(string),
		"action": map[string]any{
			"type":        "drag",
			"from":        map[string]any{"space": "normalized_0_1", "x": 0.2, "y": 0.2},
			"to":          map[string]any{"space": "normalized_0_1", "x": 0.4, "y": 0.4},
			"duration_ms": 2000,
		},
		"timeout_ms": 10000,
	}
	client := &http.Client{Timeout: 20 * time.Second}
	results := make(chan error, 1)
	go func() {
		_, _, err := rawJSONRequest(client, http.MethodPost, s.base+"/cu/v1/act", token, drag)
		results <- err
	}()
	select {
	case <-input.dragStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("drag did not start")
	}

	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdownDone <- s.server.Shutdown(ctx)
	}()
	select {
	case err := <-results:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight act did not return after shutdown")
	}
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not complete")
	}
}
