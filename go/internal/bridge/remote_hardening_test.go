package bridge

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jixoai/desk/go/internal/cu/remotestate"
	"github.com/jixoai/desk/go/internal/engine"
	"github.com/jixoai/desk/go/internal/nsli"
)

func discardTestLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// runRemoteRequestBounded calls an HTTP handler in a goroutine and fails the
// test if it does not return within timeout. A regression back to an unbounded
// Lock() would otherwise hang the whole test binary instead of failing fast.
func runRemoteRequestBounded(t *testing.T, id string, handler func(http.ResponseWriter, *http.Request), timeout time.Duration) *httptest.ResponseRecorder {
	t.Helper()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- remoteRequest(id, handler)
	}()
	select {
	case recorder := <-result:
		return recorder
	case <-time.After(timeout):
		t.Fatalf("handler did not return within %s", timeout)
		return nil
	}
}

func waitForTestCondition(t *testing.T, timeout time.Duration, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

// blockingEngineStream models a wedged engine socket: SendInput neither
// observes its context nor CloseNow. That is the worst case the ownership
// paths must bound by themselves rather than trusting the socket.
type blockingEngineStream struct {
	entered     chan struct{}
	unblock     chan struct{}
	closed      chan struct{}
	enteredOnce sync.Once
	unblockOnce sync.Once
	closedOnce  sync.Once
}

func newBlockingEngineStream() *blockingEngineStream {
	return &blockingEngineStream{
		entered: make(chan struct{}),
		unblock: make(chan struct{}),
		closed:  make(chan struct{}),
	}
}

func (e *blockingEngineStream) SendInput(context.Context, []byte) error {
	e.enteredOnce.Do(func() { close(e.entered) })
	<-e.unblock
	return errors.New("fake engine: record write finally failed")
}

func (e *blockingEngineStream) Read(ctx context.Context) (nsli.Message, error) {
	<-ctx.Done()
	return nsli.Message{}, ctx.Err()
}

func (e *blockingEngineStream) Ack(context.Context, uint32, uint32) error { return nil }

func (e *blockingEngineStream) CloseNow() { e.closedOnce.Do(func() { close(e.closed) }) }

func (e *blockingEngineStream) release() { e.unblockOnce.Do(func() { close(e.unblock) }) }

func newStuckInputSession(t *testing.T, server *Server, stream *blockingEngineStream) *Session {
	t.Helper()
	session := addRemoteSession(server, "viewer-a")
	session.mu.Lock()
	session.wantInput = true
	session.engineConnInput = true
	session.engineConn = stream
	session.mu.Unlock()
	return session
}

func startStuckForwarder(t *testing.T, session *Session, stream *blockingEngineStream) <-chan struct{} {
	t.Helper()
	// LIFO cleanup: release the blocked write before Server.Close runs, so a
	// failed assertion cannot leave a goroutine (or the test binary) stuck.
	t.Cleanup(stream.release)
	record := make([]byte, nsli.InputRecordSize)
	record[0] = nsli.InputKeyDown
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Same callback body attachDataChannel registers for the input channel.
		session.handleInputMessage(record)
	}()
	select {
	case <-stream.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("forwarder did not reach the engine write")
	}
	return done
}

// TestReleaseInputBoundsStuckRecordWrite proves the release bound is real even
// when the engine client is stuck inside a record write that ignores both its
// context and CloseNow. The gate is off and the stream detached before any
// waiting; the bounded drain then returns instead of inheriting the write.
func TestReleaseInputBoundsStuckRecordWrite(t *testing.T) {
	server, _ := newRemoteBridgeServer(t, nil)
	stream := newBlockingEngineStream()
	session := newStuckInputSession(t, server, stream)
	forwardDone := startStuckForwarder(t, session, stream)

	started := time.Now()
	released := make(chan struct{})
	go func() {
		session.releaseInput()
		close(released)
	}()
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		stream.release()
		t.Fatal("releaseInput blocked on a stuck record write")
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("releaseInput took %s, want a fail-closed bound", elapsed)
	}
	session.mu.Lock()
	wantInput, engineConnInput, conn := session.wantInput, session.engineConnInput, session.engineConn
	session.mu.Unlock()
	if wantInput || engineConnInput || conn != nil {
		t.Fatalf("release left forwarding enabled: want=%v inputConn=%v conn=%v", wantInput, engineConnInput, conn != nil)
	}
	select {
	case <-stream.closed:
	default:
		t.Fatal("release did not abort the input stream")
	}

	stream.release()
	<-forwardDone
}

