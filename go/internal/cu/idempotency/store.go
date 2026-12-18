// Package idempotency implements the persistent idempotency cache shared by
// act and Profile writes.
//
// The contract requires the in-flight marker to be on disk before an action is
// executed, terminal receipts to be cached for 10 minutes, and a corrupt store
// to fail closed: mutation requests return 503 until a local user runs
// `desk-cu idempotency reset`. Observation requests never touch this package.
package idempotency

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jixoai/desk/go/internal/cu/jcs"
	"github.com/jixoai/desk/go/internal/cu/secure"
)

const SchemaVersion = 1

// DefaultTTL is the receipt retention required by the contract.
const DefaultTTL = 10 * time.Minute

// ErrUnavailable is returned when the store cannot be read or is corrupt.
var ErrUnavailable = errors.New("idempotency store unavailable")

// Status values.
const (
	StatusInFlight  = "in_flight"
	StatusUncertain = "uncertain"
	StatusTerminal  = "terminal"
)

// Entry is one cached receipt or in-flight marker.
type Entry struct {
	TokenID        string          `json:"token_id"`
	IdempotencyKey string          `json:"idempotency_key"`
	Status         string          `json:"status"`
	ActionHash     string          `json:"action_hash"`
	RequestID      string          `json:"request_id"`
	StartedAt      time.Time       `json:"started_at"`
	CompletedAt    *time.Time      `json:"completed_at,omitempty"`
	HTTPStatus     int             `json:"http_status,omitempty"`
	Response       json.RawMessage `json:"response,omitempty"`
	ProfileIDs     []string        `json:"profile_ids,omitempty"`
}

// Key returns the storage key.
func (e Entry) Key() string { return e.TokenID + "\x00" + e.IdempotencyKey }

type fileState struct {
	SchemaVersion int     `json:"schemaVersion"`
	Entries       []Entry `json:"entries"`
}

// BeginKind classifies the result of Begin.
type BeginKind int

const (
	BeginNew BeginKind = iota
	BeginInProgress
	BeginReplay
	BeginConflict
)

// BeginResult is the decision for a request.
type BeginResult struct {
	Kind  BeginKind
	Entry Entry
}

// Store is a file-backed idempotency cache.
type Store struct {
	path string
	ttl  time.Duration
	now  func() time.Time

	mu          sync.Mutex
	unavailable bool
	initialized bool
}

// Open loads the cache, converting leftover in-flight markers to uncertain.
// A corrupt file marks the store unavailable instead of returning an error so
// observation endpoints can keep working.
func Open(path string, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	store := &Store{path: path, ttl: DefaultTTL, now: now}
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := store.recoverLocked(); err != nil {
		store.unavailable = true
	}
	store.initialized = true
	return store
}

// Path returns the backing file.
func (s *Store) Path() string { return s.path }

// TTL returns the receipt retention.
func (s *Store) TTL() time.Duration { return s.ttl }

// Unavailable reports whether mutation requests must fail closed.
func (s *Store) Unavailable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.loadLocked()
	return s.unavailable || err != nil
}

