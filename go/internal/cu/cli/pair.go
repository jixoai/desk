package cli

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cudirs"
)

func runPair(args []string, stdout, stderr io.Writer) int {
	set := flag.NewFlagSet("desk-cu pair", flag.ContinueOnError)
	var flags commonFlags
	addCommonFlags(set, &flags)
	forClient := set.String("for", "keel", "client name the pairing code is intended for")
	scopesRaw := set.String("scopes", strings.Join(auth.AllScopes, ","), "comma-separated scopes")
	ttl := set.Int("ttl", 600, "pairing code lifetime in seconds")
	jsonOutput := set.Bool("json", false, "print JSON")
	if ok, code := parseFlagSet(set, args, stderr); !ok {
		return code
	}
	_, configDir, err := resolveDirs(flags)
	if err != nil {
		writeCLIError(stdout, "E_CU_AUTH", err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}
	scopes, err := parseScopes(*scopesRaw)
	if err != nil {
		writeCLIError(stdout, "E_CU_AUTH", err.Error(), map[string]any{}, *jsonOutput)
		return 2
	}
	normalized, err := auth.NormalizeScopes(scopes)
	if err != nil {
		writeCLIError(stdout, "E_CU_AUTH", err.Error(), map[string]any{}, *jsonOutput)
		return 2
	}
	if *ttl <= 0 || *ttl > 600 {
		writeCLIError(stdout, "E_CU_AUTH", "ttl must be between 1 and 600 seconds", map[string]any{}, *jsonOutput)
		return 2
	}

	store := auth.Open(cudirs.AuthPath(configDir), time.Now)
	code, expires, err := store.CreatePairing(*forClient, normalized, time.Duration(*ttl)*time.Second)
	if err != nil {
		writeCLIError(stdout, "E_CU_AUTH", err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}
	if *jsonOutput {
		writeJSONOutput(stdout, map[string]any{
			"ok":          true,
			"code":        code,
			"expires_at":  formatTime(expires),
			"scopes":      normalized,
			"ttl_seconds": *ttl,
			"for":         *forClient,
		})
		return 0
	}
	fmt.Fprintf(stdout, "pairing code: %s\n", code)
	fmt.Fprintf(stdout, "expires at:   %s\n", formatTime(expires))
	fmt.Fprintf(stdout, "scopes:       %s\n", strings.Join(normalized, ", "))
	fmt.Fprintf(stdout, "single use; claim with POST /cu/v1/pair/claim\n")
	return 0
}
