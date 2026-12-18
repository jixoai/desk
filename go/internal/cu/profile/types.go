// Package profile implements the App Capability Profile schema, matching,
// versioning and task pinning for the Desk CU service.
//
// The schema is a Go port of packages/shared/src/cu-profile.ts: field names are
// camelCase, the document is versioned by a monotonically increasing revision,
// and every write is validated before it can become visible. Provider probing
// never happens here; "default must not enable UIA" is enforced by validation.
package profile

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const SchemaVersion = 1

// Observe providers.
const (
	ObservePixel = "pixel"
	ObserveCDP   = "cdp"
	ObserveUIA   = "uia"
)

// Action backends.
const (
	ActDeskInput  = "desk_input"
	ActDeskMacro  = "desk_macro"
	ActUIAPattern = "uia_pattern"
	ActCDP        = "cdp"
)

// Action error categories used by fallback.on.
var ActionErrors = []string{
	"element_missing",
	"uia_blocked",
	"cdp_unavailable",
	"input_denied",
	"verification_failed",
	"timeout",
	"unsupported",
	"user_takeover",
	"cancelled",
}

var ObserveProviders = []string{ObservePixel, ObserveCDP, ObserveUIA}
var ActionBackends = []string{ActDeskInput, ActDeskMacro, ActUIAPattern, ActCDP}

var defaultObserveChain = []string{ObservePixel}
var defaultActChain = []string{ActDeskInput, ActDeskMacro}

// DefaultObserveChain returns a copy of the fixed default observe chain.
func DefaultObserveChain() []string { return append([]string(nil), defaultObserveChain...) }

// DefaultActChain returns a copy of the fixed default act chain.
func DefaultActChain() []string { return append([]string(nil), defaultActChain...) }

// Constraints are runtime flags declared by a profile.
type Constraints struct {
	ForegroundOnly   *bool `json:"foregroundOnly,omitempty"`
	MaskWindow       *bool `json:"maskWindow,omitempty"`
	PauseOnUserInput *bool `json:"pauseOnUserInput,omitempty"`
}

// Fallback declares which error categories may switch chains.
type Fallback struct {
	On      []string `json:"on,omitempty"`
	Observe []string `json:"observe,omitempty"`
	Act     []string `json:"act,omitempty"`
}

// Match selects a window/process. A present group must match; multiple values
// inside a group are OR. exe and process are aliases for process identity.
type Match struct {
	Exe         []string `json:"exe,omitempty"`
	Process     []string `json:"process,omitempty"`
	WindowClass []string `json:"windowClass,omitempty"`
	WindowTitle []string `json:"windowTitle,omitempty"`
	URL         []string `json:"url,omitempty"`
	Domain      []string `json:"domain,omitempty"`
}

// AppProfileDraft is a client-supplied application profile.
type AppProfileDraft struct {
	ID          string       `json:"id"`
	Match       Match        `json:"match"`
	Observe     []string     `json:"observe"`
	Act         []string     `json:"act"`
	Constraints *Constraints `json:"constraints,omitempty"`
	Fallback    *Fallback    `json:"fallback,omitempty"`
}

// AppProfile is a stored application profile.
type AppProfile struct {
	ID          string       `json:"id"`
	Match       Match        `json:"match"`
	Observe     []string     `json:"observe"`
	Act         []string     `json:"act"`
	Constraints *Constraints `json:"constraints,omitempty"`
	Fallback    *Fallback    `json:"fallback,omitempty"`
	Version     int          `json:"version"`
	UpdatedAt   float64      `json:"updatedAt"`
	UpdatedBy   string       `json:"updatedBy"`
}

// DefaultProfileDraft is the client-supplied default chain. It has no id/match.
type DefaultProfileDraft struct {
	Observe     []string     `json:"observe"`
	Act         []string     `json:"act"`
	Constraints *Constraints `json:"constraints,omitempty"`
	Fallback    *Fallback    `json:"fallback,omitempty"`
}

// DefaultProfile is the stored default chain.
type DefaultProfile struct {
	Observe     []string     `json:"observe"`
	Act         []string     `json:"act"`
	Constraints *Constraints `json:"constraints,omitempty"`
	Fallback    *Fallback    `json:"fallback,omitempty"`
	Version     int          `json:"version"`
	UpdatedAt   float64      `json:"updatedAt"`
	UpdatedBy   string       `json:"updatedBy"`
}

