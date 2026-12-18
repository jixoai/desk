package service

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// apiError is the frozen error envelope.
type apiError struct {
	Status     int
	Code       string
	Message    string
	Retryable  bool
	Details    map[string]any
	RetryAfter time.Duration
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func newAPIError(status int, code, message string) *apiError {
	return &apiError{Status: status, Code: code, Message: message, Details: map[string]any{}}
}

func invalidArgument(message string) *apiError {
	return newAPIError(http.StatusBadRequest, "invalid_argument", message)
}

func unauthenticated() *apiError {
	return newAPIError(http.StatusUnauthorized, "unauthenticated", "a valid local CU bearer token is required")
}

func permissionDenied(scope string) *apiError {
	failure := newAPIError(http.StatusForbidden, "permission_denied", "the token does not grant the required scope")
	if scope != "" {
		failure.Details["required_scope"] = scope
	}
	return failure
}

func storeUnavailable() *apiError {
	return newAPIError(http.StatusServiceUnavailable, "idempotency_store_unavailable",
		"the idempotency store is unreadable; run desk-cu idempotency reset on this machine")
}

func internalError(message string) *apiError {
	return newAPIError(http.StatusInternalServerError, "internal", message)
}

func targetNotFound(message string) *apiError {
	return newAPIError(http.StatusNotFound, "target_not_found", message)
}

func staleSnapshot(reason string) *apiError {
	failure := newAPIError(http.StatusGone, "stale_snapshot", "the snapshot is expired or no longer matches the target; observe again")
	failure.Details["reason"] = reason
	return failure
}

func backendUnavailable(provider string, message string, cause error) *apiError {
	failure := newAPIError(http.StatusServiceUnavailable, "backend_unavailable", message)
	failure.Retryable = true
	failure.Details["provider"] = provider
	if cause != nil {
		failure.Details["reason"] = cause.Error()
	}
	return failure
}

func captureFailure(err error) *apiError {
	return backendUnavailable("pixel", "screen capture failed", err)
}

func inputDeniedOwnership(owner string) *apiError {
	failure := newAPIError(http.StatusConflict, "input_denied", "input ownership is held by another actor")
	failure.Details["ownership"] = owner
	return failure
}

func inputDeniedForeground(message string) *apiError {
	failure := newAPIError(http.StatusConflict, "input_denied", message)
	failure.Details["reason"] = "foreground_required"
	return failure
}

func stoppedError() *apiError {
	failure := newAPIError(http.StatusConflict, "stopped", "the local user has stopped AI control")
	failure.Details["reason"] = "stop_gate"
	return failure
}

func userTakeoverError() *apiError {
	failure := newAPIError(http.StatusConflict, "user_takeover", "the local user has taken over input")
	failure.Details["reason"] = "user_input"
	return failure
}

func unsupportedCapability(message string, provider string) *apiError {
	failure := newAPIError(http.StatusBadRequest, "unsupported_capability", message)
	if provider != "" {
		failure.Details["provider"] = provider
	}
	return failure
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, `{"ok":false,"error":{"code":"internal","message":"encode response"}}`, http.StatusInternalServerError)
		return
	}
	writeRawJSON(w, status, body)
}

func writeRawJSON(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeAPIError(w http.ResponseWriter, requestID string, failure *apiError) {
	details := failure.Details
	if details == nil {
		details = map[string]any{}
	}
	payload := map[string]any{
		"ok":         false,
		"request_id": requestID,
		"error": map[string]any{
			"code":      failure.Code,
			"message":   failure.Message,
			"retryable": failure.Retryable,
			"details":   details,
		},
	}
	if failure.Code == "idempotency_in_progress" {
		w.Header().Set("Retry-After", "1")
	} else if failure.RetryAfter > 0 {
		seconds := int(failure.RetryAfter.Round(time.Second) / time.Second)
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
	}
	writeJSON(w, failure.Status, payload)
}

// decodedBody carries the raw top-level fields so the idempotency hash can be
// computed over the original JSON values.
type decodedBody struct {
	Fields map[string]json.RawMessage
}

const maxBodyBytes = 1 << 20

func decodeBody(w http.ResponseWriter, r *http.Request, allowed []string) (*decodedBody, *apiError) {
	reader := http.MaxBytesReader(w, r.Body, maxBodyBytes)
	decoder := json.NewDecoder(reader)
	decoder.UseNumber()

	var fields map[string]json.RawMessage
	if err := decoder.Decode(&fields); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, newAPIError(http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 1 MiB")
		}
		return nil, invalidArgument("request body must be a JSON object")
	}
	if fields == nil {
		return nil, invalidArgument("request body must be a JSON object")
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return nil, invalidArgument("request body must contain exactly one JSON object")
	} else if !errors.Is(err, io.EOF) {
		return nil, invalidArgument("request body must contain exactly one JSON object")
	}

	known := map[string]bool{}
	for _, key := range allowed {
		known[key] = true
	}
	unknown := make([]string, 0)
	for key := range fields {
		if !known[key] {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, invalidArgument("unknown top-level field(s): " + strings.Join(unknown, ", "))
	}
	return &decodedBody{Fields: fields}, nil
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func newUUID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(raw[0:4]),
		hex.EncodeToString(raw[4:6]),
		hex.EncodeToString(raw[6:8]),
		hex.EncodeToString(raw[8:10]),
		hex.EncodeToString(raw[10:16]),
	)
}

// requestID reads an optional request_id and validates UUID form.
func requestID(fields map[string]json.RawMessage, required bool) (string, *apiError) {
	raw, exists := fields["request_id"]
	if !exists {
		if required {
			return "", invalidArgument("request_id is required for this request")
		}
		return newUUID(), nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !uuidPattern.MatchString(value) {
		return "", invalidArgument("request_id must be a UUID")
	}
	return strings.ToLower(value), nil
}

func stringField(fields map[string]json.RawMessage, key string, required bool) (string, *apiError) {
	raw, exists := fields[key]
	if !exists {
		if required {
			return "", invalidArgument(key + " is required")
		}
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", invalidArgument(key + " must be a string")
	}
	return value, nil
}

func intField(fields map[string]json.RawMessage, key string, required bool, minimum int) (int, bool, *apiError) {
	raw, exists := fields[key]
	if !exists {
		if required {
			return 0, false, invalidArgument(key + " is required")
		}
		return 0, false, nil
	}
	value, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || value < minimum {
		return 0, false, invalidArgument(fmt.Sprintf("%s must be an integer >= %d", key, minimum))
	}
	return value, true, nil
}

func objectField(fields map[string]json.RawMessage, key string) (json.RawMessage, *apiError) {
	raw, exists := fields[key]
	if !exists {
		return nil, invalidArgument(key + " is required")
	}
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, invalidArgument(key + " must be an object")
	}
	return raw, nil
}
