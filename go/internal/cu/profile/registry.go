package profile

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ChangeEvent describes one committed or externally reloaded revision.
type ChangeEvent struct {
	Source           string
	PreviousRevision int
	Revision         int
	ChangedBy        string
	ChangedIDs       []string
	Document         Document
	At               time.Time
}

// PinnedProfile is the immutable profile snapshot pinned to a task id.
type PinnedProfile struct {
	TaskID           string
	ProfileID        string
	Kind             string
	Version          int
	DocumentRevision int
	Tier             int
	Specificity      int
	Match            *Match
	Observe          []string
	Act              []string
	Constraints      *Constraints
	Fallback         *Fallback
	PinnedAt         time.Time
}

// MaxPins is the per-process task pin cap from the contract.
const MaxPins = 1024

// Registry owns the current document, history, high-water version marks and
// task pins. All mutations validate before becoming visible.
type Registry struct {
	mu           sync.Mutex
	store        Store
	now          func() time.Time
	historyLimit int

	document     Document
	history      []Revision
	lastVersions map[string]int
	pins         map[string]PinnedProfile
	listener     func(ChangeEvent)
}

// NewRegistry opens the store. A missing store is initialized with revision 0;
// an unreadable or invalid store fails closed.
func NewRegistry(store Store, now func() time.Time) (*Registry, error) {
	if now == nil {
		now = time.Now
	}
	registry := &Registry{
		store:        store,
		now:          now,
		historyLimit: 200,
		pins:         map[string]PinnedProfile{},
	}

	snapshot, err := store.Read()
	if err != nil {
		return nil, err
	}
	if snapshot == nil {
		nowMillis := float64(now().UnixMilli())
		document := NewDocument(nowMillis, "system")
		history := []Revision{{
			Revision: 0,
			Document: document,
			SavedAt:  nowMillis,
			SavedBy:  "system",
		}}
		initial := Snapshot{
			SchemaVersion: SchemaVersion,
			Document:      document,
			History:       history,
			LastVersions:  CollectVersions(document, history...),
		}
		if err := store.Write(initial, 0); err != nil {
			return nil, err
		}
		snapshot = &initial
	}

	registry.document = snapshot.Document.Clone()
	registry.history = registry.normalizeHistory(snapshot.History, registry.document)
	registry.lastVersions = MergeVersions(
		snapshot.LastVersions,
		CollectVersions(registry.document, registry.history...),
	)
	return registry, nil
}

// SetListener installs the commit/reload notification callback. It is invoked
// synchronously after the state and store have been updated.
func (r *Registry) SetListener(listener func(ChangeEvent)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listener = listener
}

// Current returns a deep copy of the current document.
func (r *Registry) Current() Document {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.document.Clone()
}

// CurrentRevision returns the current document revision.
func (r *Registry) CurrentRevision() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.document.Revision
}

// History returns a copy of the retained history ordered by revision.
func (r *Registry) History() []Revision {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Revision(nil), r.history...)
}

// HistoryEntry returns one retained revision.
func (r *Registry) HistoryEntry(revision int) (Revision, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, entry := range r.history {
		if entry.Revision == revision {
			return cloneRevision(entry), true
		}
	}
	return Revision{}, false
}

// ListApps returns the current application profiles.
func (r *Registry) ListApps() []AppProfile {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]AppProfile(nil), r.document.Apps...)
}

// GetApp returns one application profile.
func (r *Registry) GetApp(id string) (AppProfile, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.document.FindApp(id)
}

// Resolve selects the profile for target at the current revision.
func (r *Registry) Resolve(target WindowTarget) Resolution {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Resolve(r.document, target)
}

