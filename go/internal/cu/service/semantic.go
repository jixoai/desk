package service

import (
	"encoding/json"

	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/uia"
)

// semanticSnapshot is the provider-neutral wrapper stored in a snapshot. It
// keeps the frozen contract shape while allowing the CDP and UIA observers to
// share generation checks, ref scoping and budgets.
type semanticSnapshot struct {
	Provider   string
	RefPrefix  string
	Generation string
	CDP        *cdp.Snapshot
	UIA        *uia.Snapshot
}

func semanticFromCDP(snapshot *cdp.Snapshot) *semanticSnapshot {
	if snapshot == nil {
		return nil
	}
	return &semanticSnapshot{
		Provider:   "cdp",
		RefPrefix:  snapshot.RefPrefix,
		Generation: snapshot.Generation,
		CDP:        snapshot,
	}
}

func semanticFromUIA(snapshot *uia.Snapshot) *semanticSnapshot {
	if snapshot == nil {
		return nil
	}
	return &semanticSnapshot{
		Provider:   "uia",
		RefPrefix:  snapshot.RefPrefix,
		Generation: snapshot.Generation,
		UIA:        snapshot,
	}
}

func (s *semanticSnapshot) wire() any {
	if s == nil {
		return nil
	}
	if s.CDP != nil {
		return s.CDP
	}
	if s.UIA != nil {
		return s.UIA
	}
	return nil
}

func (s *semanticSnapshot) size() int64 {
	if s == nil {
		return 0
	}
	raw, err := json.Marshal(s.wire())
	if err != nil {
		return 0
	}
	return int64(len(raw))
}

// acceptsRef reports whether ref was minted by this snapshot. Snapshot-scoped
// refs prevent a ref from another observe call from resolving.
func (s *semanticSnapshot) acceptsRef(ref string) bool {
	if s == nil {
		// No semantic payload: resolveTarget reports unsupported_capability.
		// There is no snapshot-scoped namespace to validate.
		return true
	}
	if s.RefPrefix == "" {
		// A semantic payload without a snapshot prefix cannot prove which
		// observe call minted the ref. Fail closed.
		return false
	}
	return len(ref) >= len(s.RefPrefix) && ref[:len(s.RefPrefix)] == s.RefPrefix
}

func (s *semanticSnapshot) refExists(ref string) bool {
	if s == nil {
		return false
	}
	if s.CDP != nil {
		for _, element := range s.CDP.Elements {
			if element.Ref == ref {
				return true
			}
		}
		return false
	}
	if s.UIA != nil {
		for _, element := range s.UIA.Elements {
			if element.Ref == ref {
				return true
			}
		}
	}
	return false
}

// trim drops the tail of the element list and then optional metadata. It
// returns true when it changed the payload, false when nothing else is left to
// drop.
func (s *semanticSnapshot) trim() bool {
	if s == nil {
		return false
	}
	if s.CDP != nil {
		return trimCDP(s.CDP)
	}
	if s.UIA != nil {
		return trimUIA(s.UIA)
	}
	return false
}

func trimCDP(snapshot *cdp.Snapshot) bool {
	if len(snapshot.Elements) > 0 {
		snapshot.Elements = snapshot.Elements[:len(snapshot.Elements)/2]
		snapshot.Truncated = true
		snapshot.Complete = false
		snapshot.NodesObserved = len(snapshot.Elements) + 1
		if snapshot.Focus != nil && !cdpRefExists(snapshot.Elements, snapshot.Focus.Ref) {
			snapshot.Focus = nil
		}
		return true
	}
	if len(snapshot.Frames) > 0 {
		snapshot.Frames = snapshot.Frames[:len(snapshot.Frames)/2]
		snapshot.Truncated = true
		snapshot.Complete = false
		return true
	}
	if len(snapshot.Tabs) > 0 {
		snapshot.Tabs = snapshot.Tabs[:len(snapshot.Tabs)/2]
		snapshot.Truncated = true
		snapshot.Complete = false
		return true
	}
	if snapshot.Scroll != nil {
		snapshot.Scroll = nil
		snapshot.Truncated = true
		snapshot.Complete = false
		return true
	}
	if snapshot.Focus != nil {
		snapshot.Focus = nil
		snapshot.Truncated = true
		snapshot.Complete = false
		return true
	}
	if len(snapshot.Limitations) > 0 {
		snapshot.Limitations = nil
		snapshot.Truncated = true
		snapshot.Complete = false
		return true
	}
	return false
}

func trimUIA(snapshot *uia.Snapshot) bool {
	if len(snapshot.Elements) > 0 {
		snapshot.Elements = snapshot.Elements[:len(snapshot.Elements)/2]
		snapshot.Truncated = true
		snapshot.Complete = false
		snapshot.NodesObserved = len(snapshot.Elements) + 1
		if snapshot.Focus != nil && (snapshot.Root == nil || snapshot.Focus.Ref != snapshot.Root.Ref) &&
			!uiaRefExists(snapshot.Elements, snapshot.Focus.Ref) {
			snapshot.Focus = nil
		}
		return true
	}
	if snapshot.Focus != nil {
		snapshot.Focus = nil
		snapshot.Truncated = true
		snapshot.Complete = false
		return true
	}
	if len(snapshot.Limitations) > 0 {
		snapshot.Limitations = nil
		snapshot.Truncated = true
		snapshot.Complete = false
		return true
	}
	return false
}

func cdpRefExists(elements []cdp.Element, ref string) bool {
	for _, element := range elements {
		if element.Ref == ref {
			return true
		}
	}
	return false
}

func uiaRefExists(elements []uia.Element, ref string) bool {
	for _, element := range elements {
		if element.Ref == ref {
			return true
		}
	}
	return false
}

// semanticGeneration identifies the provider-specific handle used to re-check
// staleness before an action.
type semanticGeneration struct {
	Provider string
	CDP      *cdp.Handle
	UIA      *uia.Handle
}
