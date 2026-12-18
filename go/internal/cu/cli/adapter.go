package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
	"github.com/jixoai/desk/go/internal/cu/service"
)

// The computer-adapter/0.1 CLI adapter is deliberately self-contained: Keel
// spawns one process per command, so endpoint discovery, task identity and
// idempotency identity all have to be resolved here, before any Desk call.

const (
	adapterProtocol = "computer-adapter/0.1"
	adapterContract = "1"

	defaultRequestTimeout = 60 * time.Second
	defaultProbeTimeout   = 5 * time.Second
	maxAdapterBodyBytes   = 8 << 20
	maxStdinBytes         = 1 << 20
	maxTextBytes          = 64 << 10
)

var adapterUUIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// A token file is the raw Bearer secret, optionally followed by a newline. It
// is never JSON and never a token-store document.
const maxTokenFileBytes = 4096

const actionRequestNamespace = "https://desk.fde2e.local/cu/act/"

// RFC 4122 URL namespace.
var uuidNamespaceURL = [16]byte{
	0x6b, 0xa7, 0xb8, 0x11, 0x9d, 0xad, 0x11, 0xd1,
	0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8,
}

type adapterConfig struct {
	baseURL  string
	token    string
	stateDir string
	timeout  time.Duration
}

func requestTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("DESK_CU_REQUEST_TIMEOUT_MS"))
	if raw == "" {
		return defaultRequestTimeout
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return defaultRequestTimeout
	}
	return time.Duration(value) * time.Millisecond
}

// probeTimeout keeps status/grant from outliving the sidecar's own timeout when
// the local service accepts a connection but never answers.
func probeTimeout() time.Duration {
	timeout := requestTimeout()
	if timeout > defaultProbeTimeout {
		return defaultProbeTimeout
	}
	return timeout
}

func actionTimeout(command map[string]json.RawMessage) time.Duration {
	timeoutMS := 15000
	if raw, exists := command["timeout_ms"]; exists && string(raw) != "null" {
		var value int
		if err := json.Unmarshal(raw, &value); err == nil && value > 0 {
			timeoutMS = value
		}
	}
	needed := time.Duration(timeoutMS+5000) * time.Millisecond
	configured := requestTimeout()
	if needed > configured {
		return needed
	}
	return configured
}

// resolveEndpoint applies the loopback-only discovery rules before any token
// is read or any bearer header is sent.
func resolveEndpoint(stateDir string) (string, error) {
	if raw := strings.TrimSpace(os.Getenv("DESK_CU_ENDPOINT")); raw != "" {
		return service.ValidateBaseURL(raw)
	}
	if strings.TrimSpace(stateDir) == "" {
		resolved, err := cudirs.StateDir()
		if err != nil {
			return "", fmt.Errorf("resolve the desk state directory: %w", err)
		}
		stateDir = resolved
	}
	endpoint, err := service.ReadEndpoint(cudirs.EndpointPath(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("no endpoint file at %s; start desk-cu serve first", cudirs.EndpointPath(stateDir))
		}
		return "", err
	}
	// ReadEndpoint already validates, but keep the explicit normalization so a
	// future caller cannot slip a raw base URL past this point.
	return service.ValidateBaseURL(endpoint.BaseURL)
}

type tokenFileError struct{ message string }

func (e *tokenFileError) Error() string { return e.message }

// loadToken reads a raw Bearer secret. DESK_CU_TOKEN_FILE is the recommended
// form; DESK_CU_TOKEN is the test-only escape hatch. A JSON document in the
// token file is a configuration error, not a secret.
func loadToken() (string, error) {
	var token string
	fromFile := false
	if path := strings.TrimSpace(os.Getenv("DESK_CU_TOKEN_FILE")); path != "" {
		fromFile = true
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", &tokenFileError{message: "DESK_CU_TOKEN_FILE is unreadable: " + err.Error()}
		}
		if len(raw) > maxTokenFileBytes {
			return "", &tokenFileError{message: "DESK_CU_TOKEN_FILE is larger than a Bearer secret"}
		}
		token = strings.TrimSpace(string(raw))
	} else {
		token = strings.TrimSpace(os.Getenv("DESK_CU_TOKEN"))
	}
	if token == "" {
		if fromFile {
			return "", &tokenFileError{message: "DESK_CU_TOKEN_FILE is empty; write the raw Bearer secret"}
		}
		return "", nil
	}
	if err := validateRawToken(token); err != nil {
		return "", &tokenFileError{message: err.Error()}
	}
	return token, nil
}

