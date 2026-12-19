// Package cdp implements the Chrome DevTools Protocol semantic provider. The
// observation path is read-only; the optional action path (task 4.3) performs a
// structured DOM subset on snapshot refs. Neither path injects coordinates,
// captures screenshots, calls a model, or probes UIA/OCR.
package cdp

import "time"

// Defaults document the operational contract for the CDP observer.
const (
	// DefaultDiscoveryPorts are the conventional Chrome/Edge debugging ports.
	// They are only dialed when a Profile explicitly enables the cdp observer.
	DefaultDiscoveryPorts = 9222
	// DefaultMaxNodes matches options.max_nodes in docs/cu-contract.md.
	DefaultMaxNodes = 1000
	// MaxNodesLimit matches the contract's hard cap.
	MaxNodesLimit = 5000
	// DefaultMaxResponseBytes matches the 8 MiB response budget.
	DefaultMaxResponseBytes = 8 << 20
	// DefaultHTTPTimeout bounds /json/version and /json/list calls.
	DefaultHTTPTimeout = 2 * time.Second
	// DefaultCommandTimeout bounds one WebSocket command.
	DefaultCommandTimeout = 3 * time.Second
	// DefaultObserveTimeout bounds the whole observation.
	DefaultObserveTimeout = 5 * time.Second
	// defaultMaxFrames bounds frame-tree traversal work.
	defaultMaxFrames = 50
	// maxTextChars bounds one name/value/url field.
	maxTextChars = 512
)

// Config controls endpoint discovery and payload bounds.
type Config struct {
	// Endpoint is an explicit loopback debugging endpoint such as
	// http://127.0.0.1:9222. When empty, Ports is probed.
	Endpoint string
	// Ports lists loopback ports to probe when Endpoint is empty. Defaults to
	// 9222 and 9223.
	Ports []int
	// DisableDiscovery disables the port probe entirely, so an empty Endpoint
	// means "CDP is unavailable" rather than "scan the conventional ports".
	DisableDiscovery bool
	// MaxNodes is the default semantic node budget (1..5000).
	MaxNodes int
	// MaxResponseBytes bounds HTTP bodies and WebSocket messages.
	MaxResponseBytes int64
	// HTTPTimeout bounds one HTTP discovery/list call.
	HTTPTimeout time.Duration
	// CommandTimeout bounds one WebSocket command.
	CommandTimeout time.Duration
	// ObserveTimeout bounds the whole Observe call.
	ObserveTimeout time.Duration
}

// Request identifies the browser window whose active tab should be observed.
// Empty hints are valid; the provider then selects the first page target.
type Request struct {
	SnapshotID string
	// RefNamespace overrides the snapshot-scoped ref prefix. The service sets
	// it when several semantic providers contribute to one snapshot so refs
	// from different providers cannot collide. When empty the ref prefix is
	// derived from SnapshotID (the single-provider behavior).
	RefNamespace string
	Exe          string
	Title        string
	URL          string
	Domain       string
	MaxNodes     int
	// CaptureX/Y/W/H is the physical capture rectangle used to normalize
	// element bounds. A zero rectangle disables element bounds (they are
	// omitted) but keeps the rest of the semantic snapshot.
	CaptureX int
	CaptureY int
	CaptureW int
	CaptureH int
}

// Handle is the stable identity of one observed page target. It lets the
// service re-check the generation without re-running discovery.
type Handle struct {
	Endpoint     string `json:"endpoint"`
	TargetID     string `json:"target_id"`
	WebSocketURL string `json:"web_socket_url"`
	Generation   string `json:"generation"`
}

