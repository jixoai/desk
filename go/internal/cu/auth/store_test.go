package auth

import (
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

func newStore(t *testing.T) (*Store, string, *fakeClock) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cu", "auth.json")
	clock := &fakeClock{value: time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)}
	return Open(path, clock.now), path, clock
}

func TestPairingIsSingleUseAndScoped(t *testing.T) {
	store, path, clock := newStore(t)
	code, _, err := store.CreatePairing("keel", []string{ScopeObserve, ScopeProfileRead}, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	secret, token, err := store.Claim(strings.ToLower(code), Client{Name: "keel", Version: "0.6.0"}, []string{ScopeObserve})
	if err != nil {
		t.Fatal(err)
	}
	if secret == "" || token.ID == "" {
		t.Fatalf("claim returned empty credentials: %q %+v", secret, token)
	}
	if len(token.Scopes) != 1 || token.Scopes[0] != ScopeObserve {
		t.Fatalf("requested subset not honored: %+v", token.Scopes)
	}
	if _, _, err := store.Claim(code, Client{Name: "keel"}, nil); !errors.Is(err, ErrInvalidPairingCode) {
		t.Fatalf("second claim error = %v, want ErrInvalidPairingCode", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("token secret must never be written to disk")
	}
	if !strings.Contains(string(raw), "hash") {
		t.Fatal("token digest missing from auth store")
	}
	if _, err := store.Authenticate(secret); err != nil {
		t.Fatalf("issued token did not authenticate: %v", err)
	}

	clock.advance(11 * time.Minute)
	expired, _, err := store.CreatePairing("keel", []string{ScopeObserve}, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(11 * time.Minute)
	if _, _, err := store.Claim(expired, Client{Name: "keel"}, nil); !errors.Is(err, ErrInvalidPairingCode) {
		t.Fatalf("expired code error = %v", err)
	}
}

func TestClaimCannotEscalateScopes(t *testing.T) {
	store, _, _ := newStore(t)
	code, _, err := store.CreatePairing("keel", []string{ScopeObserve}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = store.Claim(code, Client{Name: "keel"}, []string{ScopeObserve, ScopeAct})
	var scopeError *ScopeNotAllowedError
	if !errors.As(err, &scopeError) {
		t.Fatalf("scope escalation error = %v", err)
	}
	// The rejected claim must not consume the code.
	secret, token, err := store.Claim(code, Client{Name: "keel"}, []string{ScopeObserve})
	if err != nil || secret == "" || len(token.Scopes) != 1 {
		t.Fatalf("subset claim after escalation failed: %v", err)
	}
}

func TestRotateInvalidatesOldTokenAndKeepsScopes(t *testing.T) {
	store, path, _ := newStore(t)
	code, _, _ := store.CreatePairing("keel", []string{ScopeObserve, ScopeProfileWrite}, time.Minute)
	oldSecret, oldToken, err := store.Claim(code, Client{Name: "keel"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	newSecret, newToken, err := store.Rotate(oldToken.ID)
	if err != nil {
		t.Fatal(err)
	}
	if newToken.ID == oldToken.ID || newSecret == oldSecret {
		t.Fatal("rotation must issue a new id and secret")
	}
	if len(newToken.Scopes) != len(oldToken.Scopes) {
		t.Fatalf("rotation changed scopes: %+v", newToken.Scopes)
	}
	if _, err := store.Authenticate(oldSecret); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("old secret error = %v, want unauthenticated", err)
	}
	if _, err := store.Authenticate(newSecret); err != nil {
		t.Fatalf("new secret does not authenticate: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), oldToken.Hash) {
		t.Fatal("old digest must be removed")
	}
}

func TestRevokeAndList(t *testing.T) {
	store, _, _ := newStore(t)
	code, _, _ := store.CreatePairing("keel", []string{ScopeEvents}, time.Minute)
	secret, token, err := store.Claim(code, Client{Name: "keel", Version: "1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if count, _ := store.ActiveCount(); count != 1 {
		t.Fatalf("active count = %d, want 1", count)
	}
	revoked, err := store.Revoke(token.ID)
	if err != nil || revoked.RevokedAt == nil {
		t.Fatalf("revoke = %+v, %v", revoked, err)
	}
	if _, err := store.Authenticate(secret); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("revoked token error = %v", err)
	}
	if _, err := store.Revoke(token.ID); err != nil {
		t.Fatalf("revoke must be idempotent: %v", err)
	}
	tokens, err := store.List()
	if err != nil || len(tokens) != 1 || tokens[0].Client.Name != "keel" {
		t.Fatalf("list = %+v, %v", tokens, err)
	}
	if count, _ := store.ActiveCount(); count != 0 {
		t.Fatalf("active count after revoke = %d", count)
	}
}

func TestTouchUpdatesLastUsedAt(t *testing.T) {
	store, _, clock := newStore(t)
	code, _, _ := store.CreatePairing("keel", []string{ScopeObserve}, time.Minute)
	_, token, err := store.Claim(code, Client{Name: "keel"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store.Touch(token.ID)
	tokens, _ := store.List()
	if tokens[0].LastUsedAt == nil {
		t.Fatal("last_used_at was not recorded")
	}
	first := *tokens[0].LastUsedAt
	clock.advance(30 * time.Second)
	store.Touch(token.ID)
	tokens, _ = store.List()
	if !tokens[0].LastUsedAt.Equal(first) {
		t.Fatal("last_used_at must be throttled to once per minute")
	}
}

func TestLimiterBlocksPairingAttemptsAndLockouts(t *testing.T) {
	limiter := NewLimiter()
	now := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	for attempt := 0; attempt < 5; attempt++ {
		if allowed, _ := limiter.BeginAttempt("pair", now); !allowed {
			t.Fatalf("attempt %d unexpectedly blocked", attempt)
		}
	}
	if allowed, retry := limiter.BeginAttempt("pair", now); allowed || retry <= 0 {
		t.Fatalf("sixth attempt must be blocked with a retry delay, allowed=%v retry=%v", allowed, retry)
	}
	now = now.Add(time.Minute)
	for attempt := 0; attempt < 5; attempt++ {
		limiter.Fail("auth", now)
	}
	if blocked, _ := limiter.Blocked("auth", now); !blocked {
		t.Fatal("five failures within a minute must block authentication")
	}
	now = now.Add(2 * time.Minute)
	limiter.Succeed("auth")
	for attempt := 0; attempt < 10; attempt++ {
		limiter.Fail("auth", now)
	}
	if blocked, retry := limiter.Blocked("auth", now); !blocked || retry < 9*time.Minute {
		t.Fatalf("ten consecutive failures must lock for ten minutes, blocked=%v retry=%v", blocked, retry)
	}
}

func TestNormalizeScopesAndPairingCode(t *testing.T) {
	scopes, err := NormalizeScopes([]string{ScopeObserve, ScopeObserve, ScopeAct})
	if err != nil || len(scopes) != 2 {
		t.Fatalf("normalize = %+v, %v", scopes, err)
	}
	if _, err := NormalizeScopes([]string{"cu.control"}); err == nil {
		t.Fatal("unknown scope must be rejected")
	}
	if NormalizePairingCode(" abcd-efgh ") != "ABCDEFGH" {
		t.Fatalf("unexpected normalization: %q", NormalizePairingCode(" abcd-efgh "))
	}
}
