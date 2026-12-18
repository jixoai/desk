package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func macroDraftFile(t *testing.T, dir string) string {
	t.Helper()
	document := map[string]any{
		"schemaVersion": 1,
		"name":          "cli.macro",
		"description":   "cli test macro",
		"params": map[string]any{
			"text": map[string]any{"type": "string", "required": true},
		},
		"preconditions": []any{},
		"steps": []any{
			map[string]any{"kind": "action", "action": map[string]any{"type": "type_text", "text_param": "text"}},
		},
		"postconditions": []any{},
	}
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "macro.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMacroCLIValidateSetListShow(t *testing.T) {
	stateDir := t.TempDir()
	configDir := t.TempDir()
	path := macroDraftFile(t, t.TempDir())

	code, stdout, stderr := runCLI(t, "macro", "validate", path, "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("validate exit=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	if payload := decodeJSON(t, stdout); payload["valid"] != true {
		t.Fatalf("validate payload = %+v", payload)
	}

	code, stdout, stderr = runCLI(t, "macro", "set", path, "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("set exit=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	payload := decodeJSON(t, stdout)
	stored, _ := payload["macro"].(map[string]any)
	if stored["name"] != "cli.macro" || stored["version"] != float64(1) {
		t.Fatalf("stored = %+v", stored)
	}

	code, stdout, _ = runCLI(t, "macro", "set", path, "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("second set exit=%d", code)
	}
	stored = decodeJSON(t, stdout)["macro"].(map[string]any)
	if stored["version"] != float64(2) {
		t.Fatalf("second version = %+v", stored)
	}

	code, stdout, _ = runCLI(t, "macro", "list", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("list exit=%d", code)
	}
	macros, _ := decodeJSON(t, stdout)["macros"].([]any)
	if len(macros) != 1 {
		t.Fatalf("list = %+v", macros)
	}

	code, stdout, _ = runCLI(t, "macro", "show", "cli.macro", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 0 {
		t.Fatalf("show exit=%d", code)
	}
	shown := decodeJSON(t, stdout)["macro"].(map[string]any)
	if shown["version"] != float64(2) {
		t.Fatalf("shown = %+v", shown)
	}

	code, _, _ = runCLI(t, "macro", "show", "missing", "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 1 {
		t.Fatalf("missing show exit=%d", code)
	}
}

func TestMacroCLIRejectsInvalidAndUnknownFields(t *testing.T) {
	stateDir := t.TempDir()
	configDir := t.TempDir()
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte(`{"name":"bad.macro","steps":[{"kind":"wait","wait_ms":1}],"recorded":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runCLI(t, "macro", "validate", path, "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 1 {
		t.Fatalf("invalid validate exit=%d", code)
	}
	if payload := decodeJSON(t, stdout); payload["valid"] != false {
		t.Fatalf("invalid payload = %+v", payload)
	}
}

func TestMacroCLIRejectsOversizedFile(t *testing.T) {
	stateDir := t.TempDir()
	configDir := t.TempDir()
	path := filepath.Join(t.TempDir(), "huge.json")
	if err := os.WriteFile(path, []byte(strings.Repeat(" ", maxMacroFileBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runCLI(t, "macro", "validate", path, "--json", "--state-dir", stateDir, "--config-dir", configDir)
	if code != 1 {
		t.Fatalf("oversized validate exit=%d stdout=%s", code, stdout)
	}
	if !strings.Contains(stdout, "exceeds") {
		t.Fatalf("oversized payload = %s", stdout)
	}
}
