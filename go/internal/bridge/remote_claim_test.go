package bridge

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/remotestate"
)

type bridgeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *bridgeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *bridgeClock) Advance(duration time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(duration)
	c.mu.Unlock()
}

func newRemoteBridgeServer(t *testing.T, clock *bridgeClock) (*Server, string) {
	t.Helper()
	stateDir := t.TempDir()
	now := time.Now
	if clock != nil {
		now = clock.Now
	}
	server := &Server{
		opts:          Options{StateDir: stateDir, Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
		sessions:      map[string]*Session{},
		remote:        remotestate.New(cudirs.RemoteOwnerPath(stateDir), now),
		heartbeatStop: make(chan struct{}),
		heartbeatWake: make(chan struct{}, 1),
	}
	t.Cleanup(server.Close)
	return server, stateDir
}

func addRemoteSession(server *Server, id string) *Session {
	ctx, cancel := context.WithCancel(context.Background())
	session := &Session{id: id, srv: server, ctx: ctx, cancel: cancel}
	server.sessions[id] = session
	return session
}

func sessionInputState(session *Session) (wantInput, remoteClaimed bool) {
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.wantInput, session.remoteClaimed
}

func setSessionInputState(session *Session, wantInput, remoteClaimed bool) {
	session.mu.Lock()
	session.wantInput = wantInput
	session.remoteClaimed = remoteClaimed
	session.mu.Unlock()
}

func remoteRequest(id string, handler func(http.ResponseWriter, *http.Request)) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/sessions/"+id, nil)
	request.SetPathValue("id", id)
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	return recorder
}

func TestRemoteClaimHandlerWritesIdempotentLeaseAndReleasesOwner(t *testing.T) {
	server, _ := newRemoteBridgeServer(t, nil)
	first := addRemoteSession(server, "viewer-a")
	second := addRemoteSession(server, "viewer-b")

	if status := remoteRequest("viewer-a", server.handleClaimInput).Code; status != http.StatusNoContent {
		t.Fatalf("first claim status = %d", status)
	}
	claim, active, err := server.remote.Active()
	if err != nil || !active || claim.SessionID != "viewer-a" {
		t.Fatalf("claim state: %+v active=%v err=%v", claim, active, err)
	}
	if wantInput, _ := sessionInputState(first); !wantInput {
		t.Fatal("claim did not request engine input")
	}

	// Same session is idempotent.
	if status := remoteRequest("viewer-a", server.handleClaimInput).Code; status != http.StatusNoContent {
		t.Fatalf("idempotent claim status = %d", status)
	}

	// A different concurrent viewer must not steal control.
	if status := remoteRequest("viewer-b", server.handleClaimInput).Code; status != http.StatusConflict {
		t.Fatalf("foreign claim status = %d, want 409", status)
	}
	claim, active, err = server.remote.Active()
	if err != nil || !active || claim.SessionID != "viewer-a" {
		t.Fatalf("foreign claim stole control: %+v active=%v err=%v", claim, active, err)
	}
	if wantInput, _ := sessionInputState(second); wantInput {
		t.Fatal("foreign claim still switched the second viewer to input")
	}

	// Releasing another session is a no-op.
	if status := remoteRequest("viewer-b", server.handleReleaseInput).Code; status != http.StatusNoContent {
		t.Fatalf("foreign release status = %d", status)
	}
	if _, active, err = server.remote.Active(); err != nil || !active {
		t.Fatalf("foreign release cleared the owner: active=%v err=%v", active, err)
	}

	if status := remoteRequest("viewer-a", server.handleReleaseInput).Code; status != http.StatusNoContent {
		t.Fatalf("owner release status = %d", status)
	}
	if _, active, err = server.remote.Active(); err != nil || active {
		t.Fatalf("claim survived owner release: active=%v err=%v", active, err)
	}
}