// TestClaimFailureBoundsStuckRecordWrite covers the claim-failure fail-closed
// path: the claim cannot be written, so input must be dropped within the same
// bound and the handler must answer 503 instead of waiting for a wedged write.
func TestClaimFailureBoundsStuckRecordWrite(t *testing.T) {
	store := &controllableRemoteStore{claimErr: errors.New("write denied")}
	server := &Server{
		opts:          Options{Log: discardTestLog()},
		sessions:      map[string]*Session{},
		remote:        store,
		heartbeatStop: make(chan struct{}),
		heartbeatWake: make(chan struct{}, 1),
	}
	t.Cleanup(server.Close)
	stream := newBlockingEngineStream()
	session := newStuckInputSession(t, server, stream)
	forwardDone := startStuckForwarder(t, session, stream)

	started := time.Now()
	recorder := remoteRequest("viewer-a", server.handleClaimInput)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("claim failure = %d, want 503", recorder.Code)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("claim failure took %s, want a fail-closed bound", elapsed)
	}
	if wantInput, claimed := sessionInputState(session); wantInput || claimed {
		t.Fatalf("failed claim left ownership: want=%v claimed=%v", wantInput, claimed)
	}

	stream.release()
	<-forwardDone
}

// TestSessionCloseBoundsStuckRecordWrite covers teardown: a close must not
// inherit a wedged record write while releasing the claim.
func TestSessionCloseBoundsStuckRecordWrite(t *testing.T) {
	server, _ := newRemoteBridgeServer(t, nil)
	stream := newBlockingEngineStream()
	session := newStuckInputSession(t, server, stream)
	forwardDone := startStuckForwarder(t, session, stream)

	started := time.Now()
	closed := make(chan struct{})
	go func() {
		session.close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		stream.release()
		t.Fatal("Session.close blocked on a stuck record write")
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("Session.close took %s, want a fail-closed bound", elapsed)
	}
	select {
	case <-session.ctx.Done():
	default:
		t.Fatal("close did not cancel the session context")
	}

	stream.release()
	<-forwardDone
}

// TestCloseBypassesHungRenewal proves terminal teardown is not pinned by a
// renewal stuck in the store while holding remoteMu: the gate is already off,
// Close gives up on the lock after its budget, and the claim is left to the
// lease (or a later close) instead of blocking shutdown forever.
func TestCloseBypassesHungRenewal(t *testing.T) {
	store := newHangingHeartbeatStore()
	server, _ := newRemoteBridgeServer(t, nil)
	// LIFO cleanup: release the blocked renewal before Server.Close (registered
	// by newRemoteBridgeServer) waits on remoteMu.
	t.Cleanup(store.unblock)
	server.remote = store
	server.remoteHeartbeatTimeout = time.Second
	session := addRemoteSession(server, "viewer-a")
	setSessionInputState(session, true, true)

	roundDone := make(chan struct{})
	go func() {
		server.heartbeatRemoteClaims()
		close(roundDone)
	}()
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("renewal never reached the store")
	}

	started := time.Now()
	closed := make(chan struct{})
	go func() {
		session.close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		store.unblock()
		t.Fatal("Session.close blocked on a hung renewal holding remoteMu")
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("Session.close took %s with a hung renewal", elapsed)
	}
	select {
	case <-session.ctx.Done():
	default:
		t.Fatal("close did not cancel the session context")
	}
	if wantInput, _ := sessionInputState(session); wantInput {
		t.Fatal("close left the input gate on")
	}
	if calls := store.releaseCalls(); calls != 0 {
		t.Fatalf("close cleared the claim despite failing to acquire remoteMu: %d release(s)", calls)
	}

	// Recovery: the late renewal sees the gate is off and clears the claim
	// itself. A later close is then a no-op for the store.
	store.unblock()
	select {
	case <-roundDone:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat round did not finish after the store recovered")
	}
	waitForTestCondition(t, 2*time.Second, "renewal to leave its slot", func() bool {
		return !session.renewInFlight.Load()
	})
	session.close()
	if calls := store.releaseCalls(); calls != 1 {
		t.Fatalf("late renewal/close saw %d release(s), want 1", calls)
	}
}

