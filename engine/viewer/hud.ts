/**
 * Structured stream statistics for the HUD.
 *
 * The panel used to be one long sentence, which made the transport and the encoder hard
 * to find. Every fact is now a labelled row so the two questions people actually ask —
 * "is this WebRTC?" and "is this hardware?" — are answered at a glance.
 *
 * Pure so the row set can be unit tested without a DOM.
 */
import type { LatencyReport } from './latency.js';

export interface HudRow {
  readonly label: string;
  readonly value: string;
  /** Marks the value that explains a degraded path, so the panel can highlight it. */
  readonly warn?: boolean;
}

export interface HudInput {
  /** Transport actually carrying the picture. */
  readonly transport: string;
  /** Why that transport is in use, shown when it is not the preferred one. */
  readonly transportNote?: string;
  readonly codec?: string;
  readonly encoder?: string;
  readonly transfer?: string;
  readonly width: number;
  readonly height: number;
  readonly hostFps?: number;
  readonly drawnFps: number;
  readonly mbps: number;
  readonly latency?: LatencyReport | null;
  /** Host-side resource lines the engine already formats, if any. */
  readonly metrics?: string;
}

const CODEC_NAMES: Readonly<Record<string, string>> = Object.freeze({
  h264: 'H.264',
  hevc: 'HEVC',
  h265: 'HEVC',
  av1: 'AV1',
});

/** Maps the engine's codec identifier onto the name people recognise. */
export function codecLabel(codec: string | undefined | null): string {
  if (!codec) return '';
  return CODEC_NAMES[codec.trim().toLowerCase()] ?? codec;
}

const BACKEND_NAMES: Readonly<Record<string, string>> = Object.freeze({
  macos: 'macOS',
  windows: 'Windows',
  x11: 'Linux (X11)',
  wayland: 'Linux (Wayland)',
});

/** True when a hostname is the machine itself or on its own network. */
export function isLocalHostname(host: string): boolean {
  return host === 'localhost' || host === '127.0.0.1' || host === '::1' || host === '[::1]'
    || /^10\./.test(host) || /^192\.168\./.test(host) || /^172\.(1[6-9]|2\d|3[01])\./.test(host)
    || host.endsWith('.local');
}

/**
 * Whether a bridge that only knows its own private addresses could still be reached.
 *
 * Host candidates on loopback and RFC 1918 addresses are useless to a browser on another
 * network, so a remote page needs a routable address, a TURN relay, or STUN to learn the
 * NAT mapping for hole punching.
 */
export function bridgeReachable(
  reach: { hasPublicAddress: boolean; hasTurn: boolean; hasStun?: boolean } | null,
  host: string,
): boolean {
  if (!reach || isLocalHostname(host)) return true;
  // STUN is enough to learn the NAT mapping, so hole punching can still succeed.
  return reach.hasPublicAddress || reach.hasTurn || reach.hasStun === true;
}

/** Names the desktop the engine drives, as reported by /capabilities "backend". */
export function backendLabel(backend: string | undefined | null): string {
  if (!backend) return 'unknown';
  return BACKEND_NAMES[backend] ?? backend;
}

/** Renders one millisecond figure, or em dashes while it is still being measured. */
function ms(value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value)) return '—';
  return `${value.toFixed(1)} ms`;
}

/** Splits "Cgroup CPU (one core): 12% · Cgroup RAM: 3 MiB" into one row per metric. */
function metricRows(line: string): HudRow[] {
  const rows: HudRow[] = [];
  for (const segment of line.split('·')) {
    const at = segment.indexOf(':');
    if (at <= 0) continue;
    const label = segment.slice(0, at).trim();
    const value = segment.slice(at + 1).trim();
    if (label && value) rows.push({ label, value });
  }
  return rows;
}

/** Builds the ordered rows shown in the statistics panel. */
export function hudRows(input: HudInput): HudRow[] {
  const rows: HudRow[] = [];
  rows.push(input.transportNote
    ? { label: 'Transport', value: input.transport, warn: true }
    : { label: 'Transport', value: input.transport });
  if (input.transportNote) rows.push({ label: 'Why', value: input.transportNote, warn: true });

  const codec = codecLabel(input.codec);
  if (codec) rows.push({ label: 'Codec', value: codec });
  if (input.encoder) rows.push({ label: 'Encoder', value: input.encoder });
  if (input.transfer) rows.push({ label: 'Transfer', value: input.transfer });

  const size = input.width && input.height ? `${input.width}×${input.height}` : '—';
  rows.push({ label: 'Source', value: input.hostFps ? `${size} @ ${input.hostFps} fps` : size });
  rows.push({ label: 'Drawn', value: `${input.drawnFps.toFixed(1)} fps` });
  rows.push({ label: 'Bitrate', value: `${input.mbps.toFixed(2)} Mbps` });

  const latency = input.latency;
  if (latency && latency.frames > 0) {
    const frame = latency.median;
    rows.push({ label: 'Latency', value: `${ms(frame.totalMs)} median of ${latency.frames}` });
    rows.push({ label: '  Capture', value: ms(frame.captureMs) });
    rows.push({ label: '  Encode', value: ms(frame.encodeMs) });
    rows.push({ label: '  Network', value: ms(frame.networkMs) });
    rows.push({ label: '  Decode', value: ms(frame.decodeMs) });
    rows.push({ label: '  Paint', value: ms(frame.paintMs) });
  } else {
    rows.push({ label: 'Latency', value: 'measuring' });
  }

  for (const line of (input.metrics ?? '').split('\n')) rows.push(...metricRows(line));
  return rows;
}