// Document is the current profile document.
type Document struct {
	SchemaVersion int            `json:"schemaVersion"`
	Revision      int            `json:"revision"`
	Default       DefaultProfile `json:"default"`
	Apps          []AppProfile   `json:"apps"`
}

// Revision is one persisted historical document.
type Revision struct {
	Revision int      `json:"revision"`
	Document Document `json:"document"`
	SavedAt  float64  `json:"savedAt"`
	SavedBy  string   `json:"savedBy"`
	Note     string   `json:"note,omitempty"`
}

// Snapshot is the on-disk profile store.
type Snapshot struct {
	SchemaVersion int            `json:"schemaVersion"`
	Document      Document       `json:"document"`
	History       []Revision     `json:"history"`
	LastVersions  map[string]int `json:"lastVersions"`
}

// Issue is one schema validation problem with a precise JSON path.
type Issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// ValidationError carries every issue found in one pass.
type ValidationError struct {
	Issues []Issue
}

func (e *ValidationError) Error() string {
	lines := make([]string, 0, len(e.Issues))
	for _, issue := range e.Issues {
		lines = append(lines, issue.Path+": "+issue.Message)
	}
	return "profile validation failed: " + strings.Join(lines, "; ")
}

// RevisionConflictError means the expected document revision is stale.
type RevisionConflictError struct {
	Expected int
	Actual   int
}

func (e *RevisionConflictError) Error() string {
	return fmt.Sprintf("profile revision conflict: expected %d, actual %d", e.Expected, e.Actual)
}

// ProfileNotFoundError is a missing profile id.
type ProfileNotFoundError struct{ ID string }

func (e *ProfileNotFoundError) Error() string { return "profile not found: " + e.ID }

// RevisionNotFoundError is a rollback target outside the retained history.
type RevisionNotFoundError struct{ Revision int }

func (e *RevisionNotFoundError) Error() string {
	return fmt.Sprintf("profile revision not found: %d", e.Revision)
}

// TooManyTasksError is returned when the process pin table is full.
type TooManyTasksError struct{ Limit int }

func (e *TooManyTasksError) Error() string {
	return fmt.Sprintf("too many active task pins (limit %d)", e.Limit)
}

// NewDocument returns the initial document with revision 0.
func NewDocument(nowMillis float64, updatedBy string) Document {
	return Document{
		SchemaVersion: SchemaVersion,
		Revision:      0,
		Default: DefaultProfile{
			Observe:   DefaultObserveChain(),
			Act:       DefaultActChain(),
			Version:   1,
			UpdatedAt: nowMillis,
			UpdatedBy: updatedBy,
		},
		Apps: []AppProfile{},
	}
}

// Clone returns a deep copy.
func (d Document) Clone() Document {
	encoded, _ := json.Marshal(d)
	var copy Document
	_ = json.Unmarshal(encoded, &copy)
	if copy.Apps == nil {
		copy.Apps = []AppProfile{}
	}
	return copy
}

// Clone returns a deep copy.
func (s Snapshot) Clone() Snapshot {
	encoded, _ := json.Marshal(s)
	var copy Snapshot
	_ = json.Unmarshal(encoded, &copy)
	if copy.History == nil {
		copy.History = []Revision{}
	}
	if copy.LastVersions == nil {
		copy.LastVersions = map[string]int{}
	}
	return copy
}

// FindApp returns the app profile with id.
func (d Document) FindApp(id string) (AppProfile, bool) {
	for _, app := range d.Apps {
		if app.ID == id {
			return app, true
		}
	}
	return AppProfile{}, false
}

// AppIDs returns ids in document order.
func (d Document) AppIDs() []string {
	ids := make([]string, 0, len(d.Apps))
	for _, app := range d.Apps {
		ids = append(ids, app.ID)
	}
	return ids
}

// CollectVersions returns the highest allocated version per profile id.
func CollectVersions(document Document, history ...Revision) map[string]int {
	versions := map[string]int{}
	record := func(doc Document) {
		if doc.Default.Version > versions["default"] {
			versions["default"] = doc.Default.Version
		}
		for _, app := range doc.Apps {
			if app.Version > versions[app.ID] {
				versions[app.ID] = app.Version
			}
		}
	}
	record(document)
	for _, entry := range history {
		record(entry.Document)
	}
	return versions
}

