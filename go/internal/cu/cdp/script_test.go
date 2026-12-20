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

// nodeActionHarness is a tiny hand-written DOM for executing the real
// buildActionScript in Node. It exercises ordinal selection, identity,
// sensitive matching, select/contenteditable writes and scroll targeting.
const nodeActionHarness = `
function makeEl(tag, opts) {
  opts = opts || {};
  var rect = opts.rect || { left: 0, top: 0, width: 10, height: 10, bottom: 10, right: 10 };
  var el = {
    nodeType: 1,
    tagName: tag.toUpperCase(),
    children: opts.children || [],
    parentElement: opts.parent || null,
    style: Object.assign({ display: 'block', visibility: 'visible', opacity: '1' }, opts.style || {}),
    attributes: opts.attributes || {},
    labels: [],
    innerText: opts.innerText || '',
    textContent: opts.textContent === undefined ? (opts.innerText || '') : opts.textContent,
    disabled: !!opts.disabled,
    tabIndex: -1,
    checked: false,
    selected: false,
    readOnly: !!opts.readOnly,
    required: false,
    isContentEditable: !!opts.isContentEditable,
    scrollHeight: opts.scrollHeight === undefined ? 10 : opts.scrollHeight,
    scrollWidth: opts.scrollWidth === undefined ? 10 : opts.scrollWidth,
    clientHeight: opts.clientHeight === undefined ? 10 : opts.clientHeight,
    clientWidth: opts.clientWidth === undefined ? 10 : opts.clientWidth,
    scrollLeft: 0,
    scrollTop: 0,
    type: opts.type || '',
    value: opts.value || '',
    options: opts.options || [],
    getAttribute: function (name) { return Object.prototype.hasOwnProperty.call(this.attributes, name) ? this.attributes[name] : null; },
    hasAttribute: function (name) { return Object.prototype.hasOwnProperty.call(this.attributes, name); },
    getBoundingClientRect: function () { return rect; },
    click: function () { if (!this.disabled) globalThis.__clicked = this.attributes['aria-label'] || this.innerText || this.value || this.tagName; },
    focus: function () { globalThis.__focused = this.attributes['aria-label'] || this.innerText || this.tagName; },
    select: function () { globalThis.__selected = true; },
    scrollIntoView: function () { globalThis.__scrolledIntoView = true; },
    scrollBy: function (opts) { globalThis.__scrollTarget = 'element'; this.scrollTop += (opts.top || 0); this.scrollLeft += (opts.left || 0); },
    dispatchEvent: function (event) { (globalThis.__events = globalThis.__events || []).push(event.type); return true; }
  };
  for (var i = 0; i < el.children.length; i++) el.children[i].parentElement = el;
  return el;
}
var buttonA = makeEl('button', { tabIndex: 0, attributes: { 'aria-label': 'A' }, rect: { left: 10, top: 10, width: 20, height: 20, bottom: 30, right: 30 } });
var buttonB = makeEl('button', { tabIndex: 0, attributes: { 'aria-label': 'B' }, rect: { left: 10, top: 40, width: 20, height: 20, bottom: 60, right: 30 } });
var buttonC = makeEl('button', { tabIndex: 0, attributes: { 'aria-label': 'C' }, disabled: true, rect: { left: 10, top: 70, width: 20, height: 20, bottom: 90, right: 30 } });
var textSecret = makeEl('input', { tabIndex: 0, type: 'text', attributes: { 'aria-label': 'Secret' }, rect: { left: 10, top: 100, width: 100, height: 20, bottom: 120, right: 110 } });
var passwordSecret = makeEl('input', { tabIndex: 0, type: 'password', attributes: { 'aria-label': 'Secret' }, rect: { left: 10, top: 130, width: 100, height: 20, bottom: 150, right: 110 } });
var selectEl = makeEl('select', {
  tabIndex: 0, rect: { left: 10, top: 160, width: 100, height: 20, bottom: 180, right: 110 },
  options: [
    { value: 'one', textContent: 'One' },
    { value: 'two', textContent: 'Two' }
  ],
  innerText: 'one two'
});
var editable = makeEl('div', { tabIndex: 0, isContentEditable: true, innerText: 'Editor', rect: { left: 10, top: 190, width: 100, height: 20, bottom: 210, right: 110 } });
var scrollChild = makeEl('button', { tabIndex: 0, attributes: { 'aria-label': 'ScrollChild' }, rect: { left: 10, top: 220, width: 20, height: 20, bottom: 240, right: 30 } });
var scrollContainer = makeEl('div', {
  rect: { left: 0, top: 200, width: 300, height: 100, bottom: 300, right: 300 },
  scrollHeight: 500, clientHeight: 100, scrollWidth: 300, clientWidth: 300,
  children: [scrollChild]
});
var body = makeEl('body', {
  children: [buttonA, buttonB, buttonC, textSecret, passwordSecret, selectEl, editable, scrollContainer],
  scrollHeight: 1200, clientHeight: 300, scrollWidth: 400, clientWidth: 400,
  rect: { left: 0, top: 0, width: 400, height: 300, bottom: 300, right: 400 }
});
var html = makeEl('html', { children: [body], rect: { left: 0, top: 0, width: 400, height: 300, bottom: 300, right: 400 } });
globalThis.document = {
  body: body,
  documentElement: html,
  activeElement: body,
  createEvent: function () { return { initEvent: function () {} }; }
};
globalThis.window = {
  innerWidth: 400,
  innerHeight: 300,
  getComputedStyle: function (el) { return el.style; },
  scrollBy: function (opts) { globalThis.__scrollTarget = 'window'; },
  HTMLInputElement: { prototype: { value: '' } },
  HTMLTextAreaElement: { prototype: { value: '' } }
};
globalThis.Event = function (type) { this.type = type; };
`

