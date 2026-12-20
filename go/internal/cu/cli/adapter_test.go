package cli

import (
	"bytes"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cudirs"
)

var ulidPattern = regexp.MustCompile(`^cmd-[0-9A-HJKMNP-TV-Z]{26}$`)

type recordedCall struct {
	method string
	path   string
	auth   string
	body   map[string]any
}

type fakeDesk struct {
	t       *testing.T
	token   string
	mu      sync.Mutex
	calls   []recordedCall
	health  map[string]any
	meta    map[string]any
	profile map[string]any
	observe map[string]any
	// act responds with actStatus/actPayload when set; otherwise it builds a
	// successful receipt from the request.
	actStatus  int
	actPayload map[string]any
	actNonJSON bool
	snapshots  map[string]map[string]any
	// snapshotStatus forces an HTTP failure for one snapshot id.
	snapshotStatus map[string]int
	observeQueue   []map[string]any
	redirect       bool
}

func newFakeDesk(t *testing.T) *fakeDesk {
	t.Helper()
	return &fakeDesk{
		t:     t,
		token: "test-token",
		health: map[string]any{
			"ok": true, "contract_version": 1, "server_version": "0.1.0",
			"stopped": false, "auth": "required",
		},
		meta: map[string]any{
			"ok": true, "contract_version": 1, "server_version": "0.1.0",
			"os":               map[string]any{"platform": "windows", "version": "10.0.26100"},
			"capabilities":     map[string]any{"observers": []any{"pixel"}, "backends": []any{"desk_input"}, "frame_formats": []any{"jpeg", "png"}},
			"profile_revision": 1,
			"token":            map[string]any{"id": "tok_test", "scopes": []any{"cu.observe", "cu.act"}},
			"stopped":          false,
		},
		profile: map[string]any{
			"schemaVersion": 1,
			"revision":      1,
			"default":       map[string]any{"observe": []any{"pixel"}, "act": []any{"desk_input"}, "version": 1},
			"apps": []any{
				map[string]any{
					"id": "wechat", "match": map[string]any{"exe": []any{"WeChat.exe"}},
					"observe": []any{"pixel"}, "act": []any{"desk_input"}, "version": 1,
				},
				map[string]any{
					"id": "browser", "match": map[string]any{"process": []any{"chrome.exe"}},
					"observe": []any{"pixel"}, "act": []any{"desk_input"}, "version": 1,
				},
			},
		},
		snapshots:      map[string]map[string]any{},
		snapshotStatus: map[string]int{},
	}
}