// Begin records an in-flight marker or returns a cached decision.
func (s *Store) Begin(tokenID, key, requestID, actionHash string) (BeginResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.loadLocked()
	if err != nil {
		return BeginResult{}, ErrUnavailable
	}
	state, changed := s.pruneLocked(state)
	found := -1
	for index := range state.Entries {
		entry := state.Entries[index]
		if entry.TokenID == tokenID && entry.IdempotencyKey == key {
			found = index
			break
		}
	}
	if found >= 0 {
		existing := state.Entries[found]
		if existing.Status == StatusInFlight {
			if changed {
				_ = s.persistLocked(state)
			}
			return BeginResult{Kind: BeginInProgress, Entry: existing}, nil
		}
		if existing.ActionHash != actionHash {
			if changed {
				_ = s.persistLocked(state)
			}
			return BeginResult{Kind: BeginConflict, Entry: existing}, nil
		}
		return BeginResult{Kind: BeginReplay, Entry: existing}, nil
	}

	entry := Entry{
		TokenID:        tokenID,
		IdempotencyKey: key,
		Status:         StatusInFlight,
		ActionHash:     actionHash,
		RequestID:      requestID,
		StartedAt:      s.now().UTC(),
	}
	state.Entries = append(state.Entries, entry)
	if err := s.persistLocked(state); err != nil {
		return BeginResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return BeginResult{Kind: BeginNew, Entry: entry}, nil
}

// Complete stores the terminal receipt. A receipt for a key removed by a local
// reset is not resurrected.
func (s *Store) Complete(tokenID, key string, httpStatus int, response []byte, profileIDs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.loadLocked()
	if err != nil {
		return ErrUnavailable
	}
	for index := range state.Entries {
		entry := &state.Entries[index]
		if entry.TokenID != tokenID || entry.IdempotencyKey != key {
			continue
		}
		completed := s.now().UTC()
		entry.Status = StatusTerminal
		entry.HTTPStatus = httpStatus
		entry.Response = append(json.RawMessage(nil), response...)
		entry.ProfileIDs = append([]string(nil), profileIDs...)
		entry.CompletedAt = &completed
		return s.persistLocked(state)
	}
	return nil
}

// Abort removes an in-flight marker after a non-terminal failure.
func (s *Store) Abort(tokenID, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.loadLocked()
	if err != nil {
		return ErrUnavailable
	}
	entries := state.Entries[:0]
	for _, entry := range state.Entries {
		if entry.TokenID == tokenID && entry.IdempotencyKey == key && entry.Status == StatusInFlight {
			continue
		}
		entries = append(entries, entry)
	}
	if len(entries) == len(state.Entries) {
		return nil
	}
	state.Entries = entries
	return s.persistLocked(state)
}

// InvalidateProfile drops cached receipts for tokenID that touched profileID.
// exceptKey keeps the receipt currently being completed.
func (s *Store) InvalidateProfile(tokenID, profileID, exceptKey string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.loadLocked()
	if err != nil {
		return ErrUnavailable
	}
	kept := state.Entries[:0]
	removed := false
	for _, entry := range state.Entries {
		if entry.TokenID == tokenID && entry.IdempotencyKey != exceptKey && contains(entry.ProfileIDs, profileID) {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		return nil
	}
	state.Entries = kept
	return s.persistLocked(state)
}

// ResetToken removes every cached entry belonging to a rotated or revoked token.
func (s *Store) ResetToken(tokenID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.loadLocked()
	if err != nil {
		return ErrUnavailable
	}
	return s.resetTokenLocked(state, tokenID)
}

// InvalidateProfileEverywhere drops cached receipts that touched any of
// profileIDs for every token. It is used after a profile revision written by
// another process (CLI or hot reload) makes cached ensure/act receipts stale.
func (s *Store) InvalidateProfileEverywhere(profileIDs ...string) error {
	if len(profileIDs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	state, err := s.loadLocked()
	if err != nil {
		return ErrUnavailable
	}
	wanted := make(map[string]bool, len(profileIDs))
	for _, id := range profileIDs {
		wanted[id] = true
	}
	kept := state.Entries[:0]
	removed := false
	for _, entry := range state.Entries {
		touched := false
		for _, id := range entry.ProfileIDs {
			if wanted[id] {
				touched = true
				break
			}
		}
		if touched {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		return nil
	}
	state.Entries = kept
	return s.persistLocked(state)
}

func (s *Store) resetTokenLocked(state fileState, tokenID string) error {
	kept := state.Entries[:0]
	removed := false
	for _, entry := range state.Entries {
		if entry.TokenID == tokenID {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		return nil
	}
	state.Entries = kept
	return s.persistLocked(state)
}

// ResetTokenFile removes tokenID's entries without running crash recovery.
// The CLI uses this after rotating/revoking a token so other tokens' in-flight
// markers are left untouched.
func ResetTokenFile(path, tokenID string) error {
	state, exists, err := readState(path)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	kept := state.Entries[:0]
	removed := false
	for _, entry := range state.Entries {
		if entry.TokenID == tokenID {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		return nil
	}
	state.Entries = kept
	return writeState(path, state)
}

// Reset replaces the store with an empty healthy file and clears the
// unavailable flag. It is used by `desk-cu idempotency reset`.
func (s *Store) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := writeState(s.path, fileState{SchemaVersion: SchemaVersion, Entries: []Entry{}}); err != nil {
		return err
	}
	s.unavailable = false
	s.initialized = true
	return nil
}

// ResetFile resets a path without requiring a Store instance.
func ResetFile(path string) error {
	return writeState(path, fileState{SchemaVersion: SchemaVersion, Entries: []Entry{}})
}

func (s *Store) recoverLocked() error {
	state, exists, err := readState(s.path)
	if err != nil {
		return err
	}
	if !exists {
		return writeState(s.path, fileState{SchemaVersion: SchemaVersion, Entries: []Entry{}})
	}
	changed := false
	now := s.now().UTC()
	for index := range state.Entries {
		entry := &state.Entries[index]
		if entry.Status != StatusInFlight {
			continue
		}
		entry.Status = StatusUncertain
		entry.HTTPStatus = 200
		entry.Response = uncertainResponse(entry.RequestID)
		entry.CompletedAt = &now
		changed = true
	}
	if changed {
		return writeState(s.path, state)
	}
	return nil
}

func (s *Store) loadLocked() (fileState, error) {
	state, exists, err := readState(s.path)
	if err != nil {
		s.unavailable = true
		return fileState{}, err
	}
	if !exists {
		if s.initialized {
			// The file existed when the store opened and disappeared at runtime.
			// Silently starting from an empty cache would let a replayed action
			// inject twice; fail closed until a local reset.
			s.unavailable = true
			return fileState{}, fmt.Errorf("%w: the idempotency file was removed at runtime", ErrUnavailable)
		}
		return fileState{SchemaVersion: SchemaVersion, Entries: []Entry{}}, nil
	}
	s.unavailable = false
	return state, nil
}

func (s *Store) pruneLocked(state fileState) (fileState, bool) {
	now := s.now()
	kept := state.Entries[:0]
	changed := false
	for _, entry := range state.Entries {
		if entry.Status == StatusInFlight {
			kept = append(kept, entry)
			continue
		}
		reference := entry.StartedAt
		if entry.CompletedAt != nil {
			reference = *entry.CompletedAt
		}
		if now.Sub(reference) > s.ttl {
			changed = true
			continue
		}
		kept = append(kept, entry)
	}
	state.Entries = kept
	return state, changed
}

func (s *Store) persistLocked(state fileState) error {
	return writeState(s.path, state)
}

func writeState(path string, state fileState) error {
	if state.Entries == nil {
		state.Entries = []Entry{}
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return secure.WithLock(path, func() error {
		return secure.WriteFileAtomic(path, append(encoded, '\n'))
	})
}

func readState(path string) (fileState, bool, error) {
	raw, exists, err := secure.ReadFile(path)
	if err != nil {
		return fileState{}, false, err
	}
	if !exists {
		return fileState{}, false, nil
	}
	var state fileState
	if err := json.Unmarshal(raw, &state); err != nil {
		return fileState{}, true, fmt.Errorf("idempotency store is not valid JSON: %w", err)
	}
	if state.SchemaVersion != SchemaVersion {
		return fileState{}, true, fmt.Errorf("idempotency store schemaVersion %d unsupported", state.SchemaVersion)
	}
	if state.Entries == nil {
		state.Entries = []Entry{}
	}
	for index, entry := range state.Entries {
		if err := validateEntry(entry); err != nil {
			return fileState{}, true, fmt.Errorf("idempotency entry %d: %w", index, err)
		}
	}
	return state, true, nil
}

func validateEntry(entry Entry) error {
	if entry.TokenID == "" || entry.IdempotencyKey == "" {
		return errors.New("token_id and idempotency_key are required")
	}
	switch entry.Status {
	case StatusInFlight, StatusUncertain, StatusTerminal:
	default:
		return fmt.Errorf("unknown status %q", entry.Status)
	}
	if len(entry.ActionHash) != 64 {
		return errors.New("action_hash must be a SHA-256 hex string")
	}
	if _, err := hex.DecodeString(entry.ActionHash); err != nil {
		return errors.New("action_hash must be hex")
	}
	if entry.StartedAt.IsZero() {
		return errors.New("started_at is required")
	}
	if entry.Status == StatusTerminal && entry.HTTPStatus == 0 {
		return errors.New("terminal entry requires http_status")
	}
	return nil
}

// UncertainResponse is the receipt returned for a key whose in-flight marker
// survived into a new process lifetime.
func UncertainResponse(requestID string) []byte { return uncertainResponse(requestID) }

func uncertainResponse(requestID string) json.RawMessage {
	response := map[string]any{
		"ok":         false,
		"request_id": requestID,
		"error": map[string]any{
			"code":      "idempotency_cache_lost",
			"message":   "the service restarted while this request was in flight; the outcome is unknown",
			"retryable": false,
			"details":   map[string]any{},
		},
		"delivery": "delivery_uncertain",
	}
	encoded, _ := json.Marshal(response)
	return encoded
}

// HashBody computes the action_hash: JCS of the request body with the top-level
// idempotency_key removed, then SHA-256 hex.
func HashBody(body map[string]json.RawMessage) (string, error) {
	copied := make(map[string]any, len(body))
	for key, raw := range body {
		if key == "idempotency_key" {
			continue
		}
		value, err := jcs.Decode(raw)
		if err != nil {
			return "", fmt.Errorf("decode %s: %w", key, err)
		}
		copied[key] = value
	}
	canonical, err := jcs.Canonicalize(copied)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

// WithReplayFlag adds idempotent_replay:true to a cached receipt.
func WithReplayFlag(response []byte) []byte {
	decoder := json.NewDecoder(bytes.NewReader(response))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return response
	}
	object["idempotent_replay"] = true
	encoded, err := json.Marshal(object)
	if err != nil {
		return response
	}
	return encoded
}

// Describe returns a readable one-line summary for logs; it intentionally omits
// response bodies that may contain screen or text data.
func Describe(entry Entry) string {
	return entry.TokenID + "/" + entry.IdempotencyKey + " " + entry.Status
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// EntryKeys returns cached keys for tests and diagnostics.
func (s *Store) EntryKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.loadLocked()
	if err != nil {
		return nil
	}
	keys := make([]string, 0, len(state.Entries))
	for _, entry := range state.Entries {
		keys = append(keys, entry.TokenID+"/"+entry.IdempotencyKey)
	}
	sort.Strings(keys)
	return keys
}

// ValidIdempotencyKey enforces the contract's 8..128 character rule.
func ValidIdempotencyKey(value string) bool {
	length := len([]rune(strings.TrimSpace(value)))
	return length >= 8 && length <= 128
}
