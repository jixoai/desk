package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/macro"
	"github.com/jixoai/desk/go/internal/cu/profile"
)

// prepareMacro loads the named macro and resolves its invocation parameters.
func (s *Server) prepareMacro(action *actAction) (macro.Document, macro.Values, *apiError) {
	invocation, err := macro.ParseInvocation(action.Macro)
	if err != nil {
		return macro.Document{}, nil, invalidArgument(err.Error())
	}
	document, found, err := s.macros.Get(invocation.Name)
	if err != nil {
		s.logger.Error("macro store read failed", "err", err)
		return macro.Document{}, nil, internalError("the macro store is unreadable")
	}
	if !found {
		failure := newAPIError(http.StatusNotFound, "not_found", "macro not found")
		failure.Details["macro"] = invocation.Name
		return macro.Document{}, nil, failure
	}
	values, err := macro.Resolve(document, invocation.Params)
	if err != nil {
		failure := invalidArgument("macro parameters are invalid")
		var validation *macro.ValidationError
		if errors.As(err, &validation) {
			failure.Details["issues"] = validation.Issues
		}
		failure.Details["macro"] = document.Name
		return macro.Document{}, nil, failure
	}
	return document, values, nil
}

type macroFailure struct {
	StepIndex  int
	StepKind   string
	Path       string
	ActionType string
	Err        error
	API        *apiError
	Reason     string
	TimedOut   bool
}

type macroRunner struct {
	s               *Server
	ctx             context.Context
	record          *snapshotRecord
	pinned          profile.PinnedProfile
	document        macro.Document
	values          macro.Values
	state           *actionState
	summaries       []map[string]any
	executed        int
	actionsExecuted int
	windowActivated bool
	released        bool
}

