import {
  CLOSE_BUSY, CLOSE_TAKEN, HEADER_SIZE, HID_KEYS, MAGIC, MAX_BYTES_IN_FLIGHT, MESSAGE_TYPES, VERSION, encodeAck, encodeAudioMic, encodeInput, encodeInputRecord,
  encodeTrackMask, fallbackStreamPath, isLoopback, parseMessage, socketTarget, streamPath, validToken, videoCodecString,
  type InputEvent, type Message, type VideoCodec,
} from '../src/protocol/index.js';
import {
  audible, audioView, effectiveSettings, initialAudio, micOpen, micSending, reduceAudio,
  type AudioEffect, type AudioEvent, type AudioModel, type AudioSettings, type Codec, type MicConstraints, type TrackMask,
} from './audio-state.js';
import {
  LatencyMeter,
  clockSync,
  formatLatency,
  type ClockSync,
  type FrameLatency,
  type HostPipeline,
  type LatencyReport,
} from './latency.js';
import { pickCodec } from './codec-choice.js';
import { viewLinks, type LinkPhase } from './links.js';
import { TraceRing, renderTrace, type TraceSample } from './trace.js';
import { renderLinks } from './status.js';
import {
  defaultMetaAsCtrl, mapModifierKey, metaToggleLabel, shortcutLabel, targetOSFromBackend,
  type TargetOS,
} from './platform.js';
import { backendLabel, bridgeReachable, codecLabel, hudRows } from './hud.js';

declare const __RELAY_AUDIO_WORKLET__: string;

const keys = HID_KEYS;
const canvas = document.querySelector('#screen') as HTMLCanvasElement,
  ctx = canvas.getContext('2d')!,
  status = document.querySelector('#status')!;
const cursor = document.querySelector('#cursor') as HTMLCanvasElement, cursorContext = cursor.getContext('2d')!;
const video = document.querySelector('#video') as HTMLVideoElement;
const clipboardSink = document.querySelector('#clipboard-sink') as HTMLTextAreaElement | null;
/** How the link asked the viewer to connect: WebSocket first with a WebRTC upgrade when offered, the plain WebSocket stream, WebRTC with a fallback, or WebRTC only. */
type TransportMode = 'auto' | 'ws' | 'rtc' | 'rtc-only';
/** Progress of the background WebRTC upgrade that runs beside a live WebSocket stream. */
type RtcProbe = 'idle' | 'probing' | 'unavailable';
/** Where the connection stands, including the reason WebRTC handed the stream over to WebSocket. */
type TransportState =
  | { state: 'ws-connecting' }
  | { state: 'ws-live'; rtcProbe: RtcProbe }
  | { state: 'rtc-connecting'; fallback: boolean }
  | { state: 'rtc-live'; fallback: boolean }
  | { state: 'rtc-fallback-ws'; reason: string }
  | { state: 'rtc-failed'; reason: string };
/** Reads the transport the link asked for; anything missing or unknown means WebSocket first with a WebRTC upgrade. */
function parseTransport(value: string | null): TransportMode {
  return value === 'ws' || value === 'rtc' || value === 'rtc-only' ? value : 'auto';
}
const transportParam = new URLSearchParams(location.hash.slice(1)).get('transport');
const transportMode: TransportMode = parseTransport(transportParam);
/** Reads the codec lane the viewer URL asked for; missing or unknown values use the engine default (H.264). */
function parseVideoCodec(value: string | null): VideoCodec | undefined {
  return value === 'h264' || value === 'hevc' || value === 'av1' ? value : undefined;
}
let streamCodec = parseVideoCodec(new URLSearchParams(location.search).get('codec'));
/** Set once a non-H.264 lane falls back to H.264, so a failing H.264 lane cannot reconnect forever. */
let codecFallbackUsed = false;
/** True when the link is allowed WebRTC and a WebSocket fallback behind it. */
const rtcFallback = transportMode === 'rtc';
let transport: TransportState = { state: 'ws-connecting' };
/** The credential the link carries: the session token, or a watch or control grant that opens a view-only stream. */
type Access = 'owner' | 'watch' | 'control';
let accessToken = '', access: Access = 'owner';
const trustedPage = location.protocol === 'https:' || isLoopback(location.hostname);
{
  const fragmentToken = new URLSearchParams(location.hash.slice(1)).get('token');
  const fragmentScope = new URLSearchParams(location.hash.slice(1)).get('scope');
  access = fragmentScope === 'watch' ? 'watch' : fragmentScope === 'control' ? 'control' : 'owner';
  if (fragmentToken !== null) {
    history.replaceState(null, '', location.pathname + location.search);
    if (validToken(fragmentToken) && trustedPage) accessToken = (document.querySelector('#access-token') as HTMLInputElement).value = fragmentToken;
  }
}
let cursorAvailable = false, cursorHotX = 0, cursorHotY = 0, pointerPosition: any;
/** Projects the remote cursor onto whichever surface shows the stream, so it lands on the same spot over WebRTC and on the canvas. */
function renderCursor() {
  const pointer = cursorAvailable && ready ? 'none' : 'default';
  canvas.style.cursor = isRtcActive() ? 'default' : pointer;
  video.style.cursor = isRtcActive() ? pointer : 'default';
  const [r, w, h] = isRtcActive() ? videoRect() : [canvas.getBoundingClientRect(), canvas.width, canvas.height];
  const p = pointerPosition;
  cursor.hidden = !cursorAvailable || !ready || !p || p.pointerType === 'touch' || !(w > 0) || !(h > 0) ||
    p.clientX < r.left || p.clientX >= r.left + r.width || p.clientY < r.top || p.clientY >= r.top + r.height;
  if (cursor.hidden) return;
  const sx = r.width / w, sy = r.height / h;
  cursor.style.width = `${cursor.width * sx}px`;
  cursor.style.height = `${cursor.height * sy}px`;
  cursor.style.left = `${p.clientX - cursorHotX * sx}px`;
  cursor.style.top = `${p.clientY - cursorHotY * sy}px`;
}
function receiveCursor({ generation: gen, width, height, hotX, hotY, pixels }: Extract<Message, { type: 'cursor' }>) {
  if (!gen || gen !== currentGeneration()) throw new Error('Invalid cursor envelope');
  cursorAvailable = width > 0;
  cursorHotX = hotX; cursorHotY = hotY;
  cursor.width = width || 1; cursor.height = height || 1;
  if (cursorAvailable) cursorContext.putImageData(new ImageData(pixels as Uint8ClampedArray<ArrayBuffer>, width, height), 0, 0);
  renderCursor();
}
const stats = ((window as any).nativeStats = {
  received: 0, drawn: 0, superseded: 0, holdMs: 0, bytes: 0, decodeerrors: 0, outstanding: 0, pendingBytes: 0, pendingHighWater: 0,
});
/** Recent host and viewer frame timings, shown in the HUD. */
const latency = new LatencyMeter();
/** Host capture and encode cost, from the lane statistics in /capabilities. */
let hostPipeline: HostPipeline = { captureMs: 0, encodeMs: 0 };
/**
 * 常开的诊断环形缓冲。抖动是事后才被发现的：等用户点"开始记录"，尖峰已经过去了，
 * 所以这里始终保留最近三分钟，出问题再导出。
 */
const traceRing = new TraceRing();
/** 上一轮采样的累计计数器，用来算增量而不是把累计值当瞬时值。 */
let tracePrevious = { lost: 0, nacks: 0, plis: 0, superseded: 0, drawn: 0, bytes: 0, time: 0,
  encodedTotal: 0, encodedAt: 0 };
/** 宿主编码帧率，由 /capabilities 的 encoded 增量算出；采样时填进 trace。 */
let hostFpsMeasured: number | null = null;

/**
 * Records one trace sample from the same numbers the HUD already uses.
 *
 * The counters behind lost/nacks/plis are cumulative for the whole connection, so a sample
 * records the delta since the previous one; storing the running total would make a single
 * spike look like it lasted the entire session.
 */
/**
 * Builds the trace's view of the PeerConnection from the sample the HUD already took.
 *
 * Diagnostics used to call getStats() a second time. Two independent samples of the same
 * connection drift apart: each consumer subtracts its own previous counter and divides by
 * its own elapsed time, so the rates they derive disagree. Reading the same report keeps one
 * clock and one baseline for the whole page.
 */
function traceSnapshot(): Record<string, unknown> {
  const result: Record<string, unknown> = {
    connectionState: pc?.connectionState ?? 'closed',
    transportState: transport.state,
    transportMode,
    transport,
    probe: probeNote || null,
    stale,
    inputOpen: inputOpen(),
  };
  const reports = rtcLastStats?.reports;
  const inbound = rtcLastStats?.inbound;
  if (inbound) {
    for (const field of RTC_STAT_FIELDS) result[field] = inbound[field];
    result.mimeType = reports?.get(inbound.codecId)?.mimeType;
    result.width = Number.isFinite(inbound.frameWidth) ? inbound.frameWidth : null;
    result.height = Number.isFinite(inbound.frameHeight) ? inbound.frameHeight : null;
  }
  reports?.forEach((report: any) => {
    if (report.type === 'candidate-pair' && (report.selected || (report.nominated && report.state === 'succeeded'))) {
      result.currentRoundTripTime = report.currentRoundTripTime;
      result.localCandidateType = reports.get(report.localCandidateId)?.candidateType;
      result.remoteCandidateType = reports.get(report.remoteCandidateId)?.candidateType;
    }
  });
  return result;
}

async function sampleTrace(): Promise<void> {
  const now = performance.now();
  const seconds = tracePrevious.time === 0 ? 0 : Math.max((now - tracePrevious.time) / 1000, 0.001);
  const snapshot = traceSnapshot();
  const number = (key: string): number | null => {
    const value = snapshot[key];
    return typeof value === 'number' && Number.isFinite(value) ? value : null;
  };
  const counter = (key: string): number => {
    const value = snapshot[key];
    return typeof value === 'number' && Number.isFinite(value) ? value : 0;
  };
  const lost = Math.max(0, counter('packetsLost') - tracePrevious.lost);
  const nacks = Math.max(0, counter('nackCount') - tracePrevious.nacks);
  const plis = Math.max(0, counter('pliCount') - tracePrevious.plis);
  const superseded = Math.max(0, stats.superseded - tracePrevious.superseded);
  const frames = Math.max(0, stats.drawn - tracePrevious.drawn);
  const bytes = Math.max(0, stats.bytes - tracePrevious.bytes);
  const local = typeof snapshot.localCandidateType === 'string' ? snapshot.localCandidateType : null;
  const remote = typeof snapshot.remoteCandidateType === 'string' ? snapshot.remoteCandidateType : null;
  const rttMs = number('currentRoundTripTime');
  const report = latency.report();
  const sample: TraceSample = {
    t: Math.round(now),
    wall: new Date().toISOString(),
    transportState: transport.state,
    transportMode,
    peerConnection: pc?.connectionState ?? null,
    fps: seconds > 0 ? Math.round((frames / seconds) * 10) / 10 : 0,
    mbps: seconds > 0 ? Math.round((bytes * 8 / seconds / 1_000_000) * 100) / 100 : 0,
    hostFps: hostFpsMeasured,
    captureMs: hostPipeline.captureMs,
    encodeMs: hostPipeline.encodeMs,
    latencyMs: report && report.frames > 0 ? Math.round(report.median.totalMs * 10) / 10 : null,
    networkMs: report && report.frames > 0 ? Math.round(report.median.networkMs * 10) / 10 : null,
    superseded, lost, nacks, plis,
    jitterMs: number('jitter'),
    width: number('frameWidth'),
    height: number('frameHeight'),
    transport: local || remote ? { local, remote, rttMs } : null,
    stale,
  };
  traceRing.addSample(sample);
  // 只更新本函数负责的字段：整体替换会连 encodedTotal/encodedAt 一起清零，
  // 而那两项由 refreshHostStats 维护，清零后宿主帧率永远停在「还没有基线」。
  tracePrevious.lost = counter('packetsLost');
  tracePrevious.nacks = counter('nackCount');
  tracePrevious.plis = counter('pliCount');
  tracePrevious.superseded = stats.superseded;
  tracePrevious.drawn = stats.drawn;
  tracePrevious.bytes = stats.bytes;
  tracePrevious.time = now;
}

/**
 * Writes the current window to a file and hands it to the operator.
 *
 * Nothing is uploaded: the file is the whole artifact, and whoever hit the button decides
 * where it goes. That keeps a diagnostic tool from quietly becoming a data export.
 */
function exportTrace(): void {
  const text = renderTrace(traceRing, {
    page: location.href.replace(/([?&]key=)[^&]*/, '$1<redacted>'),
    userAgent: navigator.userAgent,
    host: { codec: hostCodec, backend: hostBackend, encoder: activeEncoder, fps: configuredFps },
  });
  const blob = new Blob([text], { type: 'application/x-ndjson' });
  const link = document.createElement('a');
  link.href = URL.createObjectURL(blob);
  link.download = `trace-${new Date().toISOString().replace(/[:.]/g, '-')}.jsonl`;
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 0);
  setStatus(`已导出 ${traceRing.size} 条采样（最近 3 分钟）`);
}

/** Pins a marker on the timeline so the operator can say "it was here" without describing it. */
function markTrace(): void {
  traceRing.addEvent({ t: Math.round(performance.now()), wall: new Date().toISOString(), kind: 'marker' });
  setStatus('已标记此刻，导出时会带上');
}


/**
 * WebRTC latency, derived from the receiver's own counters. A peer connection exposes no
 * capture timestamps, so the host pipeline is taken from /capabilities and the viewer-side
 * segments from inbound-rtp: jitter-buffer delay for transport plus queueing, and total
 * decode time per decoded frame.
 */
let rtcLatency: LatencyReport | null = null;
/**
 * 两条链路各自的阶段。界面与遮罩都由它们派生：一条在跑就不算断线，只有两条都不出图
 * 才提示，且“重连中”与“已断开”是两种不同的事实。
 */
const links = {
  ws: { phase: 'connecting' as LinkPhase, latencyMs: null as number | null },
  rtc: { phase: 'off' as LinkPhase, latencyMs: null as number | null },
};
let lastActive: 'ws' | 'rtc' | null = null;
const linksHost = document.querySelector('#links') as HTMLElement | null;
/**
 * Some failures are terminal for this page: the browser cannot decode the host codec over
 * WebRTC, so retrying only burns attempts and muddies the status. Those mark the link
 * unavailable instead of failed.
 */
function rtcUnavailableReason(reason: string): boolean {
  return /codec is not supported|codec_unsupported|does not offer WebRTC/i.test(reason);
}
/** 换一条链路的阶段并立即反映到界面。 */
function setLinkPhase(kind: 'ws' | 'rtc', phase: LinkPhase): void {
  if (links[kind].phase === phase) return;
  links[kind].phase = phase;
  syncLinks();
}
/**
 * 采样链路延迟。信号格要回答的是“这条连接好不好”，所以取网络段而不是端到端合计：
 * 端到端含主机采集与编码（4K 硬件编码本身就是上百毫秒），把它算进信号格会让一条
 * 很好的链路显示成弱网。
 */
function syncLatency(): void {
  const ws = latency.report();
  links.ws.latencyMs = ws && ws.frames > 0 ? ws.median.networkMs : null;
  links.rtc.latencyMs = rtcLatency ? rtcLatency.median.networkMs : null;
}
/** 重算并渲染状态灯与遮罩；任何链路/延迟变化后调用。 */
function syncLinks(): void {
  syncLatency();
  const view = viewLinks({ ws: { ...links.ws }, rtc: { ...links.rtc } });
  if (linksHost) renderLinks(linksHost, view);
  if (view.active !== lastActive) {
    lastActive = view.active;
  }
  // 只有两条链路都不出图才算画面陈旧；重连态与断开态的文案不同。
  if (view.stale) {
    // 两种"没画面"要能区分，但不能用一句话互相覆盖事实：
    // 正在自动重连时既是"已断开"又是"在重连"，文案要把两件事都说出来；
    // 只有重连彻底停下，才只说断开并提示需要人工介入。
    if (view.badge === 'reconnecting') setStale(true, 'Disconnected · reconnecting', 'Input is paused');
    else setStale(true, 'Disconnected', 'Auto-reconnect stopped');
  } else {
    setStale(false);
  }
}
const rtcLatencyTotals: number[] = [];
let rtcPreviousCounters: { jitterDelay: number; jitterCount: number; decodeTime: number; decoded: number } | null = null;
/** Viewer clock mapped onto the host clock, refreshed with each /capabilities read. */
let clockOffset: ClockSync | null = null;
let reconnectMode: 'automatic' | 'grant-ended' = 'automatic';
let socket: WebSocket, decoder: VideoDecoder, decoderReady: Promise<void> | undefined, retryTimer: any, deadline: any, frameHandle = 0, drawnThisFrame = false, transportBroken = false;
let generation = 0, sequence = 0, lastTimestamp = -1, ready = false, retry = 0, epoch = 0, takeRequested = false;
/**
 * True while the picture on screen is not current. Input stays closed and the surface is
 * grayed out, so nobody acts on a frame the host may already have left behind.
 */
let stale = false;
/** When the last frame reached the screen, used to notice a stream that silently stopped. */
let lastFrameAt = 0;
let backlogSince: number | null = null, lastCatchUp = -Infinity;
/** How far back the smallest arrival-minus-capture offset is searched, in ms. */
const CLOCK_WINDOW_MS = 5000;
/** How far back arrival delays are measured to size the hold, in ms. */
const JITTER_WINDOW_MS = 2000;
/** Share of recent arrivals the hold must cover. */
const JITTER_QUANTILE = 0.95;
/** Longest hold in ms; a longer hold smooths more but delays what the user sees after typing. */
const MAX_HOLD_MS = 100;
/** Milliseconds the hold shrinks per millisecond that passes. */
const HOLD_DECAY = 0.05;
/** Change in the offset, in ms, that restarts the clock. */
const CLOCK_JUMP_MS = 500;
type Sample = { time: number; offset: number; late: number };
let samples: Sample[] = [], lows: Sample[] = [], holdMs = 0;
let lastPresentAt = -1, rafIntervalMs = 0, lastCaptureTimestamp = -1, captureIntervalMs = 0;
const storedMeta = stored('relay.metaCtrl');
let buttons = 0, modifiers = 0, x = 0, y = 0, viewOnly = access === 'watch', capsLock = false,
  /** True when Meta and Control swap on the way to the remote desktop. A stored choice wins; otherwise the target desktop decides. */
  metaAsCtrl = storedMeta === null ? macos() : storedMeta === '1';
/** The desktop the stream controls, from /capabilities. Unknown until the first successful read, which keeps the original behavior. */
let targetOS: TargetOS = 'unknown';
const pending = new Map(), decoded: any[] = [], held = new Set<number>(), latched = new Map<number, Element>();
const clamp = (value: number, low: number, high: number) => Math.max(low, Math.min(high, value));

const setStatus = (message: string) => setText(status, message);

function liveLabel() {
  return viewOnly ? 'Live · view only' : 'Live · you have control';
}
function macos(): boolean {
  const platform = (globalThis as any).navigator?.userAgentData?.platform || (globalThis as any).navigator?.platform || '';
  return platform === 'macOS' || platform === 'MacIntel';
}
function mapKey(code: number): number {
  return mapModifierKey(code, metaAsCtrl);
}

function setModifier(code: number, down: boolean) {
  if (code < 224 || code > 231) return;
  modifiers = down ? modifiers | 1 << (code - 224) : modifiers & ~(1 << (code - 224));
}
function syncCaps(event: KeyboardEvent) {
  if (viewOnly) return;
  const local = event.getModifierState('CapsLock');
  if (local === capsLock) return;
  if (sendInput({ type: 'keyDown', key: keys.CapsLock }) && sendInput({ type: 'keyUp', key: keys.CapsLock })) capsLock = local;
}
function clearLatched() {
  for (const button of latched.values()) button.setAttribute('aria-pressed', 'false');
  latched.clear();
}
function releaseLatched() {
  for (const code of latched.keys()) releaseKey(code);
  clearLatched();
}
/**
 * True when an upstream proxy authenticates the session and injects the engine token
 * itself. The desk agent does exactly that, so the page must neither ask for the token
 * nor keep a copy: one credential (the desk session) owns the whole connection.
 */
