package service

import (
	"encoding/json"
	"strings"

	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/uia"
)

// semanticPart is one provider's contribution to a snapshot. A single-provider
// snapshot has exactly one part; a composed snapshot keeps one part per
// successful provider in observe-chain declaration order.
type semanticPart struct {
	Provider   string
	RefPrefix  string
	Generation string
	CDP        *cdp.Snapshot
	UIA        *uia.Snapshot
}

// semanticSnapshot is the provider-neutral wrapper stored in a snapshot. It
// keeps the frozen contract shape for single-provider observations while
// allowing a mixed Profile chain to merge several providers into one
// snapshot-scoped semantic payload with provider attribution.
type semanticSnapshot struct {
	parts []semanticPart
	// composed is true when the matched Profile declared more than one semantic
	// provider. The wire shape then stays a composed document even when only one
	// provider contributed, so unavailable providers remain visible instead of
	// being silently hidden behind a single-provider payload.
	composed bool
	// unavailable lists declared providers that could not contribute, in
	// declaration order. skipped lists providers dropped because the node budget
	// could not give them even one root (deterministic, additive metadata).
	unavailable []string
	skipped     []string
}

func semanticFromCDP(snapshot *cdp.Snapshot) *semanticSnapshot {
	if snapshot == nil {
		return nil
	}
	return &semanticSnapshot{parts: []semanticPart{{
		Provider:   "cdp",
		RefPrefix:  snapshot.RefPrefix,
		Generation: snapshot.Generation,
		CDP:        snapshot,
	}}}
}

func semanticFromUIA(snapshot *uia.Snapshot) *semanticSnapshot {
	if snapshot == nil {
		return nil
	}
	return &semanticSnapshot{parts: []semanticPart{{
		Provider:   "uia",
		RefPrefix:  snapshot.RefPrefix,
		Generation: snapshot.Generation,
		UIA:        snapshot,
	}}}
}

// newComposedSemantic builds a merged semantic payload from the providers that
// actually contributed. It returns nil when nothing contributed, matching the
// contract's "semantic: null when unavailable" rule.
func newComposedSemantic(parts []semanticPart, unavailable, skipped []string) *semanticSnapshot {
	if len(parts) == 0 {
		return nil
	}
	return &semanticSnapshot{
		parts:       append([]semanticPart(nil), parts...),
		composed:    true,
		unavailable: append([]string(nil), unavailable...),
		skipped:     append([]string(nil), skipped...),
	}
}

func (s *semanticSnapshot) providers() []string {
	if s == nil {
		return nil
	}
	out := make([]string, 0, len(s.parts))
	for _, part := range s.parts {
		out = append(out, part.Provider)
	}
	return out
}