func validateRawToken(token string) error {
	if len(token) < 8 || len(token) > 512 {
		return errors.New("the CU token must be 8..512 characters")
	}
	if strings.HasPrefix(token, "{") || strings.HasPrefix(token, "[") {
		return errors.New("the CU token file must contain the raw Bearer secret, not JSON")
	}
	for _, char := range token {
		switch {
		case char >= 'a' && char <= 'z':
		case char >= 'A' && char <= 'Z':
		case char >= '0' && char <= '9':
		case strings.ContainsRune("-._~+/=", char):
		default:
			return errors.New("the CU token has an unexpected character; DESK_CU_TOKEN_FILE must be a raw Bearer secret")
		}
	}
	return nil
}

func adapterHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// The contract forbids redirects for loopback CU endpoints.
			return http.ErrUseLastResponse
		},
	}
}

type adapterResponse struct {
	Status int
	Body   []byte
}

type adapterRequestError struct {
	// sent reports whether the request reached the wire. A false value means
	// the action was definitely not delivered.
	sent bool
	err  error
}

func (e *adapterRequestError) Error() string { return e.err.Error() }
func (e *adapterRequestError) Unwrap() error { return e.err }

func (c adapterConfig) do(method, path string, payload any, timeout time.Duration) (adapterResponse, error) {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return adapterResponse{}, &adapterRequestError{err: fmt.Errorf("encode request: %w", err)}
		}
		body = bytes.NewReader(encoded)
	}
	if timeout <= 0 {
		timeout = c.timeout
	}
	request, err := http.NewRequestWithContext(context.Background(), method, c.baseURL+path, body)
	if err != nil {
		return adapterResponse{}, &adapterRequestError{err: err}
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Desk-CU-Contract", adapterContract)
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := adapterHTTPClient(timeout).Do(request)
	if err != nil {
		return adapterResponse{}, &adapterRequestError{sent: requestWasSent(err), err: err}
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		// The request reached the wire; a redirect must not be followed, but an
		// act caller cannot prove no injection happened.
		return adapterResponse{}, &adapterRequestError{sent: true, err: fmt.Errorf(
			"Desk CU returned a redirect (%d); redirects are not supported", response.StatusCode)}
	}
	limited := io.LimitReader(response.Body, maxAdapterBodyBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return adapterResponse{}, &adapterRequestError{sent: true, err: err}
	}
	if len(raw) > maxAdapterBodyBytes {
		return adapterResponse{}, &adapterRequestError{sent: true,
			err: fmt.Errorf("Desk CU response exceeds %d bytes", maxAdapterBodyBytes)}
	}
	return adapterResponse{Status: response.StatusCode, Body: raw}, nil
}

func requestWasSent(err error) bool {
	var operation *net.OpError
	if errors.As(err, &operation) {
		return operation.Op != "dial"
	}
	// A deadline or context error can happen before or after writing; keep the
	// conservative answer so a retry never double-injects.
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	return false
}

func decodeJSONObject(raw []byte) (map[string]any, error) {
	var value map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return nil, errors.New("response contains more than one JSON value")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	if value == nil {
		return nil, errors.New("response is not a JSON object")
	}
	return value, nil
}

