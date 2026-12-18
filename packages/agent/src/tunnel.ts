import net from 'node:net';
import WebSocket from 'ws';
import { FrameDecoder, FrameType, encodeFrame, parseControl, type AgentHello, type TunnelFrame, type ConnectionRecord, type RosterMessage } from '@fde2e/desk-shared';
import type { Logger } from './log.js';
import { rewriteRequestHead } from './rewrite.js';

const HIGH_WATER = 8 * 1024 * 1024;
const LOW_WATER = 1024 * 1024;
const PING_INTERVAL = 25_000;
const MAX_BACKOFF = 30_000;

export interface TunnelOptions {
  serverUrl: string;
  deviceToken: string;
  enginePort: number;
  /** desk-rtc 监听的端口；/__rtc/* 请求转发到这里，其它请求仍走 engine。 */
  rtcPort?: number;
  getEngineToken: () => string | null;
  hello: AgentHello;
  log: Logger;
  onFatal?: (message: string) => void;
  /** 暂停自动重连：为 true 时拒绝不带 force 的新连接。 */
  paused?: boolean;
  /** 暂停状态变化时回调（供持久化与上报）。 */
  onPausedChange?: (paused: boolean) => void;
  onCommand?: (action: 'pause' | 'resume') => Promise<void> | void;
  rtcSessions?: () => Promise<Array<{ id: string; viewerId?: string; codec: string; ip: string | null; userAgent: string | null; openedAt: number }>>;
}


/** 一条隧道流的可展示身份。 */
export interface StreamMeta {
  id: number;
  /** rtc 表示 WebRTC 信令与会话，video 表示 WS 视频流，其它是普通请求。 */
  kind: "rtc" | "video" | "other";
  method: string;
  path: string;
  /** 来源 IP（relay 注入）。 */
  ip: string | null;
  userAgent: string | null;
  viewerId: string | null;
  openedAt: number;
}

/** 连接清单快照。 */
export interface RosterSnapshot {
  connections: StreamMeta[];
  paused: boolean;
}

interface StreamState {
  socket: net.Socket | null;
  pending: Buffer[];
  closed: boolean;
  pumpPaused: boolean;
  /** 这条流的元数据：连接清单要展示的「谁在连」全部来自这里。 */
  meta: StreamMeta;
  /** The relay closed the request body before the upstream socket finished connecting. */
  endAfterFlush: boolean;
}

export class TunnelClient {
  private ws: WebSocket | null = null;
  private stopped = false;
  private decoder = new FrameDecoder();
  private streams = new Map<number, StreamState>();
  private attempt = 0;
  private reconnectTimer: NodeJS.Timeout | null = null;
  private pingTimer: NodeJS.Timeout | null = null;
  private missedPongs = 0;
  private connectedOnce = false;
  private rosterTimer: NodeJS.Timeout | null = null;
  private rosterInFlight = false;
  private rosterDirty = false;
  private reportedCount = 0;
  private commands = Promise.resolve();

  constructor(private readonly options: TunnelOptions) {}

  get connected(): boolean {
    return this.ws?.readyState === WebSocket.OPEN;
  }

  /** The engine may be restarted on the same port with a rotated token. */
  setEnginePort(port: number): void {
    this.options.enginePort = port;
  }

  /** A restarted bridge binds a different port; undefined falls back to the engine. */
  setRtcPort(port: number | undefined): void {
    this.options.rtcPort = port;
  }

  start(): void {
    this.stopped = false;
    this.connect();
  }

  stop(): void {
    this.stopped = true;
    if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
    if (this.pingTimer) { clearInterval(this.pingTimer); this.pingTimer = null; }
    if (this.rosterTimer) { clearInterval(this.rosterTimer); this.rosterTimer = null; }
    this.cleanupStreams();
    this.ws?.close();
    this.ws = null;
  }

