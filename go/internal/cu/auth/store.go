package auth

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jixoai/desk/go/internal/cu/secure"
)

const SchemaVersion = 1

// Errors returned by the auth store.
var (
	ErrUnauthenticated    = errors.New("unauthenticated")
	ErrInvalidPairingCode = errors.New("invalid_pairing_code")
	ErrTokenNotFound      = errors.New("token not found")
)

// ScopeNotAllowedError means the claim asked for more than the pairing code
// granted. It must never consume the code or broaden the token.
type ScopeNotAllowedError struct {
	Denied  []string
	Allowed []string
}

func (e *ScopeNotAllowedError) Error() string {
	return "claim scopes exceed the pairing code: " + strings.Join(e.Denied, ",")
}

// Client identifies the requesting host application.
type Client struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Token is the server-side record. Hash is the SHA-256 digest of the secret;
// the secret itself is never persisted.
type Token struct {
	ID         string     `json:"id"`
	Hash       string     `json:"hash"`
	Scopes     []string   `json:"scopes"`
	Client     Client     `json:"client"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

// Active reports whether the token is not revoked.
func (t Token) Active() bool { return t.RevokedAt == nil }

// Pairing is a one-time pairing code record. Only the digest is stored.
type Pairing struct {
	CodeHash  string     `json:"code_hash"`
	For       string     `json:"for,omitempty"`
	Scopes    []string   `json:"scopes"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
}

// State is the persisted auth store.
type State struct {
	SchemaVersion int       `json:"schemaVersion"`
	Generation    int       `json:"generation"`
	Tokens        []Token   `json:"tokens"`
	Pairings      []Pairing `json:"pairings"`
}

// Store is a user-private auth database.
type Store struct {
	path string
	now  func() time.Time
	mu   sync.Mutex
}

// Open returns a store for path.
func Open(path string, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{path: path, now: now}
}

// Path returns the backing file.
func (s *Store) Path() string { return s.path }

// Read returns a deep copy of the state.
func (s *Store) Read() (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, _, err := readState(s.path)
	if err != nil {
		return State{}, err
	}
	return state, nil
}

// Generation returns the current write generation.
func (s *Store) Generation() (int, error) {
	state, err := s.Read()
	if err != nil {
		return 0, err
	}
	return state.Generation, nil
}

