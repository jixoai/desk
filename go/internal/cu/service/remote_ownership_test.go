package service

import (
	"os"
	"sync"
	"testing"
	"time"

	"net/http"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/remotestate"
)

type remoteClock struct {
	mu  sync.Mutex
	now time.Time
}

func newRemoteClock() *remoteClock {
	return &remoteClock{now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
}

func (c *remoteClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *remoteClock) Advance(duration time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(duration)
	c.mu.Unlock()
}

type remoteHarness struct {
	*testServer
	fake  *fakeDesktop
	input *fakeInput
	clock *remoteClock
}

func startRemoteServer(t *testing.T) *remoteHarness {
	t.Helper()
	fake := newFakeDesktop()
	input := newFakeInput(fake)
	clock := newRemoteClock()
	s := startTestServer(t, func(config *Config) {
		config.Desktop = fake
		config.Input = input
		config.Now = clock.Now
		// Drive ownership transitions explicitly so assertions never race the
		// 100ms production poll.
		config.RemotePollInterval = -1
	})
	return &remoteHarness{testServer: s, fake: fake, input: input, clock: clock}
}

func (h *remoteHarness) claim(t *testing.T, sessionID string) {
	t.Helper()
	if _, err := h.server.remote.Claim(sessionID, 4321); err != nil {
		t.Fatalf("claim %s: %v", sessionID, err)
	}
	h.server.refreshRemote(true)
}

func (h *remoteHarness) release(t *testing.T, sessionID string) {
	t.Helper()
	if _, err := h.server.remote.Release(sessionID); err != nil {
		t.Fatalf("release %s: %v", sessionID, err)
	}
	h.server.refreshRemote(true)
}

func (h *remoteHarness) snapshot(t *testing.T, token, taskID string) (string, int64) {
	t.Helper()
	status, observed, _ := h.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody(taskID), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	return observed["snapshot_id"].(string), int64(observed["snapshot_version"].(float64))
}

func (h *remoteHarness) act(t *testing.T, token, requestID, taskID, key, snapshotID string, version int64) (int, map[string]any) {
	t.Helper()
	status, payload, _ := h.request(t, http.MethodPost, "/cu/v1/act", token,
		actBody(requestID, taskID, key, snapshotID, version), nil)
	return status, payload
}

func (h *remoteHarness) clicks() int {
	h.input.mu.Lock()
	defer h.input.mu.Unlock()
	return h.input.clicks
}

func (h *remoteHarness) releases() int {
	h.input.mu.Lock()
	defer h.input.mu.Unlock()
	return h.input.released
}

func errorDetails(payload map[string]any) map[string]any {
	failure, _ := payload["error"].(map[string]any)
	details, _ := failure["details"].(map[string]any)
	return details
}

func drainEvents(subscriber *Subscriber) []Event {
	var events []Event
	for {
		select {
		case event := <-subscriber.ch:
			events = append(events, event)
		default:
			return events
		}
	}
}

func countTakeover(events []Event, reason string) int {
	count := 0
	for _, event := range events {
		if event.Type != "user_takeover" || event.Data["reason"] != reason {
			continue
		}
		count++
	}
	return count
}

func TestRemoteClaimDeniesAIActUntilRelease(t *testing.T) {
	h := startRemoteServer(t)
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-remote-deny")

	h.claim(t, "sess-a")

	status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000001",
		"task-remote-deny", "task-remote-deny:step-1", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("act while remote owns = %d %+v", status, payload)
	}
	if details := errorDetails(payload); details["ownership"] != "remote" {
		t.Fatalf("ownership details = %+v", details)
	}
	if clicks := h.clicks(); clicks != 0 {
		t.Fatalf("input was injected while remote owned: %d clicks", clicks)
	}

	// desk-cu resume clears the local stop/takeover latch, not a live remote
	// viewer claim: the next act must still be denied with ownership remote.
	if _, err := h.server.ResumeAI(); err != nil {
		t.Fatal(err)
	}
	status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000002",
		"task-remote-deny", "task-remote-deny:step-2", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("act after resume with remote live = %d %+v", status, payload)
	}
	if details := errorDetails(payload); details["ownership"] != "remote" {
		t.Fatalf("resume ownership details = %+v", details)
	}

	h.release(t, "sess-a")
	status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000003",
		"task-remote-deny", "task-remote-deny:step-3", snapshotID, version)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("act after remote release = %d %+v", status, payload)
	}
	if clicks := h.clicks(); clicks != 1 {
		t.Fatalf("clicks after remote release = %d", clicks)
	}
}