let proxied = false;
const authHeaders = () => !proxied && accessToken ? { Authorization: `Bearer ${accessToken}` } : {};
/**
 * Retires the token fields once the engine has answered without one. Either an upstream
 * proxy injects the device token (the desk agent) or the engine simply has none, and in
 * both cases asking a person to paste a token is noise.
 */
function retireTokenUi(): void {
  proxied = true;
  accessToken = '';
  const input = document.querySelector('#access-token') as HTMLInputElement | null;
  const label = document.querySelector('#token-label') as HTMLElement | null;
  if (label) label.hidden = true;
  if (!input) return;
  input.value = '';
  input.hidden = true;
}
type ClipboardSync =
  | { state: 'idle' }
  | { state: 'awaiting-copy'; generation: number; result: Promise<boolean>; resolve: (changed: boolean) => void; timer: ReturnType<typeof setTimeout> }
  | { state: 'pulling'; id: number; manual: boolean }
  | { state: 'remote-pending-local'; remoteText: string | null; blurredSince: boolean };
type PasteState =
  | { state: 'idle' }
  | { state: 'capturing'; id: number; key: number; buttons: number; modifiers: number; synthesizedMod: number | null; revision: number; queue: InputEvent[]; timer: ReturnType<typeof setTimeout> }
  | { state: 'uploading'; id: number; key: number; buttons: number; modifiers: number; synthesizedMod: number | null; queue: InputEvent[] };
type ActivePaste = Exclude<PasteState, { state: 'idle' }>;
type CapturingPaste = Extract<PasteState, { state: 'capturing' }>;
let paste: PasteState = { state: 'idle' }, clipboardAvailable = false;
let focusingSink = false, pasteId = 0;
const MAX_PASTE_INPUT = 256;
const COPY_OBSERVATION_MS = 500;
const PASTE_CAPTURE_MS = 80;
const READ_TEXT_TIMEOUT_MS = 1000;
let clipboard: ClipboardSync = { state: 'idle' };
let lastSyncedText: string | null = null;
let lastHostText: string | null = null;
let clipboardEpoch = 0, clipboardRevision = 0, clipboardPullId = 0;
let hostWriteChain: Promise<void> = Promise.resolve();
let hostWriteToken = 0, completedHostWriteToken = 0;
function settleAwaitingCopy(changed: boolean) {
  if (clipboard.state !== 'awaiting-copy') return;
  clearTimeout(clipboard.timer);
  clipboard.resolve(changed);
  clipboard = { state: 'idle' };
}
function shouldUploadLocalPaste(localText: string): boolean {
  if (!localText) return false;
  switch (clipboard.state) {
    case 'idle':
    case 'awaiting-copy':
      return true;
    case 'pulling':
      return false;
    case 'remote-pending-local':
      return clipboard.blurredSince || (lastHostText !== null && localText !== lastHostText);
  }
}
async function readRemoteClipboard(): Promise<string | null> {
  const response = await fetch('/clipboard', { cache: 'no-store', redirect: 'error', headers: authHeaders(), signal: AbortSignal.timeout(5000) });
  const data = response.ok ? await response.json() : null;
  return typeof data?.text === 'string' ? data.text : null;
}
async function writeRemoteClipboard(local: string): Promise<boolean> {
  const current = clipboardEpoch, previous = clipboard, pullId = clipboardPullId, revision = clipboardRevision;
  const text = local.replace(/\r\n/g, '\n');
  const response = await fetch('/clipboard', { method: 'POST', cache: 'no-store', redirect: 'error', headers: { ...authHeaders(), 'Content-Type': 'text/plain;charset=utf-8' }, body: text, signal: AbortSignal.timeout(5000) });
  if (!response.ok || current !== clipboardEpoch) return false;
  if (pullId === clipboardPullId && revision === clipboardRevision) {
    lastSyncedText = text;
    lastHostText = text;
    if (clipboard === previous && clipboard.state !== 'awaiting-copy') clipboard = { state: 'idle' };
  }
  return true;
}
function writeHostClipboard(text: string): Promise<void> {
  const token = ++hostWriteToken, currentEpoch = clipboardEpoch, pending = clipboard;
  const write = async () => {
    if (currentEpoch !== clipboardEpoch || clipboard !== pending) throw new Error('superseded');
    await navigator.clipboard.writeText(text);
  };
  const result = (token === completedHostWriteToken + 1 ? write() : hostWriteChain.then(write)).finally(() => {
    completedHostWriteToken = token;
  });
  hostWriteChain = result.catch(() => {});
  return result;
}
async function pullRemoteClipboard(manual = false): Promise<void> {
  settleAwaitingCopy(!manual);
  const pullId = ++clipboardPullId, currentEpoch = clipboardEpoch;
  clipboard = { state: 'pulling', id: pullId, manual };
  const isCurrent = () => currentEpoch === clipboardEpoch && clipboard.state === 'pulling' && clipboard.id === pullId;
  let text: string | null = null;
  try {
    text = await readRemoteClipboard();
    if (!isCurrent()) {
      if (manual) throw new Error('superseded');
      return;
    }
    if (!manual && !document.hasFocus()) {
      clipboard = { state: 'remote-pending-local', remoteText: text || null, blurredSince: true };
      return;
    }
    if (text === null) throw new Error('unavailable');
    if (!manual && (text === '' || text === lastSyncedText)) {
      clipboard = { state: 'idle' };
      return;
    }
    await writeHostClipboard(text);
    if (!isCurrent()) {
      if (manual) throw new Error('superseded');
      return;
    }
    lastSyncedText = lastHostText = text;
    clipboard = { state: 'idle' };
  } catch (error) {
    if (isCurrent()) clipboard = { state: 'remote-pending-local', remoteText: text || null, blurredSince: !document.hasFocus() };
    throw error;
  }
}
function remoteClipboardChanged(gen: number) {
  const active = currentGeneration();
  if (!active || gen !== active) return;
  clipboardRevision++;
  settleAwaitingCopy(true);
  if (document.hasFocus() && navigator.clipboard?.writeText) pullRemoteClipboard().catch(() => {});
  else clipboard = { state: 'remote-pending-local', remoteText: null, blurredSince: !document.hasFocus() };
}
function retryPendingRemoteCopy() {
  if (clipboard.state !== 'remote-pending-local' || clipboard.blurredSince || !clipboard.remoteText || !document.hasFocus() || !navigator.clipboard?.writeText) return;
  const pending = clipboard, text = clipboard.remoteText, currentEpoch = clipboardEpoch;
  writeHostClipboard(text).then(() => {
    if (currentEpoch !== clipboardEpoch || clipboard !== pending) return;
    lastSyncedText = lastHostText = text;
    clipboard = { state: 'idle' };
  }, () => {});
}
function expectRemoteCopy() {
  if (clipboard.state === 'awaiting-copy') {
    clearTimeout(clipboard.timer);
    const intent = clipboard, generation = ++intent.generation;
    intent.timer = setTimeout(() => {
      if (clipboard === intent && intent.generation === generation) settleAwaitingCopy(false);
    }, COPY_OBSERVATION_MS);
  } else if (clipboard.state === 'idle') {
    let resolve!: (changed: boolean) => void;
    const result = new Promise<boolean>((done) => { resolve = done; });
    clipboard = { state: 'awaiting-copy', generation: 1, result, resolve, timer: setTimeout(() => settleAwaitingCopy(false), COPY_OBSERVATION_MS) };
  }
}
function focusSink() {
  if (!clipboardSink) return;
  focusingSink = true;
  clipboardSink.value = '';
  clipboardSink.focus?.({ preventScroll: true });
  focusingSink = false;
}
function restoreCanvasFocus(focusCanvas = true) {
  if (!clipboardSink) return;
  clipboardSink.value = '';
  if (!focusCanvas || document.activeElement !== clipboardSink) return;
  focusingSink = true;
  (isRtcActive() ? video : canvas).focus?.({ preventScroll: true });
  focusingSink = false;
}
function finishPaste(current: ActivePaste, replay: boolean) {
  if (paste !== current) return;
  if (current.state === 'capturing') clearTimeout(current.timer);
  restoreCanvasFocus();
  paste = { state: 'idle' };
  if (!inputOpen() || viewOnly) return;
  if (replay) {
    const { key, buttons, modifiers, synthesizedMod } = current;
    const sendKey = (type: 'keyDown' | 'keyUp', code: number, mods = modifiers) => transmit({ type, key: code, buttons, modifiers: mods });
    if (synthesizedMod !== null) sendKey('keyDown', synthesizedMod);
    sendKey('keyDown', key);
    sendKey('keyUp', key);
    if (synthesizedMod !== null) sendKey('keyUp', synthesizedMod, modifiers & ~(1 << (synthesizedMod - 224)));
  }
  for (const record of current.queue) transmit(record);
  if (!replay) setStatus('Could not send the clipboard');
}
function isPasteShortcut(e: KeyboardEvent): boolean {
  return e.code === 'KeyV' && !e.altKey && (e.ctrlKey || e.metaKey);
}
function pasteModifierFor(e: KeyboardEvent): number {
  return mapKey(e.metaKey ? keys.MetaLeft : keys.ControlLeft);
}
function holdBackPaste(e: KeyboardEvent, key: number): boolean {
  if (!inputOpen() || viewOnly || !clipboardAvailable || paste.state !== 'idle' || !isPasteShortcut(e)) return false;
  syncCaps(e);
  const modCode = pasteModifierFor(e);
  const modHeld = held.has(modCode) || held.has(modCode + 4) || latched.has(modCode) || latched.has(modCode + 4);
  const synthesizedMod = modHeld ? null : modCode;
  const pasteModifiers = synthesizedMod === null ? modifiers : modifiers | (1 << (synthesizedMod - 224));
  focusSink();
  const capturing: CapturingPaste = {
    state: 'capturing', id: ++pasteId, key, buttons, modifiers: pasteModifiers, synthesizedMod, revision: clipboardRevision, queue: [],
    timer: setTimeout(() => fallbackCapturePaste(capturing), PASTE_CAPTURE_MS),
  };
  paste = capturing;
  releaseLatched();
  return true;
}
function beginPasteUpload({ id, key, buttons, modifiers, synthesizedMod, queue }: CapturingPaste) {
  return paste = { state: 'uploading', id, key, buttons, modifiers, synthesizedMod, queue };
}
async function fallbackCapturePaste(current: CapturingPaste) {
  if (paste !== current) return;
  restoreCanvasFocus();
  if (typeof navigator.clipboard?.readText !== 'function') {
    commitCapturedPaste(current, '', current.revision);
    return;
  }
  const uploading = beginPasteUpload(current);
  let timer: ReturnType<typeof setTimeout> | undefined, text = '';
  try {
    text = await Promise.race([
      navigator.clipboard.readText(),
      new Promise<string>((resolve) => { timer = setTimeout(() => resolve(''), READ_TEXT_TIMEOUT_MS); }),
    ]);
  } catch {
    text = '';
  } finally {
    clearTimeout(timer);
  }
  commitCapturedPaste(uploading, text || '', current.revision);
}
function commitCapturedPaste(current: ActivePaste, localText: string, revision: number) {
  if (paste !== current) return;
  const uploading = current.state === 'capturing' ? beginPasteUpload(current) : current;
  const intent = clipboard.state === 'awaiting-copy' ? clipboard : null;
  const proceed = () => {
    if (paste !== uploading) return;
    if (revision !== clipboardRevision || !shouldUploadLocalPaste(localText)) {
      finishPaste(uploading, true);
      return;
    }
    writeRemoteClipboard(localText).then((ok) => finishPaste(uploading, ok), () => finishPaste(uploading, false));
  };
  if (intent) intent.result.then((changed) => {
    if (paste !== uploading) return;
    if (changed) finishPaste(uploading, true);
    else proceed();
  });
  else proceed();
}
document.addEventListener('paste', (e) => {
  if (paste.state !== 'capturing') return;
  const current = paste;
  clearTimeout(current.timer);
  e.preventDefault();
  restoreCanvasFocus();
  const text = e.clipboardData?.getData('text/plain') ?? '';
  commitCapturedPaste(current, text, current.revision);
});

/** True while the transport carrying the stream can take input. */
function inputOpen(): boolean {
  if (stale) return false;
  return isRtcActive() ? channel?.readyState === 'open' : ready && socket?.readyState === WebSocket.OPEN;
}
/**
 * Switches between a live and a stale picture.
 *
 * Entering stale releases every key first: a modifier held at the moment the link drops
 * would otherwise stay latched on the host with no way to send the matching key-up.
 */
function setStale(next: boolean, reason?: string, hint?: string) {
  if (stale === next) {
    if (next && reason) {
      const text = document.querySelector('#stale-text');
      if (text) text.textContent = reason;
      const detail = document.querySelector('#stale-hint');
      if (detail && hint) detail.textContent = hint;
    }
    return;
  }
  if (next) release();
  stale = next;
  document.querySelector('#stage')?.classList.toggle('stale', next);
  const overlay = document.querySelector('#stale-overlay') as HTMLElement | null;
  if (overlay) overlay.hidden = !next;
  const text = document.querySelector('#stale-text');
  if (text) text.textContent = reason ?? 'Disconnected';
  const detail = document.querySelector('#stale-hint');
  if (detail) detail.textContent = hint ?? 'Input is paused';
  document.querySelector('#stage')?.setAttribute('aria-busy', String(next));
}
/** Marks the picture current and un-gray it; called from the actual paint path only. */
function markFrameCurrent() {
  lastFrameAt = performance.now();
  if (stale) setStale(false);
}
/** Syncs the overlay with the current state once at boot; the markup ships it hidden. */
function initStaleUi() {
  const overlay = document.querySelector('#stale-overlay') as HTMLElement | null;
  if (overlay) overlay.hidden = !stale;
  document.querySelector('#stage')?.classList.toggle('stale', stale);
}
/**
 * A still desktop produces no frames: the engine only encodes when pixels change, so silence is
 * the normal state of an idle session, not a fault.
 *
 * This used to pause input and gray the stage after two quiet seconds. That turned a healthy idle
 * session into "Stream stopped", and worse, it was self-defeating: input is what causes pixels to
 * change, so pausing it removed the only way to make the picture move again.
 *
 * Dead media is still reported, but by the transport itself (socket close, peer connection
 * failed/closed), which is the layer that actually knows the pipe is gone.
 */
/** Sends one input record, with its button and modifier masks set, on the transport carrying the stream. */
function transmit(record: InputEvent) {
  if (isRtcActive()) channel!.send(encodeInputRecord(record) as Uint8Array<ArrayBuffer>);
  else socket.send(encodeInput(record, generation, 0));
}
function sendInput(event: InputEvent): boolean {
  if (!inputOpen() || (viewOnly && event.type !== 'releaseAll')) return false;
  const record: InputEvent = { ...event, buttons, modifiers };
  if (paste.state === 'idle') transmit(record);
  else if (paste.queue.length < MAX_PASTE_INPUT) paste.queue.push(record);
  else { release(); setStatus('Paste cancelled · too much input queued'); return false; }
  return true;
}
function holdKey(code: number): boolean {
  setModifier(code, true);
  if (sendInput({ type: 'keyDown', key: code })) return true;
  setModifier(code, false);
  return false;
}
function releaseKey(code: number) {
  setModifier(code, false);
  sendInput({ type: 'keyUp', key: code });
}
function dropLatch(code: number): boolean {
  const button = latched.get(code);
  if (!button) return false;
  latched.delete(code);
  button.setAttribute('aria-pressed', 'false');
  releaseKey(code);
  return true;
}
function release() {
  if (paste.state === 'capturing') clearTimeout(paste.timer);
  restoreCanvasFocus(false);
  clipboardEpoch++;
  lastSyncedText = null;
  settleAwaitingCopy(false);
  if (clipboard.state === 'pulling') clipboard = { state: 'remote-pending-local', remoteText: null, blurredSince: true };
  else if (clipboard.state === 'remote-pending-local') clipboard = { ...clipboard, blurredSince: true };
  paste = { state: 'idle' };
  buttons = modifiers = 0;
  if (ready) sendInput({ type: 'releaseAll' });
  held.clear();
  clearLatched();
}
function reset() {
  release();
  ready = false;
  cursorAvailable = false;
  cursor.width = cursor.height = 1;
  renderCursor();
  clearTimeout(deadline);
  cancelAnimationFrame(frameHandle);
  frameHandle = 0;
  drawnThisFrame = false;
  backlogSince = null;
  lastCatchUp = -Infinity;
  samples = []; lows = []; holdMs = stats.holdMs = 0;
  latency.reset();
  clockOffset = null;
  lastPresentAt = -1; rafIntervalMs = 0;
  lastCaptureTimestamp = -1; captureIntervalMs = 0;
  pending.clear();
  for (const item of decoded) item.frame.close();
  decoded.length = 0;
  stats.outstanding = 0;
  stats.pendingBytes = 0;
  generation = 0;
  capsLock = false;
  sequence = 0;
  lastTimestamp = -1;
  if (decoder && decoder.state !== 'closed') decoder.close();
  decoder = undefined as any;
  decoderReady = undefined;
}
function fail(message: string) {
  stats.decodeerrors++;
  setStale(true, message);
  setStatus(message);
  const old = socket;
  reset();
  if (old && old.readyState < WebSocket.CLOSING) old.close();
}
/**
 * Arms the decode deadline for the oldest pending frame while video is active. While video is suspended or resuming it
 * leaves the deadline alone, so a stale frame can neither end the stream nor cancel the resume watchdog.
 */
function watchPending(current: number) {
  if (audio.video.state !== 'active') return;
  clearTimeout(deadline);
  const oldest = pending.values().next().value as any;
  if (oldest) {
    deadline = setTimeout(() => {
      if (current === epoch && audio.video.state === 'active') fail('Decoder timed out; reconnecting');
    }, Math.max(0, oldest.arrived + 5000 - performance.now()));
  }
}
/**
 * Returns the smallest recent arrival-minus-capture offset, the base the frame is timed against, and sets the hold
 * to a high percentile of how much later frames arrive, capped at MAX_HOLD_MS. An offset jump above CLOCK_JUMP_MS
 * (idle desktop or a long outage) restarts the clock and the hold.
 */