func TestReadOnlySessionCannotClaimRemoteInput(t *testing.T) {
	server, _ := newRemoteBridgeServer(t, nil)
	session := addRemoteSession(server, "watcher")
	session.readOnly = true

	recorder := remoteRequest(session.id, server.handleClaimInput)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("read-only claim status = %d, want 403", recorder.Code)
	}
	if wantInput, claimed := sessionInputState(session); wantInput || claimed {
		t.Fatalf("read-only session acquired input: wantInput=%v claimed=%v", wantInput, claimed)
	}
	if _, active, err := server.remote.Active(); err != nil || active {
		t.Fatalf("read-only session wrote a remote claim: active=%v err=%v", active, err)
	}
}

func TestReadOnlySessionCannotUseClipboard(t *testing.T) {
	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	session := &Session{
		srv:           &Server{opts: Options{EnginePort: enginePortFromURL(t, upstream.URL)}},
		ctx:           context.Background(),
		readOnly:      true,
		wantInput:     true,
		remoteClaimed: true,
	}
	session.handleClipboardMessage([]byte(`{"type":"set","id":"request-1","text":"blocked"}`))
	if called {
		t.Fatal("read-only clipboard request reached the engine")
	}
}

func TestRemoteClaimHandlerFailsClosedWithoutState(t *testing.T) {
	server, _ := newRemoteBridgeServer(t, nil)
	addRemoteSession(server, "viewer-a")
	server.remote = nil
	if status := remoteRequest("viewer-a", server.handleClaimInput).Code; status != http.StatusServiceUnavailable {
		t.Fatalf("claim without a store = %d, want 503", status)
	}

	// A state directory that cannot hold the claim (cu is a regular file) must
	// also fail closed rather than letting the viewer inject unclaimed.
	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stateDir, "cu"), []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := &Server{
		opts:          Options{StateDir: stateDir, Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
		sessions:      map[string]*Session{},
		remote:        remotestate.New(cudirs.RemoteOwnerPath(stateDir), time.Now),
		heartbeatStop: make(chan struct{}),
	}
	t.Cleanup(blocked.Close)
	addRemoteSession(blocked, "viewer-a")
	if status := remoteRequest("viewer-a", blocked.handleClaimInput).Code; status != http.StatusServiceUnavailable {
		t.Fatalf("claim with an unwritable state dir = %d, want 503", status)
	}
}

func TestRemoteClaimIsReleasedOnSessionClose(t *testing.T) {
	server, _ := newRemoteBridgeServer(t, nil)
	session := addRemoteSession(server, "viewer-a")
	if status := remoteRequest("viewer-a", server.handleClaimInput).Code; status != http.StatusNoContent {
		t.Fatalf("claim status = %d", status)
	}
	session.close()
	if _, active, err := server.remote.Active(); err != nil || active {
		t.Fatalf("close left a live claim: active=%v err=%v", active, err)
	}
	// Idempotent teardown must not panic or resurrect the claim.
	session.close()
}

