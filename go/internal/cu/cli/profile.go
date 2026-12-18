package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/profile"
)

func runProfile(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: desk-cu profile list|show ID|examples|history|validate FILE|set FILE|delete ID|rollback REV")
		return 2
	}
	subcommand := args[0]
	set := flag.NewFlagSet("desk-cu profile "+subcommand, flag.ContinueOnError)
	var flags commonFlags
	addCommonFlags(set, &flags)
	jsonOutput := set.Bool("json", false, "print JSON")
	limit := set.Int("limit", 50, "history entries to return")
	expected := set.Int("expected", -1, "expected document revision (default: current)")
	mode := set.String("mode", "apply", "apply or ensure")
	updatedBy := set.String("by", "user:local", "audit actor")
	note := set.String("note", "", "audit note")
	if ok, code := parseFlagSet(set, orderFlags(args[1:], map[string]bool{
		"state-dir": true, "config-dir": true, "limit": true, "expected": true,
		"mode": true, "by": true, "note": true,
	}), stderr); !ok {
		return code
	}
	positional := set.Args()

	stateDir, _, err := resolveDirs(flags)
	if err != nil {
		writeCLIError(stdout, "E_CU_PROFILE", err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}

	if subcommand == "examples" {
		writeJSONOutput(stdout, map[string]any{"ok": true, "examples": profile.Examples()})
		return 0
	}
	if subcommand == "validate" {
		if len(positional) != 1 {
			fmt.Fprintln(stderr, "usage: desk-cu profile validate FILE")
			return 2
		}
		return validateProfileFile(positional[0], stdout, *jsonOutput)
	}

	store := profile.NewFileStore(cudirs.ProfilePath(stateDir))
	registry, err := profile.NewRegistry(store, time.Now)
	if err != nil {
		writeCLIError(stdout, "E_CU_PROFILE", err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}

	switch subcommand {
	case "list":
		document := registry.Current()
		if *jsonOutput {
			writeJSONOutput(stdout, map[string]any{"ok": true, "document": document})
			return 0
		}
		fmt.Fprintf(stdout, "revision %d; %d app profile(s)\n", document.Revision, len(document.Apps))
		fmt.Fprintf(stdout, "default: observe=%s act=%s\n", strings.Join(document.Default.Observe, ","), strings.Join(document.Default.Act, ","))
		for _, app := range document.Apps {
			fmt.Fprintf(stdout, "%s: observe=%s act=%s version=%d\n", app.ID, strings.Join(app.Observe, ","), strings.Join(app.Act, ","), app.Version)
		}
		return 0
	case "show":
		if len(positional) != 1 {
			fmt.Fprintln(stderr, "usage: desk-cu profile show ID")
			return 2
		}
		document := registry.Current()
		if positional[0] == "default" {
			writeJSONOutput(stdout, map[string]any{"ok": true, "profile": document.Default})
			return 0
		}
		app, ok := document.FindApp(positional[0])
		if !ok {
			writeCLIError(stdout, "E_CU_PROFILE", "profile not found", map[string]any{"id": positional[0]}, *jsonOutput)
			return 1
		}
		writeJSONOutput(stdout, map[string]any{"ok": true, "profile": app})
		return 0
	case "history":
		history := registry.History()
		if *limit < 1 {
			writeCLIError(stdout, "E_CU_PROFILE", "limit must be >= 1", map[string]any{}, *jsonOutput)
			return 2
		}
		if *limit > 200 {
			*limit = 200
		}
		writeJSONOutput(stdout, map[string]any{"ok": true, "revisions": cliHistory(history, *limit)})
		return 0
	case "set":
		if len(positional) != 1 {
			fmt.Fprintln(stderr, "usage: desk-cu profile set FILE [--mode apply|ensure]")
			return 2
		}
		return setProfileFile(positional[0], registry, *expected, *mode, *updatedBy, *note, stdout, *jsonOutput)
	case "delete":
		if len(positional) != 1 {
			fmt.Fprintln(stderr, "usage: desk-cu profile delete ID")
			return 2
		}
		if positional[0] == "default" {
			writeCLIError(stdout, "E_CU_PROFILE", "the default profile cannot be deleted", map[string]any{}, *jsonOutput)
			return 2
		}
		if profile.RouteReservedIDs[positional[0]] {
			writeCLIError(stdout, "E_CU_PROFILE", "this profile id is reserved by the HTTP router", map[string]any{}, *jsonOutput)
			return 2
		}
		target := *expected
		if target < 0 {
			target = registry.CurrentRevision()
		}
		deleted, revision, err := registry.RemoveApp(positional[0], target, *updatedBy, *note)
		if err != nil {
			writeCLIError(stdout, "E_CU_PROFILE", cliProfileError(err), map[string]any{}, *jsonOutput)
			return 1
		}
		writeJSONOutput(stdout, map[string]any{
			"ok":       true,
			"changed":  true,
			"revision": revision,
			"deleted":  deleted,
		})
		return 0
	case "rollback":
		if len(positional) != 1 {
			fmt.Fprintln(stderr, "usage: desk-cu profile rollback REV")
			return 2
		}
		target, ok := parseInt(positional[0])
		if !ok || target < 0 {
			writeCLIError(stdout, "E_CU_PROFILE", "revision must be a non-negative integer", map[string]any{}, *jsonOutput)
			return 2
		}
		expectedRevision := *expected
		if expectedRevision < 0 {
			expectedRevision = registry.CurrentRevision()
		}
		document, changed, err := registry.Rollback(target, expectedRevision, *updatedBy, *note)
		if err != nil {
			writeCLIError(stdout, "E_CU_PROFILE", cliProfileError(err), map[string]any{}, *jsonOutput)
			return 1
		}
		writeJSONOutput(stdout, map[string]any{
			"ok":          true,
			"changed":     true,
			"revision":    document.Revision,
			"changed_ids": changed,
			"document":    document,
		})
		return 0
	default:
		fmt.Fprintf(stderr, "desk-cu: unknown profile command %q\n", subcommand)
		return 2
	}
}

func validateProfileFile(path string, stdout io.Writer, jsonOutput bool) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		writeCLIError(stdout, "E_CU_PROFILE", err.Error(), map[string]any{}, jsonOutput)
		return 1
	}
	kind, issues := validateRawProfile(raw)
	if len(issues) > 0 {
		writeJSONOutput(stdout, map[string]any{"ok": false, "valid": false, "kind": kind, "issues": issues})
		return 1
	}
	writeJSONOutput(stdout, map[string]any{"ok": true, "valid": true, "kind": kind})
	return 0
}

