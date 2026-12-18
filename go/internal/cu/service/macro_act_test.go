package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/macro"
	"github.com/jixoai/desk/go/internal/cu/profile"
)

func floatPointer(value float64) *float64 { return &value }
func intPointer(value int) *int           { return &value }

func normalizedBBox(x, y, w, h float64) *macro.Target {
	return &macro.Target{Kind: "normalized", Space: "normalized_0_1", X: floatPointer(x), Y: floatPointer(y), W: floatPointer(w), H: floatPointer(h)}
}

func normalizedPoint(x, y float64) *macro.Target {
	return &macro.Target{Kind: "normalized", Space: "normalized_0_1", X: floatPointer(x), Y: floatPointer(y)}
}

func baseMacro(name string) macro.Document {
	return macro.Document{
		SchemaVersion:  1,
		Name:           name,
		Description:    "test macro",
		Params:         map[string]macro.ParamSpec{},
		Preconditions:  []macro.Condition{},
		Steps:          []macro.Step{},
		Postconditions: []macro.Condition{},
	}
}

func saveMacro(t *testing.T, s *testServer, document macro.Document) macro.Document {
	t.Helper()
	stored, err := s.server.Macros().Save(document, "user:test")
	if err != nil {
		t.Fatalf("save macro: %v", err)
	}
	return stored
}

func macroActBody(requestID, taskID, key, snapshotID string, version int64, name string, params map[string]any, timeoutMS int) map[string]any {
	return map[string]any{
		"request_id":       requestID,
		"task_id":          taskID,
		"idempotency_key":  key,
		"snapshot_id":      snapshotID,
		"snapshot_version": version,
		"backend":          "auto",
		"action": map[string]any{
			"type":  "macro",
			"macro": map[string]any{"name": name, "params": params},
		},
		"timeout_ms": timeoutMS,
	}
}

func observeTask(t *testing.T, s *testServer, token, taskID string) (string, int64) {
	t.Helper()
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, observeBody(taskID), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	return payload["snapshot_id"].(string), int64(payload["snapshot_version"].(float64))
}

func TestMacroActExecutesStepsVerifiesAndReplays(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("search.send")
	document.Params = map[string]macro.ParamSpec{
		"query": {Type: macro.ParamString, Required: true, MinLength: intPointer(1), MaxLength: intPointer(100)},
	}
	document.Steps = []macro.Step{
		{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedBBox(0.5, 0.5, 0.1, 0.1)}},
		{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionTypeText, TextParam: "query"}},
		{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionPress, Keys: []string{"enter"}}},
		{Kind: macro.StepWait, WaitMS: intPointer(5)},
	}
	document.Postconditions = []macro.Condition{{Kind: macro.ConditionWindow, Field: "title_contains", Value: "Fake"}}
	saveMacro(t, s, document)

	snapshotID, version := observeTask(t, s, token, "task-macro")
	requestID := "11111111-2222-4333-8444-555555555555"
	body := macroActBody(requestID, "task-macro", "task-macro:step-1:send", snapshotID, version, "search.send", map[string]any{"query": "hello"}, 5000)

	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("macro act = %d %+v", status, receipt)
	}
	if receipt["backend"] != "desk_macro" {
		t.Fatalf("backend = %v", receipt["backend"])
	}
	action, _ := receipt["action"].(map[string]any)
	if action["type"] != "macro" || action["name"] != "search.send" {
		t.Fatalf("action echo = %+v", action)
	}
	verification, _ := receipt["verification"].(map[string]any)
	if verification["kind"] != "macro" || verification["ok"] != true {
		t.Fatalf("verification = %+v", verification)
	}
	if receipt["delivery"] != "delivered_verified" || receipt["effect"] != "confirmed" {
		t.Fatalf("delivery/effect = %+v / %+v", receipt["delivery"], receipt["effect"])
	}
	profilePayload, _ := receipt["profile"].(map[string]any)
	if profilePayload["id"] != "default" {
		t.Fatalf("profile = %+v", profilePayload)
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail["released"] != true {
		t.Fatalf("released = %v", detail["released"])
	}
	macroDetail, _ := detail["macro"].(map[string]any)
	if macroDetail["name"] != "search.send" || macroDetail["version"] != float64(1) {
		t.Fatalf("macro detail = %+v", macroDetail)
	}
	steps, _ := detail["steps"].([]any)
	if len(steps) != 4 {
		t.Fatalf("step summaries = %+v", steps)
	}
	if receipt["before"] == nil || receipt["after"] == nil {
		t.Fatalf("before/after missing: %+v", receipt)
	}
	input.mu.Lock()
	calls := append([]string(nil), input.calls...)
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 1 || len(calls) != 3 || calls[0] != "click" || calls[1] != "type_text" || calls[2] != "press" {
		t.Fatalf("input calls = %+v clicks=%d", calls, clicks)
	}

	status, replay, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || replay["idempotent_replay"] != true {
		t.Fatalf("replay = %d %+v", status, replay)
	}
	input.mu.Lock()
	if input.clicks != 1 || input.typeCalls != 1 {
		t.Fatalf("replay injected again: clicks=%d types=%d", input.clicks, input.typeCalls)
	}
	input.mu.Unlock()

	conflict := macroActBody(requestID, "task-macro", "task-macro:step-1:send", snapshotID, version, "search.send", map[string]any{"query": "different"}, 5000)
	status, conflictPayload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, conflict, nil)
	if status != 409 || errorCode(conflictPayload) != "idempotency_conflict" {
		t.Fatalf("same-key different-body = %d %+v", status, conflictPayload)
	}

	metaStatus, meta, _ := s.request(t, http.MethodGet, "/cu/v1/meta", token, nil, nil)
	if metaStatus != 200 {
		t.Fatalf("meta = %d", metaStatus)
	}
	capabilities, _ := meta["capabilities"].(map[string]any)
	backends, _ := capabilities["backends"].([]any)
	foundMacro := false
	for _, backend := range backends {
		if backend == "desk_macro" {
			foundMacro = true
		}
		if backend == "uia_pattern" || backend == "cdp" {
			t.Fatalf("unimplemented backend advertised: %+v", backends)
		}
	}
	if !foundMacro {
		t.Fatalf("desk_macro missing from capabilities: %+v", backends)
	}
}

