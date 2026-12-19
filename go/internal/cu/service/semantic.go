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
	Provider  string
	RefPrefix string
	CDP       *cdp.Snapshot
	UIA       *uia.Snapshot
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
		Provider:  "cdp",
		RefPrefix: snapshot.RefPrefix,
		CDP:       snapshot,
	}}}
}

func semanticFromUIA(snapshot *uia.Snapshot) *semanticSnapshot {
	if snapshot == nil {
		return nil
	}
	return &semanticSnapshot{parts: []semanticPart{{
		Provider:  "uia",
		RefPrefix: snapshot.RefPrefix,
		UIA:       snapshot,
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

// handleForProvider returns the stored provider handle used to re-check the
// generation/action attachment without re-discovering the endpoint.
func (s *semanticSnapshot) handleForProvider(provider string) *cdp.Handle {
	if s == nil {
		return nil
	}
	for _, part := range s.parts {
		if part.Provider == provider && part.CDP != nil {
			return part.CDP.Handle
		}
	}
	return nil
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

// composedWire keeps every v1 field byte-for-byte equal to the first successful
// contributor's payload (provider, generation, elements, nodes_observed,
// complete, truncated, limitations, root, focus and provider-specific
// frames/tabs/scroll included). Multi-provider data lives only under additive
// fields: composed/providers/provider_payloads/all_elements/roots/focuses/
// all_limitations/provider_limitations/generations/total_nodes_observed/
// all_complete/any_truncated. Consumers must ignore unknown fields.
func (s *semanticSnapshot) composedWire() map[string]any {
	var out map[string]any
	switch {
	case s.parts[0].CDP != nil:
		out = mapFromWire(s.parts[0].CDP)
	case s.parts[0].UIA != nil:
		out = mapFromWire(s.parts[0].UIA)
	default:
		out = map[string]any{}
	}

	providerPayloads := map[string]any{}
	roots := make([]any, 0, len(s.parts))
	focuses := make([]any, 0, len(s.parts))
	allElements := make([]any, 0)
	limitations := []string{}
	providerLimitations := map[string][]string{}
	generations := map[string]string{}
	nodes := 0
	allComplete := len(s.unavailable) == 0 && len(s.skipped) == 0
	anyTruncated := len(s.skipped) > 0
	seenRefs := map[string]bool{}
	dropped := 0

	for _, part := range s.parts {
		switch {
		case part.CDP != nil:
			snapshot := part.CDP
			providerPayloads["cdp"] = mapFromWire(snapshot)
			nodes += snapshot.NodesObserved
			allComplete = allComplete && snapshot.Complete
			anyTruncated = anyTruncated || snapshot.Truncated
			if snapshot.Root != nil {
				roots = append(roots, rootWire("cdp", snapshot.Root.Ref, snapshot.Root.Role, snapshot.Root.Name))
			}
			for _, element := range snapshot.Elements {
				if seenRefs[element.Ref] {
					// Provider-scoped ref namespaces make this impossible, but a
					// collision is never silently merged: it is dropped and the
					// additive truncation flags stay honest.
					dropped++
					continue
				}
				seenRefs[element.Ref] = true
				wire := mapFromWire(element)
				wire["source"] = "cdp"
				allElements = append(allElements, wire)
			}
			if snapshot.Focus != nil {
				focus := mapFromWire(snapshot.Focus)
				focus["source"] = "cdp"
				focuses = append(focuses, focus)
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
			providerPayloads["uia"] = mapFromWire(snapshot)
			nodes += snapshot.NodesObserved
			allComplete = allComplete && snapshot.Complete
			anyTruncated = anyTruncated || snapshot.Truncated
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
				allElements = append(allElements, wire)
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
		anyTruncated = true
		allComplete = false
	}

	out["composed"] = true
	out["providers"] = s.providers()
	out["provider_payloads"] = providerPayloads
	out["all_elements"] = allElements
	out["total_nodes_observed"] = nodes
	out["all_complete"] = allComplete
	out["any_truncated"] = anyTruncated
	if len(roots) > 0 {
		out["roots"] = roots
	}
	if len(focuses) > 0 {
		out["focuses"] = focuses
	}
	if len(limitations) > 0 {
		out["all_limitations"] = limitations
	}
	if len(providerLimitations) > 0 {
		out["provider_limitations"] = providerLimitations
	}
	if len(generations) > 0 {
		out["generations"] = generations
	}
	if len(s.unavailable) > 0 {
		out["unavailable_providers"] = append([]string(nil), s.unavailable...)
	}
	if len(s.skipped) > 0 {
		out["skipped_providers"] = append([]string(nil), s.skipped...)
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
