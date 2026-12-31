import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { chmodSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync, statSync } from 'node:fs';
import { randomBytes } from 'node:crypto';
import { dirname, join } from 'node:path';
import type { Logger } from './log.js';
import { stateDir } from './paths.js';
import {
  engineControl,
  engineControlStatus,
  engineLogPath,
  engineTokenFromFile,
  engineTokenPath,
  ensureEngineAppRunning,
  normalizePermissions,
  resolveEngineBinary,
  resolveEngineViewerDir,
  type EnginePermissions,
} from './engine-control.js';

export interface EngineMode {
  port: number;
  /** Recovery-only capture frame-rate ceiling for hosts that cannot start at configured FPS. */
  fps?: number;
  /** Recovery-only target when the engine reports a concrete desktop size change. */
  resolution?: string;
}

export interface ScreenRelayStatus {
  name?: string;
  state?: string;
  url?: string;
  localUrl?: string;
  port?: number;
  bind?: string;
  tokenFile?: string;
  backend?: string;
  resolution?: string | null;
  fps?: number;
  error?: { message?: string; reason?: string; component?: string } | null;
  [key: string]: unknown;
}

export interface EngineHandle {
  port: number;
  token: string | null;
  status: ScreenRelayStatus;
}

interface DirectEngineState {
  child: ChildProcess | null;
  port: number | null;
  fps: number | null;
  resolution: string | null;
  tokenFile: string | null;
  ready: boolean;
  starting: boolean;
  error: string | null;
  log: string[];
  stopping: boolean;
}

const directState: DirectEngineState = {
  child: null, port: null, fps: null, resolution: null, tokenFile: null,
  ready: false, starting: false, error: null, log: [], stopping: false,
};

/** Force direct engine spawning instead of desk-engine.app (tests / non-macOS / debugging). */
export function usesEngineApp(): boolean {
  if (process.env.DESK_ENGINE_DIRECT === '1') return false;
  return process.platform === 'darwin';
}

export function engineAppCapable(): boolean {
  return usesEngineApp();
}

