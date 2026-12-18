package macro

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/secure"
)

// Store persists macros in one private JSON document. Every save validates the
// whole document, writes atomically and bumps that macro's version by one.
type Store struct {
	path         string
	now          func() time.Time
	keyValidator KeyValidator
}

// NewStore returns a store backed by path. The parent directory is created with
// user-only permissions on first write.
func NewStore(path string, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{path: path, now: now}
}

// WithKeyValidator attaches the platform key validator used to fail closed
// before saving macros that press keys the host cannot deliver.
func (s *Store) WithKeyValidator(validator KeyValidator) *Store {
	s.keyValidator = validator
	return s
}

// Path returns the backing file.
func (s *Store) Path() string { return s.path }

type fileState struct {
	SchemaVersion int            `json:"schemaVersion"`
	Macros        []Document     `json:"macros"`
	LastVersions  map[string]int `json:"lastVersions"`
}

// List returns every macro sorted by name.
func (s *Store) List() ([]Document, error) {
	var documents []Document
	err := secure.WithLock(s.path, func() error {
		state, err := s.loadLocked()
		if err != nil {
			return err
		}
		documents = append([]Document(nil), state.Macros...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(documents, func(i, j int) bool { return documents[i].Name < documents[j].Name })
	return documents, nil
}

// Get returns one macro by name.
func (s *Store) Get(name string) (Document, bool, error) {
	var (
		found    bool
		document Document
	)
	err := secure.WithLock(s.path, func() error {
		state, err := s.loadLocked()
		if err != nil {
			return err
		}
		for _, candidate := range state.Macros {
			if candidate.Name == name {
				document = candidate
				found = true
				break
			}
		}
		return nil
	})
	if err != nil {
		return Document{}, false, err
	}
	return document, found, nil
}

// Save validates draft, stamps version/audit metadata and persists it.
// Version is monotonically increasing per name.
func (s *Store) Save(draft Document, actor string) (Document, error) {
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return Document{}, &ValidationError{Issues: []Issue{{Path: "updatedBy", Message: "must be a non-empty string"}}}
	}
	if err := ValidateDocument(draft); err != nil {
		return Document{}, err
	}
	if err := ValidateDocumentKeys(draft, s.keyValidator); err != nil {
		return Document{}, err
	}
	var stored Document
	err := secure.WithLock(s.path, func() error {
		state, err := s.loadLocked()
		if err != nil {
			return err
		}
		version := 1
		createdAt := float64(s.now().UTC().UnixMilli())
		if highWater := state.LastVersions[draft.Name]; highWater >= version {
			version = highWater + 1
		}
		for index, existing := range state.Macros {
			if existing.Name != draft.Name {
				continue
			}
			if existing.Version >= version {
				version = existing.Version + 1
			}
			createdAt = existing.CreatedAt
			state.Macros = append(state.Macros[:index], state.Macros[index+1:]...)
			break
		}
		stored = Document{
			SchemaVersion:  SchemaVersion,
			Name:           draft.Name,
			Version:        version,
			Description:    draft.Description,
			Params:         draft.Params,
			Preconditions:  draft.Preconditions,
			Steps:          draft.Steps,
			Postconditions: draft.Postconditions,
			CreatedAt:      createdAt,
			UpdatedAt:      float64(s.now().UTC().UnixMilli()),
			UpdatedBy:      actor,
		}
		raw, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		if _, err := ParseStored(raw); err != nil {
			return err
		}
		state.Macros = append(state.Macros, stored)
		if state.LastVersions == nil {
			state.LastVersions = map[string]int{}
		}
		state.LastVersions[stored.Name] = stored.Version
		sort.Slice(state.Macros, func(i, j int) bool { return state.Macros[i].Name < state.Macros[j].Name })
		return s.writeLocked(state)
	})
	if err != nil {
		return Document{}, err
	}
	return stored, nil
}

// ValidateFile parses a draft for `desk-cu macro validate`.
func ValidateFile(raw []byte) (Document, error) { return ParseDraft(raw) }

func (s *Store) loadLocked() (fileState, error) {
	raw, exists, err := secure.ReadFile(s.path)
	if err != nil {
		return fileState{}, fmt.Errorf("read macro store: %w", err)
	}
	if !exists {
		return fileState{SchemaVersion: SchemaVersion, Macros: []Document{}, LastVersions: map[string]int{}}, nil
	}
	var state fileState
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return fileState{}, fmt.Errorf("macro store is not valid JSON: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != nil && err != io.EOF {
		return fileState{}, fmt.Errorf("macro store has trailing content")
	} else if err == nil {
		return fileState{}, fmt.Errorf("macro store has trailing content")
	}
	if state.SchemaVersion != SchemaVersion {
		return fileState{}, fmt.Errorf("macro store schemaVersion %d is unsupported", state.SchemaVersion)
	}
	if state.Macros == nil {
		state.Macros = []Document{}
	}
	if state.LastVersions == nil {
		state.LastVersions = map[string]int{}
	}
	seen := map[string]bool{}
	for index := range state.Macros {
		rawDocument, err := json.Marshal(state.Macros[index])
		if err != nil {
			return fileState{}, err
		}
		document, err := ParseStored(rawDocument)
		if err != nil {
			return fileState{}, fmt.Errorf("macros[%d]: %w", index, err)
		}
		if seen[document.Name] {
			return fileState{}, fmt.Errorf("macro store contains duplicate name %q", document.Name)
		}
		seen[document.Name] = true
		state.Macros[index] = document
	}
	for name, version := range state.LastVersions {
		if version < 0 {
			return fileState{}, fmt.Errorf("macro store lastVersions[%q] is negative", name)
		}
	}
	for _, document := range state.Macros {
		if state.LastVersions[document.Name] < document.Version {
			return fileState{}, fmt.Errorf("macro store lastVersions[%q] is lower than version %d", document.Name, document.Version)
		}
	}
	return state, nil
}

func (s *Store) writeLocked(state fileState) error {
	if state.Macros == nil {
		state.Macros = []Document{}
	}
	if state.LastVersions == nil {
		state.LastVersions = map[string]int{}
	}
	sort.Slice(state.Macros, func(i, j int) bool { return state.Macros[i].Name < state.Macros[j].Name })
	encoded, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return secure.WriteFileAtomic(s.path, append(encoded, '\n'))
}
