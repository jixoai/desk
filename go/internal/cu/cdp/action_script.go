package cdp

import (
	"encoding/json"
	"fmt"
	"strings"
)

// buildActionScript returns one self-contained DOM action evaluated inside the
// element's frame. It walks the same document order/visibility rules as the
// observation script, picks the recorded ordinal, verifies the snapshot
// identity and performs the action atomically in the page. It never asks for
// screenshots, coordinates or OCR.
func buildActionScript(req ActionRequest) string {
	role, _ := json.Marshal(req.Expected.Role)
	name, _ := json.Marshal(req.Expected.Name)
	text, _ := json.Marshal(req.Text)
	script := strings.NewReplacer(
		"__ORDINAL__", fmt.Sprintf("%d", req.Ordinal),
		"__ACTION__", jsString(req.Action),
		"__PATTERN__", jsString(req.Pattern),
		"__DIRECTION__", jsString(req.Direction),
		"__AMOUNT__", fmt.Sprintf("%d", req.Amount),
		"__EXPECTED_ROLE__", string(role),
		"__EXPECTED_NAME__", string(name),
		"__EXPECTED_SENSITIVE__", fmt.Sprintf("%t", req.Expected.Sensitive),
		"__TEXT__", string(text),
	).Replace(actionScriptTemplate)
	return script
}

// jsString embeds a Go string as a JS string literal (JSON strings are valid
// JavaScript string literals for the characters we accept).
func jsString(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(encoded)
}

