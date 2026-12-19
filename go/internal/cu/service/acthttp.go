package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/macro"
	"github.com/jixoai/desk/go/internal/cu/profile"
)

type actRequest struct {
	RequestID       string         `json:"request_id"`
	TaskID          string         `json:"task_id"`
	IdempotencyKey  string         `json:"idempotency_key"`
	SnapshotID      string         `json:"snapshot_id"`
	SnapshotVersion *int64         `json:"snapshot_version"`
	ProfileID       string         `json:"profile_id"`
	Backend         string         `json:"backend"`
	Action          *actAction     `json:"action"`
	TimeoutMS       *int           `json:"timeout_ms"`
	Options         *actReqOptions `json:"options"`
}

type actReqOptions struct {
	IncludeFrames bool `json:"include_frames"`
}

type actAction struct {
	Type        string          `json:"type"`
	Target      *actTarget      `json:"target"`
	Button      string          `json:"button"`
	ClickCount  *int            `json:"click_count"`
	Text        string          `json:"text"`
	Keys        []string        `json:"keys"`
	Direction   string          `json:"direction"`
	Amount      *int            `json:"amount"`
	From        *actPoint       `json:"from"`
	To          *actPoint       `json:"to"`
	DurationMS  *int            `json:"duration_ms"`
	Expectation *expectation    `json:"expectation"`
	Macro       json.RawMessage `json:"macro"`
	Pattern     string          `json:"pattern"`
}

type actTarget struct {
	Kind  string   `json:"kind"`
	Ref   string   `json:"ref"`
	Space string   `json:"space"`
	X     *float64 `json:"x"`
	Y     *float64 `json:"y"`
	W     *float64 `json:"w"`
	H     *float64 `json:"h"`
}

type actPoint struct {
	Space string   `json:"space"`
	X     *float64 `json:"x"`
	Y     *float64 `json:"y"`
}

type expectation struct {
	Kind       string   `json:"kind"`
	WindowID   *uint64  `json:"window_id"`
	Field      string   `json:"field"`
	Equals     *string  `json:"equals"`
	Ref        string   `json:"ref"`
	State      string   `json:"state"`
	BBox       *actRect `json:"bbox"`
	MinChanged *float64 `json:"min_changed_ratio"`
}