func TestMacroParametersAndLookupErrors(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("needs.query")
	document.Params = map[string]macro.ParamSpec{
		"query": {Type: macro.ParamString, Required: true, MinLength: intPointer(1)},
	}
	document.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionTypeText, TextParam: "query"}}}
	saveMacro(t, s, document)

	snapshotID, version := observeTask(t, s, token, "task-params")
	cases := []struct {
		name   string
		params map[string]any
		status int
		code   string
	}{
		{"missing", map[string]any{}, 400, "invalid_argument"},
		{"unknown", map[string]any{"query": "x", "bogus": 1}, 400, "invalid_argument"},
		{"type", map[string]any{"query": 5}, 400, "invalid_argument"},
	}
	for index, testCase := range cases {
		body := macroActBody(fmt.Sprintf("2222222%d-2222-4333-8444-555555555555", index), "task-params",
			fmt.Sprintf("task-params:%s", testCase.name), snapshotID, version, "needs.query", testCase.params, 5000)
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != testCase.status || errorCode(payload) != testCase.code {
			t.Fatalf("%s = %d %+v", testCase.name, status, payload)
		}
	}
	input.mu.Lock()
	if input.typeCalls != 0 || input.clicks != 0 {
		t.Fatalf("validation failure injected input: %+v", input.calls)
	}
	input.mu.Unlock()

	body := macroActBody("33333333-2222-4333-8444-555555555555", "task-params", "task-params:missing-macro", snapshotID, version, "does.not.exist", map[string]any{}, 5000)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 404 || errorCode(payload) != "not_found" {
		t.Fatalf("missing macro = %d %+v", status, payload)
	}

	invalidAction := macroActBody("44444444-2222-4333-8444-555555555555", "task-params", "task-params:bad-macro", snapshotID, version, "needs.query", map[string]any{"query": "x"}, 5000)
	invalidAction["action"].(map[string]any)["macro"] = map[string]any{"name": "needs.query", "params": map[string]any{}, "extra": true}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, invalidAction, nil)
	if status != 400 || errorCode(payload) != "invalid_argument" {
		t.Fatalf("unknown macro field = %d %+v", status, payload)
	}
}

func TestMacroBackendRoutingFollowsProfileChain(t *testing.T) {
	s, _, _ := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("click.once")
	document.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}}}
	saveMacro(t, s, document)

	snapshotID, version := observeTask(t, s, token, "task-routing")

	explicit := macroActBody("55555555-2222-4333-8444-555555555555", "task-routing", "task-routing:explicit", snapshotID, version, "click.once", map[string]any{}, 5000)
	explicit["backend"] = "desk_macro"
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, explicit, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("explicit desk_macro = %d %+v", status, receipt)
	}

	wrongBackend := macroActBody("66666666-2222-4333-8444-555555555555", "task-routing", "task-routing:wrong", snapshotID, version, "click.once", map[string]any{}, 5000)
	wrongBackend["backend"] = "desk_input"
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, wrongBackend, nil)
	if status != 400 || errorCode(payload) != "unsupported_capability" {
		t.Fatalf("desk_input for macro = %d %+v", status, payload)
	}

	put := profileBody(0, "profile:fake:desk-input-only", "apply", "fake", []string{"pixel"}, []string{"desk_input"})
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/fake", token, put, nil)
	if status != 200 {
		t.Fatalf("put profile = %d %+v", status, payload)
	}

	wechatPut := profileBody(1, "profile:wechat:macro", "apply", "wechat", []string{"pixel"}, []string{"desk_input", "desk_macro"})
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut, nil)
	if status != 200 {
		t.Fatalf("put wechat = %d %+v", status, payload)
	}
	// Point the fake window at WeChat and verify the specific profile routes the
	// macro to desk_macro without enabling UIA.
	fakeDesktop, ok := s.server.desktop.(*fakeDesktop)
	if !ok || fakeDesktop == nil {
		t.Skip("desktop provider is not the fake")
	}
	fakeDesktop.mu.Lock()
	fakeDesktop.window.Exe = `C:\Apps\WeChat.exe`
	fakeDesktop.mu.Unlock()
	wechatObserve := observeBody("task-routing-wechat")
	wechatObserve["app"] = map[string]any{"exe": "WeChat.exe"}
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, wechatObserve, nil)
	if status != 200 {
		t.Fatalf("wechat observe = %d %+v", status, observed)
	}
	snapshotID = observed["snapshot_id"].(string)
	version = int64(observed["snapshot_version"].(float64))
	if observed["semantic"] != nil {
		t.Fatalf("wechat observe must not probe UIA: %+v", observed["semantic"])
	}
	wechatBody := macroActBody("78787878-2222-4333-8444-555555555555", "task-routing-wechat", "task-routing-wechat:auto", snapshotID, version, "click.once", map[string]any{}, 5000)
	status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, wechatBody, nil)
	if status != 200 || receipt["ok"] != true || receipt["backend"] != "desk_macro" {
		t.Fatalf("wechat macro = %d %+v", status, receipt)
	}
	profilePayload, _ := receipt["profile"].(map[string]any)
	if profilePayload["id"] != "wechat" {
		t.Fatalf("wechat profile = %+v", profilePayload)
	}
	fakeDesktop.mu.Lock()
	fakeDesktop.window.Exe = `C:\Apps\Fake.exe`
	fakeDesktop.mu.Unlock()

	snapshotID, version = observeTask(t, s, token, "task-routing-restricted")
	restricted := macroActBody("77777777-2222-4333-8444-555555555555", "task-routing-restricted", "task-routing-restricted:auto", snapshotID, version, "click.once", map[string]any{}, 5000)
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, restricted, nil)
	if status != 400 || errorCode(payload) != "unsupported_capability" {
		t.Fatalf("auto macro without desk_macro = %d %+v", status, payload)
	}

	restricted["backend"] = "desk_macro"
	restricted["idempotency_key"] = "task-routing-restricted:explicit"
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, restricted, nil)
	if status != 403 || errorCode(payload) != "backend_not_allowed" {
		t.Fatalf("explicit macro outside chain = %d %+v", status, payload)
	}
}