  private connect(): void {
    if (this.stopped) return;
    const { log } = this.options;
    const url = `${this.options.serverUrl.replace(/^http/, 'ws')}/agent`;
    const ws = new WebSocket(url, {
      headers: { authorization: `Bearer ${this.options.deviceToken}`, 'user-agent': `fde2e-desk/${process.platform}` },
      handshakeTimeout: 20_000,
    });
    this.ws = ws;
    this.decoder.reset();

    ws.on('open', () => {
      this.attempt = 0;
      this.missedPongs = 0;
      if (!this.connectedOnce) log.info('已连接到 relay，等待控制请求');
      this.connectedOnce = true;
      ws.send(JSON.stringify(this.options.hello));
      void this.sendRoster();
      if (this.rosterTimer) clearInterval(this.rosterTimer);
      this.rosterTimer = setInterval(() => void this.sendRoster(), 2000);
      this.pingTimer = setInterval(() => {
        if (this.missedPongs >= 2) { ws.terminate(); return; }
        this.missedPongs += 1;
        try { ws.ping(); } catch { /* ignore */ }
      }, PING_INTERVAL);
    });

    ws.on('pong', () => { this.missedPongs = 0; });

    ws.on('message', (data: WebSocket.RawData, isBinary: boolean) => {
      if (!isBinary) {
        const message = parseControl(toBuffer(data).toString('utf8'));
        if (message?.type === 'command') {
          this.commands = this.commands.then(async () => {
            if (this.ws === ws) await this.applyCommand(ws, message.id, message.action);
          }).catch(error => log.warn('控制命令失败 ' + error.message));
        }
        return;
      }
      for (const frame of this.decoder.push(toBuffer(data))) this.handleFrame(frame);
    });

    ws.on('unexpected-response', (_request, response) => {
      if (response.statusCode === 401) {
        this.fatal('设备凭据被 relay 拒绝（401）。请在控制台重新注册此设备。');
      }
    });

    ws.on('error', (error) => { log.debug(`tunnel socket error: ${error.message}`); });

    ws.on('close', (code, reason) => {
      if (this.pingTimer) { clearInterval(this.pingTimer); this.pingTimer = null; }
      if (this.rosterTimer) { clearInterval(this.rosterTimer); this.rosterTimer = null; }
      this.cleanupStreams();
      if (this.ws !== ws) return;
      this.ws = null;
      if (this.stopped) return;
      if (code === 1008) { this.fatal(`relay 关闭了连接: ${reason || 'policy violation'}`); return; }
      if (this.connectedOnce) log.warn(`与 relay 的连接断开 (${code})，准备重连…`);
      this.scheduleReconnect();
    });
  }

  private fatal(message: string): void {
    this.stopped = true;
    if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
    this.cleanupStreams();
    if (this.options.onFatal) this.options.onFatal(message);
    else throw new Error(message);
  }

  private scheduleReconnect(): void {
    const delay = Math.min(MAX_BACKOFF, 1000 * 2 ** Math.min(this.attempt, 5)) + Math.floor(Math.random() * 400);
    this.attempt += 1;
    this.reconnectTimer = setTimeout(() => this.connect(), delay);
  }

  private cleanupStreams(): void {
    for (const stream of this.streams.values()) {
      stream.closed = true;
      stream.socket?.destroy();
    }
    this.streams.clear();
  }

  private send(type: number, streamId: number, payload?: Buffer | string): void {
    const ws = this.ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    ws.send(encodeFrame(type as 1, streamId, payload));
  }

  private handleFrame(frame: TunnelFrame): void {
    const streamId = frame.streamId;
    switch (frame.type) {
      case FrameType.Open: this.openStream(streamId, frame.payload); break;
      case FrameType.Data: this.writeToEngine(streamId, frame.payload); break;
      case FrameType.End: this.endStream(streamId); break;
      case FrameType.Close: this.closeStream(streamId); break;
      case FrameType.Error: this.options.log.warn(`relay stream ${streamId}: ${frame.payload.toString('utf8')}`); break;
      default: break;
    }
  }

