import type net from 'node:net';
import type { RawData, WebSocket } from 'ws';
import {
  FrameDecoder, FrameType, encodeFrame, type AgentHello, type DeviceRecord, type TunnelFrame,
} from '@fde2e/desk-shared';
import type { Logger } from './log.js';

const HIGH_WATER = 8 * 1024 * 1024;
const LOW_WATER = 1024 * 1024;
const MAX_PENDING = 16 * 1024 * 1024;
const STALE_MS = 75_000;

interface StreamState {
  socket: net.Socket;
  pendingBytes: number;
  closed: boolean;
  pumpPaused: boolean;
}

function toBuffer(data: RawData): Buffer {
  if (Buffer.isBuffer(data)) return data;
  if (Array.isArray(data)) return Buffer.concat(data);
  return Buffer.from(data as ArrayBuffer);
}

/** 一条已认证的 agent 连接：承载该设备的全部浏览器 stream。 */
export class DeviceTunnel {
  private readonly decoder = new FrameDecoder();
  private readonly streams = new Map<number, StreamState>();
  private nextStreamId = 1;
  private disposed = false;
  private pingTimer: NodeJS.Timeout | null = null;
  private missedPongs = 0;
  lastSeenAt = Date.now();
  hello: Partial<AgentHello> = {};

  constructor(
    readonly device: DeviceRecord,
    private readonly ws: WebSocket,
    private readonly log: Logger,
    /** hello 到达时回调：设备自报的身份信息要落库，控制台才有版本可显示。 */
    private readonly onHello?: (hello: Partial<AgentHello>) => void,
    private readonly onControl?: (text: string) => void,
  ) {}

  start(): void {
    this.ws.on('message', (data: RawData, isBinary: boolean) => {
      this.lastSeenAt = Date.now();
      if (!isBinary) {
        try {
          const parsed = JSON.parse(data.toString()) as AgentHello;
          if (parsed?.type === 'hello') {
            this.hello = parsed;
            this.onHello?.(parsed);
          } else {
            this.onControl?.(toBuffer(data).toString('utf8'));
          }
        } catch { /* ignore malformed hello */ }
        return;
      }
      for (const frame of this.decoder.push(toBuffer(data))) this.onFrame(frame);
    });
    this.ws.on('pong', () => { this.missedPongs = 0; this.lastSeenAt = Date.now(); });
    this.ws.on('close', () => this.dispose());
    this.ws.on('error', (error) => this.log.debug(`agent socket error: ${error.message}`));
    this.pingTimer = setInterval(() => {
      if (this.missedPongs >= 2 || Date.now() - this.lastSeenAt > STALE_MS) { this.ws.terminate(); return; }
      this.missedPongs += 1;
      try { this.ws.ping(); } catch { /* ignore */ }
    }, 25_000);
  }

  get alive(): boolean {
    return !this.disposed && this.ws.readyState === 1;
  }

  terminate(): void { try { this.ws.terminate(); } catch { /* ignore */ } this.dispose(); }

  sendControl(value: unknown): boolean {
    if (!this.alive) return false;
    this.ws.send(JSON.stringify(value));
    return true;
  }

  /**
   * 用一条浏览器 TCP 连接开一个 tunnel stream。
   * 返回 streamId；若隧道已失效返回 null。
   */
  openStream(head: Buffer, socket: net.Socket, options: { readSocket?: boolean } = {}): number | null {
    if (!this.alive) return null;
    const streamId = this.nextStreamId++;
    if (this.nextStreamId > 0xfffffff0) this.nextStreamId = 1;
    const state: StreamState = { socket, pendingBytes: 0, closed: false, pumpPaused: false };
    this.streams.set(streamId, state);
    socket.setNoDelay(true);
    // A WebSocket upgrade carries its bytes on the raw socket, but a plain HTTP request is
    // read through the parsed IncomingMessage. Attaching both forwards every body byte twice
    // and the duplicate tail is what the upstream parser rejects.
    if (options.readSocket !== false) {
      socket.on('data', (chunk) => this.sendData(streamId, chunk));
      socket.on('end', () => this.sendEnd(streamId));
    }
    socket.on('close', () => this.closeStream(streamId));
    socket.on('error', () => this.closeStream(streamId));
    this.send(FrameType.Open, streamId, head);
    this.log.debug(`open stream #${streamId} ${head.subarray(0, head.indexOf('\r\n')).toString('latin1')}`);
    if (!this.ws || this.ws.readyState !== 1) { this.closeStream(streamId); return null; }
    return streamId;
  }