function observeArrival(timestamp: number, arrivedMs: number): number {
  const offset = arrivedMs - timestamp / 1000, last = samples.at(-1);
  if (last && Math.abs(offset - last.offset) > CLOCK_JUMP_MS) { samples = []; lows = []; holdMs = 0; }
  if (timestamp > 0 && lastCaptureTimestamp > 0) {
    const captureDt = (timestamp - lastCaptureTimestamp) / 1000;
    if (captureDt > 0.5 && captureDt <= 100) {
      captureIntervalMs = captureIntervalMs ? captureIntervalMs * 0.8 + captureDt * 0.2 : captureDt;
    }
  }
  if (timestamp > 0) lastCaptureTimestamp = timestamp;
  const previous = samples.at(-1)?.time ?? arrivedMs, sample = { time: arrivedMs, offset, late: 0 };
  samples.push(sample);
  while (lows.length && lows[lows.length - 1].offset >= offset) lows.pop();
  lows.push(sample);
  while (samples[0].time < arrivedMs - CLOCK_WINDOW_MS) {
    if (lows[0] === samples[0]) lows.shift();
    samples.shift();
  }
  const base = lows[0].offset, recent: number[] = [];
  sample.late = offset - base;
  for (let i = samples.length - 1; i >= 0 && samples[i].time >= arrivedMs - JITTER_WINDOW_MS; i--) recent.push(samples[i].late);
  recent.sort((a, b) => a - b);
  const target = Math.min(MAX_HOLD_MS, recent[Math.floor(JITTER_QUANTILE * (recent.length - 1))]);
  holdMs = target >= holdMs ? target : Math.max(target, holdMs - (arrivedMs - previous) * HOLD_DECAY);
  stats.holdMs = holdMs;
  return base;
}
/** A frame is due once its capture time on the clock it arrived under, plus the current hold, has passed; 1e-6 ms absorbs float rounding. */
function isDue(item: any, now: number): boolean {
  return item.timestamp / 1000 + item.base + holdMs <= now + 1e-6;
}
function dueCount(now: number): number {
  let count = 0;
  while (count < decoded.length && isDue(decoded[count], now)) count++;
  return count;
}
function schedulePresent() {
  if (!frameHandle) frameHandle = requestAnimationFrame(present);
}
function ackFrame(item: any): boolean {
  try {
    if (socket?.readyState !== WebSocket.OPEN) throw new Error('Connection closed before ACK');
    socket.send(encodeAck(item.gen, item.seq, performance.now() - item.arrived));
    return true;
  } catch (error: any) {
    fail(`ACK failed: ${error.message}`);
    return false;
  }
}
function retireDecoded() {
  if (transportBroken || socket?.readyState !== WebSocket.OPEN) return;
  for (const item of decoded) if (!ackFrame(item)) break;
}
function draw(item: any): boolean {
  try {
    if (item.gen !== generation) throw new Error('Stale decoded frame');
    ctx.drawImage(item.frame, 0, 0, canvas.width, canvas.height);
    latency.painted(item.timestamp, performance.now(), hostPipeline, clockOffset);
  } catch (error: any) {
    item.frame.close();
    fail(`Draw failed: ${error.message}`);
    return false;
  }
  item.frame.close();
  stats.drawn++;
  markFrameCurrent();
  const wasReady = ready;
  ready = true;
  // 第一帧真正落屏，WS 链路才算在出图。
  setLinkPhase('ws', 'live');
  if (!wasReady) renderCursor();
  retry = 0;
  setStatus(liveLabel());
  drawnThisFrame = true;
  return ackFrame(item);
}
type Phase = 'idle' | 'backlog' | 'catchUp' | 'overrun';
/**
 * Decides what the presenter does this refresh: nothing, wait out a backlog, drop one frame, or drop down to two.
 * `draws` is 1 when this refresh will draw a frame, so a queue of three that the draw brings to two is idle.
 */
function presenterPhase(due: number, draws: number, backlogMs: number, sinceCatchUpMs: number, headOverstayMs: number): Phase {
  if (due <= 2) return 'idle';
  if (due > 12 || headOverstayMs > 200) return 'overrun';
  if (due - draws <= 2) return 'idle';
  return backlogMs < 500 || sinceCatchUpMs < 250 ? 'backlog' : 'catchUp';
}
function trimDecoded(now: number, draws = 0): boolean {
  let due = dueCount(now);
  const phase = presenterPhase(
    due, draws, now - (backlogSince ?? now), now - lastCatchUp, decoded.length ? now - decoded[0].arrived - holdMs : 0,
  );
  if (phase === 'idle') {
    backlogSince = null;
    return true;
  }
  backlogSince ??= now;
  if (phase === 'backlog') return true;
  do {
    const dropped = decoded.shift();
    dropped.frame.close();
    stats.superseded++;
    due--;
    if (!ackFrame(dropped)) return false;
  } while (phase === 'overrun' && due > 2);
  if (due <= 2) backlogSince = null;
  if (phase === 'catchUp') lastCatchUp = now;
  return true;
}
function presentDecoded(item: any): boolean {
  const now = performance.now(), immediate = !decoded.length && !drawnThisFrame && !oversampled();
  decoded.push(item);
  if (!trimDecoded(now)) return false;
  if (immediate && isDue(decoded[0], now) && !draw(decoded.shift())) return false;
  schedulePresent();
  return true;
}
/** True when stream capture cadence exceeds the browser's measured display refresh rate. */
function oversampled(): boolean {
  return rafIntervalMs > 0 && captureIntervalMs > 0 && captureIntervalMs < rafIntervalMs * 0.85;
}
function present() {
  frameHandle = 0;
  drawnThisFrame = false;
  const now = performance.now();
  if (lastPresentAt >= 0) {
    const rafDt = now - lastPresentAt;
    if (rafDt >= 3 && rafDt <= 50) {
      rafIntervalMs = rafIntervalMs ? rafIntervalMs * 0.8 + rafDt * 0.2 : rafDt;
    }
  }
  lastPresentAt = now;
  if (oversampled()) {
    let due = dueCount(now);
    while (due > 1) {
      const dropped = decoded.shift();
      dropped.frame.close();
      stats.superseded++;
      due--;
      if (!ackFrame(dropped)) return;
    }
    backlogSince = null;
  } else if (!trimDecoded(now, 1)) return;
  let drew = false;
  if (decoded.length && isDue(decoded[0], now)) {
    if (!draw(decoded.shift())) return;
    drew = true;
  }
  if (drew || decoded.length) schedulePresent();
}
/** Fields `__relayRtcStats` copies from the inbound-rtp video report. */
const RTC_STAT_FIELDS = ['framesDecoded', 'framesDropped', 'framesReceived', 'packetsLost', 'nackCount', 'pliCount', 'jitter', 'totalDecodeTime',
  'frameWidth', 'frameHeight', 'framesPerSecond', 'jitterBufferDelay', 'jitterBufferEmittedCount'];
/** How long a live WebRTC link may stay disconnected before the viewer gives up on it, in ms. */
const RTC_GRACE_MS = 4000;
let pc: RTCPeerConnection | undefined, channel: RTCDataChannel | undefined, eventsChannel: RTCDataChannel | undefined,
  rtcSession: string | undefined, rtcGraceTimer: any;
/** Inbound bytes and decoded frames at the last HUD sample, and the peer connection a sample is in flight for. */
let rtcReceived: number | undefined, rtcDecoded: number | undefined, rtcSamplingPeer: RTCPeerConnection | undefined, videoFrameHandle = 0, rtcWidth = 0, rtcHeight = 0;
/** What the engine reports about WebRTC: whether it is available, and the STUN and TURN servers it wants used. */
type RtcConfig = { enabled: boolean; iceServers?: RTCIceServer[] };
/** desk-rtc, the Go bridge the agent exposes at /__rtc. It stands in when the engine was built without WebRTC. */
type RtcBridge = { base: string; codec: string };
let rtcBridge: RtcBridge | null = null;
let rtcLastStats: { inbound: any | null; reports: RTCStatsReport | null; at: number } | null = null;
let bridgeProbe: Promise<RtcConfig | null> | undefined;
/** Video codec the engine's first lane encodes, so the bridge packets what the engine actually sends. */
let hostCodec = 'h264';
/** Codecs the host reported it can hardware-encode; kept for diagnostics. */
let hostAdvertisedCodecs: string[] = [];
/** What the bridge can offer a remote peer: a routable address or a TURN relay. */
let bridgeReach: { hasPublicAddress: boolean; hasTurn: boolean; hasStun: boolean } | null = null;
/** True when desk serves this page: it owns the device credential, so the page must not ask for one. */
let deskManaged = false;
/** Desktop the engine drives, reported by /capabilities: macos, windows, x11 or wayland. */
let hostBackend = '';
/** Diagnosis of the last failed WebRTC probe, so a timeout can name its own cause. */
let lastProbe: Record<string, unknown> | null = null;
let retryProbeTimer: ReturnType<typeof setTimeout> | undefined;
/** How long the background WebRTC upgrade may take before the viewer keeps the WebSocket stream, in ms. */
const RTC_PROBE_TIMEOUT_MS = 8000;
/** How often a frame is acknowledged on an events channel that cannot wait for a presented video frame, in ms. */
const RTC_ACK_INTERVAL_MS = 16;
/** The latest frame the engine reported on an RTC events channel, waiting for an acknowledgement. */
type FrameMark = { generation: number; sequence: number; arrived: number };
/** One WebRTC events channel: the frame marks, cursor images, and clipboard notices the engine pushes beside the media. */
type RtcEvents = {
  channel: RTCDataChannel; live: boolean; generation: number; cursor?: Extract<Message, { type: 'cursor' }>;
  clipboard: boolean; mark?: FrameMark; scheduled: boolean; audioState?: Extract<Message, { type: 'audioState' }>;
};
/** A background WebRTC attempt that runs beside the WebSocket stream until its video is ready to take over. */
type RtcProbeSession = {
  pc?: RTCPeerConnection; input?: RTCDataChannel; events?: RtcEvents; audioTransceiver?: RTCRtpTransceiver; session?: string; timer: any;
  connected: boolean; presenting: boolean; attached: boolean; done: boolean;
};
let liveEvents: RtcEvents | undefined, probe: RtcProbeSession | undefined;
/** Set once the page tried the background upgrade, so a flaky engine is not probed again on every reconnect. */
let probeAttempted = false;
/** True once the engine's capabilities say it serves WebRTC. */
let rtcOffered = false;
/** Set once WebRTC handed the stream to WebSocket, so later reconnects never try WebRTC again. */
let fellBackToWs = false;
let fellBackToReason = '';
/** Why the last background upgrade ended, for the transport snapshot. */
let probeNote = '';

/** True while the browser draws and sends input over WebRTC rather than the WebSocket stream. */
function isRtcActive(): boolean {
  return transport.state === 'rtc-connecting' || transport.state === 'rtc-live';
}
/** The stream generation in use, which belongs to the RTC session once WebRTC carries the stream and to the WebSocket stream before that. */
function currentGeneration(): number {
  if (isRtcActive() && liveEvents) return liveEvents.generation || (audio.link === 'rtc' ? audio.host?.generation ?? 0 : 0);
  return generation || (audio.link === 'ws' ? audio.host?.generation ?? 0 : 0);
}
/** Reads the engine's WebRTC settings, or null when it does not serve them. */
async function rtcConfig(): Promise<RtcConfig | null> {
  const response = await fetch('/rtc/config', {
    cache: 'no-store', redirect: 'error', headers: authHeaders(), signal: AbortSignal.timeout(5000),
  });
  if (response.ok) {
    const config = (await response.json()) as RtcConfig;
    if (config?.enabled) return config;
  }
  return bridgeConfig();
}
/** MIME the viewer's WebRTC stack decodes, lowercased, or null when it reports nothing. */
function decodableMimes(): Set<string> | null {
  try {
    const capabilities = RTCRtpReceiver.getCapabilities?.('video');
    if (!capabilities?.codecs?.length) return null;
    return new Set(capabilities.codecs.map((codec) => codec.mimeType.toLowerCase()));
  } catch {
    return null;
  }
}

/** Asks the bridge which codecs the host can hardware-encode. */
async function hostCodecs(): Promise<string[]> {
  try {
    const response = await fetch('/__rtc/codecs', {
      cache: 'no-store', redirect: 'error', signal: AbortSignal.timeout(2000),
    });
    if (!response.ok) return [];
    const body = await response.json().catch(() => null);
    return Array.isArray(body?.codecs) ? body.codecs.filter((codec: unknown): codec is string => typeof codec === 'string') : [];
  } catch {
    return [];
  }
}

/**
 * Probes the desk bridge once. The engine build used by the desk service has no WebRTC
 * compiled in, so the agent's bridge is the only peer connection that can be offered.
 */
function bridgeConfig(): Promise<RtcConfig | null> {
  if (!bridgeProbe) {
    bridgeProbe = (async () => {
      try {
        const health = await fetch('/__rtc/healthz', {
          cache: 'no-store', redirect: 'error', signal: AbortSignal.timeout(2000),
        });
        if (health.ok) {
          // Only desk answers on /__rtc, which also means desk owns the device credential.
          deskManaged = true;
          retireTokenUi();
          const advertised = await hostCodecs();
          hostAdvertisedCodecs = advertised;
          hostCodec = pickCodec(advertised.length ? advertised : ['h264'], decodableMimes());
          rtcBridge = { base: '/__rtc', codec: hostCodec };
          const reach = await health.json().catch(() => null);
          bridgeReach = {
            hasPublicAddress: reach?.hasPublicAddress === true,
            hasTurn: reach?.hasTurn === true,
            hasStun: reach?.hasStun === true,
          };
        }
      } catch { /* no bridge: keep the WebSocket stream */ }
      if (!rtcBridge) return null;
      try {
        const ice = await fetch(`${rtcBridge.base}/ice`, {
          cache: 'no-store', redirect: 'error', signal: AbortSignal.timeout(3000),
        });
        const body = ice.ok ? await ice.json() : null;
        return { enabled: true, iceServers: Array.isArray(body?.iceServers) ? body.iceServers : [] };
      } catch {
        return { enabled: true };
      }
    })();
  }
  return bridgeProbe;
}
/** Reads the 20-byte frame metadata the engine sends on the events channel, which carries no frame payload. */
function parseFrameMark(data: ArrayBuffer): { generation: number; sequence: number } | null {
  if (data.byteLength !== HEADER_SIZE) return null;
  const view = new DataView(data);
  const generation = view.getUint32(8), sequence = view.getUint32(12);
  if (view.getUint32(0) !== MAGIC || view.getUint8(4) !== VERSION || view.getUint8(5) !== MESSAGE_TYPES.frame ||
      view.getUint32(16) !== 0 || !generation || !sequence) return null;
  return { generation, sequence };
}
/** Sends the pending frame acknowledgement on its events channel, with how long the viewer held the frame. */
function flushRtcAck(events: RtcEvents) {
  const mark = events.mark;
  if (!mark || events.channel.readyState !== 'open') return;
  try {
    events.channel.send(encodeAck(mark.generation, mark.sequence, performance.now() - mark.arrived) as Uint8Array<ArrayBuffer>);
  } catch (error) {}
}
/** Schedules one acknowledgement per presented frame, or one every RTC_ACK_INTERVAL_MS while the video cannot report presented frames. */
function scheduleRtcAck(events: RtcEvents) {
  if (events.scheduled) return;
  events.scheduled = true;
  if (events.live && !video.hidden && typeof (video as any).requestVideoFrameCallback === 'function') {
    (video as any).requestVideoFrameCallback(() => { events.scheduled = false; flushRtcAck(events); });
    return;
  }
  setTimeout(() => { events.scheduled = false; flushRtcAck(events); }, RTC_ACK_INTERVAL_MS);
}
/** Reads one message from an events channel, holding cursor and clipboard notices back until the session carries the stream. */
function receiveEvents(events: RtcEvents, data: ArrayBuffer) {
  const mark = parseFrameMark(data);
  if (mark) {
    events.generation = mark.generation;
    events.mark = { ...mark, arrived: performance.now() };
    scheduleRtcAck(events);
    if (events.live && audio.video.state === 'resuming') {
      dispatchAudio({ type: 'video-resumed' });
      setStatus(`${liveLabel()} · WebRTC`);
    }
    return;
  }
  let message: Message;
  try { message = parseMessage(data); } catch (error) { return; }
  if (message.type === 'audioState') {
    if (!events.generation) events.generation = message.generation;
    if (events.live) receiveAudioMessage(message, 'rtc');
    else events.audioState = message;
    return;
  }
  if (message.type === 'cursor') {
    if (!events.live) { events.cursor = message; return; }
    try { receiveCursor(message); } catch (error) {}
    return;
  }
  if (message.type !== 'clipboard') return;
  if (!events.live) { events.clipboard = true; return; }
  remoteClipboardChanged(message.generation);
}
/**
 * Builds a receive-only video peer connection with the engine's ICE servers and its channels for input and events. When the
 * viewer takes audio it also negotiates one Opus transceiver up front, `sendrecv` while controlling and `recvonly` when view
 * only, so the microphone later switches with `replaceTrack` and never renegotiates.
 */
/**
 * Ranks a receiver codec for the offer.
 *
 * The host encoder decides what the bridge can send, so that codec must be offered first:
 * preferring H.264 against an HEVC lane negotiates a codec nobody transmits and the peer
 * connects while decoding nothing.
 */