// TestClaimAndReleaseHandlersTimeOutOnHungRemoteLock proves the HTTP entry
// points no longer wait forever for remoteMu: a renewal stuck inside the store
// holds the lock, and both handlers answer 503 inside their budget instead of
// pinning the viewer request.
func TestClaimAndReleaseHandlersTimeOutOnHungRemoteLock(t *testing.T) {
	store := newHangingHeartbeatStore()
	server, _ := newRemoteBridgeServer(t, nil)
	// LIFO cleanup: release the blocked renewal before Server.Close (registered
	// by newRemoteBridgeServer) waits on remoteMu.
	t.Cleanup(store.unblock)
	server.remote = store
	server.remoteHeartbeatTimeout = time.Second
	server.remoteHandlerLockTimeout = 50 * time.Millisecond
	session := addRemoteSession(server, "viewer-a")
	setSessionInputState(session, true, true)

	roundDone := make(chan struct{})
	go func() {
		server.heartbeatRemoteClaims()
		close(roundDone)
	}()
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("renewal never reached the store")
	}

	for _, tc := range []struct {
		name    string
		handler func(http.ResponseWriter, *http.Request)
	}{
		{"claim", server.handleClaimInput},
		{"release", server.handleReleaseInput},
	} {
		started := time.Now()
		recorder := runRemoteRequestBounded(t, "viewer-a", tc.handler, 2*time.Second)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s timeout = %d, want 503", tc.name, recorder.Code)
		}
		if body := recorder.Body.String(); !strings.Contains(body, "remote_state_busy") {
			t.Fatalf("%s timeout body = %q, want remote_state_busy", tc.name, body)
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Fatalf("%s waited %s for a hung lock, want the bounded handler budget", tc.name, elapsed)
		}
		if tc.name == "claim" {
			// A claim timeout must not touch the current ownership state; the
			// still-running renewal remains authoritative.
			if wantInput, claimed := sessionInputState(session); !wantInput || !claimed {
				t.Fatalf("claim timeout changed state: want=%v claimed=%v, want unchanged input on and claim pending", wantInput, claimed)
			}
		}
	}

	// The timed-out release still failed closed: input is off even though the
	// claim is left to the late renewal.
	if wantInput, claimed := sessionInputState(session); wantInput || !claimed {
		t.Fatalf("timed-out release state: want=%v claimed=%v, want input off and claim pending", wantInput, claimed)
	}
	store.unblock()
	select {
	case <-roundDone:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat round did not finish after the store recovered")
	}
	waitForTestCondition(t, 2*time.Second, "renewal to leave its slot", func() bool {
		return !session.renewInFlight.Load()
	})
	session.close()
	if calls := store.releaseCalls(); calls != 1 {
		t.Fatalf("late renewal/close saw %d release(s), want 1", calls)
	}
}

// closeBlockingEngineStream keeps claimInput inside its synchronous CloseNow
// (and therefore inside remoteMu) after wantInput has been enabled, letting a
// concurrent release time out while the claim owns the gate.
type closeBlockingEngineStream struct {
	entered     chan struct{}
	unblock     chan struct{}
	enteredOnce sync.Once
}

func newCloseBlockingEngineStream() *closeBlockingEngineStream {
	return &closeBlockingEngineStream{entered: make(chan struct{}), unblock: make(chan struct{})}
}

func (e *closeBlockingEngineStream) Read(ctx context.Context) (nsli.Message, error) {
	<-ctx.Done()
	return nsli.Message{}, ctx.Err()
}

func (e *closeBlockingEngineStream) Ack(context.Context, uint32, uint32) error { return nil }

func (e *closeBlockingEngineStream) SendInput(context.Context, []byte) error { return nil }

func (e *closeBlockingEngineStream) CloseNow() {
	e.enteredOnce.Do(func() { close(e.entered) })
	<-e.unblock
}