// Reload adopts a higher revision written by another process (for example the
// desk-cu profile CLI). Equal or lower revisions are ignored. It returns
// whether state changed.
func (r *Registry) Reload() (ChangeEvent, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	snapshot, err := r.store.Read()
	if err != nil {
		return ChangeEvent{}, false, err
	}
	if snapshot == nil || snapshot.Document.Revision <= r.document.Revision {
		return ChangeEvent{}, false, nil
	}

	previous := r.document
	next := snapshot.Document.Clone()
	history := r.normalizeHistory(snapshot.History, next)
	lastVersions := MergeVersions(r.lastVersions, snapshot.LastVersions, CollectVersions(next, history...))
	changedBy := "store"
	for _, entry := range history {
		if entry.Revision == next.Revision {
			changedBy = entry.SavedBy
			break
		}
	}

	r.document = next
	r.history = history
	r.lastVersions = lastVersions

	event := ChangeEvent{
		Source:           "reload",
		PreviousRevision: previous.Revision,
		Revision:         next.Revision,
		ChangedBy:        changedBy,
		ChangedIDs:       DiffChangedIDs(previous, next),
		Document:         next.Clone(),
		At:               r.now(),
	}
	r.emit(event)
	return event, true, nil
}

// UpsertApp creates or replaces an application profile. ensure compares
// semantic content and returns changed=false without a new revision on a no-op.
func (r *Registry) UpsertApp(draft AppProfileDraft, expectedRevision int, actor, note string, ensure bool) (AppProfile, int, bool, error) {
	if err := ValidateAppDraft(draft); err != nil {
		return AppProfile{}, 0, false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	actor, note, err := r.prepareWrite(expectedRevision, actor, note)
	if err != nil {
		return AppProfile{}, 0, false, err
	}

	next := r.document.Clone()
	existingIndex := -1
	for index, app := range next.Apps {
		if app.ID == draft.ID {
			existingIndex = index
			break
		}
	}
	var existing *AppProfile
	if existingIndex >= 0 {
		existing = &next.Apps[existingIndex]
	}
	if ensure && existing != nil && AppDraftContentEquals(draft, *existing) {
		return *existing, r.document.Revision, false, nil
	}

	versionFloor := r.lastVersions[draft.ID]
	if existing != nil && existing.Version > versionFloor {
		versionFloor = existing.Version
	}
	stored := AppProfile{
		ID:          draft.ID,
		Match:       draft.Match,
		Observe:     append([]string(nil), draft.Observe...),
		Act:         append([]string(nil), draft.Act...),
		Constraints: draft.Constraints,
		Fallback:    draft.Fallback,
		Version:     versionFloor + 1,
		UpdatedAt:   float64(r.now().UnixMilli()),
		UpdatedBy:   actor,
	}
	if existingIndex >= 0 {
		next.Apps[existingIndex] = stored
	} else {
		next.Apps = append(next.Apps, stored)
	}
	next.Revision = r.document.Revision + 1
	if err := ValidateDocument(next); err != nil {
		return AppProfile{}, 0, false, err
	}
	if err := r.commit(next, actor, note); err != nil {
		return AppProfile{}, 0, false, err
	}
	return stored, next.Revision, true, nil
}

// UpsertDefault replaces the default chain.
func (r *Registry) UpsertDefault(draft DefaultProfileDraft, expectedRevision int, actor, note string, ensure bool) (DefaultProfile, int, bool, error) {
	if err := ValidateDefaultDraft(draft); err != nil {
		return DefaultProfile{}, 0, false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	actor, note, err := r.prepareWrite(expectedRevision, actor, note)
	if err != nil {
		return DefaultProfile{}, 0, false, err
	}
	if ensure && DefaultDraftContentEquals(draft, r.document.Default) {
		return r.document.Default, r.document.Revision, false, nil
	}

	next := r.document.Clone()
	versionFloor := r.lastVersions["default"]
	if next.Default.Version > versionFloor {
		versionFloor = next.Default.Version
	}
	next.Default = DefaultProfile{
		Observe:     append([]string(nil), draft.Observe...),
		Act:         append([]string(nil), draft.Act...),
		Constraints: draft.Constraints,
		Fallback:    draft.Fallback,
		Version:     versionFloor + 1,
		UpdatedAt:   float64(r.now().UnixMilli()),
		UpdatedBy:   actor,
	}
	next.Revision = r.document.Revision + 1
	if err := ValidateDocument(next); err != nil {
		return DefaultProfile{}, 0, false, err
	}
	if err := r.commit(next, actor, note); err != nil {
		return DefaultProfile{}, 0, false, err
	}
	return next.Default, next.Revision, true, nil
}

// RemoveApp deletes an application profile. The high-water version mark stays,
// so re-creating the same id continues to increase.
func (r *Registry) RemoveApp(id string, expectedRevision int, actor, note string) (AppProfile, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	actor, note, err := r.prepareWrite(expectedRevision, actor, note)
	if err != nil {
		return AppProfile{}, 0, err
	}
	existing, ok := r.document.FindApp(id)
	if !ok {
		return AppProfile{}, 0, &ProfileNotFoundError{ID: id}
	}
	next := r.document.Clone()
	apps := make([]AppProfile, 0, len(next.Apps)-1)
	for _, app := range next.Apps {
		if app.ID != id {
			apps = append(apps, app)
		}
	}
	next.Apps = apps
	next.Revision = r.document.Revision + 1
	if err := ValidateDocument(next); err != nil {
		return AppProfile{}, 0, err
	}
	if err := r.commit(next, actor, note); err != nil {
		return AppProfile{}, 0, err
	}
	return existing, next.Revision, nil
}

// Rollback writes a historical document's content as a new revision. Versions
// continue to increase; old version numbers are never reused.
func (r *Registry) Rollback(targetRevision, expectedRevision int, actor, note string) (Document, []string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	actor, note, err := r.prepareWrite(expectedRevision, actor, note)
	if err != nil {
		return Document{}, nil, err
	}
	var target *Revision
	for index := range r.history {
		if r.history[index].Revision == targetRevision {
			copy := cloneRevision(r.history[index])
			target = &copy
			break
		}
	}
	if target == nil {
		return Document{}, nil, &RevisionNotFoundError{Revision: targetRevision}
	}

	maxVersions := MergeVersions(r.lastVersions)
	for _, entry := range r.history {
		maxVersions = MergeVersions(maxVersions, CollectVersions(entry.Document))
	}
	maxVersions = MergeVersions(maxVersions, CollectVersions(r.document))

	nowMillis := float64(r.now().UnixMilli())
	restoredDefault := target.Document.Default
	restoredDefault.Version = maxVersions["default"] + 1
	restoredDefault.UpdatedAt = nowMillis
	restoredDefault.UpdatedBy = actor
	restoredApps := make([]AppProfile, 0, len(target.Document.Apps))
	for _, app := range target.Document.Apps {
		app.Version = maxVersions[app.ID] + 1
		app.UpdatedAt = nowMillis
		app.UpdatedBy = actor
		restoredApps = append(restoredApps, app)
	}

	candidate := Document{
		SchemaVersion: SchemaVersion,
		Revision:      r.document.Revision + 1,
		Default:       restoredDefault,
		Apps:          restoredApps,
	}
	if err := ValidateDocument(candidate); err != nil {
		return Document{}, nil, err
	}
	changed := DiffChangedIDs(r.document, candidate)
	if note == "" {
		note = "rollback to revision " + strconv.Itoa(targetRevision)
	}
	if err := r.commit(candidate, actor, note); err != nil {
		return Document{}, nil, err
	}
	return candidate.Clone(), changed, nil
}

// PinTask pins the currently resolved profile to taskID. Repeated calls are
// idempotent and return the first snapshot.
func (r *Registry) PinTask(taskID string, target WindowTarget) (PinnedProfile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.pins[taskID]; ok {
		return existing, nil
	}
	if len(r.pins) >= MaxPins {
		return PinnedProfile{}, &TooManyTasksError{Limit: MaxPins}
	}
	resolution := Resolve(r.document, target)
	pinned := PinnedProfile{
		TaskID:           taskID,
		ProfileID:        resolution.ID,
		Kind:             resolution.Kind,
		Version:          resolution.Version,
		DocumentRevision: resolution.DocumentRevision,
		Tier:             resolution.Tier,
		Specificity:      resolution.Specificity,
		PinnedAt:         r.now(),
	}
	if resolution.App != nil {
		match := resolution.App.Match
		pinned.Match = &match
		pinned.Observe = append([]string(nil), resolution.App.Observe...)
		pinned.Act = append([]string(nil), resolution.App.Act...)
		pinned.Constraints = resolution.App.Constraints
		pinned.Fallback = resolution.App.Fallback
	} else if resolution.Default != nil {
		pinned.Observe = append([]string(nil), resolution.Default.Observe...)
		pinned.Act = append([]string(nil), resolution.Default.Act...)
		pinned.Constraints = resolution.Default.Constraints
		pinned.Fallback = resolution.Default.Fallback
	}
	r.pins[taskID] = pinned
	return pinned, nil
}

// TaskPin returns the pin for taskID.
func (r *Registry) TaskPin(taskID string) (PinnedProfile, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	value, ok := r.pins[taskID]
	return value, ok
}

// ReleaseTask removes a pin.
func (r *Registry) ReleaseTask(taskID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.pins[taskID]; !ok {
		return false
	}
	delete(r.pins, taskID)
	return true
}

// PinCount returns the number of active pins.
func (r *Registry) PinCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pins)
}