func TestHeartbeatDropsInputWhenAnotherSessionOwnsTheClaim(t *testing.T) {
	clock := &bridgeClock{now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
	server, _ := newRemoteBridgeServer(t, clock)
	// Keep background renewals out of this test: the ticker is pushed out and
	// the post-claim wake is dropped (the wake path has its own test). This lets
	// the test mutate the claim directly without racing the store.
	server.remoteHeartbeatInterval = time.Hour
	server.heartbeatWake = nil
	session := addRemoteSession(server, "viewer-a")
	if status := remoteRequest("viewer-a", server.handleClaimInput).Code; status != http.StatusNoContent {
		t.Fatalf("claim status = %d", status)
	}
	// Simulate a stall longer than the lease, then another viewer taking over.
	clock.Advance(remotestate.DefaultLeaseTTL + time.Second)
	if _, err := server.remote.Claim("viewer-b", os.Getpid()); err != nil {
		t.Fatalf("new owner claim: %v", err)
	}
	server.heartbeatRemoteClaims()

	if wantInput, claimed := sessionInputState(session); wantInput || claimed {
		t.Fatalf("session kept input after losing the claim: want=%v claimed=%v", wantInput, claimed)
	}
	if claim, active, err := server.remote.Active(); err != nil || !active || claim.SessionID != "viewer-b" {
		t.Fatalf("new owner state: %+v active=%v err=%v", claim, active, err)
	}
}

// controllableRemoteStore lets tests block inside Claim so claim/release
// interleaving is deterministic instead of timing-based.
type controllableRemoteStore struct {
	mu           sync.Mutex
	owner        string
	claimEntered chan struct{}
	claimBlocked chan struct{}
	enteredOnce  sync.Once
	claimErr     error
	heartbeatErr error
	releaseErr   error
	releaseCalls int
	releases     int
}

func (s *controllableRemoteStore) Active() (remotestate.Claim, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner == "" {
		return remotestate.Claim{}, false, nil
	}
	return remotestate.Claim{SchemaVersion: 1, SessionID: s.owner, Owner: remotestate.OwnerRemoteViewer}, true, nil
}

func (s *controllableRemoteStore) Claim(sessionID string, pid int) (remotestate.Claim, error) {
	if s.claimEntered != nil {
		s.enteredOnce.Do(func() { close(s.claimEntered) })
	}
	if s.claimBlocked != nil {
		<-s.claimBlocked
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claimErr != nil {
		return remotestate.Claim{}, s.claimErr
	}
	if s.owner != "" && s.owner != sessionID {
		return remotestate.Claim{}, remotestate.ErrOwned
	}
	s.owner = sessionID
	return remotestate.Claim{SchemaVersion: 1, SessionID: sessionID, Owner: remotestate.OwnerRemoteViewer}, nil
}

func (s *controllableRemoteStore) Heartbeat(sessionID string) (remotestate.Claim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.heartbeatErr != nil {
		return remotestate.Claim{}, s.heartbeatErr
	}
	if s.owner != sessionID {
		return remotestate.Claim{}, remotestate.ErrNotOwner
	}
	return remotestate.Claim{SchemaVersion: 1, SessionID: sessionID, Owner: remotestate.OwnerRemoteViewer}, nil
}

func (s *controllableRemoteStore) Release(sessionID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseCalls++
	if s.releaseErr != nil {
		return false, s.releaseErr
	}
	if s.owner != sessionID {
		return false, nil
	}
	s.owner = ""
	s.releases++
	return true, nil
}

func TestHeartbeatFailsClosedOnAnyStoreError(t *testing.T) {
	cases := []struct {
		name      string
		store     *controllableRemoteStore
		wantInput bool
		claimed   bool
	}{
		{
			name:      "write error while claimed",
			store:     &controllableRemoteStore{owner: "viewer-a", heartbeatErr: errors.New("disk full")},
			wantInput: true,
			claimed:   true,
		},
		{
			name:      "claim is no longer ours",
			store:     &controllableRemoteStore{owner: "viewer-b"},
			wantInput: true,
			claimed:   true,
		},
		{
			name:      "input active without a claim flag",
			store:     &controllableRemoteStore{owner: "viewer-a"},
			wantInput: true,
			claimed:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := &Server{
				opts:          Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
				sessions:      map[string]*Session{},
				remote:        tc.store,
				heartbeatStop: make(chan struct{}),
			}
			t.Cleanup(server.Close)
			session := addRemoteSession(server, "viewer-a")
			setSessionInputState(session, tc.wantInput, tc.claimed)

			server.heartbeatRemoteClaims()

			if want, claimed := sessionInputState(session); want || claimed {
				t.Fatalf("heartbeat left input enabled: want=%v claimed=%v", want, claimed)
			}
		})
	}
}

func TestClaimFailureDropsExistingInput(t *testing.T) {
	t.Run("store write error", func(t *testing.T) {
		store := &controllableRemoteStore{owner: "viewer-a", claimErr: errors.New("write denied")}
		server := &Server{
			opts:          Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
			sessions:      map[string]*Session{},
			remote:        store,
			heartbeatStop: make(chan struct{}),
		}
		t.Cleanup(server.Close)
		session := addRemoteSession(server, "viewer-a")
		// Simulate a previous claim/input that must not survive a failed re-claim.
		setSessionInputState(session, true, true)

		if status := remoteRequest("viewer-a", server.handleClaimInput).Code; status != http.StatusServiceUnavailable {
			t.Fatalf("claim status = %d, want 503", status)
		}
		if want, claimed := sessionInputState(session); want || claimed {
			t.Fatalf("failed claim left input enabled: want=%v claimed=%v", want, claimed)
		}
	})

	t.Run("foreign owner", func(t *testing.T) {
		store := &controllableRemoteStore{owner: "viewer-b"}
		server := &Server{
			opts:          Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
			sessions:      map[string]*Session{},
			remote:        store,
			heartbeatStop: make(chan struct{}),
		}
		t.Cleanup(server.Close)
		session := addRemoteSession(server, "viewer-a")
		setSessionInputState(session, true, true)

		if status := remoteRequest("viewer-a", server.handleClaimInput).Code; status != http.StatusConflict {
			t.Fatalf("claim status = %d, want 409", status)
		}
		if want, claimed := sessionInputState(session); want || claimed {
			t.Fatalf("foreign claim left input enabled: want=%v claimed=%v", want, claimed)
		}
		if claim, active, err := store.Active(); err != nil || !active || claim.SessionID != "viewer-b" {
			t.Fatalf("foreign claim was disturbed: %+v active=%v err=%v", claim, active, err)
		}
	})
}

func TestConcurrentClaimReleaseCannotLeaveUnclaimedInput(t *testing.T) {
	store := &controllableRemoteStore{
		claimEntered: make(chan struct{}),
		claimBlocked: make(chan struct{}),
	}
	server := &Server{
		opts:          Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
		sessions:      map[string]*Session{},
		remote:        store,
		heartbeatStop: make(chan struct{}),
	}
	t.Cleanup(server.Close)
	addRemoteSession(server, "viewer-a")

	claimDone := make(chan int, 1)
	releaseDone := make(chan int, 1)
	go func() { claimDone <- remoteRequest("viewer-a", server.handleClaimInput).Code }()
	<-store.claimEntered
	// Release must wait for the in-flight claim; otherwise it could clear the
	// claim while the claim handler later turns input on.
	go func() { releaseDone <- remoteRequest("viewer-a", server.handleReleaseInput).Code }()
	select {
	case status := <-releaseDone:
		t.Fatalf("release completed while claim held the session lock: %d", status)
	case <-time.After(20 * time.Millisecond):
	}
	close(store.claimBlocked)

	if status := <-claimDone; status != http.StatusNoContent {
		t.Fatalf("claim status = %d", status)
	}
	if status := <-releaseDone; status != http.StatusNoContent {
		t.Fatalf("release status = %d", status)
	}
	if want, claimed := sessionInputState(server.sessions["viewer-a"]); want || claimed {
		t.Fatalf("claim/release left input enabled: want=%v claimed=%v", want, claimed)
	}
	store.mu.Lock()
	owner := store.owner
	releases := store.releases
	store.mu.Unlock()
	if owner != "" || releases != 1 {
		t.Fatalf("store owner=%q releases=%d", owner, releases)
	}
}

func TestClaimCompletedAfterSessionCloseFailsClosed(t *testing.T) {
	store := &controllableRemoteStore{
		claimEntered: make(chan struct{}),
		claimBlocked: make(chan struct{}),
	}
	server := &Server{
		opts:          Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
		sessions:      map[string]*Session{},
		remote:        store,
		heartbeatStop: make(chan struct{}),
	}
	t.Cleanup(server.Close)
	session := addRemoteSession(server, "viewer-a")

	claimDone := make(chan int, 1)
	go func() { claimDone <- remoteRequest("viewer-a", server.handleClaimInput).Code }()
	<-store.claimEntered
	session.cancel()
	close(store.claimBlocked)

	if status := <-claimDone; status != http.StatusConflict {
		t.Fatalf("claim after close = %d, want 409", status)
	}
	if want, claimed := sessionInputState(session); want || claimed {
		t.Fatalf("closed session kept input: want=%v claimed=%v", want, claimed)
	}
	store.mu.Lock()
	owner := store.owner
	store.mu.Unlock()
	if owner != "" {
		t.Fatalf("claim written after session close was not cleaned up: owner=%q", owner)
	}
}

// TestViewerRoutesRemainRegistered guards task 2.3: the remote ownership work
// must not remove or shadow the existing viewer/signaling routes. This runs in
// CI (not locally, to avoid firewall/UAC prompts); it binds no sockets.
func TestViewerRoutesRemainRegistered(t *testing.T) {
	server := New(Options{
		StateDir: t.TempDir(),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	handler := server.Handler()
	cases := []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodGet, "/ice", http.StatusOK},
		{http.MethodGet, "/version", http.StatusOK},
		{http.MethodGet, "/viewer", http.StatusOK},
		{http.MethodGet, "/sessions", http.StatusOK},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(tc.method, tc.path, nil)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != tc.want {
			t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, recorder.Code, tc.want)
		}
	}
}

