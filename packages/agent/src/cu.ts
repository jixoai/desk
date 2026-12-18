import { spawn, type ChildProcess } from 'node:child_process';
import { lookup } from 'node:dns/promises';
import { accessSync, appendFileSync, constants, mkdirSync, readFileSync } from 'node:fs';
import { delimiter, dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { stateDir } from './paths.js';
import type { Logger } from './log.js';

/**
 * desk-cu is the local computer-use service (CU contract v1). The agent owns
 * its lifecycle: start it with an open stdin pipe, restart it with backoff when
 * it crashes, and reap it before the agent exits.
 *
 * It is deliberately independent of the screen-relay engine and the WebRTC
 * bridge: an engine failure must not make the CU health endpoint unusable.
 */

export interface CuEndpoint {
  contract_version: number;
  base_url: string;
  pid: number;
  started_at?: string;
}

export interface CuHealth {
  ok?: boolean;
  contract_version?: number;
  server_version?: string;
  stopped?: boolean;
  auth?: string;
  [key: string]: unknown;
}

export interface DiscoveredCu {
  endpoint: CuEndpoint;
  health: CuHealth;
}

export interface CuService {
  /** Current base URL; a restart may bind a different dynamic port. */
  readonly baseUrl: string | null;
  readonly pid: number | null;
  /** True when a healthy service was already running and was adopted. */
  readonly external: boolean;
  stop(): Promise<void>;
}

/** Minimal structural surface used by the supervisor; tests inject fakes. */
export interface SpawnedCuProcess {
  pid?: number;
  stdin: { end(): void } | null;
  stdout: { on(event: 'data', listener: (chunk: Buffer | string) => void): unknown } | null;
  stderr: { on(event: 'data', listener: (chunk: Buffer | string) => void): unknown } | null;
  kill(signal?: NodeJS.Signals): boolean;
  once(event: 'exit', listener: (code: number | null, signal: NodeJS.Signals | null) => void): unknown;
  once(event: 'error', listener: (error: Error) => void): unknown;
}

export type SpawnCuProcess = (command: string, args: string[], options: {
  stdio: ['pipe', 'pipe', 'pipe'];
  windowsHide: boolean;
  env: NodeJS.ProcessEnv;
}) => SpawnedCuProcess;

export interface CuServiceOptions {
  log: Logger;
  /** undefined: resolve normally; null: explicitly unavailable. */
  binary?: string | null;
  env?: NodeJS.ProcessEnv;
  endpointPath?: string;
  discover?: (endpointPath: string) => Promise<DiscoveredCu | null>;
  spawn?: SpawnCuProcess;
  readinessTimeoutMs?: number;
  restartBaseMs?: number;
  restartMaxMs?: number;
  stopGraceMs?: number;
  /** Consecutive failed starts before the supervisor gives up. */
  maxRestarts?: number;
  /** Abort readiness waiting and stop a child already launched. */
  signal?: AbortSignal;
  /** How often to re-check the endpoint after a slow start exceeds readiness. */
  rediscoveryIntervalMs?: number;
  sleep?: (ms: number) => Promise<void>;
}

const DEFAULT_READINESS_TIMEOUT_MS = 10_000;
const DEFAULT_RESTART_BASE_MS = 500;
const DEFAULT_RESTART_MAX_MS = 30_000;
const DEFAULT_STOP_GRACE_MS = 1_500;
const DEFAULT_MAX_RESTARTS = 8;
const READY_POLL_MS = 150;
const DEFAULT_REDISCOVERY_INTERVAL_MS = 1_000;

/** Spawn errors that will never fix themselves without operator action. */
const FATAL_SPAWN_CODES = new Set(['ENOENT', 'EACCES', 'EPERM', 'ENOTDIR', 'ENOEXEC', 'ELOOP']);

const executableName = (): string => process.platform === 'win32' ? 'desk-cu.exe' : 'desk-cu';

/**
 * Resolve the desk-cu binary with the same precedence as desk-rtc:
 * DESK_CU_BIN -> packaged platform binary -> repo go/bin -> PATH.
 *
 * The packaged location must win over go/bin. An installed CLI is often a
 * symlink into the release directory; go/bin then resolves back into the
 * developer's checkout, which may be an arbitrary old build.
 */
export function resolveCuBinary(
  here: string = fileURLToPath(new URL('.', import.meta.url)),
): string | null {
  const executable = executableName();
  const explicit = process.env.DESK_CU_BIN;
  if (explicit) {
    try {
      accessSync(explicit, process.platform === 'win32' ? constants.F_OK : constants.X_OK);
      return explicit;
    } catch {
      return null;
    }
  }
  const candidates: string[] = [
    resolve(here, `../bin/${process.platform}-${process.arch}/${executable}`),
    // Source layout (packages/agent/src) and bundled layout (release/dist)
    // sit at different depths from the repo root.
    resolve(here, `../../../go/bin/${executable}`),
    resolve(here, `../../go/bin/${executable}`),
  ];
  for (const dir of (process.env.PATH || '').split(delimiter)) {
    if (dir) candidates.push(join(dir, executable));
  }
  for (const candidate of candidates) {
    try {
      accessSync(candidate, process.platform === 'win32' ? constants.F_OK : constants.X_OK);
      return candidate;
    } catch { /* keep looking */ }
  }
  return null;
}

/** CU state root. DESK_CU_STATE_DIR is the same override the Go service honors. */
export function cuStateDir(): string {
  const explicit = process.env.DESK_CU_STATE_DIR?.trim();
  return explicit || stateDir();
}

export const cuEndpointPath = (): string => join(cuStateDir(), 'cu', 'endpoint.json');
export const cuLogPath = (): string => join(cuStateDir(), 'cu', 'desk-cu.log');

/** Only a plain loopback HTTP origin is a valid discovery result. */
export function isLoopbackCuUrl(raw: string): boolean {
  let parsed: URL;
  try { parsed = new URL(raw); } catch { return false; }
  if (parsed.protocol !== 'http:') return false;
  if (parsed.username || parsed.password) return false;
  if (parsed.search || parsed.hash) return false;
  if (parsed.pathname !== '' && parsed.pathname !== '/') return false;
  const host = parsed.hostname.toLowerCase();
  const bare = host.startsWith('[') && host.endsWith(']') ? host.slice(1, -1) : host;
  if (bare !== '127.0.0.1' && bare !== 'localhost' && bare !== '::1') return false;
  const port = Number(parsed.port);
  return Number.isInteger(port) && port > 0 && port <= 65535;
}

export function parseCuEndpoint(text: string): CuEndpoint | null {
  let value: unknown;
  try { value = JSON.parse(text); } catch { return null; }
  if (!value || typeof value !== 'object') return null;
  const record = value as Record<string, unknown>;
  if (record.contract_version !== 1) return null;
  if (typeof record.base_url !== 'string' || !isLoopbackCuUrl(record.base_url)) return null;
  if (typeof record.pid !== 'number' || !Number.isInteger(record.pid) || record.pid <= 0) return null;
  return {
    contract_version: 1,
    base_url: record.base_url,
    pid: record.pid,
    ...(typeof record.started_at === 'string' ? { started_at: record.started_at } : {}),
  };
}

export function readCuEndpoint(path = cuEndpointPath()): CuEndpoint | null {
  try { return parseCuEndpoint(readFileSync(path, 'utf8')); } catch { return null; }
}

/** 127.0.0.0/8, ::1 and IPv4-mapped loopback only. */
export function isLoopbackIpAddress(address: string): boolean {
  const value = address.trim().toLowerCase();
  if (value === '::1') return true;
  if (value.startsWith('::ffff:')) return isLoopbackIpAddress(value.slice('::ffff:'.length));
  const parts = value.split('.');
  return parts.length === 4 && parts[0] === '127' && parts.every((part) => /^\d{1,3}$/.test(part));
}

/**
 * Every address that `localhost` resolves to must be loopback, matching the
 * CU contract's fail-closed discovery rule.
 */
async function localhostIsLoopback(hostname: string): Promise<boolean> {
  if (hostname.toLowerCase() !== 'localhost') return true;
  try {
    const addresses = await lookup('localhost', { all: true });
    return addresses.length > 0 && addresses.every((entry) => isLoopbackIpAddress(entry.address));
  } catch {
    return false;
  }
}

/** health is unauthenticated and returns only non-sensitive readiness fields. */
export async function cuHealth(baseUrl: string, timeoutMs = 800): Promise<CuHealth | null> {
  let hostname: string;
  try { hostname = new URL(baseUrl).hostname; } catch { return null; }
  if (!await localhostIsLoopback(hostname)) return null;
  try {
    const response = await fetch(`${baseUrl}/cu/v1/health`, {
      signal: AbortSignal.timeout(timeoutMs),
      headers: { 'Desk-CU-Contract': '1' },
      // A redirect could move discovery off loopback; never follow one.
      redirect: 'error',
    });
    if (!response.ok) return null;
    const body = await response.json() as CuHealth;
    if (!body || body.ok !== true || body.contract_version !== 1) return null;
    return body;
  } catch {
    return null;
  }
}

/** Discover and validate a running service before spawning another one. */
export async function discoverCuService(
  endpointPath = cuEndpointPath(),
  check: (baseUrl: string) => Promise<CuHealth | null> = cuHealth,
): Promise<DiscoveredCu | null> {
  const endpoint = readCuEndpoint(endpointPath);
  if (!endpoint) return null;
  const health = await check(endpoint.base_url);
  return health ? { endpoint, health } : null;
}

const SECRET_ASSIGNMENT = /(authorization|token|secret|password|passwd|api[_-]?key)(\s*["']?\s*[:=]\s*["']?)([^\s"',;}]+)/gi;
const PAIRING_CODE = /(pairing[\s_-]*code|配对码)\s*[:：=]?\s*["']?([A-Za-z0-9-]+)/gi;
const CROCKFORD_CODE = /\b[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}\b/g;

/**
 * Child logs can contain request headers or pairing material. Nothing
 * sensitive may reach the agent log directory in clear text.
 */
export function sanitizeCuLog(text: string): string {
  return text
    .replace(/\b(Basic\s+)[A-Za-z0-9+/=]+/gi, '$1[redacted]')
    .replace(/\b(Bearer\s+)[^\s"',;}]+/gi, '$1[redacted]')
    .replace(/\b(dcu1_)[A-Za-z0-9._~+/=-]+/g, '$1[redacted]')
    .replace(PAIRING_CODE, (_match, key: string) => `${key}: [redacted]`)
    .replace(CROCKFORD_CODE, '[redacted]')
    .replace(SECRET_ASSIGNMENT, (_match, key: string, separator: string) => `${key}${separator}[redacted]`);
}

/**
 * desk-cu never needs relay/engine/provider credentials, so the child gets an
 * allowlist instead of the agent's complete environment.
 */
const CHILD_ENV_KEYS = [
  'PATH',
  'HOME',
  'USERPROFILE',
  'HOMEDRIVE',
  'HOMEPATH',
  'APPDATA',
  'LOCALAPPDATA',
  'USERNAME',
  'USERDOMAIN',
  'COMPUTERNAME',
  'SystemRoot',
  'SYSTEMROOT',
  'SystemDrive',
  'WINDIR',
  'TEMP',
  'TMP',
  'TMPDIR',
  'NUMBER_OF_PROCESSORS',
  'PROCESSOR_ARCHITECTURE',
  'OS',
  'XDG_STATE_HOME',
  'XDG_CONFIG_HOME',
  'XDG_RUNTIME_DIR',
  'DESK_CU_PORT',
  'DESK_CU_ALLOW_ORIGIN',
  'DESK_CU_CONFIG_DIR',
  'DESK_CU_CDP_ENDPOINT',
  'DESK_CU_CDP_PORTS',
] as const;

export function cuChildEnv(source: NodeJS.ProcessEnv = process.env): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = {};
  for (const key of CHILD_ENV_KEYS) {
    const value = source[key];
    if (value !== undefined) env[key] = value;
  }
  // Pin the resolved roots so the agent and the service always agree on
  // endpoint.json even when only XDG_* was customised.
  env.DESK_CU_STATE_DIR = source.DESK_CU_STATE_DIR?.trim() || stateDir();
  return env;
}

function appendCuLog(text: string): void {
  try {
    const path = cuLogPath();
    mkdirSync(dirname(path), { recursive: true });
    appendFileSync(path, sanitizeCuLog(text));
  } catch { /* logging must never take the agent down */ }
}

function pipeLines(
  stream: SpawnedCuProcess['stdout'],
  write: (line: string) => void,
): () => void {
  if (!stream) return () => {};
  let buffered = '';
  stream.on('data', (chunk: Buffer | string) => {
    buffered += chunk.toString();
    const lines = buffered.split(/\r?\n/);
    buffered = lines.pop() ?? '';
    for (const line of lines) if (line.length > 0) write(line + '\n');
  });
  return () => { if (buffered.length > 0) write(buffered + '\n'); };
}

/**
 * Start and supervise `desk-cu serve`.
 *
 * Returns null only when no binary is available (or it cannot be spawned);
 * the caller must keep starting the rest of the agent in that case. Runtime
 * crashes are handled internally and never propagate to the caller.
 */
export async function startCuService(options: CuServiceOptions): Promise<CuService | null> {
  const log = options.log;
  const endpointPath = options.endpointPath ?? cuEndpointPath();
  const discover = options.discover ?? ((path: string) => discoverCuService(path));
  const spawnProcess = options.spawn ?? ((command, args, spawnOptions) => spawn(command, args, spawnOptions) as ChildProcess);
  const sleep = options.sleep ?? ((ms: number) => new Promise<void>((done) => { setTimeout(done, ms); }));
  const signal = options.signal;
  const isAborted = (): boolean => signal?.aborted === true;
  const readinessTimeoutMs = options.readinessTimeoutMs ?? DEFAULT_READINESS_TIMEOUT_MS;
  const restartBaseMs = options.restartBaseMs ?? DEFAULT_RESTART_BASE_MS;
  const restartMaxMs = options.restartMaxMs ?? DEFAULT_RESTART_MAX_MS;
  const stopGraceMs = options.stopGraceMs ?? DEFAULT_STOP_GRACE_MS;
  const maxRestarts = options.maxRestarts ?? DEFAULT_MAX_RESTARTS;
  const rediscoveryIntervalMs = options.rediscoveryIntervalMs ?? DEFAULT_REDISCOVERY_INTERVAL_MS;

  if (isAborted()) return null;
  const existing = await discover(endpointPath);
  if (existing) {
    if (isAborted()) return null;
    log.info(`发现已在运行的 CU 服务，接续使用 ${existing.endpoint.base_url}`);
    return {
      baseUrl: existing.endpoint.base_url,
      pid: existing.endpoint.pid,
      external: true,
      async stop() { log.debug('CU 服务不是本次 agent 拉起的，保留运行'); },
    };
  }

  const binary = options.binary === undefined ? resolveCuBinary() : options.binary;
  if (!binary) {
    if (process.env.DESK_CU_BIN) {
      log.warn('DESK_CU_BIN 指向的 desk-cu 不存在或不可执行，CU API 不可用');
    } else {
      log.warn('未找到 desk-cu，CU API 不可用（desk 其余能力不受影响）；构建 go/bin/desk-cu 或用 DESK_CU_BIN 指定');
    }
    return null;
  }
  if (isAborted()) return null;

  const env = options.env ?? cuChildEnv();
  let current: SpawnedCuProcess | null = null;
  let currentPid: number | null = null;
  let currentBaseUrl: string | null = null;
  let external = false;
  let childExited = true;
  let stopping = false;
  let disabled = false;
  let restartTimer: ReturnType<typeof setTimeout> | null = null;
  let discoveryTimer: ReturnType<typeof setInterval> | null = null;
  let discovering = false;
  let restartInFlight = false;
  let restartRequested = false;
  let consecutiveFailures = 0;
  let stopPromise: Promise<void> | null = null;

  function clearRestart(): void {
    if (restartTimer) {
      clearTimeout(restartTimer);
      restartTimer = null;
    }
  }

  function clearDiscovery(): void {
    if (discoveryTimer) {
      clearInterval(discoveryTimer);
      discoveryTimer = null;
    }
  }

  function terminateSupersededChild(child: SpawnedCuProcess): void {
    try { child.stdin?.end(); } catch { /* already closed */ }
    const term = setTimeout(() => { try { child.kill('SIGTERM'); } catch { /* gone */ } }, 200);
    term.unref?.();
    const kill = setTimeout(() => { try { child.kill('SIGKILL'); } catch { /* gone */ } }, 1_500);
    kill.unref?.();
  }

  /**
   * Adopt a healthy discovery result. If it belongs to a different process,
   * our own child lost the race: stop it before it can overwrite endpoint.json.
   */
  function adopt(found: DiscoveredCu, message: string): void {
    const same = currentBaseUrl === found.endpoint.base_url && currentPid === found.endpoint.pid;
    const owned = current !== null && (currentPid === null || found.endpoint.pid === currentPid);
    if (current !== null && !owned) {
      const superseded = current;
      log.warn('发现其他 CU 服务已占用发现文件，停止本次拉起的重复实例');
      current = null;
      currentPid = null;
      childExited = true;
      terminateSupersededChild(superseded);
    }
    currentBaseUrl = found.endpoint.base_url;
    currentPid = found.endpoint.pid;
    external = !owned;
    consecutiveFailures = 0;
    clearRestart();
    clearDiscovery();
    if (!same) log.info(message);
  }

  async function waitForReady(): Promise<DiscoveredCu | null> {
    const deadline = Date.now() + readinessTimeoutMs;
    while (!stopping && !disabled && !isAborted() && Date.now() < deadline) {
      const found = await discover(endpointPath);
      if (found) return found;
      if (childExited) return null;
      await sleep(READY_POLL_MS);
    }
    return null;
  }

  /**
   * A slow service may exceed the readiness timeout and still become ready
   * later. Keep checking in the background so baseUrl does not stay null.
   */
  function startRediscovery(): void {
    if (discoveryTimer || stopping || disabled) return;
    discoveryTimer = setInterval(() => { void rediscover(); }, rediscoveryIntervalMs);
    discoveryTimer.unref?.();
  }

  async function rediscover(): Promise<void> {
    if (discovering || stopping || disabled) return;
    discovering = true;
    try {
      const found = await discover(endpointPath);
      if (found) adopt(found, `后台发现 CU 服务就绪: ${found.endpoint.base_url}`);
    } finally {
      discovering = false;
    }
  }

  function scheduleRestart(reason: string): void {
    if (stopping || disabled) return;
    if (consecutiveFailures >= maxRestarts) {
      disabled = true;
      clearRestart();
      clearDiscovery();
      log.error(`desk-cu 连续 ${maxRestarts} 次未能恢复（${reason}），停止自动重启`);
      return;
    }
    const delay = Math.min(restartBaseMs * 2 ** consecutiveFailures, restartMaxMs);
    consecutiveFailures += 1;
    log.warn(`desk-cu ${reason}，${delay}ms 后重启`);
    clearRestart();
    restartTimer = setTimeout(() => {
      restartTimer = null;
      void restart().catch((error: unknown) => {
        log.warn('desk-cu 重启失败: ' + (error instanceof Error ? error.message : String(error)));
      });
    }, delay);
    restartTimer.unref?.();
  }

  async function restart(): Promise<void> {
    if (stopping || disabled) return;
    if (restartInFlight) {
      // A timer fired while a restart (including readiness waiting) is still
      // running. Coalesce it instead of launching a second child.
      restartRequested = true;
      return;
    }
    restartInFlight = true;
    try {
      // Someone may have started a healthy service while we were backing off.
      const found = await discover(endpointPath);
      if (found) {
        adopt(found, `已有健康的 CU 服务，接续使用 ${found.endpoint.base_url}`);
        return;
      }
      if (stopping || disabled || isAborted()) return;
      launch();
      const ready = await waitForReady();
      if (ready) {
        adopt(ready, `CU 服务已恢复: ${ready.endpoint.base_url}`);
      } else if (!stopping && !disabled && !childExited) {
        startRediscovery();
      }
      // If the child exited, its exit handler already scheduled exactly one
      // restart; do not count the same failure again here.
    } finally {
      restartInFlight = false;
      if (restartRequested) {
        restartRequested = false;
        if (!stopping && !disabled) {
          void restart().catch((error: unknown) => {
            log.warn('desk-cu 重启失败: ' + (error instanceof Error ? error.message : String(error)));
          });
        }
      }
    }
  }

  function handleSpawnError(error: Error): void {
    const code = (error as NodeJS.ErrnoException).code;
    if (stopping) return;
    if (code && FATAL_SPAWN_CODES.has(code)) {
      disabled = true;
      clearRestart();
      clearDiscovery();
      log.error(`desk-cu 启动失败（${code}，不可恢复）: ${error.message}`);
      return;
    }
    log.warn(`desk-cu 启动失败${code ? ` (${code})` : ''}，将退避重试: ${error.message}`);
    scheduleRestart('启动失败');
  }

  function launch(): void {
    if (stopping || disabled || isAborted()) return;
    const args = ['serve'];
    if (process.env.DEVICES_DEBUG) args.push('--debug');
    let child: SpawnedCuProcess;
    try {
      child = spawnProcess(binary!, args, {
        // stdin stays an open pipe: closing it (or the agent dying) makes the
        // service shut down and remove endpoint.json instead of lingering.
        stdio: ['pipe', 'pipe', 'pipe'],
        windowsHide: true,
        env,
      });
    } catch (error) {
      handleSpawnError(error as Error);
      return;
    }
    current = child;
    currentPid = typeof child.pid === 'number' ? child.pid : null;
    external = false;
    childExited = false;
    const flushStdout = pipeLines(child.stdout, appendCuLog);
    const flushStderr = pipeLines(child.stderr, appendCuLog);
    child.once('error', (error) => {
      flushStdout();
      flushStderr();
      if (current !== child) return;
      current = null;
      currentPid = null;
      childExited = true;
      handleSpawnError(error);
    });
    child.once('exit', (code, signal) => {
      flushStdout();
      flushStderr();
      if (current !== child) return;
      current = null;
      currentPid = null;
      childExited = true;
      clearDiscovery();
      if (stopping) return;
      const detail = signal ? `signal ${signal}` : `code ${code}`;
      scheduleRestart(`意外退出 (${detail})`);
    });
  }

  launch();
  const ready = await waitForReady();
  if (ready) {
    adopt(ready, `CU 服务就绪: ${ready.endpoint.base_url}`);
  } else if (!stopping && !disabled && !childExited && !isAborted()) {
    log.warn(`desk-cu 未在 ${readinessTimeoutMs}ms 内就绪；后台继续重新发现，CU API 暂不可用`);
    startRediscovery();
  }

  const service: CuService = {
    get baseUrl() { return currentBaseUrl; },
    get pid() { return currentPid; },
    get external() { return external; },
    stop() {
      if (stopPromise) return stopPromise;
      stopPromise = (async () => {
        stopping = true;
        clearRestart();
        clearDiscovery();
        if (external && current === null) {
          log.debug('CU 服务不是本次 agent 拉起的，保留运行');
          return;
        }
        const child = current;
        if (!child || childExited) return;
        const exited = async (): Promise<boolean> => {
          for (let waited = 0; waited < stopGraceMs; waited += 50) {
            if (childExited) return true;
            await new Promise<void>((done) => { setTimeout(done, 50); });
          }
          return childExited;
        };
        // Close the parent-death pipe first: this is the graceful path on
        // Windows, where signals terminate the process immediately.
        try { child.stdin?.end(); } catch { /* already closed */ }
        if (await exited()) return;
        try { child.kill('SIGTERM'); } catch { /* gone */ }
        if (await exited()) return;
        try { child.kill('SIGKILL'); } catch { /* gone */ }
        await exited();
      })();
      return stopPromise;
    },
  };

  if (signal) {
    const onAbort = () => { void service.stop().catch(() => { /* reaping is best effort */ }); };
    if (signal.aborted) onAbort();
    else signal.addEventListener('abort', onAbort, { once: true });
  }
  return service;
}
