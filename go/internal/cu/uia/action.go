package uia

import (
	"context"
	"fmt"
	"strings"
)

// UIA ScrollAmount values (Windows.Win32.UI.Accessibility.ScrollAmount).
// NoAmount is the explicit "do not scroll this axis" value; zero is a real
// LargeDecrement.
const (
	scrollAmountLargeDecrement = 0
	scrollAmountSmallDecrement = 1
	scrollAmountNoAmount       = 2
	scrollAmountLargeIncrement = 3
	scrollAmountSmallIncrement = 4
)

// UIA ExpandCollapseState values.
const (
	expandCollapseStateCollapsed = 0
	expandCollapseStateExpanded  = 1
)

// patternDriver is the subset of UIA Pattern methods used by the action
// backend. The Windows implementation wraps a live COM Pattern; tests wrap a
// recorder so the mapping/injection semantics can be tested without COM.
type patternDriver interface {
	invoke() error
	selectItem() error
	toggle() error
	expandCollapseState() (int32, error)
	expand() error
	collapse() error
	scroll(horizontal, vertical int32) error
	scrollIntoView() error
	setValue(text string) error
}

// patternAccess acquires one Pattern driver. Acquisition is not a side effect;
// only methods invoked through the returned driver mark the action injected.
type patternAccess interface {
	acquire(name string) (patternDriver, error)
}

