// Package uia implements the Windows UI Automation semantic provider. The
// observation path is read-only: it never invokes UIA patterns, never subscribes
// to UIA events, never probes the desktop root and never scans applications
// whose Profile did not explicitly enable "uia". The optional ActionSource write
// path (task 4.3) executes Patterns only when the pinned Profile act chain
// explicitly contains "uia_pattern" and never injects keyboard/mouse input.
//
// Observation is gated by the matched App Capability Profile: nothing in this
// package touches COM until Provider.Observe or Provider.Execute is called, and
// the service only calls them when the Profile enables the matching capability.
package uia

import (
	"context"
	"errors"
	"time"
)

// Errors returned by the provider. The service treats observation failures as
// "semantic unavailable" and keeps the pixel frame.
var (
	ErrUnavailable     = errors.New("uia: UI Automation is unavailable")
	ErrNotSupported    = errors.New("uia: UI Automation is not supported on this platform")
	ErrNoTarget        = errors.New("uia: the target window is not accessible")
	ErrAccessDenied    = errors.New("uia: access to the target window is denied")
	ErrTimeout         = errors.New("uia: observation timed out")
	ErrProtocol        = errors.New("uia: UI Automation call failed")
	ErrPayloadTooLarge = errors.New("uia: payload exceeds the configured limit")
)

// Defaults document the operational contract for the UIA observer.
const (
	// DefaultMaxNodes matches options.max_nodes in docs/cu-contract.md.
	DefaultMaxNodes = 1000
	// MaxNodesLimit matches the contract's hard cap.
	MaxNodesLimit = 5000
	// DefaultMaxResponseBytes matches the 8 MiB semantic payload budget.
	DefaultMaxResponseBytes = 8 << 20
	// DefaultObserveTimeout bounds the whole observation.
	DefaultObserveTimeout = 5 * time.Second
	// DefaultActionTimeout bounds one UIA Pattern action. The service's act
	// timeout still governs the whole request; this keeps a single COM pattern
	// call from hanging the shared single-flight gate indefinitely.
	DefaultActionTimeout = 5 * time.Second
	// maxTextChars bounds one name/value/automation id/class field.
	maxTextChars = 512
	// maxDepth bounds tree depth even when the node budget is not exhausted.
	maxDepth = 64
	// maxGenerationChildren bounds the direct children used for the generation
	// signature so a generation re-check never walks the whole tree.
	maxGenerationChildren = 32
)

// Config controls payload bounds, timeouts and the tree source. Source is only
// set by tests; production uses the platform source.
type Config struct {
	// MaxNodes is the default semantic node budget (1..5000).
	MaxNodes int
	// MaxResponseBytes bounds one semantic snapshot payload.
	MaxResponseBytes int64
	// ObserveTimeout bounds the whole Observe call.
	ObserveTimeout time.Duration
	// Source injects a fake tree source for unit/integration tests. When nil,
	// the platform source is used (Windows COM on Windows, unsupported
	// elsewhere).
	Source TreeSource
	// ActionSource injects a fake Pattern action executor for tests. When nil,
	// the platform source is used if it also implements ActionSource (the
	// Windows COM source does). Observation never requires this.
	ActionSource ActionSource
	// ActionTimeout bounds one Pattern action.
	ActionTimeout time.Duration
}

// Request identifies the target window and the capture rectangle used to
// normalize element bounds. A zero capture rectangle disables bounds.
type Request struct {
	SnapshotID string
	// RefNamespace overrides the snapshot-scoped ref prefix. The service sets
	// it when several semantic providers contribute to one snapshot so refs
	// from different providers cannot collide. When empty the ref prefix is
	// derived from SnapshotID (the single-provider behavior).
	RefNamespace string
	// WindowID is the target top-level HWND. UIA is attached to this handle
	// only; the provider never asks for the desktop root element.
	WindowID uint64
	Exe      string
	Title    string
	MaxNodes int
	// CaptureX/Y/W/H is the physical capture rectangle (already clipped to the
	// virtual desktop) used to normalize element bounds.
	CaptureX int
	CaptureY int
	CaptureW int
	CaptureH int
}

// Handle is the stable identity of one observed window. It lets the service
// re-check the generation without a full traversal.
type Handle struct {
	WindowID   uint64 `json:"window_id"`
	Generation string `json:"generation"`
}

// Snapshot is the contract's optional `semantic` payload for a UIA window.
type Snapshot struct {
	Provider      string    `json:"provider"`
	SnapshotID    string    `json:"snapshot_id,omitempty"`
	Complete      bool      `json:"complete"`
	Truncated     bool      `json:"truncated"`
	NodesObserved int       `json:"nodes_observed"`
	Generation    string    `json:"generation"`
	Root          *RootNode `json:"root,omitempty"`
	Elements      []Element `json:"elements"`
	Focus         *Focus    `json:"focus,omitempty"`
	Limitations   []string  `json:"limitations,omitempty"`
	Handle        *Handle   `json:"-"`
	// RefPrefix is the snapshot-scoped prefix every ref carries. It lets the
	// service reject a ref minted by another snapshot with 410 stale_snapshot.
	RefPrefix string `json:"-"`
	// SizeBytes is the marshaled semantic size used by the aggregate memory
	// budget. It is never serialized.
	SizeBytes int64 `json:"-"`
}

