package service

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/profile"
)

func cancellationReason(ctx context.Context, state *actionState) string {
	reason, _, _ := state.snapshot()
	if reason != "" {
		return reason
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timeout"
	}
	return "cancelled"
}

func inputFailure(err error) *apiError {
	switch {
	case errors.Is(err, desktop.ErrInputDenied):
		return newAPIError(http.StatusConflict, "input_denied", "the operating system denied input injection")
	case errors.Is(err, desktop.ErrUnavailable):
		return backendUnavailable("desk_input", "desk input is unavailable", err)
	case errors.Is(err, desktop.ErrUnsupported):
		return unsupportedCapability("desk input is not supported on this platform", "desk_input")
	default:
		return nil
	}
}

type actVerification struct {
	kind     string
	ok       *bool
	detail   map[string]any
	failed   bool
	effect   string
	delivery string
}

func boolPointer(value bool) *bool { return &value }

func verifyAction(s *Server, record *snapshotRecord, pinned profile.PinnedProfile, action *actAction, beforePixels, afterPixels []byte, beforeBounds, afterBounds desktop.Rect, captureErr error) actVerification {
	kind := "none"
	var expectationValue *expectation
	if action.Expectation != nil {
		expectationValue = action.Expectation
		if expectationValue.Kind != "" {
			kind = expectationValue.Kind
		}
	}
	detail := map[string]any{}
	verification := actVerification{kind: kind, detail: detail}
	if captureErr != nil {
		detail["capture_error"] = captureErr.Error()
	}
	if kind == "none" || expectationValue == nil {
		verification.effect = "unverifiable"
		verification.delivery = "delivered_unverified"
		return verification
	}
	if captureErr != nil {
		verification.effect = "unverifiable"
		verification.delivery = "delivered_unverified"
		return verification
	}
	switch kind {
	case "window_changed":
		windowID := record.Target.ID
		if expectationValue.WindowID != nil {
			windowID = *expectationValue.WindowID
		}
		window, err := s.desktop.WindowByID(windowID)
		if err != nil {
			verification.ok = boolPointer(false)
			verification.failed = true
			detail["error"] = "window_not_found"
			break
		}
		expected := ""
		if expectationValue.Equals != nil {
			expected = *expectationValue.Equals
		}
		actual := ""
		if expectationValue.Field == "title" {
			actual = window.Title
		}
		detail["actual"] = actual
		detail["expected"] = expected
		verification.ok = boolPointer(actual == expected)
		verification.failed = !*verification.ok
	case "pixel_changed":
		ratio, failure := changedRatio(beforePixels, afterPixels, beforeBounds, afterBounds, record.CaptureBounds, expectationValue.BBox)
		if failure != "" {
			detail["capture_error"] = failure
			verification.effect = "unverifiable"
			verification.delivery = "delivered_unverified"
			return verification
		}
		threshold := 0.01
		if expectationValue.MinChanged != nil {
			threshold = *expectationValue.MinChanged
		}
		detail["changed_ratio"] = ratio
		detail["min_changed_ratio"] = threshold
		verification.ok = boolPointer(ratio >= threshold)
		verification.failed = !*verification.ok
	default:
		verification.effect = "unverifiable"
		verification.delivery = "delivered_unverified"
		return verification
	}
	if verification.ok != nil && *verification.ok {
		verification.effect = "confirmed"
		verification.delivery = "delivered_verified"
	} else {
		verification.effect = "suspected_noop"
		verification.delivery = "delivery_uncertain"
	}
	return verification
}