func TestMacroPreconditionAndPostconditionFailures(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)

	precondition := baseMacro("precondition.macro")
	precondition.Preconditions = []macro.Condition{{Kind: macro.ConditionWindow, Field: "title_contains", Value: "Other"}}
	precondition.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}}}
	saveMacro(t, s, precondition)
	snapshotID, version := observeTask(t, s, token, "task-precondition")
	body := macroActBody("88888888-2222-4333-8444-555555555555", "task-precondition", "task-precondition:step", snapshotID, version, "precondition.macro", map[string]any{}, 5000)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 410 || errorCode(payload) != "stale_snapshot" {
		t.Fatalf("precondition failure = %d %+v", status, payload)
	}
	input.mu.Lock()
	if input.clicks != 0 {
		t.Fatalf("precondition failure injected input: %d", input.clicks)
	}
	input.mu.Unlock()

	postcondition := baseMacro("postcondition.macro")
	postcondition.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}}}
	postcondition.Postconditions = []macro.Condition{{Kind: macro.ConditionPixelSame, BBox: normalizedBBox(0, 0, 1, 1), MinChangedRatio: floatPointer(0.5)}}
	saveMacro(t, s, postcondition)
	snapshotID, version = observeTask(t, s, token, "task-postcondition")
	body = macroActBody("99999999-2222-4333-8444-555555555555", "task-postcondition", "task-postcondition:step", snapshotID, version, "postcondition.macro", map[string]any{}, 5000)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != false {
		t.Fatalf("postcondition failure = %d %+v", status, receipt)
	}
	if errorCode(receipt) != "verification_failed" || receipt["effect"] != "suspected_noop" || receipt["delivery"] != "delivery_uncertain" {
		t.Fatalf("postcondition receipt = %+v", receipt)
	}
	if receipt["retryable"] != false {
		t.Fatalf("verification failure must not be retryable: %+v", receipt)
	}
}

