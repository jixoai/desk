package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/profile"
)

type testServer struct {
	server *Server
	base   string
	state  string
	config string
}

func startTestServer(t *testing.T, mutate func(*Config)) *testServer {
	t.Helper()
	stateDir := t.TempDir()
	configDir := t.TempDir()
	config := Config{StateDir: stateDir, ConfigDir: configDir, DisableInputMonitor: true}
	if mutate != nil {
		mutate(&config)
	}
	server, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	return &testServer{server: server, base: server.BaseURL(), state: stateDir, config: configDir}
}

func (s *testServer) token(t *testing.T, scopes ...string) string {
	t.Helper()
	if len(scopes) == 0 {
		scopes = auth.AllScopes
	}
	code, _, err := s.server.AuthStore().CreatePairing("test", scopes, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	secret, _, err := s.server.AuthStore().Claim(code, auth.Client{Name: "test", Version: "1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

func (s *testServer) request(t *testing.T, method, path, token string, body any, mutate func(*http.Request)) (int, map[string]any, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		switch typed := body.(type) {
		case string:
			reader = strings.NewReader(typed)
		case []byte:
			reader = bytes.NewReader(typed)
		default:
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(encoded)
		}
	}
	request, err := http.NewRequest(method, s.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Desk-CU-Contract", "1")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if mutate != nil {
		mutate(request)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("%s %s returned non-JSON: %s", method, path, raw)
		}
	}
	return response.StatusCode, payload, response.Header
}

func errorCode(payload map[string]any) string {
	failure, _ := payload["error"].(map[string]any)
	code, _ := failure["code"].(string)
	return code
}

func profileBody(expected int, key, mode string, id string, observe, act []string) map[string]any {
	body := map[string]any{
		"expected_revision": expected,
		"updated_by":        "ai:ownerbot",
		"mode":              mode,
		"idempotency_key":   key,
		"profile": map[string]any{
			"id":      id,
			"match":   map[string]any{"exe": strings.Title(id) + ".exe"},
			"observe": observe,
			"act":     act,
		},
	}
	return body
}

func wechatPut(expected int, key, mode string) map[string]any {
	return profileBody(expected, key, mode, "wechat", []string{"pixel"}, []string{"desk_input", "desk_macro"})
}

func TestHealthHostOriginContractAndLifecycle(t *testing.T) {
	s := startTestServer(t, nil)
	if s.server.Port() <= 0 || !strings.HasPrefix(s.base, "http://127.0.0.1:") {
		t.Fatalf("server did not bind loopback: %q", s.base)
	}
	status, payload, headers := s.request(t, http.MethodGet, "/cu/v1/health", "", nil, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("health = %d %+v", status, payload)
	}
	if headers.Get("Desk-CU-Contract") != "1" {
		t.Fatalf("contract header = %q", headers.Get("Desk-CU-Contract"))
	}
	if _, err := os.Stat(filepath.Join(s.state, "cu", "endpoint.json")); err != nil {
		t.Fatalf("endpoint file missing: %v", err)
	}

	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/health", "", nil, func(request *http.Request) {
		request.Host = "evil.example:80"
	})
	if status != http.StatusForbidden || errorCode(payload) != "permission_denied" {
		t.Fatalf("bad Host = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/health", "", nil, func(request *http.Request) {
		request.Header.Set("Origin", "http://evil.example")
	})
	if status != http.StatusForbidden || errorCode(payload) != "permission_denied" {
		t.Fatalf("bad Origin = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/health", "", nil, func(request *http.Request) {
		request.Header.Set("Desk-CU-Contract", "2")
	})
	if status != http.StatusBadRequest || errorCode(payload) != "contract_version_unsupported" {
		t.Fatalf("bad contract = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/nope", "", nil, nil)
	if status != http.StatusNotFound || errorCode(payload) != "not_found" {
		t.Fatalf("unknown path = %d %+v", status, payload)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.server.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.state, "cu", "endpoint.json")); !os.IsNotExist(err) {
		t.Fatalf("endpoint file was not removed: %v", err)
	}
}

func TestOriginAllowlistAndPreflight(t *testing.T) {
	s := startTestServer(t, func(config *Config) {
		config.AllowOrigins = "http://127.0.0.1:5173"
	})
	status, _, headers := s.request(t, http.MethodGet, "/cu/v1/health", "", nil, func(request *http.Request) {
		request.Header.Set("Origin", "http://127.0.0.1:5173")
	})
	if status != 200 || headers.Get("Access-Control-Allow-Origin") != "http://127.0.0.1:5173" {
		t.Fatalf("allowed origin status=%d headers=%v", status, headers)
	}
	status, payload, _ := s.request(t, http.MethodOptions, "/cu/v1/profiles", "", nil, func(request *http.Request) {
		request.Header.Set("Origin", "http://127.0.0.1:5173")
	})
	if status != http.StatusNoContent {
		t.Fatalf("preflight = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/health", "", nil, func(request *http.Request) {
		request.Header.Set("Origin", "http://127.0.0.1:9999")
	})
	if status != http.StatusForbidden || errorCode(payload) != "permission_denied" {
		t.Fatalf("unlisted origin = %d %+v", status, payload)
	}
}

func TestParentPipeClosureShutsDown(t *testing.T) {
	reader, writer := io.Pipe()
	stateDir := t.TempDir()
	configDir := t.TempDir()
	server, err := New(Config{StateDir: stateDir, ConfigDir: configDir, ParentPipe: reader})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- server.Wait() }()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("wait: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop after stdin closed")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "cu", "endpoint.json")); !os.IsNotExist(err) {
		t.Fatalf("endpoint file still present: %v", err)
	}
}