type actRect struct {
	Space string  `json:"space"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
}

func (s *Server) handleAct(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	token, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if failure := requireScope(token, auth.ScopeAct); failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	body, failure := decodeBody(w, r, []string{
		"request_id", "task_id", "idempotency_key", "snapshot_id", "snapshot_version",
		"profile_id", "backend", "action", "timeout_ms", "options",
	})
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	requestIDValue, failure := requestID(body.Fields, true)
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}

	var request actRequest
	encoded, err := json.Marshal(body.Fields)
	if err != nil {
		writeAPIError(w, requestIDValue, invalidArgument("request body cannot be decoded"))
		return
	}
	if err := decodeStrict(encoded, &request); err != nil {
		writeAPIError(w, requestIDValue, invalidArgument("request body is invalid: "+err.Error()))
		return
	}
	request.TaskID = strings.TrimSpace(request.TaskID)
	if len(request.TaskID) == 0 || len(request.TaskID) > 128 {
		writeAPIError(w, requestIDValue, invalidArgument("task_id is required (1..128 characters)"))
		return
	}
	request.IdempotencyKey = strings.TrimSpace(request.IdempotencyKey)
	if !validActKey(request.IdempotencyKey) {
		writeAPIError(w, requestIDValue, invalidArgument("idempotency_key must be 8..128 characters"))
		return
	}
	request.SnapshotID = strings.TrimSpace(request.SnapshotID)
	if request.SnapshotID == "" {
		writeAPIError(w, requestIDValue, invalidArgument("snapshot_id is required"))
		return
	}
	if request.SnapshotVersion != nil && *request.SnapshotVersion < 1 {
		writeAPIError(w, requestIDValue, invalidArgument("snapshot_version must be a positive integer"))
		return
	}
	if _, exists := body.Fields["action"]; !exists || request.Action == nil {
		writeAPIError(w, requestIDValue, invalidArgument("action is required"))
		return
	}
	if failure := validateActAction(request.Action); failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	timeoutMS := 15000
	maxTimeoutMS := 60000
	if request.Action.Type == "macro" {
		timeoutMS = 30000
		maxTimeoutMS = 120000
	}
	if request.TimeoutMS != nil {
		timeoutMS = *request.TimeoutMS
	}
	if timeoutMS < 1 || timeoutMS > maxTimeoutMS {
		writeAPIError(w, requestIDValue, invalidArgument(fmt.Sprintf("timeout_ms must be between 1 and %d for this action", maxTimeoutMS)))
		return
	}
	includeFrames := request.Options != nil && request.Options.IncludeFrames

	// Begin the idempotent mutation before any state checks that touch input.
	m, proceed := s.beginMutation(w, r, token, body, requestIDValue)
	if !proceed {
		return
	}
	abort := func(failure *apiError) { s.abortMutation(w, requestIDValue, m, failure) }

	if s.Stopped() {
		abort(stoppedError())
		return
	}
	if s.ownership.TakeoverActive() {
		abort(userTakeoverError())
		return
	}
	record, ok := s.snapshots.get(request.SnapshotID)
	if !ok {
		abort(staleSnapshot("snapshot_expired"))
		return
	}
	if request.SnapshotVersion != nil && *request.SnapshotVersion != record.Version {
		abort(staleSnapshot("snapshot_version_mismatch"))
		return
	}
	if failure := s.checkSnapshotGeneration(r.Context(), record); failure != nil {
		abort(failure)
		return
	}
	if !s.desktop.Available() {
		abort(backendUnavailable("pixel", "the desktop provider is not available", errors.New("unsupported")))
		return
	}

	pinned, failure := s.actProfile(request.TaskID, request.ProfileID, record)
	if failure != nil {
		abort(failure)
		return
	}
	// Validate the ref namespace before backend routing: an unimplemented
	// backend must not turn a stale cross-snapshot ref into a generic 400.
	// This stays after profile pinning so the pre-existing 400/409 priorities
	// (invalid action, profile mismatch) are unchanged.
	if failure := semanticRefFailure(record, request.Action); failure != nil {
		abort(failure)
		return
	}
	backend, failure := chooseBackend(record, pinned, request.Backend, request.Action)
	if failure != nil {
		abort(failure)
		return
	}

	var (
		macroDoc    *macro.Document
		macroValues macro.Values
		plan        *actionPlan
	)
	if backend == profile.ActDeskMacro {
		if !s.input.Available() {
			abort(backendUnavailable("desk_macro", "desk input is not available on this platform", errors.New("unsupported")))
			return
		}
		document, values, failure := s.prepareMacro(request.Action)
		if failure != nil {
			abort(failure)
			return
		}
		macroDoc = &document
		macroValues = values
	} else {
		if backend == profile.ActDeskInput && !s.input.Available() {
			abort(backendUnavailable("desk_input", "desk input is not available on this platform", errors.New("unsupported")))
			return
		}
		if request.Action.Type == "press" || request.Action.Type == "hotkey" {
			if validator, ok := s.input.(desktop.KeyValidator); ok {
				if err := validator.ValidateKeys(request.Action.Keys); err != nil {
					abort(invalidArgument(err.Error()))
					return
				}
			}
		}
		plan, failure = planAction(record, request.Action)
		if failure != nil {
			abort(failure)
			return
		}
	}

	holder, failure := s.ownership.AcquireAI(token.ID)
	if failure != nil {
		abort(failure)
		return
	}
	defer s.ownership.ReleaseAI(holder)

	windowActivated := false
	if macroDoc == nil {
		windowActivated, failure = s.prepareForeground(record, pinned, request.Action)
		if failure != nil {
			abort(failure)
			return
		}
		plan.windowActivated = windowActivated
	}

	state := &actionState{}
	execCtx, cancelExec := context.WithTimeout(r.Context(), time.Duration(timeoutMS)*time.Millisecond)
	defer cancelExec()
	active := &activeAction{
		ID:      requestIDValue,
		TokenID: token.ID,
		State:   state,
		Cancel: func(reason string) {
			state.setReason(reason)
			cancelExec()
		},
	}
	if !s.actions.register(active) {
		abort(newAPIError(http.StatusConflict, "idempotency_conflict",
			"request_id is already bound to another action"))
		return
	}
	defer s.actions.discard(active)
	// Re-check the gates after registration: a stop/takeover that arrived while
	// the target was being prepared must cancel this action instead of letting
	// it start with a stale decision.
	if s.Stopped() {
		active.Cancel("stopped")
	} else if s.ownership.TakeoverActive() {
		active.Cancel("user_takeover")
	}

	resultCh := make(chan *actExecution, 1)
	go func() {
		if macroDoc != nil {
			resultCh <- s.executeMacro(execCtx, record, pinned, *macroDoc, macroValues, request.Action, state, includeFrames)
			return
		}
		resultCh <- s.executeAct(execCtx, record, pinned, backend, request.Action, plan, state, includeFrames)
	}()

	select {
	case result := <-resultCh:
		if result.abort != nil {
			s.actions.discard(active)
		} else {
			s.actions.finish(active)
		}
		s.finishAct(w, m, token, pinned, result)
	case <-r.Context().Done():
		// The client disconnected: treat it as an implicit cancel, but still
		// store the terminal receipt so the same key cannot inject twice.
		state.setReason("disconnect")
		cancelExec()
		result := <-resultCh
		if result.abort != nil {
			s.actions.discard(active)
			_ = s.idem.Abort(token.ID, m.key)
			return
		}
		s.actions.finish(active)
		if result.receipt != nil {
			assignActID(result.receipt, requestIDValue)
			response, receiptErr := json.Marshal(result.receipt)
			if receiptErr == nil {
				_ = s.idem.Complete(token.ID, m.key, http.StatusOK, response, []string{pinned.ProfileID})
			}
		}
	}
}

func validActKey(key string) bool {
	length := len([]rune(strings.TrimSpace(key)))
	return length >= 8 && length <= 128
}

func (s *Server) finishAct(w http.ResponseWriter, m *mutation, token auth.Token, pinned profile.PinnedProfile, result *actExecution) {
	if result.abort != nil {
		s.abortMutation(w, m.requestID, m, result.abort)
		return
	}
	assignActID(result.receipt, m.requestID)
	s.completeMutation(w, m, http.StatusOK, result.receipt, []string{pinned.ProfileID})
}

func assignActID(receipt map[string]any, id string) {
	if receipt == nil {
		return
	}
	receipt["request_id"] = id
	receipt["action_id"] = id
}

// generationCheckTimeout bounds one contributor's read-only generation
// re-check. Each contributor gets its own budget so a slow first provider in a
// composed snapshot cannot starve the later ones.
const generationCheckTimeout = 2 * time.Second

// checkSnapshotGeneration invalidates a semantic snapshot after navigation
// (CDP frame-tree change) or a UIA root/tree replacement. Every contributing
// provider is re-checked in declaration order; a provider that can no longer
// confirm the generation fails closed, so a composed snapshot is never used to
// inject input when any of its providers changed or became unavailable. A
// profile without a semantic provider is unaffected.
func (s *Server) checkSnapshotGeneration(ctx context.Context, record *snapshotRecord) *apiError {
	if record == nil || len(record.Generations) == 0 {
		return nil
	}
	for _, generationRef := range record.Generations {
		if failure := s.checkOneGeneration(ctx, generationRef); failure != nil {
			return failure
		}
	}
	return nil
}

func (s *Server) checkOneGeneration(ctx context.Context, generationRef semanticGeneration) *apiError {
	provider := generationRef.Provider
	checkCtx, cancel := context.WithTimeout(ctx, generationCheckTimeout)
	defer cancel()
	var (
		generation string
		expected   string
		err        error
	)
	switch provider {
	case profile.ObserveCDP:
		if s.cdp == nil || generationRef.CDP == nil {
			return staleSemanticGeneration("semantic_generation_unavailable", provider)
		}
		expected = generationRef.CDP.Generation
		generation, err = s.cdp.Generation(checkCtx, *generationRef.CDP)
	case profile.ObserveUIA:
		if s.uia == nil || generationRef.UIA == nil {
			return staleSemanticGeneration("semantic_generation_unavailable", provider)
		}
		expected = generationRef.UIA.Generation
		generation, err = s.uia.Generation(checkCtx, *generationRef.UIA)
	default:
		return nil
	}
	if err != nil {
		s.logger.Warn("semantic snapshot generation check failed",
			"provider", provider, "err", err)
		return staleSemanticGeneration("semantic_generation_unavailable", provider)
	}
	if generation != expected {
		return staleSemanticGeneration("semantic_generation_changed", provider)
	}
	return nil
}

func staleSemanticGeneration(reason, provider string) *apiError {
	failure := staleSnapshot(reason)
	failure.Details["provider"] = provider
	return failure
}

func (s *Server) actProfile(taskID, assertedID string, record *snapshotRecord) (profile.PinnedProfile, *apiError) {
	pinned, exists := s.profiles.TaskPin(taskID)
	if !exists {
		value, err := s.profiles.PinTask(taskID, record.TargetIdentity)
		if err != nil {
			return profile.PinnedProfile{}, profileError(err)
		}
		pinned = value
	}
	if pinned.ProfileID != record.Profile.ID || pinned.Version != record.Profile.Version {
		failure := staleSnapshot("profile_version_changed")
		failure.Details["snapshot_profile_id"] = record.Profile.ID
		failure.Details["pinned_profile_id"] = pinned.ProfileID
		return profile.PinnedProfile{}, failure
	}
	if pinned.Match != nil && profile.Score(*pinned.Match, record.TargetIdentity) == nil {
		failure := newAPIError(http.StatusConflict, "profile_mismatch",
			"the snapshot target does not match the pinned profile")
		failure.Details["reason"] = "target_does_not_match_pin"
		failure.Details["pinned_profile_id"] = pinned.ProfileID
		return profile.PinnedProfile{}, failure
	}
	if assertedID != "" && assertedID != pinned.ProfileID {
		failure := newAPIError(http.StatusConflict, "profile_mismatch", "profile_id does not match the task pin")
		failure.Details["pinned_profile_id"] = pinned.ProfileID
		return profile.PinnedProfile{}, failure
	}
	return pinned, nil
}

func chooseBackend(record *snapshotRecord, pinned profile.PinnedProfile, requested string, action *actAction) (string, *apiError) {
	requires := requiredBackend(action.Type)
	if requires == "" {
		return "", invalidArgument("unsupported action type " + action.Type)
	}
	if requested != "" && requested != "auto" {
		// Explicit backend requests must also follow the ref's provider. A CDP
		// ref cannot be attributed to uia_pattern/desk_input, and a UIA ref
		// cannot be attributed to cdp.
		if refProvider := refProviderForAction(record, action); refProvider != "" {
			wanted := semanticBackendForProvider(refProvider)
			if wanted == "" || requested != wanted {
				return "", unsupportedCapability("the requested backend cannot express this ref target", refProvider)
			}
			if !containsString(pinned.Act, requested) {
				failure := newAPIError(http.StatusForbidden, "backend_not_allowed", "the requested backend is not in the pinned profile act chain")
				failure.Details["backend"] = requested
				failure.Details["provider"] = refProvider
				return "", failure
			}
			return requested, nil
		}
		if !containsString(pinned.Act, requested) {
			failure := newAPIError(http.StatusForbidden, "backend_not_allowed", "the requested backend is not in the pinned profile act chain")
			failure.Details["backend"] = requested
			return "", failure
		}
		if requested != requires {
			return "", unsupportedCapability("the requested backend cannot express this action", backendProvider(requested))
		}
		return requested, nil
	}

	// A ref target belongs to the semantic provider that minted it. The
	// semantic action backends are not implemented in this slice, so the
	// failure is attributed to that provider instead of guessing uia_pattern /
	// desk_input from the high-level action type.
	if refProvider := refProviderForAction(record, action); refProvider != "" {
		return "", unsupportedCapability("ref targets require the semantic action backend, which is not implemented in this slice", refProvider)
	}

	switch requires {
	case profile.ActDeskInput:
		if containsString(pinned.Act, profile.ActDeskInput) {
			return profile.ActDeskInput, nil
		}
		return "", unsupportedCapability("the pinned profile act chain does not include desk_input", "desk_input")
	case profile.ActUIAPattern:
		if !containsString(pinned.Observe, profile.ObserveUIA) {
			return "", unsupportedCapability("uia_pattern requires the uia observer in the profile", "uia")
		}
		if !containsString(pinned.Act, profile.ActUIAPattern) {
			return "", unsupportedCapability("the pinned profile act chain does not include uia_pattern", "uia")
		}
		return "", unsupportedCapability("the UIA action backend is not implemented in this slice", "uia")
	case profile.ActCDP:
		return "", unsupportedCapability("the CDP action backend is not implemented in this slice", "cdp")
	case profile.ActDeskMacro:
		if containsString(pinned.Act, profile.ActDeskMacro) {
			return profile.ActDeskMacro, nil
		}
		return "", unsupportedCapability("the pinned profile act chain does not include desk_macro", "desk_macro")
	default:
		return "", unsupportedCapability("no action backend can express this action", requires)
	}
}

func refProviderForAction(record *snapshotRecord, action *actAction) string {
	if record == nil || record.Semantic == nil || action == nil || action.Target == nil || action.Target.Kind != "ref" {
		return ""
	}
	return record.Semantic.providerForRef(action.Target.Ref)
}

func semanticBackendForProvider(provider string) string {
	switch provider {
	case profile.ObserveUIA:
		return profile.ActUIAPattern
	case profile.ObserveCDP:
		return profile.ActCDP
	default:
		return ""
	}
}

func backendProvider(backend string) string {
	switch backend {
	case profile.ActUIAPattern:
		return "uia"
	case profile.ActCDP:
		return "cdp"
	case profile.ActDeskMacro:
		return "desk_macro"
	default:
		return "desk_input"
	}
}

func requiredBackend(actionType string) string {
	switch actionType {
	case "click", "type_text", "press", "hotkey", "scroll", "drag":
		return profile.ActDeskInput
	case "set_value", "invoke":
		return profile.ActUIAPattern
	case "macro":
		return profile.ActDeskMacro
	default:
		return ""
	}
}

func validateActAction(action *actAction) *apiError {
	switch action.Type {
	case "click":
		if action.Target == nil {
			return invalidArgument("click requires a target")
		}
		switch action.Button {
		case "", "left", "right", "middle":
		default:
			return invalidArgument(`click.button must be "left", "right" or "middle"`)
		}
		if action.ClickCount != nil && (*action.ClickCount < 1 || *action.ClickCount > 3) {
			return invalidArgument("click.click_count must be between 1 and 3")
		}
		if action.Text != "" || len(action.Keys) > 0 || action.Direction != "" || action.From != nil || action.To != nil {
			return invalidArgument("click does not accept text, keys, direction, from or to")
		}
	case "set_value":
		if action.Target == nil || action.Target.Kind != "ref" {
			return invalidArgument("set_value requires a ref target")
		}
		if action.Text == "" {
			return invalidArgument("set_value requires text")
		}
	case "type_text":
		if action.Text == "" {
			return invalidArgument("type_text requires non-empty text")
		}
		if len(action.Text) > 64<<10 {
			return invalidArgument("type_text text exceeds 64 KiB")
		}
		if action.Target != nil && action.Target.Kind == "ref" {
			return unsupportedCapability("ref targets require the semantic observer", "uia")
		}
		if len(action.Keys) > 0 || action.Direction != "" || action.From != nil || action.To != nil {
			return invalidArgument("type_text does not accept keys, direction, from or to")
		}
	case "press":
		if len(action.Keys) != 1 {
			return invalidArgument("press requires exactly one key")
		}
		if action.Target != nil {
			return invalidArgument("press does not accept a target")
		}
	case "hotkey":
		if len(action.Keys) < 2 {
			return invalidArgument("hotkey requires at least two keys")
		}
		if action.Target != nil {
			return invalidArgument("hotkey does not accept a target")
		}
	case "scroll":
		if action.Target == nil {
			return invalidArgument("scroll requires a target")
		}
		switch action.Direction {
		case "up", "down", "left", "right":
		default:
			return invalidArgument(`scroll.direction must be "up", "down", "left" or "right"`)
		}
		if action.Amount == nil || *action.Amount < 1 || *action.Amount > 50 {
			return invalidArgument("scroll.amount must be between 1 and 50")
		}
	case "drag":
		if action.From == nil || action.To == nil {
			return invalidArgument("drag requires from and to points")
		}
		if action.Target != nil {
			return invalidArgument("drag does not accept a target")
		}
		if action.DurationMS != nil && (*action.DurationMS < 0 || *action.DurationMS > 60000) {
			return invalidArgument("drag.duration_ms must be between 0 and 60000")
		}
	case "macro":
		if len(action.Macro) == 0 || string(action.Macro) == "null" {
			return invalidArgument("macro requires macro.name and macro.params")
		}
		if _, err := macro.ParseInvocation(action.Macro); err != nil {
			return invalidArgument(err.Error())
		}
		if action.Target != nil || action.Button != "" || action.ClickCount != nil || action.Text != "" ||
			len(action.Keys) > 0 || action.Direction != "" || action.Amount != nil ||
			action.From != nil || action.To != nil || action.DurationMS != nil || action.Pattern != "" {
			return invalidArgument("macro does not accept target, button, text, keys, direction, amount, from, to, duration_ms or pattern")
		}
	case "invoke":
		// Parsed so the failure is a structured unsupported_capability rather
		// than an unknown-action error.
	default:
		return invalidArgument("unknown action type " + action.Type)
	}
	if action.Expectation != nil {
		switch action.Expectation.Kind {
		case "", "none":
		case "window_changed":
			if action.Expectation.Field != "title" {
				return invalidArgument(`window_changed.field must be "title"`)
			}
			if action.Expectation.Equals == nil {
				return invalidArgument("window_changed requires equals")
			}
		case "pixel_changed":
			if action.Expectation.BBox == nil {
				return invalidArgument("pixel_changed requires bbox")
			}
			box := action.Expectation.BBox
			if box.Space != "normalized_0_1" && box.Space != "pixels" {
				return invalidArgument(`pixel_changed.bbox.space must be "normalized_0_1" or "pixels"`)
			}
			if box.X < 0 || box.Y < 0 || box.W <= 0 || box.H <= 0 {
				return invalidArgument("pixel_changed.bbox must be a non-empty rect")
			}
			if box.Space == "normalized_0_1" && (box.X+box.W > 1+1e-9 || box.Y+box.H > 1+1e-9) {
				return invalidArgument("pixel_changed.bbox must stay inside 0..1")
			}
			if action.Expectation.MinChanged != nil && (*action.Expectation.MinChanged < 0 || *action.Expectation.MinChanged > 1) {
				return invalidArgument("pixel_changed.min_changed_ratio must be between 0 and 1")
			}
		case "element_state":
			return unsupportedCapability("element_state verification requires the semantic observer", "uia")
		default:
			return invalidArgument("unknown expectation kind " + action.Expectation.Kind)
		}
	}
	return nil
}

// actionPlan is the resolved physical geometry for one action.
type actionPlan struct {
	resolved        *desktop.Rect
	bbox            map[string]any
	from            *desktop.Point
	to              *desktop.Point
	dragDuration    time.Duration
	windowActivated bool
}

func planAction(record *snapshotRecord, action *actAction) (*actionPlan, *apiError) {
	plan := &actionPlan{}
	switch action.Type {
	case "click", "scroll":
		resolved, bbox, failure := resolveTarget(record, action.Target)
		if failure != nil {
			return nil, failure
		}
		plan.resolved = resolved
		plan.bbox = bbox
	case "type_text":
		if action.Target != nil {
			resolved, bbox, failure := resolveTarget(record, action.Target)
			if failure != nil {
				return nil, failure
			}
			plan.resolved = resolved
			plan.bbox = bbox
		}
	case "drag":
		from, failure := resolvePoint(record, action.From)
		if failure != nil {
			return nil, failure
		}
		to, failure := resolvePoint(record, action.To)
		if failure != nil {
			return nil, failure
		}
		plan.from = &from
		plan.to = &to
		if action.DurationMS != nil {
			plan.dragDuration = time.Duration(*action.DurationMS) * time.Millisecond
		}
		if plan.dragDuration <= 0 {
			plan.dragDuration = 300 * time.Millisecond
		}
	}
	return plan, nil
}

func resolveTarget(record *snapshotRecord, target *actTarget) (*desktop.Rect, map[string]any, *apiError) {
	if target == nil {
		return nil, nil, invalidArgument("the action requires a target")
	}
	switch target.Kind {
	case "bbox":
		if target.Space != "normalized_0_1" && target.Space != "pixels" {
			return nil, nil, invalidArgument(`target.space must be "normalized_0_1" or "pixels"`)
		}
		if target.X == nil || target.Y == nil || target.W == nil || target.H == nil {
			return nil, nil, invalidArgument("bbox target requires x, y, w and h")
		}
		if *target.W <= 0 || *target.H <= 0 {
			return nil, nil, invalidArgument("bbox target width and height must be positive")
		}
		rect, failure := resolveRect(record.CaptureBounds, target.Space, *target.X, *target.Y, *target.W, *target.H)
		if failure != nil {
			return nil, nil, failure
		}
		normalized := map[string]any{
			"space": target.Space,
			"x":     *target.X,
			"y":     *target.Y,
			"w":     *target.W,
			"h":     *target.H,
		}
		return &rect, normalized, nil
	case "point":
		point, failure := resolvePoint(record, &actPoint{Space: target.Space, X: target.X, Y: target.Y})
		if failure != nil {
			return nil, nil, failure
		}
		rect := desktop.Rect{X: point.X, Y: point.Y, W: 1, H: 1}
		return &rect, nil, nil
	case "ref":
		if !record.Semantic.acceptsRef(target.Ref) {
			return nil, nil, staleSnapshot("stale_ref")
		}
		provider := "uia"
		if record.Semantic != nil {
			if attributed := record.Semantic.providerForRef(target.Ref); attributed != "" {
				provider = attributed
			}
		}
		return nil, nil, unsupportedCapability("ref targets require the semantic action backend, which is not implemented in this slice", provider)
	default:
		return nil, nil, invalidArgument("target.kind must be box, bbox or point")
	}
}

func semanticRefFailure(record *snapshotRecord, action *actAction) *apiError {
	if record == nil || record.Semantic == nil || action == nil || action.Target == nil || action.Target.Kind != "ref" {
		return nil
	}
	if !record.Semantic.acceptsRef(action.Target.Ref) {
		return staleSnapshot("stale_ref")
	}
	return nil
}

func resolvePoint(record *snapshotRecord, point *actPoint) (desktop.Point, *apiError) {
	if point == nil {
		return desktop.Point{}, invalidArgument("point is required")
	}
	if point.X == nil || point.Y == nil {
		return desktop.Point{}, invalidArgument("point requires x and y")
	}
	rect, failure := resolveRect(record.CaptureBounds, point.Space, *point.X, *point.Y, 0, 0)
	if failure != nil {
		return desktop.Point{}, failure
	}
	return desktop.Point{X: rect.X, Y: rect.Y}, nil
}

func resolveRect(bounds desktop.Rect, space string, x, y, w, h float64) (desktop.Rect, *apiError) {
	if bounds.Empty() {
		return desktop.Rect{}, staleSnapshot("snapshot_has_no_bounds")
	}
	for _, value := range []float64{x, y, w, h} {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return desktop.Rect{}, invalidArgument("coordinates must be finite numbers")
		}
	}
	switch space {
	case "normalized_0_1":
		if x < 0 || y < 0 || w < 0 || h < 0 || x+w > 1+1e-9 || y+h > 1+1e-9 {
			return desktop.Rect{}, invalidArgument("normalized target is outside 0..1")
		}
		relativeX := int(math.Round(x * float64(bounds.W)))
		relativeY := int(math.Round(y * float64(bounds.H)))
		if w == 0 && h == 0 {
			if relativeX < 0 || relativeX >= bounds.W || relativeY < 0 || relativeY >= bounds.H {
				return desktop.Rect{}, invalidArgument("point resolves outside the capture bounds")
			}
			return desktop.Rect{X: bounds.X + relativeX, Y: bounds.Y + relativeY, W: 1, H: 1}, nil
		}
		outW := int(math.Round(w * float64(bounds.W)))
		outH := int(math.Round(h * float64(bounds.H)))
		if outW < 1 {
			outW = 1
		}
		if outH < 1 {
			outH = 1
		}
		if relativeX < 0 || relativeY < 0 || relativeX >= bounds.W || relativeY >= bounds.H {
			return desktop.Rect{}, invalidArgument("target resolves outside the capture bounds")
		}
		if relativeX+outW > bounds.W {
			outW = bounds.W - relativeX
		}
		if relativeY+outH > bounds.H {
			outH = bounds.H - relativeY
		}
		if outW < 1 || outH < 1 {
			return desktop.Rect{}, invalidArgument("target resolves outside the capture bounds")
		}
		return desktop.Rect{
			X: bounds.X + relativeX,
			Y: bounds.Y + relativeY,
			W: outW,
			H: outH,
		}, nil
	case "pixels":
		if x != math.Trunc(x) || y != math.Trunc(y) || w != math.Trunc(w) || h != math.Trunc(h) {
			return desktop.Rect{}, invalidArgument("pixels targets must use integer coordinates")
		}
		xInt, yInt := int(x), int(y)
		outW, outH := int(w), int(h)
		if outW == 0 && outH == 0 {
			if xInt < 0 || xInt >= bounds.W || yInt < 0 || yInt >= bounds.H {
				return desktop.Rect{}, invalidArgument("point resolves outside the capture bounds")
			}
			outW, outH = 1, 1
		}
		if xInt < 0 || yInt < 0 || outW < 1 || outH < 1 ||
			xInt >= bounds.W || yInt >= bounds.H || xInt+outW > bounds.W || yInt+outH > bounds.H {
			return desktop.Rect{}, invalidArgument("pixels target is outside the capture bounds")
		}
		return desktop.Rect{
			X: bounds.X + xInt,
			Y: bounds.Y + yInt,
			W: outW,
			H: outH,
		}, nil
	default:
		return desktop.Rect{}, invalidArgument(`space must be "normalized_0_1" or "pixels"`)
	}
}

func (s *Server) prepareForeground(record *snapshotRecord, pinned profile.PinnedProfile, action *actAction) (bool, *apiError) {
	current, err := s.desktop.WindowByID(record.Target.ID)
	if err != nil {
		return false, staleSnapshot("window_closed")
	}
	if current.PID != record.Target.PID || current.Bounds != record.Target.Bounds || current.DPI != record.Target.DPI || current.Scale != record.Target.Scale {
		return false, staleSnapshot("geometry_changed")
	}
	if record.Target.ID == 0 {
		return false, staleSnapshot("window_closed")
	}
	foregroundOnly := pinned.Constraints != nil && pinned.Constraints.ForegroundOnly != nil && *pinned.Constraints.ForegroundOnly
	keyboard := action.Type == "type_text" || action.Type == "press" || action.Type == "hotkey" || action.Type == "set_value"
	if keyboard || foregroundOnly {
		if !s.desktop.IsForeground(record.Target.ID) {
			return false, inputDeniedForeground("the target window must be foreground for this action")
		}
		return false, nil
	}
	if s.desktop.IsForeground(record.Target.ID) {
		return false, nil
	}
	activated, err := s.desktop.Activate(record.Target.ID)
	if err != nil || !activated {
		return false, inputDeniedForeground("the target window could not be brought to the foreground")
	}
	return true, nil
}

type actExecution struct {
	abort   *apiError
	receipt map[string]any
}

func (s *Server) executeAct(ctx context.Context, record *snapshotRecord, pinned profile.PinnedProfile, backend string, action *actAction, plan *actionPlan, state *actionState, includeFrames bool) *actExecution {
	started := s.now()
	beforePixels, beforeBounds, captureErr := s.capturePixels(record.CaptureBounds)
	before := map[string]any{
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

	if err := ctx.Err(); err != nil {
		delivery := "not_delivered"
		receipt := s.cancelledReceiptWith(record, pinned, backend, action, plan, cancellationReason(ctx, state), before, nil, captureErr, delivery, s.now().Sub(started).Milliseconds(), false)
		return &actExecution{receipt: receipt}
	}

	// Kernel input must target the foreground window. Re-check immediately
	// before the first injection because activation can be lost while the
	// before-frame is captured or another window is opened.
	if action.Type == "type_text" || action.Type == "press" || action.Type == "hotkey" {
		if !s.desktop.IsForeground(record.Target.ID) {
			return &actExecution{abort: inputDeniedForeground("the target window must remain foreground for keyboard input")}
		}
	}

	var actionErr error
	preInjected := false
	switch action.Type {
	case "click":
		button := action.Button
		if button == "" {
			button = "left"
		}
		count := 1
		if action.ClickCount != nil {
			count = *action.ClickCount
		}
		if plan.resolved == nil {
			actionErr = errors.New("click has no resolved target")
		} else {
			actionErr = s.input.Click(desktop.Point{X: plan.resolved.X + plan.resolved.W/2, Y: plan.resolved.Y + plan.resolved.H/2}, button, count)
		}
	case "type_text":
		if plan.resolved != nil {
			target := desktop.Point{X: plan.resolved.X + plan.resolved.W/2, Y: plan.resolved.Y + plan.resolved.H/2}
			if err := s.input.Click(target, "left", 1); err != nil {
				actionErr = err
				break
			}
			preInjected = true
			if !s.desktop.IsForeground(record.Target.ID) {
				actionErr = &desktop.InjectionError{
					Err:      fmt.Errorf("%w: the target lost foreground before typing", desktop.ErrInputDenied),
					Injected: true,
				}
				break
			}
		}
		actionErr = s.input.TypeText(ctx, action.Text)
	case "press":
		actionErr = s.input.Press(action.Keys)
	case "hotkey":
		actionErr = s.input.Hotkey(action.Keys)
	case "scroll":
		if plan.resolved == nil {
			actionErr = errors.New("scroll has no resolved target")
		} else {
			amount := 1
			if action.Amount != nil {
				amount = *action.Amount
			}
			actionErr = s.input.Scroll(desktop.Point{X: plan.resolved.X + plan.resolved.W/2, Y: plan.resolved.Y + plan.resolved.H/2}, action.Direction, amount)
		}
	case "drag":
		if plan.from == nil || plan.to == nil {
			actionErr = errors.New("drag has no resolved points")
		} else {
			actionErr = s.input.Drag(ctx, *plan.from, *plan.to, plan.dragDuration)
		}
	default:
		actionErr = fmt.Errorf("unsupported action %s", action.Type)
	}
	injected := preInjected || actionErr == nil
	if actionErr != nil {
		injected = preInjected || desktop.InjectionOccurred(actionErr)
	}
	if injected {
		state.markInjected()
	}
	releaseErr := s.input.ReleaseAll()
	if releaseErr == nil {
		state.markReleased()
	}
	elapsed := s.now().Sub(started).Milliseconds()

	reason, injectedFlag, released := state.snapshot()
	if reason == "" && ctx.Err() != nil {
		reason = cancellationReason(ctx, state)
	}
	if reason != "" {
		afterPixels, afterBounds, afterCaptureErr := s.capturePixels(record.CaptureBounds)
		after := s.storeAfter(record, pinned, afterPixels, afterBounds, afterCaptureErr, includeFrames)
		if afterCaptureErr != nil {
			captureErr = combineCaptureErrors(captureErr, afterCaptureErr)
		}
		delivery := "not_delivered"
		if injectedFlag {
			delivery = "delivery_uncertain"
		}
		receipt := s.cancelledReceiptWith(record, pinned, backend, action, plan, reason, before, after, captureErr, delivery, elapsed, released)
		attachReleaseError(receipt, releaseErr)
		return &actExecution{receipt: receipt}
	}
	if actionErr != nil && !injectedFlag {
		if failure := inputFailure(actionErr); failure != nil {
			return &actExecution{abort: failure}
		}
		var injection *desktop.InjectionError
		if errors.As(actionErr, &injection) {
			return &actExecution{abort: invalidArgument(injection.Error())}
		}
		return &actExecution{abort: internalError("the action failed before injection")}
	}

	afterPixels, afterBounds, afterCaptureErr := s.capturePixels(record.CaptureBounds)
	after := s.storeAfter(record, pinned, afterPixels, afterBounds, afterCaptureErr, includeFrames)
	if afterCaptureErr != nil {
		captureErr = combineCaptureErrors(captureErr, afterCaptureErr)
	}

	verification := verifyAction(s, record, pinned, action, beforePixels, afterPixels, beforeBounds, afterBounds, captureErr)
	receipt := s.actionReceipt(record, pinned, backend, action, plan, before, after, verification, actionErr, injectedFlag, elapsed, released)
	attachReleaseError(receipt, releaseErr)
	return &actExecution{receipt: receipt}
}

func attachReleaseError(receipt map[string]any, err error) {
	if err == nil || receipt == nil {
		return
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail == nil {
		detail = map[string]any{}
		receipt["detail"] = detail
	}
	detail["release_error"] = err.Error()
}

func combineCaptureErrors(a, b error) error {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return fmt.Errorf("%v; %v", a, b)
}

func (s *Server) capturePixels(bounds desktop.Rect) ([]byte, desktop.Rect, error) {
	captured, err := s.desktop.Capture(bounds, desktop.CaptureOptions{Format: "png", MaxEdge: 0})
	if err != nil {
		return nil, desktop.Rect{}, err
	}
	return captured.Pixels, captured.Bounds, nil
}
