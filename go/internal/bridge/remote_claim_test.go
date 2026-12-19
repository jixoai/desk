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