  sendData(streamId: number, payload: Buffer): void {
    const state = this.streams.get(streamId);
    if (!state || state.closed) return;
    this.send(FrameType.Data, streamId, payload);
    if (this.ws && this.ws.bufferedAmount > HIGH_WATER && !state.pumpPaused) {
      state.pumpPaused = true;
      state.socket.pause();
      const resume = () => {
        if (state.closed) return;
        if (!this.alive) { state.socket.destroy(); return; }
        if (this.ws.bufferedAmount <= LOW_WATER) { state.pumpPaused = false; state.socket.resume(); return; }
        setTimeout(resume, 25);
      };
      setTimeout(resume, 25);
    }
  }

  closeStream(streamId: number, notifyAgent = true): void {
    const state = this.streams.get(streamId);
    if (!state) return;
    state.closed = true;
    this.streams.delete(streamId);
    if (notifyAgent) this.send(FrameType.Close, streamId);
  }

  /** Ends the upstream request body for a stream fed from the parsed request. */
  endStream(streamId: number): void { this.sendEnd(streamId); }

  private sendEnd(streamId: number): void {
    const state = this.streams.get(streamId);
    if (!state || state.closed) return;
    this.send(FrameType.End, streamId);
  }

  private send(type: number, streamId: number, payload?: Buffer): void {
    if (!this.ws || this.ws.readyState !== 1) return;
    try { this.ws.send(encodeFrame(type as 1, streamId, payload)); } catch { /* 连接正在关闭 */ }
  }

  private onFrame(frame: TunnelFrame): void {
    const state = this.streams.get(frame.streamId);
    switch (frame.type) {
      case FrameType.Data: {
        this.log.debug(`data #${frame.streamId} ${frame.payload.length}B`);
        if (!state || state.closed) return;
        if (state.pendingBytes > MAX_PENDING) {
          this.log.warn(`stream ${frame.streamId} 缓冲超限，已关闭`);
          this.closeStream(frame.streamId);
          state.socket.destroy();
          return;
        }
        const ok = state.socket.write(frame.payload);
        if (!ok) {
          state.pendingBytes += frame.payload.length;
          state.socket.once('drain', () => { state.pendingBytes = 0; });
        }
        return;
      }
      case FrameType.End:
        state?.socket.end();
        return;
      case FrameType.Close:
        if (state) { state.closed = true; this.streams.delete(frame.streamId); state.socket.destroy(); }
        return;
      case FrameType.Error:
        this.log.warn(`agent stream ${frame.streamId}: ${frame.payload.toString('utf8')}`);
        if (frame.payload.toString('utf8') === 'reconnect_paused' && state && !state.closed) {
          state.closed = true;
          this.streams.delete(frame.streamId);
          const body = '{\"error\":\"reconnect_paused\"}';
          state.socket.end(`HTTP/1.1 409 Conflict\r\nContent-Type: application/json\r\nContent-Length: ${Buffer.byteLength(body)}\r\nConnection: close\r\n\r\n${body}`);
        }
        return;
      default:
        return;
    }
  }

  private dispose(): void {
    if (this.disposed) return;
    this.disposed = true;
    if (this.pingTimer) { clearInterval(this.pingTimer); this.pingTimer = null; }
    for (const state of this.streams.values()) {
      state.closed = true;
      state.socket.destroy();
    }
    this.streams.clear();
  }
}

export class TunnelManager {
  private readonly tunnels = new Map<string, DeviceTunnel>();

  constructor(private readonly log: Logger) {}

  register(tunnel: DeviceTunnel): void {
    const existing = this.tunnels.get(tunnel.device.id);
    if (existing && existing !== tunnel) existing.terminate();
    this.tunnels.set(tunnel.device.id, tunnel);
    this.log.info(`设备上线: ${tunnel.device.name} (${tunnel.device.slug})`);
  }

  unregister(tunnel: DeviceTunnel): void {
    if (this.tunnels.get(tunnel.device.id) === tunnel) {
      this.tunnels.delete(tunnel.device.id);
      this.log.info(`设备离线: ${tunnel.device.name} (${tunnel.device.slug})`);
    }
  }

  get(deviceId: string): DeviceTunnel | undefined { return this.tunnels.get(deviceId); }
  isOnline(deviceId: string): boolean { return this.tunnels.get(deviceId)?.alive ?? false; }
  onlineIds(): string[] { return [...this.tunnels.values()].filter((tunnel) => tunnel.alive).map((tunnel) => tunnel.device.id); }
}
