package cli

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/service"
)

func runGrant(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return writeGrantError(stdout, "grant requires one resource: show, requests or apps")
	}
	resource := strings.TrimSpace(args[0])
	switch resource {
	case "show", "requests", "apps":
	default:
		return writeGrantError(stdout, fmt.Sprintf("unknown grant resource %q", resource))
	}
	set := flag.NewFlagSet("desk-cu grant "+resource, flag.ContinueOnError)
	var flags commonFlags
	addCommonFlags(set, &flags)
	_ = set.Bool("json", true, "print JSON")
	if ok, code := parseFlagSet(set, orderFlags(args[1:], map[string]bool{
		"state-dir": true, "config-dir": true,
	}), stderr); !ok {
		return code
	}
	if set.NArg() > 0 {
		return writeGrantError(stdout, "grant accepts no positional arguments")
	}
	stateDir, configDir, err := resolveDirs(flags)
	if err != nil {
		return writeGrantRefused(stdout, err.Error())
	}

	store := auth.Open(cudirs.AuthPath(configDir), time.Now)
	tokens, err := store.List()
	if err != nil {
		return writeGrantRefused(stdout, "the local binding store is unreadable: "+err.Error())
	}
	active := 0
	for _, token := range tokens {
		if token.Active() {
			active++
		}
	}
	bound := active > 0

	// Contract §11.6: an unpaired machine returns empty sets, not a bridge
	// failure, and does not require the service to be running.
	if !bound {
		switch resource {
		case "show":
			writeJSONOutput(stdout, map[string]any{"bindings": []any{}})
		case "requests":
			writeJSONOutput(stdout, map[string]any{"requests": []any{}})
		default:
			writeJSONOutput(stdout, map[string]any{"platform": runtime.GOOS, "apps": []any{}, "windows": []any{}})
		}
		return 0
	}

	baseURL, err := discoverEndpoint(stateDir)
	if err != nil {
		return writeGrantRefused(stdout, "Desk CU service unreachable; grant facts are unknown: "+err.Error())
	}
	if _, err := health(baseURL); err != nil {
		return writeGrantRefused(stdout,
			fmt.Sprintf("Desk CU service unreachable at %s; grant facts are unknown: %v", baseURL, err))
	}

	switch resource {
	case "show":
		bindings := []map[string]any{{
			"profile_id":   service.ProfileBinding,
			"profile_name": "Desk CU",
			"base_url":     baseURL,
			"app_scope":    nil,
			"list_view": map[string]any{
				"granted":    false,
				"entries":    nil,
				"updated_at": "",
				"cause":      "",
			},
			"pending_requests": 0,
		}}
		writeJSONOutput(stdout, map[string]any{"bindings": bindings})
		return 0
	case "requests":
		// Desk v1 has no approval/request ledger; an empty set is the fact.
		writeJSONOutput(stdout, map[string]any{"requests": []any{}})
		return 0
	default: // apps
		document, failure := readProfileDocument(baseURL)
		if failure != "" {
			return writeGrantRefused(stdout, failure)
		}
		apps := profileAppEntries(document)
		writeJSONOutput(stdout, map[string]any{
			"platform": runtime.GOOS,
			"apps":     apps,
			"windows":  []any{},
		})
		return 0
	}
}

func writeGrantError(stdout io.Writer, message string) int {
	writeJSONOutput(stdout, map[string]any{
		"ok":      false,
		"code":    "INVALID_ARGS",
		"message": message,
		"detail":  map[string]any{},
	})
	return 2
}

func writeGrantRefused(stdout io.Writer, message string) int {
	writeJSONOutput(stdout, map[string]any{
		"ok":      false,
		"code":    "E_CU_CLI_REFUSED",
		"message": message,
		"detail":  map[string]any{},
	})
	return 1
}

func readProfileDocument(baseURL string) (map[string]any, string) {
	token, tokenErr := loadToken()
	if tokenErr != nil {
		return nil, "the local CU token is not usable: " + tokenErr.Error()
	}
	if token == "" {
		return nil, "the local binding needs a DESK_CU_TOKEN_FILE or DESK_CU_TOKEN to read the Profile registry"
	}
	cfg := adapterConfig{baseURL: baseURL, token: token, timeout: probeTimeout()}
	response, err := cfg.do(http.MethodGet, "/cu/v1/profiles", nil, probeTimeout())
	if err != nil {
		return nil, "could not read the Profile registry: " + err.Error()
	}
	if response.Status != http.StatusOK {
		return nil, fmt.Sprintf("the Profile registry refused the read with HTTP %d", response.Status)
	}
	payload, err := decodeJSONObject(response.Body)
	if err != nil {
		return nil, "the Profile registry returned a non-JSON response: " + err.Error()
	}
	document, _ := payload["document"].(map[string]any)
	if document == nil {
		return nil, "the Profile registry response has no document"
	}
	return document, ""
}

func profileAppEntries(document map[string]any) []map[string]any {
	apps := []map[string]any{}
	rawApps, _ := document["apps"].([]any)
	for _, item := range rawApps {
		app, ok := item.(map[string]any)
		if !ok {
			continue
		}
		display := stringFieldValue(app["id"])
		match, _ := app["match"].(map[string]any)
		locators := make([]string, 0, 4)
		seen := map[string]bool{}
		for _, key := range []string{"exe", "process"} {
			values, _ := match[key].([]any)
			for _, value := range values {
				name := stringFieldValue(value)
				if name == "" {
					continue
				}
				locator := "exe:" + name
				if seen[locator] {
					continue
				}
				seen[locator] = true
				locators = append(locators, locator)
			}
		}
		if len(locators) == 0 {
			locator := "profile:" + display
			apps = append(apps, map[string]any{
				"source":  "profile",
				"kind":    "profile",
				"locator": locator,
				"display": display,
			})
			continue
		}
		for _, locator := range locators {
			apps = append(apps, map[string]any{
				"source":  "profile",
				"kind":    "exe",
				"locator": locator,
				"display": display,
			})
		}
	}
	return apps
}