func TestAuthPairingClaimScopesRotateRevoke(t *testing.T) {
	s := startTestServer(t, nil)

	status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/profiles", "", nil, nil)
	if status != http.StatusUnauthorized || errorCode(payload) != "unauthenticated" {
		t.Fatalf("unauthenticated = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/profiles", "dcu1_wrong", nil, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("wrong token = %d %+v", status, payload)
	}

	code, _, err := s.server.AuthStore().CreatePairing("keel", []string{auth.ScopeProfileRead, auth.ScopeAct}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/pair/claim", "", map[string]any{
		"code":   code,
		"client": map[string]any{"name": "keel", "version": "0.6.0"},
		"scopes": []string{auth.ScopeProfileRead},
	}, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("claim = %d %+v", status, payload)
	}
	tokenPayload, _ := payload["token"].(map[string]any)
	secret, _ := tokenPayload["secret"].(string)
	if secret == "" {
		t.Fatalf("claim did not return a secret: %+v", payload)
	}
	if status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/profiles", secret, nil, nil); status != 200 {
		t.Fatalf("issued token failed: %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/pair/claim", "", map[string]any{
		"code":   code,
		"client": map[string]any{"name": "keel"},
		"scopes": []string{auth.ScopeProfileRead},
	}, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_pairing_code" {
		t.Fatalf("reused code = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/profiles/rollback", secret, map[string]any{
		"expected_revision": 0, "target_revision": 0, "updated_by": "x", "idempotency_key": "rollback-key-1",
	}, nil)
	if status != http.StatusForbidden || errorCode(payload) != "permission_denied" {
		t.Fatalf("missing write scope = %d %+v", status, payload)
	}

	rotateToken := s.token(t) // all scopes
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/auth/rotate", rotateToken, nil, nil)
	if status != 200 {
		t.Fatalf("rotate = %d %+v", status, payload)
	}
	rotatedPayload, _ := payload["token"].(map[string]any)
	rotatedSecret, _ := rotatedPayload["secret"].(string)
	if rotatedSecret == "" || rotatedSecret == rotateToken {
		t.Fatalf("rotation response = %+v", payload)
	}
	if status, _, _ := s.request(t, http.MethodGet, "/cu/v1/profiles", rotateToken, nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("old token still accepted: %d", status)
	}
	if status, _, _ := s.request(t, http.MethodGet, "/cu/v1/profiles", rotatedSecret, nil, nil); status != 200 {
		t.Fatalf("rotated token rejected: %d", status)
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/auth/revoke", rotatedSecret, nil, nil)
	if status != 200 || payload["revoked"] != true {
		t.Fatalf("revoke = %d %+v", status, payload)
	}
	if status, _, _ := s.request(t, http.MethodGet, "/cu/v1/profiles", rotatedSecret, nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("revoked token still accepted: %d", status)
	}
}

func TestPairingScopeEscalationExpiryAndRateLimit(t *testing.T) {
	s := startTestServer(t, nil)
	code, _, err := s.server.AuthStore().CreatePairing("keel", []string{auth.ScopeObserve}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/pair/claim", "", map[string]any{
		"code": code, "client": map[string]any{"name": "keel"}, "scopes": []string{auth.ScopeObserve, auth.ScopeAct},
	}, nil)
	if status != http.StatusForbidden || errorCode(payload) != "permission_denied" {
		t.Fatalf("escalation = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/pair/claim", "", map[string]any{
		"code": code, "client": map[string]any{"name": "keel"}, "scopes": []string{auth.ScopeObserve},
	}, nil)
	if status != 200 {
		t.Fatalf("subset claim after escalation = %d %+v", status, payload)
	}

	expiredCode, _, err := s.server.AuthStore().CreatePairing("keel", []string{auth.ScopeObserve}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/pair/claim", "", map[string]any{
		"code": expiredCode, "client": map[string]any{"name": "keel"},
	}, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_pairing_code" {
		t.Fatalf("expired code = %d %+v", status, payload)
	}

	// Attempts so far: escalation (1), success (2), expired (3).
	for attempt := 0; attempt < 2; attempt++ {
		status, _, _ = s.request(t, http.MethodPost, "/cu/v1/pair/claim", "", map[string]any{
			"code": "AAAA-AAAA", "client": map[string]any{"name": "keel"},
		}, nil)
		if status != http.StatusBadRequest {
			t.Fatalf("invalid code %d = %d", attempt, status)
		}
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/pair/claim", "", map[string]any{
		"code": "AAAA-AAAA", "client": map[string]any{"name": "keel"},
	}, nil)
	if status != http.StatusTooManyRequests || errorCode(payload) != "too_many_attempts" {
		t.Fatalf("rate limit = %d %+v", status, payload)
	}
}

