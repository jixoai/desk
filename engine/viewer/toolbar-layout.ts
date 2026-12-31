/**
 * Geometry of the viewer toolbar, shared by the stylesheet in viewer/index.html
 * and its unit test.
 *
 * The stylesheet is authoritative: at or below TOOLBAR_BREAKPOINT the fixed bar
 * spans the viewport with TOOLBAR_INSET on each side, its buttons keep a compact
 * touch target, and #toolbar-actions wraps instead of scrolling. This module
 * describes the same contract so a test can prove that the expanded action row
 * fits a phone viewport instead of spilling past its right edge.
 */

/** Viewport width at or below which the toolbar uses the compact, wrapping layout. */
export const TOOLBAR_BREAKPOINT = 560;

/** Side of one toolbar button in CSS pixels, per layout. */
export const TOOLBAR_BUTTON = Object.freeze({ wide: 28, compact: 40 });

/** Gap between toolbar buttons in CSS pixels. */
export const TOOLBAR_GAP = 2;

/** Padding inside the bar, per layout. */
export const TOOLBAR_PADDING = Object.freeze({ wide: 3, compact: 4 });

/** Border width of the bar. */
export const TOOLBAR_BORDER = 1;

/** Horizontal inset of the fixed toolbar from the viewport edge in the compact layout. */
export const TOOLBAR_INSET = 8;

/** Buttons inside #toolbar-actions; the toolbar toggle sits outside this count. */
export const TOOLBAR_ACTIONS = 9;

export interface ToolbarLayout {
  /** True when the viewport uses the compact layout. */
  readonly compact: boolean;
  /** Width the toolbar can occupy, after the compact insets. */
  readonly available: number;
  /** Width left for buttons inside the bar's border and padding. */
  readonly content: number;
  /** Side of one button in this layout. */
  readonly button: number;
  /** Gap between buttons. */
  readonly gap: number;
  /** Buttons that fit on one row. */
  readonly perRow: number;
  /** Rows the action buttons need. */
  readonly rows: number;
  /** Width of the widest row. */
  readonly rowWidth: number;
  /** True when every row fits inside the bar. */
  readonly fits: boolean;
}

/**
 * Lays out the toolbar buttons for one viewport width.
 * A non-finite width is treated as wide, which is also what the browser does
 * when the value is missing.
 */
export function toolbarLayout(viewportWidth: number, actions: number = TOOLBAR_ACTIONS): ToolbarLayout {
  const width = Number.isFinite(viewportWidth) && viewportWidth > 0 ? viewportWidth : TOOLBAR_BREAKPOINT + 1;
  const compact = width <= TOOLBAR_BREAKPOINT;
  const available = Math.max(0, compact ? width - TOOLBAR_INSET * 2 : width);
  const button = compact ? TOOLBAR_BUTTON.compact : TOOLBAR_BUTTON.wide;
  const gap = TOOLBAR_GAP;
  const padding = compact ? TOOLBAR_PADDING.compact : TOOLBAR_PADDING.wide;
  const content = Math.max(0, available - (padding + TOOLBAR_BORDER) * 2);
  const count = Math.max(1, Math.floor(actions));
  const perRow = Math.max(1, Math.floor((content + gap) / (button + gap)));
  const rows = Math.ceil(count / perRow);
  const widestRow = Math.min(count, perRow);
  const rowWidth = widestRow * button + Math.max(0, widestRow - 1) * gap;
  return { compact, available, content, button, gap, perRow, rows, rowWidth, fits: rowWidth <= content };
}
