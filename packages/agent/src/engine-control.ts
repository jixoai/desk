// desk-engine.app 控制口（macOS）：通过 0600 Unix socket 与 launcher 说话。
//
// launcher 是持有 TCC 权限的责任进程：屏幕录制/辅助功能记在 dev.fde2e.engine
// 名下，而不是 node 或终端。agent 与 fde2e desk.app 只通过这个控制口让它起停引擎、
// 报告权限状态；launcher 自己维护 engine-status.json / engine-permissions.json。

import { spawnSync } from 'node:child_process';
import { accessSync, constants, existsSync, mkdirSync, readFileSync, statSync } from 'node:fs';
import net from 'node:net';
import { homedir, platform } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { stateDir } from './paths.js';

export const ENGINE_BUNDLE_ID = 'dev.fde2e.engine';
export const ENGINE_APP_NAME = 'desk-engine.app';

export interface EnginePermissions {
  screenRecording: boolean;
  accessibility: boolean;
  /** IOHIDCheckAccess 原始值：0 已授权 / 1 被拒 / 2 未决定。 */
  inputMonitoring: number;
  bundlePath?: string;
  pid?: number;
  updatedAt?: number;
  [key: string]: unknown;
}

export function normalizePermissions(raw: unknown): EnginePermissions {
  const record = raw && typeof raw === 'object' ? raw as Record<string, unknown> : {};
  const number = (value: unknown, fallback: number): number => {
    if (typeof value === 'number' && Number.isFinite(value)) return value;
    if (value === true) return 1;
    if (value === false) return 0;
    return fallback;
  };
  return {
    ...record,
    screenRecording: Boolean(record.screenRecording),
    accessibility: Boolean(record.accessibility),
    inputMonitoring: number(record.inputMonitoring, 2),
  };
}

export function engineSocketPath(): string {
  const explicit = process.env.DESK_ENGINE_SOCKET?.trim();
  return explicit || join(stateDir(), 'desk-engine.sock');
}

export function engineTokenPath(): string {
  const explicit = process.env.DESK_ENGINE_TOKEN_FILE?.trim();
  return explicit || join(stateDir(), 'engine.token');
}

export function enginePermissionsFile(): string {
  return join(stateDir(), 'engine-permissions.json');
}

export function engineStatusFile(): string {
  return join(stateDir(), 'engine-status.json');
}

export function engineLogPath(): string {
  return join(stateDir(), 'engine.log');
}

/** 定位 desk-engine.app：env → /Applications → ~/Applications → 源码树开发产物。 */
export function resolveEngineApp(here: string = fileURLToPath(new URL('.', import.meta.url))): string | null {
  const explicit = process.env.DESK_ENGINE_APP?.trim();
  if (explicit && existsSync(explicit)) return explicit;
  const candidates = [
    '/Applications/desk-engine.app',
    join(homedir(), 'Applications', ENGINE_APP_NAME),
    resolve(here, `../../../apps/desk-engine/.nsh/out/${ENGINE_APP_NAME}`),
    resolve(here, `../../apps/desk-engine/.nsh/out/${ENGINE_APP_NAME}`),
    resolve(here, `../apps/desk-engine/.nsh/out/${ENGINE_APP_NAME}`),
  ];
  for (const candidate of candidates) {
    try {
      if (statSync(join(candidate, 'Contents', 'Info.plist')).isFile()) return candidate;
    } catch { /* keep looking */ }
  }
  return null;
}

export function engineAppExecutable(app: string): string {
  return join(app, 'Contents', 'MacOS', 'desk-engine');
}

function rawControlRequest(request: Record<string, unknown>, timeoutMs = 5_000): Promise<Record<string, unknown> | null> {
  const socket = engineSocketPath();
  return new Promise((resolveResult) => {
    let settled = false;
    const finish = (value: Record<string, unknown> | null): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      socketClient.destroy();
      resolveResult(value);
    };
    const socketClient = net.connect(socket, () => {
      socketClient.write(JSON.stringify(request) + '\n');
    });
    let text = '';
    socketClient.setEncoding('utf8');
    socketClient.on('data', (chunk: string) => { text += chunk; });
    socketClient.on('end', () => {
      try { finish(JSON.parse(text.trim().split('\n').at(-1) ?? '') as Record<string, unknown>); }
      catch { finish(null); }
    });
    socketClient.on('error', () => finish(null));
    const timer = setTimeout(() => finish(null), timeoutMs);
  });
}

/** 向 desk-engine.app 控制口发一条 JSON 命令；socket 不存在或超时返回 null。 */
export async function engineControl(request: Record<string, unknown>, timeoutMs = 5_000): Promise<Record<string, unknown> | null> {
  return rawControlRequest(request, timeoutMs);
}

export async function engineControlStatus(timeoutMs = 5_000): Promise<Record<string, unknown> | null> {
  return engineControl({ cmd: 'status' }, timeoutMs);
}