func TestMacroStepFailureBeforeAndAfterInjection(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)

	preInjection := baseMacro("type.only")
	preInjection.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionTypeText, Text: "hello"}}}
	saveMacro(t, s, preInjection)
	snapshotID, version := observeTask(t, s, token, "task-pre-injection")
	input.mu.Lock()
	input.failType = &desktop.InjectionError{Err: fmt.Errorf("%w: denied", desktop.ErrInputDenied), Injected: false}
	input.mu.Unlock()
	body := macroActBody("aaaaaaaa-2222-4333-8444-555555555555", "task-pre-injection", "task-pre-injection:step", snapshotID, version, "type.only", map[string]any{}, 5000)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 409 || errorCode(payload) != "input_denied" {
		t.Fatalf("pre-injection failure = %d %+v", status, payload)
	}

	afterInjection := baseMacro("click.then.type")
	afterInjection.Steps = []macro.Step{
		{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}},
		{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionTypeText, Text: "hello"}},
	}
	saveMacro(t, s, afterInjection)
	snapshotID, version = observeTask(t, s, token, "task-after-injection")
	input.mu.Lock()
	input.failType = &desktop.InjectionError{Err: fmt.Errorf("%w: denied", desktop.ErrInputDenied), Injected: true}
	input.mu.Unlock()
	body = macroActBody("bbbbbbbb-2222-4333-8444-555555555555", "task-after-injection", "task-after-injection:step", snapshotID, version, "click.then.type", map[string]any{}, 5000)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != false {
		t.Fatalf("after-injection failure = %d %+v", status, receipt)
	}
	if errorCode(receipt) != "input_denied" || receipt["delivery"] != "delivery_uncertain" || receipt["retryable"] != false {
		t.Fatalf("after-injection receipt = %+v", receipt)
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail["released"] != true {
		t.Fatalf("released = %v", detail["released"])
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	errorDetails, _ := errorPayload["details"].(map[string]any)
	step, _ := errorDetails["step"].(map[string]any)
	if step["action"] != "type_text" {
		t.Fatalf("error step = %+v", errorDetails)
	}
}

func TestMacroTimeoutCancelAndTakeover(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)

	waiting := baseMacro("wait.long")
	waiting.Steps = []macro.Step{{Kind: macro.StepWait, WaitMS: intPointer(5000)}}
	saveMacro(t, s, waiting)
	snapshotID, version := observeTask(t, s, token, "task-timeout")
	body := macroActBody("cccccccc-2222-4333-8444-555555555555", "task-timeout", "task-timeout:step", snapshotID, version, "wait.long", map[string]any{}, 100)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || errorCode(receipt) != "timeout" {
		t.Fatalf("macro timeout = %d %+v", status, receipt)
	}
	if receipt["delivery"] != "not_delivered" || receipt["retryable"] != false {
		t.Fatalf("timeout receipt = %+v", receipt)
	}

	timeoutAction := macroActBody("dddddddd-2222-4333-8444-555555555555", "task-timeout", "task-timeout:too-long", snapshotID, version, "wait.long", map[string]any{}, 120001)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, timeoutAction, nil)
	if status != 400 || errorCode(payload) != "invalid_argument" {
		t.Fatalf("macro timeout above the cap = %d %+v", status, payload)
	}

	// Cancel while a drag is held: the final receipt must report cancellation
	// and released input, and replaying the same key must not drag again.
	drag := baseMacro("drag.hold")
	drag.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{
		Type: macro.ActionDrag, From: normalizedPoint(0.2, 0.2), To: normalizedPoint(0.8, 0.8),
	}}}
	saveMacro(t, s, drag)
	input.mu.Lock()
	input.blockDrag = true
	input.mu.Unlock()
	snapshotID, version = observeTask(t, s, token, "task-cancel")
	cancelBody := macroActBody("eeeeeeee-2222-4333-8444-555555555555", "task-cancel", "task-cancel:step", snapshotID, version, "drag.hold", map[string]any{}, 5000)
	resultCh := make(chan requestResult, 1)
	go func() {
		status, payload, _ := rawMacroRequest(s.base, http.MethodPost, "/cu/v1/act", token, cancelBody)
		resultCh <- requestResult{status: status, payload: payload}
	}()
	select {
	case <-input.dragStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("drag did not start")
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/act/eeeeeeee-2222-4333-8444-555555555555/cancel", token, nil, nil)
	if status != http.StatusAccepted || payload["cancel_requested"] != true {
		t.Fatalf("cancel = %d %+v", status, payload)
	}
	result := <-resultCh
	if result.status != 200 || errorCode(result.payload) != "cancelled" {
		t.Fatalf("cancelled act = %d %+v", result.status, result.payload)
	}
	if result.payload["delivery"] != "delivery_uncertain" {
		t.Fatalf("cancel delivery = %+v", result.payload)
	}
	detail, _ := result.payload["detail"].(map[string]any)
	if detail["released"] != true {
		t.Fatalf("cancel released = %v", detail["released"])
	}
	status, replay, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, cancelBody, nil)
	if status != 200 || replay["idempotent_replay"] != true {
		t.Fatalf("cancel replay = %d %+v", status, replay)
	}
	input.mu.Lock()
	drags := 0
	for _, call := range input.calls {
		if call == "drag" {
			drags++
		}
	}
	input.mu.Unlock()
	if drags != 1 {
		t.Fatalf("cancel replay injected again: %d drags", drags)
	}

	// Takeover during a wait must stop the macro promptly.
	waitingShort := baseMacro("wait.takeover")
	waitingShort.Steps = []macro.Step{{Kind: macro.StepWait, WaitMS: intPointer(3000)}}
	saveMacro(t, s, waitingShort)
	snapshotID, version = observeTask(t, s, token, "task-takeover")
	takeoverBody := macroActBody("ffffffff-2222-4333-8444-555555555555", "task-takeover", "task-takeover:step", snapshotID, version, "wait.takeover", map[string]any{}, 5000)
	go func() {
		status, payload, _ := rawMacroRequest(s.base, http.MethodPost, "/cu/v1/act", token, takeoverBody)
		resultCh <- requestResult{status: status, payload: payload}
	}()
	for attempt := 0; attempt < 200; attempt++ {
		if s.server.ownership.HasAIOwner() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.server.ownership.MarkTakeover()
	result = <-resultCh
	s.server.ownership.ClearTakeover()
	if result.status != 200 || errorCode(result.payload) != "user_takeover" {
		t.Fatalf("takeover act = %d %+v", result.status, result.payload)
	}

	// Stop gate: the local user stops AI control during a wait.
	stopMacro := baseMacro("wait.stop")
	stopMacro.Steps = []macro.Step{{Kind: macro.StepWait, WaitMS: intPointer(3000)}}
	saveMacro(t, s, stopMacro)
	snapshotID, version = observeTask(t, s, token, "task-stop")
	stopBody := macroActBody("1a1a1a1a-2222-4333-8444-555555555555", "task-stop", "task-stop:step", snapshotID, version, "wait.stop", map[string]any{}, 5000)
	go func() {
		status, payload, _ := rawMacroRequest(s.base, http.MethodPost, "/cu/v1/act", token, stopBody)
		resultCh <- requestResult{status: status, payload: payload}
	}()
	for attempt := 0; attempt < 200; attempt++ {
		if s.server.ownership.HasAIOwner() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := s.server.StopAI(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	result = <-resultCh
	if _, err := s.server.ResumeAI(); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if result.status != 200 || errorCode(result.payload) != "stopped" {
		t.Fatalf("stopped act = %d %+v", result.status, result.payload)
	}
	if result.payload["delivery"] != "not_delivered" {
		t.Fatalf("stopped delivery = %+v", result.payload)
	}
}

func TestMacroRepeatIfAndWaitUntil(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("repeat.if")
	document.Params = map[string]macro.ParamSpec{
		"count": {Type: macro.ParamInteger, Default: 2, Minimum: floatPointer(1), Maximum: floatPointer(5)},
		"flag":  {Type: macro.ParamBoolean, Default: true},
	}
	document.Steps = []macro.Step{
		{Kind: macro.StepRepeat, TimesParam: "count", Steps: []macro.Step{
			{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionTypeText, Text: "a"}},
		}},
		{Kind: macro.StepIf, Condition: &macro.Condition{Kind: macro.ConditionParam, Param: "flag", Op: "equals", Value: true}, Steps: []macro.Step{
			{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionPress, Keys: []string{"enter"}}},
		}},
		{Kind: macro.StepWaitUntil, TimeoutMS: intPointer(500), PollMS: intPointer(50), Condition: &macro.Condition{
			Kind: macro.ConditionPixelSame, BBox: normalizedBBox(0, 0, 1, 1), MinChangedRatio: floatPointer(0.5),
		}},
	}
	saveMacro(t, s, document)
	snapshotID, version := observeTask(t, s, token, "task-repeat")
	body := macroActBody("12121212-2222-4333-8444-555555555555", "task-repeat", "task-repeat:step", snapshotID, version, "repeat.if", map[string]any{}, 5000)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("repeat/if macro = %d %+v", status, receipt)
	}
	input.mu.Lock()
	typeCalls := input.typeCalls
	presses := input.presses
	input.mu.Unlock()
	if typeCalls != 2 || presses != 1 {
		t.Fatalf("repeat/if counts: types=%d presses=%d", typeCalls, presses)
	}
	detail, _ := receipt["detail"].(map[string]any)
	steps, _ := detail["steps"].([]any)
	if len(steps) != 4 {
		t.Fatalf("step summaries = %+v", steps)
	}
}

