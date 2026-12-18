package cdp

import (
	"strconv"
	"strings"
)

// snapshotScript is evaluated inside an isolated world in one frame. It walks
// the DOM in document order and returns a bounded, JSON-serializable view of
// the visible elements. It never touches screenshots, OCR, UIA or the network.
const snapshotScript = `(function () {
  var MAX_NODES = __MAX_NODES__;
  var MAX_TEXT = __MAX_TEXT__;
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
  function actionsOf(role) {
    switch (role) {
      case 'button': case 'link': case 'checkbox': case 'radio': case 'switch': case 'tab': case 'menuitem': case 'option': return ['click'];
      case 'textbox': case 'searchbox': case 'combobox': case 'slider': return ['click', 'set_value'];
      default: return [];
    }
  }
  function statesOf(el, role) {
    var states = [];
    if (el.disabled) states.push('disabled'); else states.push('enabled');
    if (documentHasFocus && el === document.activeElement) states.push('focused');
    var tag = el.tagName.toLowerCase();
    if (el.tabIndex >= 0 || tag === 'a' || tag === 'button' || tag === 'input' || tag === 'select' || tag === 'textarea') states.push('focusable');
    if (el.checked) states.push('checked');
    if (el.selected) states.push('selected');
    if (el.readOnly) states.push('readonly');
    if (el.required) states.push('required');
    if (el.getAttribute && el.getAttribute('aria-expanded') === 'true') states.push('expanded');
    if (el.getAttribute && el.getAttribute('aria-disabled') === 'true') states.push('disabled');
    if (tag === 'input' && el.type === 'password') states.push('sensitive');
    if (el.scrollHeight > el.clientHeight + 1 || el.scrollWidth > el.clientWidth + 1) states.push('scrollable');
    return states;
  }
  function valueOf(el) {
    if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT') {
      if (el.type === 'password') return null;
      return clean(el.value);
    }
    return null;
  }
  var elements = [];
  var focusIndex = -1;
  var documentHasFocus = false;
  try { documentHasFocus = document.hasFocus ? document.hasFocus() : false; } catch (err) { documentHasFocus = false; }
  var truncated = false;
  var viewportWidth = window.innerWidth || document.documentElement.clientWidth || 0;
  var viewportHeight = window.innerHeight || document.documentElement.clientHeight || 0;
  function walk(el) {
    if (elements.length >= MAX_NODES) { truncated = true; return; }
    if (!el || el.nodeType !== 1 || SKIP[el.tagName]) return;
    var style = null;
    try { style = window.getComputedStyle(el); } catch (err) { style = null; }
    if (style && (style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse' || parseFloat(style.opacity || '1') === 0)) {
      return;
    }
    var rect = el.getBoundingClientRect();
    var visible = rect.width > 0 && rect.height > 0 && rect.bottom > 0 && rect.right > 0 && rect.top < viewportHeight && rect.left < viewportWidth;
    if (visible) {
      var role = roleOf(el);
      var scroll = null;
      if (el.scrollHeight > el.clientHeight + 1 || el.scrollWidth > el.clientWidth + 1) {
        scroll = {
          x: el.scrollLeft, y: el.scrollTop,
          client_width: el.clientWidth, client_height: el.clientHeight,
          scroll_width: el.scrollWidth, scroll_height: el.scrollHeight
        };
      }
      if (documentHasFocus && el === document.activeElement && el !== document.body && el !== document.documentElement) focusIndex = elements.length;
      elements.push({
        role: role,
        name: nameOf(el),
        value: valueOf(el),
        rect: { x: rect.left, y: rect.top, width: rect.width, height: rect.height },
        states: statesOf(el, role),
        actions: actionsOf(role),
        scroll: scroll
      });
    }
    var children = el.children || [];
    for (var i = 0; i < children.length; i++) walk(children[i]);
    if (el.shadowRoot && el.shadowRoot.children) {
      for (var j = 0; j < el.shadowRoot.children.length; j++) walk(el.shadowRoot.children[j]);
    }
  }
  walk(document.body || document.documentElement);
  var doc = document.documentElement || {};
  var body = document.body || {};
  return {
    url: location.href,
    title: document.title || '',
    ready_state: document.readyState || '',
    scroll: {
      x: window.scrollX || window.pageXOffset || 0,
      y: window.scrollY || window.pageYOffset || 0,
      viewport_width: viewportWidth,
      viewport_height: viewportHeight,
      document_width: Math.max(doc.scrollWidth || 0, body.scrollWidth || 0),
      document_height: Math.max(doc.scrollHeight || 0, body.scrollHeight || 0)
    },
    metrics: {
      screen_x: window.screenX || 0,
      screen_y: window.screenY || 0,
      outer_width: window.outerWidth || viewportWidth,
      outer_height: window.outerHeight || viewportHeight,
      inner_width: viewportWidth,
      inner_height: viewportHeight,
      device_pixel_ratio: window.devicePixelRatio || 1
    },
    focus_index: focusIndex,
    elements: elements,
    truncated: truncated
  };
})()`

// buildScript specializes the snapshot script with the node/text budget.
func buildScript(maxNodes int) string {
	script := strings.ReplaceAll(snapshotScript, "__MAX_NODES__", strconv.Itoa(maxNodes))
	return strings.ReplaceAll(script, "__MAX_TEXT__", strconv.Itoa(maxTextChars))
}
