package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/profile"
	"github.com/jixoai/desk/go/internal/cu/uia"
)

// --- fake UIA Pattern action source -----------------------------------------

func (f *fakeServiceUIA) ActionsAvailable() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.actionsAvailable
}

func (f *fakeServiceUIA) Execute(ctx context.Context, req uia.ActionRequest) (*uia.ActionResult, error) {
	f.mu.Lock()
	f.actionCalls++
	f.lastAction = req
	block := f.actionBlock
	result := f.actionResult
	err := f.actionErr
	available := f.actionsAvailable
	f.mu.Unlock()
	if !available {
		return nil, uia.ErrNotSupported
	}
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return result, err
	}
	if result == nil {
		return &uia.ActionResult{Backend: "uia_pattern", Pattern: req.Pattern, Injected: true}, nil
	}
	return result, nil
}

func (f *fakeServiceUIA) setAction(result *uia.ActionResult, err error) {
	f.mu.Lock()
	f.actionResult = result
	f.actionErr = err
	f.mu.Unlock()
}

func (f *fakeServiceUIA) actions() (int, uia.ActionRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.actionCalls, f.lastAction
}

// --- helpers ----------------------------------------------------------------

func installUIActionProfile(t *testing.T, s *testServer, act []string, fallback *profile.Fallback) {
	t.Helper()
	registry := s.server.Registry()
	if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
		ID:       "notepad-action",
		Match:    profile.Match{Exe: []string{"notepad.exe"}},
		Observe:  []string{"uia"},
		Act:      act,
		Fallback: fallback,
	}, registry.CurrentRevision(), "test", "", false); err != nil {
		t.Fatal(err)
	}
}

func installCDPActionProfile(t *testing.T, s *testServer, act []string, fallback *profile.Fallback) {
	t.Helper()
	registry := s.server.Registry()
	if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
		ID:       "browser-action",
		Match:    profile.Match{Exe: []string{"chrome.exe"}},
		Observe:  []string{"cdp"},
		Act:      act,
		Fallback: fallback,
	}, registry.CurrentRevision(), "test", "", false); err != nil {
		t.Fatal(err)
	}
}

func observeActionBody(taskID, exe string) map[string]any {
	return map[string]any{
		"task_id": taskID,
		"app":     map[string]any{"exe": exe},
		"options": map[string]any{"frame": "file", "frame_format": "jpeg", "frame_quality": 80},
	}
}

func refActBody(requestID, taskID, key, snapshotID string, version int64, actionType, ref string) map[string]any {
	action := map[string]any{
		"type":   actionType,
		"target": map[string]any{"kind": "ref", "ref": ref},
	}
	body := map[string]any{
		"request_id":       requestID,
		"task_id":          taskID,
		"idempotency_key":  key,
		"snapshot_id":      snapshotID,
		"snapshot_version": version,
		"action":           action,
		"timeout_ms":       5000,
	}
	return body
}

func withPixelExpectation(body map[string]any) map[string]any {
	action := body["action"].(map[string]any)
	action["expectation"] = map[string]any{
		"kind":              "pixel_changed",
		"bbox":              map[string]any{"space": "normalized_0_1", "x": 0.0, "y": 0.0, "w": 1.0, "h": 1.0},
		"min_changed_ratio": 0.01,
	}
	return body
}

func observeAndSnapshot(t *testing.T, s *testServer, token, exe, taskID string) (string, int64) {
	t.Helper()
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeActionBody(taskID, exe), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	return observed["snapshot_id"].(string), int64(observed["snapshot_version"].(float64))
}

func receiptError(receipt map[string]any) (code, category, delivery string) {
	failure, _ := receipt["error"].(map[string]any)
	code, _ = failure["code"].(string)
	category, _ = failure["category"].(string)
	delivery, _ = receipt["delivery"].(string)
	return
}

// --- UIA action tests -------------------------------------------------------

func TestActBackgroundActivationDoesNotSatisfyPixelExpectation(t *testing.T) {
	s, fake, input := startObserveActServer(t)
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody("task-activation"), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	fake.mu.Lock()
	fake.foreground = false
	fake.activateFn = func() { fake.bump() }
	fake.mu.Unlock()
	input.mu.Lock()
	input.noClickPixelChange = true
	input.mu.Unlock()

	body := actBody("a61f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c91", "task-activation", "task-activation:step-1", observed["snapshot_id"].(string), int64(observed["snapshot_version"].(float64)))
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != false {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	failure, _ := receipt["error"].(map[string]any)
	if failure["code"] != "verification_failed" {
		t.Fatalf("error = %+v", failure)
	}
	if receipt["delivery"] != "delivery_uncertain" {
		t.Fatalf("activation alone satisfied the expectation: %+v", receipt)
	}
	input.mu.Lock()
	defer input.mu.Unlock()
	if input.clicks != 1 {
		t.Fatalf("clicks = %d", input.clicks)
	}
}

func TestActUIAMissingElementDoesNotFallbackToDeskInput(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setAction(nil, fmt.Errorf("%w: gone", uia.ErrNoTarget))
	s, _, input := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, &profile.Fallback{
		On:  []string{"element_missing"},
		Act: []string{"desk_input"},
	})
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-no-fallback")
	body := withPixelExpectation(refActBody("f31f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c92", "task-uia-no-fallback", "task-uia-no-fallback:step-1", snapshotID, version, "click", snapshotID+":e2"))
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone || errorCode(receipt) != "stale_snapshot" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	input.mu.Lock()
	defer input.mu.Unlock()
	if input.clicks != 0 {
		t.Fatalf("element_missing fell back to old coordinates: %d", input.clicks)
	}
}