type requestResult struct {
	status  int
	payload map[string]any
}

func rawMacroRequest(base, method, path, token string, body any) (int, map[string]any, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Desk-CU-Contract", "1")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, err
	}
	payload := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			return 0, nil, err
		}
	}
	return response.StatusCode, payload, nil
}

func waitForCondition(t *testing.T, timeout time.Duration, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(message)
}

func TestMacroFailedPostconditionTakesPrecedenceOverUnverifiable(t *testing.T) {
	s, fake, _ := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("post.precedence")
	document.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}}}
	document.Postconditions = []macro.Condition{
		{Kind: macro.ConditionWindow, Field: "title_contains", Value: "Other"},
		{Kind: macro.ConditionPixelSame, BBox: normalizedBBox(0, 0, 1, 1), MinChangedRatio: floatPointer(0.5)},
	}
	saveMacro(t, s, document)
	snapshotID, version := observeTask(t, s, token, "task-post-precedence")
	fake.mu.Lock()
	fake.captureErr = errors.New("capture blocked")
	fake.mu.Unlock()

	body := macroActBody("abababab-2222-4333-8444-555555555555", "task-post-precedence", "task-post-precedence:step", snapshotID, version, "post.precedence", map[string]any{}, 5000)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != false {
		t.Fatalf("failed + unverifiable = %d %+v", status, receipt)
	}
	if errorCode(receipt) != "verification_failed" || receipt["effect"] != "suspected_noop" || receipt["delivery"] != "delivery_uncertain" {
		t.Fatalf("failed must win over unverifiable: %+v", receipt)
	}
	verification, _ := receipt["verification"].(map[string]any)
	detail, _ := verification["detail"].(map[string]any)
	postconditions, _ := detail["postconditions"].([]any)
	if len(postconditions) != 2 {
		t.Fatalf("postcondition details = %+v", detail)
	}
	first, _ := postconditions[0].(map[string]any)
	if first["ok"] != false {
		t.Fatalf("window postcondition = %+v", first)
	}
	if _, exists := first["actual"]; exists {
		t.Fatalf("window title leaked in condition detail: %+v", first)
	}
	if first["actual_title_length"] != float64(len("Fake")) {
		t.Fatalf("title length detail = %+v", first)
	}
	second, _ := postconditions[1].(map[string]any)
	if second["ok"] != false || second["capture_error"] == nil {
		t.Fatalf("pixel postcondition = %+v", second)
	}

	// Only an unverifiable postcondition stays delivered_unverified and ok:true.
	clear := baseMacro("post.unverifiable")
	clear.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}}}
	clear.Postconditions = []macro.Condition{
		{Kind: macro.ConditionWindow, Field: "title_contains", Value: "Fake"},
		{Kind: macro.ConditionPixelSame, BBox: normalizedBBox(0, 0, 1, 1), MinChangedRatio: floatPointer(0.5)},
	}
	saveMacro(t, s, clear)
	fake.mu.Lock()
	fake.captureErr = nil
	fake.mu.Unlock()
	snapshotID, version = observeTask(t, s, token, "task-post-unverifiable")
	fake.mu.Lock()
	fake.captureErr = errors.New("capture blocked")
	fake.mu.Unlock()
	body = macroActBody("acacacac-2222-4333-8444-555555555555", "task-post-unverifiable", "task-post-unverifiable:step", snapshotID, version, "post.unverifiable", map[string]any{}, 5000)
	status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true || receipt["effect"] != "unverifiable" || receipt["delivery"] != "delivered_unverified" {
		t.Fatalf("unverifiable-only = %d %+v", status, receipt)
	}
	if receipt["error"] != nil {
		t.Fatalf("unverifiable-only error = %+v", receipt["error"])
	}
}