function rankCodec(codec: RTCRtpCodec, host: string): number {
  const mime = codec.mimeType.toLowerCase();
  const wanted = host === 'hevc' || host === 'h265' ? 'video/h265' : host === 'av1' ? 'video/av1' : 'video/h264';
  if (mime === wanted) {
    // Among H.264 profiles the baseline one is the safest default.
    return /profile-level-id=42e01f/i.test(codec.sdpFmtpLine ?? '') || wanted !== 'video/h264' ? 0 : 1;
  }
  if (mime === 'video/h264' && /packetization-mode=1/.test(codec.sdpFmtpLine ?? '')) return 2;
  return 3;
}
function createPeer(config: RtcConfig, live: boolean): { peer: RTCPeerConnection; input: RTCDataChannel; events: RtcEvents; audioTransceiver?: RTCRtpTransceiver } {
  const peer = new RTCPeerConnection({ iceServers: config.iceServers ?? [] });
  const transceiver = peer.addTransceiver('video', { direction: 'recvonly' });
  const codecs = RTCRtpReceiver.getCapabilities?.('video')?.codecs;
  if (codecs && transceiver.setCodecPreferences) {
    transceiver.setCodecPreferences([...codecs].sort((a, b) => rankCodec(a, hostCodec) - rankCodec(b, hostCodec)));
  }
  const receiver = transceiver.receiver as RTCRtpReceiver & { jitterBufferTarget?: number | null; playoutDelayHint?: number };
  if ('jitterBufferTarget' in receiver) receiver.jitterBufferTarget = 0;
  if ('playoutDelayHint' in receiver) receiver.playoutDelayHint = 0;
  const input = peer.createDataChannel('input', { ordered: true });
  input.binaryType = 'arraybuffer';
  const events: RtcEvents = { channel: peer.createDataChannel('events', { ordered: true }), live, generation: 0, clipboard: false, scheduled: false };
  events.channel.binaryType = 'arraybuffer';
  events.channel.onmessage = (e: MessageEvent) => { if (e.data instanceof ArrayBuffer) receiveEvents(events, e.data); };
  const audioTransceiver = streamAudio() ? peer.addTransceiver('audio', { direction: viewOnly ? 'recvonly' : 'sendrecv' }) : undefined;
  return { peer, input, events, audioTransceiver };
}
/** Asks for stereo Opus without in-band FEC on every Opus payload type in an offer, adding the fmtp line where one is missing. */
function opusOffer(sdp: string): string {
  const types = new Set([...sdp.matchAll(/^a=rtpmap:(\d+) opus\/48000\/2\r?$/gim)].map((match) => match[1]));
  if (!types.size) return sdp;
  const tuned = new Set<string>();
  const lines = sdp.split('\r\n').map((line) => {
    const fmtp = /^a=fmtp:(\d+) (.*)$/.exec(line);
    if (!fmtp || !types.has(fmtp[1])) return line;
    tuned.add(fmtp[1]);
    const params = fmtp[2].split(';').map((param) => param.trim()).filter((param) => param && !/^(useinbandfec|stereo)=/i.test(param));
    return `a=fmtp:${fmtp[1]} ${[...params, 'stereo=1'].join(';')}`;
  });
  return lines.flatMap((line) => {
    const rtpmap = /^a=rtpmap:(\d+) opus\/48000\/2$/i.exec(line);
    return rtpmap && !tuned.has(rtpmap[1]) ? [line, `a=fmtp:${rtpmap[1]} stereo=1`] : [line];
  }).join('\r\n');
}
/** base64url without padding. */
function base64UrlBytes(bytes: Uint8Array): string {
  let binary = '';
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

/**
 * Packs an SDP for a query string. A browser offer is about 8 KB, and base64 alone pushes the
 * URL past the request-line limit that front proxies enforce, so it is deflated first; the
 * bridge reads the same raw-deflate stream. Without CompressionStream the plain form is kept.
 */
async function packedOffer(sdp: string): Promise<{ query: string; values: string }> {
  const bytes = new TextEncoder().encode(sdp);
  if (typeof CompressionStream === 'undefined') return { query: 'sdp', values: base64UrlBytes(bytes) };
  const stream = new Blob([bytes as BlobPart]).stream().pipeThrough(new CompressionStream('deflate-raw'));
  const packed = new Uint8Array(await new Response(stream).arrayBuffer());
  return { query: 'enc=deflate&sdp', values: base64UrlBytes(packed) };
}

/** Exchanges one non-trickle offer for the engine's answer and returns the URL of the session it created. */
async function negotiate(peer: RTCPeerConnection): Promise<string> {
  const offer = await peer.createOffer();
  await peer.setLocalDescription({ type: offer.type, sdp: opusOffer(offer.sdp ?? '') });
  await new Promise<void>((done) => {
    if (peer.iceGatheringState === 'complete') { done(); return; }
    const timer = setTimeout(done, 2000);
    peer.addEventListener('icegatheringstatechange', () => {
      if (peer.iceGatheringState !== 'complete') return;
      clearTimeout(timer);
      done();
    });
  });
  // The desk bridge answers /offer and packetizes the engine's lane codec; the engine answers /rtc.
  const base = rtcBridge ? `${rtcBridge.base}/offer?codec=${rtcBridge.codec}` : viewOnly ? '/rtc?view=1' : '/rtc';
  // A remote viewer reaches the desk bridge through the relay's HTTP tunnel, which drops
  // request bodies, so the offer rides in the query string there and as a body otherwise.
  const endpoint = rtcBridge
    ? await packedOffer(peer.localDescription!.sdp).then((packed) => `${base}&${packed.query}=${packed.values}`)
    : base;
  const answer = await fetch(endpoint, {
    method: rtcBridge ? 'GET' : 'POST', cache: 'no-store', redirect: 'error',
    body: rtcBridge ? undefined : peer.localDescription!.sdp,
    headers: rtcBridge ? authHeaders() : { 'content-type': 'application/sdp', ...authHeaders() },
    signal: AbortSignal.timeout(10000),
  });
  if (!answer.ok) {
    // The bridge explains itself in the body (http.Error writes plain text, the engine may
    // write JSON). Reporting only the status code turns "why" into a dead end.
    const detail = (await answer.text().catch(() => '')).trim();
    let message = '';
    try {
      message = (JSON.parse(detail) as { error?: string })?.error ?? '';
    } catch {
      message = detail;
    }
    throw new Error(message ? `HTTP ${answer.status}: ${message.slice(0, 300)}` : `HTTP ${answer.status}`);
  }
  // The engine names the session in Location; the desk bridge names it in X-Desk-RTC-Session.
  // Reading only Location left the bridge path pointing at a literal "/session", so claim,
  // release and delete all missed the real session.
  const locationHeader = answer.headers.get('location');
  const bridgeSession = answer.headers.get('x-desk-rtc-session');
  const session = locationHeader
    ? new URL(locationHeader, location.href).href
    : rtcBridge
      ? (bridgeSession ? `${rtcBridge.base}/sessions/${bridgeSession}` : `${rtcBridge.base}/session`)
      : '/rtc/session';
  try {
    await peer.setRemoteDescription({ type: 'answer', sdp: await answer.text() });
  } catch (error) {
    void deleteRtc(session);
    throw error;
  }
  return session;
}
/** Watches the active peer connection, keeping the transport state honest and ending the session when it drops. */
function bindRtcSession(peer: RTCPeerConnection, fallback: boolean, owner: number) {
  peer.onconnectionstatechange = () => {
    if (owner !== epoch || pc !== peer) return;
    const state = peer.connectionState;
    if (state === 'connected') {
      clearTimeout(rtcGraceTimer);
      transport = { state: 'rtc-live', fallback };
      setLinkPhase('rtc', 'live');
      return;
    }
    if (state === 'failed') { failRtc(`connection ${state}`, fallback); return; }
    if (state !== 'disconnected') return;
    if (!ready) { failRtc(`connection ${state}`, fallback); return; }
    clearTimeout(rtcGraceTimer);
    rtcGraceTimer = setTimeout(() => {
      if (owner === epoch && pc === peer && peer.connectionState !== 'connected') failRtc(`connection ${peer.connectionState}`, fallback);
    }, RTC_GRACE_MS);
  };
}
/** Returns the displayed video content box inside its letterbox, with the stream width and height. */
function videoRect(): [{ left: number; top: number; width: number; height: number }, number, number] {
  const box = video.getBoundingClientRect(), w = video.videoWidth, h = video.videoHeight;
  const scale = w && h ? Math.min(box.width / w, box.height / h) : 0;
  return [{ left: box.left + (box.width - w * scale) / 2, top: box.top + (box.height - h * scale) / 2, width: w * scale, height: h * scale }, w, h];
}
/** True when the browser reports presented video frames, which is the drawn FPS the HUD shows over WebRTC. */
function presentsFrames(): boolean {
  return typeof (video as any).requestVideoFrameCallback === 'function';
}
/** Counts one presented video frame per composite and re-arms until WebRTC stops carrying the stream. */
function countPresentedFrames() {
  if (videoFrameHandle || video.hidden || !isRtcActive() || !presentsFrames()) return;
  videoFrameHandle = (video as any).requestVideoFrameCallback(() => {
    videoFrameHandle = 0;
    if (video.hidden || !isRtcActive()) return;
    stats.drawn++;
    markFrameCurrent();
    countPresentedFrames();
  });
}
/** Cancels the presented-frame counter when the peer connection goes away. */
function stopPresentedFrames() {
  if (videoFrameHandle) (video as any).cancelVideoFrameCallback?.(videoFrameHandle);
  videoFrameHandle = 0;
}
/** Adds the bytes and frames the peer connection received since the last sample to the HUD counters. */
async function sampleRtc() {
  const peer = pc;
  if (!peer || rtcSamplingPeer === peer) return;
  rtcSamplingPeer = peer;
  try {
    const reports = await peer.getStats();
    if (pc !== peer) return;
    let received: number | undefined, decoded: number | undefined, inbound: any;
    reports.forEach((report: any) => {
      if (report.type !== 'inbound-rtp' || (report.kind ?? report.mediaType) !== 'video' || report.isRemote) return;
      if (Number.isFinite(report.bytesReceived)) received = report.bytesReceived;
      if (Number.isFinite(report.framesDecoded)) decoded = report.framesDecoded;
      if (report.frameWidth > 0 && report.frameHeight > 0) { rtcWidth = report.frameWidth; rtcHeight = report.frameHeight; }
      inbound = report;
    });
    if (inbound) sampleRtcLatency(inbound);
    // 诊断只读这一份结果，不再自己调用 getStats()：对同一个 PeerConnection 采样两次会让
    // 帧数/字节的增量与时间窗错配，两个消费者会各自算出互相矛盾的速率。
    rtcLastStats = { inbound: inbound ?? null, reports, at: performance.now() };
    if (received !== undefined) {
      if (rtcReceived !== undefined && received >= rtcReceived) stats.bytes += received - rtcReceived;
      rtcReceived = received;
    }
    if (!presentsFrames() && !video.paused && decoded !== undefined) {
      if (rtcDecoded !== undefined && decoded >= rtcDecoded) stats.drawn += decoded - rtcDecoded;
      rtcDecoded = decoded;
    }
  } catch (error) {
  } finally {
    if (rtcSamplingPeer === peer) rtcSamplingPeer = undefined;
  }
}
/** Turns one inbound-rtp report into a latency sample; counters are deltas since the last call. */
function sampleRtcLatency(inbound: any): void {
  const jitterDelay = Number(inbound.jitterBufferDelay);
  const jitterCount = Number(inbound.jitterBufferEmittedCount);
  const decodeTime = Number(inbound.totalDecodeTime);
  const decoded = Number(inbound.framesDecoded);
  if (![jitterDelay, jitterCount, decodeTime, decoded].every(Number.isFinite) || decoded < 1) return;

  const previous = rtcPreviousCounters;
  // Counters reset when the peer renegotiates; take the first sample after that as a baseline.
  if (!previous || jitterCount < previous.jitterCount || decoded < previous.decoded) {
    rtcPreviousCounters = { jitterDelay, jitterCount, decodeTime, decoded };
    return;
  }
  const frames = decoded - previous.decoded;
  const emitted = jitterCount - previous.jitterCount;
  rtcPreviousCounters = { jitterDelay, jitterCount, decodeTime, decoded };
  if (frames < 1 || emitted < 1) return;

  const networkMs = (jitterDelay - previous.jitterDelay) / emitted * 1000;
  const decodeMs = (decodeTime - previous.decodeTime) / frames * 1000;
  if (!Number.isFinite(networkMs) || !Number.isFinite(decodeMs) || networkMs < 0 || decodeMs < 0) return;

  const latest: FrameLatency = {
    captureMs: hostPipeline.captureMs,
    encodeMs: hostPipeline.encodeMs,
    networkMs,
    decodeMs,
    // The browser hands a decoded frame to the compositor immediately; that hop is not
    // measurable from script and is smaller than one display refresh.
    paintMs: 0,
    totalMs: hostPipeline.captureMs + hostPipeline.encodeMs + networkMs + decodeMs,
  };
  rtcLatencyTotals.push(latest.totalMs);
  if (rtcLatencyTotals.length > 12) rtcLatencyTotals.shift();
  const sorted = [...rtcLatencyTotals].sort((left, right) => left - right);
  const middle = sorted.length >> 1;
  const medianTotal = sorted.length % 2 ? sorted[middle] : (sorted[middle - 1] + sorted[middle]) / 2;
  rtcLatency = { frames: rtcLatencyTotals.length, latest, median: { ...latest, totalMs: medianTotal } };
}

/** Ends the session on the engine so it stops encoding for a peer connection the viewer has dropped. */
function deleteRtc(session: string): Promise<void> {
  return fetch(session, { method: 'DELETE', cache: 'no-store', redirect: 'error', keepalive: true, headers: authHeaders() }).then(() => {}, () => {});
}
/** Closes the peer connection, detaches the video element, and resolves once the engine ends the session. */
function endRtc(): Promise<void> | undefined {
  clearTimeout(rtcGraceTimer);
  const peer = pc;
  pc = undefined;
  channel = undefined;
  eventsChannel = undefined;
  liveEvents = undefined;
  peer?.close();
  stopPresentedFrames();
  rtcReceived = rtcDecoded = undefined;
  rtcSamplingPeer = undefined;
  rtcWidth = rtcHeight = 0;
  const session = rtcSession;
  rtcSession = undefined;
  video.srcObject = null;
  rtcAudioTransceiver = undefined;
  if (peer) detachRtcAudio(peer);
  return session ? deleteRtc(session) : undefined;
}
/** Continues the stream over WebSocket after WebRTC failed, once the engine has ended the old session. */
function fallbackToWs(reason: string) {
  if (fellBackToWs) return;
  fellBackToWs = true;
  fellBackToReason = reason;
  const owner = ++epoch;
  transport = { state: 'rtc-fallback-ws', reason };
  dispatchAudio({ type: 'link', link: 'fallback' });
  const pendingDelete = endRtc();
  if (!pendingDelete) {
    reset();
    connectWs();
    return;
  }
  let done = false;
  const finish = () => {
    if (done || owner !== epoch) return;
    done = true;
    clearTimeout(guard);
    reset();
    connectWs();
  };
  const guard = setTimeout(finish, 1000);
  pendingDelete.then(finish);
}
/** Reports a WebRTC failure: hands over to WebSocket when the session allows it, otherwise shows the reason. */
function failRtc(reason: string, fallback = rtcFallback) {
  // A failed peer connection says nothing about the WebSocket line: mark the link and let
  // the derived state decide whether the picture is actually stale.
  setLinkPhase('rtc', rtcUnavailableReason(reason) ? 'unavailable' : 'stopped');
  if (fallback) {
    fallbackToWs(reason);
    return;
  }
  epoch++;
  endRtc();
  video.hidden = true;
  canvas.hidden = false;
  transport = { state: 'rtc-failed', reason };
  dispatchAudio({ type: 'link', link: 'closed' });
  setStatus(`WebRTC failed: ${reason}`);
}
/** Opens the WebRTC path: the engine's ICE servers, a non-trickle offer, and input over the `input` data channel. */
function connectRtc() {
  if (reconnectMode === 'grant-ended') return;
  clearTimeout(retryTimer);
  abandonProbe('the viewer connected WebRTC directly');
  epoch++;
  const current = epoch;
  endRtc();
  reset();
  canvas.hidden = true;
  video.hidden = false;
  transport = { state: 'rtc-connecting', fallback: rtcFallback };
  setLinkPhase('rtc', 'connecting');
  dispatchAudio({ type: 'link', link: 'closed' });
  setStatus('Connecting… · WebRTC');
  loadCapabilities();
  connectWhenAudioReady(current, () => void openRtc(current));
}
async function openRtc(current: number) {
  try {
    const config = await rtcConfig();
    if (current !== epoch) return;
    if (!config?.enabled) throw new Error('the engine does not offer WebRTC');
    const { peer, input, events, audioTransceiver } = createPeer(config, true);
    pc = peer;
    channel = input;
    eventsChannel = events.channel;
    liveEvents = events;
    rtcAudioTransceiver = audioTransceiver;
    routeMic();
    peer.ontrack = (e) => {
      if (current !== epoch) return;
      if (e.track.kind === 'audio') attachRtcAudio(peer, e.track);
      else video.srcObject = e.streams[0] ?? new MediaStream([e.track]);
    };
    bindRtcSession(peer, rtcFallback, current);
    const session = await negotiate(peer);
    if (current !== epoch) { deleteRtc(session); return; }
    rtcSession = session;
  } catch (error: any) {
    if (current !== epoch) return;
    failRtc(error.message);
  }
}
/** True when this page could still upgrade its live WebSocket stream to WebRTC. */
/** Upgrades are retried a few times: a stream restart during signalling is transient. */
const RTC_PROBE_ATTEMPTS = 4;
let probeAttempts = 0;
/** A bridge with only private host candidates cannot be reached from the internet, so a
 * remote page would spend ten seconds learning what the bridge already knows. */
function bridgeCanReachThisPage(): boolean {
  return bridgeReachable(bridgeReach, location.hostname);
}
function canProbeRtc(): boolean {
  return transportMode === 'auto' && !fellBackToWs && probeAttempts < RTC_PROBE_ATTEMPTS;
}
function maybeProbeRtc() {
  if (!canProbeRtc() || !rtcOffered || probe || audio.video.state !== 'active') return;
  if (transport.state !== 'ws-live' || transport.rtcProbe !== 'idle') return;
  probeRtcUpgrade();
}
/** Closes a background probe and leaves the live WebSocket stream exactly as it was. */
function abandonProbe(reason: string) {
  const attempt = probe;
  if (!attempt) return;
  probe = undefined;
  attempt.done = true;
  probeNote = reason;
  // Stop retrying when the reason cannot change: a codec mismatch or a host without WebRTC.
  if (rtcUnavailableReason(reason)) setLinkPhase('rtc', 'unavailable');
  // Kept for diagnosis: "timed out" alone cannot say which half of the handshake stalled.
  lastProbe = {
    reason,
    connected: attempt.connected,
    presenting: attempt.presenting,
    attached: attempt.attached,
    session: !!attempt.session,
    connectionState: attempt.pc?.connectionState ?? null,
    iceState: attempt.pc?.iceConnectionState ?? null,
  };
  // Whether packets arrived at all separates a transport problem from a decode problem,
  // which the connection state alone cannot do.
  void attempt.pc?.getStats().then((reports) => {
    reports.forEach((report: any) => {
      if (report.type !== 'inbound-rtp' || report.kind !== 'video' || !lastProbe) return;
      Object.assign(lastProbe, {
        packetsReceived: report.packetsReceived,
        bytesReceived: report.bytesReceived,
        framesReceived: report.framesReceived,
        framesDecoded: report.framesDecoded,
        framesDropped: report.framesDropped,
        packetsLost: report.packetsLost,
        codecId: report.codecId,
        ssrc: report.ssrc,
      });
    });
  }).catch(() => {});
  clearTimeout(attempt.timer);
  if (attempt.pc) {
    attempt.pc.onconnectionstatechange = null;
    attempt.pc.close();
  }
  if (attempt.session) deleteRtc(attempt.session);
  if (attempt.attached && !pc) video.srcObject = null;
  if (attempt.pc) detachRtcAudio(attempt.pc);
  if (transport.state === 'ws-live') transport = { state: 'ws-live', rtcProbe: 'unavailable' };
  // A failed probe is not a failed link: the WebSocket is still carrying the picture.
  if (links.rtc.phase === 'connecting') setLinkPhase('rtc', 'off');
  if (probeAttempts < RTC_PROBE_ATTEMPTS) {
    clearTimeout(retryProbeTimer);
    retryProbeTimer = setTimeout(() => { if (!fellBackToWs) void probeRtcUpgrade(); }, 2500);
  }
}
/** Takes the stream over to WebRTC once the probe is connected and its video is actually playing, leaving the canvas untouched until then. */
function tryCutOver(attempt: RtcProbeSession) {
  const events = attempt.events;
  if (probe !== attempt || attempt.done || !attempt.connected || !attempt.presenting || !attempt.pc || !events || !attempt.session) return;
  attempt.done = true;
  probe = undefined;
  probeNote = '';
  clearTimeout(attempt.timer);
  retireDecoded();
  reset();
  epoch++;
  clearTimeout(retryTimer);
  const ws = socket;
  socket = undefined as any;
  // The WebSocket is closed on purpose here: it is handed over, not broken.
  setLinkPhase('ws', 'off');
  setLinkPhase('rtc', 'live');
  if (ws && ws.readyState < WebSocket.CLOSING) ws.close();
  pc = attempt.pc;
  channel = attempt.input;
  eventsChannel = events.channel;
  liveEvents = events;
  events.live = true;
  // The WebSocket stream is closed above, so the bridge can take input without evicting
  // anyone; until this call the bridge stays view-only to keep the probe non-disruptive.
  if (rtcBridge && attempt.session) {
    void fetch(`${rtcBridge.base}/sessions/${attempt.session.split('/').pop()}/claim`, {
      method: 'POST', cache: 'no-store', redirect: 'error', signal: AbortSignal.timeout(5000),
    }).catch(() => {});
  }
  rtcSession = attempt.session;
  rtcAudioTransceiver = attempt.audioTransceiver;
  generation = events.generation;
  ready = true;
  // 每次重新建立流会话都是一次新的机会：桥可能只是在重启，探测预算不该在页面的整个
  // 生命周期里一次性烧光。原先 probeAttempts 从不复位，一次撞上桥端口漂移就会在十秒内
  // 耗尽四次机会，之后即使桥恢复，这个页面也永远停在 WebSocket 上。
  if (transport.state !== 'rtc-live') {
    probeAttempts = 0;
    fellBackToWs = false;
  }
  video.hidden = false;
  canvas.hidden = true;
  transport = { state: 'rtc-live', fallback: true };
  if (events.audioState) receiveAudioMessage(events.audioState, 'rtc');
  else dispatchAudio({ type: 'link', link: 'rtc' });
  crossFadeToRtc();
  countPresentedFrames();
  void sampleRtc();
  bindRtcSession(attempt.pc, true, epoch);
  setStatus(`${liveLabel()} · WebRTC`);
  if (events.cursor) {
    try { receiveCursor(events.cursor); } catch (error) { renderCursor(); }
  } else {
    renderCursor();
  }
  if (events.clipboard) remoteClipboardChanged(events.generation);
}
/** Attempts a WebRTC session beside the live WebSocket stream, taking over only once its video plays. */
async function probeRtcUpgrade() {
  if (!canProbeRtc() || probe || !rtcOffered) return;
  if (transport.state !== 'ws-live' || transport.rtcProbe !== 'idle') return;
  if (!bridgeCanReachThisPage()) {
    // Say why instead of leaving a mystery timeout in the panel.
    probeNote = 'WebRTC needs a TURN relay for remote access; the relayed stream is in use';
    transport = { state: 'ws-live', rtcProbe: 'unavailable' };
    setLinkPhase('rtc', 'unavailable');
    return;
  }
  probeAttempted = true;
  probeAttempts++;
  transport = { state: 'ws-live', rtcProbe: 'probing' };
  const current = epoch;
  const attempt: RtcProbeSession = { timer: undefined, connected: false, presenting: false, attached: false, done: false };
  probe = attempt;
  attempt.timer = setTimeout(() => {
    if (probe !== attempt) return;
    const pc = attempt.pc;
    const detail = pc ? `${probeNote || 'ice -'}/${pc.connectionState}` : '';
    abandonProbe('timed out ' + detail);
  }, RTC_PROBE_TIMEOUT_MS);
  let stage = 'ice';
  try {
    const config = await rtcConfig();
    stage = 'offer';
    if (probe !== attempt) return;
    if (current !== epoch) { abandonProbe('the stream reconnected'); return; }
    if (!config?.enabled) { abandonProbe('the engine does not offer WebRTC'); return; }
    const { peer, input, events, audioTransceiver } = createPeer(config, false);
    attempt.pc = peer;
    attempt.input = input;
    attempt.events = events;
    attempt.audioTransceiver = audioTransceiver;
    routeMic();
    peer.ontrack = (e) => {
      if (probe !== attempt) return;
      if (e.track.kind === 'audio') { attachRtcAudio(peer, e.track); return; }
      attempt.attached = true;
      video.srcObject = e.streams[0] ?? new MediaStream([e.track]);
      // Assigning srcObject does not reliably start a hidden element, and a probe that never
      // fires 'playing' is discarded even while frames decode. Start it and take the first
      // presented frame as the readiness signal.
      try { void video.play?.()?.catch(() => {}); } catch { /* autoplay policy */ }
      watchProbeFrames(attempt);
    };
    peer.onconnectionstatechange = () => {
      if (probe !== attempt) return;
      if (peer.connectionState === 'connected') attempt.connected = true;
      if (peer.connectionState === 'failed') { abandonProbe(`connection ${peer.connectionState}`); return; }
      tryCutOver(attempt);
    };
    peer.oniceconnectionstatechange = () => {
      if (probe !== attempt) return;
      probeNote = `ice ${peer.iceConnectionState}`;
    };
    const session = await negotiate(peer);
    if (probe !== attempt) { deleteRtc(session); return; }
    attempt.session = session;
    tryCutOver(attempt);
  } catch (error: any) {
    if (probe === attempt) abandonProbe(stage + ' ' + (error?.name ?? 'error') + ': ' + (error?.message ?? error));
  }
}
/** Marks the probing peer as presenting as soon as one of its frames actually reaches the screen. */
function watchProbeFrames(attempt: RtcProbeSession) {
  if (attempt.done || probe !== attempt) return;
  if (presentsFrames()) {
    (video as any).requestVideoFrameCallback(() => {
      if (probe !== attempt || attempt.done) return;
      attempt.presenting = true;
      tryCutOver(attempt);
    });
    return;
  }
  // Without frame callbacks, a decoded-frame counter is the next best evidence.
  const deadline = performance.now() + 1500;
  const poll = () => {
    if (probe !== attempt || attempt.done) return;
    if (video.readyState >= 2 && video.videoWidth > 0) {
      attempt.presenting = true;
      tryCutOver(attempt);
      return;
    }
    if (performance.now() < deadline) setTimeout(poll, 100);
  };
  setTimeout(poll, 100);
}
video.addEventListener('playing', () => {
  const attempt = probe;
  if (attempt) {
    attempt.presenting = true;
    tryCutOver(attempt);
    return;
  }
  if (!isRtcActive()) return;
  ready = true;
  transport = { state: 'rtc-live', fallback: rtcFallback };
  countPresentedFrames();
  void sampleRtc();
  setStatus(`${liveLabel()} · WebRTC`);
});
window.addEventListener('pagehide', () => {
  abandonProbe('the page went away');
  endRtc();
});
/** Snapshot of the peer connection, its video stats, and the selected candidate pair, for seeing which transport carries the stream. */
async function rtcStatsSnapshot() {
  const result: Record<string, unknown> = {
    connectionState: pc?.connectionState ?? 'closed', transportState: transport.state, transportMode, transport,
    probe: probeNote || null, stale, inputOpen: inputOpen(),
  };
  const reports = await pc?.getStats();
  reports?.forEach((report: any) => {
    if (report.type === 'inbound-rtp' && report.kind === 'video') {
      for (const field of RTC_STAT_FIELDS) result[field] = report[field];
      result.mimeType = reports.get(report.codecId)?.mimeType;
    }
    if (report.type === 'candidate-pair' && (report.selected || (report.nominated && report.state === 'succeeded'))) {
      result.currentRoundTripTime = report.currentRoundTripTime;
      result.localCandidateType = reports.get(report.localCandidateId)?.candidateType;
      result.remoteCandidateType = reports.get(report.remoteCandidateId)?.candidateType;
    }
  });
  return result;
}
(window as any).__relayRtcStats = rtcStatsSnapshot;
const OPUS_DECODER = { codec: 'opus', sampleRate: 48000, numberOfChannels: 2 };
const OPUS_ENCODER = { codec: 'opus', sampleRate: 48000, numberOfChannels: 1, opus: { format: 'opus', frameDuration: 20000 } };
const CROSS_FADE_MS = 15;
const AUTOPLAY_CHECK_MS = 300;
const MIC_QUEUE_FRAMES = 6;
const MIC_ENCODE_QUEUE_LIMIT = 3;
const VIDEO_RESUME_MS = 5000;
const audioElement = document.querySelector('#audio') as HTMLAudioElement;
const audioPill = document.querySelector('#audio-pill') as HTMLButtonElement, micPill = document.querySelector('#mic-pill') as HTMLButtonElement;
const micIndicator = document.querySelector('#mic-indicator') as HTMLElement, micIndicatorLabel = document.querySelector('#mic-indicator-label') as HTMLElement;
const audioMute = document.querySelector('#audio-mute') as HTMLButtonElement, audioVolume = document.querySelector('#audio-volume') as HTMLInputElement;
const audioReason = document.querySelector('#audio-reason') as HTMLElement, audioBackground = document.querySelector('#audio-background') as HTMLInputElement;
const micStatus = document.querySelector('#mic-status') as HTMLElement, micReason = document.querySelector('#mic-reason') as HTMLElement;
const micMute = document.querySelector('#mic-mute') as HTMLButtonElement, micBlock = document.querySelector('#mic-block') as HTMLButtonElement;
const micDevice = document.querySelector('#mic-device') as HTMLSelectElement;
const micProcessing = [
  [document.querySelector('#mic-aec') as HTMLInputElement, 'echoCancellation'],
  [document.querySelector('#mic-ns') as HTMLInputElement, 'noiseSuppression'],
  [document.querySelector('#mic-agc') as HTMLInputElement, 'autoGainControl'],
] as const;
let audioCodec: Codec | undefined = typeof AudioContext === 'function' && typeof AudioWorkletNode === 'function' ? undefined : 'none';
let micFormat: 'opus' | 'pcm' = 'pcm';
const audioSupport = audioCodec === undefined ? probeAudio() : undefined;
let pendingAudioConnection: { epoch: number; open: () => void } | undefined;
let audio: AudioModel = newAudioModel();
/** Picks Opus when WebCodecs decodes raw Opus, PCM16 otherwise, and Opus for the microphone when WebCodecs encodes it. */
async function probeAudio() {
  const check = (codec: any, config: object) => codec?.isConfigSupported
    ? codec.isConfigSupported(config).then((result: any) => result?.supported === true ? 'yes' : 'no', () => 'no')
    : Promise.resolve('no');
  const [output, input] = await Promise.all([check((globalThis as any).AudioDecoder, OPUS_DECODER), check((globalThis as any).AudioEncoder, OPUS_ENCODER)]);
  micFormat = input === 'yes' ? 'opus' : 'pcm';
  audioCodec = output === 'yes' ? 'opus' : 'pcm';
  audio = newAudioModel(audio);
  renderAudio();
}
/** Builds the audio model for this page, keeping the permission and settings an earlier model already learned. */
function newAudioModel(previous?: AudioModel): AudioModel {
  return initialAudio({
    codec: audioCodec ?? 'pcm', page: isLoopback(location.hostname) ? 'loopback' : 'remote', input: viewOnly ? 'viewing' : 'controlling',
    permission: previous?.permission, settings: previous?.settings ?? storedAudioSettings(),
  });
}
/** The `audio` query value for the stream, or nothing when this browser cannot play WebSocket audio. */
function streamAudio(): 'opus' | 'pcm' | undefined {
  return audioCodec === 'opus' || audioCodec === 'pcm' ? audioCodec : undefined;
}
function storedAudioSettings(): Partial<AudioSettings> {
  const settings: Partial<AudioSettings> = {};
  const volume = stored('relay.audio.volume');
  if (volume !== null && Number.isFinite(Number(volume))) settings.volume = clamp(Number(volume), 0, 1);
  const device = stored('relay.audio.device');
  if (device) settings.deviceId = device;
  const background = stored('relay.audio.background');
  if (background === 'continue' || background === 'pause') settings.background = background;
  for (const [key, name] of [['echoCancellation', 'aec'], ['noiseSuppression', 'ns'], ['autoGainControl', 'agc']] as const) {
    const value = stored(`relay.audio.${name}`);
    if (value === 'on' || value === 'off') settings[key] = value;
  }
  return settings;
}
function storeAudioSettings(settings: AudioSettings) {
  store('relay.audio.volume', String(settings.volume));
  store('relay.audio.device', settings.deviceId);
  store('relay.audio.background', settings.background);
  store('relay.audio.aec', settings.echoCancellation);
  store('relay.audio.ns', settings.noiseSuppression);
  store('relay.audio.agc', settings.autoGainControl);
}
/** Runs one event through the audio reducer, redraws the audio surfaces, and carries out the effects it asks for. */
function dispatchAudio(event: AudioEvent) {
  const result = reduceAudio(audio, event);
  audio = result.model;
  renderAudio();
  for (const effect of result.effects) runAudioEffect(effect);
}
function runAudioEffect(effect: AudioEffect) {
  switch (effect.type) {
    case 'open-mic': openMic(effect.requestId, effect.constraints); return;
    case 'stop-mic': stopMic(effect.requestId); return;
    case 'start-grace': setTimeout(() => dispatchAudio({ type: 'mic-grace-expired', requestId: effect.requestId }), effect.ms); return;
    case 'start-output': startOutput(); return;
    case 'track-mask': sendTrackMask(effect.mask); return;
    case 'release-input': release(); return;
    case 'teardown': pauseHidden(); return;
    case 'reconnect': retry = 0; connect(); return;
  }
}
function changeAudioSettings(settings: Partial<Omit<AudioSettings, 'output' | 'mic'>>) {
  dispatchAudio({ type: 'settings', settings });
  storeAudioSettings(audio.settings);
}
/** The page's one audio context, the gain that carries volume and the cross-fade, and the gain value it is ramping to. */
type AudioGraph = { context: AudioContext; gain: GainNode; target: number; ready: Promise<AudioWorkletNode> };
let graph: AudioGraph | undefined, playout: AudioWorkletNode | undefined, opusDecoder: AudioDecoder | undefined;
let workletState: 'idle' | 'loading' | 'ready' | 'failed' = 'idle';
/** Creates the audio context and starts loading the playout worklet the first time output is wanted. */
function ensureGraph(): AudioGraph | undefined {
  if (graph) return graph;
  try {
    const context = new AudioContext({ sampleRate: 48000, latencyHint: 'interactive' });
    const gain = context.createGain();
    gain.gain.value = 0;
    gain.connect(context.destination);
    context.onstatechange = () => {
      if (context.state === 'running' && audio.autoplay !== 'allowed') dispatchAudio({ type: 'autoplay', autoplay: 'allowed' });
    };
    const created: AudioGraph = { context, gain, target: 0, ready: loadPlayout(context, gain) };
    created.ready.catch(() => {});
    graph = created;
    renderAudio();
    return created;
  } catch (error: any) {
    dispatchAudio({ type: 'output-failed', reason: error?.message || 'no audio context' });
    return undefined;
  }
}
/** Loads the inlined worklet module from a Blob URL and connects the playout ring to the output gain. */
async function loadPlayout(context: AudioContext, gain: GainNode): Promise<AudioWorkletNode> {
  workletState = 'loading';
  const url = URL.createObjectURL(new Blob([__RELAY_AUDIO_WORKLET__], { type: 'text/javascript' }));
  try {
    await context.audioWorklet.addModule(url);
    const node = new AudioWorkletNode(context, 'relay-playout', { numberOfInputs: 0, numberOfOutputs: 1, outputChannelCount: [2] });
    node.port.onmessage = (e: MessageEvent) => {
      if (e.data?.type !== 'level' || playout !== node) return;
      dispatchAudio({ type: 'playout', level: e.data.level });
    };
    node.connect(gain);
    playout = node;
    workletState = 'ready';
    return node;
  } catch (error) {
    workletState = 'failed';
    dispatchAudio({ type: 'output-failed', reason: 'the audio worklet did not load' });
    throw error;
  } finally {
    URL.revokeObjectURL(url);
  }
}
/** Resumes the audio context and any WebRTC audio, and reports autoplay as blocked if the context stays suspended. */
function startOutput() {
  const current = ensureGraph();
  if (!current) return;
  if (current.context.state !== 'running') {
    current.context.resume().catch(() => {});
    setTimeout(() => {
      if (graph === current && current.context.state !== 'running' && audible(audio)) dispatchAudio({ type: 'autoplay', autoplay: 'blocked' });
    }, AUTOPLAY_CHECK_MS);
  }
  playRtcAudio();
}
/** Ramps the playout gain to a new value over CROSS_FADE_MS, so mute, volume, and cutover never click. */
function rampGain(current: AudioGraph, value: number) {
  if (current.target === value) return;
  current.target = value;
  const param = current.gain.gain, now = current.context.currentTime;
  param.cancelScheduledValues(now);
  param.setValueAtTime(param.value, now);
  param.linearRampToValueAtTime(value, now + CROSS_FADE_MS / 1000);
}
/** Handles one audio message from either transport, so an audio failure fails audio output and never reaches the video path. */
function receiveAudioMessage(message: Extract<Message, { type: 'audio' | 'audioState' }>, link: 'ws' | 'rtc') {
  try {
    if (message.type === 'audioState') receiveAudioState(message, link);
    else receiveAudio(message);
  } catch (error: any) {
    failAudio(error?.message || String(error));
  }
}
/** Closes the Opus decoder, empties the playout ring, and reports the output failure to the reducer without touching video or the socket. */
function failAudio(reason: string) {
  try {
    clearAudioStream('close-first');
    dispatchAudio({ type: 'output-failed', reason });
  } catch (error) {}
}
/** Plays one desktop audio packet from the WebSocket stream through the worklet ring, unless output is silent or WebRTC carries audio. */
function receiveAudio(message: Extract<Message, { type: 'audio' }>) {
  if (!audible(audio) || isRtcActive() || !playout) return;
  if (message.format === 'pcm-s16le') {
    const frames = message.data.byteLength >> 2, view = new DataView(message.data.buffer, message.data.byteOffset, frames * 4);
    const left = new Float32Array(frames), right = new Float32Array(frames);
    for (let i = 0; i < frames; i++) {
      left[i] = view.getInt16(i * 4, true) / 32768;
      right[i] = view.getInt16(i * 4 + 2, true) / 32768;
    }
    postPlayout(left, right);
    return;
  }
  if (!opusDecoder || opusDecoder.state === 'closed') opusDecoder = createOpusDecoder();
  opusDecoder.decode(new EncodedAudioChunk({ type: 'key', timestamp: message.timestamp, data: message.data }));
}
function createOpusDecoder(): AudioDecoder {
  const decoder: AudioDecoder = new AudioDecoder({
    output(data: AudioData) {
      try {
        if (decoder !== opusDecoder) return;
        const left = new Float32Array(data.numberOfFrames), right = new Float32Array(data.numberOfFrames);
        data.copyTo(left, { planeIndex: 0, format: 'f32-planar' });
        if (data.numberOfChannels > 1) data.copyTo(right, { planeIndex: 1, format: 'f32-planar' });
        else right.set(left);
        postPlayout(left, right);
      } finally {
        data.close();
      }
    },
    error(error: DOMException) {
      if (opusDecoder === decoder) failAudio(error?.message || 'the Opus decoder failed');
    },
  });
  decoder.configure(OPUS_DECODER);
  return decoder;
}
function postPlayout(left: Float32Array, right: Float32Array) {
  playout?.port.postMessage({ type: 'frame', left, right }, [left.buffer, right.buffer]);
}
function flushPlayout() {
  playout?.port.postMessage({ type: 'flush' });
}
function clearAudioStream(order: 'close-first' | 'flush-first') {
  if (order === 'flush-first') flushPlayout();
  const decoder = opusDecoder;
  if (order === 'close-first') opusDecoder = undefined;
  if (decoder && decoder.state !== 'closed') decoder.close();
  if (order === 'close-first') flushPlayout();
  else opusDecoder = undefined;
}
/** Empties the playout ring and the Opus decoder when a WebSocket stream ends, so no stale audio carries into the next one. */
function resetAudioStream() {
  clearAudioStream('flush-first');
  micSequence = 0;
}
/** Applies a type 10 snapshot from the WebSocket stream or the WebRTC events channel. */
function receiveAudioState(message: Extract<Message, { type: 'audioState' }>, link: 'ws' | 'rtc') {
  if (audio.host?.generation !== message.generation) micSequence = 0;
  const { type, ...snapshot } = message;
  dispatchAudio({ type: 'host', link, ...snapshot });
}
/** Tells the engine which tracks this viewer wants, on the transport that carries the stream. */
function sendTrackMask(mask: TrackMask) {
  const host = audio.host;
  if (!host) return;
  try {
    if (isRtcActive()) {
      if (eventsChannel?.readyState === 'open') eventsChannel.send(encodeTrackMask(mask, liveEvents?.generation || host.generation) as Uint8Array<ArrayBuffer>);
    } else if (socket?.readyState === WebSocket.OPEN) {
      socket.send(encodeTrackMask(mask, host.generation) as Uint8Array<ArrayBuffer>);
      watchVideoResume(mask);
    }
  } catch (error) {}
}
/** Stops the first-frame and decode deadlines while video is suspended, and gives resumed video VIDEO_RESUME_MS to deliver its keyframe. */
function watchVideoResume(mask: TrackMask) {
  clearTimeout(deadline);
  if (!mask.video) return;
  const owner = epoch;
  deadline = setTimeout(() => {
    if (owner === epoch && audio.video.state === 'resuming') fail('Video did not resume; reconnecting');
  }, VIDEO_RESUME_MS);
}
const micTracks = new Map<number, MediaStreamTrack>();
/** The worklet capture graph and Opus encoder that send the live microphone over the WebSocket stream. */
type MicCapture = { track: MediaStreamTrack; source?: MediaStreamAudioSourceNode; node?: AudioWorkletNode; encoder?: AudioEncoder; timestamp: number };
let micCapture: MicCapture | undefined, micSequence = 0;
const senderTracks = new WeakMap<RTCRtpSender, MediaStreamTrack | null>();
function openMic(requestId: number, constraints: MicConstraints) {
  const devices = (globalThis as any).navigator?.mediaDevices;
  if (!devices?.getUserMedia) {
    dispatchAudio({ type: 'mic-error', requestId, reason: 'this browser cannot open a microphone here' });
    return;
  }
  let request: Promise<MediaStream>;
  try {
    request = devices.getUserMedia({ audio: constraints, video: false });
  } catch (error: any) {
    dispatchAudio({ type: 'mic-error', requestId, reason: error?.message || String(error) });
    return;
  }
  request.then((stream: MediaStream) => {
    const [track] = stream.getAudioTracks();
    for (const other of stream.getTracks()) if (other !== track) other.stop();
    if (!track) {
      dispatchAudio({ type: 'mic-error', requestId, reason: 'no microphone track' });
      return;
    }
    micTracks.set(requestId, track);
    track.addEventListener('ended', () => dispatchAudio({ type: 'mic-ended', requestId }));
    dispatchAudio({ type: 'mic-opened', requestId });
    refreshDevices();
  }, (error: any) => {
    const denied = error?.name === 'NotAllowedError' || error?.name === 'SecurityError';
    dispatchAudio(denied ? { type: 'mic-denied', requestId } : { type: 'mic-error', requestId, reason: error?.message || String(error) });
  });
}
function stopMic(requestId: number) {
  const track = micTracks.get(requestId);
  micTracks.delete(requestId);
  if (micCapture && micCapture.track === track) stopCapture();
  track?.stop();
  routeMic();
}
/** The microphone track the reducer says is reaching the host right now, if any. */
function sendingTrack(): MediaStreamTrack | null {
  const mic = audio.mic;
  return mic.state === 'live' && mic.link === 'attached' ? micTracks.get(mic.requestId) ?? null : null;
}
/** Sends the live microphone over the WebSocket worklet capture or the WebRTC sender, including a probe that has not taken over yet. */
function routeMic() {
  const track = sendingTrack(), wsTrack = track && !isRtcActive() ? track : null;
  if (micCapture && micCapture.track !== wsTrack) stopCapture();
  if (wsTrack && !micCapture) startCapture(wsTrack);
  syncSender(rtcAudioTransceiver, track);
  syncSender(probe?.audioTransceiver, track);
}
function syncSender(transceiver: RTCRtpTransceiver | undefined, track: MediaStreamTrack | null) {
  const sender = transceiver?.sender;
  if (!sender || transceiver!.direction !== 'sendrecv' || (senderTracks.get(sender) ?? null) === track) return;
  senderTracks.set(sender, track);
  sender.replaceTrack(track).catch(() => {});
}
function startCapture(track: MediaStreamTrack) {
  const current = ensureGraph();
  if (!current) return;
  const capture: MicCapture = { track, timestamp: 0 };
  micCapture = capture;
  current.ready.then(() => {
    if (micCapture !== capture) return;
    try {
      capture.source = new MediaStreamAudioSourceNode(current.context, { mediaStream: new MediaStream([track]) });
      capture.node = new AudioWorkletNode(current.context, 'relay-capture', { numberOfInputs: 1, numberOfOutputs: 1 });
      capture.node.port.onmessage = (e: MessageEvent) => { if (micCapture === capture && e.data?.type === 'mic') sendMic(capture, e.data.samples); };
      capture.source.connect(capture.node);
      capture.node.connect(current.context.destination);
      if (micFormat === 'opus') capture.encoder = createMicEncoder();
    } catch (error) {
      if (micCapture === capture) stopCapture();
    }
  }, () => {});
}
function createMicEncoder(): AudioEncoder | undefined {
  try {
    const encoder: AudioEncoder = new AudioEncoder({
      output(chunk: EncodedAudioChunk) {
        const bytes = new Uint8Array(chunk.byteLength);
        chunk.copyTo(bytes);
        sendMicPacket(bytes, 'opus');
      },
      error() {
        if (micCapture?.encoder === encoder) micCapture.encoder = undefined;
      },
    });
    encoder.configure(OPUS_ENCODER as AudioEncoderConfig);
    return encoder;
  } catch (error) {
    return undefined;
  }
}
function stopCapture() {
  const capture = micCapture;
  micCapture = undefined;
  if (!capture) return;
  if (capture.node) capture.node.port.onmessage = null;
  capture.source?.disconnect();
  capture.node?.disconnect();
  if (capture.encoder && capture.encoder.state !== 'closed') capture.encoder.close();
}
/** Encodes one 20 ms mono capture frame as Opus, or sends it as PCM16 when this browser cannot encode Opus. */
function sendMic(capture: MicCapture, samples: Float32Array) {
  if (!micSending(audio) || isRtcActive()) return;
  const encoder = capture.encoder;
  if (!encoder) {
    const bytes = new Uint8Array(samples.length * 2), view = new DataView(bytes.buffer);
    for (let i = 0; i < samples.length; i++) view.setInt16(i * 2, Math.round(clamp(samples[i], -1, 1) * 32767), true);
    sendMicPacket(bytes, 'pcm');
    return;
  }
  if (encoder.encodeQueueSize >= MIC_ENCODE_QUEUE_LIMIT) return;
  try {
    const data = new AudioData({ format: 'f32-planar', sampleRate: 48000, numberOfFrames: samples.length, numberOfChannels: 1, timestamp: capture.timestamp, data: samples as Float32Array<ArrayBuffer> });
    capture.timestamp += Math.round(samples.length * 1e6 / 48000);
    encoder.encode(data);
    data.close();
  } catch (error) {
    capture.encoder = undefined;
    if (encoder.state !== 'closed') encoder.close();
  }
}
/**
 * Sends one type 9 frame, dropping it once the socket holds more than MIC_QUEUE_FRAMES packets of this size unsent
 * (120 ms of 20 ms frames at any Opus bitrate or as PCM16), so a slow uplink drops stale microphone audio instead of queueing it.
 */
function sendMicPacket(bytes: Uint8Array, format: 'opus' | 'pcm') {
  const host = audio.host;
  if (!host || !micSending(audio) || isRtcActive() || socket?.readyState !== WebSocket.OPEN) return;
  const sequence = micSequence >= 0xffffffff ? 1 : micSequence + 1;
  const packet = encodeAudioMic(bytes, host.generation, sequence, format === 'pcm');
  if (socket.bufferedAmount > packet.byteLength * MIC_QUEUE_FRAMES) return;
  micSequence = sequence;
  try {
    socket.send(packet as Uint8Array<ArrayBuffer>);
  } catch (error) {}
}
let rtcAudioTransceiver: RTCRtpTransceiver | undefined, rtcAudioPeer: RTCPeerConnection | undefined;
let rtcFade = 1;
function attachRtcAudio(peer: RTCPeerConnection, track: MediaStreamTrack) {
  rtcAudioPeer = peer;
  audioElement.srcObject = new MediaStream([track]);
  renderAudio();
  playRtcAudio();
}
function detachRtcAudio(peer: RTCPeerConnection) {
  if (rtcAudioPeer !== peer) return;
  rtcAudioPeer = undefined;
  audioElement.srcObject = null;
}
function playRtcAudio() {
  if (!audioElement.srcObject || typeof audioElement.play !== 'function') return;
  audioElement.play().catch((error: any) => {
    if (error?.name === 'NotAllowedError' && audible(audio)) dispatchAudio({ type: 'autoplay', autoplay: 'blocked' });
  });
}
/** Fades WebRTC audio in over CROSS_FADE_MS while the playout gain fades WebSocket audio out, then empties the ring. */
function crossFadeToRtc() {
  rtcFade = 0;
  renderAudio();
  for (let step = 1; step <= 3; step++) {
    setTimeout(() => {
      rtcFade = step / 3;
      audioElement.volume = clamp(audio.settings.volume * rtcFade, 0, 1);
    }, CROSS_FADE_MS * step / 3);
  }
  setTimeout(() => { if (isRtcActive()) flushPlayout(); }, CROSS_FADE_MS * 2);
}
audioElement.addEventListener('playing', () => {
  if (isRtcActive() && audible(audio)) dispatchAudio({ type: 'playout', level: 'playing' });
});
audioElement.addEventListener('pause', () => {
  if (isRtcActive() && audible(audio)) playRtcAudio();
});
function setText(element: Element, text: string) {
  if (element.textContent !== text) element.textContent = text;
}
/** Projects the audio model onto the playout gain, the `<audio>` element, the microphone routing, and every audio control. */
function renderAudio() {
  const view = audioView(audio), settings = effectiveSettings(audio), volume = audio.settings.volume;
  if (graph) rampGain(graph, audible(audio) && !isRtcActive() ? volume : 0);
  audioElement.muted = !(audible(audio) && isRtcActive());
  audioElement.volume = clamp(volume * rtcFade, 0, 1);
  audioPill.hidden = view.output.pill === 'none';
  setText(audioPill, view.output.pill === 'unmute' ? 'Unmute desktop audio' : 'Turn on audio');
  micPill.hidden = view.mic.pill === 'none';
  setText(micPill, view.mic.pill === 'retry' ? 'Retry microphone' : 'Allow microphone');
  micIndicator.hidden = view.mic.indicator === 'none';
  micIndicator.setAttribute('data-state', view.mic.indicator);
  setText(micIndicatorLabel, view.mic.indicator === 'muted' ? 'Mic muted' : 'Mic live');
  const outputDisabled = view.output.controls === 'disabled', micDisabled = view.mic.controls === 'disabled';
  audioMute.disabled = outputDisabled;
  audioMute.setAttribute('aria-pressed', String(view.output.muted === 'muted'));
  setText(audioMute, view.output.muted === 'muted' ? 'Unmute' : 'Mute');
  audioVolume.disabled = outputDisabled;
  audioVolume.value = String(Math.round(volume * 100));
  setText(audioReason, view.output.reason);
  audioBackground.checked = settings.background === 'continue';
  setText(micStatus, view.mic.label);
  setText(micReason, view.mic.reason);
  micMute.disabled = micDisabled || !micOpen(audio);
  micMute.setAttribute('aria-pressed', String(view.mic.mute === 'unmute'));
  setText(micMute, view.mic.mute === 'unmute' ? 'Unmute mic' : 'Mute mic');
  micBlock.disabled = micDisabled;
  micBlock.setAttribute('aria-pressed', String(view.mic.block === 'unblock'));
  setText(micBlock, view.mic.block === 'unblock' ? 'Unblock mic' : 'Block mic');
  micDevice.disabled = micDisabled;
  micDevice.value = audio.settings.deviceId;
  for (const [input, key] of micProcessing) {
    input.checked = settings[key];
    input.disabled = micDisabled;
  }
  routeMic();
}
/** Lists the microphones this browser offers, with labels once a microphone permission was granted. */
function refreshDevices() {
  const devices = (globalThis as any).navigator?.mediaDevices;
  devices?.enumerateDevices?.().then((list: MediaDeviceInfo[]) => {
    const options = [new Option('Default microphone', '')];
    list.filter((device) => device.kind === 'audioinput' && device.deviceId && device.deviceId !== 'default')
      .forEach((device, index) => options.push(new Option(device.label || `Microphone ${index + 1}`, device.deviceId)));
    micDevice.replaceChildren(...options);
    micDevice.value = audio.settings.deviceId;
  }, () => {});
}
/** Follows the browser's microphone permission so an allowed page opens the microphone on demand without asking again. */
function watchMicPermission() {
  const permissions = (globalThis as any).navigator?.permissions;
  permissions?.query?.({ name: 'microphone' }).then((status: PermissionStatus) => {
    const apply = () => dispatchAudio({ type: 'permission', permission: status.state === 'granted' ? 'granted' : status.state === 'denied' ? 'denied' : 'prompt' });
    apply();
    status.onchange = apply;
  }, () => {});
}
/** Closes the stream while the tab is hidden, the behavior for a tab with no audio worth keeping. */
function pauseHidden() {
  release();
  epoch++;
  retireDecoded();
  if (socket) socket.close();
  abandonProbe('the page was hidden');
  endRtc();
  reset();
  clearTimeout(retryTimer);
  resetAudioStream();
  dispatchAudio({ type: 'link', link: 'closed' });
  if (reconnectMode === 'automatic') setStatus('Paused while hidden');
}
(window as any).__relayAudio = () => ({ model: audio, worklet: workletState });
function connectWhenAudioReady(owner: number, open: () => void) {
  if (audioCodec === undefined) pendingAudioConnection = { epoch: owner, open };
  else open();
}
/** Connects with the transport the link asked for, opening the WebSocket stream at once in auto mode. */
function connect() {
  if ((transportMode === 'rtc' || transportMode === 'rtc-only') && !fellBackToWs) {
    connectRtc();
    return;
  }
  connectWs();
}
function connectWs(path?: string) {
  endRtc();
  video.hidden = true;
  canvas.hidden = false;
  if (reconnectMode === 'grant-ended') return;
  reconnectMode = 'automatic';
  clearTimeout(retryTimer);
  abandonProbe('the WebSocket stream restarted');
  epoch++;
  const current = epoch;
  if (socket && socket.readyState < WebSocket.CLOSING) {
    release();
    retireDecoded();
    socket.close();
  }
  reset();
  resetAudioStream();
  dispatchAudio({ type: 'link', link: 'closed' });
  transport = fellBackToWs ? { state: 'rtc-fallback-ws', reason: fellBackToReason } : { state: 'ws-connecting' };
  setLinkPhase('ws', 'connecting');
  setStatus('Connecting…');
  connectWhenAudioReady(current, () => openWs(current, path));
}
function openWs(current: number, requestedPath?: string) {
  const withVideo = audio.video.state === 'active' || !streamAudio();
  if (withVideo && (!('VideoDecoder' in window) || !('EncodedVideoChunk' in window))) {
    setStatus('WebCodecs unavailable in this browser');
    return;
  }
  const sync = access === 'owner';
  const path = requestedPath ?? streamPath({
    view: viewOnly, take: !viewOnly && takeRequested, clipboard: !viewOnly && sync, audio: streamAudio(), video: withVideo ? undefined : false,
    codec: streamCodec,
  });
  takeRequested = false;
  const codecLabel = streamCodec === 'hevc' ? 'HEVC' : streamCodec === 'av1' ? 'AV1' : 'This codec';
  const codecFailure = (message: string) => {
    if (current !== epoch) return;
    const next = codecFallbackUsed ? null : fallbackStreamPath(path);
    if (next) {
      codecFallbackUsed = true;
      streamCodec = 'h264';
      connectWs(next);
      setStatus(`${codecLabel} not supported by this browser, switching to H.264`);
      return;
    }
    fail(codecFallbackUsed ? `H.264 fallback failed: ${message}` : message);
  };
  const target = socketTarget(new URL(`${location.protocol}//${location.host}`), path, accessToken);
  socket = new WebSocket(target.url, target.protocols);
  transportBroken = false;
  loadCapabilities();
  const ws = socket;
  ws.binaryType = 'arraybuffer';
  let opened = false;
  ws.onopen = () => {
    opened = true;
    if (current !== epoch) return;
    if (!fellBackToWs) {
      // 打开 socket 不等于在出图：链路要等真的画出一帧才算 live，
      // 否则上一段视频的死画面会被"解除灰化"，输入也在这个空流上恢复。
      transport = { state: 'ws-live', rtcProbe: canProbeRtc() ? 'idle' : 'unavailable' };
      maybeProbeRtc();
    }
    if (audio.video.state !== 'active') {
      setStatus(audioView(audio).status ?? 'Waiting for frame…');
      return;
    }
    setStatus('Waiting for frame…');
    deadline = setTimeout(() => {
      if (current === epoch) fail('First frame timed out; reconnecting');
    }, 5000);
  };
  ws.onmessage = async (e: MessageEvent) => {
    if (current !== epoch || ws.readyState !== WebSocket.OPEN) return;
    try {
      if (!(e.data instanceof ArrayBuffer)) throw new Error('Invalid frame length');
      const message = parseMessage(e.data);
      if (message.type === 'cursor') { receiveCursor(message); return; }
      if (message.type === 'clipboard') { remoteClipboardChanged(message.generation); return; }
      if (message.type === 'audioState' || message.type === 'audio') { receiveAudioMessage(message, 'ws'); return; }
      if (message.type !== 'frame') throw new Error('Invalid frame header');
      const { generation: gen, sequence: seq, keyframe, width, height, timestamp, data } = message;
      if (keyframe && audio.video.state === 'resuming') dispatchAudio({ type: 'video-resumed' });
      if (generation && gen < generation) throw new Error('Stale generation');
      if (gen !== generation) {
        reset();
        generation = gen;
        if (!keyframe || seq !== 1) {
          throw new Error('Generation must start with a keyframe');
        }
      }
      if (
        seq !== sequence + 1 || timestamp <= lastTimestamp ||
        pending.size >= 360 || stats.pendingBytes + data.byteLength > MAX_BYTES_IN_FLIGHT
      ) throw new Error('Unexpected frame sequence or queue limit');
      sequence = seq;
      lastTimestamp = timestamp;
      stats.received++;
      stats.bytes += data.byteLength;
      const arrived = performance.now();
      latency.arrived(timestamp, arrived);
      pending.set(timestamp, { gen, seq, bytes: data.byteLength, arrived, timestamp, base: observeArrival(timestamp, arrived) });
      stats.outstanding = pending.size;
      stats.pendingBytes += data.byteLength;
      stats.pendingHighWater = Math.max(stats.pendingHighWater, pending.size);
      watchPending(current);
      if (!decoder) {
        if (canvas.width !== width || canvas.height !== height) {
          canvas.width = width; canvas.height = height;
          canvas.style.setProperty('--w', String(width)); canvas.style.setProperty('--h', String(height));
          syncSize();
        }
        const config = { codec: videoCodecString(data), codedWidth: width, codedHeight: height, optimizeForLatency: true };
        const instance = new VideoDecoder({
          output(frame: VideoFrame) {
            let retained = false;
            try {
              if (current !== epoch || decoder !== instance) return;
              latency.decoded(frame.timestamp, performance.now());
              const item = pending.get(frame.timestamp);
              if (!item || item.gen !== generation) {
                throw new Error('Unexpected decoded frame');
              }
              retained = true;
              pending.delete(frame.timestamp);
              stats.pendingBytes -= item.bytes;
              stats.outstanding = pending.size;
              item.frame = frame;
              if (!presentDecoded(item)) return;
              watchPending(current);
            } catch (error: any) {
              fail(`Draw failed: ${error.message}`);
            } finally {
              if (!retained) frame.close();
            }
          },
          error(error: Error) {
            if (current === epoch && decoder === instance) codecFailure(`Decode failed: ${error.message}`);
          },
        } as any);
        decoder = instance;
        if (typeof VideoDecoder.isConfigSupported !== 'function') {
          // Older WebCodecs builds have no static probe; the decoder's error callback reports unsupported codecs instead.
          try {
            instance.configure(config);
          } catch (error: any) {
            codecFailure(`Codec ${config.codec} is not supported by this browser: ${error.message}`);
          }
        } else {
          // Probe before configure; later frames await the same check, so decoding keeps message order.
          decoderReady = VideoDecoder.isConfigSupported(config).then((support) => {
            if (decoder !== instance) return;
            if (!support.supported) {
              codecFailure(`Codec ${config.codec} is not supported by this browser`);
              return;
            }
            try {
              instance.configure(config);
            } catch (error: any) {
              codecFailure(`Codec ${config.codec} is not supported by this browser: ${error.message}`);
            }
          }).catch((error: any) => {
            if (decoder === instance) codecFailure(error.message);
          });
        }
      }
      const ready = decoderReady;
      if (ready) await ready;
      if (current !== epoch || !decoder) return;
      try {
        latency.submitted(timestamp, performance.now());
        decoder.decode(
          new EncodedVideoChunk({ type: keyframe ? 'key' : 'delta', timestamp, data }),
        );
      } catch (error: any) {
        if (current === epoch) codecFailure(`Decode failed: ${error.message}`);
      }
    } catch (error: any) {
      if (current === epoch) fail(error.message);
    }
  };
  ws.onerror = () => {
    if (current !== epoch || !(opened || ready)) return;
    transportBroken = true;
    setStatus('Connection error');
  };
  ws.onclose = (e: CloseEvent) => {
    if (current !== epoch) return;
    reset();
    resetAudioStream();
    dispatchAudio({ type: 'link', link: 'closed' });
    setStale(true, e.code === CLOSE_TAKEN || e.code === CLOSE_BUSY ? 'Control moved · reconnecting' : 'Disconnected · reconnecting');
    if (access !== 'owner' && e.code === 1008 && e.reason === 'grant ended') {
      reconnectMode = 'grant-ended';
      setLinkPhase('ws', 'stopped');
      setStatus('Viewer link expired or was revoked');
      return;
    }
    if (e.code === CLOSE_TAKEN || e.code === CLOSE_BUSY) retry = 0;
    if ((!opened || e.code === CLOSE_TAKEN || e.code === CLOSE_BUSY) && !viewOnly) {
      viewOnly = true;
      applyControl();
      if (e.code === CLOSE_BUSY) {
        setStatus('Control busy · connecting view-only');
        connect();
        return;
      }
    }
    if (document.hidden && audio.video.state !== 'suspended') {
      setStatus('Paused while hidden');
      return;
    }
    if (retry >= 5) {
      setLinkPhase('ws', 'stopped');
      setStatus(status.textContent + ' · reconnect manually');
      return;
    }
    setLinkPhase('ws', 'retrying');
    const delay = Math.min(1000 * 2 ** retry++, 8000);
    if (e.code === CLOSE_TAKEN) setStatus('Control changed · reconnecting view-only');
    setStatus(status.textContent + ` · retrying in ${delay / 1000}s`);
    retryTimer = setTimeout(connect, delay);
    checkAccess(current);
  };
}
function position(e: MouseEvent) {
  pointerPosition = { clientX: e.clientX, clientY: e.clientY, pointerType: (e as PointerEvent).pointerType };
  renderCursor();
  const [r, w, h] = isRtcActive() ? videoRect() : [canvas.getBoundingClientRect(), canvas.width, canvas.height];
  if (r.width <= 0 || r.height <= 0) return;
  const px = clamp(Math.floor((e.clientX - r.left) * w / r.width), 0, w - 1);
  const py = clamp(Math.floor((e.clientY - r.top) * h / r.height), 0, h - 1);
  x = px / (w - 1);
  y = py / (h - 1);
}
function handleKeyDown(e: KeyboardEvent) {
  if (!isPasteShortcut(e)) retryPendingRemoteCopy();
  const code = mapKey(keys[e.code]);
  if (!code) return;
  if (paste.state !== 'idle' && e.repeat && e.code === 'KeyV' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); return; }
  if (!e.repeat && holdBackPaste(e, code)) return;
  e.preventDefault();
  syncCaps(e);
  if (e.code === 'CapsLock') return;
  if (e.repeat || held.has(code)) return;
  if (!holdKey(code)) return;
  if (clipboardAvailable && !e.altKey && (e.ctrlKey || e.metaKey) && (e.code === 'KeyC' || e.code === 'KeyX')) {
    expectRemoteCopy();
  }
  held.add(code);
  if (code < 224) releaseLatched();
}
function handleKeyUp(e: KeyboardEvent) {
  const code = mapKey(keys[e.code]);
  if (!code) return;
  e.preventDefault();
  syncCaps(e);
  if (e.code === 'CapsLock') return;
  if (!held.delete(code)) return;
  if (!dropLatch(code)) releaseKey(code);
}
if (clipboardSink) {
  clipboardSink.addEventListener('keydown', handleKeyDown);
  clipboardSink.addEventListener('keyup', handleKeyUp);
  clipboardSink.addEventListener('blur', (e) => {
    if (focusingSink || document.activeElement === canvas || document.activeElement === video || e.relatedTarget === canvas || e.relatedTarget === video) return;
    release();
  });
}
const buttonMap: Record<number, 1 | 2 | 3> = { 0: 1, 1: 2, 2: 3 };
const WHEEL_LINES_PER_NOTCH = 3;
const WHEEL_PIXELS_PER_NOTCH = 100;
const wheelRemainder = [0, 0];
/** Wheel notches in one event. WebKit and Blink report 120 per notch in wheelDelta however many pixels the platform gives a notch (about 4 on macOS), so that value wins; Firefox reports only deltas, in lines, pages or pixels. */
function wheelNotches(e: WheelEvent, axis: 0 | 1): number {
  const legacy = axis ? (e as WheelEvent & { wheelDeltaX?: number }).wheelDeltaX : (e as WheelEvent & { wheelDeltaY?: number }).wheelDeltaY;
  if (typeof legacy === 'number' && legacy !== 0) return -legacy / 120;
  const delta = axis ? e.deltaX : e.deltaY;
  if (e.deltaMode === 1) return delta / WHEEL_LINES_PER_NOTCH;
  if (e.deltaMode === 2) return delta;
  return delta / WHEEL_PIXELS_PER_NOTCH;
}
/** Focuses whichever surface currently shows the stream, so keyboard input keeps reaching the desktop. */
function focusSurface() {
  (isRtcActive() ? video : canvas).focus();
}
/** Binds pointer, keyboard, wheel, focus, and blur input on one surface, so the canvas and the video both drive the desktop. */
function bindSurface(surface: HTMLElement) {
  surface.addEventListener('keydown', handleKeyDown);
  surface.addEventListener('keyup', handleKeyUp);
  surface.addEventListener('pointermove', (e) => {
    position(e);
    sendInput({ type: 'pointerMove', x, y });
  });
  surface.addEventListener('pointerleave', () => { pointerPosition = null; renderCursor(); });
  surface.addEventListener('pointerdown', (e) => {
    const button = buttonMap[e.button];
    if (!button) return;
    e.preventDefault();
    showPanel(null);
    surface.focus();
    retryPendingRemoteCopy();
    position(e);
    buttons |= 1 << (button - 1);
    surface.setPointerCapture(e.pointerId);
    sendInput({ type: 'buttonDown', button, x, y });
  });
  surface.addEventListener('pointerup', (e) => {
    const button = buttonMap[e.button];
    if (!button) return;
    e.preventDefault();
    position(e);
    buttons &= ~(1 << (button - 1));
    sendInput({ type: 'buttonUp', button, x, y });
    if (!buttons && surface.hasPointerCapture(e.pointerId)) {
      surface.releasePointerCapture(e.pointerId);
    }
  });
  surface.addEventListener('pointercancel', release);
  surface.addEventListener('lostpointercapture', () => {
    if (buttons) release();
  });
  surface.addEventListener('contextmenu', (e) => e.preventDefault());
  surface.addEventListener('wheel', (e) => {
    e.preventDefault();
    position(e);
    for (const axis of [0, 1] as const) {
      if (!(axis ? e.deltaX : e.deltaY)) continue;
      const notches = wheelNotches(e, axis);
      if (Math.sign(notches) !== Math.sign(wheelRemainder[axis])) wheelRemainder[axis] = 0;
      wheelRemainder[axis] += notches;
      const whole = Math.trunc(wheelRemainder[axis]);
      if (!whole) continue;
      wheelRemainder[axis] -= whole;
      sendInput({ type: 'wheel', axis: axis ? 'horizontal' : 'vertical', delta: clamp(whole * 120, -1200, 1200), x, y });
    }
  }, { passive: false });
  surface.addEventListener('blur', () => {
    if (focusingSink || (clipboardSink && document.activeElement === clipboardSink)) return;
    release();
  });
  surface.addEventListener('focus', renderCursor);
}
bindSurface(canvas);
bindSurface(video);
new ResizeObserver(renderCursor).observe(canvas);
window.addEventListener('scroll', renderCursor, { passive: true });
window.addEventListener('blur', () => { release(); pointerPosition = null; renderCursor(); });
const METRICS_UNAVAILABLE = 'Cgroup CPU (one core): unavailable · Cgroup RAM: unavailable';
let hudTimer: any, hudGeneration = 0, metricsRequest: AbortController | null, configuredFps = 0, activeEncoder = '', activeTransferTier: string | number | null = null;
/** Names the transport carrying the stream, so the HUD shows when the background upgrade took over. */
function transportLabel(): string {
  return isRtcActive() ? 'WebRTC' : 'WS';
}
/** Describes the remote node with facts the viewer actually knows, instead of asking for a secret. */
function nodeStatusRows(): Array<{ label: string; value: string; warn?: boolean }> {
  const rows: Array<{ label: string; value: string; warn?: boolean }> = [];
  rows.push({ label: 'Node', value: backendLabel(hostBackend) });
  const live = isRtcActive();
  const width = live ? video.videoWidth || rtcWidth || canvas.width : canvas.width;
  const height = live ? video.videoHeight || rtcHeight || canvas.height : canvas.height;
  rows.push({ label: 'Screen', value: width && height ? `${width}×${height}${configuredFps ? ` @ ${configuredFps} fps` : ''}` : 'waiting for the first frame' });
  rows.push({ label: 'Codec', value: codecLabel(hostCodec) || '—' });
  rows.push({ label: 'Encoder', value: activeEncoder || '—' });
  const note = transportNote();
  rows.push(note ? { label: 'Link', value: transportLabel(), warn: true } : { label: 'Link', value: transportLabel() });
  if (note) rows.push({ label: 'Why', value: note, warn: true });
  return rows;
}
/**
 * Collects one plain-text report of everything the page knows about the link.
 *
 * It exists so a person can hand over a real diagnosis without opening developer tools:
 * "timed out" on its own never says which half of the handshake stalled.
 */
