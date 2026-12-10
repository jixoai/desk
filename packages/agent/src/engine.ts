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
const ENGINE_RESTART_AFTER_MISSES = 2;

/**
 * 引擎探活判定：要连续失败几次才值得重启。
 *
 * 单次失败就重启会在 CLI 短暂卡顿、系统繁忙时造成无谓的重启风暴——那比一次过度保守更糟。
 * 返回 true 表示这次失败已经达到重启门槛。
 */
export function engineLostAfter(misses: number): boolean {
  return misses >= ENGINE_RESTART_AFTER_MISSES;
}

export async function ensureEngine(desired: EngineMode, log: Logger): Promise<EngineHandle> {
  const current = await screenRelayStatus();
  if (isLoopbackSession(current, desired.port) && current) {
    return { port: current.port ?? desired.port, token: screenRelayToken(current), status: current };
  }
  if (current && current.state !== 'stopped') {
    log.info('重启 screen-relay 会话以应用新的端口配置…');
    await screenRelayDown();
  }

  // 4K60 在 Apple 宿主上只有硬件 HEVC 守得住；H.264 硬编实测约 29 fps，watchdog 会回落 x264。
  // 但只开 HEVC 会把浏览器分成两类：offerr 里有 H.265 的走 RTC，没有的只能走 WS。
  // 引擎支持每条 lane 一个 codec（各自独占采集源），所以 HEVC 与 H.264 并行提供，
  // 代价是被控端编码压力翻倍——多设备同时观看时这是预期内的取舍。
  // DESK_CODEC 可覆盖（逗号分隔），设为空字符串则沿用引擎默认的 H.264。
  const configured = process.env.DESK_CODEC;
  // AV1 is deliberately not in the default set. The bridge does filter it out of what it
  // advertises, but the engine still *starts* that lane, and without an AV1 hardware encoder
  // (VideoToolbox exposes decode only) it falls back to libsvtav1. Software AV1 cannot hold
  // 4K60: it blows the encode budget and takes the whole engine down with it, so this comment
  // used to be wrong about the lane costing nothing. A host that genuinely has AV1 hardware
  // can still opt in through DESK_CODEC.
  const codecs = (configured ?? 'hevc,h264').split(',').map((value) => value.trim()).filter(Boolean);
  const codecArgs = codecs.flatMap((codec) => ['--codec', codec]);
  let result = await screenRelayUp(['--port', String(desired.port), ...codecArgs]);
  if (result.code !== 0 && codecArgs.length && /Unknown option: --codec/i.test(`${result.stderr ?? ''}${result.stdout ?? ''}`)) {
    // 旧引擎不认识 --codec：退回 H.264，而不是让整个服务起不来。
    log.info('当前 screen-relay 引擎不支持 --codec，回退到 H.264');
    result = await screenRelayUp(['--port', String(desired.port)]);
  }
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
