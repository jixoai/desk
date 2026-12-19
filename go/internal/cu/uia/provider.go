package uia

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// defaultLimitations documents what a UIA snapshot cannot cover. They are part
// of every successful snapshot so consumers do not mistake UIA semantics for
// whole-desktop truth.
var defaultLimitations = []string{
	"secure_desktop",
	"elevated_apps",
	"custom_drawn",
	"offscreen_bounds",
	"password_values_masked",
}

// Provider is the UIA observer and optional Pattern action executor. It is
// lazy: constructing it never touches COM. Observe is called only for Profiles
// whose observe chain contains "uia"; Execute is called only when the pinned
// act chain contains "uia_pattern".
type Provider struct {
	cfg     Config
	source  TreeSource
	actions ActionSource
	// gate serializes UIA/COM calls. A provider that never returns must not
	// accumulate an unbounded number of hung observation goroutines; later
	// calls fail closed at their own timeout while one call is in flight.
	gate chan struct{}
}

// New validates the configuration and resolves the platform tree source.
// Invalid configuration fails closed at startup.
func New(cfg Config) (*Provider, error) {
	if cfg.MaxNodes == 0 {
		cfg.MaxNodes = DefaultMaxNodes
	}
	if cfg.MaxNodes < 1 || cfg.MaxNodes > MaxNodesLimit {
		return nil, fmt.Errorf("uia: max nodes must be between 1 and %d", MaxNodesLimit)
	}
	if cfg.MaxResponseBytes == 0 {
		cfg.MaxResponseBytes = DefaultMaxResponseBytes
	}
	if cfg.MaxResponseBytes < 64<<10 {
		return nil, errors.New("uia: max response bytes must be at least 64 KiB")
	}
	if cfg.ObserveTimeout <= 0 {
		cfg.ObserveTimeout = DefaultObserveTimeout
	}
	if cfg.ActionTimeout <= 0 {
		cfg.ActionTimeout = DefaultActionTimeout
	}
	source := cfg.Source
	if source == nil {
		source = newPlatformSource()
	}
	actions := cfg.ActionSource
	if actions == nil {
		if candidate, ok := source.(ActionSource); ok {
			actions = candidate
		}
	}
	return &Provider{cfg: cfg, source: source, actions: actions, gate: make(chan struct{}, 1)}, nil
}

// Available reports whether a tree source is available. It never touches COM
// or probes any application.
func (p *Provider) Available() bool {
	if p == nil || p.source == nil {
		return false
	}
	return p.source.Available()
}

// ActionsAvailable reports whether this platform/provider can execute Pattern
// actions. It is a static capability check and never touches COM.
func (p *Provider) ActionsAvailable() bool {
	if p == nil || p.actions == nil {
		return false
	}
	return p.actions.ActionsAvailable()
}

// Execute runs one UIA Pattern action on a snapshot ref. It serializes with
// observation through the same single-flight gate, enforces the provider's
// own timeout and returns typed errors. It never injects coordinates or
// keyboard/mouse input.
func (p *Provider) Execute(ctx context.Context, req ActionRequest) (*ActionResult, error) {
	if !p.ActionsAvailable() {
		return nil, ErrNotSupported
	}
	if req.WindowID == 0 {
		return nil, ErrNoTarget
	}
	if req.Index < 0 {
		return nil, ErrNoTarget
	}
	actionCtx, cancel := context.WithTimeout(ctx, p.cfg.ActionTimeout)
	defer cancel()
	return p.runAction(actionCtx, req)
}

func (p *Provider) runAction(ctx context.Context, req ActionRequest) (*ActionResult, error) {
	if err := p.acquire(ctx); err != nil {
		return nil, err
	}
	done := make(chan actionResult, 1)
	go func() {
		defer p.release()
		result, err := p.actions.Execute(ctx, req)
		done <- actionResult{result: result, err: err}
	}()
	select {
	case <-ctx.Done():
		// A blocked COM call cannot be interrupted. The service treats a UIA
		// action timeout as uncertain because a Pattern method may already have
		// run; it must not retry or fall back.
		return nil, fmt.Errorf("%w: %v", ErrTimeout, ctx.Err())
	case result := <-done:
		return result.result, result.err
	}
}

type actionResult struct {
	result *ActionResult
	err    error
}

