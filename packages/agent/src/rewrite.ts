const CRLFCRLF = Buffer.from('\r\n\r\n');

interface HeadInfo {
  isWebSocket: boolean;
  protocols: string[];
}

function inspect(head: string): HeadInfo {
  let isWebSocket = false;
  const protocols: string[] = [];
  for (const line of head.split('\r\n')) {
    const idx = line.indexOf(':');
    if (idx === -1) continue;
    const name = line.slice(0, idx).trim().toLowerCase();
    const value = line.slice(idx + 1).trim();
    if (name === 'upgrade' && value.toLowerCase().includes('websocket')) isWebSocket = true;
    if (name === 'sec-websocket-protocol') {
      for (const protocol of value.split(',')) {
        const trimmed = protocol.trim();
        if (trimmed) protocols.push(trimmed);
      }
    }
  }
  return { isWebSocket, protocols };
}

export interface RewriteOptions {
  /** engine 的会话 token；Linux 回环会话可能没有。 */
  token: string | null;
  /** 把 Host 改成 engine 自己认可的 authority，例如 127.0.0.1:8080。 */
  hostOverride?: string;
  /** 去掉浏览器 Origin：agent/proxy 是可信反向代理，engine 只接受回环/公网源。 */
  stripOrigin?: boolean;
  /** Route a new TCP connection for each HTTP request while preserving WebSocket upgrades. */
  closeHttp?: boolean;
}

/**
 * 把来自浏览器的请求头改写成「持有 engine token 的回环可信客户端」。
 *
 * - 删除客户端自带 Authorization，防止伪造；
 * - WebSocket 握手：把 bearer.<token> 追加到 Sec-WebSocket-Protocol（engine 仍要求 nsl1）；
 * - 普通 HTTP：追加 Authorization: Bearer <token>；
 * - 可选地重写 Host、删除 Origin。
 */
export function rewriteRequestHead(rawHead: Buffer, options: RewriteOptions): Buffer {
  const text = rawHead.toString('latin1');
  const end = text.indexOf('\r\n\r\n');
  const head = end === -1 ? text : text.slice(0, end);
  const { isWebSocket, protocols } = inspect(head);

  const closeHttp = options.closeHttp && !isWebSocket;
  const out: string[] = [];
  for (const line of head.split('\r\n')) {
    const idx = line.indexOf(':');
    if (idx !== -1) {
      const name = line.slice(0, idx).trim().toLowerCase();
      if (name === 'authorization') continue;
      if (closeHttp && (name === 'connection' || name === 'keep-alive' || name === 'proxy-connection')) continue;
      if (name === 'sec-websocket-protocol') continue;
      if (options.stripOrigin && (name === 'origin' || name === 'referer')) continue;
      if (options.hostOverride && name === 'host') {
        out.push(`Host: ${options.hostOverride}`);
        continue;
      }
    }
    out.push(line);
  }

  if (closeHttp) out.push('Connection: close');
  if (options.token) {
    if (isWebSocket) {
      if (!protocols.includes('nsl1')) protocols.push('nsl1');
      protocols.push(`bearer.${options.token}`);
    } else {
      out.push(`Authorization: Bearer ${options.token}`);
    }
  }
  if (isWebSocket && protocols.length > 0) {
    out.push(`Sec-WebSocket-Protocol: ${protocols.join(', ')}`);
  }

  return Buffer.concat([Buffer.from(out.join('\r\n'), 'latin1'), CRLFCRLF]);
}

export { inspect as inspectRequestHead };
