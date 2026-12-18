package cli

import (
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/service"
)

func TestSnapshotBindingReferenceShapesAndConflicts(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-a")
	desk.addSnapshot("snap-b")

	drag := map[string]any{
		"name": "act.vision.drag", "task_id": "task-drag", "idempotency_key": "task-drag:step-1:drag",
		"delivery": "foreground",
		"from":     map[string]any{"snapshot_id": "snap-a", "space": "normalized_1000", "x": 100, "y": 100},
		"to":       map[string]any{"snapshot_id": "snap-a", "space": "normalized_1000", "x": 900, "y": 900},
	}
	code, stdout, _ := runCLIStdin(t, commandJSON(t, drag), "exec", "-")
	if code != 0 {
		t.Fatalf("reference drag exit=%d stdout=%s", code, stdout)
	}
	if snapshot := desk.lastCallTo("/cu/v1/act").body["snapshot_id"]; snapshot != "snap-a" {
		t.Fatalf("drag act snapshot = %v", snapshot)
	}

	conflictDrag := map[string]any{
		"name": "act.vision.drag", "task_id": "task-drag", "idempotency_key": "task-drag:step-2:drag",
		"delivery": "foreground", "snapshot_id": "snap-b",
		"from": map[string]any{"snapshot_id": "snap-a", "space": "normalized_1000", "x": 100, "y": 100},
		"to":   map[string]any{"snapshot_id": "snap-a", "space": "normalized_1000", "x": 900, "y": 900},
	}
	before := len(desk.callsSnapshot())
	code, stdout, _ = runCLIStdin(t, commandJSON(t, conflictDrag), "exec", "-")
	if code != 2 {
		t.Fatalf("conflict drag exit=%d", code)
	}
	if reply := decodeJSON(t, stdout); reply["code"] != "INVALID_ARGS" {
		t.Fatalf("reply = %+v", reply)
	}
	if len(desk.callsSnapshot()) != before {
		t.Fatal("conflicting drag must not reach Desk")
	}

	mixedDrag := map[string]any{
		"name": "act.vision.drag", "task_id": "task-drag", "idempotency_key": "task-drag:step-3:drag",
		"delivery": "foreground",
		"from":     map[string]any{"snapshot_id": "snap-a", "space": "normalized_1000", "x": 100, "y": 100},
		"to":       map[string]any{"snapshot_id": "snap-b", "space": "normalized_1000", "x": 900, "y": 900},
	}
	code, stdout, _ = runCLIStdin(t, commandJSON(t, mixedDrag), "exec", "-")
	if code != 2 {
		t.Fatalf("mixed drag exit=%d", code)
	}
	if reply := decodeJSON(t, stdout); reply["code"] != "INVALID_ARGS" {
		t.Fatalf("reply = %+v", reply)
	}

	conflictClick := map[string]any{
		"name": "act.vision.click", "task_id": "task-click", "idempotency_key": "task-click:step-1:click",
		"delivery": "foreground", "snapshot_id": "snap-b",
		"point": map[string]any{"snapshot_id": "snap-a", "space": "pixels", "x": 10, "y": 10},
	}
	code, stdout, _ = runCLIStdin(t, commandJSON(t, conflictClick), "exec", "-")
	if code != 2 {
		t.Fatalf("conflict click exit=%d", code)
	}
	if reply := decodeJSON(t, stdout); reply["code"] != "INVALID_ARGS" {
		t.Fatalf("reply = %+v", reply)
	}

	scroll := map[string]any{
		"name": "act.vision.scroll", "task_id": "task-scroll", "idempotency_key": "task-scroll:step-1:scroll",
		"delivery": "foreground", "direction": "down",
		"at": map[string]any{"snapshot_id": "snap-a", "space": "normalized_1000", "x": 250, "y": 250},
	}
	code, stdout, _ = runCLIStdin(t, commandJSON(t, scroll), "exec", "-")
	if code != 0 {
		t.Fatalf("reference scroll exit=%d stdout=%s", code, stdout)
	}
	if snapshot := desk.lastCallTo("/cu/v1/act").body["snapshot_id"]; snapshot != "snap-a" {
		t.Fatalf("scroll act snapshot = %v", snapshot)
	}
	action, _ := desk.lastCallTo("/cu/v1/act").body["action"].(map[string]any)
	if action["amount"] != float64(3) {
		t.Fatalf("scroll default amount = %v", action["amount"])
	}
}