func runActionScriptInNode(t *testing.T, script string) map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available; skipping executable DOM action test")
	}
	code := nodeActionHarness + "\nvar __result = " + script + ";\nprocess.stdout.write(JSON.stringify(__result));"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "-e", code).Output()
	if err != nil {
		t.Fatalf("node action script failed: %v", err)
	}
	result := map[string]any{}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("action output is not JSON: %v (%s)", err, output)
	}
	return result
}

func TestActionScriptOrdinallySelectsAndChecksIdentity(t *testing.T) {
	script := buildActionScript(ActionRequest{
		Ordinal: 2, Action: "click", Expected: ActionIdentity{Role: "button", Name: "B"},
	})
	result := runActionScriptInNode(t, "({result: "+script+", clicked: globalThis.__clicked})")
	action, _ := result["result"].(map[string]any)
	if action["ok"] != true || action["matched"] != true || action["injected"] != true {
		t.Fatalf("result = %+v", result)
	}
	if result["clicked"] != "B" {
		t.Fatalf("ordinal 2 clicked %v, want B", result["clicked"])
	}
	// Identity mismatch must not click.
	mismatch := runActionScriptInNode(t, "({result: "+buildActionScript(ActionRequest{
		Ordinal: 2, Action: "click", Expected: ActionIdentity{Role: "button", Name: "Other"},
	})+", clicked: globalThis.__clicked})")
	mismatchAction, _ := mismatch["result"].(map[string]any)
	if mismatchAction["ok"] != false || mismatchAction["matched"] != false || mismatchAction["injected"] != false {
		t.Fatalf("mismatch = %+v", mismatch)
	}
	if mismatch["clicked"] != nil {
		t.Fatalf("identity mismatch clicked %v", mismatch["clicked"])
	}
}

func TestActionScriptChecksSensitiveIdentity(t *testing.T) {
	// Normal text field with the same name as the password field must not accept
	// a sensitive expectation (prevents writing a secret into a changed field).
	result := runActionScriptInNode(t, buildActionScript(ActionRequest{
		Ordinal: 4, Action: "set_value", Text: "secret", Expected: ActionIdentity{Role: "textbox", Name: "Secret", Sensitive: true},
	}))
	if result["matched"] != false || result["injected"] != false {
		t.Fatalf("normal field accepted sensitive identity: %+v", result)
	}
	password := runActionScriptInNode(t, buildActionScript(ActionRequest{
		Ordinal: 5, Action: "set_value", Text: "secret", Expected: ActionIdentity{Role: "textbox", Name: "Secret", Sensitive: true},
	}))
	if password["matched"] != true || password["ok"] != true || password["sensitive"] != true {
		t.Fatalf("password field rejected: %+v", password)
	}
}

