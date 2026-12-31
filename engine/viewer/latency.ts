/**
 * Per-frame latency bookkeeping for one viewer.
 *
 * Host-side capture and encode come from the engine's /capabilities statistics; arrival,
 * decode and paint are measured here. Correlating the two needs one clock sync: the engine
 * reports its monotonic clock in microseconds, the viewer maps that onto performance.now()
 * with a midpoint estimate from a fetch round trip.
 */

/** Host-side pipeline cost, from the lane statistics in /capabilities. */
export interface HostPipeline {
  /** Display capture, in ms. */
  captureMs: number;
  /** Pixel conversion plus encoding, in ms. */
  encodeMs: number;
}

/** Mapping from the viewer clock onto the host clock. */
export interface ClockSync {
  /** host_ms - viewer_ms. */
  offsetMs: number;
  /** Round trip the offset was estimated over, in ms. */
  rttMs: number;
}

/** One frame's measured segments, all in ms. */
export interface FrameLatency {
  captureMs: number;
  encodeMs: number;
  /** Transport plus any encoder queueing beyond the averaged encode time. */
  networkMs: number;
  decodeMs: number;
  paintMs: number;
  /** Capture to painted. */
  totalMs: number;
}

/** Rolling view of recent frames. */
export interface LatencyReport {
  frames: number;
  latest: FrameLatency;
  median: FrameLatency;
}

interface Tracked {
  captureUs: number;
  arrivedAt: number;
  submittedAt?: number;
  decodedAt?: number;
  paintedAt?: number;
}

/** Frames kept for the median; enough for a stable reading at 60 fps without hiding a trend. */
const WINDOW = 60;
/** Frames in flight before the oldest is dropped; covers a decoder pipeline plus a burst. */
const MAX_TRACKED = 240;

/**
 * Estimates the host clock offset from one /capabilities round trip. The response was generated
 * somewhere between the request and its arrival, so the midpoint of the two viewer timestamps is
 * the best available estimate of when the host wrote its clock.
 */
export function clockSync(hostClockUs: number, sentAt: number, receivedAt: number): ClockSync {
  const hostMs = hostClockUs / 1000;
  const midpoint = (sentAt + receivedAt) / 2;
  return { offsetMs: hostMs - midpoint, rttMs: Math.max(0, receivedAt - sentAt) };
}

/** Median of a non-empty numeric list; mutates the argument. */
function median(values: number[]): number {
  values.sort((left, right) => left - right);
  const middle = values.length >> 1;
  return values.length % 2 ? values[middle] : (values[middle - 1] + values[middle]) / 2;
}

/**
 * Records when each frame arrived, was submitted for decode, decoded, and painted, then turns the
 * last few of them into a latency report. Unfinished frames are dropped silently: a frame that is
 * superseded before it paints never contributes a reading.
 */
export class LatencyMeter {
  private tracked = new Map<number, Tracked>();
  private completed: FrameLatency[] = [];

  /** Records a frame arriving from the transport. */
  arrived(timestampUs: number, at: number): void {
    this.tracked.set(timestampUs, { captureUs: timestampUs, arrivedAt: at });
    if (this.tracked.size > MAX_TRACKED) {
      const oldest = this.tracked.keys().next();
      if (!oldest.done) this.tracked.delete(oldest.value);
    }
  }

  /** Records the frame being handed to VideoDecoder.decode. */
  submitted(timestampUs: number, at: number): void {
    const frame = this.tracked.get(timestampUs);
    if (frame && frame.submittedAt === undefined) frame.submittedAt = at;
  }

  /** Records the decoder producing the frame. */
  decoded(timestampUs: number, at: number): void {
    const frame = this.tracked.get(timestampUs);
    if (frame && frame.submittedAt !== undefined && frame.decodedAt === undefined) frame.decodedAt = at;
  }

  /** Records the frame reaching the canvas. */
  painted(timestampUs: number, at: number, host: HostPipeline, sync: ClockSync | null): void {
    const frame = this.tracked.get(timestampUs);
    if (!frame) return;
    this.tracked.delete(timestampUs);
    if (frame.decodedAt === undefined || frame.paintedAt !== undefined) return;
    frame.paintedAt = at;
    const hostCaptureMs = frame.captureUs / 1000;
    const arrivalHostMs = sync ? frame.arrivedAt + sync.offsetMs : Number.NaN;
    this.completed.push({
      captureMs: host.captureMs,
      encodeMs: host.encodeMs,
      networkMs: sync ? arrivalHostMs - hostCaptureMs - host.captureMs - host.encodeMs : Number.NaN,
      decodeMs: frame.decodedAt - (frame.submittedAt ?? frame.decodedAt),
      paintMs: frame.paintedAt - frame.decodedAt,
      totalMs: sync ? frame.paintedAt + sync.offsetMs - hostCaptureMs : Number.NaN,
    });
    while (this.completed.length > WINDOW) this.completed.shift();
  }

  /** Forgets in-flight and completed frames, such as after a reconnect or a generation change. */
  reset(): void {
    this.tracked.clear();
    this.completed = [];
  }

  /** The most recent readings, or null until a frame has been painted with a clock sync. */
  report(): LatencyReport | null {
    const frames = this.completed.filter((frame) => Number.isFinite(frame.totalMs));
    if (!frames.length) return null;
    const medianOf = (pick: (frame: FrameLatency) => number) => median(frames.map(pick));
    return {
      frames: frames.length,
      latest: frames[frames.length - 1],
      median: {
        captureMs: medianOf((frame) => frame.captureMs),
        encodeMs: medianOf((frame) => frame.encodeMs),
        networkMs: medianOf((frame) => frame.networkMs),
        decodeMs: medianOf((frame) => frame.decodeMs),
        paintMs: medianOf((frame) => frame.paintMs),
        totalMs: medianOf((frame) => frame.totalMs),
      },
    };
  }
}

/** Formats a report for the HUD; a missing report says so instead of showing zeros. */
export function formatLatency(report: LatencyReport | null): string {
  if (!report) return 'Latency: measuring';
  const parts = [
    ['cap', report.median.captureMs],
    ['enc', report.median.encodeMs],
    ['net', report.median.networkMs],
    ['dec', report.median.decodeMs],
    ['paint', report.median.paintMs],
  ] as const;
  const detail = parts.map(([name, value]) => `${name} ${value.toFixed(1)}`).join(' · ');
  return `Latency: ${report.median.totalMs.toFixed(1)} ms (${detail})`;
}
