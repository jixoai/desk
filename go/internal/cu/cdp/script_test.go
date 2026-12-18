package cdp

import (
	"context"
	"encoding/json"
	"os/exec"
	"testing"
	"time"
)

// TestSnapshotScriptCollectsFakeDOM executes the real snapshotScript in Node
// against a tiny hand-written DOM. It is skipped when Node is unavailable; the
// Go unit tests already cover the provider's parsing and normalization.
func TestSnapshotScriptCollectsFakeDOM(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available; skipping executable DOM-script test")
	}
	const harness = `
function makeEl(tag, opts) {
  opts = opts || {};
  var rect = opts.rect || { left: 0, top: 0, width: 10, height: 10, bottom: 10, right: 10 };
  return {
    nodeType: 1,
    tagName: tag.toUpperCase(),
    children: opts.children || [],
    style: Object.assign({ display: 'block', visibility: 'visible', opacity: '1' }, opts.style || {}),
    attributes: opts.attributes || {},
    labels: opts.labels || [],
    innerText: opts.innerText || '',
    textContent: opts.innerText || '',
    disabled: !!opts.disabled,
    tabIndex: opts.tabIndex === undefined ? -1 : opts.tabIndex,
    checked: !!opts.checked,
    selected: !!opts.selected,
    readOnly: !!opts.readOnly,
    required: !!opts.required,
    scrollHeight: opts.scrollHeight === undefined ? 10 : opts.scrollHeight,
    scrollWidth: opts.scrollWidth === undefined ? 10 : opts.scrollWidth,
    clientHeight: opts.clientHeight === undefined ? 10 : opts.clientHeight,
    clientWidth: opts.clientWidth === undefined ? 10 : opts.clientWidth,
    scrollLeft: opts.scrollLeft || 0,
    scrollTop: opts.scrollTop || 0,
    type: opts.type || '',
    value: opts.value || '',
    shadowRoot: opts.shadowRoot || null,
    getAttribute: function (name) { return Object.prototype.hasOwnProperty.call(this.attributes, name) ? this.attributes[name] : null; },
    hasAttribute: function (name) { return Object.prototype.hasOwnProperty.call(this.attributes, name); },
    getBoundingClientRect: function () { return rect; }
  };
}
var button = makeEl('button', { tabIndex: 0, attributes: { 'aria-label': 'Submit' }, rect: { left: 100, top: 50, width: 100, height: 25, bottom: 75, right: 200 } });
var input = makeEl('input', { tabIndex: 0, type: 'text', placeholder: 'Email', value: 'a@b.example', rect: { left: 20, top: 100, width: 100, height: 20, bottom: 120, right: 120 } });
var link = makeEl('a', { tabIndex: 0, attributes: { href: '/more' }, innerText: 'More', rect: { left: 20, top: 150, width: 40, height: 15, bottom: 165, right: 60 } });
var body = makeEl('body', { children: [button, input, link], scrollHeight: 1200, clientHeight: 300, scrollWidth: 400, clientWidth: 400 });
var html = makeEl('html', { children: [body], scrollHeight: 1200, clientHeight: 300, scrollWidth: 400, clientWidth: 400 });
globalThis.document = {
  title: 'Demo Page',
  readyState: 'complete',
  body: body,
  documentElement: html,
  activeElement: button,
  hasFocus: function () { return true; }
};
globalThis.window = {
  innerWidth: 400,
  innerHeight: 300,
  scrollX: 0,
  scrollY: 10,
  pageXOffset: 0,
  pageYOffset: 10,
  screenX: 0,
  screenY: 0,
  outerWidth: 400,
  outerHeight: 320,
  devicePixelRatio: 2,
  getComputedStyle: function (el) { return el.style; }
};
globalThis.location = { href: 'https://example.com/app' };
`
	code := harness + "\nvar __result = " + buildScript(10) + ";\nprocess.stdout.write(JSON.stringify(__result));"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "-e", code).Output()
	if err != nil {
		t.Fatalf("node script failed: %v", err)
	}
	var result struct {
		Title  string `json:"title"`
		URL    string `json:"url"`
		Scroll struct {
			Y              float64 `json:"y"`
			ViewportWidth  float64 `json:"viewport_width"`
			ViewportHeight float64 `json:"viewport_height"`
			DocumentHeight float64 `json:"document_height"`
		} `json:"scroll"`
		Metrics struct {
			DevicePixelRatio float64 `json:"device_pixel_ratio"`
		} `json:"metrics"`
		FocusIndex int `json:"focus_index"`
		Elements   []struct {
			Role  string `json:"role"`
			Name  string `json:"name"`
			Value any    `json:"value"`
			Rect  struct {
				X      float64 `json:"x"`
				Y      float64 `json:"y"`
				Width  float64 `json:"width"`
				Height float64 `json:"height"`
			} `json:"rect"`
			States  []string `json:"states"`
			Actions []string `json:"actions"`
		} `json:"elements"`
		Truncated bool `json:"truncated"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("script output is not JSON: %v (%s)", err, output)
	}
	if result.Title != "Demo Page" || result.URL != "https://example.com/app" {
		t.Fatalf("document metadata = %+v", result)
	}
	if result.Scroll.Y != 10 || result.Scroll.ViewportWidth != 400 || result.Scroll.DocumentHeight != 1200 {
		t.Fatalf("scroll = %+v", result.Scroll)
	}
	if result.Metrics.DevicePixelRatio != 2 {
		t.Fatalf("metrics = %+v", result.Metrics)
	}
	if result.FocusIndex != 1 {
		// body is index 0, button is index 1.
		t.Fatalf("focus index = %d", result.FocusIndex)
	}
	roles := map[string]bool{}
	for _, element := range result.Elements {
		roles[element.Role] = true
	}
	for _, want := range []string{"document", "button", "textbox", "link"} {
		if !roles[want] {
			t.Fatalf("missing role %q in %+v", want, result.Elements)
		}
	}
	var buttonElement *struct {
		Role  string `json:"role"`
		Name  string `json:"name"`
		Value any    `json:"value"`
		Rect  struct {
			X      float64 `json:"x"`
			Y      float64 `json:"y"`
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
		} `json:"rect"`
		States  []string `json:"states"`
		Actions []string `json:"actions"`
	}
	for index := range result.Elements {
		if result.Elements[index].Role == "button" {
			buttonElement = &result.Elements[index]
		}
	}
	if buttonElement == nil || buttonElement.Name != "Submit" {
		t.Fatalf("button = %+v", buttonElement)
	}
	if buttonElement.Rect.X != 100 || buttonElement.Rect.Y != 50 || buttonElement.Rect.Width != 100 {
		t.Fatalf("button rect = %+v", buttonElement.Rect)
	}
	if !contains(buttonElement.States, "focused") {
		t.Fatalf("button states = %+v", buttonElement.States)
	}
	if !contains(buttonElement.Actions, "click") {
		t.Fatalf("button actions = %+v", buttonElement.Actions)
	}
	if result.Truncated {
		t.Fatal("small fake DOM must not be truncated")
	}
}