func (f *fakeDesk) addSnapshot(id string) {
	f.snapshots[id] = map[string]any{
		"ok": true, "snapshot_id": id, "snapshot_version": 1,
		"profile":        map[string]any{"kind": "default", "id": "default", "version": 1},
		"target":         map[string]any{"window_id": 12345, "pid": 6789, "exe": "WeChat.exe", "window_title": "WeChat"},
		"capture_bounds": map[string]any{"space": "pixels", "x": 0, "y": 0, "w": 1600, "h": 1200},
		"frame": map[string]any{
			"mode": "file", "mime": "image/jpeg", "width": 800, "height": 600,
			"bytes": 1234, "sha256": "abc", "path": `C:\frames\` + id + ".jpg",
			"url": "http://127.0.0.1/frames/" + id, "expires_at": "2026-12-18T08:12:00Z",
		},
		"semantic": nil,
	}
}

func (f *fakeDesk) callsSnapshot() []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedCall(nil), f.calls...)
}

func (f *fakeDesk) lastCall() recordedCall {
	calls := f.callsSnapshot()
	if len(calls) == 0 {
		return recordedCall{}
	}
	return calls[len(calls)-1]
}

func (f *fakeDesk) lastCallTo(path string) recordedCall {
	calls := f.callsSnapshot()
	for index := len(calls) - 1; index >= 0; index-- {
		if calls[index].path == path {
			return calls[index]
		}
	}
	return recordedCall{}
}

func (f *fakeDesk) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.redirect {
		http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusFound)
		return
	}
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{method: r.Method, path: r.URL.String(), auth: r.Header.Get("Authorization"), body: body})
	f.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	path := r.URL.Path
	switch {
	case path == "/cu/v1/health":
		writeFakeJSON(w, http.StatusOK, f.health)
	case path == "/cu/v1/meta":
		if !f.authorized(r) {
			writeFakeError(w, http.StatusUnauthorized, "unauthenticated", "token required", nil)
			return
		}
		writeFakeJSON(w, http.StatusOK, f.meta)
	case path == "/cu/v1/profiles":
		if !f.authorized(r) {
			writeFakeError(w, http.StatusUnauthorized, "unauthenticated", "token required", nil)
			return
		}
		writeFakeJSON(w, http.StatusOK, map[string]any{"ok": true, "document": f.profile})
	case path == "/cu/v1/observe":
		if !f.authorized(r) {
			writeFakeError(w, http.StatusUnauthorized, "unauthenticated", "token required", nil)
			return
		}
		var fixture map[string]any
		f.mu.Lock()
		if len(f.observeQueue) > 0 {
			fixture = f.observeQueue[0]
			f.observeQueue = f.observeQueue[1:]
		} else {
			fixture = f.observe
		}
		f.mu.Unlock()
		if fixture == nil {
			writeFakeError(w, http.StatusInternalServerError, "internal", "no observe fixture", nil)
			return
		}
		writeFakeJSON(w, http.StatusOK, fixture)
	case path == "/cu/v1/act":
		if !f.authorized(r) {
			writeFakeError(w, http.StatusUnauthorized, "unauthenticated", "token required", nil)
			return
		}
		if f.actNonJSON {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("not json"))
			return
		}
		if f.actPayload != nil {
			status := f.actStatus
			if status == 0 {
				status = http.StatusOK
			}
			writeFakeJSON(w, status, f.actPayload)
			return
		}
		// The real service does not implement the UIA backend yet. A fake that
		// succeeds here would hide an unsupported-capability regression.
		if backend, _ := body["backend"].(string); backend == "uia_pattern" {
			writeFakeError(w, http.StatusBadRequest, "unsupported_capability",
				"the UIA action backend is not implemented", map[string]any{"provider": "uia"})
			return
		}
		writeFakeJSON(w, http.StatusOK, successActReceipt(body))
	case strings.HasPrefix(path, "/cu/v1/snapshots/"):
		if !f.authorized(r) {
			writeFakeError(w, http.StatusUnauthorized, "unauthenticated", "token required", nil)
			return
		}
		id := strings.TrimPrefix(path, "/cu/v1/snapshots/")
		if status, forced := f.snapshotStatus[id]; forced {
			switch status {
			case http.StatusUnauthorized, http.StatusForbidden:
				writeFakeError(w, status, "unauthenticated", "token required", nil)
			case http.StatusNotFound:
				writeFakeError(w, status, "not_found", "the snapshot is expired or evicted",
					map[string]any{"reason": "snapshot_expired"})
			default:
				writeFakeError(w, status, "internal", "snapshot read failed", nil)
			}
			return
		}
		snapshot, ok := f.snapshots[id]
		if !ok {
			writeFakeError(w, http.StatusNotFound, "not_found", "the snapshot is expired or evicted",
				map[string]any{"reason": "snapshot_expired"})
			return
		}
		copied := map[string]any{}
		for key, value := range snapshot {
			copied[key] = value
		}
		if r.URL.Query().Get("frame") != "file" {
			copied["frame"] = nil
		}
		writeFakeJSON(w, http.StatusOK, copied)
	default:
		writeFakeError(w, http.StatusNotFound, "not_found", "unknown endpoint", nil)
	}
}

func (f *fakeDesk) authorized(r *http.Request) bool {
	return r.Header.Get("Authorization") == "Bearer "+f.token
}

func writeFakeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeFakeError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	writeFakeJSON(w, status, map[string]any{
		"ok": false, "request_id": "err-request",
		"error": map[string]any{"code": code, "message": message, "retryable": false, "details": details},
	})
}

func successActReceipt(body map[string]any) map[string]any {
	requestID, _ := body["request_id"].(string)
	backend, _ := body["backend"].(string)
	action := body["action"]
	return map[string]any{
		"ok": true, "request_id": requestID, "action_id": requestID, "idempotent_replay": false,
		"action": action, "backend": backend,
		"profile":          map[string]any{"id": "default", "version": 1, "document_revision": 1},
		"target":           map[string]any{"ref": nil, "bbox_normalized": nil, "resolved": nil},
		"window_activated": false,
		"before":           map[string]any{"snapshot_id": body["snapshot_id"], "snapshot_version": 1, "frame": nil},
		"after":            map[string]any{"snapshot_id": "snap-after", "snapshot_version": 2, "frame": nil},
		"verification":     map[string]any{"kind": "pixel_changed", "ok": true, "detail": map[string]any{"changed_ratio": 0.04}},
		"effect":           "confirmed",
		"delivery":         "delivered_verified",
		"retryable":        false,
		"elapsed_ms":       5,
		"error":            nil,
	}
}

func runCLIStdin(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(args, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func setAdapterEnv(t *testing.T, baseURL, token string) {
	t.Helper()
	t.Setenv("DESK_CU_ENDPOINT", baseURL)
	t.Setenv("DESK_CU_TOKEN", token)
	t.Setenv("DESK_CU_TOKEN_FILE", "")
	t.Setenv("DESK_CU_TASK_ID", "")
	t.Setenv("DESK_CU_REQUEST_TIMEOUT_MS", "2000")
}

func startFakeDesk(t *testing.T) (*fakeDesk, *httptest.Server) {
	t.Helper()
	desk := newFakeDesk(t)
	server := httptest.NewServer(desk)
	t.Cleanup(server.Close)
	return desk, server
}

func commandJSON(t *testing.T, command map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func requireReplyEnvelope(t *testing.T, reply map[string]any) {
	t.Helper()
	for _, key := range []string{
		"id", "protocol", "ok", "action", "message", "capture", "verified",
		"effect", "escalation", "path", "code", "retryable", "disposition", "detail",
	} {
		if _, exists := reply[key]; !exists {
			t.Fatalf("ActionReply is missing %q: %+v", key, reply)
		}
	}
	if reply["protocol"] != adapterProtocol {
		t.Fatalf("protocol = %v", reply["protocol"])
	}
	disposition, _ := reply["disposition"].(map[string]any)
	if disposition == nil || disposition["delivery"] == nil || disposition["retry"] == nil {
		t.Fatalf("disposition = %v", reply["disposition"])
	}
}

func TestExecArgvAndStdinErrors(t *testing.T) {
	code, stdout, _ := runCLIStdin(t, `{"name":"meta.wait","seconds":0}`, "exec")
	if code != 2 {
		t.Fatalf("exec without '-' exit=%d", code)
	}
	requireReplyEnvelope(t, decodeJSON(t, stdout))

	code, stdout, _ = runCLIStdin(t, "not json", "exec", "-")
	if code != 2 {
		t.Fatalf("malformed stdin exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	requireReplyEnvelope(t, reply)
	if reply["code"] != "INVALID_ARGS" {
		t.Fatalf("code = %v", reply["code"])
	}

	code, stdout, _ = runCLIStdin(t, `{"name":"made.up"}`, "exec", "-")
	if code != 1 {
		t.Fatalf("unknown command exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	requireReplyEnvelope(t, reply)
	if reply["code"] != "E_EXECUTION" {
		t.Fatalf("code = %v", reply["code"])
	}

	code, stdout, _ = runCLIStdin(t, `{"name":"observe.ax_poll"}`, "exec", "-")
	if code != 1 {
		t.Fatalf("unsupported command exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	requireReplyEnvelope(t, reply)
	if reply["code"] != "UNSUPPORTED_CAPABILITY" {
		t.Fatalf("code = %v", reply["code"])
	}
}

func TestExecTaskAndIdempotencyFailClosed(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)

	code, stdout, _ := runCLIStdin(t, `{"name":"observe.capture","mode":"vision"}`, "exec", "-")
	if code != 2 {
		t.Fatalf("missing task exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	requireReplyEnvelope(t, reply)
	if reply["code"] != "INVALID_ARGS" {
		t.Fatalf("code = %v", reply["code"])
	}
	detail, _ := reply["detail"].(map[string]any)
	if detail["reason"] != "task_id_required" {
		t.Fatalf("detail = %v", detail)
	}
	if len(desk.callsSnapshot()) != 0 {
		t.Fatalf("missing task_id must not call Desk: %+v", desk.callsSnapshot())
	}

	t.Setenv("DESK_CU_TASK_ID", "task-env")
	code, stdout, _ = runCLIStdin(t, `{"name":"act.vision.click","snapshot_id":"snap-before","delivery":"foreground","point":{"space":"normalized_1000","x":10,"y":10}}`, "exec", "-")
	if code != 2 {
		t.Fatalf("missing idempotency key exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	detail, _ = reply["detail"].(map[string]any)
	if reply["code"] != "INVALID_ARGS" || detail["reason"] != "idempotency_key_required" {
		t.Fatalf("reply = %+v", reply)
	}
	if len(desk.callsSnapshot()) != 0 {
		t.Fatalf("missing idempotency_key must not call Desk: %+v", desk.callsSnapshot())
	}
}

func TestObserveCaptureVisionMapsToFileFrame(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = map[string]any{
		"ok": true, "request_id": "obs-1", "snapshot_id": "snap-1", "snapshot_version": 1,
		"profile":        map[string]any{"kind": "app", "id": "wechat", "version": 3},
		"observers":      []any{"pixel"},
		"target":         map[string]any{"window_id": 12345, "pid": 6789, "exe": "WeChat.exe", "window_title": "WeChat"},
		"capture_bounds": map[string]any{"space": "pixels", "x": 0, "y": 0, "w": 1600, "h": 1200},
		"frame": map[string]any{
			"mode": "file", "mime": "image/jpeg", "width": 800, "height": 600,
			"bytes": 1234, "sha256": "abc", "path": `C:\frames\snap-1.jpg`,
			"url": "http://127.0.0.1/frames/snap-1", "expires_at": "2026-12-18T08:12:00Z",
		},
		"semantic": nil,
	}
	command := commandJSON(t, map[string]any{
		"name": "observe.capture", "mode": "vision", "task_id": "task/wechat",
		"target": map[string]any{"title": "WeChat", "exe": "WeChat.exe"},
	})
	code, stdout, stderr := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	reply := decodeJSON(t, stdout)
	requireReplyEnvelope(t, reply)
	if reply["ok"] != true || reply["action"] != "observe.capture" {
		t.Fatalf("reply = %+v", reply)
	}
	if reply["path"] != "none" || reply["verified"] != false {
		t.Fatalf("observation reply = %+v", reply)
	}
	capture, _ := reply["capture"].(map[string]any)
	if capture == nil || capture["mode"] != "vision" || capture["snapshot_id"] != "snap-1" {
		t.Fatalf("capture = %+v", capture)
	}
	image, _ := capture["image"].(map[string]any)
	if image == nil || image["path"] != `C:\frames\snap-1.jpg` || image["width_px"] != float64(800) {
		t.Fatalf("image = %+v", image)
	}
	if strings.Contains(stdout, "data_base64") {
		t.Fatal("adapter must not inline image bytes")
	}
	call := desk.lastCall()
	if call.path != "/cu/v1/observe" {
		t.Fatalf("path = %s", call.path)
	}
	if call.auth != "Bearer "+desk.token {
		t.Fatalf("auth header = %q", call.auth)
	}
	if call.body["task_id"] != "task/wechat" {
		t.Fatalf("task_id = %v", call.body["task_id"])
	}
	options, _ := call.body["options"].(map[string]any)
	if options["frame"] != "file" || options["semantic"] != "none" {
		t.Fatalf("options = %+v", options)
	}
	app, _ := call.body["app"].(map[string]any)
	if app["window_title"] != "WeChat" || app["exe"] != "WeChat.exe" {
		t.Fatalf("app = %+v", app)
	}
}

func TestObserveCaptureAXRequiresSemantic(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = map[string]any{
		"ok": true, "snapshot_id": "snap-ax", "snapshot_version": 1,
		"frame": map[string]any{"mode": "none", "width": 0, "height": 0}, "semantic": nil,
	}
	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "ax", "task_id": "task-ax"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["code"] != "UNSUPPORTED_CAPABILITY" {
		t.Fatalf("code = %v", reply["code"])
	}
}

func TestObserveCaptureComposedSemanticPreservesAttribution(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = map[string]any{
		"ok": true, "snapshot_id": "snap-mixed", "snapshot_version": 1,
		"target": map[string]any{"window_id": 7},
		"frame":  map[string]any{"mode": "none", "width": 0, "height": 0},
		"semantic": map[string]any{
			"provider": "uia", "generation": "uia_g1", "complete": true, "truncated": false, "nodes_observed": 2,
			"elements": []any{
				map[string]any{"ref": "snap-mixed:uia:e1", "role": "Edit", "name": "Input", "states": []any{"enabled"}},
			},
			"composed":  true,
			"providers": []any{"uia", "cdp"},
			"provider_payloads": map[string]any{
				"uia": map[string]any{"provider": "uia", "complete": true, "truncated": false, "nodes_observed": 2},
				"cdp": map[string]any{"provider": "cdp", "complete": true, "truncated": false, "nodes_observed": 2},
			},
			"all_elements": []any{
				map[string]any{"ref": "snap-mixed:uia:e1", "role": "Edit", "name": "Input", "states": []any{"enabled"}, "source": "uia"},
				map[string]any{"ref": "snap-mixed:cdp:e1", "role": "Button", "name": "Send", "states": []any{"enabled"}, "source": "cdp"},
			},
			"roots": []any{
				map[string]any{"ref": "snap-mixed:uia:e0", "role": "window", "source": "uia"},
				map[string]any{"ref": "snap-mixed:cdp:e0", "role": "document", "source": "cdp"},
			},
			"focuses": []any{
				map[string]any{"ref": "snap-mixed:uia:e1", "source": "uia"},
				map[string]any{"ref": "snap-mixed:cdp:e1", "source": "cdp"},
			},
			"generations":          map[string]any{"uia": "uia_g1", "cdp": "cdp_g1"},
			"provider_limitations": map[string]any{"uia": []any{"password_values_masked"}, "cdp": []any{"file_dialog"}},
			"all_limitations":      []any{"file_dialog", "password_values_masked"},
			"total_nodes_observed": 4,
			"all_complete":         true,
			"any_truncated":        false,
		},
	}
	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "ax", "task_id": "task-mixed"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s", code, stdout)
	}
	reply := decodeJSON(t, stdout)
	detail, _ := reply["detail"].(map[string]any)
	semantic, _ := detail["semantic"].(map[string]any)
	if semantic["composed"] != true {
		t.Fatalf("detail.semantic.composed = %+v", semantic)
	}
	providers, _ := semantic["providers"].([]any)
	if len(providers) != 2 || providers[0] != "uia" || providers[1] != "cdp" {
		t.Fatalf("detail.semantic.providers = %+v", providers)
	}
	providerPayloads, _ := semantic["provider_payloads"].(map[string]any)
	if providerPayloads["cdp"] == nil {
		t.Fatalf("detail.semantic.provider_payloads = %+v", providerPayloads)
	}
	generations, _ := semantic["generations"].(map[string]any)
	if generations["uia"] != "uia_g1" || generations["cdp"] != "cdp_g1" {
		t.Fatalf("detail.semantic.generations = %+v", generations)
	}
	if semantic["provider_limitations"] == nil {
		t.Fatalf("detail.semantic.provider_limitations = %+v", semantic)
	}
	allElements, _ := semantic["all_elements"].([]any)
	if len(allElements) != 2 {
		t.Fatalf("detail.semantic.all_elements = %+v", allElements)
	}
	for index, raw := range allElements {
		element, _ := raw.(map[string]any)
		wantSource, wantRef := "uia", "snap-mixed:uia:e1"
		if index == 1 {
			wantSource, wantRef = "cdp", "snap-mixed:cdp:e1"
		}
		if element["source"] != wantSource || element["ref"] != wantRef {
			t.Fatalf("detail.semantic.all_elements[%d] = %+v", index, element)
		}
	}
	allLimitations, _ := semantic["all_limitations"].([]any)
	if len(allLimitations) != 2 || allLimitations[0] != "file_dialog" || allLimitations[1] != "password_values_masked" {
		t.Fatalf("detail.semantic.all_limitations = %+v", allLimitations)
	}
	roots, _ := semantic["roots"].([]any)
	if len(roots) != 2 {
		t.Fatalf("detail.semantic.roots = %+v", roots)
	}
	for _, raw := range roots {
		root, _ := raw.(map[string]any)
		if root["source"] != "uia" && root["source"] != "cdp" {
			t.Fatalf("root source attribution = %+v", root)
		}
	}
	focuses, _ := semantic["focuses"].([]any)
	if len(focuses) != 2 {
		t.Fatalf("detail.semantic.focuses = %+v", focuses)
	}
	for index, raw := range focuses {
		focus, _ := raw.(map[string]any)
		wantSource, wantRef := "uia", "snap-mixed:uia:e1"
		if index == 1 {
			wantSource, wantRef = "cdp", "snap-mixed:cdp:e1"
		}
		if focus["source"] != wantSource || focus["ref"] != wantRef {
			t.Fatalf("detail.semantic.focuses[%d] = %+v", index, focus)
		}
	}
	elements, _ := detail["elements"].([]any)
	if len(elements) != 1 {
		t.Fatalf("detail.elements must keep the v1 first contributor list: %+v", elements)
	}
	first, _ := elements[0].(map[string]any)
	if first["ref"] != "snap-mixed:uia:e1" {
		t.Fatalf("detail.elements[0] = %+v", first)
	}
	capture, _ := reply["capture"].(map[string]any)
	if capture["complete"] != true || capture["truncated"] != false || capture["nodes_observed"] != float64(2) || capture["n_elements"] != float64(1) {
		t.Fatalf("capture must stay consistent with v1 elements: %+v", capture)
	}
}

func TestObserveCaptureComposedSemanticAggregateTruncation(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = map[string]any{
		"ok": true, "snapshot_id": "snap-mixed-trunc", "snapshot_version": 1,
		"target": map[string]any{"window_id": 7},
		"frame":  map[string]any{"mode": "none", "width": 0, "height": 0},
		"semantic": map[string]any{
			"provider": "uia", "generation": "uia_g1", "complete": true, "truncated": false, "nodes_observed": 2,
			"elements": []any{
				map[string]any{"ref": "snap-mixed-trunc:uia:e1", "role": "Edit", "name": "Input", "states": []any{"enabled"}},
			},
			"composed":  true,
			"providers": []any{"uia", "cdp"},
			"provider_payloads": map[string]any{
				"uia": map[string]any{"provider": "uia", "complete": true, "truncated": false, "nodes_observed": 2},
				"cdp": map[string]any{"provider": "cdp", "complete": false, "truncated": true, "nodes_observed": 2},
			},
			"all_elements": []any{
				map[string]any{"ref": "snap-mixed-trunc:uia:e1", "role": "Edit", "name": "Input", "source": "uia"},
				map[string]any{"ref": "snap-mixed-trunc:cdp:e1", "role": "Button", "name": "Send", "source": "cdp"},
			},
			"total_nodes_observed": 4,
			"all_complete":         false,
			"any_truncated":        true,
		},
	}
	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "ax", "task_id": "task-mixed-trunc"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s", code, stdout)
	}
	reply := decodeJSON(t, stdout)
	detail, _ := reply["detail"].(map[string]any)
	semantic, _ := detail["semantic"].(map[string]any)
	if semantic["any_truncated"] != true || semantic["all_complete"] != false || semantic["total_nodes_observed"] != float64(4) {
		t.Fatalf("aggregate truncation attribution = %+v", semantic)
	}
	providerPayloads, _ := semantic["provider_payloads"].(map[string]any)
	cdpPayload, _ := providerPayloads["cdp"].(map[string]any)
	if cdpPayload["truncated"] != true || cdpPayload["complete"] != false {
		t.Fatalf("second provider payload = %+v", cdpPayload)
	}
	elements, _ := detail["elements"].([]any)
	if len(elements) != 1 {
		t.Fatalf("detail.elements must stay on the v1 first contributor: %+v", elements)
	}
	capture, _ := reply["capture"].(map[string]any)
	if capture["complete"] != true || capture["truncated"] != false || capture["nodes_observed"] != float64(2) || capture["n_elements"] != float64(1) {
		t.Fatalf("v1 capture view = %+v", capture)
	}
}

func TestObserveCaptureComposedSemanticSkippedProviders(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = map[string]any{
		"ok": true, "snapshot_id": "snap-mixed-skip", "snapshot_version": 1,
		"target": map[string]any{"window_id": 7},
		"frame":  map[string]any{"mode": "none", "width": 0, "height": 0},
		"semantic": map[string]any{
			"provider": "uia", "generation": "uia_g1", "complete": true, "truncated": false, "nodes_observed": 2,
			"elements": []any{
				map[string]any{"ref": "snap-mixed-skip:uia:e1", "role": "Edit", "name": "Input", "states": []any{"enabled"}},
			},
			"composed":  true,
			"providers": []any{"uia"},
			"provider_payloads": map[string]any{
				"uia": map[string]any{"provider": "uia", "complete": true, "truncated": false, "nodes_observed": 2},
			},
			"all_elements": []any{
				map[string]any{"ref": "snap-mixed-skip:uia:e1", "role": "Edit", "name": "Input", "source": "uia"},
			},
			"skipped_providers":    []any{"cdp"},
			"total_nodes_observed": 2,
			"all_complete":         false,
			"any_truncated":        true,
		},
	}
	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "ax", "task_id": "task-mixed-skip"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s", code, stdout)
	}
	reply := decodeJSON(t, stdout)
	detail, _ := reply["detail"].(map[string]any)
	semantic, _ := detail["semantic"].(map[string]any)
	skipped, _ := semantic["skipped_providers"].([]any)
	if len(skipped) != 1 || skipped[0] != "cdp" {
		t.Fatalf("detail.semantic.skipped_providers = %+v", skipped)
	}
	if semantic["any_truncated"] != true || semantic["all_complete"] != false {
		t.Fatalf("skip truncation attribution = %+v", semantic)
	}
	providerPayloads, _ := semantic["provider_payloads"].(map[string]any)
	if providerPayloads["cdp"] != nil {
		t.Fatalf("skipped provider must not have a payload: %+v", providerPayloads)
	}
}

func TestObserveCaptureComposedSemanticMasksSensitiveAdditiveValues(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = map[string]any{
		"ok": true, "snapshot_id": "snap-mixed-mask", "snapshot_version": 1,
		"target": map[string]any{"window_id": 7},
		"frame":  map[string]any{"mode": "none", "width": 0, "height": 0},
		"semantic": map[string]any{
			"provider": "uia", "generation": "uia_g1", "complete": true, "truncated": false, "nodes_observed": 2,
			"elements": []any{
				map[string]any{"ref": "snap-mixed-mask:uia:e1", "role": "Edit", "name": "Password", "value": "raw-v1-secret", "states": []any{"enabled", "sensitive"}},
				map[string]any{"ref": "snap-mixed-mask:uia:e2", "role": "Edit", "name": "Note", "value": "visible-v1", "states": []any{"enabled"}},
			},
			"composed":  true,
			"providers": []any{"uia", "cdp"},
			"provider_payloads": map[string]any{
				"uia": map[string]any{
					"provider": "uia", "complete": true, "truncated": false, "nodes_observed": 2,
					"elements": []any{
						map[string]any{"ref": "snap-mixed-mask:uia:e1", "value": "raw-uia-secret", "states": []any{"enabled", "sensitive"}},
						map[string]any{"ref": "snap-mixed-mask:uia:e2", "value": "visible-uia", "states": []any{"enabled"}},
					},
				},
				"cdp": map[string]any{
					"provider": "cdp", "complete": true, "truncated": false, "nodes_observed": 2,
					"elements": []any{
						map[string]any{"ref": "snap-mixed-mask:cdp:e1", "value": "raw-cdp-secret", "states": []any{"enabled", "sensitive"}},
						map[string]any{"ref": "snap-mixed-mask:cdp:e2", "value": "visible-cdp", "states": []any{"enabled"}},
					},
				},
			},
			"all_elements": []any{
				map[string]any{"source": "uia", "ref": "snap-mixed-mask:uia:e1", "value": "raw-all-uia-secret", "states": []any{"enabled", "sensitive"}},
				map[string]any{"source": "uia", "ref": "snap-mixed-mask:uia:e2", "value": "visible-all-uia", "states": []any{"enabled"}},
				map[string]any{"source": "cdp", "ref": "snap-mixed-mask:cdp:e1", "value": "raw-all-cdp-secret", "states": []any{"sensitive"}},
			},
			"roots": []any{
				map[string]any{"source": "uia", "ref": "snap-mixed-mask:uia:e0", "role": "window"},
			},
			"focuses": []any{
				map[string]any{"source": "uia", "ref": "snap-mixed-mask:uia:e1"},
			},
			"all_limitations":      []any{"password_values_masked"},
			"total_nodes_observed": 4,
			"all_complete":         true,
			"any_truncated":        false,
		},
	}
	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "ax", "task_id": "task-mixed-mask"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s", code, stdout)
	}
	for _, secret := range []string{
		"raw-v1-secret", "raw-uia-secret", "raw-cdp-secret", "raw-all-uia-secret", "raw-all-cdp-secret",
	} {
		if strings.Contains(stdout, secret) {
			t.Fatalf("raw sensitive value %q leaked: %s", secret, stdout)
		}
	}
	reply := decodeJSON(t, stdout)
	detail, _ := reply["detail"].(map[string]any)
	elements, _ := detail["elements"].([]any)
	if len(elements) != 2 {
		t.Fatalf("detail.elements = %+v", elements)
	}
	firstElement, _ := elements[0].(map[string]any)
	if firstElement["value"] != nil {
		t.Fatalf("v1 sensitive value must be masked: %+v", firstElement)
	}
	secondElement, _ := elements[1].(map[string]any)
	if secondElement["value"] != "visible-v1" {
		t.Fatalf("v1 non-sensitive value must be preserved: %+v", secondElement)
	}

	semantic, _ := detail["semantic"].(map[string]any)
	allElements, _ := semantic["all_elements"].([]any)
	if len(allElements) != 3 {
		t.Fatalf("detail.semantic.all_elements = %+v", allElements)
	}
	allFirst, _ := allElements[0].(map[string]any)
	if allFirst["source"] != "uia" || allFirst["value"] != nil {
		t.Fatalf("all_elements[0] must be masked with source kept: %+v", allFirst)
	}
	allSecond, _ := allElements[1].(map[string]any)
	if allSecond["value"] != "visible-all-uia" {
		t.Fatalf("all_elements[1] non-sensitive value must be preserved: %+v", allSecond)
	}
	allThird, _ := allElements[2].(map[string]any)
	if allThird["source"] != "cdp" || allThird["value"] != nil {
		t.Fatalf("all_elements[2] must be masked with source kept: %+v", allThird)
	}

	providerPayloads, _ := semantic["provider_payloads"].(map[string]any)
	for _, expected := range []struct {
		provider     string
		visibleValue string
		visibleRef   string
	}{
		{"uia", "visible-uia", "snap-mixed-mask:uia:e2"},
		{"cdp", "visible-cdp", "snap-mixed-mask:cdp:e2"},
	} {
		payload, _ := providerPayloads[expected.provider].(map[string]any)
		payloadElements, _ := payload["elements"].([]any)
		if len(payloadElements) != 2 {
			t.Fatalf("provider_payloads[%s].elements = %+v", expected.provider, payloadElements)
		}
		sensitive, _ := payloadElements[0].(map[string]any)
		if sensitive["value"] != nil {
			t.Fatalf("provider_payloads[%s] sensitive value must be masked: %+v", expected.provider, sensitive)
		}
		visible, _ := payloadElements[1].(map[string]any)
		if visible["ref"] != expected.visibleRef || visible["value"] != expected.visibleValue {
			t.Fatalf("provider_payloads[%s] non-sensitive value must be preserved: %+v", expected.provider, visible)
		}
	}
}

func TestObserveCaptureComposedSemanticPartialFailure(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = map[string]any{
		"ok": true, "snapshot_id": "snap-mixed-partial", "snapshot_version": 1,
		"target": map[string]any{"window_id": 7},
		"frame":  map[string]any{"mode": "none", "width": 0, "height": 0},
		"semantic": map[string]any{
			"provider": "uia", "generation": "uia_g1", "complete": true, "truncated": false, "nodes_observed": 2,
			"elements": []any{
				map[string]any{"ref": "snap-mixed-partial:uia:e1", "role": "Edit", "name": "Input", "source": "uia"},
			},
			"composed":              true,
			"providers":             []any{"uia"},
			"unavailable_providers": []any{"cdp"},
			"provider_payloads": map[string]any{
				"uia": map[string]any{"provider": "uia", "complete": true, "truncated": false, "nodes_observed": 2},
			},
			"all_elements": []any{
				map[string]any{"ref": "snap-mixed-partial:uia:e1", "role": "Edit", "name": "Input", "source": "uia"},
			},
			"total_nodes_observed": 2,
			"all_complete":         false,
			"any_truncated":        false,
		},
	}
	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "ax", "task_id": "task-mixed-partial"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s", code, stdout)
	}
	reply := decodeJSON(t, stdout)
	detail, _ := reply["detail"].(map[string]any)
	semantic, _ := detail["semantic"].(map[string]any)
	unavailable, _ := semantic["unavailable_providers"].([]any)
	if len(unavailable) != 1 || unavailable[0] != "cdp" {
		t.Fatalf("detail.semantic.unavailable_providers = %+v", unavailable)
	}
	providerPayloads, _ := semantic["provider_payloads"].(map[string]any)
	if providerPayloads["cdp"] != nil {
		t.Fatalf("failed provider must not have a payload: %+v", providerPayloads)
	}
	if semantic["all_complete"] != false {
		t.Fatalf("partial all_complete = %+v", semantic["all_complete"])
	}
	elements, _ := detail["elements"].([]any)
	if len(elements) != 1 {
		t.Fatalf("detail.elements = %+v", elements)
	}
}

func TestObserveCaptureInlineFrameIsNotInlined(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = map[string]any{
		"ok": true, "snapshot_id": "snap-inline", "snapshot_version": 1,
		"frame": map[string]any{
			"mode": "inline", "mime": "image/jpeg", "width": 10, "height": 10,
			"data_base64": "QUJDREVGRw==",
		},
		"semantic": nil,
	}
	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "vision", "task_id": "task-inline"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("inline frame without a path must fail closed, exit=%d", code)
	}
	if strings.Contains(stdout, "QUJDREVGRw") || strings.Contains(stdout, "data_base64") {
		t.Fatalf("inline image leaked: %s", stdout)
	}
}

func TestActVisionClickMapsCoordinatesAndIdempotency(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-before")
	desk.snapshots["snap-after"] = map[string]any{
		"ok": true, "snapshot_id": "snap-after", "snapshot_version": 2,
		"target":   map[string]any{"window_id": 12345},
		"frame":    map[string]any{"mode": "file", "width": 800, "height": 600, "path": `C:\frames\snap-after.jpg`},
		"semantic": nil,
	}
	command := map[string]any{
		"name": "act.vision.click", "task_id": "task/wechat", "idempotency_key": "task/wechat:step-1:click",
		"snapshot_id": "snap-before", "delivery": "foreground",
		"point": map[string]any{"space": "normalized_1000", "x": 830, "y": 880},
	}
	firstCode, firstOut, firstErr := runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if firstCode != 0 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", firstCode, firstOut, firstErr)
	}
	first := decodeJSON(t, firstOut)
	requireReplyEnvelope(t, first)
	if first["ok"] != true || first["action"] != "act.vision.click" {
		t.Fatalf("reply = %+v", first)
	}
	if first["verified"] != true || first["effect"] != "confirmed" || first["path"] != "desk_input" {
		t.Fatalf("reply = %+v", first)
	}
	disposition, _ := first["disposition"].(map[string]any)
	if disposition["delivery"] != "delivered_verified" || disposition["retry"] != "unsafe" {
		t.Fatalf("disposition = %+v", disposition)
	}
	detail, _ := first["detail"].(map[string]any)
	deskDetail, _ := detail["desk"].(map[string]any)
	if deskDetail["task_id"] != "task/wechat" || deskDetail["delivery"] != "delivered_verified" {
		t.Fatalf("detail.desk = %+v", deskDetail)
	}
	if deskDetail["action_id"] != deskDetail["request_id"] {
		t.Fatalf("action_id/request_id = %+v", deskDetail)
	}
	capture, _ := first["capture"].(map[string]any)
	if capture == nil || capture["snapshot_id"] != "snap-after" {
		t.Fatalf("capture = %+v", capture)
	}
	image, _ := capture["image"].(map[string]any)
	if image == nil || image["path"] != `C:\frames\snap-after.jpg` {
		t.Fatalf("capture image = %+v", image)
	}

	call := desk.lastCallTo("/cu/v1/act")
	if call.path != "/cu/v1/act" {
		t.Fatalf("path = %s", call.path)
	}
	if call.body["idempotency_key"] != "task/wechat:step-1:click" {
		t.Fatalf("idempotency_key = %v", call.body["idempotency_key"])
	}
	action, _ := call.body["action"].(map[string]any)
	target, _ := action["target"].(map[string]any)
	if target["space"] != "normalized_0_1" || math.Abs(target["x"].(float64)-0.83) > 1e-9 || math.Abs(target["y"].(float64)-0.88) > 1e-9 {
		t.Fatalf("target = %+v", target)
	}
	if action["type"] != "click" || action["button"] != "left" || action["click_count"] != float64(1) {
		t.Fatalf("action = %+v", action)
	}
	options, _ := call.body["options"].(map[string]any)
	if options["include_frames"] != true {
		t.Fatalf("options = %+v", options)
	}
	requestID, _ := call.body["request_id"].(string)
	if first["id"] != "cmd-"+requestID {
		t.Fatalf("reply id %v does not derive from request_id %s", first["id"], requestID)
	}

	secondCode, secondOut, _ := runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if secondCode != 0 {
		t.Fatalf("second exit=%d", secondCode)
	}
	second := decodeJSON(t, secondOut)
	if second["id"] != first["id"] {
		t.Fatalf("same key produced different reply ids: %v vs %v", first["id"], second["id"])
	}
	secondCall := desk.lastCallTo("/cu/v1/act")
	if secondCall.body["request_id"] != requestID {
		t.Fatalf("same key produced different request ids: %v vs %v", secondCall.body["request_id"], requestID)
	}
}

func TestActVisionPixelsUseFrameDimensions(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-before")
	command := map[string]any{
		"name": "act.vision.click", "task_id": "task-pixels", "idempotency_key": "task-pixels:step-1:click",
		"snapshot_id": "snap-before", "delivery": "foreground",
		"point": map[string]any{"space": "pixels", "x": 400, "y": 300},
	}
	code, stdout, stderr := runCLIStdin(t, commandJSON(t, command), "exec", "-")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	call := desk.lastCallTo("/cu/v1/act")
	action, _ := call.body["action"].(map[string]any)
	target, _ := action["target"].(map[string]any)
	// frame is 800x600, capture_bounds is 1600x1200: using capture_bounds would
	// produce 0.25, so this asserts the frame image is the basis.
	wantX := (400 + 0.5) / 800
	wantY := (300 + 0.5) / 600
	if math.Abs(target["x"].(float64)-wantX) > 1e-9 || math.Abs(target["y"].(float64)-wantY) > 1e-9 {
		t.Fatalf("target = %+v, want %v/%v", target, wantX, wantY)
	}

	outOfBounds := map[string]any{
		"name": "act.vision.click", "task_id": "task-pixels", "idempotency_key": "task-pixels:step-2:click",
		"snapshot_id": "snap-before", "delivery": "foreground",
		"point": map[string]any{"space": "pixels", "x": 800, "y": 10},
	}
	code, stdout, _ = runCLIStdin(t, commandJSON(t, outOfBounds), "exec", "-")
	if code != 1 {
		t.Fatalf("out of bounds exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["code"] != "STALE_TARGET" {
		t.Fatalf("code = %v", reply["code"])
	}

	desk.snapshots["snap-noframe"] = map[string]any{
		"ok": true, "snapshot_id": "snap-noframe", "snapshot_version": 1,
		"target": map[string]any{"window_id": 1}, "frame": nil, "semantic": nil,
	}
	noFrame := map[string]any{
		"name": "act.vision.click", "task_id": "task-pixels", "idempotency_key": "task-pixels:step-3:click",
		"snapshot_id": "snap-noframe", "delivery": "foreground",
		"point": map[string]any{"space": "pixels", "x": 10, "y": 10},
	}
	code, stdout, _ = runCLIStdin(t, commandJSON(t, noFrame), "exec", "-")
	if code != 1 {
		t.Fatalf("no frame exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	if reply["code"] != "STALE_TARGET" {
		t.Fatalf("code = %v", reply["code"])
	}
}

func TestActVisionDeliveryAndTransportFailClosed(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-before")
	base := map[string]any{
		"name": "act.vision.click", "task_id": "task", "idempotency_key": "task:step-1:click",
		"snapshot_id": "snap-before",
		"point":       map[string]any{"space": "normalized_1000", "x": 10, "y": 10},
	}
	code, stdout, _ := runCLIStdin(t, commandJSON(t, base), "exec", "-")
	if code != 1 {
		t.Fatalf("default delivery exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["code"] != "UNSUPPORTED_CAPABILITY" {
		t.Fatalf("code = %v", reply["code"])
	}

	background := map[string]any{}
	for key, value := range base {
		background[key] = value
	}
	background["delivery"] = "background"
	code, stdout, _ = runCLIStdin(t, commandJSON(t, background), "exec", "-")
	if code != 1 {
		t.Fatalf("background exit=%d", code)
	}

	message := map[string]any{}
	for key, value := range base {
		message[key] = value
	}
	message["delivery"] = "foreground"
	message["transport"] = "message"
	code, stdout, _ = runCLIStdin(t, commandJSON(t, message), "exec", "-")
	if code != 1 {
		t.Fatalf("transport exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	if reply["code"] != "UNSUPPORTED_CAPABILITY" {
		t.Fatalf("code = %v", reply["code"])
	}
	if len(desk.callsSnapshot()) != 0 {
		t.Fatalf("fail-closed commands must not reach Desk: %+v", desk.callsSnapshot())
	}
}

func TestActVisionKeyScrollAndDragMappings(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-before")

	hotkey := map[string]any{
		"name": "act.vision.key", "task_id": "task-keys", "idempotency_key": "task-keys:step-1:key",
		"snapshot_id": "snap-before", "delivery": "foreground", "key": "Ctrl+S",
	}
	code, stdout, _ := runCLIStdin(t, commandJSON(t, hotkey), "exec", "-")
	if code != 0 {
		t.Fatalf("hotkey exit=%d stdout=%s", code, stdout)
	}
	action, _ := desk.lastCallTo("/cu/v1/act").body["action"].(map[string]any)
	if action["type"] != "hotkey" {
		t.Fatalf("action = %+v", action)
	}
	keys, _ := action["keys"].([]any)
	if len(keys) != 2 || keys[0] != "ctrl" || keys[1] != "s" {
		t.Fatalf("keys = %+v", keys)
	}

	press := map[string]any{
		"name": "act.vision.key", "task_id": "task-keys", "idempotency_key": "task-keys:step-2:key",
		"snapshot_id": "snap-before", "delivery": "foreground", "key": "enter",
	}
	code, _, _ = runCLIStdin(t, commandJSON(t, press), "exec", "-")
	if code != 0 {
		t.Fatalf("press exit=%d", code)
	}
	action, _ = desk.lastCallTo("/cu/v1/act").body["action"].(map[string]any)
	if action["type"] != "press" {
		t.Fatalf("action = %+v", action)
	}

	scroll := map[string]any{
		"name": "act.vision.scroll", "task_id": "task-keys", "idempotency_key": "task-keys:step-3:scroll",
		"snapshot_id": "snap-before", "delivery": "foreground",
		"direction": "down", "amount": 2.6,
		"at": map[string]any{"space": "normalized_1000", "x": 500, "y": 250},
	}
	code, _, _ = runCLIStdin(t, commandJSON(t, scroll), "exec", "-")
	if code != 0 {
		t.Fatalf("scroll exit=%d", code)
	}
	action, _ = desk.lastCallTo("/cu/v1/act").body["action"].(map[string]any)
	if action["type"] != "scroll" || action["amount"] != float64(3) || action["direction"] != "down" {
		t.Fatalf("action = %+v", action)
	}
	target, _ := action["target"].(map[string]any)
	if target["kind"] != "point" || math.Abs(target["x"].(float64)-0.5) > 1e-9 {
		t.Fatalf("target = %+v", target)
	}

	drag := map[string]any{
		"name": "act.vision.drag", "task_id": "task-keys", "idempotency_key": "task-keys:step-4:drag",
		"snapshot_id": "snap-before", "delivery": "foreground",
		"from": map[string]any{"space": "normalized_1000", "x": 100, "y": 100},
		"to":   map[string]any{"space": "normalized_1000", "x": 900, "y": 900},
	}
	code, _, _ = runCLIStdin(t, commandJSON(t, drag), "exec", "-")
	if code != 0 {
		t.Fatalf("drag exit=%d", code)
	}
	action, _ = desk.lastCallTo("/cu/v1/act").body["action"].(map[string]any)
	if action["type"] != "drag" {
		t.Fatalf("action = %+v", action)
	}
}

func TestActErrorMapping(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		deskCode  string
		details   map[string]any
		wantCode  string
		wantDeliv string
		wantEscal bool
	}{
		{"invalid_argument", 400, "invalid_argument", nil, "INVALID_ARGS", "not_delivered", false},
		{"stale_snapshot", 410, "stale_snapshot", nil, "STALE_TARGET", "not_delivered", false},
		{"target_not_found", 404, "target_not_found", nil, "E_OFFLINE", "not_delivered", false},
		{"input_denied", 409, "input_denied", map[string]any{"reason": "foreground_required", "ownership": "user"}, "INPUT_REFUSED", "not_delivered", true},
		{"stopped", 409, "stopped", nil, "E_STOPPED", "not_delivered", false},
		{"unauthenticated", 401, "unauthenticated", nil, "E_PERMISSION_MISSING", "not_delivered", false},
		{"unsupported", 400, "unsupported_capability", nil, "UNSUPPORTED_CAPABILITY", "not_delivered", false},
		{"verification_failed", 200, "verification_failed", nil, "E_EXECUTION", "delivery_uncertain", false},
		{"idempotency_conflict", 409, "idempotency_conflict", nil, "ACTION_OUTCOME_UNKNOWN", "delivery_uncertain", false},
		{"timeout", 200, "timeout", nil, "E_TIMEOUT", "delivery_uncertain", false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			desk, server := startFakeDesk(t)
			setAdapterEnv(t, server.URL, desk.token)
			desk.addSnapshot("snap-before")
			if testCase.status == 200 {
				desk.actPayload = map[string]any{
					"ok": false, "request_id": "request", "action_id": "request", "idempotent_replay": false,
					"action": map[string]any{"type": "click"}, "backend": "desk_input",
					"profile": map[string]any{"id": "default", "version": 1},
					"target":  map[string]any{}, "before": nil, "after": nil,
					"verification": map[string]any{"kind": "none", "ok": nil, "detail": map[string]any{}},
					"effect":       "unverifiable", "delivery": "delivery_uncertain", "retryable": false,
					"error": map[string]any{"code": testCase.deskCode, "category": "timeout", "message": "failed",
						"retryable": false, "details": testCase.details},
				}
			} else {
				desk.actStatus = testCase.status
				desk.actPayload = map[string]any{
					"ok": false, "request_id": "request",
					"error": map[string]any{"code": testCase.deskCode, "message": "failed", "retryable": false,
						"details": testCase.details},
				}
			}
			command := map[string]any{
				"name": "act.vision.click", "task_id": "task-err", "idempotency_key": "task-err:step-1:click",
				"snapshot_id": "snap-before", "delivery": "foreground",
				"point": map[string]any{"space": "normalized_1000", "x": 10, "y": 10},
			}
			code, stdout, _ := runCLIStdin(t, commandJSON(t, command), "exec", "-")
			if code != 1 {
				t.Fatalf("exit=%d", code)
			}
			reply := decodeJSON(t, stdout)
			requireReplyEnvelope(t, reply)
			if reply["code"] != testCase.wantCode {
				t.Fatalf("code = %v, want %s", reply["code"], testCase.wantCode)
			}
			disposition, _ := reply["disposition"].(map[string]any)
			if disposition["delivery"] != testCase.wantDeliv {
				t.Fatalf("delivery = %v, want %s", disposition["delivery"], testCase.wantDeliv)
			}
			if testCase.wantEscal && reply["escalation"] == nil {
				t.Fatalf("escalation missing: %+v", reply)
			}
		})
	}
}

func TestExecUnreachableDeskAndNoSecretLeak(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	secret := "super-secret-token-123"
	setAdapterEnv(t, "http://"+address, secret)
	command := commandJSON(t, map[string]any{
		"name": "observe.capture", "mode": "vision", "task_id": "task",
	})
	code, stdout, stderr := runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("exit=%d stdout=%s", code, stdout)
	}
	reply := decodeJSON(t, stdout)
	requireReplyEnvelope(t, reply)
	if reply["code"] != "E_OFFLINE" || reply["retryable"] != true {
		t.Fatalf("reply = %+v", reply)
	}
	disposition, _ := reply["disposition"].(map[string]any)
	if disposition["delivery"] != "not_delivered" || disposition["retry"] != "safe" {
		t.Fatalf("disposition = %+v", disposition)
	}
	if strings.Contains(stdout, secret) || strings.Contains(stderr, secret) {
		t.Fatal("token leaked into CLI output")
	}
}

func TestMetaCommands(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)

	code, stdout, _ := runCLIStdin(t, `{"name":"meta.capabilities"}`, "exec", "-")
	if code != 0 {
		t.Fatalf("capabilities exit=%d stdout=%s", code, stdout)
	}
	reply := decodeJSON(t, stdout)
	requireReplyEnvelope(t, reply)
	if reply["ok"] != true || reply["path"] != "none" {
		t.Fatalf("reply = %+v", reply)
	}
	detail, _ := reply["detail"].(map[string]any)
	if detail["capabilities"] == nil {
		t.Fatalf("detail = %+v", detail)
	}
	if _, exists := detail["app_scope"]; exists {
		t.Fatal("meta.capabilities must not invent app_scope")
	}
	if strings.Contains(stdout, desk.token) {
		t.Fatal("token leaked")
	}

	code, stdout, _ = runCLIStdin(t, `{"name":"meta.wait","seconds":0.05}`, "exec", "-")
	if code != 0 {
		t.Fatalf("wait exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	detail, _ = reply["detail"].(map[string]any)
	waited, _ := detail["waited_ms"].(float64)
	if waited < 0 || waited > 100 {
		t.Fatalf("waited_ms = %v", waited)
	}

	code, stdout, _ = runCLIStdin(t, `{"name":"meta.wait","seconds":-5}`, "exec", "-")
	if code != 0 {
		t.Fatalf("clamped wait exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	detail, _ = reply["detail"].(map[string]any)
	waited, _ = detail["waited_ms"].(float64)
	if waited != 0 {
		t.Fatalf("waited_ms = %v, want 0", waited)
	}
}

func TestStatusJSONAndRefusals(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	stateDir := t.TempDir()
	configDir := t.TempDir()

	code, stdout, _ := runCLI(t, "status", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("status exit=%d stdout=%s", code, stdout)
	}
	document := decodeJSON(t, stdout)
	binding, _ := document["binding"].(map[string]any)
	if binding["status"] != "unpaired" || binding["bound"] != false {
		t.Fatalf("binding = %+v", binding)
	}
	tcc, _ := document["tcc"].(map[string]any)
	if tcc["unproven"] != true {
		t.Fatalf("tcc must stay unproven: %+v", tcc)
	}
	stopped, _ := document["stopped"].(map[string]any)
	if stopped["stopped"] != false {
		t.Fatalf("stopped = %+v", stopped)
	}
	version, _ := document["version"].(map[string]any)
	if version["package"] != "0.1.0" || version["protocol"] != "computer-adapter/0.1" || version["contract"] != "1" {
		t.Fatalf("version = %+v", version)
	}
	if _, exists := document["ts"]; !exists {
		t.Fatal("status must carry ts")
	}

	createBoundToken(t, configDir)
	code, stdout, _ = runCLI(t, "status", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("bound status exit=%d", code)
	}
	document = decodeJSON(t, stdout)
	binding, _ = document["binding"].(map[string]any)
	if binding["status"] != "bound" || binding["bound"] != true || binding["profile_id"] != "desk-local-cu" {
		t.Fatalf("binding = %+v", binding)
	}

	store := auth.Open(cudirs.AuthPath(configDir), time.Now)
	tokens, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		if token.Active() {
			if _, err := store.Revoke(token.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	code, stdout, _ = runCLI(t, "status", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("revoked status exit=%d", code)
	}
	document = decodeJSON(t, stdout)
	binding, _ = document["binding"].(map[string]any)
	if binding["status"] != "revoked" || binding["bound"] != false {
		t.Fatalf("revoked binding = %+v", binding)
	}

	badServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	badServer.Close()
	t.Setenv("DESK_CU_ENDPOINT", badServer.URL)
	code, stdout, _ = runCLI(t, "status", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 1 {
		t.Fatalf("unreachable status exit=%d", code)
	}
	refusal := decodeJSON(t, stdout)
	if refusal["ok"] != false || refusal["code"] != "E_CU_CLI_REFUSED" {
		t.Fatalf("refusal = %+v", refusal)
	}
}

func TestGrantShapes(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	stateDir := t.TempDir()
	configDir := t.TempDir()

	code, stdout, _ := runCLI(t, "grant", "show", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("unpaired show exit=%d", code)
	}
	document := decodeJSON(t, stdout)
	bindings, _ := document["bindings"].([]any)
	if len(bindings) != 0 {
		t.Fatalf("unpaired show = %+v", document)
	}

	code, stdout, _ = runCLI(t, "grant", "apps", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("unpaired apps exit=%d", code)
	}
	document = decodeJSON(t, stdout)
	apps, _ := document["apps"].([]any)
	windows, _ := document["windows"].([]any)
	if len(apps) != 0 || len(windows) != 0 || document["platform"] != runtime.GOOS {
		t.Fatalf("unpaired apps = %+v", document)
	}

	createBoundToken(t, configDir)
	code, stdout, _ = runCLI(t, "grant", "show", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("bound show exit=%d", code)
	}
	document = decodeJSON(t, stdout)
	bindings, _ = document["bindings"].([]any)
	if len(bindings) != 1 {
		t.Fatalf("bound show = %+v", document)
	}
	binding, _ := bindings[0].(map[string]any)
	if binding["profile_id"] != "desk-local-cu" || binding["profile_name"] != "Desk CU" || binding["base_url"] != server.URL {
		t.Fatalf("binding = %+v", binding)
	}
	if binding["app_scope"] != nil || binding["pending_requests"] != float64(0) {
		t.Fatalf("binding = %+v", binding)
	}
	listView, _ := binding["list_view"].(map[string]any)
	if listView["granted"] != false || listView["entries"] != nil {
		t.Fatalf("list_view = %+v", listView)
	}

	code, stdout, _ = runCLI(t, "grant", "requests", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("requests exit=%d", code)
	}
	document = decodeJSON(t, stdout)
	if requests, _ := document["requests"].([]any); len(requests) != 0 {
		t.Fatalf("requests = %+v", document)
	}

	code, stdout, _ = runCLI(t, "grant", "apps", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("bound apps exit=%d", code)
	}
	document = decodeJSON(t, stdout)
	apps, _ = document["apps"].([]any)
	if len(apps) != 2 {
		t.Fatalf("apps = %+v", document)
	}
	first, _ := apps[0].(map[string]any)
	if first["source"] != "profile" || first["kind"] != "exe" || first["locator"] != "exe:WeChat.exe" || first["display"] != "wechat" {
		t.Fatalf("app entry = %+v", first)
	}

	before := len(desk.callsSnapshot())
	code, stdout, _ = runCLI(t, "grant", "bogus", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 2 {
		t.Fatalf("unknown resource exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["code"] != "INVALID_ARGS" {
		t.Fatalf("reply = %+v", reply)
	}
	if len(desk.callsSnapshot()) != before {
		t.Fatal("unknown grant resource must not reach the service")
	}
}

func TestGrantUnreachableRefused(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	setAdapterEnv(t, "http://"+address, "test-token")
	stateDir := t.TempDir()
	configDir := t.TempDir()
	createBoundToken(t, configDir)
	code, stdout, _ := runCLI(t, "grant", "show", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 1 {
		t.Fatalf("exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["ok"] != false || reply["code"] != "E_CU_CLI_REFUSED" {
		t.Fatalf("reply = %+v", reply)
	}
}

func TestGrantUnpairedDoesNotRequireService(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	setAdapterEnv(t, "http://"+address, "test-token")
	stateDir := t.TempDir()
	configDir := t.TempDir()
	for _, resource := range []string{"show", "requests", "apps"} {
		code, stdout, _ := runCLI(t, "grant", resource, "--json", "--state-dir", stateDir, "--config-dir", configDir)
		if code != 0 {
			t.Fatalf("%s exit=%d stdout=%s", resource, code, stdout)
		}
		document := decodeJSON(t, stdout)
		switch resource {
		case "show":
			if bindings, _ := document["bindings"].([]any); len(bindings) != 0 {
				t.Fatalf("show = %+v", document)
			}
		case "requests":
			if requests, _ := document["requests"].([]any); len(requests) != 0 {
				t.Fatalf("requests = %+v", document)
			}
		default:
			if apps, _ := document["apps"].([]any); len(apps) != 0 {
				t.Fatalf("apps = %+v", document)
			}
		}
	}
}

func createBoundToken(t *testing.T, configDir string) {
	t.Helper()
	store := auth.Open(cudirs.AuthPath(configDir), time.Now)
	code, _, err := store.CreatePairing("test", auth.AllScopes, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Claim(code, auth.Client{Name: "test"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestObserveAXReadQueryAndSensitiveMasking(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.snapshots["snap-ax"] = map[string]any{
		"ok": true, "snapshot_id": "snap-ax", "snapshot_version": 1,
		"target": map[string]any{"window_id": 7},
		"frame":  nil,
		"semantic": map[string]any{
			"provider": "uia", "complete": true, "truncated": false, "nodes_observed": 2,
			"elements": []any{
				map[string]any{
					"ref": "e1", "role": "Edit", "name": "Input", "value": "secret",
					"bounds": map[string]any{"space": "normalized_0_1", "x": 0, "y": 0, "w": 1, "h": 1},
					"states": []any{"enabled", "sensitive"},
				},
				map[string]any{
					"ref": "e2", "role": "Button", "name": "Send", "value": nil,
					"bounds": map[string]any{"space": "normalized_0_1", "x": 0, "y": 0, "w": 1, "h": 1},
					"states": []any{"enabled"},
				},
			},
		},
	}

	read := commandJSON(t, map[string]any{
		"name": "observe.ax_read", "task_id": "task-ax", "snapshot_id": "snap-ax",
		"element": map[string]any{"ref": "e1"}, "attrs": []string{"name", "value"},
	})
	code, stdout, _ := runCLIStdin(t, read, "exec", "-")
	if code != 0 {
		t.Fatalf("ax_read exit=%d stdout=%s", code, stdout)
	}
	reply := decodeJSON(t, stdout)
	requireReplyEnvelope(t, reply)
	detail, _ := reply["detail"].(map[string]any)
	attrs, _ := detail["attrs"].(map[string]any)
	if attrs["name"] != "Input" {
		t.Fatalf("attrs = %+v", attrs)
	}
	if attrs["value"] != nil {
		t.Fatalf("sensitive value must be masked: %+v", attrs)
	}

	query := commandJSON(t, map[string]any{
		"name": "observe.ax_query", "task_id": "task-ax", "snapshot_id": "snap-ax", "role": "Button",
	})
	code, stdout, _ = runCLIStdin(t, query, "exec", "-")
	if code != 0 {
		t.Fatalf("ax_query exit=%d stdout=%s", code, stdout)
	}
	reply = decodeJSON(t, stdout)
	detail, _ = reply["detail"].(map[string]any)
	elements, _ := detail["elements"].([]any)
	if len(elements) != 1 || detail["count"] != float64(1) {
		t.Fatalf("query = %+v", detail)
	}
	found, _ := elements[0].(map[string]any)
	if found["ref"] != "e2" || found["index"] != float64(2) {
		t.Fatalf("element = %+v", found)
	}

	unsupported := commandJSON(t, map[string]any{
		"name": "observe.ax_read", "task_id": "task-ax", "snapshot_id": "snap-ax",
		"element": map[string]any{"ref": "e1"}, "attrs": []string{"password"},
	})
	before := len(desk.callsSnapshot())
	code, stdout, _ = runCLIStdin(t, unsupported, "exec", "-")
	if code != 1 {
		t.Fatalf("unsupported attr exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	if reply["code"] != "UNSUPPORTED_CAPABILITY" {
		t.Fatalf("code = %v", reply["code"])
	}
	if len(desk.callsSnapshot()) != before {
		t.Fatal("unsupported attrs must be rejected before the snapshot call")
	}
}

func TestActAXMapping(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.snapshots["snap-ax"] = map[string]any{
		"ok": true, "snapshot_id": "snap-ax", "snapshot_version": 1,
		"target": map[string]any{"window_id": 7},
		"frame":  nil,
		"semantic": map[string]any{
			"provider": "uia", "complete": true, "truncated": false, "nodes_observed": 1,
			"elements": []any{
				map[string]any{"ref": "e9", "role": "Button", "name": "Send", "states": []any{"enabled"}},
			},
		},
	}
	command := commandJSON(t, map[string]any{
		"name": "act.ax.click", "task_id": "task-ax", "idempotency_key": "task-ax:step-1:ax-click",
		"element": map[string]any{"snapshot_id": "snap-ax", "ref": "e9"}, "count": 1,
	})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("ax click exit=%d stdout=%s", code, stdout)
	}
	call := desk.lastCallTo("/cu/v1/act")
	if call.body == nil {
		t.Fatalf("no act call: %+v", desk.callsSnapshot())
	}
	if call.body["backend"] != "uia_pattern" || call.body["task_id"] != "task-ax" {
		t.Fatalf("body = %+v", call.body)
	}
	action, _ := call.body["action"].(map[string]any)
	if action["type"] != "click" {
		t.Fatalf("action = %+v", action)
	}
	target, _ := action["target"].(map[string]any)
	if target["kind"] != "ref" || target["ref"] != "e9" {
		t.Fatalf("target = %+v", target)
	}
	reply := decodeJSON(t, stdout)
	if reply["code"] != "UNSUPPORTED_CAPABILITY" || reply["path"] != "uia_pattern" {
		t.Fatalf("reply = %+v", reply)
	}
	detail, _ := reply["detail"].(map[string]any)
	if detail["provider"] != "uia" {
		t.Fatalf("detail.provider = %v", detail["provider"])
	}
}

func TestActAXPerformAndSetTextMapping(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.snapshots["snap-ax2"] = map[string]any{
		"ok": true, "snapshot_id": "snap-ax2", "snapshot_version": 1,
		"target": map[string]any{"window_id": 7},
		"frame":  nil,
		"semantic": map[string]any{
			"provider": "uia", "complete": true, "truncated": false, "nodes_observed": 1,
			"elements": []any{
				map[string]any{"ref": "e9", "role": "button", "name": "Send", "states": []any{"enabled"}},
			},
		},
	}

	perform := commandJSON(t, map[string]any{
		"name": "act.ax.perform", "task_id": "task-ax2", "idempotency_key": "task-ax2:step-1:perform",
		"element": map[string]any{"snapshot_id": "snap-ax2", "ref": "e9"}, "pattern": "toggle",
	})
	if code, stdout, _ := runCLIStdin(t, perform, "exec", "-"); code != 1 {
		t.Fatalf("ax perform exit=%d stdout=%s", code, stdout)
	}
	call := desk.lastCallTo("/cu/v1/act")
	if call.body == nil {
		t.Fatalf("no act call: %+v", desk.callsSnapshot())
	}
	action, _ := call.body["action"].(map[string]any)
	if action["type"] != "invoke" || action["pattern"] != "toggle" {
		t.Fatalf("perform action = %+v", action)
	}

	setText := commandJSON(t, map[string]any{
		"name": "act.ax.set_text", "task_id": "task-ax2", "idempotency_key": "task-ax2:step-2:set",
		"element": map[string]any{"snapshot_id": "snap-ax2", "ref": "e9"}, "text": "hello",
	})
	if code, stdout, _ := runCLIStdin(t, setText, "exec", "-"); code != 1 {
		t.Fatalf("ax set_text exit=%d stdout=%s", code, stdout)
	}
	call = desk.lastCallTo("/cu/v1/act")
	action, _ = call.body["action"].(map[string]any)
	if action["type"] != "set_value" || action["text"] != "hello" {
		t.Fatalf("set_text action = %+v", action)
	}
	target, _ := action["target"].(map[string]any)
	if target["kind"] != "ref" || target["ref"] != "e9" {
		t.Fatalf("set_text target = %+v", target)
	}
}

func TestEndpointValidationAndRedirects(t *testing.T) {
	setAdapterEnv(t, "https://127.0.0.1:1234", "token")
	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "vision", "task_id": "task"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("https endpoint exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["code"] != "E_OFFLINE" {
		t.Fatalf("code = %v", reply["code"])
	}

	setAdapterEnv(t, "http://example.com:1234", "token")
	code, stdout, _ = runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("non-loopback endpoint exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	if reply["code"] != "E_OFFLINE" {
		t.Fatalf("code = %v", reply["code"])
	}

	desk, server := startFakeDesk(t)
	desk.redirect = true
	setAdapterEnv(t, server.URL, desk.token)
	code, stdout, _ = runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("redirect exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	if reply["code"] != "E_OFFLINE" {
		t.Fatalf("redirect code = %v", reply["code"])
	}

	code, stdout, _ = runCLI(t, "status", "--json", "--state-dir", t.TempDir(), "--config-dir", t.TempDir())
	if code != 1 {
		t.Fatalf("redirect status exit=%d", code)
	}
	refusal := decodeJSON(t, stdout)
	if refusal["code"] != "E_CU_CLI_REFUSED" {
		t.Fatalf("status refusal = %+v", refusal)
	}
}

func TestCustomCommandIDAndGrantWithoutToken(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-before")
	command := commandJSON(t, map[string]any{
		"id":   "caller-id-1",
		"name": "act.vision.click", "task_id": "task", "idempotency_key": "task:step-1:click",
		"snapshot_id": "snap-before", "delivery": "foreground",
		"point": map[string]any{"space": "normalized_1000", "x": 10, "y": 10},
	})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("exit=%d", code)
	}
	reply := decodeJSON(t, stdout)
	if reply["id"] != "caller-id-1" {
		t.Fatalf("id = %v", reply["id"])
	}

	stateDir := t.TempDir()
	configDir := t.TempDir()
	createBoundToken(t, configDir)
	t.Setenv("DESK_CU_TOKEN", "")
	t.Setenv("DESK_CU_TOKEN_FILE", "")
	code, stdout, _ = runCLI(t, "grant", "apps", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 1 {
		t.Fatalf("grant apps without token exit=%d", code)
	}
	refusal := decodeJSON(t, stdout)
	if refusal["code"] != "E_CU_CLI_REFUSED" {
		t.Fatalf("refusal = %+v", refusal)
	}
}

func visionObserveFixture(snapshotID string, width, height int) map[string]any {
	return map[string]any{
		"ok": true, "snapshot_id": snapshotID, "snapshot_version": 1,
		"profile":        map[string]any{"kind": "default", "id": "default", "version": 1},
		"observers":      []any{"pixel"},
		"target":         map[string]any{"window_id": 12345, "pid": 6789, "exe": "WeChat.exe"},
		"capture_bounds": map[string]any{"space": "pixels", "x": 0, "y": 0, "w": 1600, "h": 1200},
		"frame": map[string]any{
			"mode": "file", "mime": "image/jpeg", "width": width, "height": height,
			"bytes": 100, "sha256": "x", "path": `C:\frames\` + snapshotID + ".jpg",
			"url": "http://127.0.0.1/frames/" + snapshotID, "expires_at": "2026-12-18T08:12:00Z",
		},
		"semantic": nil,
	}
}

func TestObserveAndMetaIDsAndReadOnlyDisposition(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = visionObserveFixture("snap-1", 800, 600)

	command := commandJSON(t, map[string]any{"name": "observe.capture", "mode": "vision", "task_id": "task"})
	code, stdout, _ := runCLIStdin(t, command, "exec", "-")
	if code != 0 {
		t.Fatalf("observe exit=%d stdout=%s", code, stdout)
	}
	reply := decodeJSON(t, stdout)
	if id, _ := reply["id"].(string); !ulidPattern.MatchString(id) {
		t.Fatalf("observe id = %q", reply["id"])
	}
	disposition, _ := reply["disposition"].(map[string]any)
	if disposition["delivery"] != "not_delivered" || disposition["retry"] != "safe" || reply["retryable"] != false {
		t.Fatalf("read-only disposition = %+v retryable=%v", disposition, reply["retryable"])
	}

	withID := commandJSON(t, map[string]any{"id": "caller-observe", "name": "observe.capture", "mode": "vision", "task_id": "task"})
	code, stdout, _ = runCLIStdin(t, withID, "exec", "-")
	if code != 0 {
		t.Fatalf("observe id exit=%d", code)
	}
	if reply = decodeJSON(t, stdout); reply["id"] != "caller-observe" {
		t.Fatalf("command id = %v", reply["id"])
	}

	code, stdout, _ = runCLIStdin(t, `{"name":"meta.capabilities"}`, "exec", "-")
	if code != 0 {
		t.Fatalf("meta exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	if id, _ := reply["id"].(string); !ulidPattern.MatchString(id) {
		t.Fatalf("meta id = %q", reply["id"])
	}
	disposition, _ = reply["disposition"].(map[string]any)
	if disposition["delivery"] != "not_delivered" || disposition["retry"] != "safe" {
		t.Fatalf("meta disposition = %+v", disposition)
	}

	code, stdout, _ = runCLIStdin(t, `{"id":"caller-meta","name":"meta.capabilities"}`, "exec", "-")
	if code != 0 {
		t.Fatalf("meta id exit=%d", code)
	}
	if reply = decodeJSON(t, stdout); reply["id"] != "caller-meta" {
		t.Fatalf("meta command id = %v", reply["id"])
	}

	start := time.Now()
	code, stdout, _ = runCLIStdin(t, `{"name":"meta.wait"}`, "exec", "-")
	if code != 0 {
		t.Fatalf("wait exit=%d", code)
	}
	if elapsed := time.Since(start); elapsed < 400*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("meta.wait default duration = %v", elapsed)
	}
	reply = decodeJSON(t, stdout)
	detail, _ := reply["detail"].(map[string]any)
	if detail["waited_ms"] != float64(500) {
		t.Fatalf("waited_ms = %v", detail["waited_ms"])
	}
	disposition, _ = reply["disposition"].(map[string]any)
	if disposition["delivery"] != "not_delivered" || disposition["retry"] != "safe" {
		t.Fatalf("wait disposition = %+v", disposition)
	}

	desk.observe = nil
	desk.observeQueue = nil
	code, stdout, _ = runCLIStdin(t, command, "exec", "-")
	if code != 1 {
		t.Fatalf("observe error exit=%d", code)
	}
	reply = decodeJSON(t, stdout)
	disposition, _ = reply["disposition"].(map[string]any)
	if disposition["delivery"] != "not_delivered" || disposition["retry"] != "safe" {
		t.Fatalf("read-only error disposition = %+v", disposition)
	}
}

func TestReferenceKeysTransportAndSnapshotDerivation(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.addSnapshot("snap-1")
	base := map[string]any{
		"task_id": "task-key", "idempotency_key": "task-key:step-1:key", "delivery": "foreground",
		"snapshot_id": "snap-1", "transport": "sendinput",
	}

	hotkey := map[string]any{}
	for key, value := range base {
		hotkey[key] = value
	}
	hotkey["name"] = "act.vision.key"
	hotkey["keys"] = "ctrl+s"
	code, stdout, _ := runCLIStdin(t, commandJSON(t, hotkey), "exec", "-")
	if code != 0 {
		t.Fatalf("keys string exit=%d stdout=%s", code, stdout)
	}
	action, _ := desk.lastCallTo("/cu/v1/act").body["action"].(map[string]any)
	if action["type"] != "hotkey" {
		t.Fatalf("action = %+v", action)
	}
	keys, _ := action["keys"].([]any)
	if len(keys) != 2 || keys[0] != "ctrl" || keys[1] != "s" {
		t.Fatalf("keys = %+v", keys)
	}

	arrayKeys := map[string]any{}
	for key, value := range base {
		arrayKeys[key] = value
	}
	arrayKeys["name"] = "act.vision.key"
	arrayKeys["keys"] = []string{"alt", "tab"}
	arrayKeys["idempotency_key"] = "task-key:step-2:key"
	code, stdout, _ = runCLIStdin(t, commandJSON(t, arrayKeys), "exec", "-")
	if code != 0 {
		t.Fatalf("keys array exit=%d stdout=%s", code, stdout)
	}
	action, _ = desk.lastCallTo("/cu/v1/act").body["action"].(map[string]any)
	if action["type"] != "hotkey" {
		t.Fatalf("array action = %+v", action)
	}

	synthetic := map[string]any{}
	for key, value := range base {
		synthetic[key] = value
	}
	synthetic["name"] = "act.vision.key"
	synthetic["keys"] = "enter"
	synthetic["transport"] = "synthetic"
	synthetic["idempotency_key"] = "task-key:step-3:key"
	code, _, _ = runCLIStdin(t, commandJSON(t, synthetic), "exec", "-")
	if code != 0 {
		t.Fatalf("synthetic transport exit=%d", code)
	}

	message := map[string]any{}
	for key, value := range base {
		message[key] = value
	}
	message["name"] = "act.vision.key"
	message["keys"] = "enter"
	message["transport"] = "message"
	message["idempotency_key"] = "task-key:step-4:key"
	code, stdout, _ = runCLIStdin(t, commandJSON(t, message), "exec", "-")
	if code != 1 {
		t.Fatalf("message transport exit=%d", code)
	}
	if reply := decodeJSON(t, stdout); reply["code"] != "UNSUPPORTED_CAPABILITY" {
		t.Fatalf("reply = %+v", reply)
	}
}

func TestTypeAndKeyDeriveSnapshotWhenReferenceOmitsIt(t *testing.T) {
	desk, server := startFakeDesk(t)
	setAdapterEnv(t, server.URL, desk.token)
	desk.observe = visionObserveFixture("snap-derived", 800, 600)

	typ := map[string]any{
		"name": "act.vision.type", "task_id": "task-type", "idempotency_key": "task-type:step-1:type",
		"delivery": "foreground", "transport": "sendinput", "text": "hello",
	}
	code, stdout, _ := runCLIStdin(t, commandJSON(t, typ), "exec", "-")
	if code != 0 {
		t.Fatalf("type exit=%d stdout=%s", code, stdout)
	}
	if snapshot := desk.lastCallTo("/cu/v1/act").body["snapshot_id"]; snapshot != "snap-derived" {
		t.Fatalf("act snapshot = %v", snapshot)
	}
	observeBody := desk.lastCallTo("/cu/v1/observe").body
	if observeBody["task_id"] != "task-type" {
		t.Fatalf("derived observe = %+v", observeBody)
	}

	desk.observe = visionObserveFixture("snap-derived-2", 800, 600)
	key := map[string]any{
		"name": "act.vision.key", "task_id": "task-type", "idempotency_key": "task-type:step-2:key",
		"delivery": "foreground", "transport": "sendinput", "keys": "enter",
	}
	code, stdout, _ = runCLIStdin(t, commandJSON(t, key), "exec", "-")
	if code != 0 {
		t.Fatalf("key exit=%d stdout=%s", code, stdout)
	}
	if snapshot := desk.lastCallTo("/cu/v1/act").body["snapshot_id"]; snapshot != "snap-derived-2" {
		t.Fatalf("key act snapshot = %v", snapshot)
	}
}
