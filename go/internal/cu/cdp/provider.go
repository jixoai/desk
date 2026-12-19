package cdp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// Provider is the read-only CDP observer. It is lazy: constructing it never
// opens a socket. Observe is only called for Profiles whose observe chain
// explicitly contains "cdp".
type Provider struct {
	cfg    Config
	client *http.Client
}

// New validates the explicit endpoint (if any) and prepares the loopback-only
// HTTP client. Invalid configuration fails closed at startup.
func New(cfg Config) (*Provider, error) {
	p := &Provider{cfg: cfg}
	if p.cfg.MaxNodes == 0 {
		p.cfg.MaxNodes = DefaultMaxNodes
	}
	if p.cfg.MaxNodes < 1 || p.cfg.MaxNodes > MaxNodesLimit {
		return nil, fmt.Errorf("cdp: max nodes must be between 1 and %d", MaxNodesLimit)
	}
	if p.cfg.MaxResponseBytes == 0 {
		p.cfg.MaxResponseBytes = DefaultMaxResponseBytes
	}
	if p.cfg.MaxResponseBytes < 64<<10 {
		return nil, errors.New("cdp: max response bytes must be at least 64 KiB")
	}
	if p.cfg.HTTPTimeout <= 0 {
		p.cfg.HTTPTimeout = DefaultHTTPTimeout
	}
	if p.cfg.CommandTimeout <= 0 {
		p.cfg.CommandTimeout = DefaultCommandTimeout
	}
	if p.cfg.ObserveTimeout <= 0 {
		p.cfg.ObserveTimeout = DefaultObserveTimeout
	}
	if strings.TrimSpace(p.cfg.Endpoint) != "" {
		normalized, err := normalizeEndpoint(p.cfg.Endpoint)
		if err != nil {
			return nil, err
		}
		p.cfg.Endpoint = normalized
	}
	if len(p.cfg.Ports) == 0 {
		p.cfg.Ports = []int{DefaultDiscoveryPorts, DefaultDiscoveryPorts + 1}
	}
	for _, port := range p.cfg.Ports {
		if port < 1 || port > 65535 {
			return nil, fmt.Errorf("cdp: discovery port %d is invalid", port)
		}
	}
	p.client = &http.Client{
		Timeout: p.cfg.HTTPTimeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: p.cfg.HTTPTimeout}).DialContext,
			ResponseHeaderTimeout: p.cfg.HTTPTimeout,
			DisableKeepAlives:     true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 2 {
				return errors.New("cdp: too many redirects")
			}
			return validateLoopbackURL(req.URL)
		},
	}
	return p, nil
}

// Available reports whether an endpoint is configured or discovery is enabled.
// It never probes.
func (p *Provider) Available() bool {
	if p == nil {
		return false
	}
	return p.cfg.Endpoint != "" || (!p.cfg.DisableDiscovery && len(p.cfg.Ports) > 0)
}

// Endpoint returns the configured endpoint for diagnostics.
func (p *Provider) Endpoint() string {
	if p == nil {
		return ""
	}
	return p.cfg.Endpoint
}

// ActionsAvailable reports whether structured DOM actions can be attempted.
// It never opens a socket; the actual call still fails closed if the endpoint
// disappeared.
func (p *Provider) ActionsAvailable() bool { return p.Available() }

// Execute runs one structured DOM action on a snapshot ref inside its own
// frame. It re-validates the loopback WebSocket endpoint, re-checks the frame
// and element identity and performs a DOM action (click/set_value/scroll).
// It never captures screenshots, never uses OCR and never injects coordinates.
func (p *Provider) Execute(ctx context.Context, req ActionRequest) (*ActionResult, error) {
	if !p.Available() {
		return nil, ErrUnavailable
	}
	notSent := &ActionResult{Backend: "cdp", Pattern: req.Pattern, Injected: false, Detail: map[string]any{"frame_id": req.FrameID, "stage": "before_expression"}}
	wsURL, err := validateWebSocketURL(req.Handle.WebSocketURL)
	if err != nil {
		return notSent, err
	}
	if strings.TrimSpace(req.FrameID) == "" {
		return notSent, fmt.Errorf("%w: the ref has no frame", ErrNoTarget)
	}
	actionCtx, cancel := context.WithTimeout(ctx, p.cfg.CommandTimeout)
	defer cancel()
	conn, err := p.dial(actionCtx, wsURL)
	if err != nil {
		return notSent, err
	}
	defer conn.Close(websocket.StatusNormalClosure, "action complete")
	client := &wsClient{conn: conn, timeout: p.cfg.CommandTimeout}
	if err := client.call(actionCtx, "Page.enable", nil, nil); err != nil && errors.Is(err, ErrTimeout) {
		return notSent, err
	}
	value, sent, err := p.evaluateRaw(actionCtx, client, req.FrameID, buildActionScript(req))
	if err != nil {
		if !sent {
			return notSent, err
		}
		// The action expression was already sent; a timeout or protocol
		// exception may have happened after a DOM side effect. Report it as
		// possibly injected so the service never falls back or retries.
		return &ActionResult{Backend: "cdp", Pattern: req.Pattern, Injected: true, Detail: map[string]any{"frame_id": req.FrameID}}, err
	}
	var outcome actionOutcome
	if len(value) > 0 && string(value) != "null" {
		if err := json.Unmarshal(value, &outcome); err != nil {
			// The expression was sent and may already have mutated the DOM; a
			// malformed result must not be reported as a clean pre-action failure.
			return &ActionResult{Backend: "cdp", Pattern: req.Pattern, Injected: true, Detail: map[string]any{"frame_id": req.FrameID}},
				fmt.Errorf("%w: action result is invalid: %v", ErrProtocol, err)
		}
	}
	if !outcome.Found || !outcome.Matched {
		return nil, fmt.Errorf("%w: the element at the recorded position no longer matches the snapshot", ErrNoTarget)
	}
	if !outcome.OK {
		partial := &ActionResult{
			Backend:   "cdp",
			Pattern:   outcome.Pattern,
			Injected:  outcome.Injected,
			Sensitive: outcome.Sensitive,
		}
		switch outcome.Reason {
		case "unsupported", "disabled", "readonly":
			return partial, fmt.Errorf("%w: the element cannot express %q (%s)", ErrNotSupported, req.Action, outcome.Reason)
		case "element_missing", "element_changed":
			return partial, fmt.Errorf("%w: %s", ErrNoTarget, outcome.Reason)
		default:
			return partial, fmt.Errorf("%w: the DOM action failed (%s)", ErrProtocol, outcome.Reason)
		}
	}
	pattern := outcome.Pattern
	if pattern == "" {
		pattern = req.Action
	}
	return &ActionResult{
		Backend:   "cdp",
		Pattern:   pattern,
		Injected:  outcome.Injected,
		Sensitive: outcome.Sensitive,
		Detail: map[string]any{
			"frame_id": req.FrameID,
			"pattern":  pattern,
		},
	}, nil
}

