package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// referenceCommands is the closed computer-adapter/0.1 command union the
// adapter knows about. Names outside it are a protocol error (E_EXECUTION);
// names inside it but not implemented here are UNSUPPORTED_CAPABILITY.
var referenceCommands = map[string]bool{
	"observe.capture":       true,
	"observe.ax_read":       true,
	"observe.ax_query":      true,
	"observe.ax_poll":       true,
	"observe.diff_start":    true,
	"observe.diff_stop":     true,
	"act.ax.click":          true,
	"act.ax.set_text":       true,
	"act.ax.perform":        true,
	"act.vision.click":      true,
	"act.vision.type":       true,
	"act.vision.key":        true,
	"act.vision.drag":       true,
	"act.vision.scroll":     true,
	"meta.wait":             true,
	"meta.capabilities":     true,
	"fde2e.request_control": true,
	"fde2e.release_control": true,
	"batch_run":             true,
	"intent_run":            true,
}

var unsupportedReferenceCommands = map[string]string{
	"observe.ax_poll":       "Desk v1 has no AX subscription surface",
	"observe.diff_start":    "Desk v1 has no diff transaction",
	"observe.diff_stop":     "Desk v1 has no diff transaction",
	"fde2e.request_control": "Desk v1 has no approval UI; the local user controls takeover",
	"fde2e.release_control": "Desk v1 has no approval UI; the local user controls takeover",
	"batch_run":             "batching belongs to Keel; Desk executes one action or a macro",
	"intent_run":            "intents belong to Keel; Desk executes one action or a macro",
}

const axReadLimit = 20

func runExec(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "-" {
		return writeFailure(stdout, "", "INVALID_ARGS",
			"exec accepts exactly one command object on stdin: desk-cu exec -", 2)
	}
	fields, err := readCommand(stdin)
	if err != nil {
		return writeFailure(stdout, "", "INVALID_ARGS", err.Error(), 2)
	}
	commandID, _ := customCommandID(fields)
	name, exists, err := commandString(fields, "name")
	if err != nil || !exists || strings.TrimSpace(name) == "" {
		message := "command.name must be a non-empty string"
		if err != nil {
			message = err.Error()
		}
		return writeFailureWithID(stdout, "", commandID, "INVALID_ARGS", message, 2, nil)
	}
	name = strings.TrimSpace(name)
	if !referenceCommands[name] {
		return writeFailureWithID(stdout, name, commandID, "E_EXECUTION",
			fmt.Sprintf("unknown computer-adapter/0.1 command %q", name), 1, nil)
	}
	if message, unsupported := unsupportedReferenceCommands[name]; unsupported {
		reply := unsupportedReply(name, message)
		if commandID != "" {
			reply["id"] = commandID
		}
		return writeReply(stdout, reply, 1)
	}

	switch name {
	case "meta.wait":
		return runMetaWait(fields, commandID, stdout)
	case "meta.capabilities":
		return runMetaCapabilities(commandID, fields, stdout)
	}

	session := &execSession{action: name, replyID: commandID}
	if strings.HasPrefix(name, "observe.") || strings.HasPrefix(name, "act.") {
		taskID, err := resolveTaskID(fields)
		if err != nil {
			return session.failure(stdout, "INVALID_ARGS", err.Error(), 2, map[string]any{
				"reason": "task_id_required",
			})
		}
		if taskID == "" {
			return session.failure(stdout, "INVALID_ARGS",
				"task_id_required: command.task_id or DESK_CU_TASK_ID is required for observe/act commands",
				2, map[string]any{"reason": "task_id_required"})
		}
		session.taskID = taskID
	}
	if strings.HasPrefix(name, "act.") {
		key, err := resolveIdempotencyKey(fields)
		if err != nil {
			return session.failure(stdout, "INVALID_ARGS", err.Error(), 2, map[string]any{
				"reason": "idempotency_key_required",
			})
		}
		session.key = key
		session.requestID = requestIDFor(key)
		if custom, ok := customCommandID(fields); ok {
			session.replyID = custom
		} else {
			session.replyID = "cmd-" + session.requestID
		}
	}

	session.timeout = actionTimeout(fields)
	if strings.HasPrefix(name, "observe.") {
		session.timeout = requestTimeout()
	}

	switch name {
	case "observe.capture":
		return session.observeCapture(fields, stdout)
	case "observe.ax_read":
		return session.observeAXRead(fields, stdout)
	case "observe.ax_query":
		return session.observeAXQuery(fields, stdout)
	case "act.vision.click":
		return session.actVisionClick(fields, stdout)
	case "act.vision.type":
		return session.actVisionType(fields, stdout)
	case "act.vision.key":
		return session.actVisionKey(fields, stdout)
	case "act.vision.drag":
		return session.actVisionDrag(fields, stdout)
	case "act.vision.scroll":
		return session.actVisionScroll(fields, stdout)
	case "act.ax.click":
		return session.actAXClick(fields, stdout)
	case "act.ax.set_text":
		return session.actAXSetText(fields, stdout)
	case "act.ax.perform":
		return session.actAXPerform(fields, stdout)
	}
	return writeReply(stdout, unsupportedReply(name, "command is not implemented"), 1)
}

func customCommandID(fields map[string]json.RawMessage) (string, bool) {
	value, exists, err := commandString(fields, "id")
	if err != nil || !exists || strings.TrimSpace(value) == "" {
		return "", false
	}
	return strings.TrimSpace(value), true
}

type execSession struct {
	action    string
	cfg       adapterConfig
	taskID    string
	key       string
	requestID string
	replyID   string
	timeout   time.Duration
	dims      map[string]frameDimensions
	authErr   error
}

type frameDimensions struct {
	width  int
	height int
	ok     bool
}

// ensureConnected resolves discovery lazily so invalid arguments fail with
// INVALID_ARGS before any endpoint or token is touched.
func (s *execSession) ensureConnected() error {
	if s.cfg.baseURL != "" {
		return nil
	}
	stateDir := strings.TrimSpace(os.Getenv("DESK_CU_STATE_DIR"))
	baseURL, err := resolveEndpoint(stateDir)
	if err != nil {
		return fmt.Errorf("Desk CU service unreachable; the command was not delivered: %w", err)
	}
	s.cfg = adapterConfig{baseURL: baseURL, stateDir: stateDir, timeout: requestTimeout()}
	token, tokenErr := loadToken()
	s.cfg.token = token
	s.authErr = tokenErr
	return nil
}

func (s *execSession) newReply() map[string]any {
	reply := newActionReply(s.action)
	if s.replyID == "" {
		s.replyID = newCommandID()
	}
	reply["id"] = s.replyID
	return reply
}

func (s *execSession) failure(out io.Writer, code, message string, exitCode int, detailArgs ...map[string]any) int {
	var detail map[string]any
	if len(detailArgs) > 0 {
		detail = detailArgs[0]
	}
	reply := failureReply(s.action, code, message, detail)
	if s.replyID == "" {
		s.replyID = newCommandID()
	}
	reply["id"] = s.replyID
	return writeReply(out, reply, exitCode)
}

func (s *execSession) unsupported(out io.Writer, message string) int {
	return s.failure(out, "UNSUPPORTED_CAPABILITY", message, 1)
}

func (s *execSession) request(method, path string, payload any) (adapterResponse, error) {
	if err := s.ensureConnected(); err != nil {
		return adapterResponse{}, &adapterRequestError{err: err}
	}
	if s.authErr != nil {
		return adapterResponse{}, s.authErr
	}
	timeout := s.timeout
	if timeout <= 0 {
		timeout = s.cfg.timeout
	}
	return s.cfg.do(method, path, payload, timeout)
}