/** Allow a same-port engine restart without tearing down the tunnel or its bridge. */
export async function checkEngine(engine: EngineHandle, probes = {
  healthy: (status: ScreenRelayStatus) => isEngineHealthy(status),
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

export async function isEngineHealthy(status: ScreenRelayStatus): Promise<boolean> {
  const port = status.port;
  if (!port) return false;
  const token = engineTokenFromFile(status.tokenFile);
  try {
    const response = await fetch(`http://127.0.0.1:${port}/capabilities`, {
      headers: token ? { Authorization: `Bearer ${token}` } : undefined,
      signal: AbortSignal.timeout(2_000),
    });
    return response.ok;
  } catch {
    return false;
  }
}

export function isCodecOptionUnsupported(output: string): boolean {
  return /Unknown option(?:\s*:\s*|\s+)['"]?--codec\b/i.test(output);
}

export function isMissingWindowsAudio(output: string): boolean {
  return /no default playback device/i.test(output);
}

function isTransientScreenCaptureFailure(reason: string): boolean {
  return /unsupported display size\s+0x0\s+for h\.?264 level/i.test(reason) ||
    /screen capture stopped:/i.test(reason) || /screen capture returned an invalid image/i.test(reason);
}

function isUnexpectedEngineProcessExit(status: ScreenRelayStatus): boolean {
  return status.error?.reason === 'component_failed' && status.error.component === 'engine' &&
    /engine exited with (?:code \d+|signal \w+)/i.test(status.error.message ?? '');
}

function desktopCodecs(): string[] {
  const configured = process.env.DESK_CODEC;
  if (configured !== undefined) {
    return configured.split(',').map((value) => value.trim()).filter(Boolean);
  }
  return process.platform === 'darwin' ? ['hevc', 'h264'] : ['h264'];
}

function audioOutputMode(): 'auto' | 'off' | undefined {
  const explicit = process.env.SCREEN_RELAY_AUDIO_OUTPUT ?? process.env.DESK_AUDIO_OUTPUT;
  if (explicit === 'off') return 'off';
  if (explicit === 'auto') return 'auto';
  if (process.platform === 'win32' && windowsHasAudioEndpoint() === false) return 'off';
  return undefined;
}

function windowsHasAudioEndpoint(): boolean | null {
  if (process.platform !== 'win32') return null;
  const script = [
    'try {',
    '  $enumerator = New-Object -ComObject MMDeviceEnumerator',
    '  $null = $enumerator.GetDefaultAudioEndpoint(0, 0)',
    '  [Console]::Write("yes")',
    '} catch {',
    '  [Console]::Write("no")',
    '}',
  ].join('; ');
  const result = spawnSync('powershell.exe', ['-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', script], {
    encoding: 'utf8', windowsHide: true,
  });
  if (result.status !== 0) return null;
  const value = result.stdout.trim().toLowerCase();
  return value === 'yes' ? true : value === 'no' ? false : null;
}

function writePrivate(path: string, content: string): void {
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, content, { mode: 0o600 });
  try { chmodSync(path, 0o600); } catch { /* best effort */ }
}

function rotateToken(tokenFile: string): string {
  const token = randomBytes(32).toString('hex');
  writePrivate(tokenFile, token + '\n');
  return token;
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function directStatus(): ScreenRelayStatus {
  const state = directState;
  const status: ScreenRelayStatus = {
    state: state.ready ? 'ready' : state.starting ? 'starting' : state.error ? 'failed' : 'stopped',
    port: state.port ?? undefined,
    bind: '127.0.0.1',
    tokenFile: state.tokenFile ?? undefined,
    fps: state.fps ?? undefined,
    resolution: state.resolution,
  };
  if (state.error) {
    const componentExit = /^engine exited with code/.test(state.error);
    status.error = componentExit
      ? { reason: 'component_failed', component: 'engine', message: state.error }
      : { reason: 'timeout', component: 'engine', message: state.error };
  }
  return status;
}

function killDirectEngine(): void {
  if (directState.child && directState.child.exitCode === null) {
    directState.stopping = true;
    directState.child.kill('SIGTERM');
    const deadline = Date.now() + 3000;
    while (directState.child.exitCode === null && Date.now() < deadline) {
      spawnSync('sleep', ['0.05']);
    }
    if (directState.child.exitCode === null) directState.child.kill('SIGKILL');
  }
  directState.child = null;
  directState.ready = false;
  directState.starting = false;
  directState.stopping = false;
}

async function launchDirect(desired: EngineMode, log: Logger): Promise<EngineHandle> {
  const binary = resolveEngineBinary();
  if (!binary) throw new Error('未找到 relay-engine 内核：请在 desk 发布包中运行，或用 DESK_ENGINE_BIN 指定');
  const viewerDir = resolveEngineViewerDir(binary);
  const tokenFile = engineTokenPath();
  rotateToken(tokenFile);
  killDirectEngine();
  const codecs = desktopCodecs();
  const args = ['--bind', '127.0.0.1', '--port', String(desired.port), '--fps', String(desired.fps ?? 60),
    '--bitrate-min', String(process.env.SCREEN_RELAY_BITRATE_MIN ?? 1000000),
    '--bitrate-start', String(process.env.SCREEN_RELAY_BITRATE_START ?? 8000000),
    '--bitrate-max', String(process.env.SCREEN_RELAY_BITRATE_MAX ?? 40000000),
    '--backend', process.platform === 'darwin' ? 'macos' : process.platform === 'win32' ? 'windows' : 'x11',
    '--token-file', tokenFile];
  for (const codec of codecs) args.push('--codec', codec);
  if (viewerDir) args.push('--viewer-dir', viewerDir);
  if (process.env.SCREEN_RELAY_ENCODER) args.push('--encoder', process.env.SCREEN_RELAY_ENCODER);
  const audio = audioOutputMode();
  if (audio) args.push('--audio-output', audio);
  if (process.platform === 'win32') args.push('--audio-attached');
  const child = spawn(binary, args, { stdio: ['ignore', 'pipe', 'pipe'], windowsHide: true });
  directState.child = child;
  directState.port = desired.port;
  directState.fps = desired.fps ?? 60;
  directState.resolution = desired.resolution ?? null;
  directState.tokenFile = tokenFile;
  directState.ready = false;
  directState.starting = true;
  directState.error = null;
  directState.log = [];
  const capture = (chunk: Buffer) => {
    for (const line of chunk.toString().split(/\r?\n/)) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      directState.log.push(trimmed);
      if (directState.log.length > 20) directState.log.shift();
      log.debug(`relay-engine: ${trimmed}`);
    }
  };
  child.stdout?.on('data', capture);
  child.stderr?.on('data', capture);
  child.once('exit', (code, signal) => {
    if (directState.child !== child) return;
    directState.child = null;
    directState.ready = false;
    directState.starting = false;
    if (!directState.stopping) {
      const tail = directState.log.at(-1);
      directState.error = `engine exited with code ${code ?? signal}${tail ? `: ${tail}` : ''}`;
      log.warn(`relay-engine 退出: ${directState.error}`);
    }
  });
  const deadline = Date.now() + 30_000;
  while (Date.now() < deadline) {
    if (directState.error) throw new Error(directState.error);
    if (child.exitCode !== null) throw new Error(`engine exited with code ${child.exitCode}`);
    const status: ScreenRelayStatus = { state: 'ready', port: desired.port, bind: '127.0.0.1', tokenFile };
    if (await isEngineHealthy(status)) {
      directState.ready = true;
      directState.starting = false;
      return { port: desired.port, token: engineTokenFromFile(tokenFile), status: { ...status, fps: directState.fps ?? undefined } };
    }
    await sleep(200);
  }
  const detail = directState.log.at(-1) ?? 'engine not ready after 30s';
  directState.error = `engine not ready after 30s: ${detail}`;
  killDirectEngine();
  throw new Error(directState.error);
}

interface ControlStatus {
  ready?: boolean;
  state?: string;
  port?: number;
  bind?: string;
  tokenFile?: string;
  engineVersion?: string;
  error?: string;
  fps?: number;
  permissions?: Record<string, unknown>;
  [key: string]: unknown;
}

async function controlStatus(): Promise<ControlStatus | null> {
  const raw = await engineControlStatus(2_000);
  return raw && raw.ok === true ? raw as ControlStatus : null;
}

function statusFromControl(control: ControlStatus, desiredPort: number): ScreenRelayStatus {
  const fps = typeof control.fps === 'number' && control.fps > 0 ? control.fps : undefined;
  const status: ScreenRelayStatus = {
    state: typeof control.state === 'string' ? control.state : (control.ready ? 'ready' : control.error ? 'failed' : 'stopped'),
    port: typeof control.port === 'number' && control.port > 0 ? control.port : desiredPort,
    bind: typeof control.bind === 'string' ? control.bind : '127.0.0.1',
    tokenFile: typeof control.tokenFile === 'string' ? control.tokenFile : engineTokenPath(),
    engineVersion: typeof control.engineVersion === 'string' ? control.engineVersion : undefined,
    fps,
  };
  if (typeof control.error === 'string' && control.error.length > 0) {
    const componentExit = /^engine exited with code/.test(control.error);
    status.error = componentExit
      ? { reason: 'component_failed', component: 'engine', message: control.error }
      : { reason: 'timeout', component: 'engine', message: control.error };
  }
  return status;
}

async function launchViaApp(desired: EngineMode, log: Logger): Promise<EngineHandle> {
  if (!await ensureEngineAppRunning()) {
    throw new Error('desk-engine.app 未能启动：未找到应用或控制口不可用');
  }
  const codecs = desktopCodecs();
  const audio = audioOutputMode();
  const config: Record<string, unknown> = {
    port: desired.port,
    fps: desired.fps ?? 60,
    codecs,
    bind: '127.0.0.1',
    backend: 'macos',
  };
  if (process.env.DESK_CODEC === '') config.codecs = [];
  if (desired.resolution) config.resolution = desired.resolution;
  if (process.env.SCREEN_RELAY_ENCODER) config.encoder = process.env.SCREEN_RELAY_ENCODER;
  if (audio) config.audioOutput = audio;
  const response = await engineControl({ cmd: 'ensure', config }, 15_000);
  if (!response || response.ok !== true) {
    throw new Error(`desk-engine.app ensure 失败: ${String(response?.error ?? '无响应')}`);
  }
  const deadline = Date.now() + 30_000;
  let last: ControlStatus | null = null;
  while (Date.now() < deadline) {
    const current = await controlStatus();
    if (current) {
      last = current;
      if (typeof current.error === 'string' && current.error.length > 0 && current.state === 'failed') {
        throw new Error(current.error);
      }
      const status = statusFromControl(current, desired.port);
      if (status.state === 'ready' && await isEngineHealthy(status)) {
        if (desired.resolution) status.resolution = desired.resolution;
        log.info(`engine ready via desk-engine.app: ${desired.port} (${codecs.join(',') || 'default'})`);
        return { port: status.port ?? desired.port, token: engineTokenFromFile(status.tokenFile), status };
      }
    }
    await sleep(200);
  }
  const detail = typeof last?.error === 'string' ? last.error : 'engine not ready after 30s';
  throw new Error(`engine not ready after 30s: ${detail}`);
}

async function currentStatus(): Promise<ScreenRelayStatus | null> {
  if (usesEngineApp()) {
    const control = await controlStatus();
    if (!control) return null;
    return statusFromControl(control, typeof control.port === 'number' ? control.port : 0);
  }
  const status = directStatus();
  return status.state === 'stopped' && !status.tokenFile ? null : status;
}

async function launchEngine(desired: EngineMode, log: Logger): Promise<EngineHandle> {
  if (usesEngineApp()) return launchViaApp(desired, log);
  return launchDirect(desired, log);
}

/** Stop the engine process (and the desk-engine.app launcher that owns it). */
export async function stopEngine(log?: Logger): Promise<void> {
  if (usesEngineApp()) {
    const control = await controlStatus();
    if (control) {
      await engineControl({ cmd: 'stop' }, 5_000);
      log?.info?.('desk-engine.app 已停止');
      return;
    }
    spawnSync('/usr/bin/pkill', ['-f', 'desk-engine.app/Contents/MacOS/desk-engine'], { encoding: 'utf8' });
    rmSync(engineSocketPathSafe(), { force: true });
    return;
  }
  killDirectEngine();
}

function engineSocketPathSafe(): string {
  // Imported lazily to keep this module's dependency surface small.
  return join(stateDir(), 'desk-engine.sock');
}

/**
 * 确保引擎运行在「本机回环 + 指定端口」。
 *
 * macOS 经 desk-engine.app 控制口（TCC 归因到 dev.fde2e.engine）；
 * 其它平台直接 spawn relay-engine 内核。
 */
export async function ensureEngine(desired: EngineMode, log: Logger): Promise<EngineHandle> {
  const current = await currentStatus();
  if (current && current.state === 'ready' && current.port === desired.port &&
      (current.bind === '127.0.0.1' || current.bind === 'localhost') && !current.error) {
    if (await isEngineHealthy(current)) {
      return { port: current.port!, token: engineTokenFromFile(current.tokenFile), status: current };
    }
  }
  if (current && current.state !== 'stopped') {
    log.info('重启 desk-engine 以应用新的端口/帧率配置…');
    await stopEngine(log);
    await sleep(250);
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
 * Acquire an engine without letting a desk-engine failure terminate the agent.
 *
 * The CU service is independent of this loop. A bounded number of attempts is
 * made with exponential backoff; callers keep the agent resident and can retry
 * the whole cycle later if needed.
 */
export async function ensureEngineWithRetry(options: ResilientEngineOptions): Promise<EngineHandle | null> {
  const ensure = options.ensure ?? ensureEngine;
  const sleepFn = options.sleep ?? ((ms: number) => new Promise<void>((resolve) => { setTimeout(resolve, ms); }));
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
      options.log.error(`desk-engine 启动失败（第 ${attempt}/${maxAttempts} 次，CU 服务不受影响）: ${message}；${delay}ms 后重试`);
      await sleepFn(delay);
      delay = Math.min(delay * 2, maxDelayMs);
    }
  }
  return null;
}

/** Recover only a failed startup of the engine already owned by this agent. */
export async function recoverEngine(engine: EngineHandle, log: Logger, deps = {
  status: currentStatus, start: launchEngine, healthy: isEngineHealthy,
  wait: (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms)),
}): Promise<boolean> {
  const matches = (status: ScreenRelayStatus | null) => Boolean(status && engine.status.tokenFile &&
    status.tokenFile === engine.status.tokenFile && status.bind &&
    (status.bind === '127.0.0.1' || status.bind === 'localhost') && status.port === engine.port);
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

/** Permissions reported by desk-engine.app (macOS) or null when unavailable. */
export async function enginePermissions(): Promise<EnginePermissions | null> {
  if (!usesEngineApp()) return null;
  const control = await controlStatus();
  if (control && control.permissions && typeof control.permissions === 'object') {
    return normalizePermissions(control.permissions);
  }
  return null;
}

export function engineLogTail(count = 20): string[] {
  try {
    const text = readFileSync(engineLogPath(), 'utf8').trimEnd().split('\n');
    return text.slice(-count);
  } catch { return []; }
}

export function engineBinaryAvailable(): boolean {
  if (usesEngineApp()) return true;
  return existsSync(resolveEngineBinary() ?? '') || Boolean(resolveEngineBinary());
}