function diagnosticsText(): string {
  const lines: string[] = [];
  const add = (label: string, value: unknown) => lines.push(`${label}: ${value ?? '—'}`);
  add('Time', new Date().toISOString());
  add('Page', location.href.replace(/([?&]key=)[^&]*/, '$1<redacted>'));
  add('Managed by desk', deskManaged);
  add('Transport mode', transportMode);
  add('Transport state', transport.state);
  add('RTC probe note', probeNote || '(none)');
  add('RTC probe attempts', `${probeAttempts}/${RTC_PROBE_ATTEMPTS}`);
  add('RTC offered by host', rtcOffered);
  add('Fell back to WebSocket', fellBackToWs);
  add('View only', viewOnly);
  add('Access role', access);
  add('Stale (picture not current)', stale);
  add('Input open', inputOpen());
  add('Host codec', hostCodec);
  add('Host codecs', hostAdvertisedCodecs.length ? hostAdvertisedCodecs.join(', ') : '(unknown)');
  add('Host backend', hostBackend || '(unknown)');
  add('Encoder', activeEncoder || '(unknown)');
  add('Configured fps', configuredFps || '(unknown)');
  add('Bridge', rtcBridge ? `${rtcBridge.base} codec=${rtcBridge.codec}` : '(none)');
  add('PeerConnection', pc ? `${pc.connectionState}/${pc.iceConnectionState}` : '(none)');
  add('ICE servers', JSON.stringify(rtcConfig?.iceServers ?? []));
  const videoSize = video.videoWidth && video.videoHeight ? `${video.videoWidth}×${video.videoHeight}` : '(no video)';
  add('Video element', `${videoSize} hidden=${video.hidden} readyState=${video.readyState}`);
  add('Canvas', `${canvas.width}×${canvas.height}`);
  add('Stats', JSON.stringify(stats));
  if (lastProbe) lines.push(`Last probe: ${JSON.stringify(lastProbe)}`);
  add('User agent', navigator.userAgent);
  return lines.join('\n');
}
/** Copies the report, and shows it selectable when the clipboard is unavailable. */
async function copyDiagnostics() {
  const text = diagnosticsText();
  const box = document.querySelector('#diag-text') as HTMLTextAreaElement | null;
  let copied = false;
  try {
    await navigator.clipboard?.writeText(text);
    copied = !!navigator.clipboard;
  } catch {
    copied = false;
  }
  if (box) {
    box.value = copied ? `${text}\n\n(copied to the clipboard)` : text;
    box.hidden = false;
    box.focus();
    box.select();
  }
  setStatus(copied ? 'Diagnostics copied' : 'Diagnostics shown · select and copy');
}
/** Paints the node status block inside the connection panel. */
function renderNodeStatus(extra?: { label: string; value: string; warn?: boolean }) {
  const host = document.querySelector('#node-status');
  if (!host) return;
  const rows = nodeStatusRows();
  if (extra) rows.push(extra);
  if (typeof document.createElement !== 'function' || !host.replaceChildren) {
    host.textContent = rows.map((r) => `${r.label}: ${r.value}`).join('\n');
    return;
  }
  host.replaceChildren(...rows.map((row) => {
    const line = document.createElement('div');
    line.className = row.warn ? 'row warn' : 'row';
    const key = document.createElement('span');
    key.className = 'k';
    key.textContent = row.label;
    const value = document.createElement('span');
    value.className = 'v';
    value.textContent = row.value;
    line.append(key, value);
    return line;
  }));
}
/** Explains a WebSocket-only picture, so a degraded link is never silent. */
function transportNote(): string {
  if (isRtcActive()) return '';
  if (!rtcOffered) return rtcBridge ? 'bridge found, stream still on WebSocket' : 'engine has no WebRTC; no desk bridge';
  if (probeNote) return probeNote;
  if (transport.rtcProbe === 'probing') return 'probing WebRTC…';
  return '';
}
/** Paints the labelled statistics panel. */
function renderHud(fps: number, mbps: number, metrics: string) {
  const live = isRtcActive();
  const width = live ? video.videoWidth || rtcWidth || canvas.width : canvas.width;
  const height = live ? video.videoHeight || rtcHeight || canvas.height : canvas.height;
  const rows = hudRows({
    transport: transportLabel(),
    transportNote: transportNote(),
    codec: hostCodec,
    encoder: activeEncoder ?? undefined,
    transfer: activeTransferTier === null ? undefined : String(activeTransferTier),
    width, height,
    hostFps: configuredFps,
    drawnFps: fps,
    mbps,
    latency: isRtcActive() && rtcLatency ? rtcLatency : latency.report(),
    metrics,
  });
  const hud = document.querySelector('#hud')!;
  // Test harnesses stub a minimal document; the plain "label: value" form still carries
  // the same facts, so the panel degrades instead of throwing there.
  if (typeof document.createElement !== 'function' || !hud.replaceChildren) {
    hud.textContent = rows.map((row) => `${row.label}: ${row.value}`).join('\n');
    return;
  }
  hud.replaceChildren(...rows.map((row) => {
    const line = document.createElement('div');
    line.className = row.warn ? 'row warn' : 'row';
    const key = document.createElement('span');
    key.className = 'k';
    key.textContent = row.label;
    const value = document.createElement('span');
    value.className = 'v';
    value.textContent = row.value;
    line.append(key, value);
    return line;
  }));
}
/**
 * Reads the host-side numbers that only make sense as a continuous series.
 *
 * loadCapabilities() also runs one-off UI work (probing RTC, applying the control state);
 * repeating that every second would re-trigger those side effects, so this deliberately
 * fetches only the parts that describe the host's own condition. The encoder frame counter
 * becomes a rate here: that is the one host number that can tell a stalled encoder apart
 * from a stalled network.
 */