func (s *execSession) requestFailure(reply map[string]any, err error) (map[string]any, int) {
	var tokenErr *tokenFileError
	if errors.As(err, &tokenErr) {
		reply["message"] = "the CU bearer token is not usable: " + err.Error()
		reply["code"] = "E_PERMISSION_MISSING"
		settleActionDisposition(reply, s.action, "not_delivered", false)
		return reply, 1
	}
	var requestErr *adapterRequestError
	if errors.As(err, &requestErr) {
		if isReadOnlyAction(s.action) {
			reply["message"] = "Desk CU read failed; the read-only command was not delivered: " + err.Error()
			reply["code"] = "E_OFFLINE"
			settleActionDisposition(reply, s.action, "not_delivered", true)
			return reply, 1
		}
		if !requestErr.sent {
			reply["message"] = "Desk CU service unreachable; the command was not delivered: " + err.Error()
			reply["code"] = "E_OFFLINE"
			settleActionDisposition(reply, s.action, "not_delivered", true)
			return reply, 1
		}
		reply["message"] = "the desk connection dropped after the command was sent; the outcome is unknown: " + err.Error()
		reply["code"] = "ACTION_OUTCOME_UNKNOWN"
		settleActionDisposition(reply, s.action, "delivery_uncertain", false)
		return reply, 1
	}
	reply["message"] = err.Error()
	reply["code"] = "E_INTERNAL"
	settleActionDisposition(reply, s.action, "not_delivered", false)
	return reply, 1
}

func (s *execSession) deskFailure(reply map[string]any, status int, payload map[string]any) (map[string]any, int) {
	deskCode, message, details, deskRetryable := deskErrorPayload(status, payload)
	code, delivery := mapDeskError(status, deskCode, details)
	if isReadOnlyAction(s.action) {
		delivery = "not_delivered"
	}
	reply["ok"] = false
	reply["code"] = code
	reply["message"] = message
	retryable := deskRetryable && delivery == "not_delivered"
	settleActionDisposition(reply, s.action, delivery, retryable)
	if deskCode == "input_denied" && stringFieldValue(details["reason"]) == "foreground_required" {
		reply["escalation"] = map[string]any{"recommended": "foreground"}
	}
	desk := map[string]any{"code": deskCode, "message": message, "details": details}
	if requestID, ok := payload["request_id"].(string); ok && requestID != "" {
		desk["request_id"] = requestID
	}
	detail := replyDetail(reply)
	detail["desk"] = desk
	if provider := stringFieldValue(details["provider"]); provider != "" {
		detail["provider"] = provider
	}
	return reply, 1
}

func (s *execSession) postJSON(path string, payload any, reply map[string]any) (map[string]any, int, bool) {
	response, err := s.request(http.MethodPost, path, payload)
	if err != nil {
		updated, exit := s.requestFailure(reply, err)
		return updated, exit, false
	}
	decoded, err := decodeJSONObject(response.Body)
	if err != nil {
		s.nonJSONResponse(reply, err)
		return reply, 1, false
	}
	if response.Status != http.StatusOK {
		updated, exit := s.deskFailure(reply, response.Status, decoded)
		return updated, exit, false
	}
	return decoded, 0, true
}

func (s *execSession) getJSON(path string, reply map[string]any) (map[string]any, int, bool) {
	response, err := s.request(http.MethodGet, path, nil)
	if err != nil {
		updated, exit := s.requestFailure(reply, err)
		return updated, exit, false
	}
	decoded, err := decodeJSONObject(response.Body)
	if err != nil {
		s.nonJSONResponse(reply, err)
		return reply, 1, false
	}
	if response.Status != http.StatusOK {
		updated, exit := s.deskFailure(reply, response.Status, decoded)
		return updated, exit, false
	}
	return decoded, 0, true
}

func (s *execSession) nonJSONResponse(reply map[string]any, err error) {
	if isReadOnlyAction(s.action) {
		reply["message"] = "Desk CU returned a non-JSON read response: " + err.Error()
		reply["code"] = "E_OFFLINE"
		settleActionDisposition(reply, s.action, "not_delivered", true)
		return
	}
	// An act response that is not JSON may have followed an injection.
	reply["message"] = "Desk CU returned a non-JSON act response; the outcome is unknown: " + err.Error()
	reply["code"] = "ACTION_OUTCOME_UNKNOWN"
	settleActionDisposition(reply, s.action, "delivery_uncertain", false)
}

/* ------------------------------------------------------------------------- */
/* meta                                                                       */
/* ------------------------------------------------------------------------- */

func runMetaWait(fields map[string]json.RawMessage, commandID string, stdout io.Writer) int {
	seconds, exists, err := commandNumber(fields, "seconds")
	if err != nil {
		return writeFailureWithID(stdout, "meta.wait", commandID, "INVALID_ARGS", err.Error(), 2, nil)
	}
	if !exists {
		seconds = 0.5
	}
	if seconds < 0 {
		seconds = 0
	}
	if seconds > 30 {
		seconds = 30
	}
	waited := time.Duration(seconds * float64(time.Second))
	if waited > 0 {
		time.Sleep(waited)
	}
	reply := newActionReply("meta.wait")
	if commandID != "" {
		reply["id"] = commandID
	}
	reply["ok"] = true
	reply["message"] = fmt.Sprintf("waited %dms; observe again for fresh state", waited.Milliseconds())
	reply["effect"] = "unverifiable"
	settleActionDisposition(reply, "meta.wait", "not_delivered", false)
	replyDetail(reply)["waited_ms"] = waited.Milliseconds()
	return writeReply(stdout, reply, 0)
}

func runMetaCapabilities(commandID string, fields map[string]json.RawMessage, stdout io.Writer) int {
	_ = fields
	session := &execSession{action: "meta.capabilities", replyID: commandID}
	session.timeout = probeTimeout()
	reply := session.newReply()
	payload, exit, ok := session.getJSON("/cu/v1/meta", reply)
	if !ok {
		return writeReply(stdout, reply, exit)
	}
	reply["ok"] = true
	reply["message"] = "capabilities"
	reply["effect"] = "unverifiable"
	settleActionDisposition(reply, "meta.capabilities", "not_delivered", false)
	detail := replyDetail(reply)
	detail["capabilities"] = payload["capabilities"]
	detail["os"] = payload["os"]
	detail["server_version"] = payload["server_version"]
	detail["contract_version"] = payload["contract_version"]
	detail["profile_revision"] = payload["profile_revision"]
	detail["stopped"] = payload["stopped"]
	if token, ok := payload["token"].(map[string]any); ok {
		// Keep the identity/scopes facts; never echo the secret.
		detail["token"] = map[string]any{"id": token["id"], "scopes": token["scopes"]}
	}
	return writeReply(stdout, reply, 0)
}

/* ------------------------------------------------------------------------- */
/* observe                                                                   */
/* ------------------------------------------------------------------------- */