// TestViewOnlyReleaseAndCloseDoNotTouchStore covers the conditional release:
// a spectator never wrote a claim, so toggling or tearing it down must not run
// a store mutation (lock + icacls + fsync) or turn into 503 when the store is
// unavailable.
func TestViewOnlyReleaseAndCloseDoNotTouchStore(t *testing.T) {
	store := &controllableRemoteStore{releaseErr: errors.New("state unavailable")}
	server := &Server{
		opts:          Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))},
		sessions:      map[string]*Session{},
		remote:        store,
		heartbeatStop: make(chan struct{}),
	}
	t.Cleanup(server.Close)
	session := addRemoteSession(server, "viewer-a")

	if status := remoteRequest("viewer-a", server.handleReleaseInput).Code; status != http.StatusNoContent {
		t.Fatalf("view-only release = %d, want 204", status)
	}
	session.close()
	store.mu.Lock()
	calls := store.releaseCalls
	store.mu.Unlock()
	if calls != 0 {
		t.Fatalf("view-only release called store.Release %d times", calls)
	}

	// The same must hold when the store could not be constructed at all.
	server.remote = nil
	if status := remoteRequest("viewer-a", server.handleReleaseInput).Code; status != http.StatusNoContent {
		t.Fatalf("release without a store = %d, want 204", status)
	}
}

