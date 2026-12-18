package profile

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileStorePersistsAndRecoversAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cu", "profiles.json")
	store := NewFileStore(path)
	clock := &clock{value: time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)}
	registry, err := NewRegistry(store, clock.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := registry.UpsertApp(wechatDraft(), 0, "user:local", "first", false); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	if _, _, _, err := registry.UpsertApp(wechatDraft(ActDeskInput), 1, "user:local", "second", false); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewRegistry(NewFileStore(path), clock.now)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.CurrentRevision() != 2 {
		t.Fatalf("revision after restart = %d, want 2", reopened.CurrentRevision())
	}
	app, ok := reopened.GetApp("wechat")
	if !ok || app.Version != 2 || len(app.Act) != 1 || app.Act[0] != ActDeskInput {
		t.Fatalf("app not restored: %+v", app)
	}
	if len(reopened.History()) != 3 {
		t.Fatalf("history length after restart = %d, want 3", len(reopened.History()))
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("profile store missing: %v", err)
	}
}

func TestFileStoreRejectsCorruptSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cu", "profiles.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"document":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRegistry(NewFileStore(path), time.Now); err == nil {
		t.Fatal("corrupt store must fail closed")
	}
}

func TestFileStoreRejectsStaleCAS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cu", "profiles.json")
	store := NewFileStore(path)
	clock := &clock{value: time.Now()}
	registry, err := NewRegistry(store, clock.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := registry.UpsertApp(wechatDraft(), 0, "user:local", "", false); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Read()
	if err != nil || snapshot == nil {
		t.Fatal(err)
	}
	if err := store.Write(*snapshot, 0); err == nil {
		t.Fatal("stale expected revision must be rejected")
	}
}