const actionScriptTemplate = `(function () {
  var DESK_CU_ACTION = true;
  var ORDINAL = __ORDINAL__;
  var ACTION = __ACTION__;
  var PATTERN = __PATTERN__;
  var DIRECTION = __DIRECTION__;
  var AMOUNT = __AMOUNT__;
  var EXPECTED_ROLE = __EXPECTED_ROLE__;
  var EXPECTED_NAME = __EXPECTED_NAME__;
  var EXPECTED_SENSITIVE = __EXPECTED_SENSITIVE__;
  var TEXT = __TEXT__;
  var MAX_TEXT = 512;
  var SKIP = {SCRIPT:1,STYLE:1,META:1,LINK:1,HEAD:1,TITLE:1,NOSCRIPT:1,TEMPLATE:1,BR:1,SVG:1,PATH:1,CLIPPATH:1,DEFS:1,LINEARGRADIENT:1,STOP:1};
  function clean(value) {
    if (value === null || value === undefined) return '';
    var text = String(value).replace(/\s+/g, ' ').trim();
    return text.length > MAX_TEXT ? text.slice(0, MAX_TEXT) : text;
  }
  function roleOf(el) {
    var explicit = el.getAttribute && el.getAttribute('role');
    if (explicit) return explicit;
    var tag = el.tagName.toLowerCase();
    switch (tag) {
      case 'a': return el.hasAttribute('href') ? 'link' : 'generic';
      case 'button': return 'button';
      case 'input':
        switch ((el.type || 'text').toLowerCase()) {
          case 'button': case 'submit': case 'reset': return 'button';
          case 'checkbox': return 'checkbox';
          case 'radio': return 'radio';
          case 'range': return 'slider';
          case 'search': return 'searchbox';
          case 'email': case 'tel': case 'url': case 'number': case 'date': case 'datetime-local': return 'textbox';
          default: return 'textbox';
        }
      case 'textarea': return 'textbox';
      case 'select': return el.multiple ? 'listbox' : 'combobox';
      case 'option': return 'option';
      case 'img': return 'img';
      case 'h1': case 'h2': case 'h3': case 'h4': case 'h5': case 'h6': return 'heading';
      case 'ul': case 'ol': return 'list';
      case 'li': return 'listitem';
      case 'table': return 'table';
      case 'thead': case 'tbody': case 'tfoot': return 'rowgroup';
      case 'tr': return 'row';
      case 'td': return 'cell';
      case 'th': return 'columnheader';
      case 'nav': return 'navigation';
      case 'main': return 'main';
      case 'header': return 'banner';
      case 'footer': return 'contentinfo';
      case 'form': return 'form';
      case 'iframe': return 'iframe';
      case 'body': case 'html': return 'document';
      default: return 'generic';
    }
  }
  function nameOf(el) {
    var attr = el.getAttribute && el.getAttribute('aria-label');
    if (attr) return clean(attr);
    attr = el.getAttribute && el.getAttribute('alt');
    if (attr) return clean(attr);
    attr = el.getAttribute && el.getAttribute('placeholder');
    if (attr) return clean(attr);
    attr = el.getAttribute && el.getAttribute('title');
    if (attr) return clean(attr);
    if (el.labels && el.labels.length) return clean(el.labels[0].innerText || el.labels[0].textContent);
    if (el.tagName === 'INPUT' && (el.type === 'button' || el.type === 'submit' || el.type === 'reset')) return clean(el.value);
    return clean(el.innerText || el.textContent || '');
  }
  function styleHidden(el) {
    var style = null;
    try { style = window.getComputedStyle(el); } catch (err) { style = null; }
    return !!(style && (style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse' || parseFloat(style.opacity || '1') === 0));
  }
  function rectVisible(el) {
    var rect = el.getBoundingClientRect();
    var viewportWidth = window.innerWidth || document.documentElement.clientWidth || 0;
    var viewportHeight = window.innerHeight || document.documentElement.clientHeight || 0;
    return rect.width > 0 && rect.height > 0 && rect.bottom > 0 && rect.right > 0 && rect.top < viewportHeight && rect.left < viewportWidth;
  }
  function findOrdinal() {
    var index = 0;
    var found = null;
    function walk(el) {
      if (found || !el || el.nodeType !== 1 || SKIP[el.tagName]) return;
      // Match the observation walk exactly: a style-hidden element also hides
      // its subtree (no descent). A merely offscreen rectangle is skipped but
      // its children are still visited.
      if (styleHidden(el)) return;
      if (rectVisible(el)) {
        if (index === ORDINAL) { found = el; return; }
        index++;
      }
      var children = el.children || [];
      for (var i = 0; i < children.length && !found; i++) walk(children[i]);
      if (!found && el.shadowRoot && el.shadowRoot.children) {
        for (var j = 0; j < el.shadowRoot.children.length && !found; j++) walk(el.shadowRoot.children[j]);
      }
    }
    walk(document.body || document.documentElement);
    return found;
  }
  function dispatch(el, type) {
    var event = null;
    try {
      event = new Event(type, {bubbles: true, cancelable: true});
    } catch (err) {
      event = document.createEvent('Event');
      event.initEvent(type, true, true);
    }
    el.dispatchEvent(event);
  }
  function setNativeValue(el) {
    var tag = el.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA') {
      var proto = tag === 'TEXTAREA' ? window.HTMLTextAreaElement.prototype : window.HTMLInputElement.prototype;
      var descriptor = Object.getOwnPropertyDescriptor(proto, 'value');
      if (descriptor && descriptor.set) {
        descriptor.set.call(el, TEXT);
      } else {
        el.value = TEXT;
      }
      dispatch(el, 'input');
      dispatch(el, 'change');
      return true;
    }
    if (tag === 'SELECT') {
      var match = null;
      var options = el.options || [];
      for (var optionIndex = 0; optionIndex < options.length; optionIndex++) {
        var option = options[optionIndex];
        if (option.value === TEXT || clean(option.textContent) === TEXT) {
          match = option;
          break;
        }
      }
      if (!match) return false;
      el.value = match.value;
      dispatch(el, 'input');
      dispatch(el, 'change');
      return true;
    }
    if (el.isContentEditable) {
      el.textContent = TEXT;
      dispatch(el, 'input');
      dispatch(el, 'change');
      return true;
    }
    return false;
  }
  function perform(el) {
    switch (ACTION) {
      case 'click':
        if (el.disabled) return {ok: false, reason: 'disabled'};
        el.click();
        return {ok: true, pattern: 'click'};
      case 'set_value':
        if (el.disabled || el.readOnly) return {ok: false, reason: 'readonly'};
        if (!setNativeValue(el)) return {ok: false, reason: 'unsupported'};
        return {ok: true, pattern: 'set_value'};
      case 'invoke':
        var pattern = String(PATTERN || 'click').toLowerCase();
        if (pattern === '' || pattern === 'click' || pattern === 'invoke') {
          if (el.disabled) return {ok: false, reason: 'disabled'};
          el.click();
          return {ok: true, pattern: 'click'};
        }
        if (pattern === 'focus') { el.focus(); return {ok: true, pattern: 'focus'}; }
        if (pattern === 'select') {
          if (typeof el.select === 'function') { el.select(); }
          else if (el.tagName === 'OPTION') { el.selected = true; dispatch(el, 'change'); }
          else { el.click(); }
          return {ok: true, pattern: 'select'};
        }
        if (pattern === 'toggle' || pattern === 'expand_collapse') {
          if (el.disabled) return {ok: false, reason: 'disabled'};
          el.click();
          return {ok: true, pattern: pattern};
        }
        if (pattern === 'scroll_into_view') {
          el.scrollIntoView({block: 'center', inline: 'center'});
          return {ok: true, pattern: 'scroll_into_view'};
        }
        return {ok: false, reason: 'unsupported'};
      case 'scroll':
        var amount = AMOUNT > 0 ? AMOUNT : 1;
        if (amount > 50) amount = 50;
        var step = 50 * amount;
        var left = 0, top = 0;
        if (DIRECTION === 'up') top = -step;
        else if (DIRECTION === 'down') top = step;
        else if (DIRECTION === 'left') left = -step;
        else if (DIRECTION === 'right') left = step;
        else return {ok: false, reason: 'unsupported'};
        var target = el;
        while (target && target.nodeType === 1 &&
               !(target.scrollHeight > target.clientHeight + 1 || target.scrollWidth > target.clientWidth + 1)) {
          target = target.parentElement;
        }
        if (target && target.nodeType === 1 && typeof target.scrollBy === 'function') {
          target.scrollBy({left: left, top: top, behavior: 'auto'});
        } else {
          window.scrollBy({left: left, top: top, behavior: 'auto'});
        }
        return {ok: true, pattern: 'scroll'};
      default:
        return {ok: false, reason: 'unsupported'};
    }
  }
  var el = findOrdinal();
  if (!el) return {found: false, matched: false, injected: false, ok: false, reason: 'element_missing'};
  var role = roleOf(el);
  if (role.length > 64) role = role.slice(0, 64);
  var name = nameOf(el);
  var sensitive = !!(el.tagName === 'INPUT' && String(el.type).toLowerCase() === 'password');
  var matched = true;
  if (EXPECTED_ROLE && role !== EXPECTED_ROLE) matched = false;
  if (EXPECTED_NAME && name !== EXPECTED_NAME) matched = false;
  if (sensitive !== EXPECTED_SENSITIVE) matched = false;
  if (!matched) return {found: true, matched: false, injected: false, ok: false, reason: 'element_changed', role: role, name: name};
  var outcome;
  try {
    outcome = perform(el);
  } catch (err) {
    return {found: true, matched: true, injected: true, ok: false, reason: 'failed', role: role};
  }
  return {
    found: true,
    matched: true,
    injected: !!outcome.ok,
    ok: !!outcome.ok,
    reason: outcome.reason || '',
    pattern: outcome.pattern || '',
    role: role,
    sensitive: sensitive
  };
})()`