func TestActionScriptSelectContentEditableAndScroll(t *testing.T) {
	selectResult := runActionScriptInNode(t, "({result: "+buildActionScript(ActionRequest{
		Ordinal: 6, Action: "set_value", Text: "two", Expected: ActionIdentity{Role: "combobox"},
	})+", selectValue: selectEl.value})")
	selectAction, _ := selectResult["result"].(map[string]any)
	if selectAction["ok"] != true || selectResult["selectValue"] != "two" {
		t.Fatalf("select result = %+v", selectResult)
	}
	missingOption := runActionScriptInNode(t, "({result: "+buildActionScript(ActionRequest{
		Ordinal: 6, Action: "set_value", Text: "missing", Expected: ActionIdentity{Role: "combobox"},
	})+", selectValue: selectEl.value})")
	missingAction, _ := missingOption["result"].(map[string]any)
	if missingAction["ok"] != false || missingAction["injected"] != false || missingAction["reason"] != "unsupported" {
		t.Fatalf("missing option = %+v", missingOption)
	}
	if missingOption["selectValue"] != "" {
		t.Fatalf("missing option cleared the select: %+v", missingOption)
	}
	editable := runActionScriptInNode(t, "({result: "+buildActionScript(ActionRequest{
		Ordinal: 7, Action: "set_value", Text: "new", Expected: ActionIdentity{Role: "generic", Name: "Editor"},
	})+", editableText: editable.textContent, events: globalThis.__events || []})")
	editableAction, _ := editable["result"].(map[string]any)
	if editableAction["ok"] != true || editable["editableText"] != "new" {
		t.Fatalf("editable = %+v", editable)
	}
	events, _ := editable["events"].([]any)
	if !containsAny(events, "input") || !containsAny(events, "change") {
		t.Fatalf("contenteditable events = %+v", events)
	}
	scroll := runActionScriptInNode(t, "({result: "+buildActionScript(ActionRequest{
		Ordinal: 9, Action: "scroll", Direction: "down", Amount: 1, Expected: ActionIdentity{Role: "button", Name: "ScrollChild"},
	})+", scrollTarget: globalThis.__scrollTarget, scrollTop: scrollContainer.scrollTop})")
	scrollAction, _ := scroll["result"].(map[string]any)
	if scrollAction["ok"] != true || scrollAction["pattern"] != "scroll" {
		t.Fatalf("scroll = %+v", scroll)
	}
	if scroll["scrollTarget"] != "element" || scroll["scrollTop"] != float64(50) {
		t.Fatalf("scroll target/top = %+v", scroll)
	}
}

func containsAny(values []any, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func TestActionScriptDisabledIsUnsupported(t *testing.T) {
	result := runActionScriptInNode(t, buildActionScript(ActionRequest{
		Ordinal: 3, Action: "click", Expected: ActionIdentity{Role: "button", Name: "C", Sensitive: false},
	}))
	if result["ok"] != false || result["injected"] != false || result["reason"] != "disabled" {
		t.Fatalf("disabled = %+v", result)
	}
}

// nodeHiddenHarness exercises the observation/action walk agreement: a
// style-hidden ancestor hides its subtree, while an offscreen rectangle only
// skips the element itself.
const nodeHiddenHarness = `
function makeEl(tag, opts) {
  opts = opts || {};
  var rect = opts.rect || { left: 10, top: 10, width: 20, height: 20, bottom: 30, right: 30 };
  var el = {
    nodeType: 1,
    tagName: tag.toUpperCase(),
    children: opts.children || [],
    parentElement: opts.parent || null,
    style: Object.assign({ display: 'block', visibility: 'visible', opacity: '1' }, opts.style || {}),
    attributes: opts.attributes || {},
    labels: [],
    innerText: opts.innerText || '',
    textContent: opts.innerText || '',
    disabled: false,
    tabIndex: -1,
    checked: false,
    selected: false,
    readOnly: false,
    required: false,
    isContentEditable: false,
    scrollHeight: 10,
    scrollWidth: 10,
    clientHeight: 10,
    clientWidth: 10,
    scrollLeft: 0,
    scrollTop: 0,
    type: '',
    value: '',
    options: [],
    getAttribute: function (name) { return Object.prototype.hasOwnProperty.call(this.attributes, name) ? this.attributes[name] : null; },
    hasAttribute: function (name) { return Object.prototype.hasOwnProperty.call(this.attributes, name); },
    getBoundingClientRect: function () { return rect; },
    click: function () { globalThis.__clicked = this.attributes['data-id'] || this.innerText; },
    focus: function () {},
    select: function () {},
    scrollIntoView: function () {},
    scrollBy: function () {},
    dispatchEvent: function () { return true; }
  };
  for (var i = 0; i < el.children.length; i++) el.children[i].parentElement = el;
  return el;
}
var faded = makeEl('button', { innerText: 'A', attributes: { 'data-id': 'faded' } });
var opacity = makeEl('div', { style: { opacity: '0' }, children: [faded], rect: { left: 10, top: 10, width: 20, height: 20, bottom: 30, right: 30 } });
var visibleChild = makeEl('button', { innerText: 'A', attributes: { 'data-id': 'visibleChild' }, style: { visibility: 'visible' } });
var hiddenVisibility = makeEl('div', { style: { visibility: 'hidden' }, children: [visibleChild], rect: { left: 10, top: 40, width: 20, height: 20, bottom: 60, right: 30 } });
var offscreenChild = makeEl('button', { innerText: 'A', attributes: { 'data-id': 'offscreenChild' } });
var offscreenAncestor = makeEl('div', { children: [offscreenChild], rect: { left: 500, top: 10, width: 20, height: 20, bottom: 30, right: 520 } });
var a1 = makeEl('button', { innerText: 'A', attributes: { 'data-id': 'A1' } });
var a2 = makeEl('button', { innerText: 'A', attributes: { 'data-id': 'A2' } });
var body = makeEl('body', {
  children: [opacity, hiddenVisibility, offscreenAncestor, a1, a2],
  rect: { left: 0, top: 0, width: 400, height: 300, bottom: 300, right: 400 },
  scrollHeight: 300, clientHeight: 300, scrollWidth: 400, clientWidth: 400
});
var html = makeEl('html', { children: [body], rect: { left: 0, top: 0, width: 400, height: 300, bottom: 300, right: 400 } });
globalThis.document = {
  title: 'Hidden',
  readyState: 'complete',
  body: body,
  documentElement: html,
  activeElement: body,
  hasFocus: function () { return true; },
  createEvent: function () { return { initEvent: function () {} }; }
};
globalThis.window = {
  innerWidth: 400,
  innerHeight: 300,
  scrollX: 0,
  scrollY: 0,
  pageXOffset: 0,
  pageYOffset: 0,
  screenX: 0,
  screenY: 0,
  outerWidth: 400,
  outerHeight: 300,
  devicePixelRatio: 1,
  getComputedStyle: function (el) { return el.style; },
  scrollBy: function () {},
  HTMLInputElement: { prototype: { value: '' } },
  HTMLTextAreaElement: { prototype: { value: '' } }
};
globalThis.location = { href: 'https://example.com/hidden' };
`

func runNodeExpression(t *testing.T, harness, expression string) map[string]any {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available; skipping executable DOM test")
	}
	code := harness + "\nvar __result = " + expression + ";\nprocess.stdout.write(JSON.stringify(__result));"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, node, "-e", code).Output()
	if err != nil {
		t.Fatalf("node script failed: %v", err)
	}
	result := map[string]any{}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("output is not JSON: %v (%s)", err, output)
	}
	return result
}

