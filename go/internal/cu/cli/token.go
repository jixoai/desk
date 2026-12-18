package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/idempotency"
)

func resetTokenCache(stateDir, tokenID string) {
	path := cudirs.IdempotencyPath(stateDir)
	if _, err := os.Stat(path); err != nil {
		return
	}
	// Reset only this token's entries. Opening the store would run crash
	// recovery and rewrite every other token's in-flight markers.
	_ = idempotency.ResetTokenFile(path, tokenID)
}

func sanitizedToken(token auth.Token) map[string]any {
	value := map[string]any{
		"id":         token.ID,
		"client":     map[string]any{"name": token.Client.Name, "version": token.Client.Version},
		"scopes":     token.Scopes,
		"created_at": formatTime(token.CreatedAt),
	}
	if token.LastUsedAt != nil {
		value["last_used_at"] = formatTime(*token.LastUsedAt)
	}
	if token.RevokedAt != nil {
		value["revoked_at"] = formatTime(*token.RevokedAt)
	}
	return value
}

func runToken(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: desk-cu token list|rotate [ID]|revoke ID")
		return 2
	}
	subcommand := args[0]
	rest := args[1:]

	set := flag.NewFlagSet("desk-cu token "+subcommand, flag.ContinueOnError)
	var flags commonFlags
	addCommonFlags(set, &flags)
	jsonOutput := set.Bool("json", false, "print JSON")
	if ok, code := parseFlagSet(set, orderFlags(rest, map[string]bool{"state-dir": true, "config-dir": true}), stderr); !ok {
		return code
	}
	stateDir, configDir, err := resolveDirs(flags)
	if err != nil {
		writeCLIError(stdout, "E_CU_AUTH", err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}
	store := auth.Open(cudirs.AuthPath(configDir), time.Now)

	switch subcommand {
	case "list":
		tokens, err := store.List()
		if err != nil {
			writeCLIError(stdout, "E_CU_AUTH", err.Error(), map[string]any{}, *jsonOutput)
			return 1
		}
		values := make([]map[string]any, 0, len(tokens))
		for _, token := range tokens {
			values = append(values, sanitizedToken(token))
		}
		if *jsonOutput {
			writeJSONOutput(stdout, map[string]any{"ok": true, "tokens": values})
			return 0
		}
		if len(values) == 0 {
			fmt.Fprintln(stdout, "no tokens")
			return 0
		}
		for _, value := range values {
			fmt.Fprintf(stdout, "%s  %s/%s  %s  %s\n", value["id"], value["client"].(map[string]any)["name"],
				value["client"].(map[string]any)["version"], strings.Join(value["scopes"].([]string), ","), value["created_at"])
		}
		return 0
	case "rotate":
		id := strings.TrimSpace(set.Arg(0))
		if id == "" {
			tokens, err := store.List()
			if err != nil {
				writeCLIError(stdout, "E_CU_AUTH", err.Error(), map[string]any{}, *jsonOutput)
				return 1
			}
			active := make([]string, 0)
			for _, token := range tokens {
				if token.Active() {
					active = append(active, token.ID)
				}
			}
			if len(active) != 1 {
				writeCLIError(stdout, "E_CU_AUTH", "specify a token id (more than one or no active token)", map[string]any{}, *jsonOutput)
				return 2
			}
			id = active[0]
		}
		secret, rotated, err := store.Rotate(id)
		if err != nil {
			writeCLIError(stdout, "E_CU_AUTH", err.Error(), map[string]any{}, *jsonOutput)
			return 1
		}
		resetTokenCache(stateDir, id)
		payload := sanitizedToken(rotated)
		payload["secret"] = secret
		if *jsonOutput {
			writeJSONOutput(stdout, map[string]any{"ok": true, "token": payload})
			return 0
		}
		fmt.Fprintf(stdout, "rotated %s -> %s\n", id, rotated.ID)
		fmt.Fprintf(stdout, "secret (shown once): %s\n", secret)
		return 0
	case "revoke":
		id := strings.TrimSpace(set.Arg(0))
		if id == "" {
			writeCLIError(stdout, "E_CU_AUTH", "token id is required", map[string]any{}, *jsonOutput)
			return 2
		}
		token, err := store.Revoke(id)
		if err != nil {
			writeCLIError(stdout, "E_CU_AUTH", err.Error(), map[string]any{}, *jsonOutput)
			return 1
		}
		resetTokenCache(stateDir, id)
		if *jsonOutput {
			writeJSONOutput(stdout, map[string]any{"ok": true, "revoked": true, "token": sanitizedToken(token)})
			return 0
		}
		fmt.Fprintf(stdout, "revoked %s\n", token.ID)
		return 0
	default:
		fmt.Fprintf(stderr, "desk-cu: unknown token command %q\n", subcommand)
		return 2
	}
}