/** 打开 desk-engine.app（LaunchServices → TCC 归因到 bundle）并等待控制口就绪。 */
export async function openEngineApp(extraArgs: string[] = [], timeoutMs = 10_000): Promise<boolean> {
  const app = resolveEngineApp();
  if (!app) return false;
  const socket = engineSocketPath();
  const tokenFile = engineTokenPath();
  mkdirSync(dirname(socket), { recursive: true });
  const args = ['-g', '-n', '-a', app, '--args', '--socket', socket, '--token-file', tokenFile, '--log', engineLogPath(), ...extraArgs];
  const opened = spawnSync('/usr/bin/open', args, { encoding: 'utf8' });
  if (opened.status !== 0) return false;
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const status = await engineControlStatus(1_000);
    if (status?.ok === true) return true;
    await new Promise((r) => setTimeout(r, 150));
  }
  return false;
}

export async function ensureEngineAppRunning(): Promise<boolean> {
  const status = await engineControlStatus(1_000);
  if (status?.ok === true) return true;
  if (!resolveEngineApp()) return false;
  return openEngineApp(['--idle']);
}

/** 让 launcher 主动请求某项系统权限（会弹系统提示并在 TCC 登记 dev.fde2e.engine）。 */
export async function requestEnginePermission(kind: 'screen' | 'accessibility' | 'input'): Promise<EnginePermissions | null> {
  if (!await ensureEngineAppRunning()) return null;
  await engineControl({ cmd: 'request', permission: kind }, 5_000);
  await new Promise((r) => setTimeout(r, 1_000));
  return readEnginePermissions();
}

export function readEnginePermissions(): EnginePermissions | null {
  try {
    return normalizePermissions(JSON.parse(readFileSync(enginePermissionsFile(), 'utf8')));
  } catch {
    const snapshot = spawnSync('/bin/cat', [enginePermissionsFile()], { encoding: 'utf8' });
    if (snapshot.status === 0) {
      try { return normalizePermissions(JSON.parse(snapshot.stdout)); } catch { /* fallthrough */ }
    }
    return null;
  }
}

export function resetEnginePermissions(): boolean {
  let ok = true;
  for (const service of ['ScreenCapture', 'Accessibility', 'ListenEvent']) {
    const result = spawnSync('/usr/bin/tccutil', ['reset', service, ENGINE_BUNDLE_ID], { encoding: 'utf8' });
    if (result.status !== 0) ok = false;
  }
  // 让持旧 TCC 状态的 launcher 退出；下次启动按新记录重新探测。
  spawnSync('/usr/bin/pkill', ['-f', `${ENGINE_APP_NAME}/Contents/MacOS/desk-engine`], { encoding: 'utf8' });
  try { spawnSync('/bin/rm', ['-f', engineSocketPath()], { encoding: 'utf8' }); } catch { /* best effort */ }
  return ok;
}

export function engineTokenFromFile(tokenFile: string | null | undefined): string | null {
  if (!tokenFile) return null;
  try {
    const token = readFileSync(tokenFile, 'utf8').trim();
    return token || null;
  } catch { return null; }
}

export function resolveEngineBinary(here: string = fileURLToPath(new URL('.', import.meta.url))): string | null {
  const explicit = process.env.DESK_ENGINE_BIN?.trim();
  const name = platform() === 'win32' ? 'relay-engine.exe' : 'relay-engine';
  const candidates: string[] = [];
  if (explicit) candidates.push(explicit);
  candidates.push(
    resolve(here, `../bin/${process.platform}-${process.arch}/${name}`),
    resolve(here, `../../bin/${process.platform}-${process.arch}/${name}`),
    resolve(here, `../../../engine/${name}`),
    resolve(here, `../../engine/${name}`),
  );
  for (const candidate of candidates) {
    try {
      accessSync(candidate, platform() === 'win32' ? constants.F_OK : constants.X_OK);
      return candidate;
    } catch { /* keep looking */ }
  }
  return null;
}

export function resolveEngineViewerDir(engineBinary: string | null, here: string = fileURLToPath(new URL('.', import.meta.url))): string | null {
  const explicit = process.env.DESK_ENGINE_VIEWER_DIR?.trim();
  const candidates: string[] = [];
  if (explicit) candidates.push(explicit);
  if (engineBinary) candidates.push(join(dirname(engineBinary), 'viewer'));
  candidates.push(resolve(here, `../bin/${process.platform}-${process.arch}/viewer`));
  candidates.push(resolve(here, `../../bin/${process.platform}-${process.arch}/viewer`));
  candidates.push(resolve(here, '../../../engine/dist/viewer'));
  candidates.push(resolve(here, '../../engine/dist/viewer'));
  for (const candidate of candidates) {
    try {
      if (statSync(join(candidate, 'index.html')).isFile() && statSync(join(candidate, 'viewer.js')).isFile()) return candidate;
    } catch { /* keep looking */ }
  }
  return null;
}

export function engineVersionFromBinary(binary: string): string | null {
  try {
    const result = spawnSync(binary, ['--version'], { encoding: 'utf8', timeout: 10_000 });
    if (result.status !== 0) return null;
    const line = result.stdout.split('\n').map((part) => part.trim()).find(Boolean);
    return line || null;
  } catch { return null; }
}
