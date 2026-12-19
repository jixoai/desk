package remotestate

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(duration time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(duration)
	c.mu.Unlock()
}

func newStore(t *testing.T) (*Store, *fakeClock, string) {
	t.Helper()
	clock := newFakeClock()
	path := filepath.Join(t.TempDir(), "cu", "remote-viewer.json")
	return New(path, clock.Now), clock, path
}

func TestClaimIsIdempotentForSameSessionAndRejectsAnotherSession(t *testing.T) {
	store, clock, path := newStore(t)

	first, err := store.Claim("sess-a", 100)
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if first.SchemaVersion != SchemaVersion || first.Owner != OwnerRemoteViewer || first.SessionID != "sess-a" {
		t.Fatalf("unexpected claim: %+v", first)
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		t.Fatalf("claim file: %v", err)
	}

	clock.Advance(time.Second)
	second, err := store.Claim("sess-a", 100)
	if err != nil {
		t.Fatalf("idempotent claim: %v", err)
	}
	if second.ClaimedAt != first.ClaimedAt {
		t.Fatalf("claimed_at changed on refresh: %q -> %q", first.ClaimedAt, second.ClaimedAt)
	}
	if second.HeartbeatAt == first.HeartbeatAt {
		t.Fatal("heartbeat_at did not advance on refresh")
	}

	if _, err := store.Claim("sess-b", 200); !errors.Is(err, ErrOwned) {
		t.Fatalf("foreign claim error = %v, want ErrOwned", err)
	}
	active, exists, err := store.Active()
	if err != nil || !exists || active.SessionID != "sess-a" {
		t.Fatalf("claim was stolen: %+v exists=%v err=%v", active, exists, err)
	}
}

func TestExpiredClaimIsReplaceable(t *testing.T) {
	store, clock, _ := newStore(t)
	if _, err := store.Claim("sess-a", 100); err != nil {
		t.Fatal(err)
	}
	clock.Advance(DefaultLeaseTTL + time.Millisecond)
	if active, exists, err := store.Active(); err != nil || exists {
		t.Fatalf("expired claim still active: %+v exists=%v err=%v", active, exists, err)
	}
	claim, err := store.Claim("sess-b", 200)
	if err != nil {
		t.Fatalf("expired claim was not replaceable: %v", err)
	}
	if claim.SessionID != "sess-b" {
		t.Fatalf("new owner = %q", claim.SessionID)
	}
}

func TestMalformedClaimIsIgnoredAndReplaceable(t *testing.T) {
	store, _, path := newStore(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if active, exists, err := store.Active(); err != nil || exists {
		t.Fatalf("malformed claim active: %+v exists=%v err=%v", active, exists, err)
	}
	if _, err := store.Claim("sess-a", 100); err != nil {
		t.Fatalf("claim over malformed file: %v", err)
	}

	// A syntactically valid but wrong-owner document is equally stale.
	if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"session_id":"x","owner":"ai"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, exists, err := store.Active(); err != nil || exists {
		t.Fatalf("wrong-owner claim active: exists=%v err=%v", exists, err)
	}
	if _, err := store.Claim("sess-b", 200); err != nil {
		t.Fatalf("claim over wrong-owner file: %v", err)
	}
}

func TestReleaseOnlyReleasesTheOwningSession(t *testing.T) {
	store, _, _ := newStore(t)
	if _, err := store.Claim("sess-a", 100); err != nil {
		t.Fatal(err)
	}
	released, err := store.Release("sess-b")
	if err != nil || released {
		t.Fatalf("foreign release = %v %v", released, err)
	}
	if active, exists, err := store.Active(); err != nil || !exists || active.SessionID != "sess-a" {
		t.Fatalf("foreign release touched claim: %+v exists=%v err=%v", active, exists, err)
	}
	released, err = store.Release("sess-a")
	if err != nil || !released {
		t.Fatalf("owner release = %v %v", released, err)
	}
	if _, exists, err := store.Active(); err != nil || exists {
		t.Fatalf("claim survived release: exists=%v err=%v", exists, err)
	}
	if released, err := store.Release("sess-a"); err != nil || released {
		t.Fatalf("second release = %v %v", released, err)
	}
}

func TestHeartbeatExtendsAndRejectsForeignSessions(t *testing.T) {
	store, clock, _ := newStore(t)
	if _, err := store.Claim("sess-a", 100); err != nil {
		t.Fatal(err)
	}
	clock.Advance(DefaultLeaseTTL - 100*time.Millisecond)
	if _, err := store.Heartbeat("sess-a"); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	clock.Advance(DefaultLeaseTTL - 100*time.Millisecond)
	if active, exists, err := store.Active(); err != nil || !exists || active.SessionID != "sess-a" {
		t.Fatalf("heartbeat did not extend lease: %+v exists=%v err=%v", active, exists, err)
	}
	if _, err := store.Heartbeat("sess-b"); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("foreign heartbeat = %v, want ErrNotOwner", err)
	}
	if _, err := store.Release("sess-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Heartbeat("sess-a"); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("heartbeat after release = %v, want ErrNotOwner", err)
	}
}

func TestUnreadableDocumentFailsClosed(t *testing.T) {
	clock := newFakeClock()
	// A directory at the claim path makes ReadFile fail instead of reporting a
	// missing claim; the CU service must fail closed in that case.
	path := filepath.Join(t.TempDir(), "cu", "remote-viewer.json")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	store := New(path, clock.Now)
	if _, _, err := store.Active(); err == nil {
		t.Fatal("Active on an unreadable path returned no error")
	}
}

func TestClaimFailsWhenTheStateDirectoryCannotBeWritten(t *testing.T) {
	root := t.TempDir()
	// <root>/cu is a regular file, so the private directory cannot be created.
	if err := os.WriteFile(filepath.Join(root, "cu"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := New(filepath.Join(root, "cu", "remote-viewer.json"), time.Now)
	if _, err := store.Claim("sess-a", 100); err == nil {
		t.Fatal("claim pretended to succeed without a writable state directory")
	}
}

func TestConcurrentClaimsHaveExactlyOneLiveOwner(t *testing.T) {
	store, _, _ := newStore(t)
	const goroutines = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	winners := 0
	for index := 0; index < goroutines; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			if _, err := store.Claim("sess-"+string(rune('a'+index)), 100+index); err == nil {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}(index)
	}
	wg.Wait()
	// The first writer wins and every later different-session claim is a
	// conflict, so exactly one goroutine could claim.
	if winners != 1 {
		t.Fatalf("winners = %d, want 1", winners)
	}
	active, exists, err := store.Active()
	if err != nil || !exists {
		t.Fatalf("no live claim after race: %+v exists=%v err=%v", active, exists, err)
	}
}
