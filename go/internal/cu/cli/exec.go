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
	name, exists, err := commandString(fields, "name")
	if err != nil || !exists || strings.TrimSpace(name) == "" {
		message := "command.name must be a non-empty string"
		if err != nil {
			message = err.Error()
		}
		return writeFailure(stdout, "", "INVALID_ARGS", message, 2)
	}
	name = strings.TrimSpace(name)
	if !referenceCommands[name] {
		return writeFailure(stdout, name, "E_EXECUTION",
			fmt.Sprintf("unknown computer-adapter/0.1 command %q", name), 1)
	}
	if message, unsupported := unsupportedReferenceCommands[name]; unsupported {
		return writeReply(stdout, unsupportedReply(name, message), 1)
	}

	switch name {
	case "meta.wait":
		return runMetaWait(fields, stdout)
	case "meta.capabilities":
		return runMetaCapabilities(fields, stdout)
	}

	session := &execSession{action: name}
	if strings.HasPrefix(name, "observe.") || strings.HasPrefix(name, "act.") {
		taskID, err := resolveTaskID(fields)
		if err != nil {
			return writeReply(stdout, failureReply(name, "INVALID_ARGS", err.Error(), map[string]any{
				"reason": "task_id_required",
			}), 2)
		}
		if taskID == "" {
			return writeReply(stdout, failureReply(name, "INVALID_ARGS",
				"task_id_required: command.task_id or DESK_CU_TASK_ID is required for observe/act commands",
				map[string]any{"reason": "task_id_required"}), 2)
		}
		session.taskID = taskID
	}
	if strings.HasPrefix(name, "act.") {
		key, err := resolveIdempotencyKey(fields)
		if err != nil {
			return writeReply(stdout, failureReply(name, "INVALID_ARGS", err.Error(), map[string]any{
				"reason": "idempotency_key_required",
			}), 2)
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
	s.cfg = adapterConfig{
		baseURL:  baseURL,
		token:    loadToken(),
		stateDir: stateDir,
		timeout:  requestTimeout(),
	}
	return nil
}

func (s *execSession) newReply() map[string]any {
	reply := newActionReply(s.action)
	reply["id"] = s.replyID
	return reply
}

func (s *execSession) request(method, path string, payload any) (adapterResponse, error) {
	if err := s.ensureConnected(); err != nil {
		return adapterResponse{}, &adapterRequestError{err: err}
	}
	timeout := s.timeout
	if timeout <= 0 {
		timeout = s.cfg.timeout
	}
	return s.cfg.do(method, path, payload, timeout)
}

func (s *execSession) requestFailure(reply map[string]any, err error) (map[string]any, int) {
	var requestErr *adapterRequestError
	if errors.As(err, &requestErr) {
		if !requestErr.sent {
			reply["message"] = "Desk CU service unreachable; the command was not delivered: " + err.Error()
			reply["code"] = "E_OFFLINE"
			setReplyDisposition(reply, "not_delivered", true)
			return reply, 1
		}
		reply["message"] = "the desk connection dropped after the command was sent; the outcome is unknown: " + err.Error()
		reply["code"] = "ACTION_OUTCOME_UNKNOWN"
		setReplyDisposition(reply, "delivery_uncertain", false)
		return reply, 1
	}
	reply["message"] = err.Error()
	reply["code"] = "E_INTERNAL"
	setReplyDisposition(reply, "not_delivered", false)
	return reply, 1
}

func (s *execSession) deskFailure(reply map[string]any, status int, payload map[string]any) (map[string]any, int) {
	deskCode, message, details, deskRetryable := deskErrorPayload(status, payload)
	code, delivery, mappedRetryable := mapDeskError(status, deskCode, details)
	reply["ok"] = false
	reply["code"] = code
	reply["message"] = message
	setReplyDisposition(reply, delivery, deskRetryable && mappedRetryable && delivery == "not_delivered")
	if deskCode == "input_denied" && stringFieldValue(details["reason"]) == "foreground_required" {
		reply["escalation"] = map[string]any{"recommended": "foreground"}
	}
	desk := map[string]any{"code": deskCode, "message": message, "details": details}
	if requestID, ok := payload["request_id"].(string); ok && requestID != "" {
		desk["request_id"] = requestID
	}
	replyDetail(reply)["desk"] = desk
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
		reply["message"] = "Desk CU returned a non-JSON response: " + err.Error()
		reply["code"] = "E_INTERNAL"
		setReplyDisposition(reply, "not_delivered", false)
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
		reply["message"] = "Desk CU returned a non-JSON response: " + err.Error()
		reply["code"] = "E_INTERNAL"
		setReplyDisposition(reply, "not_delivered", false)
		return reply, 1, false
	}
	if response.Status != http.StatusOK {
		updated, exit := s.deskFailure(reply, response.Status, decoded)
		return updated, exit, false
	}
	return decoded, 0, true
}