func TestStopGateOutranksRemoteViewer(t *testing.T) {
	h := startRemoteServer(t)
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-remote-stop")
	h.claim(t, "sess-a")
	if _, err := h.server.StopAI(); err != nil {
		t.Fatal(err)
	}

	status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000010",
		"task-remote-stop", "task-remote-stop:step-1", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "stopped" {
		t.Fatalf("act with stop gate + remote = %d %+v", status, payload)
	}

	if _, err := h.server.ResumeAI(); err != nil {
		t.Fatal(err)
	}
	status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000011",
		"task-remote-stop", "task-remote-stop:step-2", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("act after stop resume with remote live = %d %+v", status, payload)
	}
	if details := errorDetails(payload); details["ownership"] != "remote" {
		t.Fatalf("ownership after stop resume = %+v", details)
	}
}

func TestLocalTakeoverWinsOverRemoteAndReleaseOrder(t *testing.T) {
	t.Run("resume keeps a live remote denial", func(t *testing.T) {
		h := startRemoteServer(t)
		token := h.token(t)
		snapshotID, version := h.snapshot(t, token, "task-remote-user")
		h.claim(t, "sess-a")
		h.server.handleUserInput()
		if !h.server.ownership.TakeoverActive() {
			t.Fatal("local input did not latch a takeover while remote owned")
		}

		status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000020",
			"task-remote-user", "task-remote-user:step-1", snapshotID, version)
		if status != http.StatusConflict || errorCode(payload) != "user_takeover" {
			t.Fatalf("act during local takeover = %d %+v", status, payload)
		}

		if _, err := h.server.ResumeAI(); err != nil {
			t.Fatal(err)
		}
		status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000021",
			"task-remote-user", "task-remote-user:step-2", snapshotID, version)
		if status != http.StatusConflict || errorCode(payload) != "input_denied" {
			t.Fatalf("act after resume with remote live = %d %+v", status, payload)
		}
		if details := errorDetails(payload); details["ownership"] != "remote" {
			t.Fatalf("ownership after local resume = %+v", details)
		}
	})

	t.Run("release before resume leaves no stale remote", func(t *testing.T) {
		h := startRemoteServer(t)
		token := h.token(t)
		snapshotID, version := h.snapshot(t, token, "task-remote-user-release")
		h.claim(t, "sess-a")
		h.server.handleUserInput()
		h.release(t, "sess-a")

		status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000022",
			"task-remote-user-release", "task-remote-user-release:step-1", snapshotID, version)
		if status != http.StatusConflict || errorCode(payload) != "user_takeover" {
			t.Fatalf("act with takeover latch and released remote = %d %+v", status, payload)
		}

		if _, err := h.server.ResumeAI(); err != nil {
			t.Fatal(err)
		}
		status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000023",
			"task-remote-user-release", "task-remote-user-release:step-2", snapshotID, version)
		if status != 200 || payload["ok"] != true {
			t.Fatalf("act after resume with released remote = %d %+v", status, payload)
		}
	})
}

func TestRemoteClaimWhileTakeoverLatchedDoesNotOverride(t *testing.T) {
	h := startRemoteServer(t)
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-remote-latched")
	subscriber, _, _, _ := h.server.Events().Subscribe("test", 0)
	defer h.server.Events().Unsubscribe(subscriber)

	h.server.ownership.MarkTakeover()
	h.claim(t, "sess-a")
	// The local takeover is already the stronger signal: no second
	// user_takeover event should replace user_input.
	if events := drainEvents(subscriber); countTakeover(events, "remote_viewer") != 0 {
		t.Fatalf("remote claim overrode a latched local takeover: %+v", events)
	}

	status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000030",
		"task-remote-latched", "task-remote-latched:step-1", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "user_takeover" {
		t.Fatalf("act with latched takeover + remote = %d %+v", status, payload)
	}

	if _, err := h.server.ResumeAI(); err != nil {
		t.Fatal(err)
	}
	status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000031",
		"task-remote-latched", "task-remote-latched:step-2", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("act after resume with recorded remote = %d %+v", status, payload)
	}
	if details := errorDetails(payload); details["ownership"] != "remote" {
		t.Fatalf("ownership after resume = %+v", details)
	}
}

