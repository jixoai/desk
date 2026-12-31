/**
 * Rolling diagnostic trace for this viewer.
 *
 * A network glitch is gone by the time anyone notices it and reaches for a "start recording"
 * button, so this keeps a fixed window of recent samples in memory at all times and lets the
 * operator export it after the fact. Nothing is written to disk while running, and nothing is
 * sent anywhere: the exported file is the only artifact, and someone has to hand it over.
 *
 * This module holds only the data model and the ring: sampling and UI live in main.ts, so the
 * parts that can be wrong in an interesting way (window trimming, summary arithmetic, export
 * shape) are testable without a browser.
 */

/** Bump when a field is added or its meaning changes, so old exports are not silently misread. */
export const TRACE_VERSION = 1;

/** How many one-second samples the ring keeps. Three minutes is enough to cover "it happened a moment ago". */
export const TRACE_WINDOW = 180;

/** Which ICE candidate pair actually carried the stream. */
export interface TraceTransport {
  /** Local candidate type: host, srflx, prflx, relay. */
  local: string | null;
  /** Remote candidate type, same vocabulary. */
  remote: string | null;
  /** Selected pair round trip, ms. */
  rttMs: number | null;
}

/**
 * One periodic observation.
 *
 * Deliberately flat and small: a trace that is heavy enough to perturb the thing it measures
 * is worse than no trace. Every field is either already sampled for the HUD or free to read
 * from the same getStats() call.
 */
export interface TraceSample {
  /** Viewer-monotonic ms, for ordering within the export. */
  t: number;
  /** Wall clock, so an export can be lined up with an agent log. */
  wall: string;
  transportState: string;
  transportMode: string;
  peerConnection: string | null;
  /** Video inbound: decoded frames per second, averaged over the sample. */
  fps: number;
  /** Video inbound: Mbps over the sample. */
  mbps: number;
  /** Frames per second the host encoder actually produced for this lane.
   *
   * This is the one host-side number that can prove the encoder itself stalled: if the viewer
   * is at 0 fps while the host is still emitting, the loss is in transit; if the host also
   * stopped, the encoder is the suspect. No bitrate is reported by /capabilities, so none is
   * invented here. */
  hostFps: number | null;
  /** Host capture cost, ms. */
  captureMs: number | null;
  /** Host encode cost, ms. */
  encodeMs: number | null;
  /** End-to-end per-frame latency, ms; null until enough frames are seen. */
  latencyMs: number | null;
  /** Transport segment of the latency, ms. */
  networkMs: number | null;
  /** Frames the viewer could not draw in time since the previous sample. */
  superseded: number;
  /** RTP packets lost since the previous sample. */
  lost: number;
  /** Retransmission requests since the previous sample: the LAN dropping a sub-1% rate. */
  nacks: number;
  /** Keyframe requests since the previous sample: a decode break the sender had to repair. */
  plis: number;
  /** Interarrival jitter reported by RTP, ms. */
  jitterMs: number | null;
  /** Decoded picture size. */
  width: number | null;
  height: number | null;
  /** Candidate pair in use, or null before a pair is selected. */
  transport: TraceTransport | null;
  /** Whether the picture is considered current. */
  stale: boolean;
}

/** A discrete thing that happened, pinned to the timeline so a spike can be read in context. */
export interface TraceEvent {
  t: number;
  wall: string;
  kind: string;
  detail?: Record<string, string | number | boolean | null>;
}

export interface TraceMeta {
  version: number;
  /** Wall clock when the export was taken. */
  exportedAt: string;
  /** Window covered, seconds. */
  windowSeconds: number;
  page: string;
  userAgent: string;
  /** Host kernel fingerprint, when the page could read it. */
  host: Record<string, string | number | null>;
  /** How many samples were dropped from the front of the window. */
  droppedSamples: number;
}

type Entry = { kind: 'sample'; sample: TraceSample } | { kind: 'event'; event: TraceEvent };

/** Fixed-size ring of samples and events, newest last. */
export class TraceRing {
  private readonly samples: TraceSample[] = [];
  private readonly events: TraceEvent[] = [];
  private dropped = 0;

  constructor(private readonly window: number = TRACE_WINDOW) {}

  /** Adds one sample; older samples fall off the front once the window is full. */
  addSample(sample: TraceSample): void {
    this.samples.push(sample);
    while (this.samples.length > this.window) {
      this.samples.shift();
      this.dropped += 1;
    }
    // Events age out with the samples, not on their own schedule: an event whose samples are
    // gone can no longer be read in context, and keeping it would also outlive its window in
    // the export. Doing it here (not only on add) covers events that arrived before any
    // sample, which is exactly the case of a marker pressed while the timeline is still empty.
    this.dropExpiredEvents();
  }

  /** Adds one event. Events are bounded by the sample window's span, not by count. */
  addEvent(event: TraceEvent): void {
    this.events.push(event);
    this.dropExpiredEvents();
  }