func TestActSemanticClickRejectsNonLeftAndRepeatedClicks(t *testing.T) {
	cases := []map[string]any{
		{"button": "right"},
		{"click_count": 2},
	}
	for _, overrides := range cases {
		fake := newFakeServiceUIA()
		s, _, _ := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-click-contract")
		body := refActBody("f41f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c93", "task-uia-click-contract", "task-uia-click-contract:step-1", snapshotID, version, "click", snapshotID+":e2")
		for key, value := range overrides {
			body["action"].(map[string]any)[key] = value
		}
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("%+v: act = %d %+v", overrides, status, receipt)
		}
		details, _ := receipt["error"].(map[string]any)["details"].(map[string]any)
		if details["provider"] != "uia" {
			t.Fatalf("details = %+v", details)
		}
		if calls, _ := fake.actions(); calls != 0 {
			t.Fatalf("non-left/repeated click reached the backend: %d", calls)
		}
	}
}

func TestActInvokeSetValuePatternIsRejected(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, _ := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-invoke-set")
	body := refActBody("f51f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c94", "task-uia-invoke-set", "task-uia-invoke-set:step-1", snapshotID, version, "invoke", snapshotID+":e1")
	body["action"].(map[string]any)["pattern"] = "set_value"
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusBadRequest || errorCode(receipt) != "invalid_argument" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	if calls, _ := fake.actions(); calls != 0 {
		t.Fatalf("invoke set_value reached the backend: %d", calls)
	}
}

func TestActSetValueRejectsOversizedText(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, _ := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-big-text")
	body := refActBody("f61f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c95", "task-uia-big-text", "task-uia-big-text:step-1", snapshotID, version, "set_value", snapshotID+":e1")
	body["action"].(map[string]any)["text"] = strings.Repeat("x", 64<<10+1)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusBadRequest || errorCode(receipt) != "invalid_argument" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
}

func TestActFallbackAttemptsSurviveAbortEnvelope(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setAction(nil, fmt.Errorf("%w: down", uia.ErrUnavailable))
	s, _, input := startUIAServer(t, fake, nil)
	input.failClick = &desktop.InjectionError{
		Err:      fmt.Errorf("%w: denied", desktop.ErrInputDenied),
		Injected: false,
	}
	installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, &profile.Fallback{
		On:  []string{"uia_blocked"},
		Act: []string{"desk_input"},
	})
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-attempts")
	body := refActBody("f71f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c96", "task-uia-attempts", "task-uia-attempts:step-1", snapshotID, version, "click", snapshotID+":e2")
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusConflict || errorCode(receipt) != "input_denied" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	details, _ := receipt["error"].(map[string]any)["details"].(map[string]any)
	attempts, _ := details["attempts"].([]any)
	if len(attempts) != 1 {
		t.Fatalf("details.attempts = %+v", details)
	}
	first, _ := attempts[0].(map[string]any)
	if first["backend"] != "uia_pattern" || first["category"] != "uia_blocked" {
		t.Fatalf("attempt = %+v", first)
	}
}

func TestActFallbackUsesActTailWhenFallbackChainEmpty(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setAction(nil, fmt.Errorf("%w: down", uia.ErrUnavailable))
	s, _, input := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, &profile.Fallback{
		On:      []string{"uia_blocked"},
		Observe: []string{"pixel"},
	})
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-tail")
	body := withPixelExpectation(refActBody("f81f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c97", "task-uia-tail", "task-uia-tail:step-1", snapshotID, version, "click", snapshotID+":e2"))
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true || receipt["backend"] != "desk_input" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	input.mu.Lock()
	defer input.mu.Unlock()
	if input.clicks != 1 {
		t.Fatalf("clicks = %d", input.clicks)
	}
}

func TestActUndeclaredFallbackCategoryDoesNotFallback(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setAction(nil, fmt.Errorf("%w: down", uia.ErrUnavailable))
	s, _, input := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, &profile.Fallback{
		On:  []string{"timeout"},
		Act: []string{"desk_input"},
	})
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-undeclared")
	body := refActBody("f91f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c98", "task-uia-undeclared", "task-uia-undeclared:step-1", snapshotID, version, "click", snapshotID+":e2")
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusServiceUnavailable || errorCode(receipt) != "backend_unavailable" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	input.mu.Lock()
	defer input.mu.Unlock()
	if input.clicks != 0 {
		t.Fatalf("undeclared category fell back: %d", input.clicks)
	}
}

func TestActSemanticTimeoutDoesNotFallback(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.mu.Lock()
	fake.actionBlock = true
	fake.mu.Unlock()
	s, _, input := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, &profile.Fallback{
		On:  []string{"timeout"},
		Act: []string{"desk_input"},
	})
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-timeout")
	body := refActBody("fa1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c99", "task-uia-timeout", "task-uia-timeout:step-1", snapshotID, version, "click", snapshotID+":e2")
	body["timeout_ms"] = 100
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	code, category, delivery := receiptError(receipt)
	if code != "timeout" || category != "timeout" || delivery != "delivery_uncertain" {
		t.Fatalf("receipt = %+v", receipt)
	}
	input.mu.Lock()
	defer input.mu.Unlock()
	if input.clicks != 0 {
		t.Fatalf("timeout fell back to pointer input: %d", input.clicks)
	}
}