// Observe returns a semantic UIA snapshot for the requested window. Any
// failure is returned to the caller; the service keeps the pixel frame and
// reports semantic=null.
func (p *Provider) Observe(ctx context.Context, req Request) (*Snapshot, error) {
	if !p.Available() {
		return nil, ErrUnavailable
	}
	if req.WindowID == 0 {
		return nil, ErrNoTarget
	}
	maxNodes := req.MaxNodes
	if maxNodes <= 0 {
		maxNodes = p.cfg.MaxNodes
	}
	if maxNodes > MaxNodesLimit {
		maxNodes = MaxNodesLimit
	}
	if maxNodes < 1 {
		maxNodes = 1
	}
	req.MaxNodes = maxNodes

	observeCtx, cancel := context.WithTimeout(ctx, p.cfg.ObserveTimeout)
	defer cancel()
	tree, err := p.readTree(observeCtx, req)
	if err != nil {
		return nil, normalizeError(err)
	}
	if tree == nil {
		return nil, fmt.Errorf("%w: the tree source returned no tree", ErrProtocol)
	}

	refNamespace := req.RefNamespace
	if refNamespace == "" {
		refNamespace = req.SnapshotID
	}
	refPrefix := ""
	if refNamespace != "" {
		refPrefix = refNamespace + ":"
	}
	snapshot := &Snapshot{
		Provider:    "uia",
		SnapshotID:  req.SnapshotID,
		Complete:    !tree.Truncated && tree.Errors == 0,
		Truncated:   tree.Truncated,
		Generation:  tree.Generation,
		Elements:    []Element{},
		Limitations: append([]string(nil), defaultLimitations...),
		RefPrefix:   refPrefix,
	}
	rootRef := "e0"
	if refPrefix != "" {
		rootRef = refPrefix + rootRef
	}
	rootRole := truncateText(tree.Root.Role, 64)
	if rootRole == "" {
		rootRole = "window"
	}
	rootName := truncateText(tree.Root.Name, maxTextChars)
	if rootName == "" {
		rootName = truncateText(req.Title, maxTextChars)
	}
	snapshot.Root = &RootNode{Ref: rootRef, Role: rootRole, Name: rootName}

	// The root counts against max_nodes; reserve it before building the element
	// budget so nodes_observed can never exceed the request.
	elementBudget := maxNodes - 1
	nextRef := 1
	for _, node := range tree.Nodes {
		if len(snapshot.Elements) >= elementBudget {
			snapshot.Truncated = true
			snapshot.Complete = false
			break
		}
		if node.Depth > maxDepth {
			snapshot.Truncated = true
			snapshot.Complete = false
			continue
		}
		ref := "e" + strconv.Itoa(nextRef)
		if refPrefix != "" {
			ref = refPrefix + ref
		}
		bounds, intersects := normalizeBounds(node.Bounds, req)
		states := dedupeStates(node.States)
		sensitive := node.Sensitive || contains(states, "sensitive")
		offscreen := contains(states, "offscreen") || !intersects
		if offscreen {
			// UIA may report a rectangle for an offscreen/virtualized element.
			// The contract promises null bounds for offscreen elements, so never
			// publish coordinates that may point at a different place.
			bounds = nil
			if !contains(states, "offscreen") {
				states = append(states, "offscreen")
			}
		}
		value := node.Value
		if sensitive {
			// Password and other sensitive fields never expose their value,
			// even if a source accidentally supplied one.
			value = nil
			if !contains(states, "sensitive") {
				states = append(states, "sensitive")
			}
		} else if value != nil {
			trimmed := truncateText(*value, maxTextChars)
			value = &trimmed
		}
		element := Element{
			Ref:          ref,
			Role:         truncateText(node.Role, 64),
			Name:         truncateText(node.Name, maxTextChars),
			Value:        value,
			AutomationID: truncateText(node.AutomationID, maxTextChars),
			ClassName:    truncateText(node.ClassName, maxTextChars),
			Depth:        node.Depth,
			Bounds:       bounds,
			States:       states,
			Actions:      dedupeActions(node.Actions),
		}
		if element.Role == "" {
			element.Role = "custom"
		}
		if snapshot.Focus == nil && contains(states, "focused") {
			snapshot.Focus = &Focus{Ref: element.Ref, Bounds: bounds}
		}
		snapshot.Elements = append(snapshot.Elements, element)
		nextRef++
	}
	if snapshot.Focus == nil && contains(dedupeStates(tree.Root.States), "focused") {
		snapshot.Focus = &Focus{Ref: rootRef}
	}
	snapshot.NodesObserved = len(snapshot.Elements) + 1
	if snapshot.Focus != nil && snapshot.Focus.Ref != rootRef && !refExists(snapshot.Elements, snapshot.Focus.Ref) {
		snapshot.Focus = nil
	}
	if tree.Generation == "" {
		snapshot.Generation = "uia_unknown"
	}
	snapshot.Handle = &Handle{WindowID: req.WindowID, Generation: snapshot.Generation}
	p.boundSnapshot(snapshot)
	return snapshot, nil
}

// Generation re-reads the target window's root signature. It is used by the
// service to invalidate a snapshot after a root/tree replacement. It never
// traverses the whole tree and never injects input.
func (p *Provider) Generation(ctx context.Context, handle Handle) (string, error) {
	if !p.Available() {
		return "", ErrUnavailable
	}
	if handle.WindowID == 0 {
		return "", ErrNoTarget
	}
	checkCtx, cancel := context.WithTimeout(ctx, p.cfg.ObserveTimeout)
	defer cancel()
	generation, err := p.readGeneration(checkCtx, handle)
	if err != nil {
		return "", normalizeError(err)
	}
	return generation, nil
}

type treeResult struct {
	tree *Tree
	err  error
}