func TestProfileHTTPCRUDCASEnsureHistoryExamples(t *testing.T) {
	s := startTestServer(t, nil)
	token := s.token(t)

	status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/profiles", token, nil, nil)
	if status != 200 || payload["ok"] != true {
		t.Fatalf("document = %d %+v", status, payload)
	}
	document, _ := payload["document"].(map[string]any)
	if document["revision"] != float64(0) {
		t.Fatalf("revision = %+v", document["revision"])
	}

	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(0, "put-key-0001", "apply"), nil)
	if status != 200 || payload["changed"] != true || payload["revision"] != float64(1) {
		t.Fatalf("put = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(0, "put-key-0001", "apply"), nil)
	if status != 200 || payload["idempotent_replay"] != true || payload["revision"] != float64(1) {
		t.Fatalf("replay = %d %+v", status, payload)
	}

	changedBody := wechatPut(0, "put-key-0001", "apply")
	changedBody["note"] = "different"
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, changedBody, nil)
	if status != http.StatusConflict || errorCode(payload) != "idempotency_conflict" {
		t.Fatalf("idempotency conflict = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(0, "put-key-0002", "apply"), nil)
	if status != http.StatusConflict || errorCode(payload) != "revision_conflict" {
		t.Fatalf("revision conflict = %d %+v", status, payload)
	}
	failure, _ := payload["error"].(map[string]any)
	details, _ := failure["details"].(map[string]any)
	if details["actual_revision"] != float64(1) {
		t.Fatalf("actual_revision = %+v", details)
	}

	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(1, "put-key-0003", "ensure"), nil)
	if status != 200 || payload["changed"] != false {
		t.Fatalf("ensure no-op = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/profiles/wechat", token, nil, nil)
	if status != 200 {
		t.Fatalf("get profile = %d %+v", status, payload)
	}
	app, _ := payload["profile"].(map[string]any)
	if app["version"] != float64(1) {
		t.Fatalf("profile version = %+v", app)
	}
	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/profiles/default", token, nil, nil)
	if status != 200 || payload["profile"] == nil {
		t.Fatalf("get default = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/profiles/history?limit=2", token, nil, nil)
	if status != 200 {
		t.Fatalf("history = %d %+v", status, payload)
	}
	revisions, _ := payload["revisions"].([]any)
	if len(revisions) != 2 {
		t.Fatalf("history length = %d", len(revisions))
	}
	first, _ := revisions[0].(map[string]any)
	if first["baseline"] != true || first["changedIds"] == nil {
		t.Fatalf("history baseline = %+v", first)
	}
	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/profiles/history/1", token, nil, nil)
	if status != 200 || payload["document"] == nil || payload["revision"] != float64(1) {
		t.Fatalf("history revision = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/profiles/history/999", token, nil, nil)
	if status != http.StatusNotFound || errorCode(payload) != "revision_not_found" {
		t.Fatalf("missing revision = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/profiles/examples", token, nil, nil)
	examples, _ := payload["examples"].([]any)
	if status != 200 || len(examples) != 4 {
		t.Fatalf("examples = %d %+v", status, payload)
	}
}

func TestProfileValidationAndReservedIDs(t *testing.T) {
	s := startTestServer(t, nil)
	token := s.token(t)

	status, payload, _ := s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, `{"expected_revision":0,"updated_by":"x","idempotency_key":"put-key-0100","profile":{"id":"wechat","match":{"exe":"WeChat.exe"},"observe":["pixel"],"act":["desk_input"]},"extra":1}`, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_argument" {
		t.Fatalf("unknown field = %d %+v", status, payload)
	}

	uiaDefault := map[string]any{
		"expected_revision": 0, "updated_by": "x", "idempotency_key": "put-key-0101",
		"profile": map[string]any{"observe": []string{"pixel", "uia"}, "act": []string{"desk_input", "desk_macro"}},
	}
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/default", token, uiaDefault, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_profile" {
		t.Fatalf("default UIA = %d %+v", status, payload)
	}

	invalidApp := profileBody(0, "put-key-0102", "apply", "notepad", []string{"pixel"}, []string{"uia_pattern"})
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/notepad", token, invalidApp, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_profile" {
		t.Fatalf("uia_pattern without uia = %d %+v", status, payload)
	}

	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/history", token, wechatPut(0, "put-key-0103", "apply"), nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_argument" {
		t.Fatalf("reserved id = %d %+v", status, payload)
	}

	nullRevision := wechatPut(0, "put-key-0104", "apply")
	nullRevision["expected_revision"] = nil
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, nullRevision, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_argument" {
		t.Fatalf("null expected_revision = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodDelete, "/cu/v1/profiles/default", token, map[string]any{
		"expected_revision": 0, "updated_by": "x", "idempotency_key": "delete-key-0100",
	}, nil)
	if status != http.StatusBadRequest || errorCode(payload) != "invalid_argument" {
		t.Fatalf("delete default = %d %+v", status, payload)
	}
}

func TestProfileDeleteTombstoneAndRollback(t *testing.T) {
	s := startTestServer(t, nil)
	token := s.token(t)
	if status, payload, _ := s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(0, "put-key-0200", "apply"), nil); status != 200 {
		t.Fatalf("put = %d %+v", status, payload)
	}
	status, payload, _ := s.request(t, http.MethodDelete, "/cu/v1/profiles/wechat", token, map[string]any{
		"expected_revision": 1, "updated_by": "user:local", "idempotency_key": "delete-key-0200",
	}, nil)
	if status != 200 || payload["revision"] != float64(2) {
		t.Fatalf("delete = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodDelete, "/cu/v1/profiles/wechat", token, map[string]any{
		"expected_revision": 2, "updated_by": "user:local", "idempotency_key": "delete-key-0201",
	}, nil)
	if status != http.StatusNotFound || errorCode(payload) != "profile_not_found" {
		t.Fatalf("delete missing = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(2, "put-key-0201", "apply"), nil)
	if status != 200 {
		t.Fatalf("re-add = %d %+v", status, payload)
	}
	app, _ := payload["profile"].(map[string]any)
	if app["version"] != float64(2) {
		t.Fatalf("re-added version = %+v", app)
	}

	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/profiles/rollback", token, map[string]any{
		"expected_revision": 3, "target_revision": 1, "updated_by": "keel.ownerbot", "idempotency_key": "rollback-key-0200",
	}, nil)
	if status != 200 || payload["revision"] != float64(4) {
		t.Fatalf("rollback = %d %+v", status, payload)
	}
	document, _ := payload["document"].(map[string]any)
	apps, _ := document["apps"].([]any)
	if len(apps) != 1 {
		t.Fatalf("rollback document = %+v", document)
	}
	restored, _ := apps[0].(map[string]any)
	if restored["version"] != float64(3) {
		t.Fatalf("rollback version = %+v", restored)
	}
	status, payload, _ = s.request(t, http.MethodPost, "/cu/v1/profiles/rollback", token, map[string]any{
		"expected_revision": 4, "target_revision": 999, "updated_by": "keel.ownerbot", "idempotency_key": "rollback-key-0201",
	}, nil)
	if status != http.StatusNotFound || errorCode(payload) != "revision_not_found" {
		t.Fatalf("rollback missing target = %d %+v", status, payload)
	}
}

func TestIdempotencyStoreCorruptionFailsClosedAndResetRecovers(t *testing.T) {
	stateDir := t.TempDir()
	configDir := t.TempDir()
	path := cudirs.IdempotencyPath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schemaVersion":1,"entries":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	server, err := New(Config{StateDir: stateDir, ConfigDir: configDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	s := &testServer{server: server, base: server.BaseURL(), state: stateDir, config: configDir}
	token := s.token(t)

	status, payload, _ := s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(0, "put-key-0300", "apply"), nil)
	if status != http.StatusServiceUnavailable || errorCode(payload) != "idempotency_store_unavailable" {
		t.Fatalf("corrupt store = %d %+v", status, payload)
	}
	if status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/profiles", token, nil, nil); status != 200 {
		t.Fatalf("reads must still work: %d %+v", status, payload)
	}
	if err := server.Idempotency().Reset(); err != nil {
		t.Fatal(err)
	}
	status, payload, _ = s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(0, "put-key-0301", "apply"), nil)
	if status != 200 {
		t.Fatalf("after reset = %d %+v", status, payload)
	}
}