/* ------------------------------------------------------------------------- */
/* meta                                                                       */
/* ------------------------------------------------------------------------- */

func runMetaWait(fields map[string]json.RawMessage, stdout io.Writer) int {
	seconds, exists, err := commandNumber(fields, "seconds")
	if err != nil {
		return writeFailure(stdout, "meta.wait", "INVALID_ARGS", err.Error(), 2)
	}
	if !exists {
		return writeFailure(stdout, "meta.wait", "INVALID_ARGS", "meta.wait requires seconds", 2)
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
	reply["ok"] = true
	reply["message"] = fmt.Sprintf("waited %dms; observe again for fresh state", waited.Milliseconds())
	reply["effect"] = "unverifiable"
	setReplyDisposition(reply, "delivered_verified", false)
	replyDetail(reply)["waited_ms"] = waited.Milliseconds()
	return writeReply(stdout, reply, 0)
}

func runMetaCapabilities(fields map[string]json.RawMessage, stdout io.Writer) int {
	_ = fields
	session := &execSession{action: "meta.capabilities"}
	session.timeout = requestTimeout()
	reply := session.newReply()
	payload, exit, ok := session.getJSON("/cu/v1/meta", reply)
	if !ok {
		return writeReply(stdout, reply, exit)
	}
	reply["ok"] = true
	reply["message"] = "capabilities"
	reply["effect"] = "unverifiable"
	setReplyDisposition(reply, "delivered_verified", false)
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
		return writeFailure(stdout, s.action, "INVALID_ARGS", "observe.capture requires mode vision|ax|som", 2)
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "vision" && mode != "ax" && mode != "som" {
		return writeFailure(stdout, s.action, "INVALID_ARGS", "observe.capture.mode must be vision, ax or som", 2)
	}
	target, hasTarget, err := commandObject(fields, "target")
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	request := map[string]any{
		"task_id": s.taskID,
		"options": map[string]any{},
	}
	if requestID, ok, _ := commandString(fields, "request_id"); ok && requestID != "" {
		request["request_id"] = requestID
	}
	if profileID, ok, _ := commandString(fields, "profile_id"); ok && profileID != "" {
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
	if hasTarget {
		if bundle, ok, _ := commandString(target, "bundle_id"); ok && strings.TrimSpace(bundle) != "" {
			return writeReply(stdout, unsupportedReply(s.action,
				"bundle_id target matching is not supported on Windows"), 1)
		}
		window := map[string]any{}
		app := map[string]any{}
		if windowID, ok, err := commandNumber(target, "window_id"); err != nil {
			return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
		} else if ok {
			window["window_id"] = int(windowID)
		}
		if pid, ok, err := commandNumber(target, "pid"); err != nil {
			return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
		} else if ok {
			window["pid"] = int(pid)
		}
		if title, ok, _ := commandString(target, "title"); ok && title != "" {
			app["window_title"] = title
		}
		if title, ok, _ := commandString(target, "window_title"); ok && title != "" {
			app["window_title"] = title
		}
		if exe, ok, _ := commandString(target, "exe"); ok && exe != "" {
			app["exe"] = exe
		}
		if class, ok, _ := commandString(target, "window_class"); ok && class != "" {
			app["window_class"] = class
		}
		if rawURL, ok, _ := commandString(target, "url"); ok && rawURL != "" {
			app["url"] = rawURL
		}
		if domain, ok, _ := commandString(target, "domain"); ok && domain != "" {
			app["domain"] = domain
		}
		if len(window) > 0 {
			request["window"] = window
		}
		if len(app) > 0 {
			request["app"] = app
		}
	}
	if region, hasRegion, err := commandObject(fields, "region"); err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	} else if hasRegion {
		converted, err := normalizedRegion(region)
		if err != nil {
			return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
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
		return writeReply(stdout, failureReply(s.action, "E_OFFLINE",
			"the observation returned no frame; observe again", nil), 1)
	}
	if (mode == "ax" || mode == "som") && len(elements) == 0 {
		return writeReply(stdout, unsupportedReply(s.action,
			"this Profile produced no semantic snapshot (UIA/CDP is not enabled or not implemented)"), 1)
	}
	if mode == "som" && image == nil {
		return writeReply(stdout, unsupportedReply(s.action,
			"som requires both a frame image and indexed semantic elements"), 1)
	}

	reply["ok"] = true
	reply["message"] = "capture complete"
	reply["effect"] = "unverifiable"
	setReplyDisposition(reply, "delivered_verified", false)
	reply["capture"] = captureFromObservation(payload, mode, image, elements)
	detail := replyDetail(reply)
	detail["snapshot_id"] = payload["snapshot_id"]
	detail["snapshot_version"] = payload["snapshot_version"]
	detail["profile"] = payload["profile"]
	detail["observers"] = payload["observers"]
	detail["target"] = payload["target"]
	detail["capture_bounds"] = payload["capture_bounds"]
	detail["frame"] = sanitizeFrame(frame)
	if len(elements) > 0 {
		detail["elements"] = elements
	}
	if semantic != nil {
		detail["semantic"] = map[string]any{
			"provider":       semantic["provider"],
			"complete":       semantic["complete"],
			"truncated":      semantic["truncated"],
			"nodes_observed": semantic["nodes_observed"],
		}
	}
	return writeReply(stdout, reply, 0)
}

func normalizedRegion(region map[string]json.RawMessage) (map[string]any, error) {
	space, _, err := commandString(region, "space")
	if err != nil {
		return nil, err
	}
	space = strings.TrimSpace(space)
	if space == "" {
		space = "normalized_0_1"
	}
	if space != "normalized_0_1" && space != "normalized_1000" && space != "pixels" {
		return nil, fmt.Errorf("region.space must be normalized_0_1, normalized_1000 or pixels")
	}
	values := map[string]float64{}
	for _, key := range []string{"x", "y", "w", "h"} {
		value, exists, err := commandNumber(region, key)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, fmt.Errorf("region requires x, y, w and h")
		}
		if space == "normalized_1000" {
			value /= 1000
		}
		values[key] = value
	}
	if values["w"] <= 0 || values["h"] <= 0 {
		return nil, fmt.Errorf("region width and height must be positive")
	}
	if space != "pixels" {
		if values["x"] < 0 || values["y"] < 0 ||
			values["x"]+values["w"] > 1+1e-9 || values["y"]+values["h"] > 1+1e-9 {
			return nil, fmt.Errorf("region must stay inside 0..1")
		}
	}
	targetSpace := space
	if space == "normalized_1000" {
		targetSpace = "normalized_0_1"
	}
	return map[string]any{
		"space": targetSpace,
		"x":     values["x"],
		"y":     values["y"],
		"w":     values["w"],
		"h":     values["h"],
	}, nil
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
	raw, _ := semantic["elements"].([]any)
	elements := make([]map[string]any, 0, len(raw))
	for index, item := range raw {
		element, ok := item.(map[string]any)
		if !ok {
			continue
		}
		elements = append(elements, map[string]any{
			"index":   index + 1,
			"ref":     element["ref"],
			"role":    element["role"],
			"name":    element["name"],
			"value":   maskedValue(element),
			"bounds":  element["bounds"],
			"states":  element["states"],
			"actions": element["actions"],
		})
	}
	return elements
}

func maskedValue(element map[string]any) any {
	states, _ := element["states"].([]any)
	for _, state := range states {
		if stringFieldValue(state) == "sensitive" {
			return nil
		}
	}
	return element["value"]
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
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	if snapshotID == "" {
		return writeFailure(stdout, s.action, "INVALID_ARGS",
			"observe.ax_read requires snapshot_id", 2)
	}
	index, ref, token, err := elementSelector(fields, element)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	attrs, hasAttrs, err := commandStringSlice(fields, "attrs")
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	if hasAttrs {
		for _, attr := range attrs {
			if !allowedAXAttribute(attr) {
				return writeReply(stdout, unsupportedReply(s.action,
					"attribute "+attr+" is not readable in v1"), 1)
			}
		}
	}

	reply := s.newReply()
	payload, exit, ok := s.getJSON("/cu/v1/snapshots/"+url.PathEscape(snapshotID), reply)
	if !ok {
		return writeReply(stdout, reply, exit)
	}
	semantic, _ := payload["semantic"].(map[string]any)
	elements := semanticElements(semantic)
	if len(elements) == 0 {
		return writeReply(stdout, unsupportedReply(s.action,
			"the snapshot has no semantic elements (UIA/CDP is not enabled or not implemented)"), 1)
	}
	found := findElement(elements, index, ref, token)
	if found == nil {
		return writeReply(stdout, failureReply(s.action, "STALE_TARGET",
			"the element is not in this snapshot; observe again", nil), 1)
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
	setReplyDisposition(reply, "delivered_verified", false)
	detail := replyDetail(reply)
	detail["snapshot_id"] = payload["snapshot_id"]
	detail["element"] = found
	detail["attrs"] = selected
	return writeReply(stdout, reply, 0)
}

func (s *execSession) observeAXQuery(fields map[string]json.RawMessage, stdout io.Writer) int {
	snapshotID, _, err := s.snapshotAndElement(fields)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	if snapshotID == "" {
		return writeFailure(stdout, s.action, "INVALID_ARGS",
			"observe.ax_query requires snapshot_id", 2)
	}
	if _, ok, _ := commandString(fields, "path_contains"); ok {
		return writeReply(stdout, unsupportedReply(s.action,
			"path_contains is not supported in v1"), 1)
	}
	if _, ok, _ := commandStringSlice(fields, "attrs"); ok {
		return writeReply(stdout, unsupportedReply(s.action,
			"attrs filtering is not supported by observe.ax_query in v1"), 1)
	}
	role, _, _ := commandString(fields, "role")
	titleContains, _, _ := commandString(fields, "title_contains")
	limit := axReadLimit
	if requested, ok, _ := commandNumber(fields, "limit"); ok && requested > 0 {
		limit = int(requested)
	}
	if limit > axReadLimit {
		limit = axReadLimit
	}

	reply := s.newReply()
	payload, exit, ok := s.getJSON("/cu/v1/snapshots/"+url.PathEscape(snapshotID), reply)
	if !ok {
		return writeReply(stdout, reply, exit)
	}
	semantic, _ := payload["semantic"].(map[string]any)
	elements := semanticElements(semantic)
	if len(elements) == 0 {
		return writeReply(stdout, unsupportedReply(s.action,
			"the snapshot has no semantic elements (UIA/CDP is not enabled or not implemented)"), 1)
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
	setReplyDisposition(reply, "delivered_verified", false)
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
		if value, ok, _ := commandString(element, "snapshot_id"); ok && value != "" {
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
		return false, writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	if strings.TrimSpace(delivery) != "foreground" {
		return false, writeReply(stdout, unsupportedReply(s.action,
			"Desk v1 only injects synthetic foreground input; delivery background is not supported"), 1)
	}
	transport, _, err := commandString(fields, "transport")
	if err != nil {
		return false, writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	if strings.TrimSpace(transport) == "message" {
		return false, writeReply(stdout, unsupportedReply(s.action,
			"transport message is not supported; Desk only injects synthetic input"), 1)
	}
	if transport != "" && strings.TrimSpace(transport) != "synthetic" {
		return false, writeFailure(stdout, s.action, "INVALID_ARGS", "transport must be synthetic", 2)
	}
	return true, 0
}

func (s *execSession) actVisionClick(fields map[string]json.RawMessage, stdout io.Writer) int {
	if ok, code := s.requireForeground(fields, stdout); !ok {
		return code
	}
	snapshotID, err := s.commandSnapshotID(fields)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	point, err := s.normalizedPoint(fields, "point")
	if err != nil {
		return writePointFailure(stdout, s.action, err)
	}
	count := 1
	if value, ok, err := commandNumber(fields, "count"); err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		count = int(value)
	} else if value, ok, err := commandNumber(fields, "click_count"); err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		count = int(value)
	}
	if count < 1 || count > 3 {
		return writeFailure(stdout, s.action, "INVALID_ARGS", "click count must be between 1 and 3", 2)
	}
	button, _, err := commandString(fields, "button")
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	switch button {
	case "", "left", "right", "middle":
	default:
		return writeFailure(stdout, s.action, "INVALID_ARGS", `button must be "left", "right" or "middle"`, 2)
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
	snapshotID, err := s.commandSnapshotID(fields)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	text, exists, err := commandString(fields, "text")
	if err != nil || !exists || text == "" {
		return writeFailure(stdout, s.action, "INVALID_ARGS", "act.vision.type requires text", 2)
	}
	action := map[string]any{"type": "type_text", "text": text}
	if point, hasPoint, err := s.optionalPoint(fields, "point"); err != nil {
		return writePointFailure(stdout, s.action, err)
	} else if hasPoint {
		action["target"] = pointTarget(point)
	}
	return s.postAct(fields, snapshotID, "auto", "desk_input", action, stdout)
}

func (s *execSession) actVisionKey(fields map[string]json.RawMessage, stdout io.Writer) int {
	if ok, code := s.requireForeground(fields, stdout); !ok {
		return code
	}
	snapshotID, err := s.commandSnapshotID(fields)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	keys, err := keySequence(fields)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	actionType := "press"
	if len(keys) > 1 {
		actionType = "hotkey"
	}
	action := map[string]any{"type": actionType, "keys": keys}
	return s.postAct(fields, snapshotID, "auto", "desk_input", action, stdout)
}

func (s *execSession) actVisionDrag(fields map[string]json.RawMessage, stdout io.Writer) int {
	if ok, code := s.requireForeground(fields, stdout); !ok {
		return code
	}
	snapshotID, err := s.commandSnapshotID(fields)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	from, err := s.normalizedPoint(fields, "from")
	if err != nil {
		return writePointFailure(stdout, s.action, err)
	}
	to, err := s.normalizedPoint(fields, "to")
	if err != nil {
		return writePointFailure(stdout, s.action, err)
	}
	action := map[string]any{
		"type": "drag",
		"from": from,
		"to":   to,
	}
	if duration, ok, err := commandNumber(fields, "duration_ms"); err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		action["duration_ms"] = int(duration)
	}
	return s.postAct(fields, snapshotID, "auto", "desk_input", action, stdout)
}

func (s *execSession) actVisionScroll(fields map[string]json.RawMessage, stdout io.Writer) int {
	if ok, code := s.requireForeground(fields, stdout); !ok {
		return code
	}
	snapshotID, err := s.commandSnapshotID(fields)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	direction, _, err := commandString(fields, "direction")
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	switch direction {
	case "up", "down", "left", "right":
	default:
		return writeFailure(stdout, s.action, "INVALID_ARGS",
			"scroll direction must be up, down, left or right", 2)
	}
	amountValue, exists, err := commandNumber(fields, "amount")
	if err != nil || !exists {
		return writeFailure(stdout, s.action, "INVALID_ARGS", "scroll requires a numeric amount", 2)
	}
	amount := int(math.Round(amountValue))
	if amount < 1 {
		amount = 1
	}
	if amount > 50 {
		amount = 50
	}
	point, hasPoint, err := s.optionalPoint(fields, "at")
	if err != nil {
		return writePointFailure(stdout, s.action, err)
	}
	if !hasPoint {
		point, hasPoint, err = s.optionalPoint(fields, "point")
		if err != nil {
			return writePointFailure(stdout, s.action, err)
		}
	}
	if !hasPoint {
		return writeFailure(stdout, s.action, "INVALID_ARGS", "scroll requires an at point", 2)
	}
	action := map[string]any{
		"type":      "scroll",
		"target":    pointTarget(point),
		"direction": direction,
		"amount":    amount,
	}
	return s.postAct(fields, snapshotID, "auto", "desk_input", action, stdout)
}

func (s *execSession) actAXClick(fields map[string]json.RawMessage, stdout io.Writer) int {
	return s.actAX(fields, "click", stdout)
}

func (s *execSession) actAXSetText(fields map[string]json.RawMessage, stdout io.Writer) int {
	return s.actAX(fields, "set_text", stdout)
}

func (s *execSession) actAXPerform(fields map[string]json.RawMessage, stdout io.Writer) int {
	return s.actAX(fields, "perform", stdout)
}

func (s *execSession) actAX(fields map[string]json.RawMessage, kind string, stdout io.Writer) int {
	snapshotID, element, err := s.snapshotAndElement(fields)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	if snapshotID == "" {
		return writeFailure(stdout, s.action, "INVALID_ARGS", "an element snapshot_id is required", 2)
	}
	index, ref, token, err := elementSelector(fields, element)
	if err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	}
	resolved, err := s.resolveElementRef(snapshotID, index, ref, token)
	if err != nil {
		return writeReply(stdout, failureReply(s.action, "STALE_TARGET", err.Error(), nil), 1)
	}
	action := map[string]any{
		"type":   kind,
		"target": map[string]any{"kind": "ref", "ref": resolved},
	}
	switch kind {
	case "click":
		count := 1
		if value, ok, _ := commandNumber(fields, "count"); ok {
			count = int(value)
		} else if value, ok, _ := commandNumber(fields, "click_count"); ok {
			count = int(value)
		}
		action["click_count"] = count
	case "set_text":
		text, exists, err := commandString(fields, "text")
		if err != nil || !exists || text == "" {
			return writeFailure(stdout, s.action, "INVALID_ARGS", "act.ax.set_text requires text", 2)
		}
		action["text"] = text
	case "perform":
		pattern, _, err := commandString(fields, "action")
		if err != nil {
			return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
		}
		if pattern == "" {
			pattern, _, _ = commandString(fields, "pattern")
		}
		if pattern != "" {
			action["pattern"] = pattern
		}
	}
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
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		request["snapshot_version"] = int64(version)
	}
	if profileID, ok, _ := commandString(fields, "profile_id"); ok && profileID != "" {
		request["profile_id"] = profileID
	}
	if timeout, ok, err := commandNumber(fields, "timeout_ms"); err != nil {
		return writeFailure(stdout, s.action, "INVALID_ARGS", err.Error(), 2)
	} else if ok {
		request["timeout_ms"] = int(timeout)
	}
	reply := s.newReply()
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
	if delivery == "" {
		delivery = "delivered_unverified"
	}
	deskDelivery = delivery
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
	} else {
		mapped, mappedDelivery, mappedRetryable := mapDeskError(http.StatusOK, deskCode, details)
		reply["code"] = mapped
		reply["message"] = message
		if message == "" {
			reply["message"] = "the action did not succeed"
		}
		if mappedDelivery != "not_delivered" {
			delivery = mappedDelivery
		}
		retryable = retryable && mappedRetryable && delivery == "not_delivered"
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
		if payload, ok := s.fetchSnapshot(snapshotID); ok {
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

func (s *execSession) fetchSnapshot(snapshotID string) (map[string]any, bool) {
	response, err := s.request(http.MethodGet, "/cu/v1/snapshots/"+url.PathEscape(snapshotID)+"?frame=file", nil)
	if err != nil || response.Status != http.StatusOK {
		return nil, false
	}
	payload, err := decodeJSONObject(response.Body)
	if err != nil {
		return nil, false
	}
	return payload, true
}

func (s *execSession) resolveElementRef(snapshotID string, index int, ref, token string) (string, error) {
	payload, ok := s.fetchSnapshot(snapshotID)
	if !ok {
		return "", errors.New("the snapshot is expired or evicted; observe again")
	}
	semantic, _ := payload["semantic"].(map[string]any)
	elements := semanticElements(semantic)
	if len(elements) == 0 {
		return "", errors.New("the snapshot has no semantic elements; observe again")
	}
	found := findElement(elements, index, ref, token)
	if found == nil {
		return "", errors.New("the element is not in this snapshot; observe again")
	}
	return stringFieldValue(found["ref"]), nil
}

func (s *execSession) commandSnapshotID(fields map[string]json.RawMessage) (string, error) {
	snapshotID, _, err := commandString(fields, "snapshot_id")
	if err != nil {
		return "", err
	}
	if snap, ok, err := commandObject(fields, "point"); err != nil {
		return "", err
	} else if ok {
		if value, ok, _ := commandString(snap, "snapshot_id"); ok && value != "" {
			snapshotID = value
		}
	}
	if strings.TrimSpace(snapshotID) == "" {
		return "", errors.New("snapshot_id is required")
	}
	return strings.TrimSpace(snapshotID), nil
}

func (s *execSession) optionalPoint(fields map[string]json.RawMessage, key string) (map[string]any, bool, error) {
	if _, ok, err := commandObject(fields, key); err != nil {
		return nil, false, err
	} else if !ok {
		return nil, false, nil
	}
	point, err := s.normalizedPoint(fields, key)
	return point, err == nil, err
}

func (s *execSession) normalizedPoint(fields map[string]json.RawMessage, key string) (map[string]any, error) {
	point, exists, err := commandObject(fields, key)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("%s point is required", key)
	}
	space, _, err := commandString(point, "space")
	if err != nil {
		return nil, err
	}
	space = strings.TrimSpace(space)
	if space == "" {
		space = "normalized_0_1"
	}
	x, hasX, err := commandNumber(point, "x")
	if err != nil {
		return nil, err
	}
	y, hasY, err := commandNumber(point, "y")
	if err != nil {
		return nil, err
	}
	if !hasX || !hasY {
		return nil, fmt.Errorf("%s requires x and y", key)
	}
	switch space {
	case "normalized_0_1":
		if !insideNormalized(x) || !insideNormalized(y) {
			return nil, fmt.Errorf("%s is outside the normalized frame", key)
		}
		return map[string]any{"space": "normalized_0_1", "x": x, "y": y}, nil
	case "normalized_1000":
		nx := x / 1000
		ny := y / 1000
		if !insideNormalized(nx) || !insideNormalized(ny) {
			return nil, fmt.Errorf("%s is outside the normalized frame", key)
		}
		return map[string]any{"space": "normalized_0_1", "x": nx, "y": ny}, nil
	case "pixels":
		snapshotID, _, _ := commandString(point, "snapshot_id")
		if snapshotID == "" {
			snapshotID, _, _ = commandString(fields, "snapshot_id")
		}
		dimensions, err := s.frameDimensions(strings.TrimSpace(snapshotID))
		if err != nil {
			return nil, err
		}
		if x < 0 || y < 0 || int(x) >= dimensions.width || int(y) >= dimensions.height {
			return nil, staleTarget("%s is outside the frame image; observe again", key)
		}
		return map[string]any{
			"space": "normalized_0_1",
			"x":     (x + 0.5) / float64(dimensions.width),
			"y":     (y + 0.5) / float64(dimensions.height),
		}, nil
	default:
		return nil, fmt.Errorf("%s.space must be normalized_1000, pixels or normalized_0_1", key)
	}
}

func insideNormalized(value float64) bool {
	return value >= 0 && value <= 1
}

type staleTargetError struct{ message string }

func (e *staleTargetError) Error() string { return e.message }

func staleTarget(format string, args ...any) error {
	return &staleTargetError{message: fmt.Sprintf(format, args...)}
}

func writePointFailure(stdout io.Writer, action string, err error) int {
	var stale *staleTargetError
	if errors.As(err, &stale) {
		return writeReply(stdout, failureReply(action, "STALE_TARGET", err.Error(), nil), 1)
	}
	return writeFailure(stdout, action, "INVALID_ARGS", err.Error(), 2)
}

func (s *execSession) frameDimensions(snapshotID string) (frameDimensions, error) {
	if s.dims == nil {
		s.dims = map[string]frameDimensions{}
	}
	if cached, ok := s.dims[snapshotID]; ok {
		if !cached.ok {
			return cached, staleTarget("the snapshot has no frame image; observe with frame=file and use frame pixels")
		}
		return cached, nil
	}
	if snapshotID == "" {
		return frameDimensions{}, errors.New("pixels coordinates require snapshot_id")
	}
	payload, ok := s.fetchSnapshot(snapshotID)
	if !ok {
		return frameDimensions{}, staleTarget("the snapshot is expired or evicted; observe again")
	}
	frame, _ := payload["frame"].(map[string]any)
	width := intField(frame["width"])
	height := intField(frame["height"])
	dimensions := frameDimensions{width: width, height: height, ok: stringFieldValue(frame["mode"]) == "file" && width > 0 && height > 0}
	s.dims[snapshotID] = dimensions
	if !dimensions.ok {
		return dimensions, staleTarget("the snapshot has no frame image; observe with frame=file and use frame pixels")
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
		parts := strings.Split(key, "+")
		keys := make([]string, 0, len(parts))
		for _, part := range parts {
			trimmed := strings.ToLower(strings.TrimSpace(part))
			if trimmed != "" {
				keys = append(keys, trimmed)
			}
		}
		if len(keys) == 0 {
			return nil, errors.New("key must name at least one key")
		}
		return keys, nil
	}
	keys, hasKeys, err := commandStringSlice(fields, "keys")
	if err != nil {
		return nil, err
	}
	if !hasKeys || len(keys) == 0 {
		return nil, errors.New("act.vision.key requires key or keys")
	}
	return keys, nil
}