// executeMacro runs preconditions, steps and postconditions under the same
// ownership, cancellation and idempotency envelope as a single action.
func (s *Server) executeMacro(ctx context.Context, record *snapshotRecord, pinned profile.PinnedProfile, document macro.Document, values macro.Values, action *actAction, state *actionState, includeFrames bool) *actExecution {
	runner := &macroRunner{
		s: s, ctx: ctx, record: record, pinned: pinned, document: document,
		values: values, state: state,
	}
	started := s.now()
	before := map[string]any{
		"snapshot_id":      record.ID,
		"snapshot_version": record.Version,
		"frame":            nil,
	}
	if includeFrames && record.Frame != nil && record.Frame.Mode == "file" {
		before["frame"] = record.Frame.wire()
	}

	// The snapshot is only valid while the target window keeps the recorded
	// bounds/DPI/scale. Check before the baseline capture so a moved window is
	// never captured through its stale rectangle. Nothing was injected, so this
	// is a normal stale-snapshot rejection (410), matching plain act.
	if geometry := runner.geometryFailure(); geometry != nil {
		return &actExecution{abort: s.macroAbortFailure(&macroFailure{API: geometry}, document, nil, nil)}
	}

	beforePixels, beforeBounds, captureErr := s.capturePixels(record.CaptureBounds)
	if captureErr != nil {
		captureErr = fmt.Errorf("before capture: %w", captureErr)
	}

	if reason := runner.gate(); reason != "" {
		after, afterErr := s.macroAfter(record, pinned, includeFrames)
		captureErr = combineCaptureErrors(captureErr, afterErr)
		receipt := s.cancelledReceiptWith(record, pinned, profile.ActDeskMacro, action, nil, reason, before, after, captureErr, "not_delivered", s.now().Sub(started).Milliseconds(), false)
		receipt["window_activated"] = runner.windowActivated
		s.augmentMacroReceipt(receipt, document, values, nil, nil, nil)
		return &actExecution{receipt: receipt}
	}

	preconditionDetails, preconditionFailure := runner.runPreconditions()
	if preconditionFailure != nil {
		if preconditionFailure.Reason != "" {
			after, afterErr := s.macroAfter(record, pinned, includeFrames)
			captureErr = combineCaptureErrors(captureErr, afterErr)
			receipt := s.cancelledReceiptWith(record, pinned, profile.ActDeskMacro, action, nil, preconditionFailure.Reason, before, after, captureErr, "not_delivered", s.now().Sub(started).Milliseconds(), false)
			receipt["window_activated"] = runner.windowActivated
			s.augmentMacroReceipt(receipt, document, values, nil, preconditionDetails, nil)
			return &actExecution{receipt: receipt}
		}
		return &actExecution{abort: s.macroAbortFailure(preconditionFailure, document, runner.summaries, preconditionDetails)}
	}

	failure := runner.runSteps(document.Steps, "steps")
	if failure != nil && failure.Reason != "" {
		_, injected, released := state.snapshot()
		after, afterErr := s.macroAfter(record, pinned, includeFrames)
		captureErr = combineCaptureErrors(captureErr, afterErr)
		delivery := "not_delivered"
		if injected {
			delivery = "delivery_uncertain"
		}
		receipt := s.cancelledReceiptWith(record, pinned, profile.ActDeskMacro, action, nil, failure.Reason, before, after, captureErr, delivery, s.now().Sub(started).Milliseconds(), released || runner.released)
		receipt["window_activated"] = runner.windowActivated
		s.augmentMacroReceipt(receipt, document, values, runner.summaries, preconditionDetails, nil)
		return &actExecution{receipt: receipt}
	}
	if failure != nil {
		_, injected, released := state.snapshot()
		if !injected && !failure.TimedOut {
			return &actExecution{abort: s.macroAbortFailure(failure, document, runner.summaries, preconditionDetails)}
		}
		after, afterErr := s.macroAfter(record, pinned, includeFrames)
		captureErr = combineCaptureErrors(captureErr, afterErr)
		delivery := "not_delivered"
		if injected {
			delivery = "delivery_uncertain"
		}
		receipt := s.macroFailureReceipt(record, pinned, action, document, values, runner, before, after, captureErr, failure, delivery, s.now().Sub(started).Milliseconds(), released || runner.released, preconditionDetails)
		receipt["window_activated"] = runner.windowActivated
		return &actExecution{receipt: receipt}
	}

	_, injected, released := state.snapshot()

	// Re-check geometry before the after-frame. A window that moved or resized
	// during the steps invalidates every coordinate the macro still holds.
	if geometry := runner.geometryFailure(); geometry != nil {
		delivery := "not_delivered"
		if injected {
			delivery = "delivery_uncertain"
		}
		receipt := s.macroFailureReceipt(record, pinned, action, document, values, runner, before, nil, captureErr, &macroFailure{API: geometry}, delivery, s.now().Sub(started).Milliseconds(), released || runner.released, preconditionDetails)
		receipt["window_activated"] = runner.windowActivated
		return &actExecution{receipt: receipt}
	}

	afterPixels, afterBounds, afterCaptureErr := s.capturePixels(record.CaptureBounds)
	after := s.storeAfter(record, pinned, afterPixels, afterBounds, afterCaptureErr, includeFrames)
	if afterCaptureErr != nil {
		captureErr = combineCaptureErrors(captureErr, afterCaptureErr)
	}
	postconditionDetails, failed, unverifiable, postFailure := runner.runPostconditions(beforePixels, beforeBounds, afterPixels, afterBounds, captureErr)
	if postFailure != nil {
		delivery := "not_delivered"
		if injected {
			delivery = "delivery_uncertain"
		}
		receipt := s.macroFailureReceipt(record, pinned, action, document, values, runner, before, after, captureErr, postFailure, delivery, s.now().Sub(started).Milliseconds(), released || runner.released, preconditionDetails)
		if detail, ok := receipt["detail"].(map[string]any); ok && len(postconditionDetails) > 0 {
			detail["postconditions"] = postconditionDetails
		}
		receipt["window_activated"] = runner.windowActivated
		return &actExecution{receipt: receipt}
	}
	verification := actVerification{kind: "none", detail: map[string]any{}, effect: "unverifiable", delivery: "delivered_unverified"}
	if len(document.Postconditions) > 0 {
		verification.kind = "macro"
		verification.detail["postconditions"] = postconditionDetails
		if failed {
			// An explicit failed postcondition takes precedence over an
			// unverifiable one (for example a pixel comparison with a missing
			// before capture). Never mask a real failure as "unverifiable".
			verification.ok = boolPointer(false)
			verification.failed = true
			verification.effect = "suspected_noop"
			verification.delivery = "delivery_uncertain"
		} else if unverifiable {
			verification.effect = "unverifiable"
			verification.delivery = "delivered_unverified"
			verification.detail["capture_error"] = captureErrText(captureErr)
		} else {
			verification.ok = boolPointer(true)
			verification.effect = "confirmed"
			verification.delivery = "delivered_verified"
		}
	}
	if !injected && !verification.failed {
		// A pure wait/observation recipe never crossed an injection point. Its
		// postconditions may still hold, but the effect is not confirmed.
		verification.effect = "unverifiable"
		verification.delivery = "delivered_unverified"
	}

	receipt := s.macroBaseReceipt(record, pinned, action, before, after, verification, s.now().Sub(started).Milliseconds(), released || runner.released, document, values, runner.summaries, preconditionDetails, postconditionDetails)
	receipt["window_activated"] = runner.windowActivated
	receipt["ok"] = !verification.failed
	receipt["effect"] = verification.effect
	receipt["delivery"] = verification.delivery
	receipt["retryable"] = false
	if verification.failed {
		receipt["error"] = map[string]any{
			"code":      "verification_failed",
			"category":  "verification_failed",
			"message":   "the macro ran but a postcondition did not hold",
			"retryable": false,
			"details":   map[string]any{"stage": "after_injection", "released": released || runner.released},
		}
	}
	return &actExecution{receipt: receipt}
}

func (s *Server) macroAfter(record *snapshotRecord, pinned profile.PinnedProfile, includeFrames bool) (map[string]any, error) {
	// Never capture a rectangle that no longer matches the live window.
	if failure := s.geometryFailure(record); failure != nil {
		return nil, failure
	}
	pixels, bounds, err := s.capturePixels(record.CaptureBounds)
	if err != nil {
		return nil, err
	}
	return s.storeAfter(record, pinned, pixels, bounds, nil, includeFrames), nil
}