func TestSnapshotAndActionWalkAgreeOnHiddenSubtrees(t *testing.T) {
	snapshot := runNodeExpression(t, nodeHiddenHarness, buildScript(10))
	elements, _ := snapshot["elements"].([]any)
	if len(elements) != 4 {
		t.Fatalf("observed elements = %+v", snapshot["elements"])
	}
	names := make([]string, 0, len(elements))
	roles := make([]string, 0, len(elements))
	for _, raw := range elements {
		element, _ := raw.(map[string]any)
		names = append(names, element["name"].(string))
		roles = append(roles, element["role"].(string))
	}
	if roles[0] != "document" || names[1] != "A" || names[2] != "A" || names[3] != "A" {
		t.Fatalf("observed roles/names = %v %v", roles, names)
	}

	first := runNodeExpression(t, nodeHiddenHarness, "({result: "+buildActionScript(ActionRequest{
		Ordinal: 1, Action: "click", Expected: ActionIdentity{Role: "button", Name: "A"},
	})+", clicked: globalThis.__clicked})")
	action, _ := first["result"].(map[string]any)
	if action["matched"] != true || action["injected"] != true || action["ok"] != true {
		t.Fatalf("action = %+v", first)
	}
	if first["clicked"] != "offscreenChild" {
		t.Fatalf("ordinal 1 clicked %v, want offscreenChild (offscreen ancestor must still descend)", first["clicked"])
	}

	second := runNodeExpression(t, nodeHiddenHarness, "({result: "+buildActionScript(ActionRequest{
		Ordinal: 2, Action: "click", Expected: ActionIdentity{Role: "button", Name: "A"},
	})+", clicked: globalThis.__clicked})")
	if second["clicked"] != "A1" {
		t.Fatalf("ordinal 2 clicked %v, want A1 (hidden subtrees must not be counted)", second["clicked"])
	}

	third := runNodeExpression(t, nodeHiddenHarness, "({result: "+buildActionScript(ActionRequest{
		Ordinal: 3, Action: "click", Expected: ActionIdentity{Role: "button", Name: "A"},
	})+", clicked: globalThis.__clicked})")
	if third["clicked"] != "A2" {
		t.Fatalf("ordinal 3 clicked %v, want A2", third["clicked"])
	}
}