func TestRemoteClaimAbortsActiveActionAndEmitsTakeoverOnce(t *testing.T) {
	h := startRemoteServer(t)
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-remote-abort")
	subscriber, _, _, _ := h.server.Events().Subscribe("test", 0)
	defer h.server.Events().Unsubscribe(subscriber)

	h.input.blockDrag = true
	drag := map[string]any{
		"request_id":       "20000000-0000-4000-8000-000000000040",
		"task_id":          "task-remote-abort",
		"idempotency_key":  "task-remote-abort:step-drag",
		"snapshot_id":      snapshotID,
		"snapshot_version": version,
		"action": map[string]any{
			"type":        "drag",
			"from":        map[string]any{"space": "normalized_0_1", "x": 0.2, "y": 0.2},
			"to":          map[string]any{"space": "normalized_0_1", "x": 0.5, "y": 0.5},
			"duration_ms": 2000,
		},
		"timeout_ms": 10000,
	}
	type result struct {
		status  int
		payload map[string]any
		err     error
	}
	results := make(chan result, 1)
	client := &http.Client{Timeout: 20 * time.Second}
	go func() {
		status, payload, err := rawJSONRequest(client, http.MethodPost, h.base+"/cu/v1/act", token, drag)
		results <- result{status: status, payload: payload, err: err}
	}()
	select {
	case <-h.input.dragStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("drag did not start")
	}

	h.claim(t, "sess-a")

	select {
	case got := <-results:
		if got.err != nil {
			t.Fatal(got.err)
		}
		// A canceled action that may already have injected returns a terminal
		// receipt (200, ok:false) instead of a bare pre-injection 409.
		if errorCode(got.payload) != "user_takeover" {
			t.Fatalf("action after remote claim = %d %+v", got.status, got.payload)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("remote claim did not abort the active action")
	}
	if released := h.releases(); released == 0 {
		t.Fatal("remote claim did not release held input")
	}

	events := drainEvents(subscriber)
	if count := countTakeover(events, "remote_viewer"); count != 1 {
		t.Fatalf("remote_viewer takeover events = %d, want 1: %+v", count, events)
	}
	for _, event := range events {
		if event.Type != "user_takeover" || event.Data["reason"] != "remote_viewer" {
			continue
		}
		if event.Data["scope"] != "machine" {
			t.Fatalf("takeover scope = %+v", event.Data["scope"])
		}
		if windowID, _ := event.Data["window_id"].(uint64); windowID != 4242 {
			t.Fatalf("takeover window_id = %+v", event.Data["window_id"])
		}
	}

	// Repeated polls must not spam the event.
	h.server.refreshRemote(true)
	if again := countTakeover(drainEvents(subscriber), "remote_viewer"); again != 0 {
		t.Fatalf("remote claim published %d duplicate events", again)
	}

	// The action's deferred ReleaseAI must not clear the remote owner.
	status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000041",
		"task-remote-abort", "task-remote-abort:step-after", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("act after canceled action = %d %+v", status, payload)
	}
	if details := errorDetails(payload); details["ownership"] != "remote" {
		t.Fatalf("canceled action cleared remote ownership: %+v", details)
	}

	h.input.blockDrag = false
	h.release(t, "sess-a")
	status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000042",
		"task-remote-abort", "task-remote-abort:step-resume", snapshotID, version)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("act after remote release = %d %+v", status, payload)
	}
}

func TestExpiredRemoteClaimStopsBlockingWithoutPoll(t *testing.T) {
	h := startRemoteServer(t)
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-remote-lease")
	h.claim(t, "sess-a")

	status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000050",
		"task-remote-lease", "task-remote-lease:step-1", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("act with live remote = %d %+v", status, payload)
	}

	// No poll runs in this harness: the act gate itself must notice the lease
	// expired and recover from a crashed bridge.
	h.clock.Advance(remotestate.DefaultLeaseTTL + time.Second)
	status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000051",
		"task-remote-lease", "task-remote-lease:step-2", snapshotID, version)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("act after lease expiry = %d %+v", status, payload)
	}
}

func TestForeignReleaseDoesNotUnblockAI(t *testing.T) {
	h := startRemoteServer(t)
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-remote-foreign")
	h.claim(t, "sess-a")

	if released, err := h.server.remote.Release("sess-b"); err != nil || released {
		t.Fatalf("foreign release = %v %v", released, err)
	}
	h.server.refreshRemote(true)

	status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000060",
		"task-remote-foreign", "task-remote-foreign:step-1", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("act after foreign release = %d %+v", status, payload)
	}
}