func validateRawProfile(raw []byte) (string, []profile.Issue) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "unknown", []profile.Issue{{Path: "", Message: "file is not a JSON object"}}
	}
	switch {
	case fields["schemaVersion"] != nil:
		if _, err := profile.ParseDocument(raw); err != nil {
			return "document", issuesOf(err)
		}
		return "document", nil
	case fields["id"] != nil:
		if _, err := profile.ParseAppDraft(raw); err != nil {
			return "app", issuesOf(err)
		}
		return "app", nil
	default:
		if _, err := profile.ParseDefaultDraft(raw); err != nil {
			return "default", issuesOf(err)
		}
		return "default", nil
	}
}

func setProfileFile(path string, registry *profile.Registry, expected int, mode, updatedBy, note string, stdout io.Writer, jsonOutput bool) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		writeCLIError(stdout, "E_CU_PROFILE", err.Error(), map[string]any{}, jsonOutput)
		return 1
	}
	kind, issues := validateRawProfile(raw)
	if len(issues) > 0 {
		writeJSONOutput(stdout, map[string]any{"ok": false, "valid": false, "kind": kind, "issues": issues})
		return 1
	}
	ensure := mode == "ensure"
	if mode != "apply" && !ensure {
		writeCLIError(stdout, "E_CU_PROFILE", `mode must be "apply" or "ensure"`, map[string]any{}, jsonOutput)
		return 2
	}
	expectedRevision := expected
	if expectedRevision < 0 {
		expectedRevision = registry.CurrentRevision()
	}

	if kind == "document" {
		writeCLIError(stdout, "E_CU_PROFILE", "set expects an app profile draft or a default profile draft, not a whole document", map[string]any{}, jsonOutput)
		return 2
	}
	if kind == "app" {
		draft, err := profile.ParseAppDraft(raw)
		if err != nil {
			writeJSONOutput(stdout, map[string]any{"ok": false, "valid": false, "issues": issuesOf(err)})
			return 1
		}
		if draft.ID != "" && profile.RouteReservedIDs[draft.ID] {
			writeCLIError(stdout, "E_CU_PROFILE", "this profile id is reserved by the HTTP router", map[string]any{}, jsonOutput)
			return 2
		}
		stored, revision, changed, err := registry.UpsertApp(draft, expectedRevision, updatedBy, note, ensure)
		if err != nil {
			writeCLIError(stdout, "E_CU_PROFILE", cliProfileError(err), map[string]any{}, jsonOutput)
			return 1
		}
		writeJSONOutput(stdout, map[string]any{"ok": true, "changed": changed, "revision": revision, "profile": stored})
		return 0
	}
	draft, err := profile.ParseDefaultDraft(raw)
	if err != nil {
		writeJSONOutput(stdout, map[string]any{"ok": false, "valid": false, "issues": issuesOf(err)})
		return 1
	}
	stored, revision, changed, err := registry.UpsertDefault(draft, expectedRevision, updatedBy, note, ensure)
	if err != nil {
		writeCLIError(stdout, "E_CU_PROFILE", cliProfileError(err), map[string]any{}, jsonOutput)
		return 1
	}
	writeJSONOutput(stdout, map[string]any{"ok": true, "changed": changed, "revision": revision, "profile": stored})
	return 0
}

func issuesOf(err error) []profile.Issue {
	var validation *profile.ValidationError
	if errors.As(err, &validation) {
		return validation.Issues
	}
	return []profile.Issue{{Path: "", Message: err.Error()}}
}

func cliProfileError(err error) string {
	var conflict *profile.RevisionConflictError
	if errors.As(err, &conflict) {
		return fmt.Sprintf("revision conflict: expected %d, actual %d", conflict.Expected, conflict.Actual)
	}
	var validation *profile.ValidationError
	if errors.As(err, &validation) {
		return validation.Error()
	}
	return err.Error()
}

func cliHistory(history []profile.Revision, limit int) []map[string]any {
	if limit > len(history) {
		limit = len(history)
	}
	window := history[len(history)-limit:]
	out := make([]map[string]any, 0, len(window))
	for index, entry := range window {
		baseline := index == 0
		changed := []string{}
		if !baseline {
			changed = profile.DiffChangedIDs(window[index-1].Document, entry.Document)
		}
		value := map[string]any{
			"revision":   entry.Revision,
			"savedAt":    entry.SavedAt,
			"savedBy":    entry.SavedBy,
			"changedIds": changed,
		}
		if baseline {
			value["baseline"] = true
		}
		if entry.Note != "" {
			value["note"] = entry.Note
		}
		out = append(out, value)
	}
	return out
}