// geometryFailure returns a stale-snapshot error when the live window no longer
// matches the observed target (window closed, moved, resized, DPI/scale change).
func (s *Server) geometryFailure(record *snapshotRecord) *apiError {
	if record == nil || record.Target.ID == 0 {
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
	return nil
}

func (r *macroRunner) geometryFailure() *apiError { return r.s.geometryFailure(r.record) }

// guard combines the cancellation/stop gate with live geometry validation.
func (r *macroRunner) guard() (string, *apiError) {
	if reason := r.gate(); reason != "" {
		return reason, nil
	}
	return "", r.geometryFailure()
}

// macroAbortFailure enriches a pre-injection error with the macro context so the
// 4xx envelope keeps preconditions, executed steps and the Profile category.
func (s *Server) macroAbortFailure(failure *macroFailure, document macro.Document, steps, preconditions []map[string]any) *apiError {
	if failure == nil {
		return internalError("the macro failed before input injection")
	}
	api := failure.API
	if api == nil && failure.Err != nil {
		api = inputFailure(failure.Err)
		if api == nil {
			var injection *desktop.InjectionError
			if errors.As(failure.Err, &injection) {
				api = invalidArgument(injection.Error())
			}
		}
	}
	if api == nil {
		api = internalError("the macro failed before input injection")
	}
	if api.Details == nil {
		api.Details = map[string]any{}
	}
	api.Details["macro"] = document.Name
	api.Details["stage"] = "before_injection"
	api.Details["category"] = macroCategory(api.Code, api)
	if step := macroStepDetail(failure); step != nil {
		api.Details["step"] = step
	}
	if len(steps) > 0 {
		api.Details["steps"] = steps
	}
	if len(preconditions) > 0 {
		api.Details["preconditions"] = preconditions
	}
	return api
}

func (s *Server) macroFailureReceipt(record *snapshotRecord, pinned profile.PinnedProfile, action *actAction, document macro.Document, values macro.Values, runner *macroRunner, before, after map[string]any, captureErr error, failure *macroFailure, delivery string, elapsedMS int64, released bool, preconditionDetails []map[string]any) map[string]any {
	verification := actVerification{kind: "none", detail: map[string]any{}}
	if captureErr != nil {
		verification.detail["capture_error"] = captureErr.Error()
	}
	receipt := s.macroBaseReceipt(record, pinned, action, before, after, verification, elapsedMS, released, document, values, runner.summaries, preconditionDetails, nil)
	code, category, message, retryable := macroFailureError(failure, delivery)
	receipt["ok"] = false
	receipt["effect"] = "unverifiable"
	receipt["delivery"] = delivery
	receipt["retryable"] = retryable
	stage := "after_injection"
	if delivery == "not_delivered" {
		stage = "before_injection"
	}
	details := map[string]any{
		"stage":    stage,
		"released": released,
		"step":     macroStepDetail(failure),
	}
	if failure.API != nil {
		for key, value := range failure.API.Details {
			details[key] = value
		}
	}
	receipt["error"] = map[string]any{
		"code":      code,
		"category":  category,
		"message":   message,
		"retryable": retryable,
		"details":   details,
	}
	return receipt
}

func macroFailureError(failure *macroFailure, delivery string) (code, category, message string, retryable bool) {
	if failure.TimedOut {
		return "timeout", "timeout", "the macro condition did not hold before its timeout", false
	}
	if failure.API != nil {
		code = failure.API.Code
		category = macroCategory(code, failure.API)
		message = failure.API.Message
		retryable = failure.API.Retryable && delivery == "not_delivered"
		return
	}
	if failure.Err != nil {
		code, category, message, retryable = executionError(failure.Err)
		retryable = retryable && delivery == "not_delivered"
		return
	}
	return "internal", "unsupported", "the macro failed", false
}

func macroCategory(code string, failure *apiError) string {
	switch code {
	case "input_denied", "permission_missing":
		return "input_denied"
	case "stale_snapshot", "target_not_found", "geometry_changed":
		return "element_missing"
	case "backend_unavailable":
		if failure != nil && failure.Details["provider"] == "uia" {
			return "uia_blocked"
		}
		if failure != nil && failure.Details["provider"] == "cdp" {
			return "cdp_unavailable"
		}
		return "unsupported"
	case "unsupported_capability", "backend_not_allowed":
		return "unsupported"
	case "verification_failed":
		return "verification_failed"
	case "timeout":
		return "timeout"
	case "user_takeover":
		return "user_takeover"
	case "stopped", "cancelled":
		return "cancelled"
	default:
		return "unsupported"
	}
}

func macroStepDetail(failure *macroFailure) map[string]any {
	if failure == nil {
		return nil
	}
	detail := map[string]any{"kind": failure.StepKind}
	if failure.StepKind != "" {
		detail["index"] = failure.StepIndex
	}
	if failure.Path != "" {
		detail["path"] = failure.Path
	}
	if failure.ActionType != "" {
		detail["action"] = failure.ActionType
	}
	return detail
}

func captureErrText(err error) any {
	if err == nil {
		return nil
	}
	return err.Error()
}

func (s *Server) macroBaseReceipt(record *snapshotRecord, pinned profile.PinnedProfile, action *actAction, before, after map[string]any, verification actVerification, elapsedMS int64, released bool, document macro.Document, values macro.Values, steps, preconditions, postconditions []map[string]any) map[string]any {
	receipt := s.baseActReceipt(record, pinned, profile.ActDeskMacro, action, nil, before, after, verification, elapsedMS, released)
	s.augmentMacroReceipt(receipt, document, values, steps, preconditions, postconditions)
	return receipt
}

func (s *Server) augmentMacroReceipt(receipt map[string]any, document macro.Document, values macro.Values, steps, preconditions, postconditions []map[string]any) {
	if receipt == nil {
		return
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail == nil {
		detail = map[string]any{}
		receipt["detail"] = detail
	}
	paramNames := make([]string, 0, len(values))
	for name := range values {
		paramNames = append(paramNames, name)
	}
	sort.Strings(paramNames)
	detail["macro"] = map[string]any{
		"name":           document.Name,
		"version":        document.Version,
		"schema_version": document.SchemaVersion,
		"param_names":    paramNames,
	}
	if steps != nil {
		detail["steps"] = steps
	}
	if preconditions != nil {
		detail["preconditions"] = preconditions
	}
	if postconditions != nil {
		detail["postconditions"] = postconditions
	}
}

func (r *macroRunner) gate() string {
	if reason, _, _ := r.state.snapshot(); reason != "" {
		return reason
	}
	if r.s.Stopped() {
		r.state.setReason("stopped")
		return "stopped"
	}
	if r.s.ownership.TakeoverActive() {
		r.state.setReason("user_takeover")
		return "user_takeover"
	}
	if r.s.remoteDenial() != nil {
		r.state.setReason("user_takeover")
		return "user_takeover"
	}
	if r.ctx.Err() != nil {
		reason := "cancelled"
		if errors.Is(r.ctx.Err(), context.DeadlineExceeded) {
			reason = "timeout"
		}
		r.state.setReason(reason)
		return reason
	}
	return ""
}

func (r *macroRunner) runPreconditions() ([]map[string]any, *macroFailure) {
	details := make([]map[string]any, 0, len(r.document.Preconditions))
	for index := range r.document.Preconditions {
		path := fmt.Sprintf("preconditions[%d]", index)
		if reason, geometry := r.guard(); reason != "" || geometry != nil {
			return details, &macroFailure{StepIndex: index + 1, StepKind: "precondition", Path: path, Reason: reason, API: geometry}
		}
		condition := &r.document.Preconditions[index]
		result := r.evalCondition(condition, nil, desktop.Rect{})
		details = append(details, conditionDetail(index, "precondition", condition, result))
		if result.Err != nil {
			return details, &macroFailure{StepIndex: index + 1, StepKind: "precondition", Path: path, API: result.Err}
		}
		if !result.OK {
			return details, &macroFailure{StepIndex: index + 1, StepKind: "precondition", Path: path, API: r.preconditionFailure(index, condition)}
		}
	}
	return details, nil
}

func (r *macroRunner) preconditionFailure(index int, condition *macro.Condition) *apiError {
	var failure *apiError
	switch condition.Kind {
	case macro.ConditionWindow:
		if condition.Field == "foreground" {
			failure = inputDeniedForeground("the macro requires the target window to be foreground")
		} else {
			failure = staleSnapshot("macro_precondition_window")
		}
	case macro.ConditionProfile:
		failure = newAPIError(http.StatusConflict, "profile_mismatch", "the task profile does not match the macro precondition")
		failure.Details["reason"] = "macro_precondition_profile"
	default:
		failure = invalidArgument("the macro parameter precondition did not hold")
	}
	failure.Details["precondition_index"] = index + 1
	failure.Details["field"] = condition.Field
	return failure
}

func (r *macroRunner) runPostconditions(beforePixels []byte, beforeBounds desktop.Rect, afterPixels []byte, afterBounds desktop.Rect, captureErr error) ([]map[string]any, bool, bool, *macroFailure) {
	details := make([]map[string]any, 0, len(r.document.Postconditions))
	failed := false
	unverifiable := false
	for index := range r.document.Postconditions {
		path := fmt.Sprintf("postconditions[%d]", index)
		if geometry := r.geometryFailure(); geometry != nil {
			return details, false, false, &macroFailure{StepIndex: index + 1, StepKind: "postcondition", Path: path, API: geometry}
		}
		condition := &r.document.Postconditions[index]
		baseline := afterPixels
		baselineBounds := afterBounds
		if condition.Kind == macro.ConditionPixelDiff || condition.Kind == macro.ConditionPixelSame {
			baseline = beforePixels
			baselineBounds = beforeBounds
			if captureErr != nil || len(beforePixels) == 0 || len(afterPixels) == 0 {
				unverifiable = true
				details = append(details, conditionDetail(index, "postcondition", condition, macroConditionResult{Detail: map[string]any{"capture_error": captureErrText(captureErr)}}))
				continue
			}
		}
		result := r.evalCondition(condition, baseline, baselineBounds)
		details = append(details, conditionDetail(index, "postcondition", condition, result))
		if result.Err != nil {
			if result.Err.Code == "stale_snapshot" {
				return details, false, false, &macroFailure{StepIndex: index + 1, StepKind: "postcondition", Path: path, API: result.Err}
			}
			unverifiable = true
			continue
		}
		if !result.OK {
			failed = true
		}
	}
	return details, failed, unverifiable, nil
}

type macroConditionResult struct {
	OK     bool
	Detail map[string]any
	Err    *apiError
}

func conditionDetail(index int, context string, condition *macro.Condition, result macroConditionResult) map[string]any {
	detail := map[string]any{
		"index":   index + 1,
		"context": context,
		"kind":    condition.Kind,
		"ok":      result.OK,
	}
	if condition.Field != "" {
		detail["field"] = condition.Field
	}
	if condition.Param != "" {
		detail["param"] = condition.Param
	}
	if condition.Op != "" {
		detail["op"] = condition.Op
	}
	for key, value := range result.Detail {
		detail[key] = value
	}
	return detail
}

func (r *macroRunner) runSteps(steps []macro.Step, path string) *macroFailure {
	for index := range steps {
		step := &steps[index]
		stepPath := fmt.Sprintf("%s[%d]", path, index)
		if reason, geometry := r.guard(); reason != "" || geometry != nil {
			return &macroFailure{StepIndex: index + 1, StepKind: step.Kind, Path: stepPath, Reason: reason, API: geometry}
		}
		if failure := r.runStep(step, index, stepPath); failure != nil {
			return failure
		}
	}
	return nil
}

func (r *macroRunner) runStep(step *macro.Step, index int, path string) *macroFailure {
	switch step.Kind {
	case macro.StepAction:
		return r.runActionStep(step, index, path)
	case macro.StepWait:
		started := r.s.now()
		r.executed++
		ordinal := r.executed
		waitMS := 0
		if step.WaitMS != nil {
			waitMS = *step.WaitMS
		}
		if failure := r.wait(time.Duration(waitMS) * time.Millisecond); failure != nil {
			failure.StepIndex = index + 1
			failure.StepKind = step.Kind
			failure.Path = path
			return failure
		}
		r.summaries = append(r.summaries, map[string]any{
			"index": ordinal, "path": path, "kind": step.Kind, "ok": true,
			"waited_ms": waitMS, "elapsed_ms": r.s.now().Sub(started).Milliseconds(),
		})
		return nil
	case macro.StepRepeat:
		times := 1
		if step.Times != nil {
			times = *step.Times
		} else if step.TimesParam != "" {
			value, ok := r.values.Integer(step.TimesParam)
			if !ok || value < 1 || value > macro.MaxRepeatTimes {
				return &macroFailure{StepIndex: index + 1, StepKind: step.Kind, Path: path, API: invalidArgument("the macro repeat count parameter is out of range")}
			}
			times = value
		}
		for iteration := 0; iteration < times; iteration++ {
			if reason, geometry := r.guard(); reason != "" || geometry != nil {
				return &macroFailure{StepIndex: index + 1, StepKind: step.Kind, Path: path, Reason: reason, API: geometry}
			}
			if failure := r.runSteps(step.Steps, fmt.Sprintf("%s.iterations[%d].steps", path, iteration)); failure != nil {
				return failure
			}
		}
		return nil
	case macro.StepIf:
		if reason, geometry := r.guard(); reason != "" || geometry != nil {
			return &macroFailure{StepIndex: index + 1, StepKind: step.Kind, Path: path, Reason: reason, API: geometry}
		}
		result := r.evalCondition(step.Condition, nil, desktop.Rect{})
		if result.Err != nil {
			return &macroFailure{StepIndex: index + 1, StepKind: step.Kind, Path: path, API: result.Err}
		}
		if result.OK {
			return r.runSteps(step.Steps, path+".then.steps")
		}
		return r.runSteps(step.Else, path+".else.steps")
	case macro.StepWaitUntil:
		return r.runWaitUntil(step, index, path)
	default:
		return &macroFailure{StepIndex: index + 1, StepKind: step.Kind, Path: path, API: unsupportedCapability("unknown macro step kind", "desk_macro")}
	}
}

func (r *macroRunner) runWaitUntil(step *macro.Step, index int, path string) *macroFailure {
	ordinal := r.executed + 1
	stepIndex := index + 1
	started := r.s.now()
	timeoutMS := 5000
	if step.TimeoutMS != nil {
		timeoutMS = *step.TimeoutMS
	}
	pollMS := 250
	if step.PollMS != nil {
		pollMS = *step.PollMS
	}
	condition := step.Condition
	var baseline []byte
	var baselineBounds desktop.Rect
	if condition.Kind == macro.ConditionPixelDiff || condition.Kind == macro.ConditionPixelSame {
		if geometry := r.geometryFailure(); geometry != nil {
			return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, API: geometry}
		}
		pixels, bounds, err := r.s.capturePixels(r.record.CaptureBounds)
		if err != nil {
			return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, API: backendUnavailable("pixel", "capturing the wait baseline failed", err)}
		}
		baseline = pixels
		baselineBounds = bounds
	}
	deadline := time.NewTimer(time.Duration(timeoutMS) * time.Millisecond)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Duration(pollMS) * time.Millisecond)
	defer ticker.Stop()
	for {
		if reason, geometry := r.guard(); reason != "" || geometry != nil {
			return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, Reason: reason, API: geometry}
		}
		result := r.evalCondition(condition, baseline, baselineBounds)
		if result.Err != nil {
			return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, API: result.Err}
		}
		if result.OK {
			r.executed++
			r.summaries = append(r.summaries, map[string]any{
				"index": ordinal, "path": path, "kind": step.Kind, "ok": true,
				"elapsed_ms": r.s.now().Sub(started).Milliseconds(),
			})
			return nil
		}
		select {
		case <-r.ctx.Done():
			return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, Reason: r.ctxReason()}
		case <-deadline.C:
			return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, TimedOut: true}
		case <-ticker.C:
		}
	}
}

