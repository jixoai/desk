import net from 'node:net';
import WebSocket from 'ws';
import { FrameDecoder, FrameType, encodeFrame, type AgentHello, type TunnelFrame } from '@fde2e/desk-shared';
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
}

interface StreamState {
  socket: net.Socket | null;
  pending: Buffer[];
  closed: boolean;
  pumpPaused: boolean;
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

  constructor(private readonly options: TunnelOptions) {}

  get connected(): boolean {
    return this.ws?.readyState === WebSocket.OPEN;
  }

  start(): void {
    this.stopped = false;
    this.connect();
  }

  stop(): void {
    this.stopped = true;
    if (this.reconnectTimer) { clearTimeout(this.reconnectTimer); this.reconnectTimer = null; }
    if (this.pingTimer) { clearInterval(this.pingTimer); this.pingTimer = null; }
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
      this.pingTimer = setInterval(() => {
        if (this.missedPongs >= 2) { ws.terminate(); return; }
        this.missedPongs += 1;
        try { ws.ping(); } catch { /* ignore */ }
      }, PING_INTERVAL);
    });

    ws.on('pong', () => { this.missedPongs = 0; });

    ws.on('message', (data: WebSocket.RawData, isBinary: boolean) => {
      if (!isBinary) return;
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
    const state: StreamState = { socket: null, pending: [], closed: false, pumpPaused: false, endAfterFlush: false };
    this.streams.set(streamId, state);
    const [requestLine = ''] = rawHead.toString('latin1').split('\r\n', 1);
    const targetPath = (requestLine.split(' ')[1] ?? '/').split('?')[0] ?? '/';
    const useRtc = this.options.rtcPort !== undefined && targetPath.startsWith('/__rtc/');
    const upstreamPort = useRtc ? this.options.rtcPort! : this.options.enginePort;
    const head = rewriteRequestHead(rawHead, {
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
    if (!socket || !socket.writable) { state.pending.push(payload); return; }
    if (!socket.write(payload) && this.ws) {
      const ws = this.ws;
      try { ws.pause(); } catch { /* older ws */ }
      socket.once('drain', () => { try { ws.resume(); } catch { /* ignore */ } });
    }
  }

  private closeStream(streamId: number): void {
    const state = this.streams.get(streamId);
    if (!state) return;
    state.closed = true;
    state.socket?.destroy();
    this.streams.delete(streamId);
  }
}

function toBuffer(data: WebSocket.RawData): Buffer {
  if (Buffer.isBuffer(data)) return data;
  if (Array.isArray(data)) return Buffer.concat(data);
  return Buffer.from(data as ArrayBuffer);
}