func TestTimeoutNotDeliveredAndRetryableArePreserved(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-1")
	desk.actPayload = map[string]any{
		"ok": false, "request_id": "request", "action_id": "request", "idempotent_replay": false,
		"action": map[string]any{"type": "click"}, "backend": "desk_input",
		"profile": map[string]any{"id": "default", "version": 1}, "target": map[string]any{},
		"before": nil, "after": nil,
		"verification": map[string]any{"kind": "none", "ok": nil, "detail": map[string]any{}},
		"effect":       "unverifiable", "delivery": "not_delivered", "retryable": true,
		"error": map[string]any{"code": "timeout", "category": "timeout", "message": "timeout before injection",
			"retryable": true, "details": map[string]any{"stage": "before_injection"}},
	}
	command := map[string]any{
		"name": "act.vision.click", "task_id": "task-timeout", "idempotency_key": "task-timeout:step-1:click",
		"snapshot_id": "snap-1", "delivery": "foreground",
		"point": map[string]any{"space": "normalized_1000", "x": 10, "y": 10},
	}
	code, stdout, _ := runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 1 {
		t.Fatalf("timeout exit=%d stdout=%s", code, stdout)
	}
	reply := decodeJSON(t, stdout)
	if reply["code"] != "E_TIMEOUT" || reply["retryable"] != true {
		t.Fatalf("reply = %+v", reply)
	}
	disposition, _ := reply["disposition"].(map[string]any)
	if disposition["delivery"] != "not_delivered" || disposition["retry"] != "safe" {
		t.Fatalf("disposition = %+v", disposition)
	}
	detail, _ := reply["detail"].(map[string]any)
	deskDetail, _ := detail["desk"].(map[string]any)
	if deskDetail["delivery"] != "not_delivered" {
		t.Fatalf("detail.desk = %+v", deskDetail)
	}

	desk.actStatus = http.StatusServiceUnavailable
	desk.actPayload = map[string]any{
		"ok": false, "request_id": "request",
		"error": map[string]any{"code": "backend_unavailable", "message": "desk input unavailable",
			"retryable": true, "details": map[string]any{"provider": "desk_input"}},
	}
	command["idempotency_key"] = "task-timeout:step-2:click"
	code, stdout, _ = runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 1 {
		t.Fatalf("backend exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	if reply["code"] != "E_OFFLINE" || reply["retryable"] != true {
		t.Fatalf("reply = %+v", reply)
	}
	detail, _ = reply["detail"].(map[string]any)
	if detail["provider"] != "desk_input" {
		t.Fatalf("detail.provider = %v", detail["provider"])
	}
}

func TestScrollDefaultsAndDerivedSnapshot(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-1")
	command := map[string]any{
		"name": "act.vision.scroll", "task_id": "task-scroll", "idempotency_key": "task-scroll:step-1:scroll",
		"delivery": "foreground", "direction": "down", "snapshot_id": "snap-1",
	}
	code, stdout, _ := runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 0 {
		t.Fatalf("scroll exit=%d stdout=%s", code, stdout)
	}
	action, _ := desk.lastCallTo("/cu/v1/act").body["action"].(map[string]any)
	if action["amount"] != float64(3) {
		t.Fatalf("amount = %v", action["amount"])
	}
	target, _ := action["target"].(map[string]any)
	if target["kind"] != "point" || target["x"] != 0.5 || target["y"] != 0.5 {
		t.Fatalf("default at = %+v", target)
	}

	desk.observe = visionObserveFixture("snap-derived", 800, 600)
	delete(command, "snapshot_id")
	command["idempotency_key"] = "task-scroll:step-2:scroll"
	code, stdout, _ = runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 0 {
		t.Fatalf("derived scroll exit=%d stdout=%s", code, stdout)
	}
	if snapshot := desk.lastCallTo("/cu/v1/act").body["snapshot_id"]; snapshot != "snap-derived" {
		t.Fatalf("derived scroll snapshot = %v", snapshot)
	}
}

func TestTokenFileRawSecret(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, "")
	desk.observe = visionObserveFixture("snap-1", 800, 600)
	secret := "dcu1_tok_test_secretvalue"
	desk.token = secret
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("  "+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DESK_CU_TOKEN_FILE", path)
	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "vision", "task_id": "task"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("token file exit=%d stdout=%s", code, stdout)
	}
	if auth := desk.lastCall().auth; auth != "Bearer "+secret {
		t.Fatalf("auth header = %q", auth)
	}
	if strings.Contains(stdout, secret) {
		t.Fatal("token leaked")
	}

	jsonPath := filepath.Join(t.TempDir(), "token-json")
	if err := os.WriteFile(jsonPath, []byte(`{"token":"secret-value"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DESK_CU_TOKEN_FILE", jsonPath)
	before := len(desk.callsSnapshot())
	code, stdout, _ = runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("json token exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["code"] != "E_PERMISSION_MISSING" {
		t.Fatalf("reply = %+v", reply)
	}
	if len(desk.callsSnapshot()) != before {
		t.Fatal("invalid token file must not reach Desk")
	}

	t.Setenv("DESK_CU_TOKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	code, stdout, _ = runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("missing token exit=%d", code)
	}
	if reply = decodeJSON(t, stdout); reply["code"] != "E_PERMISSION_MISSING" {
		t.Fatalf("reply = %+v", reply)
	}
}

func TestActSentButUnparseableOrRedirectedIsUncertain(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-1")
	desk.actNonJSON = true
	command := map[string]any{
		"name": "act.vision.click", "task_id": "task-uncertain", "idempotency_key": "task-uncertain:step-1:click",
		"snapshot_id": "snap-1", "delivery": "foreground",
		"point": map[string]any{"space": "normalized_1000", "x": 10, "y": 10},
	}
	code, stdout, _ := runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 1 {
		t.Fatalf("non-json exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["code"] != "ACTION_OUTCOME_UNKNOWN" {
		t.Fatalf("reply = %+v", reply)
	}
	disposition, _ := reply["disposition"].(map[string]any)
	if disposition["delivery"] != "delivery_uncertain" || disposition["retry"] != "unsafe" {
		t.Fatalf("disposition = %+v", disposition)
	}

	desk.actNonJSON = false
	desk.redirect = true
	command["idempotency_key"] = "task-uncertain:step-2:click"
	code, stdout, _ = runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 1 {
		t.Fatalf("redirect act exit=%d", code)
	}
	if reply = decodeJSON(t, stdout); reply["code"] != "ACTION_OUTCOME_UNKNOWN" {
		t.Fatalf("redirect reply = %+v", reply)
	}
}

func TestSnapshotErrorsDistinguishAuthAndServerFailures(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-1")
	desk.snapshotStatus["snap-1"] = http.StatusUnauthorized
	command := map[string]any{
		"name": "act.vision.click", "task_id": "task-snap", "idempotency_key": "task-snap:step-1:click",
		"snapshot_id": "snap-1", "delivery": "foreground",
		"point": map[string]any{"space": "pixels", "x": 10, "y": 10},
	}
	code, stdout, _ := runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 1 {
		t.Fatalf("auth snapshot exit=%d", code)
	}
	if reply := decodeJSON(t, stdout); reply["code"] != "E_PERMISSION_MISSING" {
		t.Fatalf("reply = %+v", reply)
	}

	desk.snapshotStatus["snap-1"] = http.StatusInternalServerError
	command["idempotency_key"] = "task-snap:step-2:click"
	code, stdout, _ = runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 1 {
		t.Fatalf("server snapshot exit=%d", code)
	}
	if reply := decodeJSON(t, stdout); reply["code"] != "E_OFFLINE" {
		t.Fatalf("reply = %+v", reply)
	}

	desk.snapshotStatus["snap-1"] = http.StatusNotFound
	command["idempotency_key"] = "task-snap:step-3:click"
	code, stdout, _ = runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 1 {
		t.Fatalf("missing snapshot exit=%d", code)
	}
	if reply := decodeJSON(t, stdout); reply["code"] != "STALE_TARGET" {
		t.Fatalf("reply = %+v", reply)
	}
}

func TestRegionPixelsAreNormalizedAndBoundsSanitized(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observeQueue = []map[string]any{
		visionObserveFixture("snap-preliminary", 800, 600),
		visionObserveFixture("snap-final", 800, 600),
	}
	command := commandJSON(t, map[string]any{
		"name": "observe.capture", "mode": "vision", "task_id": "task-region",
		"target": map[string]any{"title": "WeChat"},
		"region": map[string]any{"space": "pixels", "x": 400, "y": 150, "w": 200, "h": 300},
	})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("region exit=%d stdout=%s", code, stdout)
	}
	finalCall := desk.lastCallTo("/cu/v1/observe")
	region, _ := finalCall.body["region"].(map[string]any)
	if region["space"] != "normalized_0_1" {
		t.Fatalf("region = %+v", region)
	}
	if math.Abs(region["x"].(float64)-0.5) > 1e-9 || math.Abs(region["y"].(float64)-0.25) > 1e-9 ||
		math.Abs(region["w"].(float64)-0.25) > 1e-9 || math.Abs(region["h"].(float64)-0.5) > 1e-9 {
		t.Fatalf("region = %+v", region)
	}
	reply := decodeJSON(t, stdout)
	detail, _ := reply["detail"].(map[string]any)
	if _, exists := detail["capture_bounds"]; exists {
		t.Fatal("detail must not carry the physical capture_bounds")
	}
	if target, _ := detail["target"].(map[string]any); target != nil {
		if _, exists := target["bounds"]; exists {
			t.Fatal("detail.target must not carry physical bounds")
		}
	}

	desk.observeQueue = []map[string]any{visionObserveFixture("snap-preliminary", 800, 600)}
	bad := commandJSON(t, map[string]any{
		"name": "observe.capture", "mode": "vision", "task_id": "task-region",
		"region": map[string]any{"space": "pixels", "x": 900, "y": 10, "w": 10, "h": 10},
	})
	code, stdout, _ = runCLIStdin(t, bad, "exec", "-")
	if code != 1 {
		t.Fatalf("out of bounds region exit=%d", code)
	}
	if reply := decodeJSON(t, stdout); reply["code"] != "STALE_TARGET" {
		t.Fatalf("reply = %+v", reply)
	}
}

func TestParameterValidationBeforeSend(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-1")
	cases := []map[string]any{
		{"name": "observe.capture", "mode": "vision", "task_id": "task", "request_id": "not-a-uuid"},
		{"name": "observe.capture", "mode": "vision", "task_id": "task", "profile_id": 7},
		{"name": "observe.capture", "mode": "vision", "task_id": "task", "target": map[string]any{"title": 7}},
		{"name": "observe.ax_query", "task_id": "task", "snapshot_id": "snap-1", "limit": 0},
		{"name": "observe.ax_query", "task_id": "task", "snapshot_id": "snap-1", "role": 7},
		{"name": "act.ax.click", "task_id": "task", "idempotency_key": "task:step-1:ax",
			"element": map[string]any{"snapshot_id": "snap-1", "ref": "e1"}, "count": 4},
		{"name": "act.vision.click", "task_id": "task", "idempotency_key": "task:step-1:click",
			"snapshot_id": "snap-1", "delivery": "foreground", "timeout_ms": 0,
			"point": map[string]any{"space": "normalized_1000", "x": 10, "y": 10}},
		{"name": "act.vision.click", "task_id": "task", "idempotency_key": "task:step-2:click",
			"snapshot_id": "snap-1", "delivery": "foreground", "snapshot_version": 0,
			"point": map[string]any{"space": "normalized_1000", "x": 10, "y": 10}},
		{"name": "act.vision.scroll", "task_id": "task", "idempotency_key": "task:step-3:scroll",
			"snapshot_id": "snap-1", "delivery": "foreground", "direction": "sideways"},
		{"name": "act.vision.type", "task_id": "task", "idempotency_key": "task:step-4:type",
			"snapshot_id": "snap-1", "delivery": "foreground", "text": strings.Repeat("a", maxTextBytes+1)},
	}
	for index, command := range cases {
		before := len(desk.callsSnapshot())
		code, stdout, _ := runCLIStdin(t, commandJSON(t, command), "exec", "-")
		if code != 2 {
			t.Fatalf("case %d exit=%d stdout=%s", index, code, stdout)
		}
		reply := decodeJSON(t, stdout)
		if reply["code"] != "INVALID_ARGS" {
			t.Fatalf("case %d reply = %+v", index, reply)
		}
		if len(desk.callsSnapshot()) != before {
			t.Fatalf("case %d reached Desk before validation", index)
		}
	}
}

func TestStdinMultipleValuesAndOversize(t *testing.T) {
	for _, stdin := range []string{
		`{"name":"meta.wait","seconds":0}{}`,
		`{"name":"meta.wait","seconds":0} garbage`,
		strings.Repeat("x", maxStdinBytes+1),
	} {
		code, stdout, _ := runCLIStdin(t, stdin, "exec", "-")
		if code != 2 {
			t.Fatalf("stdin case exit=%d", code)
		}
		reply := decodeJSON(t, stdout)
		if reply["code"] != "INVALID_ARGS" {
			t.Fatalf("reply = %+v", reply)
		}
	}
}

func TestStatusAuthStoreErrorIsNotDisguisedAsUnpaired(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	stateDir := t.TempDir()
	configDir := t.TempDir()
	authPath := cudirs.AuthPath(configDir)
	if err := os.MkdirAll(filepath.Dir(authPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runCLI(t, "status", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 1 {
		t.Fatalf("exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["ok"] != false || reply["code"] != "E_CU_CLI_REFUSED" {
		t.Fatalf("reply = %+v", reply)
	}
}

func TestProbeTimeoutIsShort(t *testing.T) {
	t.Setenv("DESK_CU_REQUEST_TIMEOUT_MS", "60000")
	if probeTimeout() != defaultProbeTimeout {
		t.Fatalf("probe timeout = %v", probeTimeout())
	}
	t.Setenv("DESK_CU_REQUEST_TIMEOUT_MS", "1000")
	if probeTimeout() != time.Second {
		t.Fatalf("probe timeout = %v", probeTimeout())
	}
}

func TestPointOnlySnapshotAndScrollConflict(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-a")
	desk.addSnapshot("snap-b")

	click := map[string]any{
		"name": "act.vision.click", "task_id": "task-point", "idempotency_key": "task-point:step-1:click",
		"delivery": "foreground",
		"point":    map[string]any{"snapshot_id": "snap-a", "space": "normalized_1000", "x": 500, "y": 500},
	}
	code, stdout, _ := runCLIStdin(t, commandJSON(t, click), "exec", "-")
	if code != 0 {
		t.Fatalf("point-only exit=%d stdout=%s", code, stdout)
	}
	if snapshot := desk.lastCallTo("/cu/v1/act").body["snapshot_id"]; snapshot != "snap-a" {
		t.Fatalf("point-only act snapshot = %v", snapshot)
	}

	scroll := map[string]any{
		"name": "act.vision.scroll", "task_id": "task-scroll", "idempotency_key": "task-scroll:step-9:scroll",
		"delivery": "foreground", "direction": "down", "snapshot_id": "snap-b",
		"at": map[string]any{"snapshot_id": "snap-a", "space": "normalized_1000", "x": 100, "y": 100},
	}
	before := len(desk.callsSnapshot())
	code, stdout, _ = runCLIStdin(t, commandJSON(t, scroll), "exec", "-")
	if code != 2 {
		t.Fatalf("scroll conflict exit=%d", code)
	}
	if reply := decodeJSON(t, stdout); reply["code"] != "INVALID_ARGS" {
		t.Fatalf("reply = %+v", reply)
	}
	if len(desk.callsSnapshot()) != before {
		t.Fatal("conflicting scroll must not reach Desk")
	}
}

func TestValidateBaseURLPinsLocalhost(t *testing.T) {
	normalized, err := service.ValidateBaseURL("http://localhost:1234")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Hostname() == "localhost" {
		t.Fatalf("localhost was not pinned: %s", normalized)
	}
	if parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "::1" {
		t.Fatalf("pinned host = %s", parsed.Hostname())
	}
}