func (s *semanticSnapshot) wire() any {
	if s == nil || len(s.parts) == 0 {
		return nil
	}
	if !s.composed && len(s.parts) == 1 {
		part := s.parts[0]
		if part.CDP != nil {
			return part.CDP
		}
		if part.UIA != nil {
			return part.UIA
		}
		return nil
	}
	return s.composedWire()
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

// acceptsRef reports whether ref was minted by one of this snapshot's
// providers. Snapshot-scoped prefixes prevent a ref from another observe call
// (or another provider in the same snapshot) from resolving.
func (s *semanticSnapshot) acceptsRef(ref string) bool {
	if s == nil {
		// No semantic payload: resolveTarget reports unsupported_capability.
		// There is no snapshot-scoped namespace to validate.
		return true
	}
	if len(s.parts) == 0 {
		return false
	}
	for _, part := range s.parts {
		if part.RefPrefix == "" {
			// A provider payload without a snapshot prefix cannot prove which
			// observe call minted the ref. Fail closed for that provider.
			continue
		}
		if strings.HasPrefix(ref, part.RefPrefix) {
			return true
		}
	}
	return false
}

// providerForRef attributes a snapshot-scoped ref to its contributing provider.
func (s *semanticSnapshot) providerForRef(ref string) string {
	if s == nil {
		return ""
	}
	for _, part := range s.parts {
		if part.RefPrefix != "" && strings.HasPrefix(ref, part.RefPrefix) {
			return part.Provider
		}
	}
	return ""
}

func (s *semanticSnapshot) refExists(ref string) bool {
	if s == nil {
		return false
	}
	for _, part := range s.parts {
		if part.CDP != nil && cdpRefExists(part.CDP.Elements, ref) {
			return true
		}
		if part.UIA != nil && uiaRefExists(part.UIA.Elements, ref) {
			return true
		}
	}
	return false
}

// trim drops one bounded chunk of semantic data. It trims the last contributing
// provider first so declaration-order providers keep priority, and returns true
// when it changed the payload.
func (s *semanticSnapshot) trim() bool {
	if s == nil {
		return false
	}
	for index := len(s.parts) - 1; index >= 0; index-- {
		part := s.parts[index]
		if part.CDP != nil && trimCDP(part.CDP) {
			return true
		}
		if part.UIA != nil && trimUIA(part.UIA) {
			return true
		}
	}
	return false
}

// composedWire builds the additive merged shape. The frozen contract's fields
// remain present (provider/complete/truncated/nodes_observed/root/elements/
// focus/limitations); mixed observations add providers, unavailable_providers,
// skipped_providers, roots, focuses, provider_limitations and generations.
// Consumers must ignore unknown fields.
func (s *semanticSnapshot) composedWire() map[string]any {
	out := map[string]any{
		"provider":       "composed",
		"complete":       true,
		"truncated":      false,
		"nodes_observed": 0,
		"providers":      s.providers(),
		"elements":       []any{},
	}
	if len(s.unavailable) > 0 {
		out["unavailable_providers"] = append([]string(nil), s.unavailable...)
	}
	if len(s.skipped) > 0 {
		out["skipped_providers"] = append([]string(nil), s.skipped...)
	}

	complete := len(s.unavailable) == 0 && len(s.skipped) == 0
	truncated := len(s.skipped) > 0
	nodes := 0
	snapshotID := ""
	roots := make([]any, 0, len(s.parts))
	focuses := make([]any, 0, len(s.parts))
	elements := make([]any, 0)
	limitations := []string{}
	providerLimitations := map[string][]string{}
	generations := map[string]string{}
	seenRefs := map[string]bool{}
	dropped := 0
	var tabs []cdp.Tab
	var frames []cdp.Frame
	var scroll *cdp.Scroll

	for _, part := range s.parts {
		switch {
		case part.CDP != nil:
			snapshot := part.CDP
			if snapshotID == "" {
				snapshotID = snapshot.SnapshotID
			}
			complete = complete && snapshot.Complete
			truncated = truncated || snapshot.Truncated
			nodes += snapshot.NodesObserved
			if snapshot.Root != nil {
				roots = append(roots, rootWire("cdp", snapshot.Root.Ref, snapshot.Root.Role, snapshot.Root.Name))
			}
			for _, element := range snapshot.Elements {
				if seenRefs[element.Ref] {
					// Provider-scoped ref namespaces make this impossible, but a
					// collision is never silently merged: it is dropped and the
					// truncation flags stay honest.
					dropped++
					continue
				}
				seenRefs[element.Ref] = true
				wire := mapFromWire(element)
				wire["source"] = "cdp"
				elements = append(elements, wire)
			}
			if snapshot.Focus != nil {
				focus := mapFromWire(snapshot.Focus)
				focus["source"] = "cdp"
				focuses = append(focuses, focus)
			}
			if len(snapshot.Tabs) > 0 {
				tabs = snapshot.Tabs
			}
			if len(snapshot.Frames) > 0 {
				frames = snapshot.Frames
			}
			if snapshot.Scroll != nil {
				scroll = snapshot.Scroll
			}
			limitations = appendUniqueStrings(limitations, snapshot.Limitations...)
			if len(snapshot.Limitations) > 0 {
				providerLimitations["cdp"] = append([]string(nil), snapshot.Limitations...)
			}
			if snapshot.Generation != "" {
				generations["cdp"] = snapshot.Generation
			}
		case part.UIA != nil:
			snapshot := part.UIA
			if snapshotID == "" {
				snapshotID = snapshot.SnapshotID
			}
			complete = complete && snapshot.Complete
			truncated = truncated || snapshot.Truncated
			nodes += snapshot.NodesObserved
			if snapshot.Root != nil {
				roots = append(roots, rootWire("uia", snapshot.Root.Ref, snapshot.Root.Role, snapshot.Root.Name))
			}
			for _, element := range snapshot.Elements {
				if seenRefs[element.Ref] {
					dropped++
					continue
				}
				seenRefs[element.Ref] = true
				wire := mapFromWire(element)
				wire["source"] = "uia"
				elements = append(elements, wire)
			}
			if snapshot.Focus != nil {
				focus := mapFromWire(snapshot.Focus)
				focus["source"] = "uia"
				focuses = append(focuses, focus)
			}
			limitations = appendUniqueStrings(limitations, snapshot.Limitations...)
			if len(snapshot.Limitations) > 0 {
				providerLimitations["uia"] = append([]string(nil), snapshot.Limitations...)
			}
			if snapshot.Generation != "" {
				generations["uia"] = snapshot.Generation
			}
		}
	}
	if dropped > 0 {
		truncated = true
		complete = false
		if nodes >= dropped {
			nodes -= dropped
		}
	}

	if snapshotID != "" {
		out["snapshot_id"] = snapshotID
	}
	out["complete"] = complete
	out["truncated"] = truncated
	out["nodes_observed"] = nodes
	out["elements"] = elements
	if len(roots) > 0 {
		out["roots"] = roots
		out["root"] = roots[0]
	}
	if len(focuses) > 0 {
		out["focuses"] = focuses
		out["focus"] = focuses[0]
	}
	if len(limitations) > 0 {
		out["limitations"] = limitations
	}
	if len(providerLimitations) > 0 {
		out["provider_limitations"] = providerLimitations
	}
	if len(generations) > 0 {
		out["generations"] = generations
	}
	if len(tabs) > 0 {
		out["tabs"] = tabs
	}
	if len(frames) > 0 {
		out["frames"] = frames
	}
	if scroll != nil {
		out["scroll"] = scroll
	}
	return out
}

func rootWire(source, ref, role, name string) map[string]any {
	return map[string]any{
		"source": source,
		"ref":    ref,
		"role":   role,
		"name":   name,
	}
}

// mapFromWire renders one provider element/focus through its own JSON shape so
// unknown provider-specific fields are preserved without a second merged type.
func mapFromWire(value any) map[string]any {
	raw, err := json.Marshal(value)
	if err != nil {
		return map[string]any{}
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func appendUniqueStrings(target []string, values ...string) []string {
	for _, value := range values {
		seen := false
		for _, existing := range target {
			if existing == value {
				seen = true
				break
			}
		}
		if !seen {
			target = append(target, value)
		}
	}
	return target
}

func trimCDP(snapshot *cdp.Snapshot) bool {
	if snapshot == nil {
		return false
	}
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
	if snapshot == nil {
		return false
	}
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

// semanticGeneration identifies one provider-specific handle used to re-check
// staleness before an action.
type semanticGeneration struct {
	Provider string
	CDP      *cdp.Handle
	UIA      *uia.Handle
}