func readCommand(stdin io.Reader) (map[string]json.RawMessage, error) {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxStdinBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read stdin: %w", err)
	}
	if len(raw) > maxStdinBytes {
		return nil, fmt.Errorf("stdin exceeds %d bytes", maxStdinBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var fields map[string]json.RawMessage
	if err := decoder.Decode(&fields); err != nil {
		return nil, fmt.Errorf("stdin must contain one JSON command object: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return nil, errors.New("stdin must contain exactly one JSON command object")
	} else if !errors.Is(err, io.EOF) {
		return nil, errors.New("stdin must contain exactly one JSON command object")
	}
	if fields == nil {
		return nil, errors.New("stdin must contain a JSON object")
	}
	return fields, nil
}

func commandString(fields map[string]json.RawMessage, key string) (string, bool, error) {
	raw, exists := fields[key]
	if !exists || string(raw) == "null" {
		return "", false, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", true, fmt.Errorf("%s must be a string", key)
	}
	return value, true, nil
}

func commandObject(fields map[string]json.RawMessage, key string) (map[string]json.RawMessage, bool, error) {
	raw, exists := fields[key]
	if !exists || string(raw) == "null" {
		return nil, false, nil
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, true, fmt.Errorf("%s must be an object", key)
	}
	return value, true, nil
}

func commandNumber(fields map[string]json.RawMessage, key string) (float64, bool, error) {
	raw, exists := fields[key]
	if !exists || string(raw) == "null" {
		return 0, false, nil
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, true, fmt.Errorf("%s must be a finite number", key)
	}
	return value, true, nil
}

func commandStringSlice(fields map[string]json.RawMessage, key string) ([]string, bool, error) {
	raw, exists := fields[key]
	if !exists || string(raw) == "null" {
		return nil, false, nil
	}
	var value []string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, true, fmt.Errorf("%s must be an array of strings", key)
	}
	return value, true, nil
}

func resolveTaskID(fields map[string]json.RawMessage) (string, error) {
	value, exists, err := commandString(fields, "task_id")
	if err != nil {
		return "", err
	}
	value = strings.TrimSpace(value)
	if exists && value != "" {
		if len(value) > 128 {
			return "", errors.New("task_id must be 1..128 characters")
		}
		return value, nil
	}
	env := strings.TrimSpace(os.Getenv("DESK_CU_TASK_ID"))
	if env != "" {
		if len(env) > 128 {
			return "", errors.New("DESK_CU_TASK_ID must be 1..128 characters")
		}
		return env, nil
	}
	return "", nil
}

func resolveIdempotencyKey(fields map[string]json.RawMessage) (string, error) {
	value, exists, err := commandString(fields, "idempotency_key")
	if err != nil {
		return "", errors.New("idempotency_key_required: idempotency_key must be a string")
	}
	if !exists {
		return "", errors.New("idempotency_key_required: act commands must carry a stable idempotency_key")
	}
	value = strings.TrimSpace(value)
	length := len([]rune(value))
	if length < 8 || length > 128 {
		return "", errors.New("idempotency_key_required: idempotency_key must be 8..128 characters")
	}
	return value, nil
}

// requestIDFor derives the Desk request_id (also action_id) from the caller's
// stable idempotency key. UUIDv5 keeps a retry on the same key identical.
func requestIDFor(idempotencyKey string) string {
	digest := sha1.New()
	_, _ = digest.Write(uuidNamespaceURL[:])
	_, _ = digest.Write([]byte(actionRequestNamespace + idempotencyKey))
	sum := digest.Sum(nil)
	var value [16]byte
	copy(value[:], sum[:16])
	value[6] = (value[6] & 0x0f) | 0x50
	value[8] = (value[8] & 0x3f) | 0x80
	return formatUUID(value)
}

func formatUUID(value [16]byte) string {
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(value[0:4]),
		hex.EncodeToString(value[4:6]),
		hex.EncodeToString(value[6:8]),
		hex.EncodeToString(value[8:10]),
		hex.EncodeToString(value[10:16]),
	)
}

const crockfordBase32 = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var commandIDCounter uint64

// newCommandID returns an ULID-shaped command id: 48-bit millisecond timestamp
// + 80 random bits, encoded in the canonical 26 Crockford base32 characters.
// A random-source failure falls back to a time/counter digest rather than a
// fixed all-zero id.
func newCommandID() string {
	millis := uint64(time.Now().UnixMilli()) & 0xffffffffffff
	var random [10]byte
	if _, err := rand.Read(random[:]); err != nil {
		counter := atomic.AddUint64(&commandIDCounter, 1)
		seed := fmt.Sprintf("%d/%d/%d", time.Now().UnixNano(), counter, os.Getpid())
		digest := sha1.Sum([]byte(seed))
		copy(random[:], digest[:10])
	}
	var value [16]byte
	value[0] = byte(millis >> 40)
	value[1] = byte(millis >> 32)
	value[2] = byte(millis >> 24)
	value[3] = byte(millis >> 16)
	value[4] = byte(millis >> 8)
	value[5] = byte(millis)
	copy(value[6:], random[:])
	return "cmd-" + encodeULID(value)
}