// Snapshot is the contract's optional `semantic` payload for a CDP browser.
type Snapshot struct {
	Provider      string    `json:"provider"`
	SnapshotID    string    `json:"snapshot_id,omitempty"`
	Complete      bool      `json:"complete"`
	Truncated     bool      `json:"truncated"`
	NodesObserved int       `json:"nodes_observed"`
	Generation    string    `json:"generation"`
	Root          *RootNode `json:"root,omitempty"`
	Elements      []Element `json:"elements"`
	Tabs          []Tab     `json:"tabs,omitempty"`
	Frames        []Frame   `json:"frames,omitempty"`
	Scroll        *Scroll   `json:"scroll,omitempty"`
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

// RootNode is the document root of a semantic snapshot.
type RootNode struct {
	Ref  string `json:"ref"`
	Role string `json:"role"`
	Name string `json:"name"`
}

// Element is one semantic DOM node with a stable snapshot-scoped ref.
type Element struct {
	Ref     string         `json:"ref"`
	FrameID string         `json:"frame_id,omitempty"`
	Role    string         `json:"role"`
	Name    string         `json:"name,omitempty"`
	Value   *string        `json:"value"`
	Bounds  *Bounds        `json:"bounds,omitempty"`
	States  []string       `json:"states,omitempty"`
	Actions []string       `json:"actions,omitempty"`
	Scroll  *ElementScroll `json:"scroll,omitempty"`
	// Ordinal is the provider-internal zero-based index of this element in the
	// frame's visible DOM walk. It is preserved even when an earlier element is
	// dropped from the snapshot (for example because bounds normalization
	// failed), so an action never targets a shifted element. It is never
	// serialized.
	Ordinal int `json:"-"`
}

// Bounds is a normalized_0_1 rectangle relative to capture_bounds.
type Bounds struct {
	Space string  `json:"space"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
}

// ElementScroll reports a scrollable element's own scroll position.
type ElementScroll struct {
	X            float64 `json:"x"`
	Y            float64 `json:"y"`
	ClientWidth  float64 `json:"client_width"`
	ClientHeight float64 `json:"client_height"`
	ScrollWidth  float64 `json:"scroll_width"`
	ScrollHeight float64 `json:"scroll_height"`
}

// Scroll reports one frame's document scroll position and viewport metrics.
type Scroll struct {
	FrameID        string  `json:"frame_id,omitempty"`
	X              float64 `json:"x"`
	Y              float64 `json:"y"`
	ViewportWidth  float64 `json:"viewport_width"`
	ViewportHeight float64 `json:"viewport_height"`
	DocumentWidth  float64 `json:"document_width"`
	DocumentHeight float64 `json:"document_height"`
}

// Focus identifies the focused element and its bounds, if it is visible.
type Focus struct {
	Ref     string  `json:"ref,omitempty"`
	FrameID string  `json:"frame_id,omitempty"`
	Bounds  *Bounds `json:"bounds,omitempty"`
}

// Tab is one page target returned by /json/list.
type Tab struct {
	TargetID string `json:"target_id"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Type     string `json:"type"`
	// Active is best-effort: true only when the page reported
	// document.visibilityState="visible" (and preferably focus) during this
	// observation. It is not a self-assigned "the observer picked this tab".
	Active       bool   `json:"active"`
	WebSocketURL string `json:"-"`
}

// Frame is one frame in the page's frame tree.
type Frame struct {
	FrameID  string `json:"frame_id"`
	ParentID string `json:"parent_frame_id,omitempty"`
	URL      string `json:"url"`
	Name     string `json:"name,omitempty"`
	LoaderID string `json:"loader_id,omitempty"`
	Main     bool   `json:"main"`
	Observed bool   `json:"observed"`
	// CoordinateSpace is "capture" for the main frame and "frame_local" for
	// nested frames, whose elements intentionally omit global bounds until the
	// iframe offset is verified on real Chrome/Edge (task 5.1).
	CoordinateSpace string  `json:"coordinate_space,omitempty"`
	Error           string  `json:"error,omitempty"`
	Scroll          *Scroll `json:"scroll,omitempty"`
}

// ActionIdentity is the element identity recorded in the snapshot. The DOM
// action script re-walks the same document order, verifies role/name and then
// acts. A mismatch fails closed instead of clicking a different element.
type ActionIdentity struct {
	Role      string
	Name      string
	Sensitive bool
}

// ActionRequest is one structured DOM action on a snapshot ref. It never asks
// for screenshots or coordinates; the element is resolved in its own frame.
type ActionRequest struct {
	Handle Handle
	// FrameID is the frame that minted the ref.
	FrameID string
	// Ref is the snapshot-scoped ref, for diagnostics only.
	Ref string
	// Ordinal is the zero-based element ordinal within FrameID, matching the
	// observation order (visible elements, shadow roots included).
	Ordinal int
	// Action is the contract action type: click, invoke, set_value or scroll.
	Action string
	// Pattern is the optional invoke pattern.
	Pattern   string
	Text      string
	Direction string
	Amount    int
	Expected  ActionIdentity
}

// ActionResult reports what the DOM action did. Injected is true once the
// script started the action.
type ActionResult struct {
	Backend   string
	Pattern   string
	Injected  bool
	Sensitive bool
	Detail    map[string]any
}
