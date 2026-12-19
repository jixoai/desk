//go:build windows

package uia

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"runtime"
	"strings"
)

// windowsSource is the COM-backed, read-only UIA tree reader.
//
// Threading contract:
//   - Every call locks its goroutine to one OS thread and initializes an MTA
//     (COINIT_MULTITHREADED) before creating any COM object.
//   - All COM objects are created, used and released on that same thread; the
//     apartment is torn down (CoUninitialize) before the thread is unlocked, or
//     left alone when the thread was already initialized by another component
//     (RPC_E_CHANGED_MODE).
//   - Observation never runs on the HTTP handler goroutine's shared apartment
//     state: no COM object survives the call.
type windowsSource struct{}

func newPlatformSource() TreeSource { return &windowsSource{} }

func (*windowsSource) Available() bool { return true }

func (*windowsSource) ActionsAvailable() bool { return true }

// Execute runs one Pattern action on the element at the recorded DFS ordinal.
// It re-traverses the live control-view tree on a dedicated MTA thread, verifies
// the snapshot identity and only then acquires/calls a Pattern. Missing or
// changed elements fail closed; there is no coordinate or keyboard fallback in
// this backend.
func (*windowsSource) Execute(ctx context.Context, req ActionRequest) (*ActionResult, error) {
	if req.WindowID == 0 {
		return nil, ErrNoTarget
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	release, err := initializeCOM()
	if err != nil {
		return nil, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	automation, err := createAutomation()
	if err != nil {
		return nil, err
	}
	defer automation.release()
	root, err := automation.elementFromHandle(uintptr(req.WindowID))
	if err != nil {
		return nil, err
	}
	defer root.release()
	walker, err := automation.controlViewWalker()
	if err != nil {
		return nil, err
	}
	defer walker.release()
	cache, err := buildCache(automation)
	if err != nil {
		return nil, err
	}
	defer cache.release()

	target, err := findNthElement(ctx, walker, &cache, root, req.Index)
	if err != nil {
		return nil, err
	}
	defer target.release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	node := readNode(target, true)
	if !identityMatches(node, req.Expected) {
		return nil, fmt.Errorf("%w: the element at the recorded position no longer matches the snapshot", ErrNoTarget)
	}
	return executePattern(ctx, node, target, req)
}

// findNthElement walks the same control-view DFS order as observation (root is
// not counted) and returns the element at the zero-based ordinal. Every
// non-target element is released on all paths; the returned element is owned by
// the caller.
func findNthElement(ctx context.Context, walker treeWalker, cache *cacheRequest, root element, index int) (element, error) {
	if index < 0 {
		return element{}, fmt.Errorf("%w: invalid element index", ErrNoTarget)
	}
	count := 0
	var found element
	var visit func(parent element, depth int) (bool, error)
	visit = func(parent element, depth int) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		child, err := walker.firstChild(parent, cache)
		if err != nil {
			return false, err
		}
		for child.valid() {
			if err := ctx.Err(); err != nil {
				child.release()
				return false, err
			}
			if count == index {
				found = child
				return true, nil
			}
			count++
			if depth < maxDepth {
				stop, walkErr := visit(child, depth+1)
				if walkErr != nil {
					child.release()
					return false, walkErr
				}
				if stop {
					child.release()
					return true, nil
				}
			}
			next, nextErr := walker.nextSibling(child, cache)
			child.release()
			child = element{}
			if nextErr != nil {
				if errors.Is(nextErr, ErrNoTarget) {
					// The sibling chain vanished mid-walk; the target cannot be
					// proven present.
					return false, nextErr
				}
				return false, nextErr
			}
			child = next
		}
		return false, nil
	}
	if _, err := visit(root, 1); err != nil {
		return element{}, err
	}
	if !found.valid() {
		return element{}, fmt.Errorf("%w: the element at the recorded position is missing", ErrNoTarget)
	}
	return found, nil
}

// identityMatches requires the role to agree and at least one stable identity
// field (automation id, name or class) to match. Snapshot elements lacking all
// stable fields are not actionable rather than guessed by position alone.
func identityMatches(node Node, expected ActionIdentity) bool {
	if expected.Role == "" || node.Role != expected.Role {
		return false
	}
	if node.Sensitive != expected.Sensitive {
		return false
	}
	if expected.AutomationID != "" {
		return truncateText(node.AutomationID, maxTextChars) == expected.AutomationID
	}
	if expected.Name == "" && expected.ClassName == "" {
		return false
	}
	if expected.Name != "" && truncateText(node.Name, maxTextChars) != expected.Name {
		return false
	}
	if expected.ClassName != "" && truncateText(node.ClassName, maxTextChars) != expected.ClassName {
		return false
	}
	return true
}

// executePattern maps the contract action to one UIA Pattern call. Injected is
// set before the first Pattern method call so a failed call is never retried or
// silently rewritten as another backend.
func executePattern(ctx context.Context, node Node, target element, req ActionRequest) (*ActionResult, error) {
	actions := actionSet(node.Actions)
	result := &ActionResult{
		Backend:   "uia_pattern",
		Sensitive: node.Sensitive,
		Detail:    map[string]any{},
	}
	switch req.Action {
	case "click":
		switch {
		case actions["invoke"]:
			result.Pattern = "invoke"
		case actions["select"]:
			result.Pattern = "select"
		default:
			return nil, fmt.Errorf("%w: the element exposes no invoke/select pattern", ErrNotSupported)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result.Injected = true
		if err := callPattern(target, result.Pattern, req.Text, ""); err != nil {
			return result, err
		}
		return result, nil
	case "set_value":
		if !actions["set_value"] {
			return nil, fmt.Errorf("%w: the element exposes no writable value pattern", ErrNotSupported)
		}
		result.Pattern = "set_value"
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result.Injected = true
		if err := callPattern(target, "set_value", req.Text, ""); err != nil {
			return result, err
		}
		return result, nil
	case "invoke":
		patternName := strings.ToLower(strings.TrimSpace(req.Pattern))
		if patternName == "" {
			patternName = "invoke"
		}
		switch patternName {
		case "invoke":
			if !actions["invoke"] {
				return nil, fmt.Errorf("%w: the element exposes no invoke pattern", ErrNotSupported)
			}
		case "select":
			if !actions["select"] {
				return nil, fmt.Errorf("%w: the element exposes no selection item pattern", ErrNotSupported)
			}
		case "toggle":
			if !actions["toggle"] {
				return nil, fmt.Errorf("%w: the element exposes no toggle pattern", ErrNotSupported)
			}
		case "expand_collapse":
			if !actions["expand_collapse"] {
				return nil, fmt.Errorf("%w: the element exposes no expand/collapse pattern", ErrNotSupported)
			}
		case "scroll_into_view":
			if !actions["scroll_into_view"] {
				return nil, fmt.Errorf("%w: the element exposes no scroll item pattern", ErrNotSupported)
			}
		case "set_value":
			if !actions["set_value"] {
				return nil, fmt.Errorf("%w: the element exposes no writable value pattern", ErrNotSupported)
			}
		default:
			return nil, fmt.Errorf("%w: pattern %q is not supported", ErrNotSupported, patternName)
		}
		result.Pattern = patternName
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result.Injected = true
		switch patternName {
		case "expand_collapse":
			if err := toggleExpandCollapse(target); err != nil {
				return result, err
			}
		default:
			if err := callPattern(target, patternName, req.Text, ""); err != nil {
				return result, err
			}
		}
		return result, nil
	case "scroll":
		if !actions["scroll"] {
			return nil, fmt.Errorf("%w: the element exposes no scroll pattern", ErrNotSupported)
		}
		horizontal, vertical, err := scrollAmounts(req.Direction)
		if err != nil {
			return nil, err
		}
		steps := req.Amount
		if steps < 1 {
			steps = 1
		}
		if steps > 50 {
			steps = 50
		}
		result.Pattern = "scroll"
		result.Injected = true
		for step := 0; step < steps; step++ {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			if err := callScroll(target, horizontal, vertical); err != nil {
				return result, err
			}
		}
		result.Detail["steps"] = steps
		result.Detail["direction"] = req.Direction
		return result, nil
	default:
		return nil, fmt.Errorf("%w: action %q is not supported by the UIA backend", ErrNotSupported, req.Action)
	}
}

func callPattern(target element, name, text, direction string) error {
	switch name {
	case "invoke":
		p, err := target.pattern(&iidInvokePattern)
		if err != nil {
			return err
		}
		defer p.release()
		return p.invoke()
	case "select":
		p, err := target.pattern(&iidSelectionItemPattern)
		if err != nil {
			return err
		}
		defer p.release()
		return p.selectItem()
	case "toggle":
		p, err := target.pattern(&iidTogglePattern)
		if err != nil {
			return err
		}
		defer p.release()
		return p.toggle()
	case "scroll_into_view":
		p, err := target.pattern(&iidScrollItemPattern)
		if err != nil {
			return err
		}
		defer p.release()
		return p.scrollIntoView()
	case "set_value":
		p, err := target.pattern(&iidValuePattern)
		if err != nil {
			return err
		}
		defer p.release()
		return p.setValue(text)
	default:
		return fmt.Errorf("%w: pattern %q is not supported", ErrNotSupported, name)
	}
}

func toggleExpandCollapse(target element) error {
	p, err := target.pattern(&iidExpandCollapsePattern)
	if err != nil {
		return err
	}
	defer p.release()
	state, err := p.expandCollapseState()
	if err != nil {
		return err
	}
	if state == expandCollapseStateExpanded {
		return p.collapse()
	}
	return p.expand()
}

func callScroll(target element, horizontal, vertical int32) error {
	p, err := target.pattern(&iidScrollPattern)
	if err != nil {
		return err
	}
	defer p.release()
	return p.scroll(horizontal, vertical)
}

func scrollAmounts(direction string) (horizontal, vertical int32, err error) {
	switch direction {
	case "up":
		return 0, scrollAmountSmallDecrement, nil
	case "down":
		return 0, scrollAmountSmallIncrement, nil
	case "left":
		return scrollAmountSmallDecrement, 0, nil
	case "right":
		return scrollAmountSmallIncrement, 0, nil
	default:
		return 0, 0, fmt.Errorf("%w: scroll direction %q is not supported", ErrNotSupported, direction)
	}
}

func actionSet(actions []string) map[string]bool {
	out := make(map[string]bool, len(actions))
	for _, action := range actions {
		out[action] = true
	}
	return out
}

func (*windowsSource) Observe(ctx context.Context, req Request) (*Tree, error) {
	if req.WindowID == 0 {
		return nil, ErrNoTarget
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	release, err := initializeCOM()
	if err != nil {
		return nil, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	automation, err := createAutomation()
	if err != nil {
		return nil, err
	}
	defer automation.release()

	// Attach to the target window only. GetRootElement is intentionally never
	// called: a desktop-wide root would turn observation into a global probe.
	root, err := automation.elementFromHandle(uintptr(req.WindowID))
	if err != nil {
		return nil, err
	}
	defer root.release()

	walker, err := automation.controlViewWalker()
	if err != nil {
		return nil, err
	}
	defer walker.release()

	cache, err := buildCache(automation)
	if err != nil {
		return nil, err
	}
	defer cache.release()

	generation, err := generationOf(ctx, root, walker, &cache)
	if err != nil {
		return nil, err
	}
	nodes, truncated, errorCount, err := collectNodes(ctx, walker, cache, root, req.MaxNodes)
	if err != nil {
		return nil, err
	}
	rootNode := readNode(root, false)
	rootNode.Depth = 0
	return &Tree{
		Root:       rootNode,
		Nodes:      nodes,
		Generation: generation,
		Truncated:  truncated,
		Errors:     errorCount,
	}, nil
}

func (*windowsSource) Generation(ctx context.Context, handle Handle) (string, error) {
	if handle.WindowID == 0 {
		return "", ErrNoTarget
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	release, err := initializeCOM()
	if err != nil {
		return "", err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	automation, err := createAutomation()
	if err != nil {
		return "", err
	}
	defer automation.release()
	root, err := automation.elementFromHandle(uintptr(handle.WindowID))
	if err != nil {
		return "", err
	}
	defer root.release()
	walker, err := automation.controlViewWalker()
	if err != nil {
		return "", err
	}
	defer walker.release()
	cache, err := buildCache(automation)
	if err != nil {
		return "", err
	}
	defer cache.release()
	return generationOf(ctx, root, walker, &cache)
}

// buildCache creates the read-only property cache used for element and
// generation reads.
func buildCache(automation automation) (cacheRequest, error) {
	cache, err := automation.createCacheRequest()
	if err != nil {
		return cacheRequest{}, err
	}
	for _, property := range cachedProperties {
		if err := cache.addProperty(property); err != nil {
			cache.release()
			return cacheRequest{}, err
		}
	}
	if err := cache.setFullMode(); err != nil {
		cache.release()
		return cacheRequest{}, err
	}
	return cache, nil
}

// cachedProperties are read through one cache request per element so the
// observer does not issue one cross-process call per property. ValueValue is
// deliberately not cached: sensitive/password values are read only after the
// password flag is known to be false, and never for password fields.
var cachedProperties = []int32{
	propBoundingRectangle,
	propControlType,
	propName,
	propHasKeyboardFocus,
	propIsKeyboardFocusable,
	propIsEnabled,
	propAutomationID,
	propClassName,
	propIsPassword,
	propIsOffscreen,
	propIsRequiredForForm,
	propIsInvokePatternAvailable,
	propIsExpandCollapseAvailable,
	propIsValuePatternAvailable,
	propIsReadOnly,
	propIsScrollPatternAvailable,
	propIsScrollItemAvailable,
	propIsSelectionItemAvailable,
	propIsTogglePatternAvailable,
	propSelectionItemIsSelected,
	propExpandCollapseState,
	propToggleState,
}

// readNode reads one element's cached (or current, for the root) semantics.
// It only reads properties; it never invokes a pattern or focuses anything.
func readNode(e element, cached bool) Node {
	node := Node{}
	if controlType, ok := e.intProperty(propControlType, cached); ok {
		node.Role = roleForControlType(controlType)
	}
	node.Name = e.stringProperty(propName, cached)
	node.AutomationID = e.stringProperty(propAutomationID, cached)
	node.ClassName = e.stringProperty(propClassName, cached)
	if cached {
		node.Bounds = readBounds(e, true)
	} else {
		node.Bounds = e.boundingRect()
	}
	node.Sensitive = e.boolProperty(propIsPassword, cached)

	valueAvailable := e.boolProperty(propIsValuePatternAvailable, cached)
	// ValueIsReadOnly has a default of TRUE even when no Value pattern exists, so
	// it is only meaningful when the pattern is available.
	readOnly := valueAvailable && e.boolProperty(propIsReadOnly, cached)
	selectionAvailable := e.boolProperty(propIsSelectionItemAvailable, cached)
	toggleAvailable := e.boolProperty(propIsTogglePatternAvailable, cached)
	expandAvailable := e.boolProperty(propIsExpandCollapseAvailable, cached)
	scrollAvailable := e.boolProperty(propIsScrollPatternAvailable, cached)
	scrollItemAvailable := e.boolProperty(propIsScrollItemAvailable, cached)
	invokeAvailable := e.boolProperty(propIsInvokePatternAvailable, cached)

	if e.boolProperty(propIsEnabled, cached) {
		node.States = append(node.States, "enabled")
	} else {
		node.States = append(node.States, "disabled")
	}
	if e.boolProperty(propIsKeyboardFocusable, cached) {
		node.States = append(node.States, "focusable")
	}
	if e.boolProperty(propHasKeyboardFocus, cached) {
		node.States = append(node.States, "focused")
	}
	if selectionAvailable && e.boolProperty(propSelectionItemIsSelected, cached) {
		node.States = append(node.States, "selected")
	}
	if toggleAvailable {
		if state, ok := e.intProperty(propToggleState, cached); ok {
			switch state {
			case 0:
				node.States = append(node.States, "unchecked")
			case 1:
				node.States = append(node.States, "checked")
			case 2:
				node.States = append(node.States, "mixed")
			}
		}
	}
	if expandAvailable {
		if state, ok := e.intProperty(propExpandCollapseState, cached); ok {
			switch state {
			case 0:
				node.States = append(node.States, "collapsed")
			case 1:
				node.States = append(node.States, "expanded")
			case 2:
				node.States = append(node.States, "partially_expanded")
			}
		}
	}
	if readOnly {
		node.States = append(node.States, "readonly")
	}
	if e.boolProperty(propIsRequiredForForm, cached) {
		node.States = append(node.States, "required")
	}
	if e.boolProperty(propIsOffscreen, cached) {
		node.States = append(node.States, "offscreen")
	}
	if node.Sensitive {
		node.States = append(node.States, "sensitive")
	} else if valueAvailable {
		if value := e.stringProperty(propValueValue, false); value != "" {
			node.Value = &value
		}
	}

	if invokeAvailable {
		node.Actions = append(node.Actions, "invoke")
	}
	if valueAvailable && !readOnly {
		node.Actions = append(node.Actions, "set_value")
	}
	if selectionAvailable {
		node.Actions = append(node.Actions, "select")
	}
	if toggleAvailable {
		node.Actions = append(node.Actions, "toggle")
	}
	if expandAvailable {
		node.Actions = append(node.Actions, "expand_collapse")
	}
	if scrollAvailable {
		node.Actions = append(node.Actions, "scroll")
	}
	if scrollItemAvailable {
		node.Actions = append(node.Actions, "scroll_into_view")
	}
	return node
}

func collectNodes(ctx context.Context, walker treeWalker, cache cacheRequest, root element, maxNodes int) ([]Node, bool, int, error) {
	if maxNodes < 1 {
		maxNodes = 1
	}
	nodes := make([]Node, 0, minInt(maxNodes, 64))
	truncated := false
	errorCount := 0
	var visit func(parent element, depth int) error
	visit = func(parent element, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		child, err := walker.firstChild(parent, &cache)
		if err != nil {
			if errors.Is(err, ErrNoTarget) {
				if depth <= 1 {
					// The root itself vanished (for example the window closed).
					// Do not publish a root-only semantic skeleton; fail closed so
					// the service returns semantic:null.
					return err
				}
				// An element became unavailable between the parent read and the
				// child walk; skip that subtree instead of failing the whole
				// observation.
				errorCount++
				return nil
			}
			return err
		}
		for child.valid() {
			if err := ctx.Err(); err != nil {
				child.release()
				return err
			}
			if len(nodes) >= maxNodes {
				truncated = true
				child.release()
				return nil
			}
			node := readNode(child, true)
			node.Depth = depth
			if node.Role == "" {
				errorCount++
			}
			nodes = append(nodes, node)
			switch {
			case depth >= maxDepth:
				truncated = true
			case len(nodes) < maxNodes:
				if err := visit(child, depth+1); err != nil {
					child.release()
					return err
				}
			default:
				truncated = true
			}
			next, nextErr := walker.nextSibling(child, &cache)
			child.release()
			if nextErr != nil {
				if errors.Is(nextErr, ErrNoTarget) {
					// The sibling chain disappeared; keep what was observed.
					errorCount++
					break
				}
				return nextErr
			}
			child = next
		}
		return nil
	}
	err := visit(root, 1)
	return nodes, truncated, errorCount, err
}

// generationOf builds a bounded root signature: the root properties plus up to
// maxGenerationChildren direct children. A root/window replacement or a
// first-level tree change alters the signature without walking the whole tree.
func generationOf(ctx context.Context, root element, walker treeWalker, cache *cacheRequest) (string, error) {
	digest := sha256.New()
	writeSignature(digest, root, false)
	err := walkFirstLevel(ctx, elementOps{
		first: func() (element, error) { return walker.firstChild(root, cache) },
		next: func(current element) (element, error) {
			return walker.nextSibling(current, cache)
		},
		release: func(current element) { current.release() },
		visit:   func(current element) { writeSignature(digest, current, true) },
	}, maxGenerationChildren)
	if err != nil {
		return "", err
	}
	return "uia_" + hex.EncodeToString(digest.Sum(nil))[:24], nil
}

// elementOps abstracts the first-level walk so the release/error control flow
// can be tested without a real UIA provider.
type elementOps struct {
	first   func() (element, error)
	next    func(element) (element, error)
	release func(element)
	visit   func(element)
}

// walkFirstLevel visits at most limit first-level siblings. Every acquired
// element is released exactly once on every path, including a next-sibling
// error (UIA_E_ELEMENTNOTAVAILABLE), where the current element has already been
// released and must not be released again.
func walkFirstLevel(ctx context.Context, ops elementOps, limit int) error {
	child, err := ops.first()
	if err != nil {
		return err
	}
	count := 0
	for child.valid() && count < limit {
		if err := ctx.Err(); err != nil {
			ops.release(child)
			return err
		}
		ops.visit(child)
		next, nextErr := ops.next(child)
		ops.release(child)
		// Clear the released pointer before handling nextErr: the tail release
		// below must not free it a second time when nextErr is ErrNoTarget.
		child = element{}
		if nextErr != nil {
			if errors.Is(nextErr, ErrNoTarget) {
				break
			}
			return nextErr
		}
		child = next
		count++
	}
	if child.valid() {
		ops.release(child)
	}
	return nil
}

func writeSignature(digest hash.Hash, e element, cached bool) {
	controlType, _ := e.intProperty(propControlType, cached)
	_, _ = fmt.Fprintf(digest, "%d\x00%s\x00%s\x00%s\x00%s\x00",
		controlType,
		e.stringProperty(propName, cached),
		e.stringProperty(propAutomationID, cached),
		e.stringProperty(propClassName, cached),
		e.runtimeID(),
	)
}

var rolesByControlType = map[int32]string{
	50000: "button", 50001: "calendar", 50002: "checkbox", 50003: "combobox",
	50004: "edit", 50005: "hyperlink", 50006: "image", 50007: "list_item",
	50008: "list", 50009: "menu", 50010: "menu_bar", 50011: "menu_item",
	50012: "progress_bar", 50013: "radio_button", 50014: "scroll_bar",
	50015: "slider", 50016: "spinner", 50017: "status_bar", 50018: "tab",
	50019: "tab_item", 50020: "text", 50021: "tool_bar", 50022: "tooltip",
	50023: "tree", 50024: "tree_item", 50025: "custom", 50026: "group",
	50027: "thumb", 50028: "data_grid", 50029: "data_item", 50030: "document",
	50031: "split_button", 50032: "window", 50033: "pane", 50034: "header",
	50035: "header_item", 50036: "table", 50037: "title_bar", 50038: "separator",
	50039: "semantic_zoom", 50040: "app_bar",
}

func roleForControlType(id int32) string {
	if role, ok := rolesByControlType[id]; ok {
		return role
	}
	return "custom"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

var _ TreeSource = (*windowsSource)(nil)