func encodeULID(value [16]byte) string {
	var builder strings.Builder
	builder.Grow(26)
	// ULID stores 128 bits in 130 bits (two leading zero bits).
	var accumulator uint32
	bits := uint(2)
	for _, item := range value {
		accumulator = (accumulator << 8) | uint32(item)
		bits += 8
		for bits >= 5 {
			bits -= 5
			builder.WriteByte(crockfordBase32[(accumulator>>bits)&0x1f])
		}
	}
	if bits > 0 {
		builder.WriteByte(crockfordBase32[(accumulator<<(5-bits))&0x1f])
	}
	return builder.String()
}

func newActionReply(action string) map[string]any {
	return map[string]any{
		"id":          newCommandID(),
		"protocol":    adapterProtocol,
		"ok":          false,
		"action":      action,
		"message":     "",
		"capture":     nil,
		"verified":    false,
		"effect":      nil,
		"escalation":  nil,
		"path":        "none",
		"code":        nil,
		"retryable":   false,
		"disposition": map[string]any{"delivery": "not_delivered", "retry": "safe"},
		"detail":      map[string]any{},
	}
}

func replyDetail(reply map[string]any) map[string]any {
	detail, ok := reply["detail"].(map[string]any)
	if !ok {
		detail = map[string]any{}
		reply["detail"] = detail
	}
	return detail
}

func setReplyDisposition(reply map[string]any, delivery string, retryable bool) {
	retry := "unsafe"
	if delivery == "not_delivered" {
		retry = "safe"
	}
	reply["disposition"] = map[string]any{"delivery": delivery, "retry": retry}
	reply["retryable"] = retryable
}

func isReadOnlyAction(action string) bool {
	return strings.HasPrefix(action, "observe.") || strings.HasPrefix(action, "meta.")
}

// settleActionDisposition mirrors settle_disposition(mutating=...): read-only
// commands have no injection surface, so they are always not_delivered/safe.
func settleActionDisposition(reply map[string]any, action, delivery string, retryable bool) {
	if isReadOnlyAction(action) {
		delivery = "not_delivered"
	}
	setReplyDisposition(reply, delivery, retryable)
}

func failureReply(action, code, message string, detail map[string]any) map[string]any {
	reply := newActionReply(action)
	reply["ok"] = false
	reply["message"] = message
	reply["code"] = code
	settleActionDisposition(reply, action, "not_delivered", false)
	if detail != nil {
		reply["detail"] = detail
	}
	return reply
}

func unsupportedReply(action, message string) map[string]any {
	return failureReply(action, "UNSUPPORTED_CAPABILITY", message, nil)
}

// adapterFailure is a pre-injection validation/discovery failure carrying the
// reference code and disposition the caller should emit.
type adapterFailure struct {
	code      string
	message   string
	delivery  string
	retryable bool
	details   map[string]any
}

func (e *adapterFailure) Error() string { return e.message }

func invalidAdapterFailure(message string) *adapterFailure {
	return &adapterFailure{code: "INVALID_ARGS", message: message, delivery: "not_delivered"}
}

func staleAdapterFailure(message string) *adapterFailure {
	return &adapterFailure{code: "STALE_TARGET", message: message, delivery: "not_delivered"}
}

func writeReply(out io.Writer, reply map[string]any, exitCode int) int {
	encoded, err := json.Marshal(reply)
	if err != nil {
		fmt.Fprintln(out, `{"ok":false,"protocol":"computer-adapter/0.1","code":"E_INTERNAL","message":"encode ActionReply"}`)
		return 1
	}
	fmt.Fprintln(out, string(encoded))
	return exitCode
}

func writeFailure(out io.Writer, action, code, message string, exitCode int) int {
	return writeFailureWithID(out, action, "", code, message, exitCode, nil)
}

