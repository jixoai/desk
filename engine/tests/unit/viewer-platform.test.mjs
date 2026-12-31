import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { after, test } from 'node:test';
import { join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { buildSync } from 'esbuild';

const root = fileURLToPath(new URL('../..', import.meta.url));
mkdirSync(join(root, 'build'), { recursive: true });
const directory = mkdtempSync(join(root, 'build', 'viewer-platform-test-'));
after(() => rmSync(directory, { recursive: true, force: true }));

/** Bundles one viewer module the way the viewer build does, then imports it. */
function load(entry, name) {
  const bundle = buildSync({
    entryPoints: [join(root, entry)],
    bundle: true,
    platform: 'neutral',
    format: 'esm',
    write: false,
  });
  const path = join(directory, `${name}.mjs`);
  writeFileSync(path, bundle.outputFiles[0].contents);
  return import(pathToFileURL(path).href);
}

const {
  defaultMetaAsCtrl, mapModifierKey, metaToggleLabel, modifierLabel, modifierLabels, primaryModifier,
  shortcutLabel, targetOSFromBackend,
} = await load('viewer/platform.ts', 'platform');
const {
  TOOLBAR_ACTIONS, TOOLBAR_BREAKPOINT, TOOLBAR_BUTTON, TOOLBAR_GAP, TOOLBAR_INSET, toolbarLayout,
} = await load('viewer/toolbar-layout.ts', 'toolbar-layout');

test('capabilities backend selects the target desktop and anything else stays unknown', () => {
  for (const [backend, expected] of [
    ['macos', 'macos'],
    ['windows', 'windows'],
    ['x11', 'linux'],
    ['wayland', 'linux'],
    ['linux', 'unknown'],
    ['MACOS', 'unknown'],
    ['', 'unknown'],
    [undefined, 'unknown'],
    [null, 'unknown'],
    [42, 'unknown'],
    [{}, 'unknown'],
  ]) {
    assert.equal(targetOSFromBackend(backend), expected, String(backend));
  }
});

test('modifier labels speak each target desktop, and unknown keeps the current wording', () => {
  assert.deepEqual(modifierLabels('macos'), { control: '⌃', alt: '⌥', shift: '⇧', meta: '⌘' });
  assert.deepEqual(modifierLabels('windows'), { control: 'Ctrl', alt: 'Alt', shift: 'Shift', meta: 'Win' });
  assert.deepEqual(modifierLabels('linux'), { control: 'Ctrl', alt: 'Alt', shift: 'Shift', meta: 'Super' });
  assert.deepEqual(modifierLabels('unknown'), { control: 'Ctrl', alt: 'Alt', shift: 'Shift', meta: 'Super' });
  assert.equal(modifierLabel('macos', 'meta'), '⌘');
  assert.equal(modifierLabel('windows', 'meta'), 'Win');
  assert.equal(modifierLabel('linux', 'meta'), 'Super');
});

test('the primary shortcut modifier is Command on macOS and Control elsewhere', () => {
  assert.equal(primaryModifier('macos'), 'meta');
  assert.equal(primaryModifier('windows'), 'control');
  assert.equal(primaryModifier('linux'), 'control');
  assert.equal(primaryModifier('unknown'), 'control');
});

test('Meta and Control swap only when the local and target primary modifiers differ', () => {
  for (const [localIsMac, os, expected] of [
    [true, 'macos', false],
    [true, 'windows', true],
    [true, 'linux', true],
    [false, 'macos', true],
    [false, 'windows', false],
    [false, 'linux', false],
    [true, 'unknown', true],
    [false, 'unknown', false],
  ]) {
    assert.equal(defaultMetaAsCtrl(localIsMac, os), expected, `local mac: ${localIsMac}, target: ${os}`);
  }
});

test('Command on a macOS browser lands as Ctrl on a Windows target and the reverse holds too', () => {
  const macToWindows = defaultMetaAsCtrl(true, 'windows');
  assert.equal(macToWindows, true, 'a Mac browser controlling Windows must swap Meta and Control');
  assert.equal(mapModifierKey(227, macToWindows), 224, '⌘ must arrive as Ctrl');
  assert.equal(mapModifierKey(224, macToWindows), 227, 'Ctrl must arrive as Win');

  const windowsToMac = defaultMetaAsCtrl(false, 'macos');
  assert.equal(windowsToMac, true, 'a Windows browser controlling macOS must swap Meta and Control');
  assert.equal(mapModifierKey(224, windowsToMac), 227, 'Ctrl must arrive as ⌘');
  assert.equal(mapModifierKey(227, windowsToMac), 224, 'Win must arrive as Ctrl');

  const macToMac = defaultMetaAsCtrl(true, 'macos');
  assert.equal(mapModifierKey(227, macToMac), 227, '⌘ stays ⌘ on a macOS target');
  assert.equal(mapModifierKey(224, macToMac), 224, 'Ctrl stays Ctrl on a macOS target');
});

test('mapModifierKey swaps both keyboard sides and leaves every other key alone', () => {
  assert.equal(mapModifierKey(224, true), 227);
  assert.equal(mapModifierKey(227, true), 224);
  assert.equal(mapModifierKey(228, true), 231);
  assert.equal(mapModifierKey(231, true), 228);
  for (const code of [4, 41, 57, 76, 100, 225, 226, 0]) {
    assert.equal(mapModifierKey(code, true), code);
  }
  for (const code of [224, 227, 228, 231, 4]) {
    assert.equal(mapModifierKey(code, false), code);
  }
});

test('shortcut hints use the target desktop symbols and key names', () => {
  assert.equal(shortcutLabel('macos', ['MetaLeft', 'KeyC']), '⌘C');
  assert.equal(shortcutLabel('macos', ['ControlLeft', 'KeyC']), '⌃C');
  assert.equal(shortcutLabel('macos', ['ControlLeft', 'AltLeft', 'Delete']), '⌃⌥Del');
  assert.equal(shortcutLabel('macos', ['ShiftLeft', 'Digit3']), '⇧3');
  assert.equal(shortcutLabel('macos', ['MetaLeft']), '⌘');

  assert.equal(shortcutLabel('windows', ['ControlLeft', 'KeyC']), 'Ctrl+C');
  assert.equal(shortcutLabel('windows', ['MetaLeft', 'KeyD']), 'Win+D');
  assert.equal(shortcutLabel('windows', ['ControlLeft', 'ShiftLeft', 'Escape']), 'Ctrl+Shift+Esc');
  assert.equal(shortcutLabel('windows', ['AltLeft', 'Tab']), 'Alt+Tab');
  assert.equal(shortcutLabel('windows', ['PrintScreen']), 'Print Screen');

  assert.equal(shortcutLabel('linux', ['MetaLeft', 'KeyD']), 'Super+D');
  assert.equal(shortcutLabel('linux', ['MetaLeft']), 'Super');
  assert.equal(shortcutLabel('linux', ['ControlLeft', 'AltLeft', 'Delete']), 'Ctrl+Alt+Del');
});

test('an unknown target renders exactly the labels the viewer shipped with', () => {
  const legacy = [
    [['ControlLeft'], 'Ctrl'],
    [['AltLeft'], 'Alt'],
    [['ShiftLeft'], 'Shift'],
    [['MetaLeft'], 'Super'],
    [['ControlLeft', 'AltLeft', 'Delete'], 'Ctrl+Alt+Del'],
    [['Escape'], 'Esc'],
    [['Tab'], 'Tab'],
    [['AltLeft', 'Tab'], 'Alt+Tab'],
    [['ControlLeft', 'KeyC'], 'Ctrl+C'],
    [['ControlLeft', 'KeyV'], 'Ctrl+V'],
    [['ControlLeft', 'ShiftLeft', 'Escape'], 'Ctrl+Shift+Esc'],
    [['PrintScreen'], 'Print Screen'],
    [['MetaLeft', 'KeyD'], 'Super+D'],
  ];
  for (const [names, label] of legacy) assert.equal(shortcutLabel('unknown', names), label, names.join('+'));
});

test('the Meta/Control toggle is labelled for the target desktop', () => {
  assert.equal(metaToggleLabel('unknown'), 'Use ⌘ as Ctrl');
  assert.equal(metaToggleLabel('macos'), 'Swap ⌘/Ctrl');
  assert.equal(metaToggleLabel('windows'), 'Swap Win/Ctrl');
  assert.equal(metaToggleLabel('linux'), 'Swap Super/Ctrl');
});

test('the compact toolbar wraps every action inside phone widths instead of overflowing', () => {
  for (const width of [320, 360, 375, 390, 414, 430, 480, 560]) {
    const layout = toolbarLayout(width);
    assert.equal(layout.compact, true, `${width}px uses the compact layout`);
    assert.equal(layout.button, TOOLBAR_BUTTON.compact);
    assert.ok(layout.perRow >= 1);
    assert.ok(layout.rows <= 2, `${width}px needs ${layout.rows} rows`);
    assert.ok(layout.rowWidth <= layout.content, `${width}px: ${layout.rowWidth}px row must fit ${layout.content}px`);
    assert.equal(layout.fits, true, `${width}px must not overflow`);
    assert.equal(layout.available, width - TOOLBAR_INSET * 2);
    assert.equal(layout.gap, TOOLBAR_GAP);
  }
});

test('a single phone row never subtracts the gap it does not use', () => {
  const layout = toolbarLayout(430);
  assert.equal(layout.rows, 1);
  assert.equal(layout.rowWidth, TOOLBAR_ACTIONS * TOOLBAR_BUTTON.compact + (TOOLBAR_ACTIONS - 1) * TOOLBAR_GAP);
});

test('desktop widths keep the original single-row 28px toolbar', () => {
  for (const width of [561, 640, 768, 1024, 1440]) {
    const layout = toolbarLayout(width);
    assert.equal(layout.compact, false, `${width}px uses the wide layout`);
    assert.equal(layout.button, TOOLBAR_BUTTON.wide);
    assert.equal(layout.rows, 1);
    assert.equal(layout.fits, true);
    assert.equal(layout.rowWidth, TOOLBAR_ACTIONS * TOOLBAR_BUTTON.wide + (TOOLBAR_ACTIONS - 1) * TOOLBAR_GAP);
  }
  const missing = toolbarLayout(undefined);
  assert.equal(missing.compact, false, 'a missing viewport width falls back to the wide layout');
});

test('the shipped stylesheet implements the toolbar layout contract', () => {
  const html = readFileSync(join(root, 'viewer/index.html'), 'utf8');
  assert.ok(html.includes(`@media (max-width:${TOOLBAR_BREAKPOINT}px){`), 'the compact breakpoint is missing');
  const media = html.slice(html.indexOf(`@media (max-width:${TOOLBAR_BREAKPOINT}px){`));
  assert.ok(media.includes('#toolbar{left:8px;right:8px;transform:none'), 'the compact bar must span the viewport');
  assert.ok(media.includes('#toolbar{left:8px;right:8px;transform:none;align-items:stretch;max-width:calc(100vw - 16px)}'));
  assert.ok(media.includes('.bar{flex-wrap:wrap;'), 'the bar must wrap instead of overflowing');
  assert.ok(media.includes('#toolbar-actions{flex:1 1 100%;flex-wrap:wrap;'), 'the action row must wrap');
  assert.ok(media.includes(`.bar button{width:${TOOLBAR_BUTTON.compact}px;height:${TOOLBAR_BUTTON.compact}px}`), 'compact buttons must be 40x40');
  assert.ok(media.includes('.panel button{min-width:40px;min-height:40px;'), 'panel buttons must keep a 40x40 target');
  assert.ok(media.includes('.pill{min-height:40px;'), 'pills must keep a 40px target');
  assert.equal((html.match(/data-action="/g) ?? []).length, TOOLBAR_ACTIONS, 'TOOLBAR_ACTIONS must match the toolbar');
  assert.ok(!/overflow-x:\s*(auto|scroll)/.test(html), 'the toolbar must not scroll sideways');
});
