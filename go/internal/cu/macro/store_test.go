package macro

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type acceptAllKeys struct{}

func (acceptAllKeys) ValidateKeys([]string) error { return nil }

func testStore(path string, now func() time.Time) *Store {
	return NewStore(path, now).WithKeyValidator(acceptAllKeys{})
}

func testDocument(t *testing.T) Document {
	t.Helper()
	document, err := ParseDraft(encodeDraft(t, validDraft()))
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func TestStoreVersionsAreMonotonicAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "macros", "macros.json")
	now := func() time.Time { return time.UnixMilli(1766044800000) }
	store := testStore(path, now)
	first, err := store.Save(testDocument(t), "user:local")
	if err != nil {
		t.Fatal(err)
	}
	if first.Version != 1 || first.UpdatedBy != "user:local" || first.CreatedAt == 0 {
		t.Fatalf("first save = %+v", first)
	}
	second, err := store.Save(testDocument(t), "user:local")
	if err != nil {
		t.Fatal(err)
	}
	if second.Version != 2 || second.CreatedAt != first.CreatedAt {
		t.Fatalf("second save = %+v", second)
	}

	restarted := testStore(path, now)
	loaded, found, err := restarted.Get("search.send")
	if err != nil || !found {
		t.Fatalf("get after restart: found=%v err=%v", found, err)
	}
	if loaded.Version != 2 {
		t.Fatalf("loaded version = %d", loaded.Version)
	}
	third, err := restarted.Save(testDocument(t), "ai:ownerbot")
	if err != nil {
		t.Fatal(err)
	}
	if third.Version != 3 || third.CreatedAt != first.CreatedAt {
		t.Fatalf("third save = %+v", third)
	}
	listed, err := restarted.List()
	if err != nil || len(listed) != 1 || listed[0].Version != 3 {
		t.Fatalf("list = %+v err=%v", listed, err)
	}
}

func TestStoreRejectsInvalidDocumentsWithoutWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "macros", "macros.json")
	store := testStore(path, time.Now)
	draft := testDocument(t)
	draft.Name = "Invalid Name"
	if _, err := store.Save(draft, "user:local"); err == nil {
		t.Fatal("invalid document must not save")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("store wrote an invalid document: %v", err)
	}
	if _, err := store.Save(testDocument(t), " "); err == nil {
		t.Fatal("empty actor must not save")
	}
}

func TestStoreRejectsCorruptAndUnknownFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "macros", "macros.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"macros":[],"bogus":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(path, time.Now).List(); err == nil {
		t.Fatal("unknown store field must be rejected")
	}

	document := testDocument(t)
	raw, _ := json.Marshal(document)
	var stored map[string]any
	_ = json.Unmarshal(raw, &stored)
	stored["version"] = 1.0
	stored["createdAt"] = 1766044800000.0
	stored["updatedAt"] = 1766044800000.0
	stored["updatedBy"] = "user:local"
	stored["absolute"] = true
	payload, _ := json.Marshal(map[string]any{"schemaVersion": 1, "macros": []any{stored}})
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(path, time.Now).List(); err == nil {
		t.Fatal("unknown macro field must be rejected")
	}
}

func TestStoreWritesAtomicallyAndPrivately(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "macros", "macros.json")
	store := testStore(path, time.Now)
	if _, err := store.Save(testDocument(t), "user:local"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("temp file left behind: %s", entry.Name())
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state fileState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if len(state.Macros) != 1 {
		t.Fatalf("state = %+v", state)
	}
}

func TestStoreFailsClosedWhenKeysCannotBeValidated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "macros", "macros.json")
	draft := testDocument(t)
	if _, err := NewStore(path, time.Now).Save(draft, "user:local"); err == nil {
		t.Fatal("store without a key validator must reject a macro with press steps")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("fail-closed save wrote the store: %v", err)
	}
}

type rejectKeys struct{}

func (rejectKeys) ValidateKeys([]string) error { return os.ErrInvalid }

func TestStoreRejectsUnknownKeyNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "macros", "macros.json")
	store := NewStore(path, time.Now).WithKeyValidator(rejectKeys{})
	if _, err := store.Save(testDocument(t), "user:local"); err == nil {
		t.Fatal("invalid key names must not save")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("invalid-key save wrote the store: %v", err)
	}
}

func TestStoreConcurrentSavesStayConsistent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "macros", "macros.json")
	store := testStore(path, time.Now)
	draft := testDocument(t)
	var wg sync.WaitGroup
	for index := 0; index < 5; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.Save(draft, "user:local"); err != nil {
				t.Errorf("save: %v", err)
			}
		}()
	}
	wg.Wait()
	document, found, err := store.Get("search.send")
	if err != nil || !found {
		t.Fatalf("get: found=%v err=%v", found, err)
	}
	if document.Version != 5 {
		t.Fatalf("concurrent saves lost versions: %d", document.Version)
	}
}