func TestActSemanticStopAndTakeoverMidAction(t *testing.T) {
	cases := []struct {
		name   string
		stop   bool
		reason string
	}{
		{"stop", true, "stopped"},
		{"takeover", false, "user_takeover"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeServiceUIA()
			fake.mu.Lock()
			fake.actionBlock = true
			fake.mu.Unlock()
			s, _, _ := startUIAServer(t, fake, nil)
			installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
			token := s.token(t)
			snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-"+tc.name)
			body := refActBody("fb1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c9a", "task-uia-"+tc.name, "task-uia-"+tc.name+":step-1", snapshotID, version, "invoke", snapshotID+":e2")
			results := make(chan map[string]any, 1)
			go func() {
				_, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
				results <- receipt
			}()
			deadline := time.Now().Add(3 * time.Second)
			for {
				if calls, _ := fake.actions(); calls > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("action did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if tc.stop {
				if _, err := s.server.StopAI(); err != nil {
					t.Fatal(err)
				}
			} else {
				s.server.handleUserInput()
			}
			select {
			case receipt := <-results:
				code, _, delivery := receiptError(receipt)
				if code != tc.reason || delivery != "delivery_uncertain" {
					t.Fatalf("receipt = %+v", receipt)
				}
				detail, _ := receipt["detail"].(map[string]any)
				if detail["released"] != true {
					t.Fatalf("released = %+v", detail)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("stopped action did not return")
			}
		})
	}
}

func TestActCDPDisabledIsUnsupported(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, _ := startCDPServer(t, fake)
	fake.setActionOutcome("F-main", map[string]any{"found": true, "matched": true, "injected": false, "ok": false, "reason": "disabled"})
	installCDPActionProfile(t, s, []string{"cdp"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-disabled")
	body := refActBody("fc1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c9b", "task-cdp-disabled", "task-cdp-disabled:step-1", snapshotID, version, "click", snapshotID+":e1")
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	details, _ := receipt["error"].(map[string]any)["details"].(map[string]any)
	if details["provider"] != "cdp" {
		t.Fatalf("details = %+v", details)
	}
}

func TestActUIAInvokeUsesPatternWithoutPointerInput(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setAction(&uia.ActionResult{Backend: "uia_pattern", Pattern: "invoke", Injected: true}, nil)
	s, _, input := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-invoke")

	body := refActBody("a11f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-invoke", "task-uia-invoke:step-1", snapshotID, version, "invoke", snapshotID+":e2")
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	if receipt["backend"] != "uia_pattern" {
		t.Fatalf("backend = %+v", receipt["backend"])
	}
	target, _ := receipt["target"].(map[string]any)
	if target["ref"] != snapshotID+":e2" {
		t.Fatalf("target = %+v", target)
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail["provider"] != "uia" || detail["pattern"] != "invoke" {
		t.Fatalf("detail = %+v", detail)
	}
	calls, request := fake.actions()
	if calls != 1 || request.Index != 1 || request.Action != "invoke" || request.Expected.Role != "button" || request.Expected.Name != "Save" {
		t.Fatalf("UIA action request = %+v calls=%d", request, calls)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 0 {
		t.Fatalf("UIA Pattern must not inject pointer input: %d", clicks)
	}
}

func TestActUIASetValueDoesNotLeakText(t *testing.T) {
	const secret = "s3cr3t-value-xyz"
	fake := newFakeServiceUIA()
	fake.setAction(&uia.ActionResult{Backend: "uia_pattern", Pattern: "set_value", Injected: true, Sensitive: true}, nil)
	s, _, _ := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-secret")

	body := refActBody("b11f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-secret", "task-uia-secret:step-1", snapshotID, version, "set_value", snapshotID+":e3")
	body["action"].(map[string]any)["text"] = secret
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	raw, _ := json.Marshal(receipt)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("set_value text leaked into the receipt: %s", raw)
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail["sensitive"] != true {
		t.Fatalf("sensitive flag = %+v", detail)
	}
	calls, request := fake.actions()
	if calls != 1 || request.Text != secret || request.Expected.Sensitive != true {
		t.Fatalf("UIA request = %+v", request)
	}
}

func TestActUIAMissingElementAndUnsupportedAreTyped(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		fake := newFakeServiceUIA()
		fake.setAction(nil, fmt.Errorf("%w: gone", uia.ErrNoTarget))
		s, _, input := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-missing")
		body := refActBody("c11f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-missing", "task-uia-missing:step-1", snapshotID, version, "invoke", snapshotID+":e2")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusGone || errorCode(receipt) != "stale_snapshot" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		details, _ := receipt["error"].(map[string]any)["details"].(map[string]any)
		if details["reason"] != "element_unavailable" || details["provider"] != "uia" {
			t.Fatalf("details = %+v", details)
		}
		input.mu.Lock()
		defer input.mu.Unlock()
		if input.clicks != 0 {
			t.Fatalf("missing element injected pointer input: %d", input.clicks)
		}
	})

	t.Run("unsupported", func(t *testing.T) {
		fake := newFakeServiceUIA()
		fake.setAction(nil, fmt.Errorf("%w: no pattern", uia.ErrNotSupported))
		s, _, _ := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-unsupported")
		body := refActBody("d11f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-unsupported", "task-uia-unsupported:step-1", snapshotID, version, "invoke", snapshotID+":e2")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		details, _ := receipt["error"].(map[string]any)["details"].(map[string]any)
		if details["provider"] != "uia" {
			t.Fatalf("details = %+v", details)
		}
	})
}

func TestActUIAUnsupportedPlatformReturnsUnsupportedCapability(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setActionsAvailable(false)
	s, _, input := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, nil)
	token := s.token(t)

	status, meta, _ := s.request(t, http.MethodGet, "/cu/v1/meta", token, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("meta = %d %+v", status, meta)
	}
	capabilities, _ := meta["capabilities"].(map[string]any)
	backends, _ := capabilities["backends"].([]any)
	for _, raw := range backends {
		if name, _ := raw.(string); name == "uia_pattern" {
			t.Fatalf("unsupported platform advertised uia_pattern: %+v", backends)
		}
	}

	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-platform-unsupported")
	body := refActBody("c31f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7e", "task-uia-platform-unsupported", "task-uia-platform-unsupported:step-1", snapshotID, version, "invoke", snapshotID+":e2")
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	details, _ := receipt["error"].(map[string]any)["details"].(map[string]any)
	if details["provider"] != "uia" {
		t.Fatalf("details = %+v", details)
	}
	if calls, _ := fake.actions(); calls != 0 {
		t.Fatalf("unsupported platform called the UIA action source: %d", calls)
	}
	input.mu.Lock()
	defer input.mu.Unlock()
	if input.clicks != 0 {
		t.Fatalf("unsupported platform injected pointer input: %d", input.clicks)
	}
}

func TestActUIAStaleGenerationDoesNotCallAction(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, _ := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-stale")
	fake.setGeneration("uia_g2")

	body := refActBody("e11f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-stale", "task-uia-stale:step-1", snapshotID, version, "invoke", snapshotID+":e2")
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone || errorCode(receipt) != "stale_snapshot" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	if calls, _ := fake.actions(); calls != 0 {
		t.Fatalf("stale generation must not call the action backend: %d", calls)
	}
}

func TestActUIAGatesStopTakeoverAndCancel(t *testing.T) {
	t.Run("stop", func(t *testing.T) {
		fake := newFakeServiceUIA()
		s, _, _ := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-stop")
		if _, err := s.server.StopAI(); err != nil {
			t.Fatal(err)
		}
		body := refActBody("f11f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-uia-stop", "task-uia-stop:step-1", snapshotID, version, "invoke", snapshotID+":e2")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusConflict || errorCode(receipt) != "stopped" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		if calls, _ := fake.actions(); calls != 0 {
			t.Fatalf("stopped act called the backend: %d", calls)
		}
	})

	t.Run("takeover", func(t *testing.T) {
		fake := newFakeServiceUIA()
		s, _, _ := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-takeover")
		s.server.ownership.MarkTakeover()
		body := refActBody("111f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7e", "task-uia-takeover", "task-uia-takeover:step-1", snapshotID, version, "invoke", snapshotID+":e2")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusConflict || errorCode(receipt) != "user_takeover" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		if calls, _ := fake.actions(); calls != 0 {
			t.Fatalf("takeover act called the backend: %d", calls)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		fake := newFakeServiceUIA()
		fake.mu.Lock()
		fake.actionBlock = true
		fake.mu.Unlock()
		s, _, _ := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-cancel")
		requestID := "211f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7f"
		body := refActBody(requestID, "task-uia-cancel", "task-uia-cancel:step-1", snapshotID, version, "invoke", snapshotID+":e2")
		results := make(chan map[string]any, 1)
		go func() {
			_, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
			results <- receipt
		}()
		deadline := time.Now().Add(3 * time.Second)
		for {
			if calls, _ := fake.actions(); calls > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("action did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act/"+requestID+"/cancel", token, nil, nil); status != http.StatusAccepted {
			t.Fatalf("cancel = %d %+v", status, payload)
		}
		select {
		case receipt := <-results:
			code, _, delivery := receiptError(receipt)
			if code != "cancelled" || delivery != "delivery_uncertain" {
				t.Fatalf("cancel receipt = %+v", receipt)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled action did not return")
		}
		if calls, _ := fake.actions(); calls != 1 {
			t.Fatalf("cancel called the backend more than once: %d", calls)
		}
	})
}

func TestActUIAClickAndScrollPatterns(t *testing.T) {
	t.Run("click", func(t *testing.T) {
		fake := newFakeServiceUIA()
		fake.setAction(&uia.ActionResult{Backend: "uia_pattern", Pattern: "invoke", Injected: true}, nil)
		s, _, input := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-click")
		body := refActBody("a41f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c8e", "task-uia-click", "task-uia-click:step-1", snapshotID, version, "click", snapshotID+":e2")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != 200 || receipt["ok"] != true || receipt["backend"] != "uia_pattern" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		if calls, request := fake.actions(); calls != 1 || request.Action != "click" {
			t.Fatalf("request = %+v calls=%d", request, calls)
		}
		input.mu.Lock()
		defer input.mu.Unlock()
		if input.clicks != 0 {
			t.Fatalf("UIA click must not inject pointer input: %d", input.clicks)
		}
	})

	t.Run("scroll", func(t *testing.T) {
		fake := newFakeServiceUIA()
		fake.setAction(&uia.ActionResult{Backend: "uia_pattern", Pattern: "scroll", Injected: true}, nil)
		s, _, _ := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-scroll")
		body := refActBody("a51f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c8f", "task-uia-scroll", "task-uia-scroll:step-1", snapshotID, version, "scroll", snapshotID+":e1")
		body["action"].(map[string]any)["direction"] = "down"
		body["action"].(map[string]any)["amount"] = 2
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != 200 || receipt["ok"] != true {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		if calls, request := fake.actions(); calls != 1 || request.Action != "scroll" || request.Direction != "down" || request.Amount != 2 {
			t.Fatalf("request = %+v calls=%d", request, calls)
		}
	})
}

func TestActUIAFallbackToDeskInputOnBlocked(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setAction(nil, fmt.Errorf("%w: UIPI", uia.ErrUnavailable))
	s, _, input := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, &profile.Fallback{
		On:  []string{"uia_blocked"},
		Act: []string{"desk_input"},
	})
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-fallback")

	body := withPixelExpectation(refActBody("311f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c80", "task-uia-fallback", "task-uia-fallback:step-1", snapshotID, version, "click", snapshotID+":e2"))
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	if receipt["backend"] != "desk_input" || receipt["delivery"] != "delivered_verified" {
		t.Fatalf("receipt = %+v", receipt)
	}
	detail, _ := receipt["detail"].(map[string]any)
	attempts, _ := detail["attempts"].([]any)
	if len(attempts) != 1 {
		t.Fatalf("attempts = %+v", attempts)
	}
	first, _ := attempts[0].(map[string]any)
	if first["backend"] != "uia_pattern" || first["category"] != "uia_blocked" {
		t.Fatalf("attempt = %+v", first)
	}
	input.mu.Lock()
	clicks := input.clicks
	point := input.lastPoint
	input.mu.Unlock()
	if clicks != 1 || point != (desktop.Point{X: 750, Y: 125}) {
		t.Fatalf("fallback click = %d %+v", clicks, point)
	}
	target, _ := receipt["target"].(map[string]any)
	if target["ref"] != snapshotID+":e2" {
		t.Fatalf("fallback target ref = %+v", target)
	}
}

func TestActUIANoFallbackAfterUncertainOrDelivered(t *testing.T) {
	t.Run("uncertain", func(t *testing.T) {
		fake := newFakeServiceUIA()
		fake.setAction(&uia.ActionResult{Backend: "uia_pattern", Pattern: "invoke", Injected: true}, fmt.Errorf("%w: call failed", uia.ErrProtocol))
		s, _, input := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, &profile.Fallback{
			On:  []string{"uia_blocked"},
			Act: []string{"desk_input"},
		})
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-uncertain")
		body := refActBody("411f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c81", "task-uia-uncertain", "task-uia-uncertain:step-1", snapshotID, version, "click", snapshotID+":e2")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != 200 {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		code, category, delivery := receiptError(receipt)
		if code != "backend_unavailable" || category != "uia_blocked" || delivery != "delivery_uncertain" {
			t.Fatalf("receipt = %+v", receipt)
		}
		if receipt["backend"] != "uia_pattern" {
			t.Fatalf("backend = %+v", receipt["backend"])
		}
		input.mu.Lock()
		defer input.mu.Unlock()
		if input.clicks != 0 {
			t.Fatalf("uncertain action fell back to pointer input: %d", input.clicks)
		}
	})

	t.Run("verification_failed", func(t *testing.T) {
		fake := newFakeServiceUIA()
		fake.setAction(&uia.ActionResult{Backend: "uia_pattern", Pattern: "invoke", Injected: true}, nil)
		s, _, input := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, &profile.Fallback{
			On:  []string{"verification_failed"},
			Act: []string{"desk_input"},
		})
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-verify")
		body := withPixelExpectation(refActBody("511f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c82", "task-uia-verify", "task-uia-verify:step-1", snapshotID, version, "click", snapshotID+":e2"))
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != 200 || receipt["ok"] != false {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		code, category, delivery := receiptError(receipt)
		if code != "verification_failed" || category != "verification_failed" || delivery != "delivery_uncertain" {
			t.Fatalf("receipt = %+v", receipt)
		}
		detail, _ := receipt["detail"].(map[string]any)
		if detail["attempts"] != nil {
			t.Fatalf("verification failure must not fall back: %+v", detail)
		}
		input.mu.Lock()
		defer input.mu.Unlock()
		if input.clicks != 0 {
			t.Fatalf("verification failure fell back to pointer input: %d", input.clicks)
		}
	})
}

func TestActUIAIdempotentReplayDoesNotRepeatPattern(t *testing.T) {
	fake := newFakeServiceUIA()
	fake.setAction(&uia.ActionResult{Backend: "uia_pattern", Pattern: "invoke", Injected: true}, nil)
	s, _, _ := startUIAServer(t, fake, nil)
	installUIActionProfile(t, s, []string{"uia_pattern"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-replay")
	body := refActBody("611f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c83", "task-uia-replay", "task-uia-replay:step-1", snapshotID, version, "invoke", snapshotID+":e2")
	if status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil); status != 200 || receipt["ok"] != true {
		t.Fatalf("first act = %d %+v", status, receipt)
	}
	status, replay, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || replay["idempotent_replay"] != true {
		t.Fatalf("replay = %d %+v", status, replay)
	}
	if calls, _ := fake.actions(); calls != 1 {
		t.Fatalf("replay repeated the Pattern action: %d", calls)
	}
}

// --- CDP action tests -------------------------------------------------------

func TestActCDPClickRunsDOMAction(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, input := startCDPServer(t, fake)
	fake.setActionOutcome("F-main", map[string]any{
		"found": true, "matched": true, "injected": true, "ok": true, "pattern": "click",
	})
	installCDPActionProfile(t, s, []string{"cdp", "desk_input"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-click")

	body := refActBody("711f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c84", "task-cdp-click", "task-cdp-click:step-1", snapshotID, version, "click", snapshotID+":e1")
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	if receipt["backend"] != "cdp" {
		t.Fatalf("backend = %+v", receipt["backend"])
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail["provider"] != "cdp" || detail["pattern"] != "click" || detail["frame_id"] != "F-main" {
		t.Fatalf("detail = %+v", detail)
	}
	if fake.actionCalls() != 1 {
		t.Fatalf("CDP action calls = %d", fake.actionCalls())
	}
	if countMethodCall(fake.methodsSeen(), "Page.captureScreenshot") != 0 {
		t.Fatalf("unexpected screenshot: %v", fake.methodsSeen())
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 0 {
		t.Fatalf("CDP action injected pointer input: %d", clicks)
	}
}

func TestActCDPInvokePattern(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, _ := startCDPServer(t, fake)
	fake.setActionOutcome("F-main", map[string]any{
		"found": true, "matched": true, "injected": true, "ok": true, "pattern": "focus",
	})
	installCDPActionProfile(t, s, []string{"cdp"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-invoke")
	body := refActBody("721f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c90", "task-cdp-invoke", "task-cdp-invoke:step-1", snapshotID, version, "invoke", snapshotID+":e1")
	body["action"].(map[string]any)["pattern"] = "focus"
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true || receipt["backend"] != "cdp" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail["pattern"] != "focus" {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestActCDPSetValueAndMissingElement(t *testing.T) {
	t.Run("set_value", func(t *testing.T) {
		const secret = "cdp-secret-value"
		fake := newFakeServiceCDP(t)
		s, _, _ := startCDPServer(t, fake)
		fake.setActionOutcome("F-main", map[string]any{
			"found": true, "matched": true, "injected": true, "ok": true, "pattern": "set_value", "sensitive": true,
		})
		installCDPActionProfile(t, s, []string{"cdp"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-set")
		body := refActBody("811f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c85", "task-cdp-set", "task-cdp-set:step-1", snapshotID, version, "set_value", snapshotID+":e1")
		body["action"].(map[string]any)["text"] = secret
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != 200 || receipt["ok"] != true {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		raw, _ := json.Marshal(receipt)
		if strings.Contains(string(raw), secret) {
			t.Fatalf("CDP set_value text leaked: %s", raw)
		}
	})

	t.Run("missing", func(t *testing.T) {
		fake := newFakeServiceCDP(t)
		s, _, input := startCDPServer(t, fake)
		fake.setActionOutcome("F-main", map[string]any{"found": false, "matched": false, "ok": false, "injected": false})
		installCDPActionProfile(t, s, []string{"cdp"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-missing")
		body := refActBody("911f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c86", "task-cdp-missing", "task-cdp-missing:step-1", snapshotID, version, "click", snapshotID+":e1")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusGone || errorCode(receipt) != "stale_snapshot" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		details, _ := receipt["error"].(map[string]any)["details"].(map[string]any)
		if details["reason"] != "element_unavailable" || details["provider"] != "cdp" {
			t.Fatalf("details = %+v", details)
		}
		input.mu.Lock()
		defer input.mu.Unlock()
		if input.clicks != 0 {
			t.Fatalf("CDP missing element injected pointer input: %d", input.clicks)
		}
	})
}

func TestActCDPFallbackToDeskInputOnUnavailable(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, input := startCDPServer(t, fake)
	installCDPActionProfile(t, s, []string{"cdp", "desk_input"}, &profile.Fallback{
		On:  []string{"cdp_unavailable"},
		Act: []string{"desk_input"},
	})
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-fallback")
	// The DOM action fails before injection; the backend is unavailable and the
	// service is allowed to fall back to desk_input.
	fake.setActionOutcome("F-main", map[string]any{
		"found": true, "matched": true, "injected": false, "ok": false, "reason": "failed",
	})

	body := withPixelExpectation(refActBody("a21f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c87", "task-cdp-fallback", "task-cdp-fallback:step-1", snapshotID, version, "click", snapshotID+":e1"))
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	if receipt["backend"] != "desk_input" || receipt["delivery"] != "delivered_verified" {
		t.Fatalf("receipt = %+v", receipt)
	}
	detail, _ := receipt["detail"].(map[string]any)
	attempts, _ := detail["attempts"].([]any)
	if len(attempts) != 1 {
		t.Fatalf("attempts = %+v", attempts)
	}
	first, _ := attempts[0].(map[string]any)
	if first["backend"] != "cdp" || first["category"] != "cdp_unavailable" {
		t.Fatalf("attempt = %+v", first)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 1 {
		t.Fatalf("fallback clicks = %d", clicks)
	}
}

func TestActCDPNoFallbackAfterUncertainActionError(t *testing.T) {
	fake := newFakeServiceCDP(t)
	s, _, input := startCDPServer(t, fake)
	installCDPActionProfile(t, s, []string{"cdp", "desk_input"}, &profile.Fallback{
		On:  []string{"cdp_unavailable"},
		Act: []string{"desk_input"},
	})
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-uncertain")
	// The Runtime.evaluate call fails after the action expression was sent; the
	// provider reports it as possibly injected.
	fake.setActionError("evaluation failed")

	body := refActBody("a31f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c8d", "task-cdp-uncertain", "task-cdp-uncertain:step-1", snapshotID, version, "click", snapshotID+":e1")
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	code, category, delivery := receiptError(receipt)
	if code != "backend_unavailable" || category != "cdp_unavailable" || delivery != "delivery_uncertain" {
		t.Fatalf("receipt = %+v", receipt)
	}
	if receipt["backend"] != "cdp" {
		t.Fatalf("backend = %+v", receipt["backend"])
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail["attempts"] != nil {
		t.Fatalf("uncertain CDP action fell back: %+v", detail)
	}
	input.mu.Lock()
	defer input.mu.Unlock()
	if input.clicks != 0 {
		t.Fatalf("uncertain CDP action injected pointer input: %d", input.clicks)
	}
}

func TestActCDPWorldSetupTimeoutFallsBackToDeskInput(t *testing.T) {
	fake := newFakeServiceCDP(t)
	desktop := newFakeDesktop()
	desktop.window.Exe = `C:\Apps\chrome.exe`
	desktop.window.Class = "Chrome_WidgetWin_1"
	desktop.window.Title = "Example App - Chrome"
	input := newFakeInput(desktop)
	s := startTestServer(t, func(config *Config) {
		config.Desktop = desktop
		config.Input = input
		config.CDP = cdp.Config{Endpoint: fake.endpoint(), CommandTimeout: 50 * time.Millisecond}
	})
	installCDPActionProfile(t, s, []string{"cdp", "desk_input"}, &profile.Fallback{
		On:  []string{"timeout"},
		Act: []string{"desk_input"},
	})
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-world-timeout")
	// The expression is never sent: the isolated-world setup times out.
	fake.setWorldDelay(200 * time.Millisecond)

	body := withPixelExpectation(refActBody("fd1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c9c", "task-cdp-world-timeout", "task-cdp-world-timeout:step-1", snapshotID, version, "click", snapshotID+":e1"))
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true || receipt["backend"] != "desk_input" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	detail, _ := receipt["detail"].(map[string]any)
	attempts, _ := detail["attempts"].([]any)
	if len(attempts) != 1 {
		t.Fatalf("attempts = %+v", detail)
	}
	first, _ := attempts[0].(map[string]any)
	if first["backend"] != "cdp" || first["category"] != "timeout" {
		t.Fatalf("attempt = %+v", first)
	}
	input.mu.Lock()
	defer input.mu.Unlock()
	if input.clicks != 1 {
		t.Fatalf("fallback clicks = %d", input.clicks)
	}
}

func TestActCDPRefOrdinalMatchesObservationWithDuplicateNames(t *testing.T) {
	fake := newFakeServiceCDP(t)
	fake.setEvalShape(2, "A")
	fake.setEvalSecondName("A")
	s, _, _ := startCDPServer(t, fake)
	installCDPActionProfile(t, s, []string{"cdp"}, nil)
	token := s.token(t)
	snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-ordinal")
	body := refActBody("fe1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c9d", "task-cdp-ordinal", "task-cdp-ordinal:step-1", snapshotID, version, "click", snapshotID+":e2")
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	expressions := fake.actionExpressionList()
	if len(expressions) != 1 {
		t.Fatalf("action expressions = %d", len(expressions))
	}
	script := expressions[0]
	if !strings.Contains(script, "var ORDINAL = 1;") {
		t.Fatalf("ref e2 did not use the observed ordinal 1: %s", script)
	}
	if !strings.Contains(script, `var EXPECTED_NAME = "A";`) {
		t.Fatalf("duplicate-name identity was not sent: %s", script)
	}
	t.Run("executes built script in Node", func(t *testing.T) {
		action, clicked := runServiceBuiltActionScriptInNode(t, script)
		if action["found"] != true || action["matched"] != true || action["ok"] != true || action["injected"] != true {
			t.Fatalf("node action result = %+v", action)
		}
		if clicked != "second" {
			t.Fatalf("service-built script clicked %q, want second duplicate-name element at ordinal 1", clicked)
		}
	})
}

// serviceDuplicateNameHarness mirrors the observed snapshot shape: two visible
// buttons share role/name ("button"/"A") and differ only by DOM ordinal and
// data-id. The root body rectangle is zero-sized so the walk descends without
// counting it, matching the fake service's two-element snapshot.
const serviceDuplicateNameHarness = `
function makeEl(tag, opts) {
  opts = opts || {};
  var rect = opts.rect || { left: 10, top: 10, width: 20, height: 20, bottom: 30, right: 30 };
  return {
    nodeType: 1,
    tagName: tag.toUpperCase(),
    children: opts.children || [],
    style: Object.assign({ display: 'block', visibility: 'visible', opacity: '1' }, opts.style || {}),
    attributes: opts.attributes || {},
    labels: [],
    innerText: opts.innerText || '',
    textContent: opts.innerText || '',
    disabled: false,
    tabIndex: -1,
    checked: false,
    selected: false,
    readOnly: false,
    required: false,
    isContentEditable: false,
    scrollHeight: 10,
    scrollWidth: 10,
    clientHeight: 10,
    clientWidth: 10,
    scrollLeft: 0,
    scrollTop: 0,
    type: '',
    value: '',
    options: [],
    getAttribute: function (name) { return Object.prototype.hasOwnProperty.call(this.attributes, name) ? this.attributes[name] : null; },
    hasAttribute: function (name) { return Object.prototype.hasOwnProperty.call(this.attributes, name); },
    getBoundingClientRect: function () { return rect; },
    click: function () { globalThis.__clicked = this.attributes['data-id'] || this.innerText; },
    focus: function () {},
    select: function () {},
    scrollIntoView: function () {},
    scrollBy: function () {},
    dispatchEvent: function () { return true; }
  };
}
var first = makeEl('button', { innerText: 'A', attributes: { 'data-id': 'first' } });
var second = makeEl('button', { innerText: 'A', attributes: { 'data-id': 'second' } });
var body = makeEl('body', {
  children: [first, second],
  rect: { left: 0, top: 0, width: 0, height: 0, bottom: 0, right: 0 },
  scrollHeight: 300, clientHeight: 300, scrollWidth: 400, clientWidth: 400
});
var html = makeEl('html', { children: [body], rect: { left: 0, top: 0, width: 0, height: 0, bottom: 0, right: 0 } });
globalThis.document = {
  title: 'Duplicate',
  readyState: 'complete',
  body: body,
  documentElement: html,
  activeElement: body,
  hasFocus: function () { return true; },
  createEvent: function () { return { initEvent: function () {} }; }
};
globalThis.window = {
  innerWidth: 400,
  innerHeight: 300,
  scrollX: 0,
  scrollY: 0,
  pageXOffset: 0,
  pageYOffset: 0,
  screenX: 0,
  screenY: 0,
  outerWidth: 400,
  outerHeight: 300,
  devicePixelRatio: 1,
  getComputedStyle: function (el) { return el.style; },
  scrollBy: function () {},
  HTMLInputElement: { prototype: { value: '' } },
  HTMLTextAreaElement: { prototype: { value: '' } }
};
globalThis.location = { href: 'https://example.com/duplicate' };
`

func runServiceBuiltActionScriptInNode(t *testing.T, script string) (map[string]any, string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available; skipping executable DOM action test")
	}
	code := serviceDuplicateNameHarness + "\nvar __result = " + script + ";\nprocess.stdout.write(JSON.stringify({result: __result, clicked: globalThis.__clicked || ''}));"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "-e", code).Output()
	if err != nil {
		t.Fatalf("node action script failed: %v (%s)", err, output)
	}
	var decoded struct {
		Result  map[string]any `json:"result"`
		Clicked string         `json:"clicked"`
	}
	if err := json.Unmarshal(output, &decoded); err != nil {
		t.Fatalf("action output is not JSON: %v (%s)", err, output)
	}
	return decoded.Result, decoded.Clicked
}

func TestActCDPUnsupportedAndReplay(t *testing.T) {
	t.Run("unsupported", func(t *testing.T) {
		fake := newFakeServiceCDP(t)
		s, _, _ := startCDPServer(t, fake)
		fake.setActionOutcome("F-main", map[string]any{"found": true, "matched": true, "ok": false, "injected": false, "reason": "unsupported"})
		installCDPActionProfile(t, s, []string{"cdp"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-unsupported")
		body := refActBody("b21f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c88", "task-cdp-unsupported", "task-cdp-unsupported:step-1", snapshotID, version, "invoke", snapshotID+":e1")
		body["action"].(map[string]any)["pattern"] = "scroll_into_view"
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		details, _ := receipt["error"].(map[string]any)["details"].(map[string]any)
		if details["provider"] != "cdp" {
			t.Fatalf("details = %+v", details)
		}
	})

	t.Run("replay", func(t *testing.T) {
		fake := newFakeServiceCDP(t)
		s, _, _ := startCDPServer(t, fake)
		installCDPActionProfile(t, s, []string{"cdp"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "chrome.exe", "task-cdp-replay")
		body := refActBody("c21f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c89", "task-cdp-replay", "task-cdp-replay:step-1", snapshotID, version, "click", snapshotID+":e1")
		if status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil); status != 200 || receipt["ok"] != true {
			t.Fatalf("first act = %d %+v", status, receipt)
		}
		status, replay, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != 200 || replay["idempotent_replay"] != true {
			t.Fatalf("replay = %d %+v", status, replay)
		}
		if fake.actionCalls() != 1 {
			t.Fatalf("replay repeated the CDP action: %d", fake.actionCalls())
		}
	})
}

// --- routing and negative tests --------------------------------------------

func TestActSemanticBackendRoutingAndNegativeProbing(t *testing.T) {
	t.Run("default_and_wechat_zero_uia", func(t *testing.T) {
		fake := newFakeServiceUIA()
		s, _, _ := startUIAServer(t, fake, nil)
		token := s.token(t)
		// No notepad Profile is installed, so this observe/act uses the default
		// profile and must not call UIA at all.
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-negative")
		body := refActBody("d21f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c8a", "task-uia-negative", "task-uia-negative:step-1", snapshotID, version, "click", snapshotID+":e1")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		if calls, _ := fake.actions(); calls != 0 {
			t.Fatalf("default profile called UIA actions: %d", calls)
		}
	})

	t.Run("explicit_backend_not_in_chain", func(t *testing.T) {
		fake := newFakeServiceUIA()
		s, _, _ := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"desk_input"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-explicit")
		body := refActBody("e21f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c8b", "task-uia-explicit", "task-uia-explicit:step-1", snapshotID, version, "invoke", snapshotID+":e2")
		body["backend"] = "uia_pattern"
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusForbidden || errorCode(receipt) != "backend_not_allowed" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		if calls, _ := fake.actions(); calls != 0 {
			t.Fatalf("rejected explicit backend called the action source: %d", calls)
		}
	})

	t.Run("wrong_backend_for_ref", func(t *testing.T) {
		fake := newFakeServiceUIA()
		s, _, _ := startUIAServer(t, fake, nil)
		installUIActionProfile(t, s, []string{"uia_pattern", "desk_input"}, nil)
		token := s.token(t)
		snapshotID, version := observeAndSnapshot(t, s, token, "notepad.exe", "task-uia-wrong-backend")
		body := refActBody("f21f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c8c", "task-uia-wrong-backend", "task-uia-wrong-backend:step-1", snapshotID, version, "invoke", snapshotID+":e2")
		body["backend"] = "desk_input"
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		details, _ := receipt["error"].(map[string]any)["details"].(map[string]any)
		if details["provider"] != "uia" {
			t.Fatalf("details = %+v", details)
		}
	})
}

func TestMetaAdvertisesActionBackends(t *testing.T) {
	fake := newFakeServiceUIA()
	s, _, _ := startUIAServer(t, fake, nil)
	token := s.token(t)
	status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/meta", token, nil, nil)
	if status != 200 {
		t.Fatalf("meta = %d %+v", status, payload)
	}
	capabilities, _ := payload["capabilities"].(map[string]any)
	backends, _ := capabilities["backends"].([]any)
	seen := map[string]bool{}
	for _, backend := range backends {
		if name, ok := backend.(string); ok {
			seen[name] = true
		}
	}
	if !seen["uia_pattern"] || !seen["cdp"] {
		t.Fatalf("backends = %+v", backends)
	}
	if calls, _ := fake.actions(); calls != 0 {
		t.Fatalf("meta probed UIA actions: %d", calls)
	}
}