  private dropExpiredEvents(): void {
    if (this.samples.length === 0) return;
    const cutoff = this.samples[0].t;
    while (this.events.length > 0 && this.events[0].t < cutoff) this.events.shift();
  }

  /** Most recent sample, or null before the first one. */
  latest(): TraceSample | null {
    return this.samples.length > 0 ? this.samples[this.samples.length - 1] : null;
  }

  clear(): void {
    this.samples.length = 0;
    this.events.length = 0;
    this.dropped = 0;
  }

  get size(): number {
    return this.samples.length;
  }

  /** The whole window, oldest first, as the export lines. */
  entries(): Entry[] {
    const merged: Entry[] = [];
    let s = 0, e = 0;
    while (s < this.samples.length || e < this.events.length) {
      const nextSample = s < this.samples.length ? this.samples[s].t : Infinity;
      const nextEvent = e < this.events.length ? this.events[e].t : Infinity;
      if (nextEvent <= nextSample) merged.push({ kind: 'event', event: this.events[e++] });
      else merged.push({ kind: 'sample', sample: this.samples[s++] });
    }
    return merged;
  }
}

/** Aggregates the window into the numbers that answer "was it actually bad, and where". */
export interface TraceSummary {
  samples: number;
  /** Covered span, seconds. */
  spanSeconds: number;
  rttMs: { min: number | null; median: number | null; p95: number | null; max: number | null };
  /** Peak transport latency, ms, and when it happened. */
  worstNetworkMs: number | null;
  worstNetworkAt: string | null;
  lost: number;
  nacks: number;
  plis: number;
  superseded: number;
  /** Candidate pair types seen, so a relayed path cannot be mistaken for a direct one. */
  pairs: string[];
}

function sorted(values: number[]): number[] {
  return values.slice().sort((a, b) => a - b);
}

function quantile(values: number[], q: number): number | null {
  if (values.length === 0) return null;
  const index = Math.min(values.length - 1, Math.max(0, Math.round(q * (values.length - 1))));
  return values[index];
}

/** Summarises the current window. Cheap enough to run on every export. */
export function summarise(ring: TraceRing): TraceSummary {
  const samples = ring.entries().flatMap((entry) => (entry.kind === 'sample' ? [entry.sample] : []));
  const rtt = sorted(samples.flatMap((s) => (s.transport?.rttMs == null ? [] : [s.transport.rttMs])));
  let worstNetworkMs: number | null = null;
  let worstNetworkAt: string | null = null;
  let lost = 0, nacks = 0, plis = 0, superseded = 0;
  const pairs = new Set<string>();
  for (const s of samples) {
    lost += s.lost;
    nacks += s.nacks;
    plis += s.plis;
    superseded += s.superseded;
    if (s.transport) pairs.add(`${s.transport.local ?? '?'}->${s.transport.remote ?? '?'}`);
    if (s.networkMs != null && (worstNetworkMs == null || s.networkMs > worstNetworkMs)) {
      worstNetworkMs = s.networkMs;
      worstNetworkAt = s.wall;
    }
  }
  const span = samples.length > 1 ? (samples[samples.length - 1].t - samples[0].t) / 1000 : 0;
  return {
    samples: samples.length,
    spanSeconds: Math.round(span * 10) / 10,
    rttMs: {
      min: rtt.length ? rtt[0] : null,
      median: quantile(rtt, 0.5),
      p95: quantile(rtt, 0.95),
      max: rtt.length ? rtt[rtt.length - 1] : null,
    },
    worstNetworkMs,
    worstNetworkAt,
    lost,
    nacks,
    plis,
    superseded,
    pairs: [...pairs].sort(),
  };
}

/**
 * Renders the export.
 *
 * JSONL rather than one array: a huge single object is awkward to hand over in pieces and
 * awkward to inspect, while one line per observation can be grepped, counted and truncated.
 * The first line carries the summary so the shape of the problem is visible without parsing
 * every sample.
 */
export function renderTrace(ring: TraceRing, meta: Omit<TraceMeta, 'version' | 'droppedSamples' | 'windowSeconds' | 'exportedAt'> & { exportedAt?: Date }): string {
  const summary = summarise(ring);
  const header: TraceMeta = {
    version: TRACE_VERSION,
    exportedAt: (meta.exportedAt ?? new Date()).toISOString(),
    windowSeconds: summary.spanSeconds,
    page: meta.page,
    userAgent: meta.userAgent,
    host: meta.host,
    droppedSamples: 0,
  };
  const lines: string[] = [];
  lines.push(JSON.stringify({ kind: 'meta', meta: header, summary }));
  for (const entry of ring.entries()) {
    // The row's kind names the row type; the event's own type goes under `event` so a marker
    // cannot masquerade as a different row shape in a consumer that switches on kind.
    lines.push(JSON.stringify(entry.kind === 'sample'
      ? { kind: 'sample', ...entry.sample }
      : { kind: 'event', event: entry.event }));
  }
  return lines.join('\n') + '\n';
}
