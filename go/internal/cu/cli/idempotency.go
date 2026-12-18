package cli

import (
	"flag"
	"fmt"
	"io"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/idempotency"
)

func runIdempotency(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "reset" {
		fmt.Fprintln(stderr, "usage: desk-cu idempotency reset [--json]")
		return 2
	}
	set := flag.NewFlagSet("desk-cu idempotency reset", flag.ContinueOnError)
	var flags commonFlags
	addCommonFlags(set, &flags)
	jsonOutput := set.Bool("json", false, "print JSON")
	if ok, code := parseFlagSet(set, args[1:], stderr); !ok {
		return code
	}
	stateDir, _, err := resolveDirs(flags)
	if err != nil {
		writeCLIError(stdout, "E_CU_IDEMPOTENCY", err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}
	path := cudirs.IdempotencyPath(stateDir)
	if err := idempotency.ResetFile(path); err != nil {
		writeCLIError(stdout, "E_CU_IDEMPOTENCY", err.Error(), map[string]any{"path": path}, *jsonOutput)
		return 1
	}
	if *jsonOutput {
		writeJSONOutput(stdout, map[string]any{"ok": true, "reset": true, "path": path})
		return 0
	}
	fmt.Fprintf(stdout, "reset idempotency store: %s\n", path)
	return 0
}