func TestUnreadableRemoteClaimFailsClosed(t *testing.T) {
	h := startRemoteServer(t)
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-remote-unreadable")

	// A directory at the claim path cannot be read as a JSON document. The
	// service must deny AI instead of assuming no one holds input.
	claimPath := cudirs.RemoteOwnerPath(h.state)
	if err := os.MkdirAll(claimPath, 0o700); err != nil {
		t.Fatal(err)
	}
	h.server.refreshRemote(true)

	status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000070",
		"task-remote-unreadable", "task-remote-unreadable:step-1", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("act with unreadable claim = %d %+v", status, payload)
	}
	details := errorDetails(payload)
	if details["ownership"] != "remote" || details["reason"] != "remote_state_unavailable" {
		t.Fatalf("unreadable claim details = %+v", details)
	}

	if err := os.Remove(claimPath); err != nil {
		t.Fatal(err)
	}
	h.server.refreshRemote(true)
	status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000071",
		"task-remote-unreadable", "task-remote-unreadable:step-2", snapshotID, version)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("act after claim path recovered = %d %+v", status, payload)
	}
}

func TestRemotePreemptionKeepsAISlotBusyUntilCleanupFinishes(t *testing.T) {
	h := startRemoteServer(t)
	// Never leave the action goroutine parked on releaseGate, even if an
	// assertion below fails: -race and t.Cleanup must both stay clean.
	t.Cleanup(func() {
		h.input.setBlockRelease(false)
		h.input.unblockRelease()
	})
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-remote-generation")

	h.input.blockDrag = true
	h.input.setBlockRelease(true)
	drag := map[string]any{
		"request_id":       "20000000-0000-4000-8000-000000000090",
		"task_id":          "task-remote-generation",
		"idempotency_key":  "task-remote-generation:step-a",
		"snapshot_id":      snapshotID,
		"snapshot_version": version,
		"action": map[string]any{
			"type":        "drag",
			"from":        map[string]any{"space": "normalized_0_1", "x": 0.2, "y": 0.2},
			"to":          map[string]any{"space": "normalized_0_1", "x": 0.5, "y": 0.5},
			"duration_ms": 2000,
		},
		"timeout_ms": 10000,
	}
	type result struct {
		status  int
		payload map[string]any
		err     error
	}
	results := make(chan result, 1)
	client := &http.Client{Timeout: 20 * time.Second}
	go func() {
		status, payload, err := rawJSONRequest(client, http.MethodPost, h.base+"/cu/v1/act", token, drag)
		results <- result{status: status, payload: payload, err: err}
	}()
	select {
	case <-h.input.dragStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("action A did not start")
	}

	// Remote preempts A, then releases while A is still inside ReleaseAll.
	h.claim(t, "sess-a")
	select {
	case <-h.input.releaseStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("action A did not reach cleanup")
	}
	h.release(t, "sess-a")

	// A still owns the AI slot: a same-token action B must not acquire and race
	// A's ReleaseAll (which is deliberately still blocked).
	status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000091",
		"task-remote-generation", "task-remote-generation:step-b", snapshotID, version)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("action B during A cleanup = %d %+v", status, payload)
	}
	if details := errorDetails(payload); details["ownership"] != "ai" {
		t.Fatalf("action B ownership = %+v", details)
	}
	if clicks := h.clicks(); clicks != 0 {
		t.Fatalf("action B injected while A cleaned up: %d clicks", clicks)
	}

	// Let A finish; its deferred ReleaseAI must clear only its own generation.
	h.input.setBlockRelease(false)
	h.input.unblockRelease()
	select {
	case got := <-results:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if errorCode(got.payload) != "user_takeover" {
			t.Fatalf("action A result = %d %+v", got.status, got.payload)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("action A did not finish after cleanup was unblocked")
	}
	deadline := time.Now().Add(2 * time.Second)
	for h.server.ownership.HasAIOwner() {
		if time.Now().After(deadline) {
			t.Fatal("action A never released its AI generation")
		}
		time.Sleep(10 * time.Millisecond)
	}

	status, payload = h.act(t, token, "20000000-0000-4000-8000-000000000092",
		"task-remote-generation", "task-remote-generation:step-c", snapshotID, version)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("action C after A cleanup = %d %+v", status, payload)
	}
	if clicks := h.clicks(); clicks != 1 {
		t.Fatalf("clicks after A cleanup = %d", clicks)
	}
}