  private openStream(streamId: number, rawHead: Buffer): void {
    const [requestLine = ''] = rawHead.toString('latin1').split('\r\n', 1);
    const rawTargetPath = ((requestLine.split(' ')[1] ?? '/').split('?')[0] ?? '/');
    // 本地状态端点必须绕过暂停门禁：被拦住的 viewer 正是靠它查「为什么被拦」。
    if (rawTargetPath === '/__desk/state') {
      this.replyLocal(streamId, { paused: this.options.paused === true, connections: this.reportedCount });
      return;
    }
    if (rawTargetPath === '/__rtc/sessions') {
      this.replyLocal(streamId, { error: 'not_found' }, '404 Not Found');
      return;
    }
    // 暂停只约束「自动」重连：带 force=1 的人工重连永远放行，否则管理端会把自己锁在门外。
    if (this.options.paused === true) {
      const target = (requestLine.split(' ')[1] ?? '/');
      const forced = isForcedRetry(target);
      const path = target.split('?')[0] ?? '/';
      const allowedDuringPause = path === '/__rtc/viewer' || (path.startsWith('/__rtc/sessions/') && path.endsWith('/stats')) ||
        requestLine.startsWith('DELETE ') && path.startsWith('/__rtc/sessions/');
      if (!forced && !allowedDuringPause) {
        this.send(FrameType.Error, streamId, 'reconnect_paused');
        this.options.log.debug(`stream #${streamId} rejected: reconnect paused`);
        return;
      }
    }
    const [method = 'GET', rawTarget = '/'] = requestLine.split(' ');
    const targetPath = (rawTarget.split('?')[0] ?? '/');
    const state: StreamState = {
      socket: null, pending: [], closed: false, pumpPaused: false, endAfterFlush: false,
      meta: {
        id: streamId,
        // 视频流是引擎的长连接 /stream；WebRTC 会话走 /__rtc/；其余按普通请求看待。
        kind: streamKind(targetPath),
        method,
        path: targetPath,
        ip: headerValue(rawHead, 'x-desk-client-ip') ?? headerValue(rawHead, 'x-forwarded-for'),
        userAgent: headerValue(rawHead, 'user-agent'),
        viewerId: headerValue(rawHead, 'x-desk-viewer-id'),
        openedAt: Date.now(),
      },
    };
    this.streams.set(streamId, state);
    void this.sendRoster();
    const useRtc = this.options.rtcPort !== undefined && targetPath.startsWith('/__rtc/');
    const upstreamPort = useRtc ? this.options.rtcPort! : this.options.enginePort;
    const head = rewriteRequestHead(targetPath === "/stream" ? stripRoutingQuery(rawHead) : rawHead, {
      token: useRtc ? null : this.options.getEngineToken(),
      hostOverride: `127.0.0.1:${upstreamPort}`,
      stripOrigin: true,
    });
    const socket = net.connect({ host: '127.0.0.1', port: upstreamPort });
    state.socket = socket;
    this.options.log.debug(`open stream #${streamId} -> ${useRtc ? 'rtc bridge' : 'engine'}`);
    socket.on('connect', () => {
      this.options.log.debug(`stream #${streamId} engine connected`);
      socket.write(head);
      for (const pending of state.pending) socket.write(pending);
      state.pending = [];
      // A bodyless request can be closed by the relay before the upstream connection is up.
      // Ending first would make the queued head a write-after-end and the request would never
      // reach the engine, so the close is replayed once the bytes are on their way.
      if (state.endAfterFlush) socket.end();
    });
    socket.on('data', (chunk) => {
      this.options.log.debug(`stream #${streamId} engine->client ${chunk.length}B`);
      this.send(FrameType.Data, streamId, chunk);
      if (this.ws && this.ws.bufferedAmount > HIGH_WATER && !state.pumpPaused) {
        state.pumpPaused = true;
        socket.pause();
        const resume = () => {
          if (state.closed) return;
          if (!this.ws || this.ws.readyState !== WebSocket.OPEN) { socket.destroy(); return; }
          if (this.ws.bufferedAmount <= LOW_WATER) { state.pumpPaused = false; socket.resume(); return; }
          setTimeout(resume, 25);
        };
        setTimeout(resume, 25);
      }
    });
    socket.on('end', () => this.send(FrameType.End, streamId));
    socket.on('close', () => {
      if (state.closed) return;
      state.closed = true;
      this.streams.delete(streamId);
      this.send(FrameType.Close, streamId);
      void this.sendRoster();
    });
    socket.on('error', (error) => {
      this.send(FrameType.Error, streamId, error.message);
      this.closeStream(streamId);
    });
  }