type actionOutcome struct {
	Found     bool   `json:"found"`
	Matched   bool   `json:"matched"`
	Injected  bool   `json:"injected"`
	OK        bool   `json:"ok"`
	Reason    string `json:"reason"`
	Pattern   string `json:"pattern"`
	Role      string `json:"role"`
	Sensitive bool   `json:"sensitive"`
}

// evaluateRaw creates an isolated world in frameID and evaluates one
// expression, returning the raw by-value result. It also reports whether the
// expression was sent: failures before that point cannot have injected input.
func (p *Provider) evaluateRaw(ctx context.Context, client *wsClient, frameID, expression string) (json.RawMessage, bool, error) {
	var world struct {
		ExecutionContextID int `json:"executionContextId"`
	}
	if err := client.call(ctx, "Page.createIsolatedWorld", map[string]any{
		"frameId":   frameID,
		"worldName": "desk-cu-action",
	}, &world); err != nil {
		if errors.Is(err, ErrProtocol) {
			return nil, false, fmt.Errorf("%w: the frame is no longer available", ErrNoTarget)
		}
		return nil, false, err
	}
	if world.ExecutionContextID == 0 {
		return nil, false, fmt.Errorf("%w: Page.createIsolatedWorld returned no context", ErrProtocol)
	}
	var response struct {
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := client.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expression,
		"contextId":     world.ExecutionContextID,
		"returnByValue": true,
		"awaitPromise":  true,
		"userGesture":   true,
	}, &response); err != nil {
		// The expression was sent; a timeout/protocol failure may have happened
		// after a DOM side effect.
		return nil, true, err
	}
	if response.ExceptionDetails != nil {
		message := response.ExceptionDetails.Text
		if response.ExceptionDetails.Exception != nil && response.ExceptionDetails.Exception.Description != "" {
			message = response.ExceptionDetails.Exception.Description
		}
		return nil, true, fmt.Errorf("%w: Runtime.evaluate exception: %s", ErrProtocol, truncateText(message, 180))
	}
	return response.Result.Value, true, nil
}