func (p *Provider) readTree(ctx context.Context, req Request) (*Tree, error) {
	if err := p.acquire(ctx); err != nil {
		return nil, err
	}
	done := make(chan treeResult, 1)
	go func() {
		defer p.release()
		tree, err := p.source.Observe(ctx, req)
		done <- treeResult{tree: tree, err: err}
	}()
	select {
	case <-ctx.Done():
		// The source checks ctx between nodes; a blocked provider call cannot be
		// interrupted, but the observation budget is still enforced here. The
		// gate stays held until the source call actually returns.
		return nil, fmt.Errorf("%w: %v", ErrTimeout, ctx.Err())
	case result := <-done:
		return result.tree, result.err
	}
}

type generationResult struct {
	generation string
	err        error
}

func (p *Provider) readGeneration(ctx context.Context, handle Handle) (string, error) {
	if err := p.acquire(ctx); err != nil {
		return "", err
	}
	done := make(chan generationResult, 1)
	go func() {
		defer p.release()
		generation, err := p.source.Generation(ctx, handle)
		done <- generationResult{generation: generation, err: err}
	}()
	select {
	case <-ctx.Done():
		return "", fmt.Errorf("%w: %v", ErrTimeout, ctx.Err())
	case result := <-done:
		return result.generation, result.err
	}
}

func (p *Provider) acquire(ctx context.Context) error {
	if p.gate == nil {
		return nil
	}
	select {
	case p.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %v", ErrTimeout, ctx.Err())
	}
}

func (p *Provider) release() {
	if p.gate != nil {
		<-p.gate
	}
}

func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	return err
}

// normalizeBounds converts a physical-pixel rectangle to the capture basis.
// It reports whether the rectangle intersects the capture area; a
// non-intersecting element keeps a null bounds value and is marked offscreen
// instead of receiving misleading coordinates.
func normalizeBounds(rect *Rect, req Request) (*Bounds, bool) {
	if rect == nil || rect.Empty() {
		return nil, false
	}
	if req.CaptureW <= 0 || req.CaptureH <= 0 {
		return nil, false
	}
	x := (float64(rect.X) - float64(req.CaptureX)) / float64(req.CaptureW)
	y := (float64(rect.Y) - float64(req.CaptureY)) / float64(req.CaptureH)
	w := float64(rect.W) / float64(req.CaptureW)
	h := float64(rect.H) / float64(req.CaptureH)
	if x >= 1 || y >= 1 || x+w <= 0 || y+h <= 0 {
		return nil, false
	}
	if x < 0 {
		w += x
		x = 0
	}
	if y < 0 {
		h += y
		y = 0
	}
	if x+w > 1 {
		w = 1 - x
	}
	if y+h > 1 {
		h = 1 - y
	}
	if w <= 0 || h <= 0 {
		return nil, false
	}
	return &Bounds{
		Space: "normalized_0_1",
		X:     round6(x),
		Y:     round6(y),
		W:     round6(w),
		H:     round6(h),
	}, true
}

func dedupeStates(states []string) []string {
	if len(states) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(states))
	for _, state := range states {
		if state == "" || seen[state] {
			continue
		}
		seen[state] = true
		out = append(out, truncateText(state, 32))
	}
	return out
}

func dedupeActions(actions []string) []string {
	if len(actions) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(actions))
	for _, action := range actions {
		if action == "" || seen[action] {
			continue
		}
		seen[action] = true
		out = append(out, truncateText(action, 32))
	}
	return out
}

func refExists(elements []Element, ref string) bool {
	for _, element := range elements {
		if element.Ref == ref {
			return true
		}
	}
	return false
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func truncateText(value string, limit int) string {
	if limit <= 0 || len(value) == 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func round6(value float64) float64 {
	const scale = 1e6
	return float64(int64(value*scale+0.5)) / scale
}

// boundSnapshot enforces the semantic payload budget by dropping the tail of
// the element list, never by truncating individual JSON bytes.
func (p *Provider) boundSnapshot(snapshot *Snapshot) {
	for {
		raw, err := json.Marshal(snapshot)
		if err != nil {
			snapshot.SizeBytes = 0
			return
		}
		size := int64(len(raw))
		if size <= p.cfg.MaxResponseBytes {
			snapshot.SizeBytes = size
			return
		}
		if len(snapshot.Elements) > 0 {
			keep := len(snapshot.Elements) / 2
			snapshot.Elements = snapshot.Elements[:keep]
			snapshot.Truncated = true
			snapshot.Complete = false
			snapshot.NodesObserved = len(snapshot.Elements) + 1
			if snapshot.Focus != nil && snapshot.Root != nil &&
				snapshot.Focus.Ref != snapshot.Root.Ref &&
				!refExists(snapshot.Elements, snapshot.Focus.Ref) {
				snapshot.Focus = nil
			}
			continue
		}
		if snapshot.Focus != nil {
			snapshot.Focus = nil
			snapshot.Truncated = true
			snapshot.Complete = false
			continue
		}
		if len(snapshot.Limitations) > 0 {
			snapshot.Limitations = nil
			snapshot.Truncated = true
			snapshot.Complete = false
			continue
		}
		// Nothing else can be safely dropped; the service's aggregate response
		// budget decides whether to drop the semantic payload entirely.
		snapshot.SizeBytes = size
		return
	}
}
