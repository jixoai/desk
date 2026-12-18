package profile

import (
	"errors"
	"testing"
	"time"
)

type clock struct{ value time.Time }

func (c *clock) now() time.Time { return c.value }

func (c *clock) advance(duration time.Duration) { c.value = c.value.Add(duration) }

func newTestRegistry(t *testing.T) (*Registry, *MemoryStore, *clock) {
	t.Helper()
	clock := &clock{value: time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)}
	store := NewMemoryStore(nil)
	registry, err := NewRegistry(store, clock.now)
	if err != nil {
		t.Fatal(err)
	}
	return registry, store, clock
}

func wechatDraft(act ...string) AppProfileDraft {
	if len(act) == 0 {
		act = []string{ActDeskInput, ActDeskMacro}
	}
	return AppProfileDraft{
		ID:      "wechat",
		Match:   Match{Exe: []string{"WeChat.exe"}},
		Observe: []string{ObservePixel},
		Act:     act,
	}
}

func TestRegistryInitializesRevisionZero(t *testing.T) {
	registry, store, _ := newTestRegistry(t)
	document := registry.Current()
	if document.Revision != 0 || len(document.Apps) != 0 {
		t.Fatalf("unexpected initial document: %+v", document)
	}
	snapshot, err := store.Read()
	if err != nil || snapshot == nil {
		t.Fatalf("initial snapshot not persisted: %v", err)
	}
	if len(snapshot.History) != 1 || snapshot.History[0].Revision != 0 {
		t.Fatalf("unexpected initial history: %+v", snapshot.History)
	}
}

func TestRegistryUpsertEnsureAndCAS(t *testing.T) {
	registry, _, clock := newTestRegistry(t)

	stored, _, changed, err := registry.UpsertApp(wechatDraft(), 0, "user:local", "add", false)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || stored.Version != 1 || registry.CurrentRevision() != 1 {
		t.Fatalf("unexpected first write: changed=%v stored=%+v revision=%d", changed, stored, registry.CurrentRevision())
	}

	clock.advance(time.Second)
	same, _, changed, err := registry.UpsertApp(wechatDraft(), 1, "ai:ownerbot", "ensure", true)
	if err != nil {
		t.Fatal(err)
	}
	if changed || same.Version != 1 || registry.CurrentRevision() != 1 {
		t.Fatalf("ensure should be a no-op: changed=%v stored=%+v revision=%d", changed, same, registry.CurrentRevision())
	}

	clock.advance(time.Second)
	updated, _, changed, err := registry.UpsertApp(wechatDraft(ActDeskInput), 1, "user:local", "update", false)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || updated.Version != 2 || registry.CurrentRevision() != 2 {
		t.Fatalf("unexpected update: %+v revision=%d", updated, registry.CurrentRevision())
	}

	if _, _, _, err := registry.UpsertApp(wechatDraft(), 0, "user:local", "", false); err == nil {
		t.Fatal("expected revision conflict")
	} else {
		var conflict *RevisionConflictError
		if !errors.As(err, &conflict) || conflict.Actual != 2 {
			t.Fatalf("unexpected conflict: %v", err)
		}
	}
}

func TestRegistryDeleteKeepsVersionTombstone(t *testing.T) {
	registry, _, clock := newTestRegistry(t)
	if _, _, _, err := registry.UpsertApp(wechatDraft(), 0, "user:local", "", false); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	removed, _, err := registry.RemoveApp("wechat", 1, "user:local", "remove")
	if err != nil {
		t.Fatal(err)
	}
	if removed.Version != 1 {
		t.Fatalf("unexpected removed profile: %+v", removed)
	}
	if _, ok := registry.GetApp("wechat"); ok {
		t.Fatal("profile should be absent after delete")
	}
	clock.advance(time.Second)
	restored, _, changed, err := registry.UpsertApp(wechatDraft(), 2, "user:local", "re-add", false)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || restored.Version != 2 {
		t.Fatalf("re-added profile must continue versioning: %+v", restored)
	}
}

func TestRegistryRollbackWritesNewRevisionAndVersions(t *testing.T) {
	registry, _, clock := newTestRegistry(t)
	if _, _, _, err := registry.UpsertApp(wechatDraft(), 0, "user:local", "v1", false); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	if _, _, _, err := registry.UpsertApp(wechatDraft(ActDeskMacro), 1, "user:local", "v2", false); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	document, changed, err := registry.Rollback(1, 2, "keel.ownerbot", "compensate")
	if err != nil {
		t.Fatal(err)
	}
	if document.Revision != 3 {
		t.Fatalf("rollback revision = %d, want 3", document.Revision)
	}
	app, ok := document.FindApp("wechat")
	if !ok {
		t.Fatal("rollback dropped the app profile")
	}
	if app.Version != 3 {
		t.Fatalf("rollback version = %d, want 3 (must not reuse old versions)", app.Version)
	}
	if len(app.Act) != 2 || app.Act[0] != ActDeskInput || app.Act[1] != ActDeskMacro {
		t.Fatalf("rollback content = %+v", app.Act)
	}
	if len(changed) == 0 {
		t.Fatal("rollback should report changed ids")
	}
	if entry, ok := registry.HistoryEntry(3); !ok || entry.Note != "compensate" {
		t.Fatalf("rollback history entry missing: %+v", entry)
	}
}