func TestMacroWithoutInjectionIsHonest(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	pure := baseMacro("pure.wait")
	pure.Steps = []macro.Step{{Kind: macro.StepWait, WaitMS: intPointer(1)}}
	pure.Postconditions = []macro.Condition{{Kind: macro.ConditionWindow, Field: "title_contains", Value: "Fake"}}
	saveMacro(t, s, pure)
	snapshotID, version := observeTask(t, s, token, "task-pure-wait")
	body := macroActBody("adadadad-2222-4333-8444-555555555555", "task-pure-wait", "task-pure-wait:step", snapshotID, version, "pure.wait", map[string]any{}, 5000)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("pure wait = %d %+v", status, receipt)
	}
	if receipt["effect"] != "unverifiable" || receipt["delivery"] != "delivered_unverified" {
		t.Fatalf("pure wait effect/delivery = %+v", receipt)
	}
	if receipt["error"] != nil {
		t.Fatalf("pure wait must not emit an error: %+v", receipt["error"])
	}
	verification, _ := receipt["verification"].(map[string]any)
	if verification["kind"] != "macro" || verification["ok"] != true {
		t.Fatalf("pure wait verification = %+v", verification)
	}
	input.mu.Lock()
	if len(input.calls) != 0 {
		t.Fatalf("pure wait injected input: %+v", input.calls)
	}
	input.mu.Unlock()

	failing := baseMacro("pure.wait.fail")
	failing.Steps = []macro.Step{{Kind: macro.StepWait, WaitMS: intPointer(1)}}
	failing.Postconditions = []macro.Condition{{Kind: macro.ConditionWindow, Field: "title_contains", Value: "Other"}}
	saveMacro(t, s, failing)
	snapshotID, version = observeTask(t, s, token, "task-pure-wait-fail")
	body = macroActBody("aeaeaeae-2222-4333-8444-555555555555", "task-pure-wait-fail", "task-pure-wait-fail:step", snapshotID, version, "pure.wait.fail", map[string]any{}, 5000)
	status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != false || errorCode(receipt) != "verification_failed" {
		t.Fatalf("pure wait failure = %d %+v", status, receipt)
	}
	if receipt["error"] == nil {
		t.Fatal("pure wait failure must include a structured error")
	}
}

func capturesFor(fake *fakeDesktop) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.captures
}

func TestMacroWaitUntilDetectsGeometryChangeWithoutStaleCapture(t *testing.T) {
	s, fake, _ := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("wait.pixel")
	document.Steps = []macro.Step{{Kind: macro.StepWaitUntil, TimeoutMS: intPointer(3000), PollMS: intPointer(50), Condition: &macro.Condition{
		Kind: macro.ConditionPixelDiff, BBox: normalizedBBox(0, 0, 1, 1), MinChangedRatio: floatPointer(0.9),
	}}}
	saveMacro(t, s, document)
	snapshotID, version := observeTask(t, s, token, "task-wait-geometry")
	baselineCaptures := capturesFor(fake)
	body := macroActBody("afafafaf-2222-4333-8444-555555555555", "task-wait-geometry", "task-wait-geometry:step", snapshotID, version, "wait.pixel", map[string]any{}, 10000)
	resultCh := make(chan requestResult, 1)
	go func() {
		status, payload, _ := rawMacroRequest(s.base, http.MethodPost, "/cu/v1/act", token, body)
		resultCh <- requestResult{status: status, payload: payload}
	}()
	waitForCondition(t, 3*time.Second, func() bool { return capturesFor(fake) > baselineCaptures }, "wait_until baseline was not captured")
	fake.mu.Lock()
	fake.window.Bounds.W += 100
	capturesAtMutation := fake.captures
	fake.mu.Unlock()
	result := <-resultCh
	if result.status != http.StatusGone || errorCode(result.payload) != "stale_snapshot" {
		t.Fatalf("geometry change during wait_until = %d %+v", result.status, result.payload)
	}
	details, _ := result.payload["error"].(map[string]any)["details"].(map[string]any)
	if details["reason"] != "geometry_changed" {
		t.Fatalf("geometry reason = %+v", details)
	}
	if final := capturesFor(fake); final != capturesAtMutation {
		t.Fatalf("stale rectangle captured after geometry change: %d -> %d", capturesAtMutation, final)
	}
}

