import type { Logger } from './log.js';
import {
  isLoopbackSession, repairWindowsScreenRelayAcl, screenRelayCapabilities, screenRelayDown, screenRelayHealthy, screenRelayStatus,
  screenRelayToken, screenRelayUp, shouldDisableWindowsAudio, waitForReady,
  type ScreenRelayStatus,
} from './screen-relay.js';

export interface EngineMode {
  port: number;
  /** Recovery-only capture frame-rate ceiling for hosts that cannot start at configured FPS. */
  fps?: number;
  /** Recovery-only target when screen-relay reports a concrete desktop size change. */
  resolution?: string;
}

export interface EngineHandle {
  port: number;
  token: string | null;
  status: ScreenRelayStatus;
}

/** Allow a same-port engine restart without tearing down the tunnel or its bridge. */
export async function checkEngine(engine: EngineHandle, probes = {
  healthy: screenRelayHealthy,
  wait: (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms)),
}): Promise<boolean> {
  // A restart rotates the token and briefly closes the listener. Capabilities reads the
  // current token file, so retry through that window while the bridge keeps its port.
  for (const delay of [0, 500, 1000]) {
    if (delay) await probes.wait(delay);
    if (await probes.healthy(engine.status)) return true;
  }
  return false;
}

export function isCodecOptionUnsupported(output: string): boolean {
  return /Unknown option(?:\s*:\s*|\s+)['"]?--codec\b/i.test(output);
}

export function isMissingWindowsAudio(output: string): boolean {
  return /no default playback device/i.test(output);
}

function isTransientScreenCaptureFailure(reason: string): boolean {
  return /unsupported display size\s+0x0\s+for h\.264 level/i.test(reason) ||
    /screen capture stopped:/i.test(reason) || /screen capture returned an invalid image/i.test(reason);
}

function isUnexpectedEngineProcessExit(status: ScreenRelayStatus): boolean {
  return status.error?.reason === 'component_failed' && status.error.component === 'engine' &&
    /engine exited with (?:code \d+|signal \w+)/i.test(status.error.message ?? '');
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

  return launchEngine(desired, log);
}

export interface ResilientEngineOptions {
  mode: EngineMode;
  log: Logger;
  isStopping: () => boolean;
  ensure?: (mode: EngineMode, log: Logger) => Promise<EngineHandle>;
  sleep?: (ms: number) => Promise<void>;
  initialDelayMs?: number;
  maxDelayMs?: number;
  /** Attempts per retry cycle. The agent itself stays alive after exhaustion. */
  maxAttempts?: number;
}

/**
 * Acquire an engine without letting a screen-relay failure terminate the agent.
 *
 * The CU service is independent of this loop. A bounded number of attempts is
 * made with exponential backoff; callers keep the agent resident and can retry
 * the whole cycle later if needed.
 */
export async function ensureEngineWithRetry(options: ResilientEngineOptions): Promise<EngineHandle | null> {
  const ensure = options.ensure ?? ensureEngine;
  const sleep = options.sleep ?? ((ms: number) => new Promise<void>((resolve) => { setTimeout(resolve, ms); }));
  const initialDelayMs = options.initialDelayMs ?? 1_000;
  const maxDelayMs = options.maxDelayMs ?? 30_000;
  const maxAttempts = options.maxAttempts ?? 20;
  let delay = initialDelayMs;
  for (let attempt = 1; attempt <= maxAttempts && !options.isStopping(); attempt++) {
    try {
      return await ensure(options.mode, options.log);
    } catch (error) {
      if (options.isStopping()) return null;
      const message = error instanceof Error ? error.message : String(error);
      options.log.error(`screen-relay 启动失败（第 ${attempt}/${maxAttempts} 次，CU 服务不受影响）: ${message}；${delay}ms 后重试`);
      await sleep(delay);
      delay = Math.min(delay * 2, maxDelayMs);
    }
  }
  return null;
}

/** Recover only a failed startup of the session already owned by this agent. */
export async function recoverEngine(engine: EngineHandle, log: Logger, deps = {
  status: screenRelayStatus, start: launchEngine, healthy: screenRelayHealthy,
  wait: (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms)),
}): Promise<boolean> {
  const matches = (status: ScreenRelayStatus | null) => Boolean(status && engine.status.tokenFile &&
    status.tokenFile === engine.status.tokenFile && status.bind &&
    isLoopbackSession({ ...status, state: 'ready' }, engine.port));
  let status = await deps.status();
  for (let i = 0; i < 18 && status?.state === 'starting' && matches(status); i++) {
    await deps.wait(2000);
    status = await deps.status();
  }
  if (!status || !matches(status)) return false;
  if (status.state === 'ready') return deps.healthy(status);
  if (status.state !== 'failed') return false;
  const modeFor = (reason: string, previous?: EngineMode): EngineMode | null => {
    const changedResolution = reason.match(/display changed from \d+x\d+ to (\d+x\d+)/i)?.[1];
    if (changedResolution && changedResolution !== previous?.resolution) return { port: engine.port, fps: 30, resolution: changedResolution };
    if (isTransientScreenCaptureFailure(reason)) return { port: engine.port, fps: 30 };
    if (/engine not ready after \d+s/i.test(reason) && !previous?.fps) return { port: engine.port, fps: 30 };
    return null;
  };
  const initialReason = status.error?.message ?? '';
  const unexpectedEngineExit = isUnexpectedEngineProcessExit(status);
  if (!/engine not ready after \d+s/i.test(initialReason) && !/display changed from \d+x\d+ to \d+x\d+/i.test(initialReason) &&
      !isTransientScreenCaptureFailure(initialReason) && !unexpectedEngineExit) return false;
  const initialResolution = initialReason.match(/display changed from \d+x\d+ to (\d+x\d+)/i)?.[1];
  const attempts: EngineMode[] = initialResolution
    ? [{ port: engine.port, fps: 30, resolution: initialResolution }]
    : isTransientScreenCaptureFailure(initialReason)
      ? [{ port: engine.port, fps: 30 }]
      : unexpectedEngineExit
        ? [{
          port: engine.port,
          ...(typeof status.fps === 'number' && status.fps > 0 ? { fps: status.fps } : {}),
          ...(typeof status.resolution === 'string' ? { resolution: status.resolution } : {}),
        }]
      : [{ port: engine.port }];
  let next: EngineHandle | null = null;
  for (let index = 0; index < attempts.length && index < 3; index++) {
    const mode = attempts[index]!;
    log.warn(isTransientScreenCaptureFailure(initialReason)
      ? '屏幕采集暂时不可用，按 30 fps 在原端口重试'
      : unexpectedEngineExit ? '检测到 engine 进程退出，保留原端口与 WebRTC 桥尝试恢复'
        : mode.resolution
        ? `检测到桌面尺寸变化，按 ${mode.resolution} 与 30 fps 在原端口恢复`
        : mode.fps ? '原帧率启动超时，降至 30 fps 后在同一端口恢复'
          : '引擎启动超时，保留桥并尝试在原端口恢复');
    try {
      next = await deps.start(mode, log);
      break;
    } catch (error) {
      const reason = (error as Error).message;
      const retry = modeFor(reason, mode);
      const transientCapture = isTransientScreenCaptureFailure(reason);
      const repeated = attempts.some(existing => existing.fps === retry?.fps && existing.resolution === retry?.resolution);
      if (!retry || attempts.length >= 3 || repeated && !transientCapture) {
        log.warn('同端口引擎恢复失败: ' + (error as Error).message);
        return false;
      }
      if (transientCapture) {
        log.warn('屏幕采集仍不可用，稍候后继续尝试恢复原端口');
        await deps.wait(2000);
      }
      attempts.push(retry);
    }
  }
  if (!next) return false;
  if (!matches(next.status) || next.status.state !== 'ready' || !await deps.healthy(next.status)) return false;
  engine.status = next.status;
  engine.token = next.token;
  log.info('引擎已恢复，继续使用原 WebRTC 桥');
  return true;
}