func (r *Registry) prepareWrite(expectedRevision int, actor, note string) (string, string, error) {
	if expectedRevision != r.document.Revision {
		return "", "", &RevisionConflictError{Expected: expectedRevision, Actual: r.document.Revision}
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return "", "", &ValidationError{Issues: []Issue{{Path: "updated_by", Message: "must be a non-empty string"}}}
	}
	note = strings.TrimSpace(note)
	return actor, note, nil
}

func (r *Registry) commit(next Document, actor, note string) error {
	previous := r.document
	entry := Revision{
		Revision: next.Revision,
		Document: next.Clone(),
		SavedAt:  float64(r.now().UnixMilli()),
		SavedBy:  actor,
		Note:     note,
	}
	history := append(append([]Revision(nil), r.history...), entry)
	if len(history) > r.historyLimit {
		history = history[len(history)-r.historyLimit:]
	}
	lastVersions := MergeVersions(
		r.lastVersions,
		CollectVersions(previous),
		CollectVersions(next, history...),
	)
	snapshot := Snapshot{
		SchemaVersion: SchemaVersion,
		Document:      next,
		History:       history,
		LastVersions:  lastVersions,
	}
	// Store.Write performs a second CAS; a failure leaves memory untouched.
	if err := r.store.Write(snapshot, previous.Revision); err != nil {
		return err
	}

	r.document = next.Clone()
	r.history = history
	r.lastVersions = lastVersions
	r.emit(ChangeEvent{
		Source:           "local",
		PreviousRevision: previous.Revision,
		Revision:         next.Revision,
		ChangedBy:        actor,
		ChangedIDs:       DiffChangedIDs(previous, next),
		Document:         next.Clone(),
		At:               r.now(),
	})
	return nil
}

func (r *Registry) emit(event ChangeEvent) {
	if r.listener != nil {
		r.listener(event)
	}
}

func (r *Registry) normalizeHistory(history []Revision, document Document) []Revision {
	byRevision := map[int]Revision{}
	for _, entry := range history {
		if entry.Revision <= document.Revision {
			byRevision[entry.Revision] = cloneRevision(entry)
		}
	}
	if _, ok := byRevision[document.Revision]; !ok {
		byRevision[document.Revision] = Revision{
			Revision: document.Revision,
			Document: document.Clone(),
			SavedAt:  float64(r.now().UnixMilli()),
			SavedBy:  "store",
		}
	}
	revisions := make([]int, 0, len(byRevision))
	for revision := range byRevision {
		revisions = append(revisions, revision)
	}
	sort.Ints(revisions)
	ordered := make([]Revision, 0, len(revisions))
	for _, revision := range revisions {
		ordered = append(ordered, byRevision[revision])
	}
	if len(ordered) > r.historyLimit {
		ordered = ordered[len(ordered)-r.historyLimit:]
	}
	return ordered
}

func cloneRevision(entry Revision) Revision {
	entry.Document = entry.Document.Clone()
	return entry
}