// RootNode is the UIA root (usually the target window element).
type RootNode struct {
	Ref  string `json:"ref"`
	Role string `json:"role"`
	Name string `json:"name,omitempty"`
}

// Element is one semantic UIA element with a stable snapshot-scoped ref.
type Element struct {
	Ref          string   `json:"ref"`
	Role         string   `json:"role"`
	Name         string   `json:"name,omitempty"`
	Value        *string  `json:"value"`
	AutomationID string   `json:"automation_id,omitempty"`
	ClassName    string   `json:"class_name,omitempty"`
	Depth        int      `json:"depth,omitempty"`
	Bounds       *Bounds  `json:"bounds,omitempty"`
	States       []string `json:"states,omitempty"`
	Actions      []string `json:"actions,omitempty"`
}

// Bounds is a normalized_0_1 rectangle relative to capture_bounds.
type Bounds struct {
	Space string  `json:"space"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
}

// Focus identifies the focused element and its bounds, if it is visible.
type Focus struct {
	Ref    string  `json:"ref"`
	Bounds *Bounds `json:"bounds,omitempty"`
}

// Rect is a physical-pixel rectangle in virtual-desktop coordinates.
type Rect struct {
	X int
	Y int
	W int
	H int
}

// Empty reports whether the rectangle has no area.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// Node is one element produced by a TreeSource. Bounds are physical pixels in
// virtual-desktop coordinates; the provider normalizes them against the
// capture rectangle. States are source-level lower-case tokens; the provider
// adds "sensitive" and "offscreen" guarantees.
type Node struct {
	Role         string
	Name         string
	Value        *string
	AutomationID string
	ClassName    string
	Bounds       *Rect
	States       []string
	Actions      []string
	Sensitive    bool
	Depth        int
}

// Tree is the raw bounded result of one tree traversal.
type Tree struct {
	Root       Node
	Nodes      []Node
	Generation string
	// Truncated is true when a node/depth/time budget stopped traversal.
	Truncated bool
	// Errors counts elements whose properties could not be read.
	Errors int
}

// TreeSource is the injectable UIA tree reader. The Windows implementation
// uses COM on a dedicated MTA thread; tests inject fakes so no real desktop is
// touched.
type TreeSource interface {
	Available() bool
	Observe(ctx context.Context, req Request) (*Tree, error)
	Generation(ctx context.Context, handle Handle) (string, error)
}

// ActionIdentity is the element identity recorded in the snapshot. The action
// backend re-traverses the live tree, picks the recorded DFS ordinal and
// verifies this identity before touching a Pattern. A mismatch is a missing
// element, never a reason to guess another one.
type ActionIdentity struct {
	Role         string
	Name         string
	AutomationID string
	ClassName    string
	Sensitive    bool
}

// ActionRequest is one UIA Pattern action on a snapshot ref.
type ActionRequest struct {
	// WindowID is the target top-level HWND.
	WindowID uint64
	// Ref is the snapshot-scoped ref, for diagnostics only.
	Ref string
	// Index is the zero-based DFS ordinal among non-root elements. Observation
	// assigns refs in the same order, so eN maps to Index N-1.
	Index int
	// Action is the contract action type: click, invoke, set_value or scroll.
	Action string
	// Pattern is the optional invoke pattern (invoke/select/toggle/
	// expand_collapse/scroll_into_view/set_value).
	Pattern string
	// Text is the set_value payload. It is never echoed in results or logs.
	Text      string
	Direction string
	Amount    int
	Expected  ActionIdentity
}

// ActionResult reports what the Pattern backend did. Injected is true once a
// Pattern method has been invoked (even if it returned an error), so the
// service never falls back after a possible side effect.
type ActionResult struct {
	Backend   string
	Pattern   string
	Injected  bool
	Sensitive bool
	Detail    map[string]any
}

// ActionSource is the optional write path of the UIA provider. It is separate
// from TreeSource so observation can be implemented/tested without a write
// surface. Non-Windows platforms do not implement it.
type ActionSource interface {
	ActionsAvailable() bool
	Execute(ctx context.Context, req ActionRequest) (*ActionResult, error)
}

// unsupportedSource is returned on non-Windows platforms.
type unsupportedSource struct{}

func (unsupportedSource) Available() bool { return false }

func (unsupportedSource) Observe(context.Context, Request) (*Tree, error) {
	return nil, ErrNotSupported
}

func (unsupportedSource) Generation(context.Context, Handle) (string, error) {
	return "", ErrNotSupported
}