async function launchEngine(desired: EngineMode, log: Logger): Promise<EngineHandle> {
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
  const aclError = repairWindowsScreenRelayAcl();
  if (aclError) log.warn(`无法自动收紧 screen-relay token 权限: ${aclError}`);
  const launchArgs = ['--port', String(desired.port), ...codecArgs];
  let launchEnv: NodeJS.ProcessEnv = {
    ...(shouldDisableWindowsAudio() ? { SCREEN_RELAY_AUDIO_OUTPUT: 'off' } : {}),
    ...(desired.fps ? { SCREEN_RELAY_FPS: String(desired.fps) } : {}),
    ...(desired.resolution ? { SCREEN_RELAY_RESOLUTION: desired.resolution } : {}),
  };
  if (launchEnv?.SCREEN_RELAY_AUDIO_OUTPUT === 'off') {
    log.warn('Windows 没有默认播放设备，screen-relay 将自动使用无音频模式；添加播放设备后重启 desk 可恢复音频');
  }
  let result = await screenRelayUp(launchArgs, launchEnv);
  if (result.code !== 0 && codecArgs.length && isCodecOptionUnsupported(`${result.stderr ?? ''}${result.stdout ?? ''}`)) {
    // 旧引擎不认识 --codec：退回 H.264，而不是让整个服务起不来。
    log.info('当前 screen-relay 引擎不支持 --codec，回退到 H.264');
    result = await screenRelayUp(['--port', String(desired.port)], launchEnv);
  }
  if (result.code !== 0) {
    throw new Error(`screen-relay up 失败:\n${result.stderr || result.stdout}`.trim());
  }
  let status = await waitForReady();
  if (!status || status.state !== 'ready') {
    const detail = status?.error?.message || status?.error?.reason || '未知原因';
    throw new Error(`screen-relay 未能就绪: ${detail}`);
  }

  // Some Windows hosts report ready before the WASAPI loopback worker discovers that
  // there is no default playback endpoint. Let video continue without audio in that
  // specific case, while preserving audio for hosts that have a real endpoint and for
  // users who explicitly set SCREEN_RELAY_AUDIO_OUTPUT=auto.
  const capabilities = await screenRelayCapabilities(status);
  const audioError = capabilities?.audio_info?.error;
  if (process.platform === 'win32' && process.env.SCREEN_RELAY_AUDIO_OUTPUT === undefined &&
      typeof audioError === 'string' && isMissingWindowsAudio(audioError)) {
    log.warn('Windows 没有默认播放设备，screen-relay 将降级为无音频模式；添加播放设备后重启 desk 可恢复音频');
    await screenRelayDown();
    launchEnv = { ...launchEnv, SCREEN_RELAY_AUDIO_OUTPUT: 'off' };
    result = await screenRelayUp(launchArgs, launchEnv);
    if (result.code !== 0 && codecArgs.length && isCodecOptionUnsupported(`${result.stderr ?? ''}${result.stdout ?? ''}`)) {
      result = await screenRelayUp(['--port', String(desired.port)], launchEnv);
    }
    if (result.code !== 0) throw new Error(`screen-relay 音频降级启动失败:\n${result.stderr || result.stdout}`.trim());
    status = await waitForReady();
    if (!status || status.state !== 'ready') {
      const detail = status?.error?.message || status?.error?.reason || '未知原因';
      throw new Error(`screen-relay 音频降级后未能就绪: ${detail}`);
    }
  }
  return { port: status.port ?? desired.port, token: screenRelayToken(status), status };
}