/**
 * Picks the lane the viewer is actually decoding.
 *
 * The engine keeps one capture-and-encode lane per configured codec, and only the lane the
 * viewer negotiated carries frames. Reading the first lane instead of the active one is a
 * silent zero: a host that is plainly encoding would report no captures and no frames, which
 * is exactly the wrong conclusion for a diagnostic tool.
 */
function pickHostLane(lanes: unknown): Record<string, unknown> | null {
  if (!Array.isArray(lanes) || lanes.length === 0) return null;
  const usable = lanes.filter((lane) => lane && typeof lane === 'object') as Record<string, unknown>[];
  if (usable.length === 0) return null;
  // Someone decoding a lane is the strongest evidence that it is the one serving this viewer;
  // the codec name is a weaker guess, since the engine labels its lanes and the viewer may
  // have negotiated a different one than the first lane it was offered.
  const serving = usable.find((lane) => Number(lane.subscribers) > 0);
  if (serving) return serving;
  const byCodec = usable.find((lane) => lane.codec === hostCodec);
  return byCodec ?? usable[0];
}

let hostStatsInFlight = false;
function refreshHostStats(): void {
  if (access !== 'owner' || !ready || hostStatsInFlight) return;
  hostStatsInFlight = true;
  const sentAt = performance.now();
  fetch('/capabilities', { cache: 'no-store', redirect: 'error', headers: authHeaders() })
    .then((response) => (response.ok ? response.json() : null))
    .then((data) => {
      const receivedAt = performance.now();
      if (Number.isFinite(data?.clock_us)) clockOffset = clockSync(data.clock_us, sentAt, receivedAt);
      // 必须读 viewer 实际在用的那条 lane。引擎给每条码道各开一条采集编码链，
      // 取 lanes[0] 会读到另一条空转 lane 的计数器（实测：hevc encoded=0、
      // h264 encoded=375），于是宿主侧数据全是零，看起来像编码器没在工作。
      const lane = pickHostLane(data?.lanes);
      if (lane) hostPipeline = { captureMs: Number(lane.capture_ms) || 0, encodeMs: (Number(lane.convert_ms) || 0) + (Number(lane.encode_ms) || 0) };
      const encodedTotal = Number(lane?.encoded);
      // 用请求发起时刻而不是响应到达时刻：并发或重试时两次响应可能几乎同时落地，
      // 以到达时间算 elapsed 会逼近 0，把帧数增量放大成荒谬的速率（实测出现过 1666 fps）。
      const sampledAt = sentAt;
      const elapsed = (sampledAt - tracePrevious.encodedAt) / 1000;
      if (Number.isFinite(encodedTotal) && tracePrevious.encodedAt > 0 && elapsed >= 0.5) {
        const produced = encodedTotal - tracePrevious.encodedTotal;
        // 计数器只在引擎重启后回落；回落说明这是新会话，重新取基线而不是当成负增量。
        if (produced >= 0) {
          hostFpsMeasured = Math.round((produced / elapsed) * 10) / 10;
        }
      }
      if (Number.isFinite(encodedTotal) && (tracePrevious.encodedAt === 0 || elapsed >= 0.5)) {
        tracePrevious.encodedTotal = encodedTotal;
        tracePrevious.encodedAt = sampledAt;
      }
    })
    .catch(() => {})
    .finally(() => { hostStatsInFlight = false; });
}