func (r *macroRunner) ctxReason() string {
	if reason, _, _ := r.state.snapshot(); reason != "" {
		return reason
	}
	reason := "cancelled"
	if errors.Is(r.ctx.Err(), context.DeadlineExceeded) {
		reason = "timeout"
	}
	r.state.setReason(reason)
	return reason
}

func (r *macroRunner) wait(duration time.Duration) *macroFailure {
	if duration <= 0 {
		return nil
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return &macroFailure{Reason: r.ctxReason()}
		case <-ticker.C:
			if reason, geometry := r.guard(); reason != "" || geometry != nil {
				return &macroFailure{Reason: reason, API: geometry}
			}
		case <-timer.C:
			return nil
		}
	}
}

func (r *macroRunner) runActionStep(step *macro.Step, index int, path string) *macroFailure {
	stepIndex := index + 1
	ordinal := r.executed + 1
	started := r.s.now()
	actionType := ""
	if step.Action != nil {
		actionType = step.Action.Type
	}
	if r.actionsExecuted >= macro.MaxTotalActions {
		return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, ActionType: actionType,
			API: invalidArgument(fmt.Sprintf("the macro exceeded its budget of %d expanded actions", macro.MaxTotalActions))}
	}
	translated, failure := macroActionToAct(step.Action, r.values)
	if failure != nil {
		return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, ActionType: actionType, API: failure}
	}
	if translated.Type == "press" || translated.Type == "hotkey" {
		if validator, ok := r.s.input.(desktop.KeyValidator); ok {
			if err := validator.ValidateKeys(translated.Keys); err != nil {
				return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, ActionType: actionType, API: invalidArgument(err.Error())}
			}
		}
	}
	plan, failure := planAction(r.record, translated)
	if failure != nil {
		return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, ActionType: actionType, API: failure}
	}
	activated, failure := r.s.prepareForeground(r.record, r.pinned, translated)
	if failure != nil {
		return &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, ActionType: actionType, API: failure}
	}
	if activated {
		r.windowActivated = true
	}
	r.actionsExecuted++
	actionErr := r.inject(translated, plan)
	injected := actionErr == nil || desktop.InjectionOccurred(actionErr)
	if injected {
		r.state.markInjected()
	}
	releaseErr := r.s.input.ReleaseAll()
	if releaseErr == nil {
		r.state.markReleased()
		r.released = true
	}
	if actionErr == nil && releaseErr != nil {
		actionErr = releaseErr
	}
	elapsed := r.s.now().Sub(started).Milliseconds()
	if actionErr != nil {
		summary := map[string]any{
			"index": ordinal, "path": path, "kind": step.Kind,
			"action": translated.Type, "ok": false, "elapsed_ms": elapsed,
		}
		if releaseErr != nil {
			summary["release_error"] = releaseErr.Error()
		}
		r.summaries = append(r.summaries, summary)
		failure := &macroFailure{StepIndex: stepIndex, StepKind: step.Kind, Path: path, ActionType: translated.Type, Err: actionErr}
		if reason := r.gate(); reason != "" {
			// A cancel/timeout/stop that races the input call is reported as a
			// cancellation instead of an internal injection failure.
			failure.Reason = reason
			return failure
		}
		if !injected {
			if classified := inputFailure(actionErr); classified != nil {
				failure.API = classified
			} else {
				var injection *desktop.InjectionError
				if errors.As(actionErr, &injection) {
					failure.API = invalidArgument(injection.Error())
				}
			}
		}
		return failure
	}
	r.executed++
	r.summaries = append(r.summaries, map[string]any{
		"index": ordinal, "path": path, "kind": step.Kind,
		"action": translated.Type, "ok": true, "elapsed_ms": elapsed,
	})
	return nil
}

