import { spawn } from 'node:child_process';
import { closeSync, mkdirSync, openSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { logPath, pidPath, stateDir } from './paths.js';
import { screenRelayDown } from './screen-relay.js';
import type { Logger } from './log.js';

export interface DaemonStatus {
  running: boolean;
  pid: number | null;
}

export function readPid(): number | null {
  try {
    const pid = Number.parseInt(readFileSync(pidPath(), 'utf8').trim(), 10);
    return Number.isFinite(pid) && pid > 0 ? pid : null;
  } catch {
    return null;
  }
}

export function isAlive(pid: number): boolean {
  try { process.kill(pid, 0); return true; } catch { return false; }
}

export function daemonStatus(): DaemonStatus {
  const pid = readPid();
  if (pid && isAlive(pid)) return { running: true, pid };
  return { running: false, pid: null };
}

export function writePidFile(pid: number): void {
  mkdirSync(stateDir(), { recursive: true });
  writeFileSync(pidPath(), String(pid) + '\n');
}

export function removePidFile(): void {
  try { rmSync(pidPath(), { force: true }); } catch { /* ignore */ }
}

/** 以 detached 子进程方式启动 `desk up --foreground`。 */
export function startDaemon(log: Logger): DaemonStatus {
  const existing = daemonStatus();
  if (existing.running) throw new Error(`已在后台运行 (pid ${existing.pid})。先运行 desk down。`);
  mkdirSync(stateDir(), { recursive: true });
  const out = openSync(logPath(), 'a');
  try {
    const cliPath = fileURLToPath(import.meta.url).replace(/daemon\.js$/, 'cli.js');
    const child = spawn(process.execPath, [cliPath, 'up', '--foreground'], {
      detached: true,
      stdio: ['ignore', out, out],
      windowsHide: true,
      env: { ...process.env, DEVICES_DAEMON: '1' },
    });
    child.unref();
    writePidFile(child.pid ?? 0);
    return { running: true, pid: child.pid ?? 0 };
  } finally {
    closeSync(out);
  }
}

export async function stopDaemon(log: Logger): Promise<void> {
  const { running, pid } = daemonStatus();
  if (running && pid) {
    try { process.kill(pid, 'SIGTERM'); } catch { /* ignore */ }
    for (let i = 0; i < 50; i++) {
      if (!isAlive(pid)) break;
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
    if (isAlive(pid)) {
      try { process.kill(pid, 'SIGKILL'); } catch { /* ignore */ }
      log.warn(`强制结束了 agent 进程 (pid ${pid})`);
    }
    log.info('后台 agent 已停止');
  } else {
    log.info('后台 agent 未在运行');
  }
  removePidFile();
  await screenRelayDown();
  log.info('screen-relay 会话已停止');
}