func TestRemoteClaimDeferredEventPublishesAfterResume(t *testing.T) {
	h := startRemoteServer(t)
	subscriber, _, _, _ := h.server.Events().Subscribe("test", 0)
	defer h.server.Events().Unsubscribe(subscriber)

	h.server.ownership.MarkTakeover()
	h.claim(t, "sess-a")
	if events := drainEvents(subscriber); countTakeover(events, "remote_viewer") != 0 {
		t.Fatalf("remote event overrode a latched local takeover: %+v", events)
	}

	if _, err := h.server.ResumeAI(); err != nil {
		t.Fatal(err)
	}
	events := drainEvents(subscriber)
	if count := countTakeover(events, "remote_viewer"); count != 1 {
		t.Fatalf("deferred remote event count = %d, want 1: %+v", count, events)
	}
}

func TestRemotePreemptionCancelsWithStoppedReasonWhenGateIsSet(t *testing.T) {
	h := startRemoteServer(t)
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-remote-stop-reason")

	h.input.blockDrag = true
	drag := map[string]any{
		"request_id":       "20000000-0000-4000-8000-0000000000a0",
		"task_id":          "task-remote-stop-reason",
		"idempotency_key":  "task-remote-stop-reason:step-a",
		"snapshot_id":      snapshotID,
		"snapshot_version": version,
		"action": map[string]any{
			"type":        "drag",
			"from":        map[string]any{"space": "normalized_0_1", "x": 0.2, "y": 0.2},
			"to":          map[string]any{"space": "normalized_0_1", "x": 0.5, "y": 0.5},
			"duration_ms": 2000,
		},
		"timeout_ms": 10000,
	}
	type result struct {
		payload map[string]any
		err     error
	}
	results := make(chan result, 1)
	client := &http.Client{Timeout: 20 * time.Second}
	go func() {
		_, payload, err := rawJSONRequest(client, http.MethodPost, h.base+"/cu/v1/act", token, drag)
		results <- result{payload: payload, err: err}
	}()
	select {
	case <-h.input.dragStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("action did not start")
	}

	// Simulate a stop gate that is already set when the remote claim is noticed.
	// Writing the control file keeps the 250ms poll from clearing the in-memory
	// gate back to false while the claim is processed.
	if _, err := RequestStop(h.server.ControlPath()); err != nil {
		t.Fatal(err)
	}
	h.server.stateMu.Lock()
	h.server.stopped = true
	h.server.stateMu.Unlock()
	h.claim(t, "sess-a")

	select {
	case got := <-results:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if errorCode(got.payload) != "stopped" {
			t.Fatalf("cancel reason = %+v, want stopped", got.payload)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("remote claim did not cancel the stopped action")
	}

	// Cleanup: clear the stop gate and release the remote claim.
	if _, err := h.server.ResumeAI(); err != nil {
		t.Fatal(err)
	}
	h.release(t, "sess-a")
}

func TestOwnershipCancelReasonHonorsStopGate(t *testing.T) {
	h := startRemoteServer(t)
	h.server.stateMu.Lock()
	h.server.stopped = true
	h.server.stateMu.Unlock()
	if reason := h.server.ownershipCancelReason(); reason != "stopped" {
		t.Fatalf("cancel reason with stop gate = %q", reason)
	}
	h.server.stateMu.Lock()
	h.server.stopped = false
	h.server.stateMu.Unlock()
	if reason := h.server.ownershipCancelReason(); reason != "user_takeover" {
		t.Fatalf("cancel reason without stop gate = %q", reason)
	}
}

func TestDirectAIActDoesNotDependOnViewerBridgeState(t *testing.T) {
	// Task 2.3 regression: the local CU loopback API is independent of the
	// WebRTC viewer. A claim file changes ownership; its absence must leave
	// observe/act fully functional with no bridge connection at all.
	h := startRemoteServer(t)
	token := h.token(t)
	snapshotID, version := h.snapshot(t, token, "task-direct-ai")
	status, payload := h.act(t, token, "20000000-0000-4000-8000-000000000080",
		"task-direct-ai", "task-direct-ai:step-1", snapshotID, version)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("direct act without a viewer = %d %+v", status, payload)
	}
	h.fake.mu.Lock()
	captures := h.fake.captures
	h.fake.mu.Unlock()
	if captures == 0 {
		t.Fatal("direct act did not use the local pixel provider")
	}
}
