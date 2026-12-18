package service

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/secure"
)

// Endpoint is the discovery document written while the service runs.
type Endpoint struct {
	ContractVersion int    `json:"contract_version"`
	BaseURL         string `json:"base_url"`
	PID             int    `json:"pid"`
	StartedAt       string `json:"started_at"`
}

// ValidateBaseURL enforces the contract's local-only discovery rules. It
// returns the normalized URL or an error; callers must fail closed before
// reading a token or sending any request.
func ValidateBaseURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid endpoint URL: %w", err)
	}
	if parsed.Scheme != "http" {
		return "", fmt.Errorf("endpoint must use http, got %q", parsed.Scheme)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("endpoint must not contain userinfo")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("endpoint must not contain a query or fragment")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", fmt.Errorf("endpoint must be the root path")
	}
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if port == "" {
		return "", fmt.Errorf("endpoint must include an explicit port")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return "", fmt.Errorf("endpoint port is invalid")
	}
	switch host {
	case "127.0.0.1", "::1":
	case "localhost":
		addresses, err := net.LookupHost("localhost")
		if err != nil {
			return "", fmt.Errorf("cannot resolve localhost: %w", err)
		}
		// Pin the normalized endpoint to the loopback address that was just
		// checked, so a later DNS change cannot redirect the bearer request
		// (TOCTOU between validation and dial).
		pinned := ""
		for _, address := range addresses {
			ip := net.ParseIP(address)
			if ip == nil || !ip.IsLoopback() {
				return "", fmt.Errorf("localhost resolves to a non-loopback address %s", address)
			}
			if pinned == "" || (ip.To4() != nil && net.ParseIP(pinned).To4() == nil) {
				pinned = ip.String()
			}
		}
		if pinned == "" {
			return "", fmt.Errorf("localhost did not resolve to a loopback address")
		}
		host = pinned
	default:
		return "", fmt.Errorf("endpoint host %q is not loopback", host)
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// WriteEndpoint writes endpoint.json atomically with user-only permissions.
func WriteEndpoint(path, baseURL string, pid int, startedAt time.Time) error {
	endpoint := Endpoint{
		ContractVersion: ContractVersion,
		BaseURL:         baseURL,
		PID:             pid,
		StartedAt:       startedAt.UTC().Format(time.RFC3339),
	}
	encoded, err := json.MarshalIndent(endpoint, "", "  ")
	if err != nil {
		return err
	}
	return secure.WriteFileAtomic(path, append(encoded, '\n'))
}

// ReadEndpoint reads and validates endpoint.json.
func ReadEndpoint(path string) (Endpoint, error) {
	raw, exists, err := secure.ReadFile(path)
	if err != nil {
		return Endpoint{}, err
	}
	if !exists {
		return Endpoint{}, os.ErrNotExist
	}
	var endpoint Endpoint
	if err := json.Unmarshal(raw, &endpoint); err != nil {
		return Endpoint{}, fmt.Errorf("endpoint file is not valid JSON: %w", err)
	}
	if endpoint.ContractVersion != ContractVersion {
		return Endpoint{}, fmt.Errorf("endpoint contract version %d unsupported", endpoint.ContractVersion)
	}
	normalized, err := ValidateBaseURL(endpoint.BaseURL)
	if err != nil {
		return Endpoint{}, err
	}
	endpoint.BaseURL = normalized
	if endpoint.PID <= 0 {
		return Endpoint{}, fmt.Errorf("endpoint pid is invalid")
	}
	return endpoint, nil
}

// RemoveEndpointIfOwned deletes endpoint.json only when it still describes this
// process, so a restarted service is never hidden by an old shutdown.
func RemoveEndpointIfOwned(path string, pid int, startedAt time.Time) {
	raw, exists, err := secure.ReadFile(path)
	if err != nil || !exists {
		return
	}
	var endpoint Endpoint
	if err := json.Unmarshal(raw, &endpoint); err != nil {
		return
	}
	if endpoint.PID != pid {
		return
	}
	if startedAt.Unix() != 0 && endpoint.StartedAt != "" {
		parsed, err := time.Parse(time.RFC3339, endpoint.StartedAt)
		if err == nil && !parsed.Equal(startedAt.UTC().Truncate(time.Second)) {
			return
		}
	}
	_ = os.Remove(path)
}

// Control is the local-only stop/resume gate. It has no HTTP surface.
type Control struct {
	SchemaVersion int    `json:"schemaVersion"`
	Stopped       bool   `json:"stopped"`
	Epoch         int    `json:"epoch"`
	ResumeEpoch   int    `json:"resumeEpoch,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
	PID           int    `json:"pid,omitempty"`
}

// ReadControl returns the gate. A corrupt file fails closed (stopped).
func ReadControl(path string) Control {
	raw, exists, err := secure.ReadFile(path)
	if err != nil || !exists {
		return Control{SchemaVersion: 1}
	}
	var control Control
	if err := json.Unmarshal(raw, &control); err != nil {
		return Control{SchemaVersion: 1, Stopped: true}
	}
	if control.SchemaVersion != 1 {
		return Control{SchemaVersion: 1, Stopped: true}
	}
	if control.Epoch < 0 {
		control.Epoch = 0
	}
	if control.ResumeEpoch < 0 {
		control.ResumeEpoch = 0
	}
	return control
}

// WriteControl persists the gate atomically.
func WriteControl(path string, control Control) error {
	return secure.WithLock(path, func() error {
		return writeControlLocked(path, control)
	})
}

func writeControlLocked(path string, control Control) error {
	control.SchemaVersion = 1
	control.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	control.PID = os.Getpid()
	encoded, err := json.MarshalIndent(control, "", "  ")
	if err != nil {
		return err
	}
	return secure.WriteFileAtomic(path, append(encoded, '\n'))
}

func mutateControl(path string, apply func(*Control)) (Control, error) {
	var result Control
	err := secure.WithLock(path, func() error {
		control := ReadControl(path)
		apply(&control)
		if err := writeControlLocked(path, control); err != nil {
			return err
		}
		result = control
		return nil
	})
	if err != nil {
		return Control{}, err
	}
	return result, nil
}

// RequestStop raises the gate and increments the epoch.
func RequestStop(path string) (Control, error) {
	return mutateControl(path, func(control *Control) {
		control.Stopped = true
		control.Epoch++
	})
}

// RequestResume clears the gate without replaying anything. The resume epoch is
// monotonic so a running service can distinguish a new local resume from the
// state it already applied (and clear the user-takeover latch).
func RequestResume(path string) (Control, error) {
	return mutateControl(path, func(control *Control) {
		control.Stopped = false
		control.ResumeEpoch++
	})
}