// barrierRemoteStore proves the heartbeat renews targets concurrently: each
// Heartbeat waits until two calls have entered, so a sequential loop cannot
// complete the round before the deadline.
type barrierRemoteStore struct {
	mu          sync.Mutex
	active      int
	maxActive   int
	ready       chan struct{}
	unblock     chan struct{}
	readyOnce   sync.Once
	unblockOnce sync.Once
}

func newBarrierRemoteStore() *barrierRemoteStore {
	return &barrierRemoteStore{ready: make(chan struct{}), unblock: make(chan struct{})}
}

func (s *barrierRemoteStore) unblockNow() {
	s.unblockOnce.Do(func() { close(s.unblock) })
}

func (s *barrierRemoteStore) Active() (remotestate.Claim, bool, error) {
	return remotestate.Claim{}, false, nil
}

func (s *barrierRemoteStore) Claim(sessionID string, _ int) (remotestate.Claim, error) {
	return remotestate.Claim{SessionID: sessionID}, nil
}

func (s *barrierRemoteStore) Heartbeat(sessionID string) (remotestate.Claim, error) {
	s.mu.Lock()
	s.active++
	if s.active > s.maxActive {
		s.maxActive = s.active
	}
	if s.active >= 2 {
		s.readyOnce.Do(func() { close(s.ready) })
	}
	s.mu.Unlock()
	select {
	case <-s.ready:
	case <-s.unblock:
	}
	s.mu.Lock()
	s.active--
	s.mu.Unlock()
	return remotestate.Claim{SessionID: sessionID}, nil
}

func (s *barrierRemoteStore) Release(string) (bool, error) { return false, nil }