func TestMacroGeometryChangeBeforeAfterCaptureAvoidsStaleCapture(t *testing.T) {
	s, fake, input := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("click.wait")
	document.Steps = []macro.Step{
		{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}},
		{Kind: macro.StepWait, WaitMS: intPointer(1000)},
	}
	document.Postconditions = []macro.Condition{{Kind: macro.ConditionWindow, Field: "title_contains", Value: "Fake"}}
	saveMacro(t, s, document)
	snapshotID, version := observeTask(t, s, token, "task-after-geometry")
	body := macroActBody("b0b0b0b0-2222-4333-8444-555555555555", "task-after-geometry", "task-after-geometry:step", snapshotID, version, "click.wait", map[string]any{}, 5000)
	resultCh := make(chan requestResult, 1)
	go func() {
		status, payload, _ := rawMacroRequest(s.base, http.MethodPost, "/cu/v1/act", token, body)
		resultCh <- requestResult{status: status, payload: payload}
	}()
	waitForCondition(t, 3*time.Second, func() bool {
		input.mu.Lock()
		defer input.mu.Unlock()
		return input.clicks > 0
	}, "click was not injected")
	fake.mu.Lock()
	fake.window.Bounds.H += 100
	capturesAtMutation := fake.captures
	fake.mu.Unlock()
	result := <-resultCh
	if result.status != 200 || result.payload["ok"] != false {
		t.Fatalf("geometry change before after-capture = %d %+v", result.status, result.payload)
	}
	if errorCode(result.payload) != "stale_snapshot" {
		t.Fatalf("geometry error = %+v", result.payload)
	}
	if result.payload["delivery"] != "delivery_uncertain" {
		t.Fatalf("geometry delivery = %+v", result.payload["delivery"])
	}
	if final := capturesFor(fake); final != capturesAtMutation {
		t.Fatalf("stale after-frame captured: %d -> %d", capturesAtMutation, final)
	}
}

func TestMacroRuntimeActionBudgetStopsTimesParamExplosion(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	snapshotID, _ := observeTask(t, s, token, "task-budget")
	record, ok := s.server.snapshots.get(snapshotID)
	if !ok {
		t.Fatal("snapshot missing")
	}
	document := baseMacro("runtime.budget")
	document.Steps = []macro.Step{
		{Kind: macro.StepRepeat, TimesParam: "count", Steps: []macro.Step{
			{Kind: macro.StepRepeat, TimesParam: "count", Steps: []macro.Step{
				{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}},
			}},
		}},
	}
	runner := &macroRunner{
		s: s.server, ctx: context.Background(), record: record,
		pinned:   profile.PinnedProfile{ProfileID: "default", Version: 1},
		document: document, values: macro.Values{"count": macro.MaxRepeatTimes},
		state: &actionState{},
	}
	failure := runner.runSteps(document.Steps, "steps")
	if failure == nil || failure.API == nil || failure.API.Code != "invalid_argument" {
		t.Fatalf("runtime budget failure = %+v", failure)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != macro.MaxTotalActions {
		t.Fatalf("budget executed %d actions, want %d", clicks, macro.MaxTotalActions)
	}
}

func TestMacroPreInjectionFailureKeepsDetailsAndCategory(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("pre.details")
	document.Preconditions = []macro.Condition{{Kind: macro.ConditionWindow, Field: "title_contains", Value: "Fake"}}
	document.Steps = []macro.Step{
		{Kind: macro.StepWait, WaitMS: intPointer(1)},
		{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionTypeText, Text: "hello"}},
	}
	saveMacro(t, s, document)
	snapshotID, version := observeTask(t, s, token, "task-pre-details")
	input.mu.Lock()
	input.failType = &desktop.InjectionError{Err: fmt.Errorf("%w: denied", desktop.ErrInputDenied), Injected: false}
	input.mu.Unlock()
	body := macroActBody("b1b1b1b1-2222-4333-8444-555555555555", "task-pre-details", "task-pre-details:step", snapshotID, version, "pre.details", map[string]any{}, 5000)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusConflict || errorCode(payload) != "input_denied" {
		t.Fatalf("pre-injection failure = %d %+v", status, payload)
	}
	failure, _ := payload["error"].(map[string]any)
	details, _ := failure["details"].(map[string]any)
	if details["stage"] != "before_injection" || details["category"] != "input_denied" {
		t.Fatalf("failure details = %+v", details)
	}
	preconditions, _ := details["preconditions"].([]any)
	if len(preconditions) != 1 {
		t.Fatalf("precondition details lost: %+v", details)
	}
	steps, _ := details["steps"].([]any)
	if len(steps) != 2 {
		t.Fatalf("executed step details lost: %+v", details)
	}
	step, _ := details["step"].(map[string]any)
	if step["index"] != float64(2) || step["path"] != "steps[1]" || step["kind"] != "action" {
		t.Fatalf("step detail = %+v", step)
	}
	first, _ := preconditions[0].(map[string]any)
	if _, exists := first["actual"]; exists {
		t.Fatalf("precondition leaked title: %+v", first)
	}
}

func TestMacroRefTargetAndReleaseError(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	referenced := baseMacro("ref.target")
	referenced.Steps = []macro.Step{{Kind: macro.StepRepeat, Times: intPointer(2), Steps: []macro.Step{
		{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: &macro.Target{Kind: "ref", Ref: "e3"}}},
	}}}
	saveMacro(t, s, referenced)
	snapshotID, version := observeTask(t, s, token, "task-ref")
	body := macroActBody("b2b2b2b2-2222-4333-8444-555555555555", "task-ref", "task-ref:step", snapshotID, version, "ref.target", map[string]any{}, 5000)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "unsupported_capability" {
		t.Fatalf("ref target = %d %+v", status, payload)
	}
	details, _ := payload["error"].(map[string]any)["details"].(map[string]any)
	step, _ := details["step"].(map[string]any)
	if step["path"] != "steps[0].iterations[0].steps[0]" || step["index"] != float64(1) {
		t.Fatalf("nested step path = %+v", step)
	}

	release := baseMacro("release.error")
	release.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}}}
	saveMacro(t, s, release)
	snapshotID, version = observeTask(t, s, token, "task-release-macro")
	input.mu.Lock()
	input.releaseErr = errors.New("release refused")
	input.mu.Unlock()
	body = macroActBody("b3b3b3b3-2222-4333-8444-555555555555", "task-release-macro", "task-release-macro:step", snapshotID, version, "release.error", map[string]any{}, 5000)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	input.mu.Lock()
	input.releaseErr = nil
	input.mu.Unlock()
	if status != 200 || receipt["ok"] != false {
		t.Fatalf("release error = %d %+v", status, receipt)
	}
	detail, _ := receipt["detail"].(map[string]any)
	if detail["released"] != false {
		t.Fatalf("release error reported released=true: %+v", detail)
	}
}