func writeFailureWithID(out io.Writer, action, id, code, message string, exitCode int, detail map[string]any) int {
	reply := failureReply(action, code, message, detail)
	if id != "" {
		reply["id"] = id
	}
	return writeReply(out, reply, exitCode)
}

// mapDeskError translates the service's frozen error codes to the reference
// surface. It never promotes a permission/ownership refusal to a retry.
func mapDeskError(status int, deskCode string, details map[string]any) (code, delivery string) {
	switch deskCode {
	case "invalid_argument", "invalid_profile", "profile_mismatch", "contract_version_unsupported":
		return "INVALID_ARGS", "not_delivered"
	case "stale_snapshot":
		return "STALE_TARGET", "not_delivered"
	case "not_found":
		return "STALE_TARGET", "not_delivered"
	case "profile_not_found":
		return "INVALID_ARGS", "not_delivered"
	case "target_not_found":
		return "E_OFFLINE", "not_delivered"
	case "geometry_changed":
		return "GEOMETRY_CHANGED", "not_delivered"
	case "input_denied":
		return "INPUT_REFUSED", "not_delivered"
	case "user_takeover", "stopped", "cancelled":
		return "E_STOPPED", "not_delivered"
	case "permission_denied", "unauthenticated", "permission_missing":
		return "E_PERMISSION_MISSING", "not_delivered"
	case "backend_unavailable":
		provider, _ := details["provider"].(string)
		switch provider {
		case "uia", "cdp", "desk_macro":
			return "UNSUPPORTED_CAPABILITY", "not_delivered"
		default:
			if reason, _ := details["reason"].(string); strings.Contains(reason, "not available on this platform") {
				return "UNSUPPORTED_CAPABILITY", "not_delivered"
			}
			return "E_OFFLINE", "not_delivered"
		}
	case "unsupported_capability", "backend_not_allowed":
		return "UNSUPPORTED_CAPABILITY", "not_delivered"
	case "verification_failed":
		return "E_EXECUTION", "delivery_uncertain"
	case "timeout":
		return "E_TIMEOUT", "delivery_uncertain"
	case "payload_too_large", "frame_too_large", "too_many_tasks":
		return "E_EXECUTION", "not_delivered"
	case "idempotency_cache_lost", "idempotency_conflict":
		return "ACTION_OUTCOME_UNKNOWN", "delivery_uncertain"
	case "idempotency_in_progress":
		return "E_EXECUTION", "not_delivered"
	case "idempotency_store_unavailable":
		return "E_OFFLINE", "not_delivered"
	case "internal":
		return "E_INTERNAL", "delivery_uncertain"
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "E_PERMISSION_MISSING", "not_delivered"
	case status == http.StatusNotFound:
		return "E_OFFLINE", "not_delivered"
	case status == http.StatusGone:
		return "STALE_TARGET", "not_delivered"
	case status == http.StatusRequestEntityTooLarge:
		return "E_EXECUTION", "not_delivered"
	case status == http.StatusBadRequest:
		return "INVALID_ARGS", "not_delivered"
	case status == http.StatusConflict:
		return "E_EXECUTION", "delivery_uncertain"
	case status >= 500:
		return "E_INTERNAL", "delivery_uncertain"
	default:
		return "E_INTERNAL", "not_delivered"
	}
}

func deskErrorPayload(status int, payload map[string]any) (string, string, map[string]any, bool) {
	code := ""
	message := ""
	details := map[string]any{}
	retryable := false
	if value, ok := payload["error"].(map[string]any); ok {
		code, _ = value["code"].(string)
		message, _ = value["message"].(string)
		if raw, ok := value["details"].(map[string]any); ok {
			details = raw
		}
		if flag, ok := value["retryable"].(bool); ok {
			retryable = flag
		}
	}
	if message == "" {
		message = fmt.Sprintf("Desk CU rejected the request with HTTP %d", status)
	}
	return code, message, details, retryable
}

func intField(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case json.Number:
		if parsed, err := typed.Int64(); err == nil {
			return int(parsed)
		}
	case int:
		return typed
	case int64:
		return int(typed)
	}
	return 0
}

func boolField(value any, fallback bool) bool {
	if flag, ok := value.(bool); ok {
		return flag
	}
	return fallback
}

func stringFieldValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}