func TestHeartbeatRenewsSessionsInParallelWithinOneRound(t *testing.T) {
	store := newBarrierRemoteStore()
	server, _ := newRemoteBridgeServer(t, nil)
	server.remote = store
	server.remoteHeartbeatTimeout = 100 * time.Millisecond
	// LIFO cleanup: release blocked heartbeats before Server.Close waits on
	// their remoteMu.
	t.Cleanup(store.unblockNow)
	first := addRemoteSession(server, "viewer-a")
	second := addRemoteSession(server, "viewer-b")
	setSessionInputState(first, true, true)
	setSessionInputState(second, true, true)

	started := time.Now()
	server.heartbeatRemoteClaims()
	elapsed := time.Since(started)

	store.mu.Lock()
	maxActive := store.maxActive
	store.mu.Unlock()
	if maxActive < 2 {
		t.Fatalf("heartbeat renewed at most %d session(s) concurrently, want 2", maxActive)
	}
	if elapsed >= time.Second {
		t.Fatalf("heartbeat round took %s, want a bounded fast round", elapsed)
	}
	for _, session := range []*Session{first, second} {
		if want, claimed := sessionInputState(session); !want || !claimed {
			t.Fatalf("successful heartbeat cleared %s: want=%v claimed=%v", session.id, want, claimed)
		}
	}
}

// TestHeartbeatRoundHonoursDeadline keeps the total wait bounded when a store
// call is stuck, even though each renewal has its own goroutine. The gated
// store signals entry and blocks until released, so the deadline assertion does
// not depend on goroutine scheduling; the per-session in-flight flag is waited
// on explicitly before the recovery round.
func TestHeartbeatRoundHonoursDeadline(t *testing.T) {
	store := newHangingHeartbeatStore()
	server, _ := newRemoteBridgeServer(t, nil)
	server.remote = store
	server.remoteHeartbeatTimeout = time.Second
	t.Cleanup(store.unblock)
	session := addRemoteSession(server, "viewer-a")
	setSessionInputState(session, true, true)

	roundDone := make(chan struct{})
	started := time.Now()
	go func() {
		server.heartbeatRemoteClaims()
		close(roundDone)
	}()
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("stuck renewal never reached the store")
	}
	select {
	case <-roundDone:
	case <-time.After(3 * time.Second):
		t.Fatal("heartbeat round did not honour its deadline")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("heartbeat round waited %s for a stuck store", elapsed)
	}
	// The deadline must fail closed immediately: forwarding is already off even
	// though the stuck renewal has not returned.
	if want, claimed := sessionInputState(session); want || !claimed {
		t.Fatalf("deadline state: want=%v claimed=%v, want forwarding off and claim pending", want, claimed)
	}
	// After the store recovers, the in-flight renewal finishes and clears the
	// stale claim itself; the extra round only exercises the idle path.
	store.unblock()
	waitForTestCondition(t, 2*time.Second, "stuck renewal to finish", func() bool {
		return !session.renewInFlight.Load()
	})
	server.heartbeatRemoteClaims()
	if want, claimed := sessionInputState(session); want || claimed {
		t.Fatalf("recovered heartbeat left ownership: want=%v claimed=%v", want, claimed)
	}
}

func TestBridgeStateDirPrecedenceMatchesCLI(t *testing.T) {
	explicit := t.TempDir()
	fromEnv := t.TempDir()
	t.Setenv("DESK_CU_STATE_DIR", fromEnv)

	server := New(Options{StateDir: explicit, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	store, ok := server.remote.(*remotestate.Store)
	if !ok || filepath.Clean(store.Path()) != filepath.Clean(cudirs.RemoteOwnerPath(explicit)) {
		t.Fatalf("explicit state dir not honored: %+v", server.remote)
	}

	fallback := New(Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	store, ok = fallback.remote.(*remotestate.Store)
	if !ok || filepath.Clean(store.Path()) != filepath.Clean(cudirs.RemoteOwnerPath(fromEnv)) {
		t.Fatalf("DESK_CU_STATE_DIR fallback not honored: %+v", fallback.remote)
	}
}