// executePattern maps the contract action to one UIA Pattern call. Injected is
// set only immediately before a Pattern method is invoked, so acquisition or
// availability failures remain fallback-eligible and side-effect failures are
// reported as uncertain.
func executePattern(ctx context.Context, node Node, access patternAccess, req ActionRequest) (*ActionResult, error) {
	actions := actionSet(node.Actions)
	result := &ActionResult{
		Backend:   "uia_pattern",
		Sensitive: node.Sensitive,
		Detail:    map[string]any{},
	}
	if contains(node.States, "disabled") {
		return nil, fmt.Errorf("%w: the element is disabled", ErrNotSupported)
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
		return runDriver(ctx, access, result, result.Pattern, func(driver patternDriver) error {
			return invokeOrSelect(driver, result.Pattern)
		})
	case "set_value":
		if !actions["set_value"] {
			return nil, fmt.Errorf("%w: the element exposes no writable value pattern", ErrNotSupported)
		}
		result.Pattern = "set_value"
		return runDriver(ctx, access, result, "set_value", func(driver patternDriver) error {
			return driver.setValue(req.Text)
		})
	case "invoke":
		patternName := strings.ToLower(strings.TrimSpace(req.Pattern))
		if patternName == "" || patternName == "click" {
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
			// set_value is a distinct contract action; invoking it without text
			// must never clear a field.
			return nil, fmt.Errorf("%w: invoke pattern set_value is not supported; use the set_value action", ErrNotSupported)
		default:
			return nil, fmt.Errorf("%w: pattern %q is not supported", ErrNotSupported, patternName)
		}
		result.Pattern = patternName
		if patternName == "expand_collapse" {
			driver, err := access.acquire("expand_collapse")
			if err != nil {
				return nil, err
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			state, err := driver.expandCollapseState()
			if err != nil {
				return nil, err
			}
			result.Injected = true
			if state == expandCollapseStateExpanded {
				err = driver.collapse()
			} else {
				err = driver.expand()
			}
			if err != nil {
				return result, err
			}
			return result, nil
		}
		return runDriver(ctx, access, result, patternName, func(driver patternDriver) error {
			return callNamed(driver, patternName)
		})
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
		driver, err := access.acquire("scroll")
		if err != nil {
			return nil, err
		}
		result.Pattern = "scroll"
		for step := 0; step < steps; step++ {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			result.Injected = true
			if err := driver.scroll(horizontal, vertical); err != nil {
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

func runDriver(ctx context.Context, access patternAccess, result *ActionResult, name string, call func(patternDriver) error) (*ActionResult, error) {
	driver, err := access.acquire(name)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result.Injected = true
	if err := call(driver); err != nil {
		return result, err
	}
	return result, nil
}

// invokeOrSelect lets click reuse the selected pattern name without a second
// availability check.
func invokeOrSelect(driver patternDriver, name string) error {
	if name == "select" {
		return driver.selectItem()
	}
	return driver.invoke()
}

func callNamed(driver patternDriver, name string) error {
	switch name {
	case "invoke":
		return driver.invoke()
	case "select":
		return driver.selectItem()
	case "toggle":
		return driver.toggle()
	case "scroll_into_view":
		return driver.scrollIntoView()
	default:
		return fmt.Errorf("%w: pattern %q is not supported", ErrNotSupported, name)
	}
}

// scrollAmounts maps a contract direction to UIA ScrollAmount values. The unused
// axis is NoAmount (2), never 0 (LargeDecrement).
func scrollAmounts(direction string) (horizontal, vertical int32, err error) {
	switch direction {
	case "up":
		return scrollAmountNoAmount, scrollAmountSmallDecrement, nil
	case "down":
		return scrollAmountNoAmount, scrollAmountSmallIncrement, nil
	case "left":
		return scrollAmountSmallDecrement, scrollAmountNoAmount, nil
	case "right":
		return scrollAmountSmallIncrement, scrollAmountNoAmount, nil
	default:
		return 0, 0, fmt.Errorf("%w: scroll direction %q is not supported", ErrNotSupported, direction)
	}
}

// nthOps abstracts the control-view DFS so its ordering/release behavior can be
// tested without COM. T is an opaque element handle.
type nthOps[T any] struct {
	first   func(parent T) (T, error)
	next    func(current T) (T, error)
	release func(current T)
	valid   func(current T) bool
}

// walkToNth performs the same pre-order DFS as observation (root not counted)
// and returns the element at the zero-based ordinal. Every non-target element is
// released exactly once on every path; the returned element is owned by the
// caller.
func walkToNth[T any](ctx context.Context, ops nthOps[T], root T, index int) (T, error) {
	var zero T
	if index < 0 {
		return zero, fmt.Errorf("%w: invalid element index", ErrNoTarget)
	}
	count := 0
	var found T
	foundSet := false
	var visit func(parent T, depth int) (bool, error)
	visit = func(parent T, depth int) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		child, err := ops.first(parent)
		if err != nil {
			return false, err
		}
		for ops.valid(child) {
			if err := ctx.Err(); err != nil {
				ops.release(child)
				return false, err
			}
			if count == index {
				found = child
				foundSet = true
				return true, nil
			}
			count++
			if depth < maxDepth {
				stop, walkErr := visit(child, depth+1)
				if walkErr != nil {
					ops.release(child)
					return false, walkErr
				}
				if stop {
					ops.release(child)
					return true, nil
				}
			}
			next, nextErr := ops.next(child)
			ops.release(child)
			child = zero
			if nextErr != nil {
				return false, nextErr
			}
			child = next
		}
		return false, nil
	}
	if _, err := visit(root, 1); err != nil {
		return zero, err
	}
	if !foundSet {
		return zero, fmt.Errorf("%w: the element at the recorded position is missing", ErrNoTarget)
	}
	return found, nil
}

// identityMatches requires the role and sensitive flag to agree and a stable
// identity field (automation id, or name/class) to match. When both name and
// class are present in the snapshot, both must match. Snapshot elements lacking
// all stable fields are not actionable rather than guessed by position alone.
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

func actionSet(actions []string) map[string]bool {
	out := make(map[string]bool, len(actions))
	for _, action := range actions {
		out[action] = true
	}
	return out
}

// guidWords packs a GUID for the Windows ARM64 composite-by-value ABI.
func guidWords(value guid) (uint64, uint64) {
	first := uint64(value.Data1) | uint64(value.Data2)<<32 | uint64(value.Data3)<<48
	second := uint64(value.Data4[0]) |
		uint64(value.Data4[1])<<8 |
		uint64(value.Data4[2])<<16 |
		uint64(value.Data4[3])<<24 |
		uint64(value.Data4[4])<<32 |
		uint64(value.Data4[5])<<40 |
		uint64(value.Data4[6])<<48 |
		uint64(value.Data4[7])<<56
	return first, second
}