  /** Closes the upstream request body, in order with any bytes still queued for it. */
  private endStream(streamId: number): void {
    const state = this.streams.get(streamId);
    if (!state || state.closed) return;
    const socket = state.socket;
    if (!socket || socket.connecting || state.pending.length > 0) {
      state.endAfterFlush = true;
      return;
    }
    socket.end();
  }

  private writeToEngine(streamId: number, payload: Buffer): void {
    const state = this.streams.get(streamId);
    if (!state || state.closed) return;
    const socket = state.socket;
    if (!socket || socket.connecting || !socket.writable) { state.pending.push(payload); return; }
    if (!socket.write(payload) && this.ws) {
      const ws = this.ws;
      try { ws.pause(); } catch { /* older ws */ }
      socket.once('drain', () => { try { ws.resume(); } catch { /* ignore */ } });
    }
  }

  /**
   * 当前连接清单。
   *
   * 这是设备端唯一能看到全部连接的地方：relay 只看到一条 agent 隧道，数不出语义连接。
   * 同一 viewer 的视频流（/stream）与 RTC 会话（/__rtc/）归并成一条对外记录，
   * 否则用户看到的是「两个连接」，而实际只有一个人在接管。
   */
  roster(): RosterSnapshot {
    return {
      connections: [...this.streams.values()].map((state) => state.meta),
      paused: this.options.paused === true,
    };
  }

  private async sendRoster(): Promise<void> {
    const ws = this.ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    if (this.rosterInFlight) { this.rosterDirty = true; return; }
    this.rosterInFlight = true;
    try {
      const streams = [...this.streams.values()].map(({ meta }) => ({ ...meta }));
      const sessions = await this.options.rtcSessions?.() ?? [];
      const records = new Map<string, ConnectionRecord>();
      for (const stream of streams) {
        if (stream.kind !== 'video') continue;
        const id = stream.viewerId ? `viewer:${stream.viewerId}` : `ws:${stream.id}`;
        const record = records.get(id) ?? { id, role: 'viewer' as const, transports: [], ip: stream.ip, userAgent: stream.userAgent, openedAt: stream.openedAt, codec: null };
        const transport = 'ws';
        if (!record.transports.includes(transport)) record.transports.push(transport);
        records.set(id, record);
      }
      for (const session of sessions) {
        const id = session.viewerId ? `viewer:${session.viewerId}` : `rtc:${session.id}`;
        const record = records.get(id) ?? { id, role: 'viewer' as const, transports: [], ip: session.ip, userAgent: session.userAgent, openedAt: session.openedAt, codec: session.codec };
        if (!record.transports.includes('rtc')) record.transports.push('rtc');
        record.codec = session.codec;
        record.openedAt = Math.min(record.openedAt, session.openedAt);
        records.set(id, record);
      }
      const connections = [...records.values()].slice(0, 512).map((row) => ({ ...row,
        ip: row.ip?.slice(0, 128) ?? null, userAgent: row.userAgent?.slice(0, 512) ?? null }));
      const message: RosterMessage = { type: 'roster', connections, paused: this.options.paused === true, pausedUntil: null };
      if (ws === this.ws && ws.readyState === WebSocket.OPEN && !this.rosterDirty) {
        this.reportedCount = connections.length;
        ws.send(JSON.stringify(message));
      }
    } catch { /* The next report retries transient bridge failures. */ }
    finally {
      this.rosterInFlight = false;
      if (this.rosterDirty) { this.rosterDirty = false; void this.sendRoster(); }
    }
  }

