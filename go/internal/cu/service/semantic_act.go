package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/profile"
	"github.com/jixoai/desk/go/internal/cu/uia"
)

// actionCandidate is one backend attempt in the deterministic act chain. A ref
// target only ever starts with the semantic backend of the provider that minted
// it; declared fallback backends are appended after it.
type actionCandidate struct {
	Backend  string
	Provider string
}

// normalizedRect is a provider-neutral normalized_0_1 rectangle.
type normalizedRect struct {
	X float64
	Y float64
	W float64
	H float64
}

// semanticRefElement is the snapshot record of one ref. It carries only
// non-secret identity/geometry; sensitive values are never stored here.
type semanticRefElement struct {
	Provider     string
	Ref          string
	Role         string
	Name         string
	AutomationID string
	ClassName    string
	FrameID      string
	Bounds       *normalizedRect
	Sensitive    bool
	// Index is the zero-based DFS ordinal used by the UIA backend (ref eN).
	Index int
	// Ordinal is the zero-based element ordinal inside FrameID for CDP.
	Ordinal int
}

// semanticElementForRef resolves a snapshot-scoped ref to its stored provider
// element. A ref whose prefix matches but whose element is absent fails closed.
func semanticElementForRef(record *snapshotRecord, ref string) (*semanticRefElement, *apiError) {
	if record == nil || record.Semantic == nil {
		return nil, unsupportedCapability("ref targets require an enabled semantic provider", "")
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, staleSnapshot("stale_ref")
	}
	for _, part := range record.Semantic.parts {
		if part.RefPrefix == "" || !strings.HasPrefix(ref, part.RefPrefix) {
			continue
		}
		switch part.Provider {
		case profile.ObserveUIA:
			if part.UIA == nil {
				continue
			}
			for _, element := range part.UIA.Elements {
				if element.Ref != ref {
					continue
				}
				index, ok := refOrdinal(ref)
				if !ok || index < 1 {
					return nil, unsupportedCapability("the root element is not actionable", profile.ObserveUIA)
				}
				return &semanticRefElement{
					Provider:     profile.ObserveUIA,
					Ref:          ref,
					Role:         element.Role,
					Name:         element.Name,
					AutomationID: element.AutomationID,
					ClassName:    element.ClassName,
					Bounds:       normalizedFromUIA(element.Bounds),
					Sensitive:    hasState(element.States, "sensitive"),
					Index:        index - 1,
				}, nil
			}
		case profile.ObserveCDP:
			if part.CDP == nil {
				continue
			}
			for _, element := range part.CDP.Elements {
				if element.Ref == ref {
					return cdpSemanticElement(element), nil
				}
			}
		}
	}
	return nil, staleSnapshot("stale_ref")
}

func cdpSemanticElement(element cdp.Element) *semanticRefElement {
	return &semanticRefElement{
		Provider:  profile.ObserveCDP,
		Ref:       element.Ref,
		Role:      element.Role,
		Name:      element.Name,
		FrameID:   element.FrameID,
		Bounds:    normalizedFromCDP(element.Bounds),
		Sensitive: hasState(element.States, "sensitive"),
		// The provider preserves the original visible-DOM ordinal even when an
		// earlier element was dropped from the snapshot, so the action script
		// cannot drift to a different element.
		Ordinal: element.Ordinal,
	}
}