function loadCapabilities() {
  if (access !== 'owner') return;
  const sentAt = performance.now();
  const sentToken = !!accessToken;
  fetch('/capabilities', { cache: 'no-store', redirect: 'error', headers: authHeaders() })
    .then((response) => {
      if (response.ok && !sentToken && !proxied && access === 'owner') retireTokenUi();
      return response.ok ? response.json() : null;
    })
    .then((data) => {
      const receivedAt = performance.now();
      if (Number.isFinite(data?.clock_us)) clockOffset = clockSync(data.clock_us, sentAt, receivedAt);
      const lane = Array.isArray(data?.lanes) ? data.lanes[0] : null;
      if (lane) hostPipeline = { captureMs: Number(lane.capture_ms) || 0, encodeMs: (Number(lane.convert_ms) || 0) + (Number(lane.encode_ms) || 0) };
      if (Number.isFinite(data?.fps) && data.fps > 0) configuredFps = data.fps;
      if (typeof data?.encoder === 'string') activeEncoder = data.encoder;
      if (typeof data?.backend === 'string') hostBackend = data.backend;
      if (!panels.connection.hidden) renderNodeStatus();
      if (typeof data?.transfer_tier === 'string' || typeof data?.transfer_tier === 'number') activeTransferTier = data.transfer_tier;
      clipboardAvailable = data?.clipboard === true;
      rtcOffered = data?.rtc === true;
      // The engine may have been built without WebRTC while the desk bridge is right
      // there, so an absent engine offer is not the end of the question.
      if (!rtcOffered) {
        void bridgeConfig().then((bridge) => {
          if (!bridge?.enabled) return;
          rtcOffered = true;
          maybeProbeRtc();
        }).catch(() => {});
      }
      applyTarget(targetOSFromBackend(data?.backend));
      applyControl();
      maybeProbeRtc();
    })
    .catch(() => {});
}
function startHud() {
  clearInterval(hudTimer);
  const gen = ++hudGeneration;
  let previousTime = performance.now(),
    previousDrawn = stats.drawn,
    previousBytes = stats.bytes,
    previousCpu: number | undefined,
    previousCpuTime = 0,
    metrics = METRICS_UNAVAILABLE;
  hudTimer = setInterval(async () => {
    if (isRtcActive()) {
      await sampleRtc();
      if (gen !== hudGeneration || document.hidden) return;
    }
    syncLinks();
    refreshHostStats();
    void sampleTrace().catch(() => { /* 诊断不能影响串流 */ });
    const now = performance.now(), seconds = Math.max((now - previousTime) / 1000, 0.001);
    const fps = (stats.drawn - previousDrawn) / seconds;
    const mbps = (stats.bytes - previousBytes) * 8 / seconds / 1_000_000;
    renderHud(fps, mbps, metrics);
    previousTime = now;
    previousDrawn = stats.drawn;
    previousBytes = stats.bytes;
    if (access === 'owner' && !metricsRequest && !document.querySelector('#stats')!.hidden) {
      const controller = metricsRequest = new AbortController();
      const timer = setTimeout(() => controller.abort(), 2000);
      fetch('/metrics', { cache: 'no-store', signal: controller.signal, redirect: 'error', headers: authHeaders() })
        .then((response) => {
          if (!response.ok) throw new Error('Metrics unavailable');
          return response.json();
        })
        .then((data) => {
          const time = performance.now();
          if (![data.usage_usec, data.memory_current, data.inactive_file].every((n) => Number.isFinite(n) && n >= 0)) {
            throw new Error('Invalid metrics');
          }
          const cpu = previousCpu !== undefined && data.usage_usec >= previousCpu && time > previousCpuTime
            ? `${((data.usage_usec - previousCpu) / ((time - previousCpuTime) * 1000) * 100).toFixed(1)}%`
            : 'unavailable';
          const ram = (Math.max(0, data.memory_current - data.inactive_file) / 1048576).toFixed(1);
          metrics = `Cgroup CPU (one core): ${cpu} · Cgroup RAM: ${ram} MiB`;
          previousCpu = data.usage_usec;
          previousCpuTime = time;
        })
        .catch(() => {
          metrics = METRICS_UNAVAILABLE;
          previousCpu = undefined;
        })
        .finally(() => {
          clearTimeout(timer);
          if (metricsRequest === controller) metricsRequest = null;
        });
    }
  }, 1000);
}
document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    hudGeneration++;
    clearInterval(hudTimer);
    metricsRequest?.abort();
    metricsRequest = null;
    renderHud(0, 0, METRICS_UNAVAILABLE);
    dispatchAudio({ type: 'hidden' });
    if (audio.video.state !== 'suspended') return;
    clearTimeout(deadline);
    abandonProbe('the page was hidden');
    setStatus(audioView(audio).status!);
  } else {
    startHud();
    dispatchAudio({ type: 'visible' });
    if (audio.video.state === 'resuming') setStatus(audioView(audio).status!);
  }
});
function checkAccess(current: number) {
  if (access !== 'owner') return;
  fetch('/capabilities', { cache: 'no-store', redirect: 'error', headers: authHeaders() })
    .then((response) => {
      if (response.status !== 401 || current !== epoch || proxied) return;
      clearTimeout(retryTimer);
      setExpanded(true);
      showPanel('connection', true);
      if (deskManaged) {
        // The device credential belongs to desk; a person cannot supply it and must not
        // be asked. Report the node state and how to restore the session instead.
        setStatus('Session ended · sign in to desk again');
        renderNodeStatus({ label: 'Action', value: 'reload after signing in to desk', warn: true });
        return;
      }
      // Standalone engine: nobody else holds the credential, so the page is the only
      // place it can come from. desk-managed pages returned above.
      setStatus(accessToken ? 'Access token rejected' : 'Access token required');
      const tokenInput = document.querySelector('#access-token') as HTMLInputElement | null;
      const tokenLabel = document.querySelector('#token-label') as HTMLElement | null;
      if (tokenInput) tokenInput.hidden = false;
      if (tokenLabel) tokenLabel.hidden = false;
      renderNodeStatus({ label: 'Access', value: 'device token required', warn: true });
      if (tokenInput) tokenInput.focus();
    })
    .catch(() => {});
}
function stored(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch (error) {
    return null;
  }
}
function store(key: string, value: string) {
  try {
    localStorage.setItem(key, value);
  } catch (error) {}
}
const scaleButtons: Record<string, Element> = {
  fit: document.querySelector('[data-scale="fit"]')!,
  actual: document.querySelector('[data-scale="actual"]')!,
  sharp: document.querySelector('[data-scale="sharp"]')!,
};
let scaleMode = stored('relay.scale') === 'actual' ? 'actual' : 'fit', sharpPixels = stored('relay.sharp') === '1', dprQuery: MediaQueryList | undefined;
function syncSize() {
  if (scaleMode !== 'actual') {
    canvas.style.width = canvas.style.height = '';
    return;
  }
  const ratio = window.devicePixelRatio || 1;
  canvas.style.width = `${canvas.width / ratio}px`;
  canvas.style.height = `${canvas.height / ratio}px`;
}
function applyScale() {
  document.body.classList.toggle('actual', scaleMode === 'actual');
  canvas.style.imageRendering = sharpPixels ? 'pixelated' : '';
  scaleButtons.fit.setAttribute('aria-pressed', String(scaleMode === 'fit'));
  scaleButtons.actual.setAttribute('aria-pressed', String(scaleMode === 'actual'));
  scaleButtons.sharp.setAttribute('aria-pressed', String(sharpPixels));
  syncSize();
  renderCursor();
}
function setScale(mode: string) {
  scaleMode = mode === 'actual' ? 'actual' : 'fit';
  store('relay.scale', scaleMode);
  applyScale();
}
function toggleSharp() {
  sharpPixels = !sharpPixels;
  store('relay.sharp', sharpPixels ? '1' : '0');
  applyScale();
}
function watchDpr() {
  syncSize();
  dprQuery?.removeEventListener?.('change', watchDpr);
  dprQuery = window.matchMedia?.(`(resolution: ${window.devicePixelRatio || 1}dppx)`);
  dprQuery?.addEventListener?.('change', watchDpr);
}
window.addEventListener('resize', watchDpr);
const metaButton = document.querySelector('#meta-ctrl')!;
/** Names the Meta key the way the target desktop does and records the current swap state. */
function applyMeta() {
  const label = metaToggleLabel(targetOS);
  metaButton.textContent = label;
  metaButton.setAttribute('aria-pressed', String(metaAsCtrl));
  metaButton.setAttribute('aria-label', `Swap Meta and Control keys (${label})`);
  metaButton.setAttribute('title', label);
}
function toggleMeta() {
  release();
  metaAsCtrl = !metaAsCtrl;
  store('relay.metaCtrl', metaAsCtrl ? '1' : '0');
  applyMeta();
}
const toolbar = document.querySelector('#toolbar')!,
  toggle = document.querySelector('#toolbar-toggle')!,
  actions = document.querySelector('#toolbar-actions')!,

  panels: Record<string, HTMLElement> = { keys: document.querySelector('#keys-panel')!, connection: document.querySelector('#connection-panel') as HTMLElement };