// TestReleaseTimeoutReclosesInputEnabledWhileWaiting covers the second
// stopInputForwarding branch in releaseRemoteInput: the claim holds remoteMu
// and re-enables input while release is waiting for that lock, so the release
// timeout must still leave the gate off when it answers 503.
func TestReleaseTimeoutReclosesInputEnabledWhileWaiting(t *testing.T) {
	claimBlocked := make(chan struct{})
	var claimUnblockOnce sync.Once
	unblockClaim := func() { claimUnblockOnce.Do(func() { close(claimBlocked) }) }
	store := &controllableRemoteStore{claimEntered: make(chan struct{}), claimBlocked: claimBlocked}
	server, _ := newRemoteBridgeServer(t, nil)
	server.remote = store
	server.remoteHeartbeatInterval = time.Hour
	server.remoteHandlerLockTimeout = 500 * time.Millisecond
	session := addRemoteSession(server, "viewer-a")
	stream := newCloseBlockingEngineStream()
	var streamUnblockOnce sync.Once
	unblockStream := func() { streamUnblockOnce.Do(func() { close(stream.unblock) }) }
	// LIFO cleanup: let the blocked claim finish before Server.Close waits on
	// remoteMu.
	t.Cleanup(func() {
		unblockClaim()
		unblockStream()
	})
	session.mu.Lock()
	session.engineConn = stream
	session.mu.Unlock()

	claimDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { claimDone <- remoteRequest("viewer-a", server.handleClaimInput) }()
	select {
	case <-store.claimEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("claim never reached the store")
	}

	// The claim holds remoteMu inside store.Claim. Start release so it turns
	// input off and blocks waiting for remoteMu.
	releaseDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { releaseDone <- remoteRequest("viewer-a", server.handleReleaseInput) }()
	time.Sleep(100 * time.Millisecond)

	// Let the claim finish its store call and enable input. claimInput then
	// blocks in CloseNow while still holding remoteMu, so the waiting release
	// cannot acquire the lock and times out with the claim having re-enabled
	// input during the wait.
	unblockClaim()
	waitForTestCondition(t, 2*time.Second, "claim to enable input while holding remoteMu", func() bool {
		wantInput, _ := sessionInputState(session)
		return wantInput
	})
	select {
	case <-stream.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("claim did not enter the synchronous CloseNow under remoteMu")
	}

	select {
	case releaseRecorder := <-releaseDone:
		if releaseRecorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("release timeout = %d, want 503", releaseRecorder.Code)
		}
		if body := releaseRecorder.Body.String(); !strings.Contains(body, "remote_state_busy") {
			t.Fatalf("release timeout body = %q, want remote_state_busy", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("release handler did not honour its lock timeout")
	}
	if wantInput, _ := sessionInputState(session); wantInput {
		t.Fatal("timed-out release left input enabled after a concurrent claim re-enabled it")
	}

	// The concurrent claim is still authoritative: it completes with 204 while
	// input stays off until the next heartbeat clears or renews the claim.
	unblockStream()
	select {
	case claimRecorder := <-claimDone:
		if claimRecorder.Code != http.StatusNoContent {
			t.Fatalf("concurrent claim = %d, want 204", claimRecorder.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("claim did not finish after CloseNow unblocked")
	}
}

// hangingHeartbeatStore blocks the first Heartbeat forever and counts entries.
type hangingHeartbeatStore struct {
	mu         sync.Mutex
	heartbeats int
	releases   int
	entered    chan struct{}
	release    chan struct{}
	enteredOne sync.Once
	releaseOne sync.Once
}

func newHangingHeartbeatStore() *hangingHeartbeatStore {
	return &hangingHeartbeatStore{entered: make(chan struct{}), release: make(chan struct{})}
}

func (s *hangingHeartbeatStore) unblock() { s.releaseOne.Do(func() { close(s.release) }) }

func (s *hangingHeartbeatStore) Active() (remotestate.Claim, bool, error) {
	return remotestate.Claim{}, false, nil
}

func (s *hangingHeartbeatStore) Claim(sessionID string, _ int) (remotestate.Claim, error) {
	return remotestate.Claim{SessionID: sessionID}, nil
}

func (s *hangingHeartbeatStore) Heartbeat(sessionID string) (remotestate.Claim, error) {
	s.mu.Lock()
	s.heartbeats++
	s.mu.Unlock()
	s.enteredOne.Do(func() { close(s.entered) })
	<-s.release
	return remotestate.Claim{SessionID: sessionID}, nil
}

func (s *hangingHeartbeatStore) Release(string) (bool, error) {
	s.mu.Lock()
	s.releases++
	s.mu.Unlock()
	return true, nil
}

func (s *hangingHeartbeatStore) heartbeatCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heartbeats
}

func (s *hangingHeartbeatStore) releaseCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.releases
}

// TestHungStoreDoesNotAccumulateRenewGoroutines proves the per-session
// in-flight guard: many rounds against a store that never returns spawn exactly
// one renewal goroutine, the deadline still fails closed, and a renewal that
// returns after the deadline clears its stale claim.
func TestHungStoreDoesNotAccumulateRenewGoroutines(t *testing.T) {
	store := newHangingHeartbeatStore()
	server, _ := newRemoteBridgeServer(t, nil)
	// LIFO cleanup: release the blocked renewal before Server.Close (registered
	// by newRemoteBridgeServer) waits on remoteMu.
	t.Cleanup(store.unblock)
	server.remote = store
	// The first round gets a long deadline so the renewal is guaranteed to
	// enter the store before the fail-closed path can flip the gate. Measured
	// from round start, this is still a bounded wait.
	server.remoteHeartbeatTimeout = time.Second
	session := addRemoteSession(server, "viewer-a")
	setSessionInputState(session, true, true)

	firstRoundDone := make(chan struct{})
	go func() {
		server.heartbeatRemoteClaims()
		close(firstRoundDone)
	}()
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first renewal never reached the store")
	}
	select {
	case <-firstRoundDone:
	case <-time.After(2 * time.Second):
		t.Fatal("first heartbeat round did not honour its deadline")
	}

	// Every later round must skip the session: its renewal slot is still held.
	server.remoteHeartbeatTimeout = 10 * time.Millisecond
	for round := 0; round < 25; round++ {
		server.heartbeatRemoteClaims()
	}
	if calls := store.heartbeatCalls(); calls != 1 {
		t.Fatalf("store saw %d renewals for a hung session, want 1", calls)
	}
	if wantInput, claimed := sessionInputState(session); wantInput || !claimed {
		t.Fatalf("deadline state: want=%v claimed=%v, want forwarding off and claim pending", wantInput, claimed)
	}
	if !session.renewInFlight.Load() {
		t.Fatal("hung renewal released its in-flight slot")
	}

	store.unblock()
	waitForTestCondition(t, 2*time.Second, "hung renewal to finish", func() bool {
		return !session.renewInFlight.Load()
	})
	// The recovered renewal observes that the gate was already off and clears
	// the claim itself; the extra round only exercises the idle path.
	server.heartbeatRemoteClaims()
	if wantInput, claimed := sessionInputState(session); wantInput || claimed {
		t.Fatalf("recovered heartbeat left ownership: want=%v claimed=%v", wantInput, claimed)
	}
}

