/**
 * Shortcut hints and modifier mapping for the desktop the viewer controls.
 *
 * The engine reports that desktop as "backend" in /capabilities: macos, windows,
 * x11 or wayland. The browser the viewer runs in can be a different OS, so the
 * local primary shortcut modifier (Command on macOS, Control elsewhere) is mapped
 * onto the target's primary modifier instead of being sent verbatim.
 *
 * Everything here is pure so the mapping can be unit tested without a DOM.
 */

/** The desktop the engine controls, derived from the /capabilities "backend" field. */
export type TargetOS = 'macos' | 'windows' | 'linux' | 'unknown';

const BACKEND_TARGET: Readonly<Record<string, TargetOS>> = Object.freeze({
  macos: 'macos',
  windows: 'windows',
  x11: 'linux',
  wayland: 'linux',
});

/**
 * Maps a /capabilities "backend" value to the desktop it controls.
 * Missing or unrecognised values stay unknown so the viewer keeps its old behavior.
 */
export function targetOSFromBackend(backend: unknown): TargetOS {
  return typeof backend === 'string' ? BACKEND_TARGET[backend] ?? 'unknown' : 'unknown';
}

/** How one desktop names the four physical modifier keys. */
export interface ModifierLabels {
  readonly control: string;
  readonly alt: string;
  readonly shift: string;
  readonly meta: string;
}

const TARGET_LABELS: Readonly<Record<TargetOS, ModifierLabels>> = Object.freeze({
  macos: Object.freeze({ control: '⌃', alt: '⌥', shift: '⇧', meta: '⌘' }),
  windows: Object.freeze({ control: 'Ctrl', alt: 'Alt', shift: 'Shift', meta: 'Win' }),
  linux: Object.freeze({ control: 'Ctrl', alt: 'Alt', shift: 'Shift', meta: 'Super' }),
  unknown: Object.freeze({ control: 'Ctrl', alt: 'Alt', shift: 'Shift', meta: 'Super' }),
});

/** Names every modifier the way the target desktop names it. Unknown keeps the viewer's static labels. */
export function modifierLabels(os: TargetOS): ModifierLabels {
  return TARGET_LABELS[os];
}

/** Names one modifier the way the target desktop names it. */
export function modifierLabel(os: TargetOS, modifier: keyof ModifierLabels): string {
  return TARGET_LABELS[os][modifier];
}

/** The modifier the target desktop uses for its primary shortcuts: Command on macOS, Control elsewhere. */
export function primaryModifier(os: TargetOS): 'meta' | 'control' {
  return os === 'macos' ? 'meta' : 'control';
}

/** HID usages that the Meta and Control keys swap between, for both sides of the keyboard. */
const META_CONTROL_SWAP: Readonly<Record<number, number>> = Object.freeze({ 224: 227, 227: 224, 228: 231, 231: 228 });

/** Applies the Meta/Control swap to one HID usage, leaving every other key untouched. */
export function mapModifierKey(code: number, swap: boolean): number {
  return swap ? META_CONTROL_SWAP[code] ?? code : code;
}

/**
 * Whether Meta and Control should swap by default. The swap is on exactly when the
 * local browser and the target desktop disagree about the primary shortcut modifier,
 * so Command lands on Control for a Windows or Linux target and Control lands on
 * Command for a macOS target. An unknown target keeps the original macos() default.
 */
export function defaultMetaAsCtrl(localIsMac: boolean, os: TargetOS): boolean {
  if (os === 'unknown') return localIsMac;
  return localIsMac !== (primaryModifier(os) === 'meta');
}

/** Text for the keys-panel toggle that swaps Meta and Control. Unknown keeps the original wording. */
export function metaToggleLabel(os: TargetOS): string {
  if (os === 'unknown') return 'Use ⌘ as Ctrl';
  return `Swap ${modifierLabel(os, 'meta')}/Ctrl`;
}

const KEY_LABELS: Readonly<Record<string, string>> = Object.freeze({
  Escape: 'Esc',
  PrintScreen: 'Print Screen',
  Delete: 'Del',
  Backspace: 'Backspace',
  Enter: 'Enter',
  Return: 'Enter',
  Tab: 'Tab',
  Space: 'Space',
  ArrowUp: '↑',
  ArrowDown: '↓',
  ArrowLeft: '←',
  ArrowRight: '→',
});

const MODIFIER_NAMES: Readonly<Record<string, keyof ModifierLabels>> = Object.freeze({
  ControlLeft: 'control', ControlRight: 'control',
  ShiftLeft: 'shift', ShiftRight: 'shift',
  AltLeft: 'alt', AltRight: 'alt',
  MetaLeft: 'meta', MetaRight: 'meta',
});

/** Renders one HID key name the way the target desktop writes it. */
function keyLabel(os: TargetOS, name: string): string {
  const modifier = MODIFIER_NAMES[name];
  if (modifier) return modifierLabel(os, modifier);
  if (KEY_LABELS[name]) return KEY_LABELS[name];
  if (name.startsWith('Key')) return name.slice(3);
  if (name.startsWith('Digit')) return name.slice(5);
  if (name.startsWith('Numpad')) return `Num${name.slice(6)}`;
  return name;
}

/**
 * Renders a HID key combination for the target desktop: "⌘C" on macOS,
 * "Ctrl+C" on Windows and Linux. Unknown keeps the viewer's original "Super+D" style.
 */
export function shortcutLabel(os: TargetOS, names: readonly string[]): string {
  const separator = os === 'macos' ? '' : '+';
  return names.map((name) => keyLabel(os, name)).join(separator);
}
