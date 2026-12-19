// Package remotestate coordinates the machine-level input claim between the
// remote WebRTC viewer (desk-rtc, the writer) and the local CU service
// (desk-cu, the reader).
//
// The claim is a private sibling of control.json inside <stateDir>/cu/. It has
// no HTTP surface: both processes already share the user-private state
// directory, and only that user's processes can write it. Every mutation uses
// secure's cross-process lock plus an atomic rename, so a crash cannot leave a
// half-written claim.
//
// A claim is a lease, not a permanent flag. desk-rtc refreshes it while the
// viewer holds control; if the bridge crashes or is killed, the lease expires
// and the CU service stops treating the remote viewer as the input owner. A
// malformed or expired file is treated as "no remote owner" so it can never
// block AI forever; a genuine I/O error is reported to the caller so the CU
// service can fail closed.
package remotestate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/secure"
)

const (
	// SchemaVersion is the private claim document version.
	SchemaVersion = 1
	// OwnerRemoteViewer is the only accepted owner label in v1.
	OwnerRemoteViewer = "remote_viewer"

	// DefaultLeaseTTL bounds how long a crashed bridge can block AI. The
	// service polls well below this value, so recovery is observed quickly.
	DefaultLeaseTTL = 3 * time.Second
	// DefaultHeartbeatInterval must leave room for several missed beats inside
	// one lease: 750ms * 4 = 3s.
	DefaultHeartbeatInterval = 750 * time.Millisecond
	// DefaultLockWait is deliberately shorter than DefaultLeaseTTL: a stuck
	// cross-process lock must surface as an error and fail input closed before
	// the lease expires and desk-cu would otherwise allow AI.
	DefaultLockWait = time.Second
)

var (
	// ErrOwned means another viewer session holds a live claim. The bridge
	// surfaces this as a conflict instead of stealing control.
	ErrOwned = errors.New("remotestate: input is owned by another viewer session")
	// ErrNotOwner means the caller's session no longer holds the claim (it was
	// released, expired after a stall, or taken over by a new session).
	ErrNotOwner = errors.New("remotestate: the remote input claim is not held by this session")
)

// Claim is the on-disk remote viewer claim.
type Claim struct {
	SchemaVersion  int    `json:"schemaVersion"`
	SessionID      string `json:"session_id"`
	Owner          string `json:"owner"`
	PID            int    `json:"pid"`
	ClaimedAt      string `json:"claimed_at"`
	HeartbeatAt    string `json:"heartbeat_at"`
	LeaseExpiresAt string `json:"lease_expires_at"`
}

// Store reads and writes one claim document. now is injectable for tests; the
// real processes use time.Now.
type Store struct {
	path string
	now  func() time.Time
	ttl  time.Duration
}

// New builds a store with the default lease. A nil clock uses time.Now.
func New(path string, now func() time.Time) *Store {
	return NewWithLease(path, now, DefaultLeaseTTL)
}

// NewWithLease builds a store with an explicit lease TTL. Tests use a short TTL
// and a fake clock instead of sleeping.
func NewWithLease(path string, now func() time.Time, ttl time.Duration) *Store {
	if now == nil {
		now = time.Now
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	return &Store{path: path, now: now, ttl: ttl}
}

// Path returns the claim file location.
func (s *Store) Path() string { return s.path }

// leaseLock serializes claim mutations with a wait shorter than the lease.
func (s *Store) leaseLock(fn func() error) error {
	return secure.WithLockTimeout(s.path, DefaultLockWait, fn)
}

// LeaseTTL returns the configured lease duration.
func (s *Store) LeaseTTL() time.Duration { return s.ttl }

// Active returns the live claim. exists is false for a missing, expired or
// malformed document: those states must never block AI forever. err is non-nil
// only when the document cannot be read at all (for example an I/O or
// permission failure), which callers should treat as fail-closed.
func (s *Store) Active() (claim Claim, exists bool, err error) {
	raw, found, err := secure.ReadFile(s.path)
	if err != nil {
		return Claim{}, false, err
	}
	if !found {
		return Claim{}, false, nil
	}
	parsed, ok := parseClaim(raw)
	if !ok {
		return Claim{}, false, nil
	}
	expires, ok := parsed.expiry()
	if !ok || !expires.After(s.now()) {
		return Claim{}, false, nil
	}
	return parsed, true, nil
}

// Claim takes or refreshes the lease for sessionID.
//
// It is idempotent for the same session and refreshes the heartbeat. A live
// claim held by a different session returns ErrOwned; the caller must not start
// viewer input in that case. An expired or malformed document is replaceable,
// so a crashed bridge self-heals after the lease.
func (s *Store) Claim(sessionID string, pid int) (Claim, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return Claim{}, errors.New("remotestate: session id is required")
	}
	var result Claim
	err := s.leaseLock(func() error {
		current, hasCurrent, readErr := s.readLocked()
		if readErr != nil {
			return readErr
		}
		if hasCurrent && current.SessionID != sessionID && current.live(s.now()) {
			return fmt.Errorf("%w: %s", ErrOwned, current.SessionID)
		}
		now := s.now().UTC()
		claim := Claim{
			SchemaVersion:  SchemaVersion,
			SessionID:      sessionID,
			Owner:          OwnerRemoteViewer,
			PID:            pid,
			ClaimedAt:      now.Format(time.RFC3339Nano),
			HeartbeatAt:    now.Format(time.RFC3339Nano),
			LeaseExpiresAt: now.Add(s.ttl).UTC().Format(time.RFC3339Nano),
		}
		if hasCurrent && current.SessionID == sessionID && current.ClaimedAt != "" {
			claim.ClaimedAt = current.ClaimedAt
		}
		if err := s.writeLocked(claim); err != nil {
			return err
		}
		result = claim
		return nil
	})
	if err != nil {
		return Claim{}, err
	}
	return result, nil
}

