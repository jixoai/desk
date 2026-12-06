/** relay <-> agent 隧道帧： [1B type][4B streamId BE][4B payloadLength BE][payload] */
export const TUNNEL_HEADER_SIZE = 9;

export const FrameType = {
  /** relay -> agent：payload 为原始 HTTP 请求头（含结尾空行）。 */
  Open: 1,
  /** 双向：原始字节。 */
  Data: 2,
  /** 双向：半关闭，不再发送 DATA。 */
  End: 3,
  /** 双向：彻底关闭。 */
  Close: 4,
  /** 双向：错误文本（仅用于日志）。 */
  Error: 5,
} as const;

export type FrameTypeValue = (typeof FrameType)[keyof typeof FrameType];

export interface TunnelFrame {
  type: FrameTypeValue;
  streamId: number;
  payload: Buffer;
}

/** 单条 stream 在任意一侧允许积压的最大字节数。 */
export const MAX_STREAM_BUFFER = 16 * 1024 * 1024;
/** 单条 HTTP 请求头允许的最大长度。 */
export const MAX_HEAD_SIZE = 64 * 1024;

export function encodeFrame(type: FrameTypeValue, streamId: number, payload?: Uint8Array | string): Buffer {
  const body = typeof payload === 'string' ? Buffer.from(payload, 'utf8') : payload ? Buffer.from(payload) : Buffer.alloc(0);
  const buf = Buffer.allocUnsafe(TUNNEL_HEADER_SIZE + body.length);
  buf.writeUInt8(type, 0);
  buf.writeUInt32BE(streamId >>> 0, 1);
  buf.writeUInt32BE(body.length, 5);
  body.copy(buf, TUNNEL_HEADER_SIZE);
  return buf;
}

/** 增量解析器：WebSocket 消息可能分片，这里按帧累积。 */
export class FrameDecoder {
  private buf: Buffer = Buffer.alloc(0);

  push(chunk: Uint8Array): TunnelFrame[] {
    this.buf = this.buf.length === 0 ? Buffer.from(chunk) : Buffer.concat([this.buf, chunk]);
    const out: TunnelFrame[] = [];
    while (this.buf.length >= TUNNEL_HEADER_SIZE) {
      const len = this.buf.readUInt32BE(5);
      const total = TUNNEL_HEADER_SIZE + len;
      if (len > 128 * 1024 * 1024) { this.reset(); return out; }
      if (this.buf.length < total) break;
      out.push({
        type: this.buf.readUInt8(0) as FrameTypeValue,
        streamId: this.buf.readUInt32BE(1),
        payload: this.buf.subarray(TUNNEL_HEADER_SIZE, total),
      });
      this.buf = this.buf.subarray(total);
    }
    return out;
  }

  reset(): void { this.buf = Buffer.alloc(0); }
}
