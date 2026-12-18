package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/idempotency"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(args, bytes.NewReader(nil), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func decodeJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	value := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatalf("output is not JSON: %q: %v", raw, err)
	}
	return value
}

func TestStatusRefusedWithoutEndpoint(t *testing.T) {
	stateDir := t.TempDir()
	code, stdout, _ := runCLI(t, "status", "--json", "--state-dir", stateDir, "--config-dir", t.TempDir())
	if code != 1 {
		t.Fatalf("exit = %d", code)
	}
	payload := decodeJSON(t, stdout)
	if payload["ok"] != false || payload["code"] != "E_CU_CLI_REFUSED" {
		t.Fatalf("unexpected refusal: %+v", payload)
	}
}

func TestPairCreatesSingleUseCodeWithoutLeakingIt(t *testing.T) {
	stateDir := t.TempDir()
	configDir := t.TempDir()
	code, stdout, stderr := runCLI(t, "pair", "--json", "--state-dir", stateDir, "--config-dir", configDir,
		"--for", "keel", "--scopes", "cu.observe,cu.profile.read", "--ttl", "600")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	payload := decodeJSON(t, stdout)
	pairingCode, _ := payload["code"].(string)
	if len(pairingCode) != 9 || !strings.Contains(pairingCode, "-") {
		t.Fatalf("unexpected pairing code %q", pairingCode)
	}
	raw, err := os.ReadFile(cudirs.AuthPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), pairingCode) || strings.Contains(string(raw), strings.ReplaceAll(pairingCode, "-", "")) {
		t.Fatal("pairing code must only be stored as a digest")
	}

	store := auth.Open(cudirs.AuthPath(configDir), time.Now)
	secret, token, err := store.Claim(pairingCode, auth.Client{Name: "keel"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, listOut, _ := runCLI(t, "token", "list", "--json", "--config-dir", configDir)
	if strings.Contains(listOut, secret) || strings.Contains(listOut, token.Hash) {
		t.Fatal("token list must not include secrets or hashes")
	}
	list := decodeJSON(t, listOut)
	tokens, _ := list["tokens"].([]any)
	if len(tokens) != 1 {
		t.Fatalf("token list = %+v", list)
	}
}

func TestTokenRotateAndRevoke(t *testing.T) {
	configDir := t.TempDir()
	store := auth.Open(cudirs.AuthPath(configDir), time.Now)
	code, _, err := store.CreatePairing("keel", auth.AllScopes, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	oldSecret, oldToken, err := store.Claim(code, auth.Client{Name: "keel"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	exit, stdout, stderr := runCLI(t, "token", "rotate", oldToken.ID, "--json", "--config-dir", configDir)
	if exit != 0 {
		t.Fatalf("rotate exit=%d stdout=%s stderr=%s", exit, stdout, stderr)
	}
	payload := decodeJSON(t, stdout)
	tokenPayload, _ := payload["token"].(map[string]any)
	newSecret, _ := tokenPayload["secret"].(string)
	if newSecret == "" || newSecret == oldSecret {
		t.Fatalf("rotate payload = %+v", payload)
	}
	if _, err := store.Authenticate(oldSecret); err == nil {
		t.Fatal("old secret still authenticates")
	}
	if _, err := store.Authenticate(newSecret); err != nil {
		t.Fatal(err)
	}

	exit, stdout, _ = runCLI(t, "token", "revoke", tokenPayload["id"].(string), "--json", "--config-dir", configDir)
	if exit != 0 {
		t.Fatalf("revoke exit=%d stdout=%s", exit, stdout)
	}
	if _, err := store.Authenticate(newSecret); err == nil {
		t.Fatal("revoked secret still authenticates")
	}
}

func TestIdempotencyResetRepairsCorruptStore(t *testing.T) {
	stateDir := t.TempDir()
	path := cudirs.IdempotencyPath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"broken":`), 0o600); err != nil {
		t.Fatal(err)
	}
	exit, stdout, stderr := runCLI(t, "idempotency", "reset", "--json", "--state-dir", stateDir)
	if exit != 0 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", exit, stdout, stderr)
	}
	store := idempotency.Open(path, time.Now)
	if store.Unavailable() {
		t.Fatal("reset did not repair the store")
	}
	if _, err := store.Begin("tok", "key-1234", "req", strings.Repeat("a", 64)); err != nil {
		t.Fatalf("store unusable after reset: %v", err)
	}
}

func TestProfileValidateSetListAndRollback(t *testing.T) {
	stateDir := t.TempDir()
	draftPath := filepath.Join(t.TempDir(), "wechat.json")
	draft := `{"id":"wechat","match":{"exe":"WeChat.exe"},"observe":["pixel"],"act":["desk_input","desk_macro"]}`
	if err := os.WriteFile(draftPath, []byte(draft), 0o600); err != nil {
		t.Fatal(err)
	}
	exit, stdout, stderr := runCLI(t, "profile", "validate", draftPath, "--json")
	if exit != 0 {
		t.Fatalf("validate exit=%d stdout=%s stderr=%s", exit, stdout, stderr)
	}
	if payload := decodeJSON(t, stdout); payload["valid"] != true {
		t.Fatalf("validate payload = %+v", payload)
	}

	exit, stdout, stderr = runCLI(t, "profile", "set", draftPath, "--json", "--state-dir", stateDir, "--by", "user:local")
	if exit != 0 {
		t.Fatalf("set exit=%d stdout=%s stderr=%s", exit, stdout, stderr)
	}
	if payload := decodeJSON(t, stdout); payload["changed"] != true || payload["revision"] != float64(1) {
		t.Fatalf("set payload = %+v", payload)
	}

	exit, stdout, _ = runCLI(t, "profile", "show", "wechat", "--json", "--state-dir", stateDir)
	if exit != 0 {
		t.Fatalf("show exit=%d", exit)
	}
	if payload := decodeJSON(t, stdout); payload["profile"] == nil {
		t.Fatalf("show payload = %+v", payload)
	}

	exit, stdout, _ = runCLI(t, "profile", "rollback", "0", "--json", "--state-dir", stateDir, "--by", "user:local")
	if exit != 0 {
		t.Fatalf("rollback exit=%d stdout=%s", exit, stdout)
	}
	if payload := decodeJSON(t, stdout); payload["revision"] != float64(2) {
		t.Fatalf("rollback payload = %+v", payload)
	}

	badPath := filepath.Join(t.TempDir(), "bad.json")
	bad := `{"id":"bad","match":{"exe":"x.exe"},"observe":["pixel"],"act":["uia_pattern"]}`
	if err := os.WriteFile(badPath, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	exit, stdout, _ = runCLI(t, "profile", "validate", badPath, "--json")
	if exit != 1 {
		t.Fatalf("invalid profile exit=%d", exit)
	}
	if payload := decodeJSON(t, stdout); payload["valid"] != false {
		t.Fatalf("invalid payload = %+v", payload)
	}
}

func TestStopRefusedWithoutServer(t *testing.T) {
	stateDir := t.TempDir()
	exit, stdout, _ := runCLI(t, "stop", "--json", "--state-dir", stateDir)
	if exit != 1 {
		t.Fatalf("exit=%d stdout=%s", exit, stdout)
	}
	if payload := decodeJSON(t, stdout); payload["code"] != "E_CU_CLI_REFUSED" {
		t.Fatalf("stop payload = %+v", payload)
	}
}

func TestServeWritesEndpointAndCleansUpOnStdinClose(t *testing.T) {
	stateDir := t.TempDir()
	configDir := t.TempDir()
	reader, writer := io.Pipe()
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"serve", "--state-dir", stateDir, "--config-dir", configDir, "--port", "0"}, reader, &stdout, &stderr)
	}()

	endpointPath := cudirs.EndpointPath(stateDir)
	deadline := time.Now().Add(5 * time.Second)
	var endpoint struct {
		BaseURL string `json:"base_url"`
	}
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(endpointPath)
		if err == nil {
			if err := json.Unmarshal(raw, &endpoint); err != nil {
				t.Fatalf("endpoint is not JSON: %v", err)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if endpoint.BaseURL == "" {
		t.Fatalf("endpoint was not written; stderr=%s", stderr.String())
	}
	if !strings.HasPrefix(endpoint.BaseURL, "http://127.0.0.1:") {
		t.Fatalf("endpoint is not loopback: %s", endpoint.BaseURL)
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case exit := <-done:
		if exit != 0 {
			t.Fatalf("serve exit=%d stderr=%s", exit, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not stop")
	}
	if _, err := os.Stat(endpointPath); !os.IsNotExist(err) {
		t.Fatalf("endpoint not removed: %v", err)
	}
}