// Heartbeat extends a claim held by sessionID. A missing, malformed or
// foreign claim returns ErrNotOwner so the bridge can stop forwarding input.
// An expired claim with the same session id is renewable: only this session
// (identified by its random bridge session id) ever wrote it.
func (s *Store) Heartbeat(sessionID string) (Claim, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return Claim{}, errors.New("remotestate: session id is required")
	}
	var result Claim
	err := s.leaseLock(func() error {
		current, hasCurrent, readErr := s.readLocked()
		if readErr != nil {
			return readErr
		}
		if !hasCurrent || current.SessionID != sessionID {
			return ErrNotOwner
		}
		now := s.now().UTC()
		current.SchemaVersion = SchemaVersion
		current.Owner = OwnerRemoteViewer
		current.HeartbeatAt = now.Format(time.RFC3339Nano)
		current.LeaseExpiresAt = now.Add(s.ttl).UTC().Format(time.RFC3339Nano)
		if err := s.writeLocked(current); err != nil {
			return err
		}
		result = current
		return nil
	})
	if err != nil {
		return Claim{}, err
	}
	return result, nil
}

// Release removes the claim only when it belongs to sessionID. Returning false
// with a nil error means nothing was released; a foreign live claim is never
// touched. A malformed document is ignored here (Active already treats it as
// "no owner"), and the next Claim overwrites it.
func (s *Store) Release(sessionID string) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false, errors.New("remotestate: session id is required")
	}
	released := false
	err := s.leaseLock(func() error {
		current, hasCurrent, readErr := s.readLocked()
		if readErr != nil {
			return readErr
		}
		if !hasCurrent {
			return nil
		}
		if current.SessionID != sessionID && !current.invalid() {
			return nil
		}
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remotestate: remove claim: %w", err)
		}
		released = current.SessionID == sessionID
		return nil
	})
	if err != nil {
		return false, err
	}
	return released, nil
}

// readLocked reads the raw document without the lease check. A malformed
// document is returned as hasCurrent=false with no error so Claim can replace
// it; the zero Claim has an empty session id.
func (s *Store) readLocked() (Claim, bool, error) {
	raw, found, err := secure.ReadFile(s.path)
	if err != nil {
		return Claim{}, false, err
	}
	if !found {
		return Claim{}, false, nil
	}
	claim, ok := parseClaim(raw)
	if !ok {
		return Claim{}, false, nil
	}
	return claim, true, nil
}

func (s *Store) writeLocked(claim Claim) error {
	encoded, err := json.MarshalIndent(claim, "", "  ")
	if err != nil {
		return fmt.Errorf("remotestate: encode claim: %w", err)
	}
	return secure.WriteFileAtomic(s.path, append(encoded, '\n'))
}

func parseClaim(raw []byte) (Claim, bool) {
	var claim Claim
	if err := json.Unmarshal(raw, &claim); err != nil {
		return Claim{}, false
	}
	if !claim.valid() {
		return Claim{}, false
	}
	return claim, true
}

func (c Claim) valid() bool {
	return c.SchemaVersion == SchemaVersion &&
		strings.TrimSpace(c.SessionID) != "" &&
		c.Owner == OwnerRemoteViewer
}

func (c Claim) invalid() bool { return !c.valid() }

func (c Claim) expiry() (time.Time, bool) {
	parsed, err := time.Parse(time.RFC3339Nano, c.LeaseExpiresAt)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func (c Claim) live(now time.Time) bool {
	if !c.valid() {
		return false
	}
	expires, ok := c.expiry()
	if !ok {
		return false
	}
	return expires.After(now)
}