// refOrdinal parses the trailing eN from a snapshot-scoped ref.
func refOrdinal(ref string) (int, bool) {
	trimmed := ref
	if index := strings.LastIndex(trimmed, ":"); index >= 0 {
		trimmed = trimmed[index+1:]
	}
	if !strings.HasPrefix(trimmed, "e") || len(trimmed) < 2 {
		return 0, false
	}
	value, err := strconv.Atoi(trimmed[1:])
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

func normalizedFromUIA(bounds *uia.Bounds) *normalizedRect {
	if bounds == nil {
		return nil
	}
	return &normalizedRect{X: bounds.X, Y: bounds.Y, W: bounds.W, H: bounds.H}
}

func normalizedFromCDP(bounds *cdp.Bounds) *normalizedRect {
	if bounds == nil {
		return nil
	}
	return &normalizedRect{X: bounds.X, Y: bounds.Y, W: bounds.W, H: bounds.H}
}

func hasState(states []string, wanted string) bool {
	for _, state := range states {
		if state == wanted {
			return true
		}
	}
	return false
}

// buildActionCandidates resolves the deterministic backend order for one
// action. An explicit backend never falls back; auto mode starts with the
// backend that can express the action (the ref's provider for semantic refs)
// and appends only Profile-declared, expressible fallback backends.
func buildActionCandidates(record *snapshotRecord, pinned profile.PinnedProfile, requested string, action *actAction) ([]actionCandidate, *apiError) {
	if action == nil {
		return nil, invalidArgument("action is required")
	}
	isRef := action.Target != nil && action.Target.Kind == "ref"
	refProvider := ""
	if isRef {
		refProvider = record.Semantic.providerForRef(action.Target.Ref)
		if refProvider == "" {
			return nil, unsupportedCapability("ref targets require an enabled semantic provider", "")
		}
	}

	if requested != "" && requested != "auto" {
		switch requested {
		case profile.ActDeskInput, profile.ActDeskMacro, profile.ActUIAPattern, profile.ActCDP:
		default:
			return nil, invalidArgument(`backend must be "auto", "desk_input", "desk_macro", "uia_pattern" or "cdp"`)
		}
		if isRef {
			wanted := semanticBackendForProvider(refProvider)
			if wanted == "" || requested != wanted {
				return nil, unsupportedCapability("the requested backend cannot express this ref target", refProvider)
			}
			if !containsString(pinned.Act, requested) {
				failure := newAPIError(http.StatusForbidden, "backend_not_allowed", "the requested backend is not in the pinned profile act chain")
				failure.Details["backend"] = requested
				failure.Details["provider"] = refProvider
				return nil, failure
			}
			if !backendCanExpress(record, pinned, requested, refProvider, action) {
				return nil, unsupportedCapability("the pinned profile cannot express this ref action with the requested backend", refProvider)
			}
			return []actionCandidate{{Backend: requested, Provider: refProvider}}, nil
		}
		if !containsString(pinned.Act, requested) {
			failure := newAPIError(http.StatusForbidden, "backend_not_allowed", "the requested backend is not in the pinned profile act chain")
			failure.Details["backend"] = requested
			return nil, failure
		}
		if !backendCanExpress(record, pinned, requested, "", action) {
			return nil, unsupportedCapability("the requested backend cannot express this action", backendProvider(requested))
		}
		return []actionCandidate{{Backend: requested, Provider: backendProvider(requested)}}, nil
	}

	if isRef {
		wanted := semanticBackendForProvider(refProvider)
		if wanted == "" {
			return nil, unsupportedCapability("the ref provider has no action backend", refProvider)
		}
		if !containsString(pinned.Act, wanted) {
			return nil, unsupportedCapability("the pinned profile act chain does not include "+wanted, refProvider)
		}
		if !backendCanExpress(record, pinned, wanted, refProvider, action) {
			return nil, unsupportedCapability("the pinned profile cannot express this ref action", refProvider)
		}
		candidates := []actionCandidate{{Backend: wanted, Provider: refProvider}}
		candidates = append(candidates, fallbackCandidates(record, pinned, refProvider, action, candidates)...)
		return candidates, nil
	}

	requires := requiredBackend(action.Type)
	switch requires {
	case profile.ActDeskInput:
		if !containsString(pinned.Act, profile.ActDeskInput) {
			return nil, unsupportedCapability("the pinned profile act chain does not include desk_input", "desk_input")
		}
		return []actionCandidate{{Backend: profile.ActDeskInput, Provider: "desk_input"}}, nil
	case profile.ActDeskMacro:
		if !containsString(pinned.Act, profile.ActDeskMacro) {
			return nil, unsupportedCapability("the pinned profile act chain does not include desk_macro", "desk_macro")
		}
		return []actionCandidate{{Backend: profile.ActDeskMacro, Provider: "desk_macro"}}, nil
	case profile.ActUIAPattern, profile.ActCDP:
		return nil, unsupportedCapability("semantic actions require a ref target", backendProvider(requires))
	default:
		return nil, invalidArgument("unsupported action type " + action.Type)
	}
}

func fallbackCandidates(record *snapshotRecord, pinned profile.PinnedProfile, refProvider string, action *actAction, current []actionCandidate) []actionCandidate {
	if pinned.Fallback == nil || len(pinned.Fallback.On) == 0 {
		return nil
	}
	chain := pinned.Fallback.Act
	if len(chain) == 0 {
		// No replacement chain declared: continue after the primary backend in
		// the pinned act chain. The failure category still gates the fallback.
		for index, backend := range pinned.Act {
			if backend == current[0].Backend && index+1 < len(pinned.Act) {
				chain = pinned.Act[index+1:]
				break
			}
		}
	}
	seen := map[string]bool{}
	for _, candidate := range current {
		seen[candidate.Backend] = true
	}
	out := make([]actionCandidate, 0, len(chain))
	for _, backend := range chain {
		if seen[backend] {
			continue
		}
		if !backendCanExpress(record, pinned, backend, refProvider, action) {
			continue
		}
		seen[backend] = true
		provider := backendProvider(backend)
		if backend == profile.ActUIAPattern || backend == profile.ActCDP {
			provider = refProvider
		}
		out = append(out, actionCandidate{Backend: backend, Provider: provider})
	}
	return out
}

// backendCanExpress reports whether one backend can structurally perform the
// action. It never probes a provider or assumes a ref exists.
func backendCanExpress(record *snapshotRecord, pinned profile.PinnedProfile, backend, refProvider string, action *actAction) bool {
	if action.Target != nil && action.Target.Kind == "ref" {
		switch backend {
		case profile.ActUIAPattern:
			return refProvider == profile.ObserveUIA &&
				containsString(pinned.Observe, profile.ObserveUIA) &&
				semanticActionSupported(action.Type) &&
				semanticClickSupported(action)
		case profile.ActCDP:
			return refProvider == profile.ObserveCDP &&
				containsString(pinned.Observe, profile.ObserveCDP) &&
				semanticActionSupported(action.Type) &&
				semanticClickSupported(action)
		case profile.ActDeskInput:
			switch action.Type {
			case "click", "scroll":
			default:
				return false
			}
			element, failure := semanticElementForRef(record, action.Target.Ref)
			return failure == nil && element.Bounds != nil
		default:
			return false
		}
	}
	switch backend {
	case profile.ActDeskInput:
		switch action.Type {
		case "click", "type_text", "press", "hotkey", "scroll", "drag":
			return true
		default:
			return false
		}
	case profile.ActDeskMacro:
		return action.Type == "macro"
	default:
		return false
	}
}

// semanticActionSupported lists the actions the semantic backends implement.
// Keyboard text on a ref deliberately stays structured-unsupported: the UIA
// backend does not inject keyboard input and the CDP backend does not pretend
// that a DOM value edit is keyboard typing.
func semanticActionSupported(actionType string) bool {
	switch actionType {
	case "click", "invoke", "set_value", "scroll":
		return true
	default:
		return false
	}
}

// semanticClickSupported enforces the pointer-click contract on a semantic
// backend: only a left single click can be represented as Invoke/DOM click.
// Right/middle and repeated clicks must not silently degrade to a left single
// click, so they stay structured-unsupported (a caller can use desk_input for
// coordinate-based pointer actions).
func semanticClickSupported(action *actAction) bool {
	if action.Type != "click" {
		return true
	}
	if action.Button != "" && action.Button != "left" {
		return false
	}
	if action.ClickCount != nil && *action.ClickCount != 1 {
		return false
	}
	return true
}

func (s *Server) fallbackAllowed(pinned profile.PinnedProfile, category string) bool {
	if category == "" || pinned.Fallback == nil {
		return false
	}
	for _, declared := range pinned.Fallback.On {
		if declared == category {
			return true
		}
	}
	return false
}

// fallbackTargetAllowed refuses to reinterpret a changed/missing ref as a
// coordinate click on the old snapshot bounds. An element_missing ref requires a
// fresh observe; falling through to desk_input could click whatever now occupies
// those coordinates.
func fallbackTargetAllowed(category string, next actionCandidate, action *actAction) bool {
	if category == "element_missing" && next.Backend == profile.ActDeskInput &&
		action.Target != nil && action.Target.Kind == "ref" {
		return false
	}
	return true
}

// executeCandidates runs the primary backend and, only for a pre-injection
// failure whose category the Profile declares, the next expressible backend.
// A delivered or uncertain attempt is never retried.
func (s *Server) executeCandidates(ctx context.Context, record *snapshotRecord, pinned profile.PinnedProfile, candidates []actionCandidate, action *actAction, state *actionState, includeFrames bool) *actExecution {
	started := s.now()
	var (
		beforePixels []byte
		beforeBounds desktop.Rect
		captureErr   error
		before       map[string]any
	)
	captureBefore := func() {
		beforePixels, beforeBounds, captureErr = s.capturePixels(record.CaptureBounds)
		before = map[string]any{
			"snapshot_id":      record.ID,
			"snapshot_version": record.Version,
			"frame":            nil,
		}
		if includeFrames && record.Frame != nil && record.Frame.Mode == "file" {
			before["frame"] = record.Frame.wire()
		}
		if captureErr != nil {
			captureErr = fmt.Errorf("before capture: %w", captureErr)
		}
	}
	captureBefore()

	attempts := make([]map[string]any, 0, len(candidates)-1)
	var plan *actionPlan
	if action.Target != nil && action.Target.Kind == "ref" {
		plan = &actionPlan{ref: action.Target.Ref, semanticProvider: candidates[0].Provider}
	}
	lastBackend := candidates[0].Backend
	lastProvider := candidates[0].Provider

	elapsed := func() int64 { return s.now().Sub(started).Milliseconds() }

	finishCancelled := func(reason string, injected, released bool, releaseErr error) *actExecution {
		afterPixels, afterBounds, afterCaptureErr := s.capturePixels(record.CaptureBounds)
		after := s.storeAfter(record, pinned, afterPixels, afterBounds, afterCaptureErr, includeFrames)
		if afterCaptureErr != nil {
			captureErr = combineCaptureErrors(captureErr, afterCaptureErr)
		}
		delivery := "not_delivered"
		if injected {
			delivery = "delivery_uncertain"
		}
		receipt := s.cancelledReceiptWith(record, pinned, lastBackend, action, plan, reason, before, after, captureErr, delivery, elapsed(), released)
		attachReleaseError(receipt, releaseErr)
		attachAttempts(receipt, attempts)
		return &actExecution{receipt: receipt}
	}

	finishSuccess := func() *actExecution {
		state.markInjected()
		state.markReleased()
		afterPixels, afterBounds, afterCaptureErr := s.capturePixels(record.CaptureBounds)
		after := s.storeAfter(record, pinned, afterPixels, afterBounds, afterCaptureErr, includeFrames)
		if afterCaptureErr != nil {
			captureErr = combineCaptureErrors(captureErr, afterCaptureErr)
		}
		verification := verifyAction(s, record, pinned, action, beforePixels, afterPixels, beforeBounds, afterBounds, captureErr)
		receipt := s.actionReceipt(record, pinned, lastBackend, lastProvider, action, plan, before, after, verification, nil, true, elapsed(), true)
		attachAttempts(receipt, attempts)
		return &actExecution{receipt: receipt}
	}

	canFallback := func(category string, index int) bool {
		return index+1 < len(candidates) &&
			s.fallbackAllowed(pinned, category) &&
			fallbackTargetAllowed(category, candidates[index+1], action)
	}
	finishAbort := func(failure *apiError) *actExecution {
		attachAttemptsToError(failure, attempts)
		return &actExecution{abort: failure}
	}

	for index, candidate := range candidates {
		lastBackend = candidate.Backend
		lastProvider = candidate.Provider
		if reason := actionCancellationReason(ctx, state); reason != "" {
			return finishCancelled(reason, state.injectedValue(), state.releasedValue(), nil)
		}

		switch candidate.Backend {
		case profile.ActUIAPattern, profile.ActCDP:
			attempt := s.executeSemanticAttempt(ctx, record, pinned, candidate, action)
			plan = attempt.plan
			if reason := actionCancellationReason(ctx, state); reason != "" {
				if attempt.injected {
					state.markInjected()
				}
				released := false
				var releaseErr error
				if s.input.Available() {
					releaseErr = s.input.ReleaseAll()
					if releaseErr == nil {
						state.markReleased()
						released = true
					}
				}
				return finishCancelled(reason, attempt.injected, released, releaseErr)
			}
			if attempt.apiErr == nil {
				return finishSuccess()
			}
			if attempt.injected {
				state.markInjected()
				state.markReleased()
				afterPixels, afterBounds, afterCaptureErr := s.capturePixels(record.CaptureBounds)
				after := s.storeAfter(record, pinned, afterPixels, afterBounds, afterCaptureErr, includeFrames)
				if afterCaptureErr != nil {
					captureErr = combineCaptureErrors(captureErr, afterCaptureErr)
				}
				verification := actVerification{kind: "none", detail: map[string]any{}}
				if captureErr != nil {
					verification.detail["capture_error"] = captureErr.Error()
				}
				receipt := s.actionReceipt(record, pinned, lastBackend, lastProvider, action, plan, before, after, verification, attempt.apiErr, true, elapsed(), true)
				attachAttempts(receipt, attempts)
				return &actExecution{receipt: receipt}
			}
			category := macroCategory(attempt.apiErr.Code, attempt.apiErr)
			if canFallback(category, index) {
				attempts = append(attempts, attemptSummary(candidate, attempt.apiErr))
				continue
			}
			if attempt.apiErr.Code == "timeout" {
				verification := actVerification{kind: "none", detail: map[string]any{}}
				if captureErr != nil {
					verification.detail["capture_error"] = captureErr.Error()
				}
				receipt := s.preInjectionFailureReceipt(record, pinned, lastBackend, lastProvider, action, plan, before, verification, attempt.apiErr, elapsed(), attempts)
				return &actExecution{receipt: receipt}
			}
			state.markReleased()
			return finishAbort(attempt.apiErr)

		case profile.ActDeskInput:
			if !s.input.Available() {
				failure := backendUnavailable("desk_input", "desk input is not available on this platform", errors.New("unsupported"))
				if canFallback("unsupported", index) {
					attempts = append(attempts, attemptSummary(candidate, failure))
					continue
				}
				return finishAbort(failure)
			}
			nextPlan, failure := planAction(record, action)
			if failure != nil {
				if canFallback(macroCategory(failure.Code, failure), index) {
					attempts = append(attempts, attemptSummary(candidate, failure))
					continue
				}
				return finishAbort(failure)
			}
			activated, failure := s.prepareForeground(record, pinned, action)
			if failure != nil {
				if canFallback(macroCategory(failure.Code, failure), index) {
					attempts = append(attempts, attemptSummary(candidate, failure))
					continue
				}
				return finishAbort(failure)
			}
			nextPlan.windowActivated = activated
			plan = nextPlan
			// Activation itself changes pixels. Capture the before frame only
			// after prepareForeground so a pixel_changed expectation cannot be
			// satisfied by Desk's own window activation.
			captureBefore()
			if reason := actionCancellationReason(ctx, state); reason != "" {
				return finishCancelled(reason, false, state.releasedValue(), nil)
			}
			if action.Type == "type_text" || action.Type == "press" || action.Type == "hotkey" {
				if !s.desktop.IsForeground(record.Target.ID) {
					failure := inputDeniedForeground("the target window must remain foreground for keyboard input")
					if canFallback("input_denied", index) {
						attempts = append(attempts, attemptSummary(candidate, failure))
						continue
					}
					return finishAbort(failure)
				}
			}
			injected, actionErr := s.injectDeskAction(ctx, record, action, plan)
			if injected {
				state.markInjected()
			}
			releaseErr := s.input.ReleaseAll()
			if releaseErr == nil {
				state.markReleased()
			}
			if reason := actionCancellationReason(ctx, state); reason != "" {
				return finishCancelled(reason, injected || state.injectedValue(), releaseErr == nil, releaseErr)
			}
			if actionErr != nil && !injected {
				failure := inputFailure(actionErr)
				if failure == nil {
					var injection *desktop.InjectionError
					if errors.As(actionErr, &injection) {
						failure = invalidArgument(injection.Error())
					} else {
						failure = internalError("the action failed before injection")
					}
				}
				if canFallback(macroCategory(failure.Code, failure), index) {
					attempts = append(attempts, attemptSummary(candidate, failure))
					continue
				}
				return finishAbort(failure)
			}
			afterPixels, afterBounds, afterCaptureErr := s.capturePixels(record.CaptureBounds)
			after := s.storeAfter(record, pinned, afterPixels, afterBounds, afterCaptureErr, includeFrames)
			if afterCaptureErr != nil {
				captureErr = combineCaptureErrors(captureErr, afterCaptureErr)
			}
			verification := verifyAction(s, record, pinned, action, beforePixels, afterPixels, beforeBounds, afterBounds, captureErr)
			receipt := s.actionReceipt(record, pinned, candidate.Backend, "desk_input", action, plan, before, after, verification, actionErr, injected, elapsed(), state.releasedValue())
			attachReleaseError(receipt, releaseErr)
			attachAttempts(receipt, attempts)
			return &actExecution{receipt: receipt}

		default:
			return finishAbort(unsupportedCapability("the backend is not implemented", backendProvider(candidate.Backend)))
		}
	}
	return finishAbort(internalError("no action backend was attempted"))
}

// semanticAttempt is the outcome of one UIA/CDP backend call before delivery
// and verification are evaluated.
type semanticAttempt struct {
	apiErr   *apiError
	injected bool
	plan     *actionPlan
	started  bool
}

func (s *Server) executeSemanticAttempt(ctx context.Context, record *snapshotRecord, pinned profile.PinnedProfile, candidate actionCandidate, action *actAction) semanticAttempt {
	plan := &actionPlan{ref: action.Target.Ref, semanticProvider: candidate.Provider}
	element, failure := semanticElementForRef(record, action.Target.Ref)
	if failure != nil {
		return semanticAttempt{apiErr: failure, plan: plan}
	}
	plan.sensitive = element.Sensitive
	plan.frameID = element.FrameID
	if element.Bounds != nil {
		if rect, rectFailure := resolveRect(record.CaptureBounds, "normalized_0_1", element.Bounds.X, element.Bounds.Y, element.Bounds.W, element.Bounds.H); rectFailure == nil {
			plan.resolved = &rect
		}
	}
	if failure := s.checkSemanticTarget(record, pinned); failure != nil {
		return semanticAttempt{apiErr: failure, plan: plan}
	}
	if ctx.Err() != nil {
		// Cancelled/stopped before any Pattern/DOM call: no side effect to
		// report, so the caller can return delivery=not_delivered.
		return semanticAttempt{apiErr: semanticTimeout(candidate.Provider), plan: plan}
	}

	var (
		result *actionResult
		err    error
	)
	started := true
	switch candidate.Backend {
	case profile.ActUIAPattern:
		if s.uia == nil || !s.uia.ActionsAvailable() {
			return semanticAttempt{apiErr: backendUnavailable(profile.ObserveUIA, "the UIA action backend is unavailable", errors.New("unsupported")), plan: plan}
		}
		amount := 1
		if action.Amount != nil {
			amount = *action.Amount
		}
		response, executeErr := s.uia.Execute(ctx, uia.ActionRequest{
			WindowID:  record.Target.ID,
			Ref:       element.Ref,
			Index:     element.Index,
			Action:    action.Type,
			Pattern:   action.Pattern,
			Text:      action.Text,
			Direction: action.Direction,
			Amount:    amount,
			Expected: uia.ActionIdentity{
				Role:         element.Role,
				Name:         element.Name,
				AutomationID: element.AutomationID,
				ClassName:    element.ClassName,
				Sensitive:    element.Sensitive,
			},
		})
		result, err = convertUIAResult(response), executeErr
	case profile.ActCDP:
		if s.cdp == nil || !s.cdp.ActionsAvailable() {
			return semanticAttempt{apiErr: backendUnavailable(profile.ObserveCDP, "the CDP action backend is unavailable", errors.New("unsupported")), plan: plan}
		}
		handle := record.Semantic.handleForProvider(profile.ObserveCDP)
		if handle == nil || handle.WebSocketURL == "" {
			return semanticAttempt{apiErr: backendUnavailable(profile.ObserveCDP, "the CDP target is no longer attached", errors.New("unsupported")), plan: plan}
		}
		response, executeErr := s.cdp.Execute(ctx, cdp.ActionRequest{
			Handle:    *handle,
			FrameID:   element.FrameID,
			Ref:       element.Ref,
			Ordinal:   element.Ordinal,
			Action:    action.Type,
			Pattern:   action.Pattern,
			Text:      action.Text,
			Direction: action.Direction,
			Amount:    actionAmount(action),
			Expected: cdp.ActionIdentity{
				Role:      element.Role,
				Name:      element.Name,
				Sensitive: element.Sensitive,
			},
		})
		result, err = convertCDPResult(response), executeErr
	default:
		return semanticAttempt{apiErr: unsupportedCapability("the backend cannot express this ref action", candidate.Provider), plan: plan}
	}

	if err != nil {
		failure := semanticActionError(candidate.Provider, err)
		injected := result != nil && result.Injected
		if failure.Code == "timeout" && started && result == nil {
			// UIA cannot report whether a timed-out COM call reached the Pattern
			// method, so treat it as possibly injected. CDP reports an explicit
			// result (Injected=false before the expression, true after it).
			injected = true
		}
		return semanticAttempt{apiErr: failure, injected: injected, plan: plan, started: started}
	}
	if result == nil {
		return semanticAttempt{apiErr: internalError("the semantic backend returned no result"), plan: plan, started: started}
	}
	plan.semanticPattern = result.Pattern
	return semanticAttempt{injected: result.Injected, plan: plan, started: started}
}

// actionResult is the provider-neutral result of one semantic call.
type actionResult struct {
	Injected bool
	Pattern  string
	Detail   map[string]any
}

func convertUIAResult(result *uia.ActionResult) *actionResult {
	if result == nil {
		return nil
	}
	return &actionResult{Injected: result.Injected, Pattern: result.Pattern, Detail: result.Detail}
}

func convertCDPResult(result *cdp.ActionResult) *actionResult {
	if result == nil {
		return nil
	}
	return &actionResult{Injected: result.Injected, Pattern: result.Pattern, Detail: result.Detail}
}

func actionAmount(action *actAction) int {
	if action.Amount != nil {
		return *action.Amount
	}
	return 1
}

// checkSemanticTarget verifies the target window is still the same window and,
// when the Profile requires it, still foreground. It never activates a window
// and never moves focus for a semantic action.
func (s *Server) checkSemanticTarget(record *snapshotRecord, pinned profile.PinnedProfile) *apiError {
	if record.Target.ID == 0 {
		return staleSnapshot("window_closed")
	}
	current, err := s.desktop.WindowByID(record.Target.ID)
	if err != nil {
		return staleSnapshot("window_closed")
	}
	if current.PID != record.Target.PID || current.Bounds != record.Target.Bounds ||
		current.DPI != record.Target.DPI || current.Scale != record.Target.Scale {
		return staleSnapshot("geometry_changed")
	}
	foregroundOnly := pinned.Constraints != nil && pinned.Constraints.ForegroundOnly != nil && *pinned.Constraints.ForegroundOnly
	if foregroundOnly && !s.desktop.IsForeground(record.Target.ID) {
		return inputDeniedForeground("the target window must be foreground for this action")
	}
	return nil
}

func semanticTimeout(provider string) *apiError {
	failure := newAPIError(http.StatusOK, "timeout", "the semantic action did not finish before its timeout")
	failure.Details["provider"] = provider
	failure.Details["stage"] = "before_injection"
	return failure
}

func semanticActionError(provider string, err error) *apiError {
	switch {
	case errors.Is(err, uia.ErrNoTarget) || errors.Is(err, cdp.ErrNoTarget):
		failure := staleSnapshot("element_unavailable")
		failure.Details["provider"] = provider
		return failure
	case errors.Is(err, uia.ErrAccessDenied):
		return backendUnavailable(provider, "access to the target element is denied", err)
	case errors.Is(err, uia.ErrUnavailable), errors.Is(err, cdp.ErrUnavailable),
		errors.Is(err, cdp.ErrNotLoopback), errors.Is(err, cdp.ErrPayloadTooLarge):
		return backendUnavailable(provider, "the semantic action backend is unavailable", err)
	case errors.Is(err, uia.ErrNotSupported), errors.Is(err, cdp.ErrNotSupported):
		return unsupportedCapability("the semantic backend cannot express this action", provider)
	case errors.Is(err, uia.ErrTimeout), errors.Is(err, cdp.ErrTimeout):
		return semanticTimeout(provider)
	case errors.Is(err, uia.ErrProtocol), errors.Is(err, cdp.ErrProtocol):
		return backendUnavailable(provider, "the semantic action backend failed", err)
	default:
		return internalError("the semantic action failed")
	}
}

// actionCancellationReason returns a stop/takeover/cancel reason when the
// action must stop between backends. A clean context is not a cancellation.
func actionCancellationReason(ctx context.Context, state *actionState) string {
	if reason, _, _ := state.snapshot(); reason != "" {
		return reason
	}
	if ctx.Err() != nil {
		return cancellationReason(ctx, state)
	}
	return ""
}

func (s *Server) preInjectionFailureReceipt(record *snapshotRecord, pinned profile.PinnedProfile, backend, provider string, action *actAction, plan *actionPlan, before map[string]any, verification actVerification, failure *apiError, elapsedMS int64, attempts []map[string]any) map[string]any {
	receipt := s.baseActReceipt(record, pinned, backend, action, plan, before, nil, verification, elapsedMS, false)
	receipt["ok"] = false
	receipt["effect"] = "unverifiable"
	receipt["delivery"] = "not_delivered"
	receipt["retryable"] = false
	details := map[string]any{
		"stage":    "before_injection",
		"released": false,
	}
	for key, value := range failure.Details {
		details[key] = value
	}
	if provider != "" {
		details["provider"] = provider
	}
	receipt["error"] = map[string]any{
		"code":      failure.Code,
		"category":  macroCategory(failure.Code, failure),
		"message":   failure.Message,
		"retryable": false,
		"details":   details,
	}
	attachAttempts(receipt, attempts)
	return receipt
}

func attemptSummary(candidate actionCandidate, failure *apiError) map[string]any {
	summary := map[string]any{
		"backend":  candidate.Backend,
		"code":     failure.Code,
		"category": macroCategory(failure.Code, failure),
	}
	if candidate.Provider != "" {
		summary["provider"] = candidate.Provider
	}
	return summary
}

func attachAttempts(receipt map[string]any, attempts []map[string]any) {
	if len(attempts) == 0 || receipt == nil {
		return
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail == nil {
		detail = map[string]any{}
		receipt["detail"] = detail
	}
	detail["attempts"] = attempts
}

// attachAttemptsToError keeps prior backend attempts visible when a pre-injection
// abort is returned as a 4xx/5xx envelope (which has no receipt.detail).
func attachAttemptsToError(failure *apiError, attempts []map[string]any) {
	if failure == nil || len(attempts) == 0 {
		return
	}
	if failure.Details == nil {
		failure.Details = map[string]any{}
	}
	failure.Details["attempts"] = attempts
}

// actionState accessors used by the fallback loop.
func (a *actionState) injectedValue() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.injected
}

func (a *actionState) releasedValue() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.released
}