  private async applyCommand(ws: WebSocket, id: string, action: 'pause' | 'resume'): Promise<void> {
    let ok = false;
    try {
      this.setPaused(action === 'pause');
      if (action === 'pause') {
        for (const streamId of [...this.streams.keys()]) {
          this.closeStream(streamId);
          this.send(FrameType.Close, streamId);
        }
        await this.options.onCommand?.(action);
      }
      ok = true;
    } catch (error) { this.options.log.warn('控制命令失败 ' + (error as Error).message); }
    void this.sendRoster();
    if (this.ws === ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify({ type: 'command-result', id, ok, paused: this.options.paused === true }));
    }
  }

  setPaused(paused: boolean): void {
    if (this.options.paused === paused) return;
    this.options.paused = paused;
    this.options.onPausedChange?.(paused);
  }

  /** 由设备端直接应答一条请求（不转发给引擎），用于状态查询这类本地事实。 */
  private replyLocal(streamId: number, body: unknown, status = '200 OK'): void {
    const payload = Buffer.from(JSON.stringify(body), 'utf8');
    const head = Buffer.from(
      'HTTP/1.1 ' + status + '\r\n' +
      'Content-Type: application/json; charset=utf-8\r\n' +
      'Content-Length: ' + payload.length + '\r\n' +
      'Cache-Control: no-store\r\n' +
      'Connection: close\r\n\r\n',
      'utf8',
    );
    this.send(FrameType.Data, streamId, head);
    this.send(FrameType.Data, streamId, payload);
    this.send(FrameType.Close, streamId);
  }

  private closeStream(streamId: number): void {
    const state = this.streams.get(streamId);
    if (!state) return;
    state.closed = true;
    state.socket?.destroy();
    this.streams.delete(streamId);
    void this.sendRoster();
  }
}

function toBuffer(data: WebSocket.RawData): Buffer {
  if (Buffer.isBuffer(data)) return data;
  if (Array.isArray(data)) return Buffer.concat(data);
  return Buffer.from(data as ArrayBuffer);
}


/** Preserve the order of engine flags when removing desk routing parameters. */
export function stripRoutingQuery(rawHead: Buffer): Buffer {
  const text = rawHead.toString('latin1');
  return Buffer.from(text.replace(/^([^ ]+ )([^ ?]+)\?([^ ]*)( HTTP\/)/, (_, method, path, query, protocol) => {
    const flags = query.split('&').filter((flag: string) => flag && !/^(force|viewer)=/.test(flag));
    return method + path + (flags.length ? '?' + flags.join('&') : '') + protocol;
  }), 'latin1');
}

export function isForcedRetry(rawTarget: string): boolean {
  const query = rawTarget.split('?')[1] ?? '';
  return query.split('&').some((part) => part === 'force=1');
}

/** 一条请求属于哪种连接。 */
export function streamKind(path: string): 'rtc' | 'video' | 'other' {
  if (path.startsWith('/__rtc/')) return 'rtc';
  if (path === '/stream') return 'video';
  return 'other';
}

/** 从原始请求头里取一个字段（大小写不敏感）。 */
function headerValue(rawHead: Buffer, name: string): string | null {
  const lines = rawHead.toString('latin1').split('\r\n');
  const lower = name.toLowerCase();
  for (const line of lines) {
    const idx = line.indexOf(':');
    if (idx === -1) continue;
    if (line.slice(0, idx).trim().toLowerCase() === lower) return line.slice(idx + 1).trim() || null;
  }
  return null;
}