// CreatePairing issues a one-time code. The plain code is returned once.
func (s *Store) CreatePairing(forClient string, scopes []string, ttl time.Duration) (string, time.Time, error) {
	normalized, err := NormalizeScopes(scopes)
	if err != nil {
		return "", time.Time{}, err
	}
	if ttl <= 0 {
		return "", time.Time{}, errors.New("pairing ttl must be positive")
	}
	var code string
	var expires time.Time
	err = s.mutate(func(state *State) error {
		now := s.now().UTC()
		// Keep the file bounded: forget old used/expired codes after a day.
		kept := state.Pairings[:0]
		for _, pairing := range state.Pairings {
			if now.Sub(pairing.CreatedAt) > 24*time.Hour {
				continue
			}
			kept = append(kept, pairing)
		}
		state.Pairings = kept

		for attempt := 0; attempt < 8; attempt++ {
			candidate, err := generatePairingCode()
			if err != nil {
				return err
			}
			hash := hashPairingCode(candidate)
			duplicate := false
			for _, pairing := range state.Pairings {
				if equalHash(pairing.CodeHash, hash) {
					duplicate = true
					break
				}
			}
			if duplicate {
				continue
			}
			code = candidate
			break
		}
		if code == "" {
			return errors.New("could not allocate a unique pairing code")
		}
		expires = s.now().UTC().Add(ttl)
		state.Pairings = append(state.Pairings, Pairing{
			CodeHash:  hashPairingCode(code),
			For:       strings.TrimSpace(forClient),
			Scopes:    normalized,
			CreatedAt: s.now().UTC(),
			ExpiresAt: expires,
		})
		return nil
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return code, expires, nil
}

// Claim exchanges a one-time code for a token. The requested scopes must be a
// subset of the scopes bound to the code.
func (s *Store) Claim(code string, client Client, requested []string) (string, Token, error) {
	codeHash := hashPairingCode(code)
	var secret string
	var token Token

	err := s.mutate(func(state *State) error {
		now := s.now().UTC()
		index := -1
		for candidate := range state.Pairings {
			if equalHash(state.Pairings[candidate].CodeHash, codeHash) {
				index = candidate
				break
			}
		}
		if index < 0 {
			return ErrInvalidPairingCode
		}
		pairing := &state.Pairings[index]
		if pairing.UsedAt != nil || !now.Before(pairing.ExpiresAt) {
			return ErrInvalidPairingCode
		}

		scopes := requested
		if len(scopes) == 0 {
			scopes = pairing.Scopes
		}
		normalized, err := NormalizeScopes(scopes)
		if err != nil {
			return err
		}
		denied := make([]string, 0)
		for _, scope := range normalized {
			if !HasScope(pairing.Scopes, scope) {
				denied = append(denied, scope)
			}
		}
		if len(denied) > 0 {
			return &ScopeNotAllowedError{Denied: denied, Allowed: append([]string(nil), pairing.Scopes...)}
		}

		id, err := newTokenID()
		if err != nil {
			return err
		}
		for s.tokenIDExists(state, id) {
			id, err = newTokenID()
			if err != nil {
				return err
			}
		}
		value, err := newTokenSecret(id)
		if err != nil {
			return err
		}

		used := now
		pairing.UsedAt = &used
		token = Token{
			ID:        id,
			Hash:      hashSecret(value),
			Scopes:    normalized,
			Client:    Client{Name: strings.TrimSpace(client.Name), Version: strings.TrimSpace(client.Version)},
			CreatedAt: now,
		}
		secret = value
		state.Tokens = append(state.Tokens, token)
		return nil
	})
	if err != nil {
		return "", Token{}, err
	}
	return secret, token, nil
}

// Authenticate verifies a bearer secret and returns the active token record.
func (s *Store) Authenticate(secret string) (Token, error) {
	if strings.TrimSpace(secret) == "" {
		return Token{}, ErrUnauthenticated
	}
	state, err := s.Read()
	if err != nil {
		return Token{}, err
	}
	hash := hashSecret(secret)
	for _, token := range state.Tokens {
		if !equalHash(token.Hash, hash) {
			continue
		}
		if !token.Active() {
			return Token{}, ErrUnauthenticated
		}
		return token, nil
	}
	return Token{}, ErrUnauthenticated
}

// AuthenticateID returns an active token by id.
func (s *Store) AuthenticateID(id string) (Token, error) {
	state, err := s.Read()
	if err != nil {
		return Token{}, err
	}
	for _, token := range state.Tokens {
		if token.ID == id && token.Active() {
			return token, nil
		}
	}
	return Token{}, ErrUnauthenticated
}

// Rotate replaces token id with a new id and secret. The old digest is removed
// atomically, so the old secret stops working immediately.
func (s *Store) Rotate(id string) (string, Token, error) {
	var secret string
	var token Token
	err := s.mutate(func(state *State) error {
		index := -1
		for candidate := range state.Tokens {
			if state.Tokens[candidate].ID == id && state.Tokens[candidate].Active() {
				index = candidate
				break
			}
		}
		if index < 0 {
			return ErrTokenNotFound
		}
		old := state.Tokens[index]
		newID, err := newTokenID()
		if err != nil {
			return err
		}
		for s.tokenIDExists(state, newID) {
			newID, err = newTokenID()
			if err != nil {
				return err
			}
		}
		value, err := newTokenSecret(newID)
		if err != nil {
			return err
		}
		token = Token{
			ID:        newID,
			Hash:      hashSecret(value),
			Scopes:    append([]string(nil), old.Scopes...),
			Client:    old.Client,
			CreatedAt: s.now().UTC(),
		}
		secret = value
		tokens := make([]Token, 0, len(state.Tokens))
		for candidate, current := range state.Tokens {
			if candidate == index {
				continue
			}
			tokens = append(tokens, current)
		}
		state.Tokens = append(tokens, token)
		return nil
	})
	if err != nil {
		return "", Token{}, err
	}
	return secret, token, nil
}

// Revoke marks a token as revoked. Revoking an already revoked token is a
// no-op success.
func (s *Store) Revoke(id string) (Token, error) {
	var token Token
	err := s.mutate(func(state *State) error {
		for index := range state.Tokens {
			if state.Tokens[index].ID != id {
				continue
			}
			if state.Tokens[index].RevokedAt == nil {
				now := s.now().UTC()
				state.Tokens[index].RevokedAt = &now
			}
			token = state.Tokens[index]
			return nil
		}
		return ErrTokenNotFound
	})
	if err != nil {
		return Token{}, err
	}
	return token, nil
}

// Touch updates last_used_at at most once per minute.
func (s *Store) Touch(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = secure.WithLock(s.path, func() error {
		state, _, err := readState(s.path)
		if err != nil {
			return err
		}
		now := s.now().UTC()
		changed := false
		for index := range state.Tokens {
			token := &state.Tokens[index]
			if token.ID != id || token.RevokedAt != nil {
				continue
			}
			if token.LastUsedAt == nil || now.Sub(*token.LastUsedAt) >= time.Minute {
				token.LastUsedAt = &now
				changed = true
			}
			break
		}
		if !changed {
			return nil
		}
		state.Generation++
		return writeState(s.path, state)
	})
}

// List returns all tokens, sorted by creation time.
func (s *Store) List() ([]Token, error) {
	state, err := s.Read()
	if err != nil {
		return nil, err
	}
	tokens := append([]Token(nil), state.Tokens...)
	sort.SliceStable(tokens, func(i, j int) bool { return tokens[i].CreatedAt.Before(tokens[j].CreatedAt) })
	return tokens, nil
}

// ActiveCount returns the number of non-revoked tokens.
func (s *Store) ActiveCount() (int, error) {
	tokens, err := s.List()
	if err != nil {
		return 0, err
	}
	count := 0
	for _, token := range tokens {
		if token.Active() {
			count++
		}
	}
	return count, nil
}

func (s *Store) tokenIDExists(state *State, id string) bool {
	for _, token := range state.Tokens {
		if token.ID == id {
			return true
		}
	}
	return false
}

func (s *Store) mutate(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return secure.WithLock(s.path, func() error {
		state, exists, err := readState(s.path)
		if err != nil {
			return err
		}
		if !exists {
			state = State{SchemaVersion: SchemaVersion, Tokens: []Token{}, Pairings: []Pairing{}}
		}
		if err := fn(&state); err != nil {
			return err
		}
		state.Generation++
		return writeState(s.path, state)
	})
}

func readState(path string) (State, bool, error) {
	raw, exists, err := secure.ReadFile(path)
	if err != nil {
		return State{}, false, err
	}
	if !exists {
		return State{SchemaVersion: SchemaVersion, Tokens: []Token{}, Pairings: []Pairing{}}, false, nil
	}
	var state State
	if err := json.Unmarshal(raw, &state); err != nil {
		return State{}, true, fmt.Errorf("auth store is not valid JSON: %w", err)
	}
	if state.SchemaVersion != SchemaVersion {
		return State{}, true, fmt.Errorf("auth store schemaVersion %d unsupported", state.SchemaVersion)
	}
	if state.Tokens == nil {
		state.Tokens = []Token{}
	}
	if state.Pairings == nil {
		state.Pairings = []Pairing{}
	}
	for index, token := range state.Tokens {
		if token.ID == "" || len(token.Hash) != 64 {
			return State{}, true, fmt.Errorf("token %d is malformed", index)
		}
		if _, err := hex.DecodeString(token.Hash); err != nil {
			return State{}, true, fmt.Errorf("token %d hash is not hex", index)
		}
		if len(token.Scopes) == 0 {
			return State{}, true, fmt.Errorf("token %d has no scopes", index)
		}
	}
	for index, pairing := range state.Pairings {
		if len(pairing.CodeHash) != 64 || len(pairing.Scopes) == 0 || pairing.ExpiresAt.IsZero() {
			return State{}, true, fmt.Errorf("pairing %d is malformed", index)
		}
	}
	return state, true, nil
}

func writeState(path string, state State) error {
	if state.Tokens == nil {
		state.Tokens = []Token{}
	}
	if state.Pairings == nil {
		state.Pairings = []Pairing{}
	}
	encoded, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return secure.WriteFileAtomic(path, append(encoded, '\n'))
}
