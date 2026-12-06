import type { Logger } from './log.js';
import {
  isLoopbackSession, screenRelayDown, screenRelayStatus, screenRelayToken, screenRelayUp, waitForReady,
  type ScreenRelayStatus,
} from './screen-relay.js';

export interface EngineMode {
  port: number;
}

export interface EngineHandle {
  port: number;
  token: string | null;
  status: ScreenRelayStatus;
}

/**
 * 确保 screen-relay 运行在「本机回环 + 指定端口」。
 *
 * 不设 --public / --bind：engine 只接受回环 Host，由 agent 的隧道/本地代理
 * 以可信客户端身份重写请求（见 rewrite.ts），这样同一份 engine 配置既能服务
 * 公网 relay，也能服务局域网直连。
 */
export async function ensureEngine(desired: EngineMode, log: Logger): Promise<EngineHandle> {
  const current = await screenRelayStatus();
  if (isLoopbackSession(current, desired.port) && current) {
    return { port: current.port ?? desired.port, token: screenRelayToken(current), status: current };
  }
  if (current && current.state !== 'stopped') {
    log.info('重启 screen-relay 会话以应用新的端口配置…');
    await screenRelayDown();
  }

  const result = await screenRelayUp(['--port', String(desired.port)]);
  if (result.code !== 0) {
    throw new Error(`screen-relay up 失败:\n${result.stderr || result.stdout}`.trim());
  }
  const status = await waitForReady();
  if (!status || status.state !== 'ready') {
    const detail = status?.error?.message || status?.error?.reason || '未知原因';
    throw new Error(`screen-relay 未能就绪: ${detail}`);
  }
  return { port: status.port ?? desired.port, token: screenRelayToken(status), status };
}
