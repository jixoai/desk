import { spawn } from 'node:child_process';
import { closeSync, linkSync, mkdirSync, openSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { setTimeout as wait } from 'node:timers/promises';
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

function acquireAgentLock(): () => void {
  const lockPath = pidPath() + '.lock';
  mkdirSync(stateDir(), { recursive: true });
  for (let attempt = 0; attempt < 500; attempt++) {
    try {
      mkdirSync(lockPath);
      try { writeFileSync(lockPath + '/owner', String(process.pid)); } catch (error) {
        rmSync(lockPath, { recursive: true, force: true });
        throw error;
      }
      return () => {
        try { if (Number(readFileSync(lockPath + '/owner', 'utf8')) === process.pid) rmSync(lockPath, { recursive: true, force: true }); } catch { /* lock vanished */ }
      };
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== 'EEXIST') throw error;
      let owner: number | null = null;
      try { owner = Number(readFileSync(lockPath + '/owner', 'utf8')); } catch {
        try { if (Date.now() - statSync(lockPath).mtimeMs > 2000) rmSync(lockPath, { recursive: true, force: true }); } catch { /* lock vanished */ }
      }
      if (owner && !isAlive(owner)) rmSync(lockPath, { recursive: true, force: true });
      Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 10);
    }
  }
  throw new Error('等待 agent PID 锁超时');
}

/** Publish a complete PID atomically before starting an engine or bridge. */
export function claimAgentPid(reservationPid = Number(process.env.DESK_AGENT_RESERVATION_PID) || null): void {
  const releaseLock = acquireAgentLock();
  try {
    const previous = readPid();
    if (previous === process.pid) return;
    const inheritedReservation = previous === reservationPid && reservationPid === process.ppid;
    if (previous && isAlive(previous) && !inheritedReservation) throw new Error('agent 已在运行 (pid ' + previous + ')');
    if (previous !== null) rmSync(pidPath(), { force: true });
    const temp = pidPath() + '.' + process.pid;
    try {
      writeFileSync(temp, String(process.pid));
      linkSync(temp, pidPath());
    } finally {
      rmSync(temp, { force: true });
    }
  } finally {
    releaseLock();
  }
}

export function removePidFile(): void {
  try { rmSync(pidPath(), { force: true }); } catch { /* ignore */ }
}

/** 以 detached 子进程方式启动 `desk up --foreground`。 */
export async function startDaemon(log: Logger, port = 8080): Promise<DaemonStatus> {
  const releaseLock = acquireAgentLock();
  let child: ReturnType<typeof spawn> | undefined;
  try {
    const existing = daemonStatus();
    if (existing.running) throw new Error(`已在后台运行 (pid ${existing.pid})。先运行 desk down。`);
    const stale = readPid();
    if (stale !== null) rmSync(pidPath(), { force: true });
    const out = openSync(logPath(), 'a');
    const cliPath = fileURLToPath(import.meta.url).replace(/daemon\.js$/, 'cli.js');
    try {
      child = spawn(process.execPath, [cliPath, 'up', '--foreground', '--port', String(port)], {
        detached: true,
        stdio: ['ignore', out, out],
        windowsHide: true,
        env: { ...process.env, DEVICES_DAEMON: '1' },
      });
    } finally { closeSync(out); }
    if (!child.pid) throw new Error('未能创建后台 agent 子进程');
    // Publish the child's PID while holding the same lock that `desk down` uses.
    // The child cannot claim startup until the lock is released, so down can always
    // find and cancel a process that is still starting.
    writePidFile(child.pid);
  } catch (error) {
    if (child?.pid && readPid() === child.pid) rmSync(pidPath(), { force: true });
    child?.kill('SIGTERM');
    throw error;
  } finally {
    releaseLock();
  }

  child!.unref();
  const pid = child!.pid!;
  for (let attempt = 0; attempt < 100; attempt++) {
    if (readPid() !== pid || !isAlive(pid)) throw new Error('后台 agent 未能启动，请检查 desk logs');
    await wait(50);
    if (child!.exitCode !== null || child!.signalCode !== null) throw new Error('后台 agent 启动后立即退出，请检查 desk logs');
    if (attempt >= 1) return { running: true, pid };
  }
  try { process.kill(pid, 'SIGTERM'); } catch { /* already exited */ }
  throw new Error('后台 agent 启动确认超时');
}

export async function stopDaemon(log: Logger, downEngine = screenRelayDown): Promise<void> {
  const releaseLock = acquireAgentLock();
  try {
    const { running, pid } = daemonStatus();
    if (!running || !pid) {
      const stale = readPid();
      if (stale && !isAlive(stale) && readPid() === stale) removePidFile();
      log.info('后台 agent 未在运行，未停止 screen-relay');
      return;
    }
    try { process.kill(pid, 'SIGTERM'); } catch { /* ignore */ }
    for (let i = 0; i < 50; i++) {
      if (!isAlive(pid)) break;
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
    if (isAlive(pid)) {
      try { process.kill(pid, 'SIGKILL'); } catch { /* ignore */ }
      log.warn(`强制结束了 agent 进程 (pid ${pid})`);
    }
    if (isAlive(pid)) throw new Error(`agent 进程 ${pid} 仍在运行，保留 screen-relay 状态`);
    if (readPid() === pid) removePidFile();
    await downEngine();
    log.info('后台 agent 已停止');
    log.info('screen-relay 会话已停止');
  } finally {
    releaseLock();
  }
}
