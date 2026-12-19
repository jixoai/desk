package bridge

import (
	"context"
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
	if !first.wantInput {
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
	if second.wantInput {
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

	if session.wantInput {
		t.Fatal("session kept forwarding input after losing the claim")
	}
	if claimed := func() bool { session.mu.Lock(); defer session.mu.Unlock(); return session.remoteClaimed }(); claimed {
		t.Fatal("lost claim is still marked as owned")
	}
	if claim, active, err := server.remote.Active(); err != nil || !active || claim.SessionID != "viewer-b" {
		t.Fatalf("new owner state: %+v active=%v err=%v", claim, active, err)
	}
}
