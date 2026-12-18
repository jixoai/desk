package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/profile"
	"github.com/jixoai/desk/go/internal/cu/uia"
)

// semanticObservationTimeout bounds the optional semantic layer (CDP or UIA)
// without letting it consume the whole observe budget.
const semanticObservationTimeout = 6 * time.Second

type observeRequest struct {
	RequestID string          `json:"request_id"`
	TaskID    string          `json:"task_id"`
	ProfileID string          `json:"profile_id"`
	App       *observeApp     `json:"app"`
	Window    *observeWindow  `json:"window"`
	Region    *observeRegion  `json:"region"`
	Options   *observeOptions `json:"options"`
}

type observeApp struct {
	Exe         string  `json:"exe"`
	WindowClass string  `json:"window_class"`
	WindowTitle string  `json:"window_title"`
	URL         *string `json:"url"`
	Domain      *string `json:"domain"`
}

type observeWindow struct {
	WindowID *uint64 `json:"window_id"`
	PID      *uint32 `json:"pid"`
}

type observeRegion struct {
	Space string  `json:"space"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
}

type observeOptions struct {
	Frame        string `json:"frame"`
	FrameFormat  string `json:"frame_format"`
	FrameQuality *int   `json:"frame_quality"`
	FrameMaxEdge *int   `json:"frame_max_edge"`
	Semantic     string `json:"semantic"`
	MaxNodes     *int   `json:"max_nodes"`
}

// decodeStrict unmarshals one nested object while rejecting unknown fields.
func decodeStrict(raw json.RawMessage, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != nil && !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON content")
	}
	return nil
}

func (s *Server) handleObserve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	token, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if failure := requireScope(token, auth.ScopeObserve); failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	body, failure := decodeBody(w, r, []string{"request_id", "task_id", "profile_id", "app", "window", "region", "options"})
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	requestIDValue, failure := requestID(body.Fields, false)
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	var request observeRequest
	if raw, exists := body.Fields["request_id"]; exists {
		if err := json.Unmarshal(raw, &request.RequestID); err != nil {
			writeAPIError(w, requestIDValue, invalidArgument("request_id must be a UUID"))
			return
		}
	}
	if raw, exists := body.Fields["task_id"]; exists {
		if err := json.Unmarshal(raw, &request.TaskID); err != nil {
			writeAPIError(w, requestIDValue, invalidArgument("task_id must be a string"))
			return
		}
		request.TaskID = strings.TrimSpace(request.TaskID)
		if len(request.TaskID) == 0 || len(request.TaskID) > 128 {
			writeAPIError(w, requestIDValue, invalidArgument("task_id must be 1..128 characters"))
			return
		}
	}
	if raw, exists := body.Fields["profile_id"]; exists {
		if err := json.Unmarshal(raw, &request.ProfileID); err != nil {
			writeAPIError(w, requestIDValue, invalidArgument("profile_id must be a string"))
			return
		}
	}
	if raw, exists := body.Fields["app"]; exists && strings.TrimSpace(string(raw)) != "null" {
		var app observeApp
		if err := decodeStrict(raw, &app); err != nil {
			writeAPIError(w, requestIDValue, invalidArgument("app is invalid: "+err.Error()))
			return
		}
		request.App = &app
	}
	if raw, exists := body.Fields["window"]; exists && strings.TrimSpace(string(raw)) != "null" {
		var window observeWindow
		if err := decodeStrict(raw, &window); err != nil {
			writeAPIError(w, requestIDValue, invalidArgument("window is invalid: "+err.Error()))
			return
		}
		if window.WindowID == nil && window.PID == nil {
			writeAPIError(w, requestIDValue, invalidArgument("window requires window_id or pid"))
			return
		}
		request.Window = &window
	}
	if raw, exists := body.Fields["region"]; exists && strings.TrimSpace(string(raw)) != "null" {
		var region observeRegion
		if err := decodeStrict(raw, &region); err != nil {
			writeAPIError(w, requestIDValue, invalidArgument("region is invalid: "+err.Error()))
			return
		}
		request.Region = &region
	}
	if raw, exists := body.Fields["options"]; exists && strings.TrimSpace(string(raw)) != "null" {
		var options observeOptions
		if err := decodeStrict(raw, &options); err != nil {
			writeAPIError(w, requestIDValue, invalidArgument("options is invalid: "+err.Error()))
			return
		}
		request.Options = &options
	}

	frameMode, format, quality, maxEdge, semanticMode, maxNodes, failure := parseObserveOptions(request.Options)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}

	if !s.desktop.Available() {
		writeAPIError(w, requestIDValue, backendUnavailable("pixel", "pixel capture is not available on this platform", errors.New("unsupported")))
		return
	}

	target, failure := s.resolveObserveTarget(request.App, request.Window)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	identity := profile.WindowTarget{
		Exe:         target.Exe,
		WindowClass: target.Class,
		WindowTitle: target.Title,
	}
	if request.App != nil {
		identity.URL = stringValue(request.App.URL)
		identity.Domain = stringValue(request.App.Domain)
	}

	snapshotProfile, failure := s.observeProfile(request.TaskID, request.ProfileID, identity)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	if !containsString(snapshotProfile.Observe, profile.ObservePixel) &&
		!containsString(snapshotProfile.Observe, profile.ObserveCDP) &&
		!containsString(snapshotProfile.Observe, profile.ObserveUIA) {
		failure := newAPIError(http.StatusBadRequest, "unsupported_capability",
			"this profile does not enable a pixel frame source, the CDP observer or the UIA observer")
		failure.Details["provider"] = "uia"
		writeAPIError(w, requestIDValue, failure)
		return
	}

	captureBounds, failure := resolveCaptureBounds(target.Bounds, request.Region)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	// Normalize semantics against the same rectangle the pixel provider
	// captures. Capture clips to the virtual desktop, so a partially offscreen
	// window must be clipped here first; otherwise UIA bounds would use a
	// different basis than the returned frame (the PR #18 follow-up). A fully
	// offscreen target keeps its original bounds (frame=none keeps the previous
	// behavior; a frame request still fails in capture like before). The
	// post-capture guard below re-checks the invariant.
	if virtual := s.desktop.VirtualBounds(); !virtual.Empty() {
		if clipped := clipRect(captureBounds, virtual); !clipped.Empty() {
			captureBounds = clipped
		}
	}

	monitors, err := s.desktop.Monitors()
	if err != nil {
		writeAPIError(w, requestIDValue, backendUnavailable("pixel", "enumerating monitors failed", err))
		return
	}

	snapshotID, err := newSnapshotID()
	if err != nil {
		writeAPIError(w, requestIDValue, internalError("could not allocate a snapshot id"))
		return
	}

	observers := []string{profile.ObservePixel}
	var semantic *semanticSnapshot
	var generation *semanticGeneration
	if semanticMode == "auto" {
		// Full observe-chain composition/fallback is task 3.4. This slice picks
		// the first semantic provider the Profile declares, in declaration
		// order, and never calls a provider the Profile does not list.
		switch firstSemanticObserver(snapshotProfile.Observe) {
		case profile.ObserveUIA:
			if s.uia != nil {
				uiaRequest := uia.Request{
					SnapshotID: snapshotID,
					WindowID:   target.ID,
					Exe:        target.Exe,
					Title:      target.Title,
					CaptureX:   captureBounds.X,
					CaptureY:   captureBounds.Y,
					CaptureW:   captureBounds.W,
					CaptureH:   captureBounds.H,
					MaxNodes:   maxNodes,
				}
				observeCtx, cancelObserve := context.WithTimeout(r.Context(), semanticObservationTimeout)
				uiaSnapshot, err := s.uia.Observe(observeCtx, uiaRequest)
				cancelObserve()
				if err != nil {
					// UIA is an optional semantic layer. UIPI/secure desktop,
					// a closed window or a provider hang must not hide the pixel
					// observation.
					s.logger.Warn("UIA semantic observation unavailable", "err", err)
				} else {
					semantic = semanticFromUIA(uiaSnapshot)
					generation = &semanticGeneration{Provider: profile.ObserveUIA, UIA: uiaSnapshot.Handle}
					observers = append(observers, profile.ObserveUIA)
				}
			}
		case profile.ObserveCDP:
			if s.cdp != nil {
				cdpRequest := cdp.Request{
					SnapshotID: snapshotID,
					Exe:        target.Exe,
					Title:      target.Title,
					CaptureX:   captureBounds.X,
					CaptureY:   captureBounds.Y,
					CaptureW:   captureBounds.W,
					CaptureH:   captureBounds.H,
					MaxNodes:   maxNodes,
				}
				if request.App != nil {
					cdpRequest.URL = stringValue(request.App.URL)
					cdpRequest.Domain = stringValue(request.App.Domain)
				}
				observeCtx, cancelObserve := context.WithTimeout(r.Context(), semanticObservationTimeout)
				cdpSnapshot, err := s.cdp.Observe(observeCtx, cdpRequest)
				cancelObserve()
				if err != nil {
					// CDP is an optional semantic layer. A closed debug port or a
					// page without a usable DOM must not hide the pixel
					// observation.
					s.logger.Warn("CDP semantic observation unavailable", "err", err)
				} else {
					semantic = semanticFromCDP(cdpSnapshot)
					generation = &semanticGeneration{Provider: profile.ObserveCDP, CDP: cdpSnapshot.Handle}
					observers = append(observers, profile.ObserveCDP)
				}
			}
		}
	}

	// Capture the pixel frame after the semantic pass so the frame and the DOM
	// snapshot are as close as possible; the CDP generation check still guards
	// navigation between observe and act.
	now := s.now().UTC()
	frame := noFrameMeta()
	if frameMode != "none" {
		captured, err := s.desktop.Capture(captureBounds, desktop.CaptureOptions{
			Format:  format,
			Quality: quality,
			MaxEdge: maxEdge,
			Encode:  true,
		})
		if err != nil {
			if errors.Is(err, desktop.ErrFrameTooLarge) {
				writeAPIError(w, requestIDValue, newAPIError(http.StatusRequestEntityTooLarge, "frame_too_large",
					"the encoded frame exceeds the 8 MiB limit even after downsampling"))
				return
			}
			writeAPIError(w, requestIDValue, captureFailure(err))
			return
		}
		if semantic != nil && captured.Bounds != captureBounds {
			// The pixel provider clipped to a different rectangle than the basis
			// used for semantic bounds. Never publish coordinates in the wrong
			// frame; drop the semantic layer and keep the frame.
			s.logger.Warn("semantic capture basis changed; dropping semantic payload",
				"provider", semantic.Provider)
			observers = removeString(observers, semantic.Provider)
			semantic = nil
			generation = nil
		}
		captureBounds = captured.Bounds
		frame = &frameMeta{
			Mode:      frameMode,
			Mime:      captured.MimeType,
			Width:     captured.EncW,
			Height:    captured.EncH,
			Bytes:     len(captured.Encoded),
			ExpiresAt: now.Add(frameTTL),
		}
		if frameMode == "file" {
			meta, err := s.frames.write(snapshotID, format, captured.Encoded, captured.EncW, captured.EncH)
			if err != nil {
				writeAPIError(w, requestIDValue, backendUnavailable("pixel", "writing the frame failed", err))
				return
			}
			meta.URL = s.BaseURL() + "/cu/v1/frames/" + snapshotID
			frame = meta
		} else {
			if len(captured.Encoded) > inlineFrameLimit {
				writeAPIError(w, requestIDValue, newAPIError(http.StatusRequestEntityTooLarge, "frame_too_large",
					"the inline frame exceeds 2 MiB; request frame=file instead"))
				return
			}
			frame.DataBase64 = base64.StdEncoding.EncodeToString(captured.Encoded)
		}
		frame.SHA256 = frameSHA256(captured.Encoded)
	}

	record := &snapshotRecord{
		ID:             snapshotID,
		CreatedAt:      now,
		ExpiresAt:      now.Add(snapshotTTL),
		Profile:        snapshotProfile,
		Observers:      observers,
		Target:         target,
		TargetIdentity: identity,
		CaptureBounds:  captureBounds,
		Monitors:       monitors,
		Semantic:       semantic,
		Generation:     generation,
	}
	if frameMode != "none" {
		record.Frame = frame
	}
	record.Version = s.snapshots.reserveVersion()

	payload := map[string]any{
		"ok":               true,
		"request_id":       requestIDValue,
		"snapshot_id":      record.ID,
		"snapshot_version": record.Version,
		"created_at":       record.CreatedAt.Format(time.RFC3339),
		"expires_at":       record.ExpiresAt.Format(time.RFC3339),
		"profile":          snapshotProfile.wire(),
		"observers":        record.Observers,
		"target":           windowWire(record.Target),
		"capture_bounds":   rectWire(record.CaptureBounds),
		"normalized_space": "capture_bounds",
		"frame":            frame.wire(),
		"monitors":         monitorsWire(record.Monitors),
		"semantic":         semanticWire(record.Semantic),
	}
	responseBody, ok := boundObservePayload(payload, record, s.maxObserveResponseBytes)
	if !ok {
		writeAPIError(w, requestIDValue, newAPIError(http.StatusRequestEntityTooLarge, "payload_too_large",
			"the observe response exceeds the 8 MiB limit even after semantic trimming"))
		return
	}
	// Trim before publishing the record so a concurrent snapshot read never sees
	// a half-mutated semantic payload.
	s.snapshots.add(record)
	writeRawJSON(w, http.StatusOK, responseBody)
}

func parseObserveOptions(options *observeOptions) (frameMode, format string, quality, maxEdge int, semantic string, maxNodes int, failure *apiError) {
	frameMode = "file"
	format = "jpeg"
	quality = 80
	maxEdge = 1920
	semantic = "auto"
	maxNodes = 1000
	if options == nil {
		return
	}
	if options.Frame != "" {
		switch options.Frame {
		case "file", "inline", "none":
			frameMode = options.Frame
		default:
			failure = invalidArgument(`options.frame must be "file", "inline" or "none"`)
			return
		}
	}
	if options.FrameFormat != "" {
		if options.FrameFormat != "jpeg" && options.FrameFormat != "png" {
			failure = invalidArgument(`options.frame_format must be "jpeg" or "png"`)
			return
		}
		format = options.FrameFormat
	}
	if options.FrameQuality != nil {
		if *options.FrameQuality < 1 || *options.FrameQuality > 100 {
			failure = invalidArgument("options.frame_quality must be between 1 and 100")
			return
		}
		quality = *options.FrameQuality
	}
	if options.FrameMaxEdge != nil {
		if *options.FrameMaxEdge < 0 || *options.FrameMaxEdge > 8192 {
			failure = invalidArgument("options.frame_max_edge must be between 0 and 8192")
			return
		}
		maxEdge = *options.FrameMaxEdge
	}
	if options.Semantic != "" {
		if options.Semantic != "auto" && options.Semantic != "none" {
			failure = invalidArgument(`options.semantic must be "auto" or "none"`)
			return
		}
		semantic = options.Semantic
	}
	if options.MaxNodes != nil {
		if *options.MaxNodes < 1 || *options.MaxNodes > 5000 {
			failure = invalidArgument("options.max_nodes must be between 1 and 5000")
			return
		}
		maxNodes = *options.MaxNodes
	}
	return
}

func (s *Server) resolveObserveTarget(app *observeApp, window *observeWindow) (desktop.Window, *apiError) {
	if window != nil {
		var target desktop.Window
		var err error
		switch {
		case window.WindowID != nil:
			target, err = s.desktop.WindowByID(*window.WindowID)
		case window.PID != nil:
			windows, listErr := s.desktop.WindowsByPID(*window.PID)
			if listErr != nil {
				return desktop.Window{}, backendUnavailable("pixel", "enumerating windows failed", listErr)
			}
			if len(windows) == 0 {
				return desktop.Window{}, targetNotFound("no visible window for the requested pid")
			}
			target = windows[0]
		}
		if err != nil {
			return desktop.Window{}, targetNotFound("the requested window does not exist")
		}
		if window.PID != nil && target.PID != *window.PID {
			return desktop.Window{}, invalidArgument("window.window_id and window.pid do not agree")
		}
		if app != nil && !appMatchesWindow(*app, target) {
			return desktop.Window{}, targetNotFound("the requested app hints do not match the window")
		}
		return target, nil
	}

	foreground, err := s.desktop.Foreground()
	if app == nil {
		if err != nil {
			return desktop.Window{}, backendUnavailable("pixel", "no foreground window is available", err)
		}
		return foreground, nil
	}

	windows, err := s.desktop.TopLevelWindows()
	if err != nil {
		return desktop.Window{}, backendUnavailable("pixel", "enumerating windows failed", err)
	}
	var fallback *desktop.Window
	for index := range windows {
		if !appMatchesWindow(*app, windows[index]) {
			continue
		}
		if err == nil && windows[index].ID == foreground.ID {
			return windows[index], nil
		}
		if fallback == nil {
			copy := windows[index]
			fallback = &copy
		}
	}
	if fallback != nil {
		return *fallback, nil
	}
	return desktop.Window{}, targetNotFound("no window matches the requested app")
}

func (s *Server) observeProfile(taskID, assertedID string, identity profile.WindowTarget) (profileSnapshot, *apiError) {
	var pinned profile.PinnedProfile
	var failure *apiError
	if taskID != "" {
		value, err := s.profiles.PinTask(taskID, identity)
		if err != nil {
			return profileSnapshot{}, profileError(err)
		}
		pinned = value
	} else {
		resolution := s.profiles.Resolve(identity)
		pinned = profile.PinnedProfile{
			ProfileID:        resolution.ID,
			Kind:             resolution.Kind,
			Version:          resolution.Version,
			DocumentRevision: resolution.DocumentRevision,
			Tier:             resolution.Tier,
			Specificity:      resolution.Specificity,
			Observe:          observeChain(resolution),
			Act:              actChain(resolution),
		}
		if resolution.App != nil {
			pinned.Constraints = resolution.App.Constraints
			pinned.Fallback = resolution.App.Fallback
		} else if resolution.Default != nil {
			pinned.Constraints = resolution.Default.Constraints
			pinned.Fallback = resolution.Default.Fallback
		}
	}
	if assertedID != "" && assertedID != pinned.ProfileID {
		failure = newAPIError(http.StatusConflict, "profile_mismatch", "profile_id does not match the resolved or pinned profile")
		failure.Details["resolved_profile_id"] = pinned.ProfileID
		return profileSnapshot{}, failure
	}
	if pinned.Match != nil && profile.Score(*pinned.Match, identity) == nil {
		failure = newAPIError(http.StatusConflict, "profile_mismatch",
			"the target window does not match the pinned profile")
		failure.Details["reason"] = "target_does_not_match_pin"
		failure.Details["pinned_profile_id"] = pinned.ProfileID
		return profileSnapshot{}, failure
	}
	return profileSnapshot{
		Kind:             pinned.Kind,
		ID:               pinned.ProfileID,
		Version:          pinned.Version,
		DocumentRevision: pinned.DocumentRevision,
		Tier:             pinned.Tier,
		Specificity:      pinned.Specificity,
		Observe:          append([]string(nil), pinned.Observe...),
		Act:              append([]string(nil), pinned.Act...),
		Constraints:      pinned.Constraints,
		Fallback:         pinned.Fallback,
	}, nil
}

func observeChain(resolution profile.Resolution) []string {
	if resolution.App != nil {
		return resolution.App.Observe
	}
	if resolution.Default != nil {
		return resolution.Default.Observe
	}
	return nil
}

func actChain(resolution profile.Resolution) []string {
	if resolution.App != nil {
		return resolution.App.Act
	}
	if resolution.Default != nil {
		return resolution.Default.Act
	}
	return nil
}

func appMatchesWindow(app observeApp, window desktop.Window) bool {
	if strings.TrimSpace(app.Exe) != "" {
		wanted := filepath.Base(strings.ReplaceAll(strings.TrimSpace(app.Exe), "\\", "/"))
		actual := filepath.Base(strings.ReplaceAll(window.Exe, "\\", "/"))
		if !strings.EqualFold(wanted, actual) {
			return false
		}
	}
	if strings.TrimSpace(app.WindowClass) != "" && !strings.EqualFold(strings.TrimSpace(app.WindowClass), window.Class) {
		return false
	}
	if strings.TrimSpace(app.WindowTitle) != "" && !strings.Contains(strings.ToLower(window.Title), strings.ToLower(strings.TrimSpace(app.WindowTitle))) {
		return false
	}
	return true
}

// firstSemanticObserver returns the first explicitly declared semantic
// provider in the observe chain. Full chain composition and fallback are
// deferred to task 3.4.
func firstSemanticObserver(chain []string) string {
	for _, name := range chain {
		if name == profile.ObserveUIA || name == profile.ObserveCDP {
			return name
		}
	}
	return ""
}

func clipRect(rect, bounds desktop.Rect) desktop.Rect {
	x1 := rect.X
	if bounds.X > x1 {
		x1 = bounds.X
	}
	y1 := rect.Y
	if bounds.Y > y1 {
		y1 = bounds.Y
	}
	x2 := rect.X + rect.W
	if bounds.X+bounds.W < x2 {
		x2 = bounds.X + bounds.W
	}
	y2 := rect.Y + rect.H
	if bounds.Y+bounds.H < y2 {
		y2 = bounds.Y + bounds.H
	}
	if x2 <= x1 || y2 <= y1 {
		return desktop.Rect{}
	}
	return desktop.Rect{X: x1, Y: y1, W: x2 - x1, H: y2 - y1}
}

func resolveCaptureBounds(base desktop.Rect, region *observeRegion) (desktop.Rect, *apiError) {
	if base.Empty() {
		return desktop.Rect{}, targetNotFound("the target window has no visible bounds")
	}
	if region == nil {
		return base, nil
	}
	for _, value := range []float64{region.X, region.Y, region.W, region.H} {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return desktop.Rect{}, invalidArgument("region coordinates must be finite numbers")
		}
	}
	if region.X < 0 || region.Y < 0 || region.W <= 0 || region.H <= 0 {
		return desktop.Rect{}, invalidArgument("region must have non-negative origin and positive size")
	}
	switch region.Space {
	case "normalized_0_1":
		if region.X+region.W > 1+1e-9 || region.Y+region.H > 1+1e-9 {
			return desktop.Rect{}, invalidArgument("region exceeds the normalized 0..1 target bounds")
		}
		x := int(math.Round(region.X * float64(base.W)))
		y := int(math.Round(region.Y * float64(base.H)))
		w := int(math.Round(region.W * float64(base.W)))
		h := int(math.Round(region.H * float64(base.H)))
		if w < 1 {
			w = 1
		}
		if h < 1 {
			h = 1
		}
		if x+w > base.W {
			w = base.W - x
		}
		if y+h > base.H {
			h = base.H - y
		}
		if w < 1 || h < 1 {
			return desktop.Rect{}, invalidArgument("region resolves to an empty rectangle")
		}
		return desktop.Rect{X: base.X + x, Y: base.Y + y, W: w, H: h}, nil
	case "pixels":
		if region.X != math.Trunc(region.X) || region.Y != math.Trunc(region.Y) ||
			region.W != math.Trunc(region.W) || region.H != math.Trunc(region.H) {
			return desktop.Rect{}, invalidArgument("pixels regions must use integer coordinates")
		}
		x, y := int(region.X), int(region.Y)
		w, h := int(region.W), int(region.H)
		if x+w > base.W || y+h > base.H {
			return desktop.Rect{}, invalidArgument("region exceeds the target bounds")
		}
		return desktop.Rect{X: base.X + x, Y: base.Y + y, W: w, H: h}, nil
	default:
		return desktop.Rect{}, invalidArgument(`region.space must be "normalized_0_1" or "pixels"`)
	}
}

func (s *Server) handleSnapshotByID(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	token, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if failure := requireScope(token, auth.ScopeObserve); failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	mode := r.URL.Query().Get("frame")
	if mode == "" {
		mode = "none"
	}
	if mode != "none" && mode != "file" {
		writeAPIError(w, newUUID(), invalidArgument(`frame must be "file" or "none"`))
		return
	}
	record, ok := s.snapshots.get(id)
	if !ok {
		failure := newAPIError(http.StatusNotFound, "not_found", "the snapshot is expired or evicted")
		failure.Details["reason"] = "snapshot_expired"
		writeAPIError(w, newUUID(), failure)
		return
	}
	payload := map[string]any{
		"ok":               true,
		"request_id":       newUUID(),
		"snapshot_id":      record.ID,
		"snapshot_version": record.Version,
		"created_at":       record.CreatedAt.Format(time.RFC3339),
		"expires_at":       record.ExpiresAt.Format(time.RFC3339),
		"profile":          record.Profile.wire(),
		"observers":        record.Observers,
		"target":           windowWire(record.Target),
		"capture_bounds":   rectWire(record.CaptureBounds),
		"normalized_space": "capture_bounds",
		"frame":            nil,
		"monitors":         monitorsWire(record.Monitors),
		"semantic":         semanticWire(record.Semantic),
	}
	if mode == "file" && record.Frame != nil && record.Frame.Mode == "file" {
		meta, ok := s.frames.get(record.ID)
		if ok {
			payload["frame"] = (&frameMeta{
				Mode: "file", Mime: meta.Mime, Width: meta.Width, Height: meta.Height,
				Bytes: meta.Bytes, SHA256: meta.SHA256, Path: meta.Path,
				URL: s.BaseURL() + "/cu/v1/frames/" + record.ID, ExpiresAt: meta.ExpiresAt,
			}).wire()
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		writeAPIError(w, newUUID(), internalError("encode response"))
		return
	}
	if len(body) > s.maxObserveResponseBytes {
		writeAPIError(w, newUUID(), newAPIError(http.StatusRequestEntityTooLarge, "payload_too_large",
			"the snapshot response exceeds the response budget"))
		return
	}
	writeRawJSON(w, http.StatusOK, body)
}

// authenticateSilent is intentionally absent: every endpoint that needs a
// token authenticates once so the limiter and logging behave consistently.

func (s *Server) handleFrameByID(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	token, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if failure := requireScope(token, auth.ScopeObserve); failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	file, ok := s.frames.get(id)
	if !ok {
		failure := newAPIError(http.StatusNotFound, "not_found", "the frame is expired or evicted")
		failure.Details["reason"] = "frame_expired"
		writeAPIError(w, newUUID(), failure)
		return
	}
	handle, err := os.Open(file.Path)
	if err != nil {
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "the frame file is missing"))
		return
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		writeAPIError(w, newUUID(), internalError("could not stat the frame file"))
		return
	}
	w.Header().Set("Content-Type", file.Mime)
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, handle)
}

func windowWire(window desktop.Window) map[string]any {
	return map[string]any{
		"window_id":    window.ID,
		"pid":          window.PID,
		"exe":          exeName(window.Exe),
		"window_class": window.Class,
		"window_title": window.Title,
		"bounds":       rectWire(window.Bounds),
		"monitor_id":   window.MonitorID,
		"dpi":          window.DPI,
		"scale":        window.Scale,
	}
}

// exeName keeps process matching on the basename while the wire contract uses
// the executable name (not an absolute path).
func exeName(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	parts := strings.Split(path, "/")
	name := parts[len(parts)-1]
	if name == "" || name == "." {
		return path
	}
	return name
}

func rectWire(rect desktop.Rect) map[string]any {
	return map[string]any{
		"space": "pixels",
		"x":     rect.X,
		"y":     rect.Y,
		"w":     rect.W,
		"h":     rect.H,
	}
}

func monitorsWire(monitors []desktop.Monitor) []map[string]any {
	out := make([]map[string]any, 0, len(monitors))
	for _, monitor := range monitors {
		out = append(out, map[string]any{
			"id":      monitor.ID,
			"bounds":  rectWire(monitor.Bounds),
			"dpi":     monitor.DPI,
			"scale":   monitor.Scale,
			"primary": monitor.Primary,
		})
	}
	return out
}

func frameSHA256(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func semanticWire(snapshot *semanticSnapshot) any {
	if snapshot == nil {
		return nil
	}
	return snapshot.wire()
}

// boundObservePayload enforces the whole response budget. It trims semantic
// elements/frames/tabs in place and finally drops the semantic payload (and the
// provider's observer claim) rather than returning a partial JSON document.
func boundObservePayload(payload map[string]any, record *snapshotRecord, limit int) ([]byte, bool) {
	if limit <= 0 {
		limit = defaultObserveResponseBytes
	}
	for {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, false
		}
		if len(body) <= limit {
			return body, true
		}
		if record.Semantic == nil {
			return nil, false
		}
		if record.Semantic.trim() {
			continue
		}
		// Nothing left to trim: semantic is not usable within the budget.
		provider := record.Semantic.Provider
		record.Semantic = nil
		record.Generation = nil
		record.Observers = removeString(record.Observers, provider)
		payload["semantic"] = nil
		payload["observers"] = record.Observers
	}
}

func removeString(values []string, unwanted string) []string {
	out := make([]string, 0, len(values))
	removed := false
	for _, value := range values {
		if value == unwanted {
			removed = true
			continue
		}
		out = append(out, value)
	}
	if !removed {
		return values
	}
	return out
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}