func (r *macroRunner) inject(action *actAction, plan *actionPlan) error {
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
			return errors.New("click has no resolved target")
		}
		return r.s.input.Click(desktop.Point{X: plan.resolved.X + plan.resolved.W/2, Y: plan.resolved.Y + plan.resolved.H/2}, button, count)
	case "type_text":
		if plan.resolved != nil {
			target := desktop.Point{X: plan.resolved.X + plan.resolved.W/2, Y: plan.resolved.Y + plan.resolved.H/2}
			if err := r.s.input.Click(target, "left", 1); err != nil {
				return err
			}
			if !r.s.desktop.IsForeground(r.record.Target.ID) {
				return &desktop.InjectionError{
					Err:      fmt.Errorf("%w: the target lost foreground before typing", desktop.ErrInputDenied),
					Injected: true,
				}
			}
		}
		return r.s.input.TypeText(r.ctx, action.Text)
	case "press":
		return r.s.input.Press(action.Keys)
	case "hotkey":
		return r.s.input.Hotkey(action.Keys)
	case "scroll":
		if plan.resolved == nil {
			return errors.New("scroll has no resolved target")
		}
		amount := 1
		if action.Amount != nil {
			amount = *action.Amount
		}
		return r.s.input.Scroll(desktop.Point{X: plan.resolved.X + plan.resolved.W/2, Y: plan.resolved.Y + plan.resolved.H/2}, action.Direction, amount)
	case "drag":
		if plan.from == nil || plan.to == nil {
			return errors.New("drag has no resolved points")
		}
		return r.s.input.Drag(r.ctx, *plan.from, *plan.to, plan.dragDuration)
	default:
		return fmt.Errorf("unsupported macro action %s", action.Type)
	}
}