func TestTaskPinsHTTP(t *testing.T) {
	s := startTestServer(t, nil)
	token := s.token(t)
	if status, payload, _ := s.request(t, http.MethodPut, "/cu/v1/profiles/wechat", token, wechatPut(0, "put-key-0400", "apply"), nil); status != 200 {
		t.Fatalf("put = %d %+v", status, payload)
	}
	if _, err := s.server.Registry().PinTask("task-1/wechat", profile.WindowTarget{Exe: "WeChat.exe"}); err != nil {
		t.Fatal(err)
	}
	status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/tasks/task-1/wechat", token, nil, nil)
	if status != 200 || payload["pinned"] != true {
		t.Fatalf("get pin = %d %+v", status, payload)
	}
	pinProfile, _ := payload["profile"].(map[string]any)
	if pinProfile["version"] != float64(1) {
		t.Fatalf("pin version = %+v", pinProfile)
	}
	status, payload, _ = s.request(t, http.MethodDelete, "/cu/v1/tasks/task-1/wechat", token, nil, nil)
	if status != 200 || payload["released"] != true {
		t.Fatalf("delete pin = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/tasks/task-1/wechat", token, nil, nil)
	if status != http.StatusNotFound || errorCode(payload) != "not_found" {
		t.Fatalf("missing pin = %d %+v", status, payload)
	}

	observeOnly := s.token(t, auth.ScopeObserve)
	status, payload, _ = s.request(t, http.MethodGet, "/cu/v1/tasks/task-1/wechat", observeOnly, nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("observe token get missing pin = %d %+v", status, payload)
	}
	status, payload, _ = s.request(t, http.MethodDelete, "/cu/v1/tasks/task-1/wechat", observeOnly, nil, nil)
	if status != http.StatusForbidden || errorCode(payload) != "permission_denied" {
		t.Fatalf("observe token delete pin = %d %+v", status, payload)
	}
}

func TestStopAndResumeControlFile(t *testing.T) {
	s := startTestServer(t, nil)
	if _, err := RequestStop(s.server.ControlPath()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return s.server.Stopped() })
	status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/health", "", nil, nil)
	if status != 200 || payload["stopped"] != true {
		t.Fatalf("health after stop = %d %+v", status, payload)
	}
	if _, err := RequestResume(s.server.ControlPath()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { return !s.server.Stopped() })
}

