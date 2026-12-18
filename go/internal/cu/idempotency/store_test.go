package idempotency

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeClock struct{ value time.Time }

func (c *fakeClock) now() time.Time          { return c.value }
func (c *fakeClock) advance(d time.Duration) { c.value = c.value.Add(d) }

func testHash(label string) string {
	sum := sha256.Sum256([]byte(label))
	return hex.EncodeToString(sum[:])
}

func newStore(t *testing.T) (*Store, string, *fakeClock) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cu", "idempotency.json")
	clock := &fakeClock{value: time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)}
	return Open(path, clock.now), path, clock
}

func TestBeginCompleteReplayAndConflict(t *testing.T) {
	store, path, clock := newStore(t)
	decision, err := store.Begin("tok_a", "key-1234", "req-1", testHash("a"))
	if err != nil || decision.Kind != BeginNew {
		t.Fatalf("begin = %+v, %v", decision, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("in-flight marker was not persisted: %v", err)
	}

	if decision, err := store.Begin("tok_a", "key-1234", "req-1", testHash("a")); err != nil || decision.Kind != BeginInProgress {
		t.Fatalf("second begin = %+v, %v", decision, err)
	}
	if err := store.Complete("tok_a", "key-1234", 200, []byte(`{"ok":true,"changed":true}`), []string{"wechat"}); err != nil {
		t.Fatal(err)
	}

	clock.advance(time.Minute)
	decision, err = store.Begin("tok_a", "key-1234", "req-1", testHash("a"))
	if err != nil || decision.Kind != BeginReplay {
		t.Fatalf("replay decision = %+v, %v", decision, err)
	}
	if decision.Entry.HTTPStatus != 200 || !strings.Contains(string(decision.Entry.Response), `"changed":true`) {
		t.Fatalf("unexpected cached entry: %+v", decision.Entry)
	}

	if decision, err := store.Begin("tok_a", "key-1234", "req-1", testHash("b")); err != nil || decision.Kind != BeginConflict {
		t.Fatalf("different body must conflict: %+v, %v", decision, err)
	}

	// Another token may reuse the same logical key.
	if decision, err := store.Begin("tok_b", "key-1234", "req-2", testHash("a")); err != nil || decision.Kind != BeginNew {
		t.Fatalf("per-token key isolation failed: %+v, %v", decision, err)
	}
}

func TestTTLExpiryAllowsNewRequest(t *testing.T) {
	store, _, clock := newStore(t)
	if _, err := store.Begin("tok_a", "key-1234", "req-1", testHash("a")); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete("tok_a", "key-1234", 200, []byte(`{"ok":true}`), nil); err != nil {
		t.Fatal(err)
	}
	clock.advance(DefaultTTL + time.Second)
	decision, err := store.Begin("tok_a", "key-1234", "req-1", testHash("a"))
	if err != nil || decision.Kind != BeginNew {
		t.Fatalf("expired entry should allow a new request: %+v, %v", decision, err)
	}
}

func TestRestartConvertsInFlightToUncertain(t *testing.T) {
	store, path, clock := newStore(t)
	if _, err := store.Begin("tok_a", "key-1234", "req-1", testHash("a")); err != nil {
		t.Fatal(err)
	}
	reopened := Open(path, clock.now)
	if reopened.Unavailable() {
		t.Fatal("healthy store should not be unavailable")
	}
	decision, err := reopened.Begin("tok_a", "key-1234", "req-1", testHash("a"))
	if err != nil || decision.Kind != BeginReplay {
		t.Fatalf("uncertain entry should replay without re-executing: %+v, %v", decision, err)
	}
	if decision.Entry.Status != StatusUncertain || decision.Entry.HTTPStatus != 200 {
		t.Fatalf("unexpected uncertain entry: %+v", decision.Entry)
	}
	if !strings.Contains(string(decision.Entry.Response), "idempotency_cache_lost") {
		t.Fatalf("uncertain receipt missing error code: %s", decision.Entry.Response)
	}
}

func TestCorruptStoreFailsClosedUntilReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cu", "idempotency.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"entries":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{value: time.Now()}
	store := Open(path, clock.now)
	if !store.Unavailable() {
		t.Fatal("corrupt store must report unavailable")
	}
	if _, err := store.Begin("tok_a", "key-1234", "req-1", testHash("a")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("begin error = %v, want ErrUnavailable", err)
	}
	if err := ResetFile(path); err != nil {
		t.Fatal(err)
	}
	reopened := Open(path, clock.now)
	if opened, err := reopened.Begin("tok_a", "key-1234", "req-1", testHash("a")); err != nil || opened.Kind != BeginNew {
		t.Fatalf("store did not recover after reset: %+v, %v", opened, err)
	}
}