// recordingHeartbeatStore signals every renewal.
type recordingHeartbeatStore struct {
	renewed chan struct{}
}

func (s *recordingHeartbeatStore) Active() (remotestate.Claim, bool, error) {
	return remotestate.Claim{}, false, nil
}

func (s *recordingHeartbeatStore) Claim(sessionID string, _ int) (remotestate.Claim, error) {
	return remotestate.Claim{SessionID: sessionID}, nil
}

func (s *recordingHeartbeatStore) Heartbeat(sessionID string) (remotestate.Claim, error) {
	select {
	case s.renewed <- struct{}{}:
	default:
	}
	return remotestate.Claim{SessionID: sessionID}, nil
}

func (s *recordingHeartbeatStore) Release(string) (bool, error) { return true, nil }

// TestClaimWakesRemoteHeartbeat forces the ticker far into the future, so a
// renewal can only come from the post-claim wake path.
func TestClaimWakesRemoteHeartbeat(t *testing.T) {
	store := &recordingHeartbeatStore{renewed: make(chan struct{}, 1)}
	server, _ := newRemoteBridgeServer(t, nil)
	server.remote = store
	server.remoteHeartbeatInterval = time.Hour
	addRemoteSession(server, "viewer-a")

	if status := remoteRequest("viewer-a", server.handleClaimInput).Code; status != http.StatusNoContent {
		t.Fatalf("claim status = %d", status)
	}
	select {
	case <-store.renewed:
	case <-time.After(2 * time.Second):
		t.Fatal("successful claim did not wake the renewal loop")
	}
}

