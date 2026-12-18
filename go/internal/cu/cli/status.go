package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/service"
)

func discoverEndpoint(stateDir string) (string, error) {
	if raw := strings.TrimSpace(os.Getenv("DESK_CU_ENDPOINT")); raw != "" {
		return service.ValidateBaseURL(raw)
	}
	endpoint, err := service.ReadEndpoint(cudirs.EndpointPath(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("no endpoint file at %s; start desk-cu serve first", cudirs.EndpointPath(stateDir))
		}
		return "", err
	}
	return endpoint.BaseURL, nil
}

func localHTTPClient() *http.Client {
	return adapterHTTPClient(probeTimeout())
}

func health(baseURL string) (map[string]any, error) {
	request, err := http.NewRequest(http.MethodGet, baseURL+"/cu/v1/health", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Desk-CU-Contract", "1")
	response, err := localHTTPClient().Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	var payload map[string]any
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("health response is not JSON: %w", err)
	}
	if ok, _ := payload["ok"].(bool); !ok {
		return nil, fmt.Errorf("health check failed")
	}
	return payload, nil
}

func runStatus(args []string, stdout, stderr io.Writer) int {
	set := flag.NewFlagSet("desk-cu status", flag.ContinueOnError)
	var flags commonFlags
	addCommonFlags(set, &flags)
	jsonOutput := set.Bool("json", false, "print JSON")
	if ok, code := parseFlagSet(set, args, stderr); !ok {
		return code
	}
	if set.NArg() > 0 {
		writeCLIError(stdout, "INVALID_ARGS", "status accepts no positional arguments", map[string]any{}, *jsonOutput)
		return 2
	}
	stateDir, configDir, err := resolveDirs(flags)
	if err != nil {
		writeCLIError(stdout, "E_CU_CLI_REFUSED", err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}
	baseURL, err := discoverEndpoint(stateDir)
	if err != nil {
		writeCLIError(stdout, "E_CU_CLI_REFUSED",
			"Desk CU service unreachable; status is unknown: "+err.Error(),
			map[string]any{"endpoint": baseURL}, *jsonOutput)
		return 1
	}
	healthPayload, err := health(baseURL)
	if err != nil {
		writeCLIError(stdout, "E_CU_CLI_REFUSED",
			fmt.Sprintf("Desk CU service unreachable at %s; status is unknown: %v", baseURL, err),
			map[string]any{"endpoint": baseURL}, *jsonOutput)
		return 1
	}

	store := auth.Open(cudirs.AuthPath(configDir), time.Now)
	tokens, tokenErr := store.List()
	if tokenErr != nil {
		writeCLIError(stdout, "E_CU_CLI_REFUSED",
			"the local auth store is unreadable: "+tokenErr.Error(), map[string]any{}, *jsonOutput)
		return 1
	}
	active := 0
	boundAt := ""
	for _, token := range tokens {
		if token.Active() {
			active++
			if boundAt == "" {
				boundAt = formatTime(token.CreatedAt)
			}
		}
	}
	status := "unpaired"
	if active > 0 {
		status = "bound"
	} else if len(tokens) > 0 {
		status = "revoked"
	}

	stopped, _ := healthPayload["stopped"].(bool)
	control := service.ReadControl(cudirs.ControlPath(stateDir))
	serverVersion, _ := healthPayload["server_version"].(string)
	if serverVersion == "" {
		serverVersion = DefaultVersion
	}
	contract := "1"
	if value := intField(healthPayload["contract_version"]); value > 0 {
		contract = strconv.Itoa(value)
	}
	// /meta is authenticated; when a token is available it is the authoritative
	// version/profile fact. Without one the health document still answers.
	if token, err := loadToken(); err == nil && token != "" {
		cfg := adapterConfig{baseURL: baseURL, token: token, timeout: probeTimeout()}
		if response, err := cfg.do(http.MethodGet, "/cu/v1/meta", nil, probeTimeout()); err == nil &&
			response.Status == http.StatusOK {
			if meta, err := decodeJSONObject(response.Body); err == nil {
				if value := stringFieldValue(meta["server_version"]); value != "" {
					serverVersion = value
				}
				if value := intField(meta["contract_version"]); value > 0 {
					contract = strconv.Itoa(value)
				}
			}
		}
	}

	document := map[string]any{
		"binding": map[string]any{
			"bound":      active > 0,
			"status":     status,
			"profile_id": service.ProfileBinding,
			"endpoint":   baseURL,
			"bound_at":   boundAt,
		},
		"tcc": map[string]any{
			"platform": runtime.GOOS,
			"items": []map[string]any{
				{"id": "screen_capture", "state": "unknown"},
				{"id": "uia", "state": "unknown"},
				{"id": "input_injection", "state": "unknown"},
			},
			"blocking_missing": []string{},
			"unproven":         true,
		},
		"stopped": map[string]any{
			"stopped":        stopped,
			"epoch":          control.Epoch,
			"residuals":      0,
			"active_intents": []string{},
		},
		"version": map[string]any{
			"package":  serverVersion,
			"protocol": service.ProtocolVersion,
			"contract": contract,
		},
		"ts": float64(time.Now().UnixNano()) / 1e9,
	}
	if *jsonOutput {
		writeJSONOutput(stdout, document)
		return 0
	}
	fmt.Fprintf(stdout, "endpoint: %s\n", baseURL)
	fmt.Fprintf(stdout, "binding:  %s\n", status)
	fmt.Fprintf(stdout, "stopped:  %t (epoch %d)\n", stopped, control.Epoch)
	fmt.Fprintf(stdout, "version:  %s (%s, contract %s)\n", serverVersion, service.ProtocolVersion, contract)
	fmt.Fprintf(stdout, "tcc:      unknown (not probed in this slice)\n")
	return 0
}

func runStopResume(args []string, stop bool, stdout, stderr io.Writer) int {
	name := "desk-cu resume"
	if stop {
		name = "desk-cu stop"
	}
	set := flag.NewFlagSet(name, flag.ContinueOnError)
	var flags commonFlags
	addCommonFlags(set, &flags)
	jsonOutput := set.Bool("json", true, "print JSON")
	if ok, code := parseFlagSet(set, args, stderr); !ok {
		return code
	}
	stateDir, _, err := resolveDirs(flags)
	if err != nil {
		writeCLIError(stdout, "E_CU_CLI_REFUSED", err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}
	baseURL, err := discoverEndpoint(stateDir)
	if err != nil {
		writeCLIError(stdout, "E_CU_CLI_REFUSED", "Desk CU service unreachable: "+err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}
	if _, err := health(baseURL); err != nil {
		writeCLIError(stdout, "E_CU_CLI_REFUSED",
			fmt.Sprintf("Desk CU service unreachable at %s: %v", baseURL, err), map[string]any{}, *jsonOutput)
		return 1
	}

	controlPath := cudirs.ControlPath(stateDir)
	var control service.Control
	if stop {
		control, err = service.RequestStop(controlPath)
	} else {
		control, err = service.RequestResume(controlPath)
	}
	if err != nil {
		writeCLIError(stdout, "E_CU_CLI_REFUSED", "could not update the local stop gate: "+err.Error(), map[string]any{}, *jsonOutput)
		return 1
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if payload, err := health(baseURL); err == nil {
			if observed, _ := payload["stopped"].(bool); observed == control.Stopped {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}

	writeJSONOutput(stdout, map[string]any{
		"ok":      true,
		"stopped": control.Stopped,
		"epoch":   control.Epoch,
	})
	return 0
}

// verifyLocalURL is used by tests and guards accidental non-loopback use.
func verifyLocalURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost" && parsed.Hostname() != "::1" {
		return fmt.Errorf("not loopback")
	}
	return nil
}