func TestInvalidateProfileAndResetToken(t *testing.T) {
	store, _, _ := newStore(t)
	for _, key := range []string{"key-wechat1", "key-wechat2", "key-browser1"} {
		if _, err := store.Begin("tok_a", key, "req", testHash(key)); err != nil {
			t.Fatal(err)
		}
		profiles := []string{"wechat"}
		if strings.Contains(key, "browser") {
			profiles = []string{"browser"}
		}
		if err := store.Complete("tok_a", key, 200, []byte(`{"ok":true}`), profiles); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.InvalidateProfile("tok_a", "wechat", "key-wechat2"); err != nil {
		t.Fatal(err)
	}
	keys := store.EntryKeys()
	want := []string{"tok_a/key-browser1", "tok_a/key-wechat2"}
	if len(keys) != len(want) || keys[0] != want[0] || keys[1] != want[1] {
		t.Fatalf("keys after invalidation = %+v, want %+v", keys, want)
	}
	if err := store.ResetToken("tok_a"); err != nil {
		t.Fatal(err)
	}
	if keys := store.EntryKeys(); len(keys) != 0 {
		t.Fatalf("keys after token reset = %+v", keys)
	}
}

func TestHashBodyIsOrderInsensitiveAndCoversFields(t *testing.T) {
	first := map[string]json.RawMessage{
		"expected_revision": json.RawMessage(`1`),
		"idempotency_key":   json.RawMessage(`"key-1234"`),
		"updated_by":        json.RawMessage(`"user:local"`),
		"profile":           json.RawMessage(`{"observe":["pixel"],"act":["desk_input"],"id":"wechat","match":{"exe":"WeChat.exe"}}`),
	}
	second := map[string]json.RawMessage{
		"profile":           json.RawMessage(`{"match":{"exe":"WeChat.exe"},"id":"wechat","observe":["pixel"],"act":["desk_input"]}`),
		"updated_by":        json.RawMessage(`"user:local"`),
		"expected_revision": json.RawMessage(`1`),
		"idempotency_key":   json.RawMessage(`"other-key"`),
	}
	firstHash, err := HashBody(first)
	if err != nil {
		t.Fatal(err)
	}
	secondHash, err := HashBody(second)
	if err != nil {
		t.Fatal(err)
	}
	if firstHash != secondHash {
		t.Fatalf("key order and idempotency_key must not change action_hash: %s != %s", firstHash, secondHash)
	}

	changed := map[string]json.RawMessage{}
	for key, value := range first {
		changed[key] = value
	}
	changed["expected_revision"] = json.RawMessage(`2`)
	changedHash, err := HashBody(changed)
	if err != nil {
		t.Fatal(err)
	}
	if changedHash == firstHash {
		t.Fatal("changing a covered field must change action_hash")
	}
}

func TestWithReplayFlag(t *testing.T) {
	replayed := WithReplayFlag([]byte(`{"ok":true,"revision":1}`))
	var object map[string]any
	if err := json.Unmarshal(replayed, &object); err != nil {
		t.Fatal(err)
	}
	if object["idempotent_replay"] != true {
		t.Fatalf("missing replay flag: %s", replayed)
	}
	if object["revision"] != float64(1) {
		t.Fatalf("revision changed: %s", replayed)
	}
}

func TestValidIdempotencyKeyLength(t *testing.T) {
	if ValidIdempotencyKey("short") {
		t.Fatal("7 characters must be rejected")
	}
	if !ValidIdempotencyKey("12345678") {
		t.Fatal("8 characters must be accepted")
	}
	if ValidIdempotencyKey(strings.Repeat("x", 129)) {
		t.Fatal("129 characters must be rejected")
	}
}

func TestRuntimeFileRemovalFailsClosed(t *testing.T) {
	store, path, _ := newStore(t)
	if _, err := store.Begin("tok_a", "key-1234", "req-1", testHash("a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin("tok_a", "key-1234", "req-1", testHash("a")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("begin after removal = %v, want ErrUnavailable", err)
	}
	if !store.Unavailable() {
		t.Fatal("store must stay unavailable after runtime removal")
	}
	if err := store.Reset(); err != nil {
		t.Fatal(err)
	}
	if store.Unavailable() {
		t.Fatal("reset must restore the store")
	}
	if _, err := store.Begin("tok_a", "key-1234", "req-1", testHash("a")); err != nil {
		t.Fatalf("begin after reset = %v", err)
	}
}

func TestResetTokenFilePreservesOtherTokens(t *testing.T) {
	store, path, _ := newStore(t)
	if _, err := store.Begin("tok_a", "key-aaaaaa", "req-a", testHash("a")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin("tok_b", "key-bbbbbb", "req-b", testHash("b")); err != nil {
		t.Fatal(err)
	}
	if err := ResetTokenFile(path, "tok_a"); err != nil {
		t.Fatal(err)
	}
	state, _, err := readState(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Entries) != 1 || state.Entries[0].TokenID != "tok_b" || state.Entries[0].Status != StatusInFlight {
		t.Fatalf("entries after reset = %+v", state.Entries)
	}
}

func TestInvalidateProfileEverywhere(t *testing.T) {
	store, _, _ := newStore(t)
	if _, err := store.Begin("tok_a", "key-aaaaaa", "req-a", testHash("a")); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete("tok_a", "key-aaaaaa", 200, []byte(`{"ok":true}`), []string{"wechat"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Begin("tok_b", "key-bbbbbb", "req-b", testHash("b")); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete("tok_b", "key-bbbbbb", 200, []byte(`{"ok":true}`), []string{"browser"}); err != nil {
		t.Fatal(err)
	}
	if err := store.InvalidateProfileEverywhere("wechat"); err != nil {
		t.Fatal(err)
	}
	keys := store.EntryKeys()
	if len(keys) != 1 || keys[0] != "tok_b/key-bbbbbb" {
		t.Fatalf("keys after invalidation = %+v", keys)
	}
}