func TestRegistryTaskPinsSurviveProfileUpdates(t *testing.T) {
	registry, _, clock := newTestRegistry(t)
	if _, _, _, err := registry.UpsertApp(wechatDraft(), 0, "user:local", "", false); err != nil {
		t.Fatal(err)
	}
	first, err := registry.PinTask("task-a", WindowTarget{Exe: "WeChat.exe"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Version != 1 || first.ProfileID != "wechat" {
		t.Fatalf("unexpected pin: %+v", first)
	}

	clock.advance(time.Second)
	if _, _, _, err := registry.UpsertApp(wechatDraft(ActDeskInput), 1, "user:local", "", false); err != nil {
		t.Fatal(err)
	}
	again, err := registry.PinTask("task-a", WindowTarget{Exe: "WeChat.exe"})
	if err != nil {
		t.Fatal(err)
	}
	if again.Version != 1 {
		t.Fatalf("same task must keep the first pin, got %+v", again)
	}
	second, err := registry.PinTask("task-b", WindowTarget{Exe: "WeChat.exe"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Version != 2 {
		t.Fatalf("new task must see the new version, got %+v", second)
	}
	if !registry.ReleaseTask("task-a") {
		t.Fatal("release should report true")
	}
	if _, ok := registry.TaskPin("task-a"); ok {
		t.Fatal("pin should be gone")
	}
}

func TestRegistryTaskPinLimit(t *testing.T) {
	registry, _, _ := newTestRegistry(t)
	for index := 0; index < MaxPins; index++ {
		if _, err := registry.PinTask("task-"+itoaTest(index), WindowTarget{}); err != nil {
			t.Fatalf("pin %d: %v", index, err)
		}
	}
	if _, err := registry.PinTask("overflow", WindowTarget{}); err == nil {
		t.Fatal("expected too_many_tasks")
	} else {
		var limit *TooManyTasksError
		if !errors.As(err, &limit) {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestRegistryReloadAdoptsHigherExternalRevision(t *testing.T) {
	registry, store, clock := newTestRegistry(t)
	// Build an external snapshot at revision 1.
	document := registry.Current()
	document.Revision = 1
	app := AppProfile{
		ID: "notepad", Match: Match{Exe: []string{"notepad.exe"}},
		Observe: []string{ObserveUIA}, Act: []string{ActUIAPattern},
		Version: 1, UpdatedAt: float64(clock.now().UnixMilli()), UpdatedBy: "user:local",
	}
	document.Apps = []AppProfile{app}
	snapshot := Snapshot{
		SchemaVersion: SchemaVersion,
		Document:      document,
		History: []Revision{
			{Revision: 0, Document: NewDocument(float64(clock.now().UnixMilli()), "system"), SavedAt: 1, SavedBy: "system"},
			{Revision: 1, Document: document, SavedAt: 2, SavedBy: "user:local", Note: "external"},
		},
		LastVersions: map[string]int{"default": 1, "notepad": 1},
	}
	if err := store.Write(snapshot, 0); err != nil {
		t.Fatal(err)
	}
	event, changed, err := registry.Reload()
	if err != nil {
		t.Fatal(err)
	}
	if !changed || registry.CurrentRevision() != 1 {
		t.Fatalf("reload did not adopt revision 1: changed=%v revision=%d", changed, registry.CurrentRevision())
	}
	if len(event.ChangedIDs) != 1 || event.ChangedIDs[0] != "notepad" {
		t.Fatalf("unexpected changed ids: %+v", event.ChangedIDs)
	}
	if _, ok := registry.GetApp("notepad"); !ok {
		t.Fatal("reloaded app missing")
	}
}

func TestRegistryHistoryChangedIDs(t *testing.T) {
	registry, _, clock := newTestRegistry(t)
	if _, _, _, err := registry.UpsertApp(wechatDraft(), 0, "user:local", "", false); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	if _, _, _, err := registry.UpsertApp(wechatDraft(ActDeskInput), 1, "user:local", "", false); err != nil {
		t.Fatal(err)
	}
	history := registry.History()
	if len(history) != 3 {
		t.Fatalf("history length = %d, want 3", len(history))
	}
	changed := DiffChangedIDs(history[1].Document, history[2].Document)
	if len(changed) != 1 || changed[0] != "wechat" {
		t.Fatalf("changed ids = %+v", changed)
	}
}

func itoaTest(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
