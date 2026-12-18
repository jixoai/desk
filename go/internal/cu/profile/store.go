package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/jixoai/desk/go/internal/cu/secure"
)

// Store persists profile snapshots with optimistic concurrency.
type Store interface {
	Read() (*Snapshot, error)
	Write(snapshot Snapshot, expectedRevision int) error
}

// FileStore stores the snapshot as one JSON file. Writes are serialized across
// processes with a lock file and use temp file + rename.
type FileStore struct {
	Path string
}

// NewFileStore returns a store for path.
func NewFileStore(path string) *FileStore { return &FileStore{Path: path} }

// Read returns nil when the file does not exist.
func (s *FileStore) Read() (*Snapshot, error) {
	raw, exists, err := secure.ReadFile(s.Path)
	if err != nil {
		return nil, fmt.Errorf("read profile store %s: %w", s.Path, err)
	}
	if !exists {
		return nil, nil
	}
	snapshot, err := ParseSnapshot(raw)
	if err != nil {
		return nil, fmt.Errorf("validate profile store %s: %w", s.Path, err)
	}
	return &snapshot, nil
}

// Write validates and persists snapshot if the current on-disk revision equals
// expectedRevision. A missing file is revision 0.
func (s *FileStore) Write(snapshot Snapshot, expectedRevision int) error {
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("encode profile snapshot: %w", err)
	}
	if _, err := ParseSnapshot(encoded); err != nil {
		return fmt.Errorf("refuse to write invalid profile snapshot: %w", err)
	}
	return secure.WithLock(s.Path, func() error {
		current, err := s.Read()
		if err != nil {
			return err
		}
		actual := 0
		if current != nil {
			actual = current.Document.Revision
		}
		if actual != expectedRevision {
			return &RevisionConflictError{Expected: expectedRevision, Actual: actual}
		}
		return secure.WriteFileAtomic(s.Path, append(encoded, '\n'))
	})
}

// MemoryStore is used by tests and by CLI dry-runs.
type MemoryStore struct {
	mu       sync.Mutex
	snapshot *Snapshot
}

// NewMemoryStore returns a store with an optional initial snapshot.
func NewMemoryStore(initial *Snapshot) *MemoryStore {
	store := &MemoryStore{}
	if initial != nil {
		copy := initial.Clone()
		store.snapshot = &copy
	}
	return store
}

// Read returns a deep copy.
func (s *MemoryStore) Read() (*Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot == nil {
		return nil, nil
	}
	copy := s.snapshot.Clone()
	return &copy, nil
}

// Write applies the same revision CAS as FileStore.
func (s *MemoryStore) Write(snapshot Snapshot, expectedRevision int) error {
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	if _, err := ParseSnapshot(encoded); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	actual := 0
	if s.snapshot != nil {
		actual = s.snapshot.Document.Revision
	}
	if actual != expectedRevision {
		return &RevisionConflictError{Expected: expectedRevision, Actual: actual}
	}
	copy := snapshot.Clone()
	s.snapshot = &copy
	return nil
}

// ErrStoreUnavailable marks an unreadable profile store.
var ErrStoreUnavailable = errors.New("profile store unavailable")