// TestReleaseFailureKeepsClaimForHeartbeatRetry pins the P2-5 decision: a
// failed store.Release keeps local ownership flagged after input is off, so a
// later heartbeat retries the clear instead of leaving the file until expiry.
func TestReleaseFailureKeepsClaimForHeartbeatRetry(t *testing.T) {
	store := &controllableRemoteStore{}
	server := &Server{
		opts:          Options{Log: discardTestLog()},
		sessions:      map[string]*Session{},
		remote:        store,
		heartbeatStop: make(chan struct{}),
	}
	t.Cleanup(server.Close)
	// No wake/ticker rounds: this test drives renewals explicitly, so the
	// single-flight guard cannot skip the retry.
	server.remoteHeartbeatInterval = time.Hour
	session := addRemoteSession(server, "viewer-a")

	if status := remoteRequest("viewer-a", server.handleClaimInput).Code; status != http.StatusNoContent {
		t.Fatalf("claim status = %d", status)
	}
	store.mu.Lock()
	store.releaseErr = errors.New("disk full")
	store.mu.Unlock()

	if status := remoteRequest("viewer-a", server.handleReleaseInput).Code; status != http.StatusServiceUnavailable {
		t.Fatalf("failed release = %d, want 503", status)
	}
	if wantInput, claimed := sessionInputState(session); wantInput || !claimed {
		t.Fatalf("failed release state: want=%v claimed=%v, want input off and claim retained", wantInput, claimed)
	}

	store.mu.Lock()
	store.releaseErr = nil
	store.mu.Unlock()
	waitForTestCondition(t, 2*time.Second, "heartbeat retry to clear the claim", func() bool {
		server.heartbeatRemoteClaims()
		wantInput, claimed := sessionInputState(session)
		return !wantInput && !claimed
	})
	store.mu.Lock()
	owner, releases := store.owner, store.releases
	store.mu.Unlock()
	if owner != "" || releases != 1 {
		t.Fatalf("store owner=%q releases=%d, want a single successful clear", owner, releases)
	}
}

// TestInputCallbackForwardsWhilePumpReadsGeneration drives the registered
// DataChannel callback body against a real engine client while a reader is
// consuming generation-bearing frames. It runs under the Linux race job and
// covers the pump/forward interleaving that the sequential regression missed.
func TestInputCallbackForwardsWhilePumpReadsGeneration(t *testing.T) {
	records := make(chan []byte, 4)
	accepted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var acceptedOnce sync.Once
	websocketServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"nsl1"}})
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "test done")
		acceptedOnce.Do(func() { close(accepted) })
		<-releaseFirst
		if err := conn.Write(r.Context(), websocket.MessageBinary,
			nsli.New(nsli.TypeVideo, 0, 9, 1, make([]byte, 12))); err != nil {
			return
		}
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			select {
			case records <- data:
			default:
			}
		}
	}))
	defer websocketServer.Close()

	conn, err := engine.Dial(context.Background(), engine.Options{Port: enginePortFromURL(t, websocketServer.URL)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &Session{
		id:     "viewer-race",
		srv:    &Server{opts: Options{Log: discardTestLog()}},
		ctx:    ctx,
		cancel: cancel,
	}
	session.mu.Lock()
	session.wantInput = true
	session.mu.Unlock()
	if !session.installEngineConn(conn, true) {
		t.Fatal("input connection was not installed")
	}

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			if _, err := conn.Read(ctx); err != nil {
				return
			}
		}
	}()
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("engine websocket was not accepted")
	}
	close(releaseFirst)

	record := make([]byte, nsli.InputRecordSize)
	record[0] = nsli.InputKeyDown
	record[2] = 0x04 // HID usage "a"
	deadline := time.Now().Add(2 * time.Second)
	for {
		session.handleInputMessage(record)
		select {
		case data := <-records:
			message, err := nsli.Parse(data)
			if err != nil || message.Type != nsli.TypeInput || len(message.Payload) != len(record) {
				t.Fatalf("forwarded record = %+v err=%v", message, err)
			}
			conn.CloseNow()
			<-readDone
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("callback did not forward a record while the pump was reading")
		}
	}
}
