package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/macro"
)

const maxMacroFileBytes = 1 << 20

func macroKeyValidator() macro.KeyValidator {
	if validator, ok := desktop.NewInput().(desktop.KeyValidator); ok {
		return validator
	}
	return nil
}

// readMacroFile caps the input to keep a huge file from exhausting memory.
func readMacroFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxMacroFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxMacroFileBytes {
		return nil, fmt.Errorf("macro file exceeds the %d-byte limit", maxMacroFileBytes)
	}
	return raw, nil
}

func runMacro(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: desk-cu macro list|show NAME|validate FILE|set FILE")
		return 2
	}
	subcommand := args[0]
	set := flag.NewFlagSet("desk-cu macro "+subcommand, flag.ContinueOnError)
	var flags commonFlags
	addCommonFlags(set, &flags)
	jsonOutput := set.Bool("json", false, "print JSON")
	updatedBy := set.String("by", "user:local", "audit actor")
	if ok, code := parseFlagSet(set, orderFlags(args[1:], map[string]bool{
		"state-dir": true, "config-dir": true, "by": true,
	}), stderr); !ok {
		return code
	}
	positional := set.Args()

	stateDir, _, err := resolveDirs(flags)
	if err != nil {
		writeCLIError(stdout, "E_CU_MACRO", err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}
	store := macro.NewStore(cudirs.MacrosPath(stateDir), nil).WithKeyValidator(macroKeyValidator())

	switch subcommand {
	case "list":
		documents, err := store.List()
		if err != nil {
			writeCLIError(stdout, "E_CU_MACRO", err.Error(), map[string]any{}, *jsonOutput)
			return 1
		}
		if *jsonOutput {
			writeJSONOutput(stdout, map[string]any{"ok": true, "macros": documents})
			return 0
		}
		if len(documents) == 0 {
			fmt.Fprintln(stdout, "no macros")
			return 0
		}
		for _, document := range documents {
			fmt.Fprintf(stdout, "%s: version=%d params=%d steps=%d\n", document.Name, document.Version, len(document.Params), len(document.Steps))
		}
		return 0
	case "show":
		if len(positional) != 1 {
			fmt.Fprintln(stderr, "usage: desk-cu macro show NAME")
			return 2
		}
		document, found, err := store.Get(positional[0])
		if err != nil {
			writeCLIError(stdout, "E_CU_MACRO", err.Error(), map[string]any{}, *jsonOutput)
			return 1
		}
		if !found {
			writeCLIError(stdout, "E_CU_MACRO", "macro not found", map[string]any{"name": positional[0]}, *jsonOutput)
			return 1
		}
		writeJSONOutput(stdout, map[string]any{"ok": true, "macro": document})
		return 0
	case "validate":
		if len(positional) != 1 {
			fmt.Fprintln(stderr, "usage: desk-cu macro validate FILE")
			return 2
		}
		raw, err := readMacroFile(positional[0])
		if err != nil {
			writeCLIError(stdout, "E_CU_MACRO", err.Error(), map[string]any{}, *jsonOutput)
			return 1
		}
		document, err := macro.ParseDraftWithKeys(raw, macroKeyValidator())
		if err != nil {
			writeJSONOutput(stdout, map[string]any{"ok": false, "valid": false, "issues": macroIssues(err)})
			return 1
		}
		writeJSONOutput(stdout, map[string]any{"ok": true, "valid": true, "name": document.Name})
		return 0
	case "set":
		if len(positional) != 1 {
			fmt.Fprintln(stderr, "usage: desk-cu macro set FILE [--by user:local]")
			return 2
		}
		raw, err := readMacroFile(positional[0])
		if err != nil {
			writeCLIError(stdout, "E_CU_MACRO", err.Error(), map[string]any{}, *jsonOutput)
			return 1
		}
		document, err := macro.ParseDraftWithKeys(raw, macroKeyValidator())
		if err != nil {
			writeJSONOutput(stdout, map[string]any{"ok": false, "valid": false, "issues": macroIssues(err)})
			return 1
		}
		stored, err := store.Save(document, *updatedBy)
		if err != nil {
			writeJSONOutput(stdout, map[string]any{"ok": false, "issues": macroIssues(err)})
			return 1
		}
		writeJSONOutput(stdout, map[string]any{"ok": true, "macro": stored})
		return 0
	default:
		fmt.Fprintf(stderr, "desk-cu: unknown macro command %q\n", subcommand)
		return 2
	}
}

func macroIssues(err error) []macro.Issue {
	var validation *macro.ValidationError
	if errors.As(err, &validation) {
		return validation.Issues
	}
	return []macro.Issue{{Path: "", Message: err.Error()}}
}