panels.scale = document.querySelector('#scale-panel') as HTMLElement;
panels.clipboard = document.querySelector('#clipboard-panel') as HTMLElement;
panels.audio = document.querySelector('#audio-panel') as HTMLElement;
/** Relabels the keys panel for the target desktop; unknown keeps the static labels the page ships with. */
function applyShortcutLabels() {
  const buttons = panels.keys.querySelectorAll?.('[data-hold],[data-keys]');
  if (!buttons) return;
  for (const button of buttons) {
    const element = button as HTMLElement;
    const hold = element.dataset.hold;
    const combination = hold ? [hold] : (element.dataset.keys ?? '').split('+').filter(Boolean);
    if (!combination.length) continue;
    const label = shortcutLabel(targetOS, combination);
    element.textContent = label;
    element.setAttribute('title', label);
    element.setAttribute('aria-label', hold ? `Hold ${label}` : label);
  }
}
/**
 * Adopts the desktop /capabilities reports: rewrites the shortcut hints and, unless
 * the user stored a choice, infers the Meta/Control swap. Unknown leaves both alone.
 */
function applyTarget(next: TargetOS) {
  targetOS = next;
  if (next !== 'unknown' && stored('relay.metaCtrl') === null) metaAsCtrl = defaultMetaAsCtrl(macos(), next);
  applyMeta();
  applyShortcutLabels();
}
function showPanel(name: string | null, open = panels[name!]?.hidden) {
  for (const [key, panel] of Object.entries(panels)) {
    panel.hidden = !(key === name && open);
    toolbar.querySelector(`[data-action="${key}"]`)!.setAttribute('aria-expanded', String(!panel.hidden));
  }
}
function setExpanded(open: boolean) {
  actions.hidden = !open;
  toolbar.classList.toggle('open', open);
  toggle.setAttribute('aria-expanded', String(open));
  if (!open) showPanel(null);
}
function applyControl() {
  const button = actions.querySelector('[data-action="control"]') as HTMLElement;
  button.hidden = access === 'watch';
  const label = viewOnly ? 'Take control' : 'Release control';
  button.setAttribute('aria-pressed', String(!viewOnly));
  button.setAttribute('aria-label', label);
  button.setAttribute('title', label);
  const clipboard = actions.querySelector('[data-action="clipboard"]') as HTMLElement;
  clipboard.hidden = viewOnly || !clipboardAvailable || !navigator.clipboard;
  if (clipboard.hidden && !panels.clipboard.hidden) showPanel(null);
  const input = viewOnly ? 'viewing' : 'controlling';
  if (audio.input !== input) dispatchAudio({ type: 'input', input });
}
/** True when control can move without renegotiating: the peer connection already carries input. */
function canSwapControlLive(): boolean {
  return transport.state === 'rtc-live' && Boolean(rtcSession) && Boolean(rtcBridge);
}
/**
 * Moves engine input ownership on a live peer connection.
 *
 * Taking or releasing control used to tear the session down and reconnect, which dropped the
 * transport back to WebSocket while it renegotiated. The peer connection itself does not care
 * about ownership, so only the bridge's engine dial has to change, and audio senders follow
 * through replaceTrack.
 */
function swapControlLive(next: boolean): void {
  release();
  viewOnly = next;
  takeRequested = !next;
  applyControl();
  routeMic();
  setStatus(liveLabel());
  const id = rtcSession!.split('/').pop();
  void fetch(`${rtcBridge!.base}/sessions/${id}/${next ? 'release' : 'claim'}`, {
    method: 'POST', cache: 'no-store', redirect: 'error', signal: AbortSignal.timeout(5000),
  }).catch(() => {});
}
function setViewOnly(next: boolean) {
  if (reconnectMode === 'grant-ended' || viewOnly === next || (access === 'watch' && !next)) return;
  if (canSwapControlLive()) {
    swapControlLive(next);
    return;
  }
  release();
  viewOnly = next;
  takeRequested = !next;
  applyControl();
  connect();
}
function syncStatus() {
  const text = status.textContent ?? '';
  // The link lights carry the状态；the text only labels the toolbar toggle.
  toggle.setAttribute('title', text);
  toggle.setAttribute('aria-label', `Viewer controls: ${text}`);
}
new MutationObserver(syncStatus).observe(status, { childList: true, characterData: true, subtree: true });
syncStatus();
toggle.addEventListener('click', () => setExpanded(actions.hidden));
/** Downloads a canvas as a PNG named with the local time. */
function saveScreenshot(source: HTMLCanvasElement) {
  source.toBlob((blob) => {
    if (!blob) return;
    const link = document.createElement('a');
    link.href = URL.createObjectURL(blob);
    link.download = `desktop-${new Date().toISOString().replace(/[:.]/g, '-')}.png`;
    link.click();
    setTimeout(() => URL.revokeObjectURL(link.href), 1000);
  }, 'image/png');
}
/** Saves a screenshot of the WebRTC stream, which never lands on the screen canvas. */
function saveRtcScreenshot() {
  const frame = document.createElement('canvas');
  frame.width = video.videoWidth;
  frame.height = video.videoHeight;
  frame.getContext('2d')!.drawImage(video, 0, 0);
  saveScreenshot(frame);
}
const toolbarActions: Record<string, (button: Element) => void> = {
  fullscreen: () => (document.fullscreenElement ? document.exitFullscreen() : document.documentElement.requestFullscreen())
    .catch(() => {}),
  scale: () => showPanel('scale'),
  clipboard: () => showPanel('clipboard'),
  keys: () => showPanel('keys'),
  audio: () => showPanel('audio'),
  connection: () => {
    renderNodeStatus();
    showPanel('connection');
  },
  screenshot: () => (isRtcActive() && video.videoWidth ? saveRtcScreenshot() : saveScreenshot(canvas)),
  control: () => setViewOnly(!viewOnly),
  stats: (button) => {
    const panel = document.querySelector('#stats')!;
    panel.hidden = !panel.hidden;
    button.setAttribute('aria-pressed', String(!panel.hidden));
  },
};
actions.addEventListener('click', (e) => {
  const button = (e.target as Element).closest('[data-action]');
  if (button) toolbarActions[(button as HTMLElement).dataset.action!](button);
});
document.addEventListener('fullscreenchange', () => {
  const fullscreen = Boolean(document.fullscreenElement);
  toolbar.querySelector('[data-action="fullscreen"]')!.setAttribute('aria-pressed', String(fullscreen));
  const keyboard = (navigator as Navigator & { keyboard?: { lock(codes: string[]): Promise<void>; unlock(): void } }).keyboard;
  if (fullscreen) keyboard?.lock(['Escape']).catch(() => {});
  else keyboard?.unlock();
});
panels.clipboard.addEventListener('click', (e) => {
  const button = (e.target as Element).closest('[data-clipboard]') as HTMLElement | null;
  if (!button) return;
  const pull = button.dataset.clipboard === 'pull';
  const current = clipboardEpoch;
  if (!pull) settleAwaitingCopy(false);
  const done = pull ? pullRemoteClipboard(true) : navigator.clipboard.readText().then(async (text) => {
    if (current === clipboardEpoch && !await writeRemoteClipboard(text)) throw new Error('rejected');
  });
  done.then(
    () => { if (current === clipboardEpoch) showPanel(null); },
    () => { if (current === clipboardEpoch) setStatus(pull ? 'Could not copy the remote clipboard' : 'Could not send the clipboard'); },
  );
  focusSurface();
});
panels.scale.addEventListener('click', (e) => {
  const button = (e.target as Element).closest('[data-scale]');
  if (!button) return;
  if ((button as HTMLElement).dataset.scale === 'sharp') toggleSharp();
  else setScale((button as HTMLElement).dataset.scale!);
});
function keepCanvasFocus(e: Event) {
  if ((e.target as Element).closest('[data-hold]') || (e.target as Element).closest('[data-keys]') || (e.target as Element).closest('#meta-ctrl')) e.preventDefault();
}
panels.keys.addEventListener('pointerdown', keepCanvasFocus);
panels.keys.addEventListener('mousedown', keepCanvasFocus);
panels.keys.addEventListener('click', (e) => {
  if ((e.target as Element).closest('#meta-ctrl')) {
    toggleMeta();
    focusSurface();
    return;
  }
  const hold = (e.target as Element).closest('[data-hold]');
  if (hold) {
    const code = keys[(hold as HTMLElement).dataset.hold!];
    if (!dropLatch(code) && holdKey(code)) {
      latched.set(code, hold);
      hold.setAttribute('aria-pressed', 'true');
    }
    focusSurface();
    return;
  }
  const button = (e.target as Element).closest('[data-keys]');
  if (!button) return;
  const codes = (button as HTMLElement).dataset.keys!.split('+').map((name) => keys[name]);
  const pressed: number[] = [];
  for (const code of codes) if (!latched.has(code) && holdKey(code)) pressed.push(code);
  for (const code of pressed.reverse()) releaseKey(code);
  if (codes.some((code) => code < 224)) releaseLatched();
  showPanel(null);
  focusSurface();
});
function replaceAccess(value: string, next: Access) {
  clipboardAvailable = false;
  accessToken = value;
  access = next;
  viewOnly = next === 'watch';
  takeRequested = false;
  reconnectMode = 'automatic';
  retry = 0;
  dispatchAudio({ type: 'session-reset' });
  applyControl();
  connect();
}
// 导出 trace 放在诊断面板里，而不是工具栏：它是一次性的排障动作，不属于每台设备
// 每个用户每天要看的控件，挤进工具栏会把手机上的一行挤成两行。
document.querySelector('#export-trace')?.addEventListener('click', () => {
  markTrace();
  exportTrace();
});
for (const id of ['#copy-diag', '#copy-diag-hud']) {
  (document.querySelector(id) as HTMLElement | null)?.addEventListener('click', () => { void copyDiagnostics(); });
}
panels.connection.addEventListener('submit', (e) => {
  e.preventDefault();
  const value = (document.querySelector('#access-token') as HTMLInputElement).value.trim();
  if (value && (!validToken(value) || !trustedPage)) {
    setStatus('Use a 64-character token over HTTPS or a localhost tunnel');
    return;
  }
  replaceAccess(value, 'owner');
});
audioMute.addEventListener('click', () => dispatchAudio({ type: 'output', choice: audioView(audio).output.muted === 'muted' ? 'on' : 'muted' }));
audioVolume.addEventListener('input', () => changeAudioSettings({ volume: Number(audioVolume.value) / 100 }));
audioBackground.addEventListener('change', () => changeAudioSettings({ background: audioBackground.checked ? 'continue' : 'pause' }));
micMute.addEventListener('click', () => dispatchAudio({ type: audio.mic.state === 'muted' ? 'mic-unmute' : 'mic-mute' }));
micBlock.addEventListener('click', () => dispatchAudio({ type: audio.mic.state === 'blocked' && audio.mic.by === 'user' ? 'mic-unblock' : 'mic-block' }));
micDevice.addEventListener('change', () => changeAudioSettings({ deviceId: micDevice.value }));
for (const [input, key] of micProcessing) input.addEventListener('change', () => changeAudioSettings({ [key]: input.checked ? 'on' : 'off' } as Partial<Omit<AudioSettings, 'output' | 'mic'>>));
audioPill.addEventListener('click', () => {
  if (audioView(audio).output.pill === 'unmute') dispatchAudio({ type: 'output', choice: 'on' });
  focusSurface();
});
micPill.addEventListener('click', () => {
  dispatchAudio({ type: audio.mic.state === 'failed' ? 'mic-retry' : 'mic-allow' });
  focusSurface();
});
for (const name of ['pointerdown', 'keydown']) {
  window.addEventListener(name, () => { if (audio.autoplay !== 'allowed') dispatchAudio({ type: 'gesture' }); }, true);
}
(globalThis as any).navigator?.mediaDevices?.addEventListener?.('devicechange', refreshDevices);
watchMicPermission();
// ?debug=1 exposes transport internals so an end-to-end test can assert on the link
// state instead of scraping the HUD text.
if (new URLSearchParams(location.search).get('debug') === '1') {
  (globalThis as any).__relayDebug = () => ({
    transport, probeNote, rtcOffered, proxied, bridge: rtcBridge,
    audioVideo: audio.video.state, access, lastProbe,
  });
}
(globalThis as any).__relayDebugNote = () => lastProbe;
if (!document.hidden) startHud();
initStaleUi();
applyScale();
applyMeta();
applyControl();
watchDpr();
renderAudio();
connectWhenAudioReady(epoch, connect);
audioSupport?.then(() => {
  const connection = pendingAudioConnection;
  pendingAudioConnection = undefined;
  if (connection?.epoch === epoch) connection.open();
});

export { socket, capsLock, connect, reset, setScale, setViewOnly, toggleSharp, watchDpr, toggleMeta, replaceAccess };