func TestMacroWaitUntilTimeoutAndPixelPolling(t *testing.T) {
	s, fake, _ := startObserveActServer(t)
	token := s.token(t)

	timeout := baseMacro("wait.timeout")
	timeout.Steps = []macro.Step{{Kind: macro.StepWaitUntil, TimeoutMS: intPointer(100), PollMS: intPointer(50), Condition: &macro.Condition{
		Kind: macro.ConditionPixelDiff, BBox: normalizedBBox(0, 0, 1, 1), MinChangedRatio: floatPointer(0.9),
	}}}
	saveMacro(t, s, timeout)
	snapshotID, version := observeTask(t, s, token, "task-wait-timeout")
	body := macroActBody("b4b4b4b4-2222-4333-8444-555555555555", "task-wait-timeout", "task-wait-timeout:step", snapshotID, version, "wait.timeout", map[string]any{}, 5000)
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != 200 || receipt["ok"] != false || errorCode(receipt) != "timeout" {
		t.Fatalf("wait_until timeout = %d %+v", status, receipt)
	}
	if receipt["delivery"] != "not_delivered" {
		t.Fatalf("wait_until timeout delivery = %+v", receipt["delivery"])
	}

	polling := baseMacro("wait.poll")
	polling.Steps = []macro.Step{{Kind: macro.StepWaitUntil, TimeoutMS: intPointer(3000), PollMS: intPointer(50), Condition: &macro.Condition{
		Kind: macro.ConditionPixelDiff, BBox: normalizedBBox(0, 0, 1, 1), MinChangedRatio: floatPointer(0.5),
	}}}
	saveMacro(t, s, polling)
	snapshotID, version = observeTask(t, s, token, "task-wait-poll")
	baselineCaptures := capturesFor(fake)
	body = macroActBody("b5b5b5b5-2222-4333-8444-555555555555", "task-wait-poll", "task-wait-poll:step", snapshotID, version, "wait.poll", map[string]any{}, 5000)
	resultCh := make(chan requestResult, 1)
	go func() {
		status, payload, _ := rawMacroRequest(s.base, http.MethodPost, "/cu/v1/act", token, body)
		resultCh <- requestResult{status: status, payload: payload}
	}()
	waitForCondition(t, 3*time.Second, func() bool {
		return capturesFor(fake) >= baselineCaptures+2
	}, "pixel polling baseline was not captured")
	fake.bump()
	result := <-resultCh
	if result.status != 200 || result.payload["ok"] != true {
		t.Fatalf("pixel polling = %d %+v", result.status, result.payload)
	}
}

func TestMacroInitialGeometryFailureIsStaleSnapshot(t *testing.T) {
	s, fake, _ := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("initial.geometry")
	document.Steps = []macro.Step{{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}}}
	saveMacro(t, s, document)
	snapshotID, version := observeTask(t, s, token, "task-initial-geometry")
	fake.mu.Lock()
	fake.window.Bounds.X += 25
	capturesAtMutation := fake.captures
	fake.mu.Unlock()
	body := macroActBody("b7b7b7b7-2222-4333-8444-555555555555", "task-initial-geometry", "task-initial-geometry:step", snapshotID, version, "initial.geometry", map[string]any{}, 5000)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone || errorCode(payload) != "stale_snapshot" {
		t.Fatalf("initial geometry = %d %+v", status, payload)
	}
	failure, _ := payload["error"].(map[string]any)
	details, _ := failure["details"].(map[string]any)
	if details["reason"] != "geometry_changed" || details["stage"] != "before_injection" || details["category"] != "element_missing" {
		t.Fatalf("initial geometry details = %+v", details)
	}
	if final := capturesFor(fake); final != capturesAtMutation {
		t.Fatalf("initial geometry captured a stale rectangle: %d -> %d", capturesAtMutation, final)
	}
}

func TestMacroTimesParamOutOfRangeAtRuntime(t *testing.T) {
	s, _, input := startObserveActServer(t)
	token := s.token(t)
	document := baseMacro("times.param")
	document.Params = map[string]macro.ParamSpec{
		"count": {Type: macro.ParamInteger, Required: true},
	}
	document.Steps = []macro.Step{{Kind: macro.StepRepeat, TimesParam: "count", Steps: []macro.Step{
		{Kind: macro.StepAction, Action: &macro.Action{Type: macro.ActionClick, Target: normalizedPoint(0.5, 0.5)}},
	}}}
	saveMacro(t, s, document)
	snapshotID, version := observeTask(t, s, token, "task-times-param")
	body := macroActBody("b6b6b6b6-2222-4333-8444-555555555555", "task-times-param", "task-times-param:step", snapshotID, version, "times.param", map[string]any{"count": macro.MaxRepeatTimes + 1}, 5000)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_argument" {
		t.Fatalf("runtime times_param = %d %+v", status, payload)
	}
	input.mu.Lock()
	if input.clicks != 0 {
		t.Fatalf("times_param out of range injected input: %d", input.clicks)
	}
	input.mu.Unlock()
}