func (r *macroRunner) evalCondition(condition *macro.Condition, baseline []byte, baselineBounds desktop.Rect) macroConditionResult {
	switch condition.Kind {
	case macro.ConditionWindow:
		window, err := r.s.desktop.WindowByID(r.record.Target.ID)
		if err != nil {
			return macroConditionResult{Detail: map[string]any{"error": "window_not_found"}}
		}
		detail := map[string]any{}
		ok := false
		switch condition.Field {
		case "exe_equals":
			expected, _ := condition.Value.(string)
			actual := exeName(window.Exe)
			detail["actual"] = actual
			ok = strings.EqualFold(exeName(expected), actual)
		case "class_equals":
			expected, _ := condition.Value.(string)
			detail["actual"] = window.Class
			ok = strings.EqualFold(expected, window.Class)
		case "title_contains":
			expected, _ := condition.Value.(string)
			// Window titles can contain sensitive conversation names; expose only
			// a length, never the raw title.
			detail["actual_title_length"] = utf8.RuneCountInString(window.Title)
			detail["title_present"] = window.Title != ""
			ok = strings.Contains(strings.ToLower(window.Title), strings.ToLower(expected))
		case "foreground":
			expected, _ := condition.Value.(bool)
			actual := r.s.desktop.IsForeground(r.record.Target.ID)
			detail["actual"] = actual
			ok = actual == expected
		case "width_min":
			minimum, _ := macroNumber(condition.Value)
			detail["actual"] = window.Bounds.W
			ok = float64(window.Bounds.W) >= minimum
		case "height_min":
			minimum, _ := macroNumber(condition.Value)
			detail["actual"] = window.Bounds.H
			ok = float64(window.Bounds.H) >= minimum
		}
		return macroConditionResult{OK: ok, Detail: detail}
	case macro.ConditionProfile:
		expected, _ := condition.Value.(string)
		return macroConditionResult{
			OK:     r.record.Profile.ID == expected,
			Detail: map[string]any{"expected": expected, "actual": r.record.Profile.ID},
		}
	case macro.ConditionParam:
		ok, detail := paramCondition(r.values, condition)
		return macroConditionResult{OK: ok, Detail: detail}
	case macro.ConditionPixelDiff, macro.ConditionPixelSame:
		if len(baseline) == 0 {
			return macroConditionResult{Err: backendUnavailable("pixel", "the pixel baseline is unavailable", errors.New("missing baseline"))}
		}
		if geometry := r.geometryFailure(); geometry != nil {
			return macroConditionResult{Err: geometry}
		}
		bbox, failure := macroConditionBBox(condition.BBox, r.values)
		if failure != nil {
			return macroConditionResult{Err: failure}
		}
		pixels, bounds, err := r.s.capturePixels(r.record.CaptureBounds)
		if err != nil {
			return macroConditionResult{Err: backendUnavailable("pixel", "capturing the comparison frame failed", err)}
		}
		ratio, reason := changedRatio(baseline, pixels, baselineBounds, bounds, r.record.CaptureBounds, bbox)
		if reason != "" {
			return macroConditionResult{Err: backendUnavailable("pixel", reason, errors.New(reason))}
		}
		threshold := 0.01
		if condition.MinChangedRatio != nil {
			threshold = *condition.MinChangedRatio
		}
		ok := ratio >= threshold
		if condition.Kind == macro.ConditionPixelSame {
			ok = ratio < threshold
		}
		return macroConditionResult{OK: ok, Detail: map[string]any{"changed_ratio": ratio, "min_changed_ratio": threshold}}
	default:
		return macroConditionResult{Err: unsupportedCapability("unknown macro condition kind", "desk_macro")}
	}
}

func macroNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func paramCondition(values macro.Values, condition *macro.Condition) (bool, map[string]any) {
	value, exists := values[condition.Param]
	detail := map[string]any{"param": condition.Param, "op": condition.Op}
	if !exists {
		detail["error"] = "missing_parameter"
		return false, detail
	}
	switch condition.Op {
	case "equals":
		return macroValueEquals(value, condition.Value), detail
	case "contains":
		text, textOK := value.(string)
		needle, needleOK := condition.Value.(string)
		ok := textOK && needleOK && strings.Contains(text, needle)
		return ok, detail
	case "min":
		number, numberOK := numericValue(value)
		minimum, minimumOK := macroNumber(condition.Value)
		ok := numberOK && minimumOK && number >= minimum
		return ok, detail
	case "max":
		number, numberOK := numericValue(value)
		maximum, maximumOK := macroNumber(condition.Value)
		ok := numberOK && maximumOK && number <= maximum
		return ok, detail
	case "one_of":
		choices, ok := condition.Value.([]any)
		if !ok {
			return false, detail
		}
		for _, choice := range choices {
			if macroValueEquals(value, choice) {
				return true, detail
			}
		}
		return false, detail
	default:
		return false, detail
	}
}

func numericValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case float64:
		return typed, true
	default:
		return 0, false
	}
}