// MergeVersions returns the element-wise maximum of the inputs.
func MergeVersions(maps ...map[string]int) map[string]int {
	merged := map[string]int{}
	for _, current := range maps {
		for id, version := range current {
			if version > merged[id] {
				merged[id] = version
			}
		}
	}
	return merged
}

// DiffChangedIDs compares two documents by version and semantic content.
func DiffChangedIDs(previous, next Document) []string {
	before := profileStates(previous)
	after := profileStates(next)
	seen := map[string]bool{}
	for id := range before {
		seen[id] = true
	}
	for id := range after {
		seen[id] = true
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	changed := make([]string, 0, len(ids))
	for _, id := range ids {
		oldState, hasOld := before[id]
		newState, hasNew := after[id]
		if !hasOld || !hasNew || oldState.version != newState.version || oldState.content != newState.content {
			changed = append(changed, id)
		}
	}
	return changed
}

type profileState struct {
	version int
	content string
}

func profileStates(document Document) map[string]profileState {
	states := map[string]profileState{
		"default": {version: document.Default.Version, content: defaultContentKey(document.Default)},
	}
	for _, app := range document.Apps {
		states[app.ID] = profileState{version: app.Version, content: appContentKey(app)}
	}
	return states
}

type contentState struct {
	Match       []any    `json:"match"`
	Observe     []string `json:"observe"`
	Act         []string `json:"act"`
	Constraints []any    `json:"constraints"`
	Fallback    []any    `json:"fallback"`
}

func sortedCopy(values []string) []any {
	if values == nil {
		return nil
	}
	copied := append([]string(nil), values...)
	sort.Strings(copied)
	out := make([]any, len(copied))
	for index, value := range copied {
		out[index] = value
	}
	return out
}

func stringsToAny(values []string) []any {
	if values == nil {
		return nil
	}
	out := make([]any, len(values))
	for index, value := range values {
		out[index] = value
	}
	return out
}

func boolOrNil(value *bool) any {
	if value == nil {
		return nil
	}
	return *value
}

func constraintsKey(constraints *Constraints) []any {
	if constraints == nil {
		return nil
	}
	return []any{
		boolOrNil(constraints.ForegroundOnly),
		boolOrNil(constraints.MaskWindow),
		boolOrNil(constraints.PauseOnUserInput),
	}
}

func fallbackKey(fallback *Fallback) []any {
	if fallback == nil {
		return nil
	}
	return []any{
		sortedCopy(fallback.On),
		stringsToAny(fallback.Observe),
		stringsToAny(fallback.Act),
	}
}

func matchKey(match Match) []any {
	return []any{
		sortedCopy(match.Exe),
		sortedCopy(match.Process),
		sortedCopy(match.WindowClass),
		sortedCopy(match.WindowTitle),
		sortedCopy(match.URL),
		sortedCopy(match.Domain),
	}
}

func appContentKey(app AppProfile) string {
	state := contentState{
		Match:       matchKey(app.Match),
		Observe:     app.Observe,
		Act:         app.Act,
		Constraints: constraintsKey(app.Constraints),
		Fallback:    fallbackKey(app.Fallback),
	}
	encoded, _ := json.Marshal(state)
	return string(encoded)
}

func defaultContentKey(def DefaultProfile) string {
	state := contentState{
		Match:       nil,
		Observe:     def.Observe,
		Act:         def.Act,
		Constraints: constraintsKey(def.Constraints),
		Fallback:    fallbackKey(def.Fallback),
	}
	encoded, _ := json.Marshal(state)
	return string(encoded)
}

// AppDraftContentEquals reports whether the draft has the same semantic
// content as the stored app profile (ignoring version/updatedAt/updatedBy).
func AppDraftContentEquals(draft AppProfileDraft, stored AppProfile) bool {
	candidate := AppProfile{
		ID:          draft.ID,
		Match:       draft.Match,
		Observe:     draft.Observe,
		Act:         draft.Act,
		Constraints: draft.Constraints,
		Fallback:    draft.Fallback,
	}
	return appContentKey(candidate) == appContentKey(stored)
}

// DefaultDraftContentEquals reports whether the draft has the same semantic
// content as the stored default profile.
func DefaultDraftContentEquals(draft DefaultProfileDraft, stored DefaultProfile) bool {
	candidate := DefaultProfile{
		Observe:     draft.Observe,
		Act:         draft.Act,
		Constraints: draft.Constraints,
		Fallback:    draft.Fallback,
	}
	return defaultContentKey(candidate) == defaultContentKey(stored)
}