func (s *execSession) observeCapture(fields map[string]json.RawMessage, stdout io.Writer) int {
	mode, exists, err := commandString(fields, "mode")
	if err != nil || !exists || strings.TrimSpace(mode) == "" {
		return s.failure(stdout, "INVALID_ARGS", "observe.capture requires mode vision|ax|som", 2)
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "vision" && mode != "ax" && mode != "som" {
		return s.failure(stdout, "INVALID_ARGS", "observe.capture.mode must be vision, ax or som", 2)
	}
	target, hasTarget, err := commandObject(fields, "target")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	request := map[string]any{
		"task_id": s.taskID,
		"options": map[string]any{},
	}
	if requestID, ok, err := commandString(fields, "request_id"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok && requestID != "" {
		if !adapterUUIDPattern.MatchString(requestID) {
			return s.failure(stdout, "INVALID_ARGS", "request_id must be a UUID", 2)
		}
		request["request_id"] = requestID
	}
	if profileID, ok, err := commandString(fields, "profile_id"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok && profileID != "" {
		request["profile_id"] = profileID
	}
	options := request["options"].(map[string]any)
	switch mode {
	case "vision":
		options["frame"] = "file"
		options["semantic"] = "none"
	case "ax":
		options["frame"] = "none"
		options["semantic"] = "auto"
	case "som":
		options["frame"] = "file"
		options["semantic"] = "auto"
	}
	window, app, failure := observeRequestTarget(target, hasTarget)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	if len(window) > 0 {
		request["window"] = window
	}
	if len(app) > 0 {
		request["app"] = app
	}
	if region, hasRegion, err := commandObject(fields, "region"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if hasRegion {
		converted, failure := s.observeRegion(stdout, request, region)
		if failure != nil {
			return s.writeAdapterFailure(stdout, failure)
		}
		request["region"] = converted
	}

	reply := s.newReply()
	payload, exit, ok := s.postJSON("/cu/v1/observe", request, reply)
	if !ok {
		return writeReply(stdout, reply, exit)
	}
	semantic, _ := payload["semantic"].(map[string]any)
	elements := semanticElements(semantic)
	frame, _ := payload["frame"].(map[string]any)
	image := frameImage(frame)
	if mode == "vision" && image == nil {
		return s.failure(stdout, "E_OFFLINE", "the observation returned no frame; observe again", 1)
	}
	if (mode == "ax" || mode == "som") && len(elements) == 0 {
		return s.unsupported(stdout, "this Profile produced no semantic snapshot (UIA/CDP is not enabled or not implemented)")
	}
	if mode == "som" && image == nil {
		return s.unsupported(stdout, "som requires both a frame image and indexed semantic elements")
	}

	reply["ok"] = true
	reply["message"] = "capture complete"
	reply["effect"] = "unverifiable"
	settleActionDisposition(reply, s.action, "not_delivered", false)
	reply["capture"] = captureFromObservation(payload, mode, image, elements)
	detail := replyDetail(reply)
	detail["snapshot_id"] = payload["snapshot_id"]
	detail["snapshot_version"] = payload["snapshot_version"]
	detail["profile"] = payload["profile"]
	detail["observers"] = payload["observers"]
	detail["target"] = targetWithoutBounds(payload["target"])
	detail["frame"] = sanitizeFrame(frame)
	if len(elements) > 0 {
		detail["elements"] = elements
	}
	if semantic != nil {
		detailSemantic := map[string]any{
			"provider":       semantic["provider"],
			"complete":       semantic["complete"],
			"truncated":      semantic["truncated"],
			"nodes_observed": semantic["nodes_observed"],
		}
		for _, key := range []string{
			"generation", "composed", "providers", "provider_payloads",
			"all_elements", "roots", "focuses", "all_limitations",
			"provider_limitations", "generations", "total_nodes_observed",
			"all_complete", "any_truncated", "unavailable_providers",
			"skipped_providers",
		} {
			if value, exists := semantic[key]; exists {
				// Additive arrays/payloads can carry copies of provider
				// elements. Deep-copy them through the same sensitive-value
				// masking as detail.elements so raw values never bypass the
				// adapter's redaction boundary.
				detailSemantic[key] = maskAdditiveValue(value)
			}
		}
		detail["semantic"] = detailSemantic
	}
	return writeReply(stdout, reply, 0)
}

func observeRequestTarget(target map[string]json.RawMessage, has bool) (map[string]any, map[string]any, *adapterFailure) {
	window := map[string]any{}
	app := map[string]any{}
	if !has {
		return window, app, nil
	}
	if bundle, ok, err := commandString(target, "bundle_id"); err != nil {
		return nil, nil, invalidAdapterFailure(err.Error())
	} else if ok && strings.TrimSpace(bundle) != "" {
		return nil, nil, &adapterFailure{
			code: "UNSUPPORTED_CAPABILITY", message: "bundle_id target matching is not supported on Windows",
			delivery: "not_delivered",
		}
	}
	if windowID, ok, err := commandNumber(target, "window_id"); err != nil {
		return nil, nil, invalidAdapterFailure(err.Error())
	} else if ok {
		if windowID < 0 || math.Trunc(windowID) != windowID {
			return nil, nil, invalidAdapterFailure("window_id must be a non-negative integer")
		}
		window["window_id"] = int(windowID)
	}
	if pid, ok, err := commandNumber(target, "pid"); err != nil {
		return nil, nil, invalidAdapterFailure(err.Error())
	} else if ok {
		if pid <= 0 || math.Trunc(pid) != pid {
			return nil, nil, invalidAdapterFailure("pid must be a positive integer")
		}
		window["pid"] = int(pid)
	}
	for _, field := range []struct {
		source string
		target string
	}{
		{"title", "window_title"},
		{"window_title", "window_title"},
		{"exe", "exe"},
		{"window_class", "window_class"},
		{"url", "url"},
		{"domain", "domain"},
	} {
		value, ok, err := commandString(target, field.source)
		if err != nil {
			return nil, nil, invalidAdapterFailure(err.Error())
		}
		if ok && value != "" {
			app[field.target] = value
		}
	}
	return window, app, nil
}

func (s *execSession) observeRegion(stdout io.Writer, request map[string]any, region map[string]json.RawMessage) (map[string]any, *adapterFailure) {
	space, _, err := commandString(region, "space")
	if err != nil {
		return nil, invalidAdapterFailure(err.Error())
	}
	space = strings.TrimSpace(space)
	if space == "" {
		space = "normalized_0_1"
	}
	if space != "normalized_0_1" && space != "normalized_1000" && space != "pixels" {
		return nil, invalidAdapterFailure("region.space must be normalized_0_1, normalized_1000 or pixels")
	}
	values := map[string]float64{}
	for _, key := range []string{"x", "y", "w", "h"} {
		value, exists, err := commandNumber(region, key)
		if err != nil {
			return nil, invalidAdapterFailure(err.Error())
		}
		if !exists {
			return nil, invalidAdapterFailure("region requires x, y, w and h")
		}
		if space == "normalized_1000" {
			value /= 1000
		}
		values[key] = value
	}
	if values["w"] <= 0 || values["h"] <= 0 {
		return nil, invalidAdapterFailure("region width and height must be positive")
	}
	if space == "pixels" {
		// Region pixels are frame-image pixels. Capture once without a region to
		// learn the frame size, then send Desk only normalized_0_1.
		preliminary := map[string]any{}
		for key, value := range request {
			preliminary[key] = value
		}
		preliminary["options"] = map[string]any{"frame": "file", "semantic": "none"}
		delete(preliminary, "region")
		reply := s.newReply()
		payload, exit, ok := s.postJSON("/cu/v1/observe", preliminary, reply)
		if !ok {
			return nil, failureFromReply(reply, exit)
		}
		frame := asMap(payload["frame"])
		width := intField(frame["width"])
		height := intField(frame["height"])
		if stringFieldValue(frame["mode"]) != "file" || width <= 0 || height <= 0 {
			return nil, staleAdapterFailure("cannot normalize a pixel region without a captured frame")
		}
		if values["x"] < 0 || values["y"] < 0 ||
			values["x"]+values["w"] > float64(width) || values["y"]+values["h"] > float64(height) {
			return nil, staleAdapterFailure("the pixel region is outside the captured frame")
		}
		return map[string]any{
			"space": "normalized_0_1",
			"x":     values["x"] / float64(width),
			"y":     values["y"] / float64(height),
			"w":     values["w"] / float64(width),
			"h":     values["h"] / float64(height),
		}, nil
	}
	if values["x"] < 0 || values["y"] < 0 ||
		values["x"]+values["w"] > 1+1e-9 || values["y"]+values["h"] > 1+1e-9 {
		return nil, invalidAdapterFailure("region must stay inside 0..1")
	}
	targetSpace := "normalized_0_1"
	return map[string]any{
		"space": targetSpace,
		"x":     values["x"],
		"y":     values["y"],
		"w":     values["w"],
		"h":     values["h"],
	}, nil
}

func failureFromReply(reply map[string]any, exit int) *adapterFailure {
	code := stringFieldValue(reply["code"])
	if code == "" {
		code = "E_INTERNAL"
	}
	message := stringFieldValue(reply["message"])
	if message == "" {
		message = "the derived observation failed"
	}
	failure := &adapterFailure{code: code, message: message, delivery: "not_delivered"}
	if disposition, ok := reply["disposition"].(map[string]any); ok {
		failure.delivery = stringFieldValue(disposition["delivery"])
	}
	if flag, ok := reply["retryable"].(bool); ok {
		failure.retryable = flag
	}
	if detail, ok := reply["detail"].(map[string]any); ok {
		failure.details = detail
	}
	_ = exit
	return failure
}

func (s *execSession) writeAdapterFailure(stdout io.Writer, failure *adapterFailure) int {
	reply := s.newReply()
	reply["ok"] = false
	reply["code"] = failure.code
	reply["message"] = failure.message
	settleActionDisposition(reply, s.action, failure.delivery, failure.retryable)
	if failure.details != nil {
		detail := replyDetail(reply)
		for key, value := range failure.details {
			detail[key] = value
		}
	}
	exit := 1
	if failure.code == "INVALID_ARGS" {
		exit = 2
	}
	return writeReply(stdout, reply, exit)
}

func targetWithoutBounds(value any) any {
	target, ok := value.(map[string]any)
	if !ok {
		return value
	}
	clean := map[string]any{}
	for key, item := range target {
		if key == "bounds" {
			continue
		}
		clean[key] = item
	}
	return clean
}

func sanitizeFrame(frame map[string]any) any {
	if frame == nil {
		return nil
	}
	clean := map[string]any{
		"mode":   frame["mode"],
		"mime":   frame["mime"],
		"width":  frame["width"],
		"height": frame["height"],
		"bytes":  frame["bytes"],
		"sha256": frame["sha256"],
	}
	switch stringFieldValue(frame["mode"]) {
	case "file":
		clean["path"] = frame["path"]
		clean["url"] = frame["url"]
		clean["expires_at"] = frame["expires_at"]
	case "none":
		clean["mime"] = nil
	}
	return clean
}

func frameImage(frame map[string]any) map[string]any {
	if frame == nil || stringFieldValue(frame["mode"]) != "file" {
		return nil
	}
	path := stringFieldValue(frame["path"])
	if path == "" {
		return nil
	}
	return map[string]any{
		"path":      path,
		"width_px":  intField(frame["width"]),
		"height_px": intField(frame["height"]),
	}
}

func semanticElements(semantic map[string]any) []map[string]any {
	if semantic == nil {
		return nil
	}
	// The frozen computer-adapter contract indexes observe.capture mode=som by
	// semantic.elements. Mixed-chain responses keep that v1 list equal to the
	// first contributor; additive all_elements/provider_payloads are surfaced
	// separately in detail.semantic for explicit consumption.
	raw, _ := semantic["elements"].([]any)
	elements := make([]map[string]any, 0, len(raw))
	for index, item := range raw {
		element, ok := item.(map[string]any)
		if !ok {
			continue
		}
		entry := map[string]any{
			"index":   index + 1,
			"ref":     element["ref"],
			"role":    element["role"],
			"name":    element["name"],
			"value":   maskedValue(element),
			"bounds":  element["bounds"],
			"states":  element["states"],
			"actions": element["actions"],
		}
		if source := stringFieldValue(element["source"]); source != "" {
			entry["source"] = source
		}
		elements = append(elements, entry)
	}
	return elements
}

func maskedValue(element map[string]any) any {
	if sensitiveElement(element) {
		return nil
	}
	return element["value"]
}

func sensitiveElement(element map[string]any) bool {
	switch states := element["states"].(type) {
	case []any:
		for _, state := range states {
			if stringFieldValue(state) == "sensitive" {
				return true
			}
		}
	case []string:
		for _, state := range states {
			if state == "sensitive" {
				return true
			}
		}
	}
	return false
}

// maskAdditiveValue returns a deep copy of additive semantic data with every
// sensitive element value masked, matching detail.elements/maskedValue. It
// walks maps and arrays so provider_payloads (including nested element lists),
// all_elements, roots and focuses all obey the same redaction rule.
func maskAdditiveValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		copied := make(map[string]any, len(typed))
		for key, item := range typed {
			copied[key] = maskAdditiveValue(item)
		}
		if sensitiveElement(typed) {
			if _, hasValue := typed["value"]; hasValue {
				copied["value"] = nil
			}
		}
		return copied
	case []any:
		copied := make([]any, len(typed))
		for index, item := range typed {
			copied[index] = maskAdditiveValue(item)
		}
		return copied
	default:
		return value
	}
}

func captureFromObservation(payload map[string]any, mode string, image map[string]any, elements []map[string]any) map[string]any {
	target, _ := payload["target"].(map[string]any)
	windowID := intField(target["window_id"])
	captureMode := "none"
	if image != nil {
		captureMode = "vision"
	}
	if len(elements) > 0 {
		if image != nil && mode == "som" {
			captureMode = "som"
		} else {
			captureMode = "ax"
		}
	}
	semantic, _ := payload["semantic"].(map[string]any)
	complete := true
	truncated := false
	subtreeTruncated := false
	var nodesObserved any
	if semantic != nil {
		complete = boolField(semantic["complete"], true)
		truncated = boolField(semantic["truncated"], false)
		subtreeTruncated = boolField(semantic["subtree_truncated"], false)
		nodesObserved = semantic["nodes_observed"]
	}
	return map[string]any{
		"snapshot_id":       payload["snapshot_id"],
		"mode":              captureMode,
		"window_id":         windowID,
		"n_elements":        len(elements),
		"image":             image,
		"complete":          complete,
		"truncated":         truncated,
		"subtree_truncated": subtreeTruncated,
		"nodes_observed":    nodesObserved,
	}
}

func (s *execSession) observeAXRead(fields map[string]json.RawMessage, stdout io.Writer) int {
	snapshotID, element, err := s.snapshotAndElement(fields)
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if snapshotID == "" {
		return s.failure(stdout, "INVALID_ARGS",
			"observe.ax_read requires snapshot_id", 2)
	}
	index, ref, token, err := elementSelector(fields, element)
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	attrs, hasAttrs, err := commandStringSlice(fields, "attrs")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if hasAttrs {
		for _, attr := range attrs {
			if !allowedAXAttribute(attr) {
				return s.unsupported(stdout, "attribute "+attr+" is not readable in v1")
			}
		}
	}

	reply := s.newReply()
	payload, failure := s.fetchSnapshot(snapshotID)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	semantic, _ := payload["semantic"].(map[string]any)
	elements := semanticElements(semantic)
	if len(elements) == 0 {
		return s.unsupported(stdout, "the snapshot has no semantic elements (UIA/CDP is not enabled or not implemented)")
	}
	found := findElement(elements, index, ref, token)
	if found == nil {
		return s.failure(stdout, "STALE_TARGET", "the element is not in this snapshot; observe again", 1)
	}
	requested := []string{"name", "role", "value", "bounds", "states"}
	if hasAttrs && len(attrs) > 0 {
		requested = attrs
	}
	selected := map[string]any{}
	for _, attr := range requested {
		selected[attr] = found[attr]
	}
	reply["ok"] = true
	reply["message"] = "snapshot read"
	reply["effect"] = "unverifiable"
	settleActionDisposition(reply, s.action, "not_delivered", false)
	detail := replyDetail(reply)
	detail["snapshot_id"] = payload["snapshot_id"]
	detail["element"] = found
	detail["attrs"] = selected
	return writeReply(stdout, reply, 0)
}

func (s *execSession) observeAXQuery(fields map[string]json.RawMessage, stdout io.Writer) int {
	snapshotID, _, err := s.snapshotAndElement(fields)
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if snapshotID == "" {
		return s.failure(stdout, "INVALID_ARGS",
			"observe.ax_query requires snapshot_id", 2)
	}
	if _, ok, err := commandString(fields, "path_contains"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		return s.unsupported(stdout, "path_contains is not supported in v1")
	}
	if _, ok, err := commandStringSlice(fields, "attrs"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		return s.unsupported(stdout, "attrs filtering is not supported by observe.ax_query in v1")
	}
	role, _, err := commandString(fields, "role")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	titleContains, _, err := commandString(fields, "title_contains")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	limit := axReadLimit
	if requested, ok, err := commandNumber(fields, "limit"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		if requested < 1 || requested > axReadLimit || math.Trunc(requested) != requested {
			return s.failure(stdout, "INVALID_ARGS", "ax_query.limit must be an integer between 1 and 20", 2)
		}
		limit = int(requested)
	}

	reply := s.newReply()
	payload, failure := s.fetchSnapshot(snapshotID)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	semantic, _ := payload["semantic"].(map[string]any)
	elements := semanticElements(semantic)
	if len(elements) == 0 {
		return s.unsupported(stdout, "the snapshot has no semantic elements (UIA/CDP is not enabled or not implemented)")
	}
	role = strings.TrimSpace(role)
	titleContains = strings.TrimSpace(titleContains)
	matches := make([]map[string]any, 0, limit)
	for _, element := range elements {
		if role != "" && !strings.EqualFold(stringFieldValue(element["role"]), role) {
			continue
		}
		if titleContains != "" && !strings.Contains(strings.ToLower(stringFieldValue(element["name"])),
			strings.ToLower(titleContains)) {
			continue
		}
		matches = append(matches, element)
		if len(matches) >= limit {
			break
		}
	}
	reply["ok"] = true
	reply["message"] = "snapshot query"
	reply["effect"] = "unverifiable"
	settleActionDisposition(reply, s.action, "not_delivered", false)
	detail := replyDetail(reply)
	detail["snapshot_id"] = payload["snapshot_id"]
	detail["elements"] = matches
	detail["count"] = len(matches)
	return writeReply(stdout, reply, 0)
}

func (s *execSession) snapshotAndElement(fields map[string]json.RawMessage) (string, map[string]json.RawMessage, error) {
	snapshotID, _, err := commandString(fields, "snapshot_id")
	if err != nil {
		return "", nil, err
	}
	element, hasElement, err := commandObject(fields, "element")
	if err != nil {
		return "", nil, err
	}
	if element == nil {
		element, hasElement, err = commandObject(fields, "target")
		if err != nil {
			return "", nil, err
		}
	}
	if hasElement {
		if value, ok, err := commandString(element, "snapshot_id"); err != nil {
			return "", nil, err
		} else if ok && value != "" {
			snapshotID = value
		}
	}
	return strings.TrimSpace(snapshotID), element, nil
}

func elementSelector(fields, element map[string]json.RawMessage) (int, string, string, error) {
	sources := []map[string]json.RawMessage{fields}
	if element != nil {
		sources = append(sources, element)
	}
	index := 0
	ref := ""
	token := ""
	for _, source := range sources {
		if value, ok, err := commandNumber(source, "index"); err != nil {
			return 0, "", "", err
		} else if ok {
			if value < 1 || math.Trunc(value) != value {
				return 0, "", "", errors.New("element index must be a positive integer")
			}
			index = int(value)
		}
		if value, ok, err := commandString(source, "ref"); err != nil {
			return 0, "", "", err
		} else if ok && value != "" {
			ref = value
		}
		if value, ok, err := commandString(source, "token"); err != nil {
			return 0, "", "", err
		} else if ok && value != "" {
			token = value
		}
	}
	if index <= 0 && ref == "" && token == "" {
		return 0, "", "", errors.New("an element requires index, ref or token")
	}
	return index, ref, token, nil
}

func findElement(elements []map[string]any, index int, ref, token string) map[string]any {
	wanted := ref
	if token != "" {
		wanted = token
	}
	if wanted != "" {
		for _, element := range elements {
			if stringFieldValue(element["ref"]) == wanted {
				return element
			}
		}
		return nil
	}
	if index >= 1 && index <= len(elements) {
		return elements[index-1]
	}
	return nil
}

func allowedAXAttribute(attr string) bool {
	switch attr {
	case "name", "role", "value", "bounds", "states":
		return true
	}
	return false
}

/* ------------------------------------------------------------------------- */
/* act                                                                       */
/* ------------------------------------------------------------------------- */

func (s *execSession) requireForeground(fields map[string]json.RawMessage, stdout io.Writer) (bool, int) {
	delivery, _, err := commandString(fields, "delivery")
	if err != nil {
		return false, s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if strings.TrimSpace(delivery) != "foreground" {
		return false, s.unsupported(stdout, "Desk v1 only injects synthetic foreground input; delivery background is not supported")
	}
	transport, _, err := commandString(fields, "transport")
	if err != nil {
		return false, s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	switch strings.TrimSpace(transport) {
	case "", "sendinput", "synthetic":
		return true, 0
	case "message":
		return false, s.unsupported(stdout, "transport message is not supported; Desk only injects synthetic input")
	default:
		return false, s.failure(stdout, "INVALID_ARGS", "transport must be sendinput or synthetic", 2)
	}
}

func topSnapshotID(fields map[string]json.RawMessage) (string, *adapterFailure) {
	value, exists, err := commandString(fields, "snapshot_id")
	if err != nil {
		return "", invalidAdapterFailure(err.Error())
	}
	if !exists {
		return "", nil
	}
	return strings.TrimSpace(value), nil
}

func pointSnapshotID(point map[string]json.RawMessage) (string, *adapterFailure) {
	value, exists, err := commandString(point, "snapshot_id")
	if err != nil {
		return "", invalidAdapterFailure(err.Error())
	}
	if !exists {
		return "", nil
	}
	return strings.TrimSpace(value), nil
}

// resolvePointSnapshot binds one PointRef to exactly one snapshot. A top-level
// snapshot_id and a PointRef snapshot_id that disagree are never mixed.
func resolvePointSnapshot(fields, point map[string]json.RawMessage) (string, *adapterFailure) {
	top, failure := topSnapshotID(fields)
	if failure != nil {
		return "", failure
	}
	pointSnap, failure := pointSnapshotID(point)
	if failure != nil {
		return "", failure
	}
	if top != "" && pointSnap != "" && top != pointSnap {
		return "", invalidAdapterFailure("snapshot_id conflict: the command and its PointRef name different snapshots")
	}
	if pointSnap != "" {
		return pointSnap, nil
	}
	if top != "" {
		return top, nil
	}
	return "", invalidAdapterFailure("PointRef.snapshot_id is required when no top-level snapshot_id is present")
}

// freshSnapshot observes the foreground target so act.vision.type/key (and a
// scroll without at) can bind to a real snapshot instead of guessing one.
func (s *execSession) freshSnapshot(fields map[string]json.RawMessage) (string, map[string]any, int, bool) {
	request := map[string]any{
		"task_id": s.taskID,
		"options": map[string]any{"frame": "none", "semantic": "none"},
	}
	if profileID, ok, err := commandString(fields, "profile_id"); err != nil {
		return "", failureReply(s.action, "INVALID_ARGS", err.Error(), nil), 2, false
	} else if ok && profileID != "" {
		request["profile_id"] = profileID
	}
	reply := s.newReply()
	payload, exit, ok := s.postJSON("/cu/v1/observe", request, reply)
	if !ok {
		return "", reply, exit, false
	}
	snapshotID := strings.TrimSpace(stringFieldValue(payload["snapshot_id"]))
	if snapshotID == "" {
		return "", failureReply(s.action, "E_OFFLINE",
			"the derived observation returned no snapshot_id; observe again", nil), 1, false
	}
	return snapshotID, reply, 0, true
}

func (s *execSession) actVisionClick(fields map[string]json.RawMessage, stdout io.Writer) int {
	if ok, code := s.requireForeground(fields, stdout); !ok {
		return code
	}
	pointObject, exists, err := commandObject(fields, "point")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if !exists {
		return s.failure(stdout, "INVALID_ARGS", "act.vision.click requires a point", 2)
	}
	snapshotID, failure := resolvePointSnapshot(fields, pointObject)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	point, failure := s.normalizedPoint(fields, "point", snapshotID)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	count := 1
	if value, ok, err := commandNumber(fields, "count"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		if value < 1 || value > 3 || math.Trunc(value) != value {
			return s.failure(stdout, "INVALID_ARGS", "click count must be an integer between 1 and 3", 2)
		}
		count = int(value)
	} else if value, ok, err := commandNumber(fields, "click_count"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		if value < 1 || value > 3 || math.Trunc(value) != value {
			return s.failure(stdout, "INVALID_ARGS", "click count must be an integer between 1 and 3", 2)
		}
		count = int(value)
	}
	if count < 1 || count > 3 {
		return s.failure(stdout, "INVALID_ARGS", "click count must be between 1 and 3", 2)
	}
	button, _, err := commandString(fields, "button")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	switch button {
	case "", "left", "right", "middle":
	default:
		return s.failure(stdout, "INVALID_ARGS", `button must be "left", "right" or "middle"`, 2)
	}
	if button == "" {
		button = "left"
	}
	action := map[string]any{
		"type":        "click",
		"target":      pointTarget(point),
		"button":      button,
		"click_count": count,
	}
	return s.postAct(fields, snapshotID, "auto", "desk_input", action, stdout)
}

func (s *execSession) actVisionType(fields map[string]json.RawMessage, stdout io.Writer) int {
	if ok, code := s.requireForeground(fields, stdout); !ok {
		return code
	}
	text, exists, err := commandString(fields, "text")
	if err != nil || !exists || text == "" {
		return s.failure(stdout, "INVALID_ARGS", "act.vision.type requires text", 2)
	}
	if len(text) > maxTextBytes {
		return s.failure(stdout, "INVALID_ARGS", "type text exceeds 64 KiB", 2)
	}
	action := map[string]any{"type": "type_text", "text": text}
	snapshotID, failure := s.snapshotForTyping(fields, action)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	return s.postAct(fields, snapshotID, "auto", "desk_input", action, stdout)
}

func (s *execSession) actVisionKey(fields map[string]json.RawMessage, stdout io.Writer) int {
	if ok, code := s.requireForeground(fields, stdout); !ok {
		return code
	}
	keys, err := keySequence(fields)
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	actionType := "press"
	if len(keys) > 1 {
		actionType = "hotkey"
	}
	action := map[string]any{"type": actionType, "keys": keys}
	snapshotID, failure := s.snapshotForTyping(fields, action)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	return s.postAct(fields, snapshotID, "auto", "desk_input", action, stdout)
}

func (s *execSession) snapshotForTyping(fields map[string]json.RawMessage, action map[string]any) (string, *adapterFailure) {
	pointObject, hasPoint, err := commandObject(fields, "point")
	if err != nil {
		return "", invalidAdapterFailure(err.Error())
	}
	if hasPoint {
		snapshotID, failure := resolvePointSnapshot(fields, pointObject)
		if failure != nil {
			return "", failure
		}
		point, failure := s.normalizedPoint(fields, "point", snapshotID)
		if failure != nil {
			return "", failure
		}
		action["target"] = pointTarget(point)
		return snapshotID, nil
	}
	snapshotID, failure := topSnapshotID(fields)
	if failure != nil {
		return "", failure
	}
	if snapshotID != "" {
		return snapshotID, nil
	}
	derived, reply, exit, ok := s.freshSnapshot(fields)
	if !ok {
		return "", failureFromReply(reply, exit)
	}
	return derived, nil
}

func (s *execSession) actVisionDrag(fields map[string]json.RawMessage, stdout io.Writer) int {
	if ok, code := s.requireForeground(fields, stdout); !ok {
		return code
	}
	fromObject, exists, err := commandObject(fields, "from")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if !exists {
		return s.failure(stdout, "INVALID_ARGS", "act.vision.drag requires from", 2)
	}
	toObject, exists, err := commandObject(fields, "to")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if !exists {
		return s.failure(stdout, "INVALID_ARGS", "act.vision.drag requires to", 2)
	}
	fromSnapshot, failure := resolvePointSnapshot(fields, fromObject)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	toSnapshot, failure := resolvePointSnapshot(fields, toObject)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	if fromSnapshot != toSnapshot {
		return s.failure(stdout, "INVALID_ARGS",
			"act.vision.drag from/to must use the same snapshot_id", 2)
	}
	from, failure := s.normalizedPoint(fields, "from", fromSnapshot)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	to, failure := s.normalizedPoint(fields, "to", toSnapshot)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	action := map[string]any{
		"type": "drag",
		"from": from,
		"to":   to,
	}
	if duration, ok, err := commandNumber(fields, "duration_ms"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		if duration < 0 || duration > 60000 || math.Trunc(duration) != duration {
			return s.failure(stdout, "INVALID_ARGS", "drag duration_ms must be an integer between 0 and 60000", 2)
		}
		action["duration_ms"] = int(duration)
	}
	return s.postAct(fields, fromSnapshot, "auto", "desk_input", action, stdout)
}

func (s *execSession) actVisionScroll(fields map[string]json.RawMessage, stdout io.Writer) int {
	if ok, code := s.requireForeground(fields, stdout); !ok {
		return code
	}
	direction, _, err := commandString(fields, "direction")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	switch direction {
	case "up", "down", "left", "right":
	default:
		return s.failure(stdout, "INVALID_ARGS",
			"scroll direction must be up, down, left or right", 2)
	}
	amountValue, exists, err := commandNumber(fields, "amount")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if !exists {
		amountValue = 3
	}
	amount := int(math.Round(amountValue))
	if amount < 1 {
		amount = 1
	}
	if amount > 50 {
		amount = 50
	}
	var snapshotID string
	var target map[string]any
	pointKey := "at"
	atObject, hasAt, err := commandObject(fields, "at")
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if !hasAt {
		pointKey = "point"
		atObject, hasAt, err = commandObject(fields, "point")
		if err != nil {
			return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
		}
	}
	if hasAt {
		var failure *adapterFailure
		snapshotID, failure = resolvePointSnapshot(fields, atObject)
		if failure != nil {
			return s.writeAdapterFailure(stdout, failure)
		}
		var point map[string]any
		point, failure = s.normalizedPoint(fields, pointKey, snapshotID)
		if failure != nil {
			return s.writeAdapterFailure(stdout, failure)
		}
		target = pointTarget(point)
	} else {
		var failure *adapterFailure
		snapshotID, failure = topSnapshotID(fields)
		if failure != nil {
			return s.writeAdapterFailure(stdout, failure)
		}
		if snapshotID == "" {
			var reply map[string]any
			var exit int
			var ok bool
			snapshotID, reply, exit, ok = s.freshSnapshot(fields)
			if !ok {
				_ = writeReply(stdout, reply, exit)
				return exit
			}
		}
		// The reference at is optional; Desk still needs a point, so use the
		// center of the bound snapshot rather than inventing a window.
		target = pointTarget(map[string]any{"space": "normalized_0_1", "x": 0.5, "y": 0.5})
	}
	action := map[string]any{
		"type":      "scroll",
		"target":    target,
		"direction": direction,
		"amount":    amount,
	}
	return s.postAct(fields, snapshotID, "auto", "desk_input", action, stdout)
}

func (s *execSession) actAXClick(fields map[string]json.RawMessage, stdout io.Writer) int {
	return s.actAX(fields, "click", stdout)
}

func (s *execSession) actAXSetText(fields map[string]json.RawMessage, stdout io.Writer) int {
	return s.actAX(fields, "set_value", stdout)
}

func (s *execSession) actAXPerform(fields map[string]json.RawMessage, stdout io.Writer) int {
	return s.actAX(fields, "invoke", stdout)
}

func (s *execSession) actAX(fields map[string]json.RawMessage, kind string, stdout io.Writer) int {
	snapshotID, element, err := s.snapshotAndElement(fields)
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	if snapshotID == "" {
		return s.failure(stdout, "INVALID_ARGS", "an element snapshot_id is required", 2)
	}
	index, ref, token, err := elementSelector(fields, element)
	if err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	}
	action := map[string]any{"type": kind}
	switch kind {
	case "click":
		count := 1
		if value, ok, err := commandNumber(fields, "count"); err != nil {
			return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
		} else if ok {
			if value < 1 || value > 3 || math.Trunc(value) != value {
				return s.failure(stdout, "INVALID_ARGS", "act.ax.click count must be an integer between 1 and 3", 2)
			}
			count = int(value)
		} else if value, ok, err := commandNumber(fields, "click_count"); err != nil {
			return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
		} else if ok {
			if value < 1 || value > 3 || math.Trunc(value) != value {
				return s.failure(stdout, "INVALID_ARGS", "act.ax.click count must be an integer between 1 and 3", 2)
			}
			count = int(value)
		}
		action["click_count"] = count
	case "set_value":
		text, exists, err := commandString(fields, "text")
		if err != nil || !exists || text == "" {
			return s.failure(stdout, "INVALID_ARGS", "act.ax.set_text requires text", 2)
		}
		if len(text) > maxTextBytes {
			return s.failure(stdout, "INVALID_ARGS", "set_text text exceeds 64 KiB", 2)
		}
		action["text"] = text
	case "invoke":
		pattern, _, err := commandString(fields, "action")
		if err != nil {
			return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
		}
		if pattern == "" {
			pattern, _, err = commandString(fields, "pattern")
			if err != nil {
				return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
			}
		}
		if pattern != "" {
			action["pattern"] = pattern
		}
	}
	resolved, failure := s.resolveElementRef(snapshotID, index, ref, token)
	if failure != nil {
		return s.writeAdapterFailure(stdout, failure)
	}
	action["target"] = map[string]any{"kind": "ref", "ref": resolved}
	return s.postAct(fields, snapshotID, "uia_pattern", "uia_pattern", action, stdout)
}

func (s *execSession) postAct(fields map[string]json.RawMessage, snapshotID, backend, path string, action map[string]any, stdout io.Writer) int {
	request := map[string]any{
		"request_id":      s.requestID,
		"task_id":         s.taskID,
		"idempotency_key": s.key,
		"snapshot_id":     snapshotID,
		"backend":         backend,
		"action":          action,
		"options":         map[string]any{"include_frames": true},
	}
	if version, ok, err := commandNumber(fields, "snapshot_version"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		if version <= 0 || math.Trunc(version) != version {
			return s.failure(stdout, "INVALID_ARGS", "snapshot_version must be a positive integer", 2)
		}
		request["snapshot_version"] = int64(version)
	}
	if profileID, ok, err := commandString(fields, "profile_id"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok && profileID != "" {
		request["profile_id"] = profileID
	}
	if timeout, ok, err := commandNumber(fields, "timeout_ms"); err != nil {
		return s.failure(stdout, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		if timeout <= 0 || timeout > 60000 || math.Trunc(timeout) != timeout {
			return s.failure(stdout, "INVALID_ARGS", "timeout_ms must be an integer between 1 and 60000", 2)
		}
		request["timeout_ms"] = int(timeout)
	}
	reply := s.newReply()
	reply["path"] = path
	payload, exit, ok := s.postJSON("/cu/v1/act", request, reply)
	if !ok {
		return writeReply(stdout, reply, exit)
	}
	finished := s.finishAct(reply, payload, path)
	if finished["ok"] == true {
		return writeReply(stdout, finished, 0)
	}
	return writeReply(stdout, finished, 1)
}

func (s *execSession) finishAct(reply map[string]any, payload map[string]any, path string) map[string]any {
	deskOK := boolField(payload["ok"], false)
	delivery := stringFieldValue(payload["delivery"])
	deskDelivery := delivery
	effect := payload["effect"]
	deskBackend := stringFieldValue(payload["backend"])
	if deskBackend != "" {
		path = backendPath(deskBackend, path)
	}
	verification, _ := payload["verification"].(map[string]any)
	verified := false
	if flag, ok := verification["ok"].(bool); ok && flag {
		verified = true
	}
	retryable := boolField(payload["retryable"], false)
	deskErr, _ := payload["error"].(map[string]any)
	deskCode, _ := deskErr["code"].(string)
	message := stringFieldValue(deskErr["message"])
	details, _ := deskErr["details"].(map[string]any)
	if details == nil {
		details = map[string]any{}
	}

	reply["ok"] = deskOK
	reply["verified"] = verified
	reply["effect"] = effect
	reply["path"] = path
	if deskOK {
		actionType := ""
		if echo, ok := payload["action"].(map[string]any); ok {
			actionType = stringFieldValue(echo["type"])
		}
		if actionType == "" {
			actionType = "action"
		}
		reply["message"] = actionType + " delivered"
		reply["code"] = nil
		if delivery == "" {
			delivery = "delivered_unverified"
			deskDelivery = delivery
		}
	} else {
		mapped, mappedDelivery := mapDeskError(http.StatusOK, deskCode, details)
		reply["code"] = mapped
		reply["message"] = message
		if message == "" {
			reply["message"] = "the action did not succeed"
		}
		// Desk's explicit delivery is authoritative: a timeout that says
		// not_delivered stays retry-safe, and an uncertain outcome is never
		// rewritten into a stronger claim.
		if delivery == "" {
			delivery = mappedDelivery
			deskDelivery = delivery
		}
		retryable = retryable && delivery == "not_delivered"
		if deskCode == "input_denied" && stringFieldValue(details["reason"]) == "foreground_required" {
			reply["escalation"] = map[string]any{"recommended": "foreground"}
		}
	}
	setReplyDisposition(reply, delivery, retryable && delivery == "not_delivered")

	detail := replyDetail(reply)
	desk := map[string]any{
		"request_id":        payload["request_id"],
		"action_id":         payload["action_id"],
		"task_id":           s.taskID,
		"profile_id":        profileValue(payload, "id"),
		"profile_version":   profileValue(payload, "version"),
		"delivery":          deskDelivery,
		"backend":           deskBackend,
		"idempotent_replay": payload["idempotent_replay"],
	}
	if deskCode != "" {
		desk["code"] = deskCode
		desk["details"] = details
	}
	detail["desk"] = desk
	detail["before"] = snapshotReference(payload["before"])
	detail["after"] = snapshotReference(payload["after"])
	if provider := stringFieldValue(details["provider"]); provider != "" {
		detail["provider"] = provider
	}
	if after, ok := payload["after"].(map[string]any); ok {
		reply["capture"] = s.captureFromAct(after)
	} else {
		reply["capture"] = nil
	}
	return reply
}

func profileValue(payload map[string]any, key string) any {
	profile, _ := payload["profile"].(map[string]any)
	return profile[key]
}

func backendPath(backend, fallback string) string {
	switch backend {
	case "desk_input", "desk_macro", "uia_pattern", "cdp":
		return backend
	}
	return fallback
}

func snapshotReference(value any) any {
	snapshot, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	return map[string]any{
		"snapshot_id":      snapshot["snapshot_id"],
		"snapshot_version": snapshot["snapshot_version"],
	}
}

func (s *execSession) captureFromAct(after map[string]any) map[string]any {
	snapshotID := stringFieldValue(after["snapshot_id"])
	image := frameImage(asMap(after["frame"]))
	var windowID int
	var elements []map[string]any
	semantic := map[string]any(nil)
	if snapshotID != "" {
		if payload, failure := s.fetchSnapshot(snapshotID); failure == nil {
			target, _ := payload["target"].(map[string]any)
			windowID = intField(target["window_id"])
			semantic, _ = payload["semantic"].(map[string]any)
			elements = semanticElements(semantic)
			if image == nil {
				image = frameImage(asMap(payload["frame"]))
			}
		}
	}
	mode := "none"
	if image != nil {
		mode = "vision"
	}
	if len(elements) > 0 {
		if image != nil {
			mode = "som"
		} else {
			mode = "ax"
		}
	}
	complete := true
	truncated := false
	subtreeTruncated := false
	var nodesObserved any
	if semantic != nil {
		complete = boolField(semantic["complete"], true)
		truncated = boolField(semantic["truncated"], false)
		subtreeTruncated = boolField(semantic["subtree_truncated"], false)
		nodesObserved = semantic["nodes_observed"]
	}
	return map[string]any{
		"snapshot_id":       snapshotID,
		"mode":              mode,
		"window_id":         windowID,
		"n_elements":        len(elements),
		"image":             image,
		"complete":          complete,
		"truncated":         truncated,
		"subtree_truncated": subtreeTruncated,
		"nodes_observed":    nodesObserved,
	}
}

func asMap(value any) map[string]any {
	if mapped, ok := value.(map[string]any); ok {
		return mapped
	}
	return nil
}

func (s *execSession) fetchSnapshot(snapshotID string) (map[string]any, *adapterFailure) {
	response, err := s.request(http.MethodGet, "/cu/v1/snapshots/"+url.PathEscape(snapshotID)+"?frame=file", nil)
	if err != nil {
		var tokenErr *tokenFileError
		if errors.As(err, &tokenErr) {
			return nil, &adapterFailure{code: "E_PERMISSION_MISSING", message: err.Error(), delivery: "not_delivered"}
		}
		return nil, &adapterFailure{code: "E_OFFLINE", message: err.Error(), delivery: "not_delivered", retryable: true}
	}
	payload, decodeErr := decodeJSONObject(response.Body)
	if decodeErr != nil {
		return nil, &adapterFailure{code: "E_OFFLINE",
			message: "the snapshot response is not JSON: " + decodeErr.Error(), delivery: "not_delivered", retryable: true}
	}
	if response.Status == http.StatusOK {
		return payload, nil
	}
	deskCode, message, details, deskRetryable := deskErrorPayload(response.Status, payload)
	code, delivery := mapDeskError(response.Status, deskCode, details)
	if response.Status >= 500 {
		code = "E_OFFLINE"
		delivery = "not_delivered"
		deskRetryable = true
	}
	return nil, &adapterFailure{
		code:      code,
		message:   message,
		delivery:  delivery,
		retryable: deskRetryable && delivery == "not_delivered",
		details:   details,
	}
}

func (s *execSession) resolveElementRef(snapshotID string, index int, ref, token string) (string, *adapterFailure) {
	payload, failure := s.fetchSnapshot(snapshotID)
	if failure != nil {
		return "", failure
	}
	semantic, _ := payload["semantic"].(map[string]any)
	elements := semanticElements(semantic)
	if len(elements) == 0 {
		return "", &adapterFailure{code: "UNSUPPORTED_CAPABILITY",
			message:  "the snapshot has no semantic elements (UIA/CDP is not enabled or not implemented)",
			delivery: "not_delivered"}
	}
	found := findElement(elements, index, ref, token)
	if found == nil {
		return "", staleAdapterFailure("the element is not in this snapshot; observe again")
	}
	return stringFieldValue(found["ref"]), nil
}

func (s *execSession) normalizedPoint(fields map[string]json.RawMessage, key, snapshotID string) (map[string]any, *adapterFailure) {
	point, exists, err := commandObject(fields, key)
	if err != nil {
		return nil, invalidAdapterFailure(err.Error())
	}
	if !exists {
		return nil, invalidAdapterFailure(key + " point is required")
	}
	space, hasSpace, err := commandString(point, "space")
	if err != nil {
		return nil, invalidAdapterFailure(err.Error())
	}
	if !hasSpace || strings.TrimSpace(space) == "" {
		return nil, invalidAdapterFailure(key + ".space is required (normalized_1000 or pixels)")
	}
	space = strings.TrimSpace(space)
	x, hasX, err := commandNumber(point, "x")
	if err != nil {
		return nil, invalidAdapterFailure(err.Error())
	}
	y, hasY, err := commandNumber(point, "y")
	if err != nil {
		return nil, invalidAdapterFailure(err.Error())
	}
	if !hasX || !hasY {
		return nil, invalidAdapterFailure(key + " requires x and y")
	}
	switch space {
	case "normalized_0_1":
		if !insideNormalized(x) || !insideNormalized(y) {
			return nil, invalidAdapterFailure(key + " is outside the normalized frame")
		}
		return map[string]any{"space": "normalized_0_1", "x": x, "y": y}, nil
	case "normalized_1000":
		nx := x / 1000
		ny := y / 1000
		if !insideNormalized(nx) || !insideNormalized(ny) {
			return nil, invalidAdapterFailure(key + " is outside the normalized frame")
		}
		return map[string]any{"space": "normalized_0_1", "x": nx, "y": ny}, nil
	case "pixels":
		dimensions, failure := s.frameDimensions(snapshotID)
		if failure != nil {
			return nil, failure
		}
		if x < 0 || y < 0 || int(x) >= dimensions.width || int(y) >= dimensions.height {
			return nil, staleAdapterFailure(key + " is outside the frame image; observe again")
		}
		return map[string]any{
			"space": "normalized_0_1",
			"x":     (x + 0.5) / float64(dimensions.width),
			"y":     (y + 0.5) / float64(dimensions.height),
		}, nil
	default:
		return nil, invalidAdapterFailure(key + ".space must be normalized_1000 or pixels")
	}
}

func insideNormalized(value float64) bool {
	return value >= 0 && value <= 1
}

func (s *execSession) frameDimensions(snapshotID string) (frameDimensions, *adapterFailure) {
	if s.dims == nil {
		s.dims = map[string]frameDimensions{}
	}
	if cached, ok := s.dims[snapshotID]; ok {
		if !cached.ok {
			return cached, staleAdapterFailure("the snapshot has no frame image; observe with frame=file and use frame pixels")
		}
		return cached, nil
	}
	if snapshotID == "" {
		return frameDimensions{}, invalidAdapterFailure("pixels coordinates require snapshot_id")
	}
	payload, failure := s.fetchSnapshot(snapshotID)
	if failure != nil {
		return frameDimensions{}, failure
	}
	frame, _ := payload["frame"].(map[string]any)
	width := intField(frame["width"])
	height := intField(frame["height"])
	dimensions := frameDimensions{width: width, height: height, ok: stringFieldValue(frame["mode"]) == "file" && width > 0 && height > 0}
	s.dims[snapshotID] = dimensions
	if !dimensions.ok {
		return dimensions, staleAdapterFailure("the snapshot has no frame image; observe with frame=file and use frame pixels")
	}
	return dimensions, nil
}

func pointTarget(point map[string]any) map[string]any {
	return map[string]any{
		"kind":  "point",
		"space": point["space"],
		"x":     point["x"],
		"y":     point["y"],
	}
}

func keySequence(fields map[string]json.RawMessage) ([]string, error) {
	key, hasKey, err := commandString(fields, "key")
	if err != nil {
		return nil, err
	}
	if hasKey && strings.TrimSpace(key) != "" {
		return splitKeySequence(key)
	}
	raw, exists := fields["keys"]
	if !exists || string(raw) == "null" {
		return nil, errors.New("act.vision.key requires keys")
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		// Reference shape: keys is a single string such as "ctrl+s".
		return splitKeySequence(text)
	}
	var values []string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, errors.New("act.vision.key requires keys as a string or an array of strings")
	}
	if len(values) == 0 {
		return nil, errors.New("act.vision.key requires at least one key")
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.ToLower(strings.TrimSpace(value))
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("act.vision.key requires at least one key")
	}
	return out, nil
}

func splitKeySequence(value string) ([]string, error) {
	parts := strings.Split(value, "+")
	keys := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.ToLower(strings.TrimSpace(part))
		if trimmed != "" {
			keys = append(keys, trimmed)
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("keys must name at least one key")
	}
	return keys, nil
}