func changedRatio(beforePixels, afterPixels []byte, beforeBounds, afterBounds, captureBounds desktop.Rect, bbox *actRect) (float64, string) {
	if len(beforePixels) == 0 || len(afterPixels) == 0 {
		return 0, "a before/after frame is missing"
	}
	if beforeBounds.W <= 0 || beforeBounds.H <= 0 || afterBounds.W <= 0 || afterBounds.H <= 0 {
		return 0, "a before/after frame has no bounds"
	}
	target := beforeBounds
	if bbox != nil {
		resolved, failure := resolveRect(captureBounds, bbox.Space, bbox.X, bbox.Y, bbox.W, bbox.H)
		if failure != nil {
			return 0, failure.Message
		}
		target = resolved
	}
	if target.W <= 0 || target.H <= 0 {
		return 0, "the comparison area is empty"
	}
	if beforeBounds.W != afterBounds.W || beforeBounds.H != afterBounds.H {
		return 0, "before/after frame dimensions changed; verification is unverifiable"
	}
	stepX := target.W / 512
	if stepX < 1 {
		stepX = 1
	}
	stepY := target.H / 512
	if stepY < 1 {
		stepY = 1
	}
	startX := target.X - beforeBounds.X
	startY := target.Y - beforeBounds.Y
	sampled := 0
	changed := 0
	for y := 0; y < target.H; y += stepY {
		row := startY + y
		if row < 0 || row >= beforeBounds.H {
			continue
		}
		for x := 0; x < target.W; x += stepX {
			column := startX + x
			if column < 0 || column >= beforeBounds.W {
				continue
			}
			offset := (row*beforeBounds.W + column) * 4
			if offset+3 >= len(beforePixels) || offset+3 >= len(afterPixels) {
				continue
			}
			sampled++
			if absInt(int(beforePixels[offset])-int(afterPixels[offset])) > 8 ||
				absInt(int(beforePixels[offset+1])-int(afterPixels[offset+1])) > 8 ||
				absInt(int(beforePixels[offset+2])-int(afterPixels[offset+2])) > 8 {
				changed++
			}
		}
	}
	if sampled == 0 {
		return 0, "the comparison area is outside the captured frame"
	}
	return float64(changed) / float64(sampled), ""
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func (s *Server) storeAfter(record *snapshotRecord, pinned profile.PinnedProfile, pixels []byte, bounds desktop.Rect, captureErr error, includeFrames bool) map[string]any {
	if captureErr != nil || len(pixels) == 0 {
		return nil
	}
	snapshotID, err := newSnapshotID()
	if err != nil {
		return nil
	}
	now := s.now().UTC()
	after := &snapshotRecord{
		ID:             snapshotID,
		CreatedAt:      now,
		ExpiresAt:      now.Add(snapshotTTL),
		Profile:        record.Profile,
		Observers:      record.Observers,
		Target:         record.Target,
		TargetIdentity: record.TargetIdentity,
		CaptureBounds:  bounds,
		Monitors:       record.Monitors,
	}
	frame := noFrameMeta()
	if includeFrames {
		encoded, outW, outH, mime, encodeErr := desktop.Encode(pixels, bounds.W, bounds.H, desktop.CaptureOptions{
			Format:  "jpeg",
			Quality: 80,
			MaxEdge: 1920,
		})
		if encodeErr == nil {
			meta, writeErr := s.frames.write(snapshotID, "jpeg", encoded, outW, outH)
			if writeErr == nil {
				meta.URL = s.BaseURL() + "/cu/v1/frames/" + snapshotID
				after.Frame = meta
				frame = meta
			}
		}
		_ = mime
	}
	s.snapshots.add(after)
	return map[string]any{
		"snapshot_id":      after.ID,
		"snapshot_version": after.Version,
		"frame":            frame.wire(),
	}
}

func (s *Server) actionReceipt(record *snapshotRecord, pinned profile.PinnedProfile, backend, provider string, action *actAction, plan *actionPlan, before, after map[string]any, verification actVerification, actionErr error, injected bool, elapsedMS int64, released bool) map[string]any {
	receipt := s.baseActReceipt(record, pinned, backend, action, plan, before, after, verification, elapsedMS, released)
	if actionErr != nil {
		code, category, message, retryable := executionError(actionErr)
		receipt["ok"] = false
		receipt["effect"] = "unverifiable"
		receipt["delivery"] = "delivery_uncertain"
		receipt["retryable"] = retryable && !injected
		errorDetails := map[string]any{
			"stage":    "after_injection",
			"released": released,
		}
		var api *apiError
		if errors.As(actionErr, &api) {
			for key, value := range api.Details {
				if _, exists := errorDetails[key]; !exists {
					errorDetails[key] = value
				}
			}
			if attributed, ok := api.Details["provider"].(string); ok && attributed != "" {
				provider = attributed
			}
		}
		if provider != "" && (code == "backend_unavailable" || code == "unsupported_capability" || code == "stale_snapshot") {
			errorDetails["provider"] = provider
		}
		receipt["error"] = map[string]any{
			"code":      code,
			"category":  category,
			"message":   message,
			"retryable": retryable,
			"details":   errorDetails,
		}
		return receipt
	}
	receipt["ok"] = !verification.failed
	receipt["effect"] = verification.effect
	receipt["delivery"] = verification.delivery
	receipt["retryable"] = false
	if verification.failed {
		receipt["error"] = map[string]any{
			"code":      "verification_failed",
			"category":  "verification_failed",
			"message":   "the action was delivered but the expectation did not hold",
			"retryable": false,
			"details":   map[string]any{"stage": "after_injection", "released": released},
		}
	} else {
		receipt["error"] = nil
	}
	return receipt
}

func executionError(err error) (code, category, message string, retryable bool) {
	var failure *apiError
	if errors.As(err, &failure) {
		return failure.Code, macroCategory(failure.Code, failure), failure.Message, failure.Retryable
	}
	switch {
	case errors.Is(err, desktop.ErrInputDenied):
		return "input_denied", "input_denied", "the operating system denied input injection", false
	case errors.Is(err, desktop.ErrUnavailable):
		return "backend_unavailable", "unsupported", "desk input became unavailable", false
	case errors.Is(err, desktop.ErrUnsupported):
		return "unsupported_capability", "unsupported", "desk input is not supported on this platform", false
	default:
		return "internal", "unsupported", "the action failed after input injection", false
	}
}

func (s *Server) cancelledReceiptWith(record *snapshotRecord, pinned profile.PinnedProfile, backend string, action *actAction, plan *actionPlan, reason string, before, after map[string]any, captureErr error, delivery string, elapsedMS int64, released bool) map[string]any {
	verification := actVerification{kind: "none", detail: map[string]any{}}
	if captureErr != nil {
		verification.detail["capture_error"] = captureErr.Error()
	}
	receipt := s.baseActReceipt(record, pinned, backend, action, plan, before, after, verification, elapsedMS, released)
	code, category, message := cancellationError(reason)
	receipt["ok"] = false
	receipt["effect"] = "unverifiable"
	receipt["delivery"] = delivery
	receipt["retryable"] = false
	details := map[string]any{
		"stage":    "after_injection",
		"released": released,
		"reason":   reason,
	}
	if delivery == "not_delivered" {
		details["stage"] = "before_injection"
	}
	receipt["error"] = map[string]any{
		"code":      code,
		"category":  category,
		"message":   message,
		"retryable": false,
		"details":   details,
	}
	return receipt
}

func cancellationError(reason string) (code, category, message string) {
	switch reason {
	case "timeout":
		return "timeout", "timeout", "the action did not finish before its timeout"
	case "user_takeover":
		return "user_takeover", "user_takeover", "the local user took over input"
	case "stopped":
		return "stopped", "cancelled", "the local stop gate was raised"
	default:
		return "cancelled", "cancelled", "the action was cancelled"
	}
}

func (s *Server) baseActReceipt(record *snapshotRecord, pinned profile.PinnedProfile, backend string, action *actAction, plan *actionPlan, before, after map[string]any, verification actVerification, elapsedMS int64, released bool) map[string]any {
	var resolved any
	if plan != nil && plan.resolved != nil {
		resolved = rectWire(*plan.resolved)
	}
	var bbox any
	if plan != nil && plan.bbox != nil {
		bbox = plan.bbox
	}
	var verificationOK any
	if verification.ok != nil {
		verificationOK = *verification.ok
	}
	var ref any
	if plan != nil && plan.ref != "" {
		ref = plan.ref
	}
	detail := map[string]any{"released": released}
	if plan != nil {
		if plan.semanticProvider != "" {
			detail["provider"] = plan.semanticProvider
		}
		if plan.semanticPattern != "" {
			detail["pattern"] = plan.semanticPattern
		}
		if plan.sensitive {
			detail["sensitive"] = true
		}
		if plan.frameID != "" {
			detail["frame_id"] = plan.frameID
		}
	}
	return map[string]any{
		"ok":                true,
		"request_id":        "",
		"action_id":         "",
		"idempotent_replay": false,
		"action":            actionEcho(action),
		"backend":           backend,
		"profile": map[string]any{
			"id":                pinned.ProfileID,
			"version":           pinned.Version,
			"document_revision": pinned.DocumentRevision,
		},
		"target": map[string]any{
			"ref":             ref,
			"bbox_normalized": bbox,
			"resolved":        resolved,
		},
		"window_activated": plan != nil && plan.windowActivated,
		"before":           before,
		"after":            after,
		"verification": map[string]any{
			"kind":   verification.kind,
			"ok":     verificationOK,
			"detail": verification.detail,
		},
		"effect":     "unverifiable",
		"delivery":   "delivered_unverified",
		"retryable":  false,
		"elapsed_ms": elapsedMS,
		"error":      nil,
		"detail":     detail,
	}
}

func actionEcho(action *actAction) map[string]any {
	echo := map[string]any{"type": action.Type}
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
		echo["button"] = button
		echo["click_count"] = count
	case "type_text", "set_value":
		echo["text_length"] = len([]rune(action.Text))
	case "press", "hotkey":
		echo["keys"] = action.Keys
	case "scroll":
		echo["direction"] = action.Direction
		if action.Amount != nil {
			echo["amount"] = *action.Amount
		}
	case "drag":
		if action.DurationMS != nil {
			echo["duration_ms"] = *action.DurationMS
		}
	case "macro":
		echo["name"] = macroName(action.Macro)
	case "invoke":
		if action.Pattern != "" {
			echo["pattern"] = action.Pattern
		}
	}
	return echo
}

func (s *Server) handleActCancel(w http.ResponseWriter, r *http.Request, actionID string) {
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
	actionID = strings.ToLower(actionID)
	if !uuidPattern.MatchString(actionID) {
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "unknown action id"))
		return
	}
	switch s.actions.cancel(actionID, token.ID, "cancelled") {
	case cancelActive:
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":               true,
			"action_id":        actionID,
			"cancel_requested": true,
			"error":            nil,
		})
		return
	case cancelFinished:
		writeAPIError(w, newUUID(), newAPIError(http.StatusConflict, "not_cancellable", "the action already finished"))
		return
	default:
		// Unknown and other-token actions are indistinguishable to avoid leaking
		// the existence of another token's request.
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "unknown action id"))
	}
}