func TestSSEHelloAndRevocationClosesStream(t *testing.T) {
	s := startTestServer(t, nil)
	token := s.token(t, auth.ScopeEvents)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/cu/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Desk-CU-Contract", "1")
	response, err := (&http.Client{}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	hello := readUntil(t, reader, `"contract_version":1`)
	if !strings.Contains(hello, `"contract_version":1`) {
		t.Fatalf("unexpected hello: %s", hello)
	}

	revokeRequest, _ := http.NewRequest(http.MethodPost, s.base+"/cu/v1/auth/revoke", nil)
	revokeRequest.Header.Set("Authorization", "Bearer "+token)
	revokeRequest.Header.Set("Desk-CU-Contract", "1")
	revokeResponse, err := (&http.Client{Timeout: 5 * time.Second}).Do(revokeRequest)
	if err != nil {
		t.Fatal(err)
	}
	_ = revokeResponse.Body.Close()

	closed := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, response.Body)
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("SSE stream did not close after token revocation")
	}
}

func TestMetaReportsOnlyImplementedCapabilities(t *testing.T) {
	s := startTestServer(t, nil)
	token := s.token(t)
	status, payload, _ := s.request(t, http.MethodGet, "/cu/v1/meta", token, nil, nil)
	if status != 200 {
		t.Fatalf("meta = %d %+v", status, payload)
	}
	capabilities, _ := payload["capabilities"].(map[string]any)
	allowed := map[string]map[string]bool{
		"observers":     {"pixel": true, "cdp": true, "uia": true},
		"backends":      {"desk_input": true, "desk_macro": true, "uia_pattern": true, "cdp": true},
		"frame_formats": {"jpeg": true, "png": true},
	}
	for key, permitted := range allowed {
		values, ok := capabilities[key].([]any)
		if !ok {
			t.Fatalf("capabilities.%s must be an array, got %+v", key, capabilities[key])
		}
		for _, value := range values {
			name, _ := value.(string)
			if !permitted[name] {
				t.Fatalf("capabilities.%s reported unimplemented value %q", key, name)
			}
		}
	}
	if runtime.GOOS == "windows" {
		observers, _ := capabilities["observers"].([]any)
		if len(observers) != 3 || observers[0] != "pixel" || observers[1] != "cdp" || observers[2] != "uia" {
			t.Fatalf("windows observers = %+v", capabilities["observers"])
		}
	}
	tokenPayload, _ := payload["token"].(map[string]any)
	if tokenPayload["id"] == nil || tokenPayload["id"] == "" {
		t.Fatalf("meta token = %+v", tokenPayload)
	}
}

func TestTokensAreNotLogged(t *testing.T) {
	var buffer bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s := startTestServer(t, func(config *Config) { config.Logger = logger })
	token := s.token(t)
	code, _, err := s.server.AuthStore().CreatePairing("keel", auth.AllScopes, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	secret, _, err := s.server.AuthStore().Claim(code, auth.Client{Name: "keel"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, _, _ := s.request(t, http.MethodGet, "/cu/v1/meta", token, nil, nil); status != 200 {
		t.Fatal("meta request failed")
	}
	if status, _, _ := s.request(t, http.MethodPost, "/cu/v1/auth/rotate", token, nil, nil); status != 200 {
		t.Fatal("rotate failed")
	}
	logged := buffer.String()
	if strings.Contains(logged, token) || strings.Contains(logged, secret) || strings.Contains(logged, code) {
		t.Fatalf("secret material leaked into logs: %s", logged)
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}

func readUntil(t *testing.T, reader *bufio.Reader, marker string) string {
	t.Helper()
	var builder strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before %q: %v", marker, err)
		}
		builder.WriteString(line)
		if strings.Contains(builder.String(), marker) {
			return builder.String()
		}
	}
}