// targetInfo mirrors one entry of /json/list.
type targetInfo struct {
	ID                   string `json:"id"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	Type                 string `json:"type"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// Observe returns a semantic DOM snapshot for the browser page matching the
// requested window. Any failure is returned to the caller; the service keeps
// the pixel frame and reports semantic=null.
func (p *Provider) Observe(ctx context.Context, req Request) (*Snapshot, error) {
	if !p.Available() {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, p.cfg.ObserveTimeout)
	defer cancel()

	endpoint, err := p.discover(ctx, req)
	if err != nil {
		return nil, err
	}
	targets, err := p.listTargets(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	index, err := p.selectTarget(ctx, targets, req)
	if err != nil {
		return nil, err
	}
	target := targets[index]
	wsURL, err := validateWebSocketURL(target.WebSocketURL)
	if err != nil {
		return nil, err
	}
	conn, err := p.dial(ctx, wsURL)
	if err != nil {
		return nil, err
	}
	defer conn.Close(websocket.StatusNormalClosure, "observation complete")
	client := &wsClient{conn: conn, timeout: p.cfg.CommandTimeout}

	frames, tree, err := p.readFrameTree(ctx, client)
	if err != nil {
		return nil, err
	}
	generation := generationOf(tree)
	if generation == "" {
		// A page without a frame tree still has a stable identity.
		generation = generationOf([]frameNode{{ID: target.TargetID, URL: target.URL, Name: target.Title}})
	}

	maxNodes := req.MaxNodes
	if maxNodes <= 0 {
		maxNodes = p.cfg.MaxNodes
	}
	if maxNodes > MaxNodesLimit {
		maxNodes = MaxNodesLimit
	}
	if maxNodes < 1 {
		maxNodes = 1
	}
	// The root node counts against max_nodes; reserve it before building the
	// element budget so nodes_observed can never exceed the request.
	elementBudget := maxNodes - 1
	script := buildScript(elementBudget)
	frameBudgetExceeded := len(frames) > defaultMaxFrames
	if frameBudgetExceeded {
		frames = frames[:defaultMaxFrames]
	}
	refNamespace := req.RefNamespace
	if refNamespace == "" {
		refNamespace = req.SnapshotID
	}
	refPrefix := ""
	if refNamespace != "" {
		refPrefix = refNamespace + ":"
	}
	snapshot := &Snapshot{
		Provider:      "cdp",
		SnapshotID:    req.SnapshotID,
		Complete:      !frameBudgetExceeded,
		Truncated:     frameBudgetExceeded,
		Generation:    generation,
		Elements:      []Element{},
		Tabs:          targets,
		Frames:        frames,
		Limitations:   []string{"file_dialog", "native_popup", "browser_chrome"},
		NodesObserved: 1,
		RefPrefix:     refPrefix,
	}
	mainFrameID := ""
	for _, frame := range frames {
		if frame.Main {
			mainFrameID = frame.FrameID
			break
		}
	}
	if mainFrameID == "" {
		if len(frames) == 0 {
			return nil, fmt.Errorf("%w: empty frame tree", ErrProtocol)
		}
		mainFrameID = frames[0].FrameID
		frames[0].Main = true
	}

	nextRef := 1
	var rootTitle string
	for index := range frames {
		frame := &frames[index]
		frameLocal := frame.FrameID != mainFrameID
		if frameLocal {
			frame.CoordinateSpace = "frame_local"
		} else {
			frame.CoordinateSpace = "capture"
		}
		eval, evalErr := p.evaluateFrame(ctx, client, frame.FrameID, script)
		if evalErr != nil {
			frame.Observed = false
			frame.Error = truncateText(evalErr.Error(), 180)
			snapshot.Complete = false
			if frame.FrameID == mainFrameID {
				// A page whose main DOM cannot be read has no usable semantic
				// snapshot. The service must return semantic=null rather than a
				// fake provider=cdp payload with an empty element list.
				return nil, fmt.Errorf("%w: main frame evaluation failed: %v", ErrProtocol, evalErr)
			}
			continue
		}
		frame.Observed = true
		if frame.FrameID == mainFrameID {
			rootTitle = eval.Title
		}
		scroll := &Scroll{
			FrameID:        frame.FrameID,
			X:              eval.Scroll.X,
			Y:              eval.Scroll.Y,
			ViewportWidth:  eval.Scroll.ViewportWidth,
			ViewportHeight: eval.Scroll.ViewportHeight,
			DocumentWidth:  eval.Scroll.DocumentWidth,
			DocumentHeight: eval.Scroll.DocumentHeight,
		}
		frame.Scroll = scroll
		if !frameLocal {
			snapshot.Scroll = scroll
		}
		if eval.Truncated {
			snapshot.Truncated = true
			snapshot.Complete = false
		}
		for elementIndex, raw := range eval.Elements {
			if len(snapshot.Elements) >= elementBudget {
				snapshot.Truncated = true
				snapshot.Complete = false
				break
			}
			var bounds *Bounds
			if !frameLocal {
				normalized, ok := normalizeBounds(raw.Rect, eval.Metrics, req)
				if !ok {
					// The element is still part of the visible DOM walk; dropping it
					// must not silently mark the snapshot complete, and later refs
					// keep their original ordinal (below).
					snapshot.Complete = false
					continue
				}
				bounds = &normalized
			}
			value := raw.Value
			if value != nil {
				trimmed := truncateText(*value, maxTextChars)
				value = &trimmed
			}
			states := dedupeStates(raw.States)
			if raw.Password && !contains(states, "sensitive") {
				states = append(states, "sensitive")
			}
			if frameLocal && !contains(states, "frame_local") {
				states = append(states, "frame_local")
			}
			ref := "e" + strconv.Itoa(nextRef)
			if refPrefix != "" {
				ref = refPrefix + ref
			}
			element := Element{
				Ref:     ref,
				FrameID: frame.FrameID,
				Role:    truncateText(raw.Role, 64),
				Name:    truncateText(raw.Name, maxTextChars),
				Value:   value,
				Bounds:  bounds,
				States:  states,
				Actions: dedupeActions(raw.Actions),
				Scroll:  elementScroll(raw.Scroll),
				Ordinal: elementIndex,
			}
			if elementIndex == eval.FocusIndex {
				snapshot.Focus = &Focus{Ref: element.Ref, FrameID: frame.FrameID, Bounds: bounds}
			}
			snapshot.Elements = append(snapshot.Elements, element)
			nextRef++
		}
	}
	if rootTitle == "" {
		rootTitle = target.Title
	}
	rootRef := "e0"
	if refPrefix != "" {
		rootRef = refPrefix + rootRef
	}
	snapshot.Root = &RootNode{Ref: rootRef, Role: "document", Name: truncateText(rootTitle, maxTextChars)}
	snapshot.NodesObserved = len(snapshot.Elements) + 1
	if snapshot.Focus != nil && !refExists(snapshot.Elements, snapshot.Focus.Ref) {
		snapshot.Focus = nil
	}
	snapshot.Handle = &Handle{
		Endpoint:     endpoint,
		TargetID:     target.TargetID,
		WebSocketURL: wsURL,
		Generation:   generation,
	}
	p.boundSnapshot(snapshot)
	return snapshot, nil
}

// Generation re-reads the frame tree and returns the current opaque generation.
// It is used by the service to invalidate a snapshot after navigation or a
// frame-tree change. It never evaluates DOM and never injects input.
func (p *Provider) Generation(ctx context.Context, handle Handle) (string, error) {
	wsURL, err := validateWebSocketURL(handle.WebSocketURL)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, p.cfg.CommandTimeout)
	defer cancel()
	conn, err := p.dial(ctx, wsURL)
	if err != nil {
		return "", err
	}
	defer conn.Close(websocket.StatusNormalClosure, "generation check complete")
	client := &wsClient{conn: conn, timeout: p.cfg.CommandTimeout}
	_, tree, err := p.readFrameTree(ctx, client)
	if err != nil {
		return "", err
	}
	generation := generationOf(tree)
	if generation == "" {
		return "", fmt.Errorf("%w: empty frame tree", ErrProtocol)
	}
	return generation, nil
}

// browserVersion is the subset of /json/version used to identify a browser.
type browserVersion struct {
	Browser              string `json:"Browser"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

func (p *Provider) discover(ctx context.Context, req Request) (string, error) {
	if p.cfg.Endpoint != "" {
		return p.cfg.Endpoint, nil
	}
	if p.cfg.DisableDiscovery {
		return "", ErrUnavailable
	}
	type candidate struct {
		endpoint string
		port     int
		family   string
		score    int
	}
	exeFamily := exeBrowserFamily(req.Exe)
	candidates := make([]candidate, 0, len(p.cfg.Ports))
	for _, port := range p.cfg.Ports {
		endpoint := "http://127.0.0.1:" + strconv.Itoa(port)
		version, ok := p.probe(ctx, endpoint)
		if !ok {
			continue
		}
		family := browserFamily(version.Browser, port)
		score := 0
		if exeFamily != "" {
			if family == exeFamily {
				score += 10
			} else {
				score -= 10
			}
		}
		// Conventional port affinity is a tie-breaker, not the source of truth.
		if exeFamily == "chrome" && port == DefaultDiscoveryPorts {
			score++
		}
		if exeFamily == "edge" && port == DefaultDiscoveryPorts+1 {
			score++
		}
		candidates = append(candidates, candidate{endpoint: endpoint, port: port, family: family, score: score})
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("%w: no Chrome/Edge debugging endpoint on ports %v", ErrUnavailable, p.cfg.Ports)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].port < candidates[j].port
	})
	best := candidates[0]
	if exeFamily != "" && best.score < 10 {
		// The window says Chrome but only Edge was reachable (or vice versa).
		// Do not borrow another browser's DOM.
		return "", fmt.Errorf("%w: no %s debugging endpoint matches %s", ErrNoTarget, exeFamily, req.Exe)
	}
	return best.endpoint, nil
}

func (p *Provider) probe(ctx context.Context, endpoint string) (browserVersion, bool) {
	var version browserVersion
	probeCtx, cancel := context.WithTimeout(ctx, p.cfg.HTTPTimeout)
	defer cancel()
	if err := p.getJSON(probeCtx, endpoint+"/json/version", &version); err != nil {
		return browserVersion{}, false
	}
	if version.Browser == "" && version.WebSocketDebuggerURL == "" {
		return browserVersion{}, false
	}
	return version, true
}

// exeBrowserFamily maps a window executable to a browser family.
func exeBrowserFamily(exe string) string {
	name := strings.ToLower(strings.TrimSpace(exe))
	name = strings.ReplaceAll(name, "\\", "/")
	if index := strings.LastIndex(name, "/"); index >= 0 {
		name = name[index+1:]
	}
	switch name {
	case "chrome.exe", "chrome", "chromium.exe", "chromium", "google-chrome", "google-chrome-stable":
		return "chrome"
	case "msedge.exe", "msedge", "microsoft-edge", "microsoft-edge-stable", "edge.exe":
		return "edge"
	default:
		return ""
	}
}

// browserFamily classifies the /json/version Browser string. When the string
// is inconclusive, conventional default ports are used as a last resort.
func browserFamily(browser string, port int) string {
	lower := strings.ToLower(browser)
	switch {
	case strings.Contains(lower, "edg/"), strings.Contains(lower, "edge"), strings.Contains(lower, "msedge"):
		return "edge"
	case strings.Contains(lower, "chrome"), strings.Contains(lower, "chromium"):
		return "chrome"
	}
	switch port {
	case DefaultDiscoveryPorts:
		return "chrome"
	case DefaultDiscoveryPorts + 1:
		return "edge"
	default:
		return ""
	}
}

func (p *Provider) listTargets(ctx context.Context, endpoint string) ([]Tab, error) {
	var raw []targetInfo
	if err := p.getJSON(ctx, endpoint+"/json/list", &raw); err != nil {
		return nil, err
	}
	tabs := make([]Tab, 0, len(raw))
	for _, target := range raw {
		if target.Type != "" && target.Type != "page" {
			continue
		}
		tabs = append(tabs, Tab{
			TargetID:     truncateText(target.ID, 128),
			Title:        truncateText(target.Title, maxTextChars),
			URL:          truncateText(target.URL, maxTextChars),
			Type:         truncateText(target.Type, 32),
			WebSocketURL: target.WebSocketDebuggerURL,
		})
	}
	if len(tabs) == 0 {
		return nil, ErrNoTarget
	}
	return tabs, nil
}

func (p *Provider) getJSON(ctx context.Context, endpoint string, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrProtocol, err)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return transportError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: %s returned %d", ErrUnavailable, endpoint, response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, p.cfg.MaxResponseBytes+1))
	if err != nil {
		return transportError(err)
	}
	if int64(len(raw)) > p.cfg.MaxResponseBytes {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrPayloadTooLarge, endpoint, p.cfg.MaxResponseBytes)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("%w: %s returned invalid JSON: %v", ErrProtocol, endpoint, err)
	}
	return nil
}

func (p *Provider) dial(ctx context.Context, wsURL string) (*websocket.Conn, error) {
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: p.client})
	if err != nil {
		return nil, transportError(err)
	}
	conn.SetReadLimit(p.cfg.MaxResponseBytes)
	return conn, nil
}

// frameNode mirrors Page.FrameTree.Frame.
type frameNode struct {
	ID             string `json:"id"`
	ParentID       string `json:"parentId"`
	LoaderID       string `json:"loaderId"`
	URL            string `json:"url"`
	Name           string `json:"name"`
	SecurityOrigin string `json:"securityOrigin"`
	MimeType       string `json:"mimeType"`
}

type frameTreeResponse struct {
	FrameTree frameTree `json:"frameTree"`
}

type frameTree struct {
	Frame       frameNode   `json:"frame"`
	ChildFrames []frameTree `json:"childFrames"`
}

func (p *Provider) readFrameTree(ctx context.Context, client *wsClient) ([]Frame, []frameNode, error) {
	// Page.enable is not strictly required by every Chrome build, but enabling
	// the domain before frame-tree/isolated-world calls is the documented flow.
	// A protocol error is ignored; a timeout is fatal because the stream is no
	// longer usable.
	if err := client.call(ctx, "Page.enable", nil, nil); err != nil && errors.Is(err, ErrTimeout) {
		return nil, nil, err
	}
	var response frameTreeResponse
	if err := client.call(ctx, "Page.getFrameTree", nil, &response); err != nil {
		return nil, nil, err
	}
	var frames []Frame
	var nodes []frameNode
	var walk func(tree frameTree, main bool)
	walk = func(tree frameTree, main bool) {
		node := tree.Frame
		nodes = append(nodes, node)
		frames = append(frames, Frame{
			FrameID:  truncateText(node.ID, 128),
			ParentID: truncateText(node.ParentID, 128),
			URL:      truncateText(node.URL, maxTextChars),
			Name:     truncateText(node.Name, maxTextChars),
			LoaderID: truncateText(node.LoaderID, 128),
			Main:     main,
		})
		for _, child := range tree.ChildFrames {
			walk(child, false)
		}
	}
	if response.FrameTree.Frame.ID == "" {
		return nil, nil, fmt.Errorf("%w: Page.getFrameTree returned no frame", ErrProtocol)
	}
	walk(response.FrameTree, true)
	return frames, nodes, nil
}

// evalResult is the JSON returned by snapshotScript.
type evalMetrics struct {
	ScreenX          float64 `json:"screen_x"`
	ScreenY          float64 `json:"screen_y"`
	OuterWidth       float64 `json:"outer_width"`
	OuterHeight      float64 `json:"outer_height"`
	InnerWidth       float64 `json:"inner_width"`
	InnerHeight      float64 `json:"inner_height"`
	DevicePixelRatio float64 `json:"device_pixel_ratio"`
}

type evalRect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type evalScroll struct {
	X            float64 `json:"x"`
	Y            float64 `json:"y"`
	ClientWidth  float64 `json:"client_width"`
	ClientHeight float64 `json:"client_height"`
	ScrollWidth  float64 `json:"scroll_width"`
	ScrollHeight float64 `json:"scroll_height"`
}

type evalResult struct {
	URL        string `json:"url"`
	Title      string `json:"title"`
	ReadyState string `json:"ready_state"`
	Scroll     struct {
		X              float64 `json:"x"`
		Y              float64 `json:"y"`
		ViewportWidth  float64 `json:"viewport_width"`
		ViewportHeight float64 `json:"viewport_height"`
		DocumentWidth  float64 `json:"document_width"`
		DocumentHeight float64 `json:"document_height"`
	} `json:"scroll"`
	Metrics    evalMetrics   `json:"metrics"`
	FocusIndex int           `json:"focus_index"`
	Elements   []evalElement `json:"elements"`
	Truncated  bool          `json:"truncated"`
}

type evalElement struct {
	Role     string      `json:"role"`
	Name     string      `json:"name"`
	Value    *string     `json:"value"`
	Rect     evalRect    `json:"rect"`
	States   []string    `json:"states"`
	Actions  []string    `json:"actions"`
	Scroll   *evalScroll `json:"scroll"`
	Password bool        `json:"password"`
}

func (p *Provider) evaluateFrame(ctx context.Context, client *wsClient, frameID, script string) (*evalResult, error) {
	var world struct {
		ExecutionContextID int `json:"executionContextId"`
	}
	if err := client.call(ctx, "Page.createIsolatedWorld", map[string]any{
		"frameId":   frameID,
		"worldName": "desk-cu-observation",
	}, &world); err != nil {
		return nil, err
	}
	if world.ExecutionContextID == 0 {
		return nil, fmt.Errorf("%w: Page.createIsolatedWorld returned no context", ErrProtocol)
	}
	var response struct {
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := client.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    script,
		"contextId":     world.ExecutionContextID,
		"returnByValue": true,
		"awaitPromise":  true,
		"userGesture":   false,
	}, &response); err != nil {
		return nil, err
	}
	if response.ExceptionDetails != nil {
		message := response.ExceptionDetails.Text
		if response.ExceptionDetails.Exception != nil && response.ExceptionDetails.Exception.Description != "" {
			message = response.ExceptionDetails.Exception.Description
		}
		return nil, fmt.Errorf("%w: Runtime.evaluate exception: %s", ErrProtocol, truncateText(message, 180))
	}
	result := &evalResult{}
	if len(response.Result.Value) > 0 && string(response.Result.Value) != "null" {
		if err := json.Unmarshal(response.Result.Value, result); err != nil {
			return nil, fmt.Errorf("%w: Runtime.evaluate returned invalid value: %v", ErrProtocol, err)
		}
	}
	return result, nil
}

// wsClient sends one CDP command at a time and ignores interleaved events.
type wsClient struct {
	conn    *websocket.Conn
	nextID  int64
	timeout time.Duration
}

func (c *wsClient) call(ctx context.Context, method string, params any, result any) error {
	callCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	c.nextID++
	message := struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params,omitempty"`
	}{ID: c.nextID, Method: method, Params: params}
	payload, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("%w: encode %s: %v", ErrProtocol, method, err)
	}
	if err := c.conn.Write(callCtx, websocket.MessageText, payload); err != nil {
		return transportError(err)
	}
	for {
		_, raw, err := c.conn.Read(callCtx)
		if err != nil {
			return transportError(err)
		}
		var envelope struct {
			ID     int64           `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return fmt.Errorf("%w: malformed CDP message: %v", ErrProtocol, err)
		}
		if envelope.ID != c.nextID {
			// Events have no id; unrelated responses cannot occur because calls
			// are strictly serial.
			continue
		}
		if envelope.Error != nil {
			return &ProtocolError{Method: method, Code: envelope.Error.Code, Message: envelope.Error.Message}
		}
		if result != nil && len(envelope.Result) > 0 {
			if err := json.Unmarshal(envelope.Result, result); err != nil {
				return fmt.Errorf("%w: decode %s result: %v", ErrProtocol, method, err)
			}
		}
		return nil
	}
}

func transportError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrNotLoopback) || errors.Is(err, ErrPayloadTooLarge) || errors.Is(err, ErrProtocol) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: canceled", ErrUnavailable)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	if status := websocket.CloseStatus(err); status != -1 {
		return fmt.Errorf("%w: websocket closed (%d)", ErrUnavailable, status)
	}
	return fmt.Errorf("%w: %v", ErrUnavailable, err)
}

func (p *Provider) selectTarget(ctx context.Context, tabs []Tab, req Request) (int, error) {
	candidates := targetCandidates(tabs, req)
	hasHint := strings.TrimSpace(req.URL) != "" || strings.TrimSpace(req.Domain) != "" || strings.TrimSpace(req.Title) != ""
	if len(candidates) == 0 {
		if hasHint {
			// A hint that matches nothing must fail closed. Returning the first
			// tab would observe an unrelated page.
			return 0, fmt.Errorf("%w: no page target matches the window hints", ErrNoTarget)
		}
		for index, tab := range tabs {
			if tab.Type == "" || tab.Type == "page" {
				candidates = append(candidates, index)
			}
		}
	}
	if len(candidates) == 0 {
		return 0, ErrNoTarget
	}
	if len(candidates) > 1 {
		if active := p.detectActiveTab(ctx, tabs, candidates); active >= 0 {
			tabs[active].Active = true
			return active, nil
		}
	}
	return candidates[0], nil
}

func targetCandidates(tabs []Tab, req Request) []int {
	urlHint := normalizeURLHint(req.URL)
	domainHint := strings.ToLower(strings.TrimSpace(req.Domain))
	titleHint := normalizeTitle(req.Title)
	hasHint := urlHint != "" || domainHint != "" || titleHint != ""
	urlOrDomainHint := urlHint != "" || domainHint != ""
	var candidates []int
	for index, tab := range tabs {
		if tab.Type != "" && tab.Type != "page" {
			continue
		}
		if !hasHint {
			candidates = append(candidates, index)
			continue
		}
		urlOrDomainMatched := (urlHint != "" && urlHintMatches(tab.URL, urlHint)) ||
			(domainHint != "" && urlDomain(tab.URL) == domainHint)
		if urlOrDomainHint && !urlOrDomainMatched {
			// An explicit URL/domain hint that does not match must fail closed,
			// even if the title happens to look similar.
			continue
		}
		titleMatched := titleHint != "" && titlesMatch(req.Title, tab.Title)
		if !urlOrDomainHint && titleHint != "" && !titleMatched {
			continue
		}
		candidates = append(candidates, index)
	}
	return candidates
}

// detectActiveTab asks a bounded set of candidate pages whether they are the
// visible/focused tab. It is best-effort: on any failure the tab is simply not
// marked active and selection falls back to the first candidate.
func (p *Provider) detectActiveTab(ctx context.Context, tabs []Tab, candidates []int) int {
	best := -1
	bestScore := 0
	limit := len(candidates)
	if limit > 8 {
		limit = 8
	}
	for _, index := range candidates[:limit] {
		score := p.tabActivity(ctx, tabs[index])
		if score > bestScore {
			bestScore = score
			best = index
		}
	}
	if bestScore == 0 {
		return -1
	}
	return best
}

func (p *Provider) tabActivity(ctx context.Context, tab Tab) int {
	wsURL, err := validateWebSocketURL(tab.WebSocketURL)
	if err != nil {
		return 0
	}
	probeCtx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	conn, err := p.dial(probeCtx, wsURL)
	if err != nil {
		return 0
	}
	defer conn.Close(websocket.StatusNormalClosure, "activity probe complete")
	client := &wsClient{conn: conn, timeout: 400 * time.Millisecond}
	var response struct {
		Result struct {
			Value struct {
				Visible string `json:"visible"`
				Focused bool   `json:"focused"`
			} `json:"value"`
		} `json:"result"`
		ExceptionDetails *json.RawMessage `json:"exceptionDetails"`
	}
	if err := client.call(probeCtx, "Runtime.evaluate", map[string]any{
		"expression":    "({visible: (typeof document !== 'undefined' && document.visibilityState) || '', focused: (typeof document !== 'undefined' && document.hasFocus ? document.hasFocus() : false)})",
		"returnByValue": true,
	}, &response); err != nil {
		return 0
	}
	if response.ExceptionDetails != nil {
		return 0
	}
	switch {
	case response.Result.Value.Visible == "visible" && response.Result.Value.Focused:
		return 3
	case response.Result.Value.Visible == "visible":
		return 2
	case response.Result.Value.Focused:
		return 1
	default:
		return 0
	}
}

func normalizeURLHint(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	return strings.TrimSuffix(value, "/")
}

func urlHintMatches(tabURL, hint string) bool {
	tab := normalizeURLHint(tabURL)
	if tab == "" || hint == "" {
		return false
	}
	return tab == hint || strings.Contains(tab, hint)
}

func normalizeTitle(raw string) string {
	title := strings.ToLower(strings.TrimSpace(raw))
	title = strings.Join(strings.Fields(title), " ")
	suffixes := []string{
		" - google chrome",
		" - microsoft edge",
		" - chromium",
		" - chrome",
		" - edge",
		" - brave",
		" - opera",
		" - vivaldi",
	}
	for {
		trimmed := false
		for _, suffix := range suffixes {
			if strings.HasSuffix(title, suffix) {
				title = strings.TrimSpace(strings.TrimSuffix(title, suffix))
				trimmed = true
			}
		}
		if !trimmed {
			return title
		}
	}
}

// titlesMatch compares a window title with a tab title in both directions.
// Browser window titles normally append " - Google Chrome"/" - Microsoft Edge";
// normalizeTitle removes that suffix so "Example App - Chrome" matches
// "Example App". Mutual containment covers pages that add a site suffix.
func titlesMatch(windowTitle, tabTitle string) bool {
	window := normalizeTitle(windowTitle)
	tab := normalizeTitle(tabTitle)
	if window == "" || tab == "" {
		return false
	}
	return window == tab || strings.Contains(window, tab) || strings.Contains(tab, window)
}

func urlDomain(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func generationOf(frames []frameNode) string {
	if len(frames) == 0 {
		return ""
	}
	sorted := append([]frameNode(nil), frames...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	digest := sha256.New()
	for _, frame := range sorted {
		_, _ = fmt.Fprintf(digest, "%s\x00%s\x00%s\x00%s\x00%s\n",
			frame.ID, frame.ParentID, frame.LoaderID, frame.URL, frame.Name)
	}
	return "cdp_" + hex.EncodeToString(digest.Sum(nil))[:24]
}

func normalizeBounds(rect evalRect, metrics evalMetrics, req Request) (Bounds, bool) {
	if req.CaptureW <= 0 || req.CaptureH <= 0 {
		return Bounds{}, false
	}
	if rect.Width <= 0 || rect.Height <= 0 {
		return Bounds{}, false
	}
	outerWidth := metrics.OuterWidth
	if outerWidth <= 0 {
		outerWidth = metrics.InnerWidth
	}
	outerHeight := metrics.OuterHeight
	if outerHeight <= 0 {
		outerHeight = metrics.InnerHeight
	}
	innerWidth := metrics.InnerWidth
	if innerWidth <= 0 {
		innerWidth = outerWidth
	}
	innerHeight := metrics.InnerHeight
	if innerHeight <= 0 {
		innerHeight = outerHeight
	}
	if outerWidth <= 0 || outerHeight <= 0 {
		return Bounds{}, false
	}
	dpr := metrics.DevicePixelRatio
	if dpr <= 0 {
		dpr = 1
	}
	// The viewport sits inside the outer browser window. The vertical chrome is
	// outerHeight-innerHeight; horizontal chrome is split evenly. This is an
	// approximation that the Chrome/Edge acceptance matrix (task 5.1) refines.
	offsetX := (outerWidth - innerWidth) / 2
	offsetY := outerHeight - innerHeight
	absoluteX := (metrics.ScreenX + offsetX + rect.X) * dpr
	absoluteY := (metrics.ScreenY + offsetY + rect.Y) * dpr
	width := rect.Width * dpr
	height := rect.Height * dpr
	x := (absoluteX - float64(req.CaptureX)) / float64(req.CaptureW)
	y := (absoluteY - float64(req.CaptureY)) / float64(req.CaptureH)
	w := width / float64(req.CaptureW)
	h := height / float64(req.CaptureH)
	if x >= 1 || y >= 1 || x+w <= 0 || y+h <= 0 {
		return Bounds{}, false
	}
	if x < 0 {
		w += x
		x = 0
	}
	if y < 0 {
		h += y
		y = 0
	}
	if x+w > 1 {
		w = 1 - x
	}
	if y+h > 1 {
		h = 1 - y
	}
	if w <= 0 || h <= 0 {
		return Bounds{}, false
	}
	return Bounds{
		Space: "normalized_0_1",
		X:     round6(x),
		Y:     round6(y),
		W:     round6(w),
		H:     round6(h),
	}, true
}

func elementScroll(raw *evalScroll) *ElementScroll {
	if raw == nil {
		return nil
	}
	return &ElementScroll{
		X:            raw.X,
		Y:            raw.Y,
		ClientWidth:  raw.ClientWidth,
		ClientHeight: raw.ClientHeight,
		ScrollWidth:  raw.ScrollWidth,
		ScrollHeight: raw.ScrollHeight,
	}
}

func dedupeStates(states []string) []string {
	if len(states) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(states))
	for _, state := range states {
		if state == "" || seen[state] {
			continue
		}
		seen[state] = true
		out = append(out, truncateText(state, 32))
	}
	return out
}

func dedupeActions(actions []string) []string {
	if len(actions) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(actions))
	for _, action := range actions {
		if action == "" || seen[action] {
			continue
		}
		seen[action] = true
		out = append(out, truncateText(action, 32))
	}
	return out
}

func refExists(elements []Element, ref string) bool {
	for _, element := range elements {
		if element.Ref == ref {
			return true
		}
	}
	return false
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// boundSnapshot enforces the response budget by dropping the tail of the
// element list, never by truncating individual JSON bytes.
func (p *Provider) boundSnapshot(snapshot *Snapshot) {
	for {
		raw, err := json.Marshal(snapshot)
		if err != nil {
			snapshot.SizeBytes = 0
			return
		}
		size := int64(len(raw))
		if size <= p.cfg.MaxResponseBytes {
			snapshot.SizeBytes = size
			return
		}
		if len(snapshot.Elements) > 0 {
			keep := len(snapshot.Elements) / 2
			snapshot.Elements = snapshot.Elements[:keep]
			snapshot.Truncated = true
			snapshot.Complete = false
			snapshot.NodesObserved = len(snapshot.Elements) + 1
			if snapshot.Focus != nil && !refExists(snapshot.Elements, snapshot.Focus.Ref) {
				snapshot.Focus = nil
			}
			continue
		}
		if len(snapshot.Tabs) > 0 || len(snapshot.Frames) > 0 {
			snapshot.Tabs = nil
			snapshot.Frames = nil
			snapshot.Truncated = true
			snapshot.Complete = false
			continue
		}
		if snapshot.Scroll != nil {
			snapshot.Scroll = nil
			continue
		}
		if snapshot.Focus != nil {
			snapshot.Focus = nil
			continue
		}
		if len(snapshot.Limitations) > 0 {
			snapshot.Limitations = nil
			continue
		}
		// Nothing else can be safely dropped; the service's aggregate response
		// budget will decide whether to drop the semantic payload entirely.
		snapshot.SizeBytes = size
		return
	}
}

func truncateText(value string, limit int) string {
	if limit <= 0 || len(value) == 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func round6(value float64) float64 {
	const scale = 1e6
	return float64(int64(value*scale+0.5)) / scale
}