func macroValueEquals(value, expected any) bool {
	if number, ok := numericValue(value); ok {
		other, otherOK := macroNumber(expected)
		return otherOK && number == other
	}
	switch typed := value.(type) {
	case string:
		other, ok := expected.(string)
		return ok && typed == other
	case bool:
		other, ok := expected.(bool)
		return ok && typed == other
	default:
		return false
	}
}

func macroConditionBBox(target *macro.Target, values macro.Values) (*actRect, *apiError) {
	if target == nil {
		return nil, nil
	}
	switch target.Kind {
	case "normalized":
		if target.X == nil || target.Y == nil || target.W == nil || target.H == nil || *target.W <= 0 || *target.H <= 0 {
			return nil, invalidArgument("a pixel condition bbox requires an explicit rectangle with positive w and h")
		}
		return &actRect{Space: "normalized_0_1", X: *target.X, Y: *target.Y, W: *target.W, H: *target.H}, nil
	case "param":
		box, ok := values.BBox(target.Param)
		if !ok {
			return nil, invalidArgument("the pixel condition bbox parameter is not a bbox")
		}
		return &actRect{Space: "normalized_0_1", X: box.X, Y: box.Y, W: box.W, H: box.H}, nil
	case "ref":
		return nil, unsupportedCapability("semantic ref bboxes are not available in this slice", "uia")
	default:
		return nil, invalidArgument("unknown pixel condition bbox kind")
	}
}

func macroActionToAct(action *macro.Action, values macro.Values) (*actAction, *apiError) {
	if action == nil {
		return nil, invalidArgument("the macro step has no action")
	}
	translated := &actAction{Type: action.Type, Button: action.Button, ClickCount: action.ClickCount,
		Keys: append([]string(nil), action.Keys...), Direction: action.Direction,
		Amount: action.Amount, DurationMS: action.DurationMS}
	switch action.Type {
	case "click", "scroll":
		target, failure := macroTargetToAct(action.Target, values)
		if failure != nil {
			return nil, failure
		}
		translated.Target = target
	case "type_text":
		text := action.Text
		if action.TextParam != "" {
			value, ok := values.String(action.TextParam)
			if !ok {
				return nil, invalidArgument("the type_text parameter is not a string")
			}
			text = value
		}
		translated.Text = text
		if action.Target != nil {
			target, failure := macroTargetToAct(action.Target, values)
			if failure != nil {
				return nil, failure
			}
			translated.Target = target
		}
	case "drag":
		from, failure := macroPointToAct(action.From, values)
		if failure != nil {
			return nil, failure
		}
		to, failure := macroPointToAct(action.To, values)
		if failure != nil {
			return nil, failure
		}
		translated.From = from
		translated.To = to
	case "press", "hotkey":
	default:
		return nil, unsupportedCapability("unsupported macro action type", "desk_macro")
	}
	return translated, nil
}

func macroTargetToAct(target *macro.Target, values macro.Values) (*actTarget, *apiError) {
	if target == nil {
		return nil, invalidArgument("the macro action requires a target")
	}
	switch target.Kind {
	case "normalized":
		if target.W != nil && target.H != nil {
			return &actTarget{Kind: "bbox", Space: "normalized_0_1", X: target.X, Y: target.Y, W: target.W, H: target.H}, nil
		}
		return &actTarget{Kind: "point", Space: "normalized_0_1", X: target.X, Y: target.Y}, nil
	case "param":
		if box, ok := values.BBox(target.Param); ok {
			x, y, w, h := box.X, box.Y, box.W, box.H
			return &actTarget{Kind: "bbox", Space: "normalized_0_1", X: &x, Y: &y, W: &w, H: &h}, nil
		}
		if point, ok := values.Point(target.Param); ok {
			x, y := point.X, point.Y
			return &actTarget{Kind: "point", Space: "normalized_0_1", X: &x, Y: &y}, nil
		}
		return nil, invalidArgument("the target parameter is not a point or bbox")
	case "ref":
		return nil, unsupportedCapability("semantic element targets are not available in this slice", "uia")
	default:
		return nil, invalidArgument("unknown macro target kind")
	}
}

func macroPointToAct(target *macro.Target, values macro.Values) (*actPoint, *apiError) {
	if target == nil {
		return nil, invalidArgument("drag requires from and to points")
	}
	switch target.Kind {
	case "normalized":
		return &actPoint{Space: "normalized_0_1", X: target.X, Y: target.Y}, nil
	case "param":
		point, ok := values.Point(target.Param)
		if !ok {
			return nil, invalidArgument("the drag parameter is not a point")
		}
		x, y := point.X, point.Y
		return &actPoint{Space: "normalized_0_1", X: &x, Y: &y}, nil
	default:
		return nil, unsupportedCapability("drag only accepts normalized or parameterized points", "desk_macro")
	}
}

// macroName extracts the macro name for the receipt echo without exposing
// parameter values.
func macroName(raw json.RawMessage) string {
	var value struct {
		Name string `json:"name"`
	}
	if len(raw) == 0 {
		return ""
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value.Name
}
