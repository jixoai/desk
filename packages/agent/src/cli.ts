#!/usr/bin/env node
import { existsSync, readFileSync, realpathSync } from 'node:fs';
import { arch, hostname, platform, release } from 'node:os';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { BRAND, PACKAGE_NAME, type AgentHello } from '@fde2e/desk-shared';
import { loadConfig, requireConfig } from './config.js';
import { startCuService, type CuService } from './cu.js';
import { claimAgentPid, daemonStatus, readPid, removePidFile, startDaemon, stopDaemon } from './daemon.js';
import { runDoctor } from './doctor.js';
import { checkEngine, engineLogTail, ensureEngineWithRetry, recoverEngine, stopEngine, type EngineHandle } from './engine.js';
import { enrollDevice } from './enroll.js';
import { runLan } from './lan.js';
import { bold, createLogger, dim, green, red, yellow } from './log.js';
import { logPath } from './paths.js';
import { startRtcBridge, type RtcBridge } from './rtc.js';
import { engineControlStatus, engineTokenFromFile } from './engine-control.js';
import { serviceInstall, serviceStatus, serviceUninstall } from './service.js';
import { readPauseState, writePauseState } from './pause.js';
import { TunnelClient } from './tunnel.js';
import { packageVersion } from './version.js';
import { kernelInfo } from './kernel.js';

const log = createLogger('desk');

const HELP = `${bold(BRAND)} — 注册设备并通过浏览器远程控制（desk 自有引擎内核）

${bold('用法')}
  desk <命令> [参数]

${bold('命令')}
  enroll <serverUrl> --code <CODE> [--name 名称]   把本机注册到 relay
  up [-d] [--port 8080]                            启动 desk 引擎并连接 relay（默认前台）
  down                                             停止后台 agent 与 desk 引擎
  status [--json]                                  查看注册/在线/会话状态
  lan [--port 8080] [--proxy-port 8081] [--json]   局域网直连（无需 relay、无需证书）
  doctor [--json] [--open]                         自检：依赖、权限、连通性
  service install|uninstall|status                 开机自启 / 后台常驻
  logs [-n 50]                                     查看后台日志
  version                                          版本号

${bold('示例')}
  npx ${PACKAGE_NAME} enroll https://devices.example.com --code ABCDE-FGHJK
  desk up -d
  desk lan

${dim('macOS 首次使用需授予「屏幕与系统音频录制」和「辅助功能」权限（desk doctor --open）。')}`;

interface Parsed {
  command: string | undefined;
  positionals: string[];
  flags: Record<string, string | boolean>;
}

function parse(argv: string[]): Parsed {
  const flags: Record<string, string | boolean> = {};
  const positionals: string[] = [];
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    if (arg === '--') { positionals.push(...argv.slice(i + 1)); break; }
    if (arg.startsWith('--')) {
      const eq = arg.indexOf('=');
      if (eq !== -1) {
        flags[arg.slice(2, eq)] = arg.slice(eq + 1);
        continue;
      }
      const name = arg.slice(2);
      const next = argv[i + 1];
      if (next !== undefined && !next.startsWith('-')) { flags[name] = next; i++; }
      else flags[name] = true;
      continue;
    }
    if (arg.startsWith('-') && arg.length > 1) {
      const short = arg.slice(1);
      if (short === 'd') flags.detach = true;
      else if (short === 'h') flags.help = true;
      else if (short === 'n') {
        const next = argv[i + 1];
        if (next !== undefined && !next.startsWith('-')) { flags.n = next; i++; } else flags.n = true;
      } else flags[short] = true;
      continue;
    }
    positionals.push(arg);
  }
  return { command: positionals.shift(), positionals, flags };
}

function numberFlag(flags: Record<string, string | boolean>, name: string, fallback: number): number {
  const raw = flags[name];
  if (raw === undefined || raw === true) return fallback;
  const value = Number(raw);
  if (!Number.isFinite(value) || value <= 0) throw new Error(`--${name} 需要正整数`);
  return value;
}

function tailLines(path: string, count: number): string[] {
  if (!existsSync(path)) return [];
  const lines = readFileSync(path, 'utf8').trimEnd().split('\n');
  return lines.slice(-count);
}

async function cmdEnroll(serverUrl: string | undefined, flags: Parsed['flags']): Promise<number> {
  if (!serverUrl) throw new Error('用法: desk enroll <serverUrl> --code <CODE> [--name 名称]');
  if (typeof flags.code !== 'string') throw new Error('缺少 --code <CODE>（在控制台「添加设备」里生成）');
  const name = typeof flags.name === 'string' ? flags.name : undefined;
  const data = await enrollDevice({ serverUrl, code: flags.code, name }, log);
  console.log('');
  log.info(`设备名: ${data.device.name}`);
  log.info(`控制地址: ${data.viewerHost}`);
  console.log('');
  console.log('  下一步：');
  console.log(`    ${bold('desk up -d')}            后台运行并连接 relay`);
  console.log(`    ${bold('desk service install')}   开机自启（推荐）`);
  console.log(`    ${bold('desk lan')}               局域网直连模式`);
  console.log('');
  return 0;
}

async function cmdUp(flags: Parsed['flags']): Promise<number> {
  const port = numberFlag(flags, 'port', 8080);
  const detach = flags.detach === true || flags.d === true;
  if (detach) {
    const status = await startDaemon(log, port);
    log.info(`已在后台启动 (pid ${status.pid})`);
    log.info(`查看日志: desk logs`);
    return 0;
  }
  const config = requireConfig();
  claimAgentPid();
  process.once('exit', () => { if (readPid() === process.pid) removePidFile(); });

  let stopping = false;
  let tunnel: TunnelClient | null = null;
  let rtc: RtcBridge | null = null;
  let engineWatch: ReturnType<typeof setInterval> | undefined;
  let engineRecovery: Promise<void> | null = null;
  let bridgeRestartTimer: ReturnType<typeof setTimeout> | null = null;
  let bridgeRestartInFlight = false;
  let bridgeRestartFailures = 0;
  const cuAbort = new AbortController();
  let cu: CuService | null = null;

  async function waitWhileRunning(ms: number): Promise<void> {
    const deadline = Date.now() + ms;
    while (!stopping && Date.now() < deadline) {
      await new Promise<void>((resolve) => { setTimeout(resolve, Math.min(500, deadline - Date.now())); });
    }
  }

  function shutdown(code: number): void {
    if (stopping) return;
    stopping = true;
    void stopEngine(log);
    if (engineWatch) clearInterval(engineWatch);
    if (bridgeRestartTimer) clearTimeout(bridgeRestartTimer);
    cuAbort.abort();
    tunnel?.stop();
    rtc?.stop();
    // Reap desk-cu before exiting. Its stdin pipe is the graceful path: the
    // service exits and removes endpoint.json on EOF (SIGKILL of the agent is
    // covered by the OS closing the pipe).
    const finish = () => process.exit(code);
    if (cu) void cu.stop().then(finish, finish);
    else finish();
  }

  process.once('SIGINT', () => { log.info('收到 SIGINT，正在退出…'); shutdown(0); });
  process.once('SIGTERM', () => { log.info('收到 SIGTERM，正在退出…'); shutdown(0); });

  // CU is independent of engine/bridge. Do not await readiness here: remote
  // control startup must not wait up to the CU readiness timeout. A later
  // SIGINT/SIGTERM aborts it and reaps a child that was already launched.
  void startCuService({ log, signal: cuAbort.signal })
    .then((service) => { cu = service; return service; })
    .catch((error: unknown) => {
      log.warn('CU 服务启动失败: ' + (error as Error).message);
      return null;
    });

  // Engine failures keep the agent (and CU) resident. ensureEngineWithRetry
  // bounds each retry cycle; if one cycle is exhausted we wait and retry again
  // instead of exiting or killing CU.
  let engine: EngineHandle | null = null;
  while (!stopping && !engine) {
    engine = await ensureEngineWithRetry({ mode: { port }, log, isStopping: () => stopping });
    if (!engine && !stopping) {
      log.error('desk 引擎多轮启动失败；agent 与 CU 服务保持运行，60s 后继续重试');
      await waitWhileRunning(60_000);
    }
  }
  if (!engine || stopping) return 0;
  const engineHandle = engine;

  log.info(`desk 引擎就绪: 127.0.0.1:${engineHandle.port}${engineHandle.token ? '（已生成 token）' : ''}`);

  async function startBridge(): Promise<boolean> {
    if (stopping) return false;
    if (rtc) { rtc.stop(); rtc = null; }
    try {
      const bridge = await startRtcBridge({
        enginePort: engineHandle.port,
        token: engineHandle.token,
        tokenFile: engineHandle.status.tokenFile,
        log,
      });
      if (!bridge) return false;
      if (stopping) { bridge.stop(); return false; }
      rtc = bridge;
      tunnel?.setRtcPort(bridge.port);
      bridgeRestartFailures = 0;
      bridge.onExit = () => {
        if (rtc === bridge) rtc = null;
        tunnel?.setRtcPort(undefined);
        scheduleBridgeRestart();
      };
      log.info(`WebRTC 桥就绪: 127.0.0.1:${bridge.port}`);
      return true;
    } catch (error) {
      log.warn('WebRTC 桥启动失败（远程控制回退 WebSocket）: ' + (error as Error).message);
      return false;
    }
  }

  function scheduleBridgeRestart(): void {
    if (stopping || bridgeRestartTimer || bridgeRestartInFlight) return;
    if (bridgeRestartFailures >= 5) {
      log.error('WebRTC 桥连续 5 次重建失败，继续使用 WebSocket 串流（agent 与 CU 保持运行）');
      return;
    }
    const delay = Math.min(1_000 * 2 ** bridgeRestartFailures, 30_000);
    bridgeRestartFailures += 1;
    log.warn(`WebRTC 桥已退出，${delay}ms 后尝试重建（期间回退 WebSocket）`);
    bridgeRestartTimer = setTimeout(() => {
      bridgeRestartTimer = null;
      if (stopping) return;
      bridgeRestartInFlight = true;
      void startBridge()
        .catch((error: unknown) => { log.warn('WebRTC 桥重建失败: ' + (error as Error).message); })
        .finally(() => {
          bridgeRestartInFlight = false;
          if (!rtc && !stopping) scheduleBridgeRestart();
        });
    }, delay);
    bridgeRestartTimer.unref?.();
  }

  async function recoverEngineLoop(handle: EngineHandle): Promise<void> {
    try {
      if (await recoverEngineOnce(handle)) return;
      while (!stopping) {
        log.error('desk 引擎不可用，后台恢复中（CU 服务保持可用）');
        const next = await ensureEngineWithRetry({
          mode: { port: handle.port }, log, isStopping: () => stopping, maxAttempts: 8,
        });
        if (!next) {
          if (stopping) return;
          log.error('desk 引擎本轮恢复失败；agent 与 CU 保持运行，60s 后继续重试');
          await waitWhileRunning(60_000);
          continue;
        }
        handle.port = next.port;
        handle.token = next.token;
        handle.status = next.status;
        tunnel?.setEnginePort(next.port);
        log.info('desk 引擎已恢复，隧道继续使用原端口');
        if (!rtc) scheduleBridgeRestart();
        return;
      }
    } catch (error) {
      log.error('desk 引擎恢复异常（agent 与 CU 保持运行）: ' + (error as Error).message);
    }
  }

  async function recoverEngineOnce(handle: EngineHandle): Promise<boolean> {
    if (await recoverEngine(handle, log)) {
      tunnel?.setEnginePort(handle.port);
      log.info('desk 引擎已恢复，隧道继续使用原端口');
      if (!rtc) scheduleBridgeRestart();
      return true;
    }
    return false;
  }

  await startBridge();

  // 内核指纹要上报：客户端与控制台据此判断"是不是在跑旧内核"，而不是靠猜路径。
  const kernel = await kernelInfo((rtc as RtcBridge | null)?.port, log);
  log.info('内核版本 agent=' + kernel.agent + ' bridge=' + kernel.bridge + ' engine=' + (kernel.engine ?? 'unknown'));
  const hello: AgentHello = {
    type: 'hello',
    slug: config.slug,
    name: config.name,
    platform: platform(),
    arch: arch(),
    hostname: hostname(),
    agentVersion: packageVersion(),
    kernel,
  };

  // 暂停态在构造前读一次，既能打日志、也让构造参数有明确来源。
  const pauseState = readPauseState();
  log.info(pauseState.paused
    ? '自动重连处于暂停态（since ' + (pauseState.since ?? 'unknown') + '）'
    : '自动重连正常（未暂停）');

  tunnel = new TunnelClient({
    serverUrl: config.serverUrl,
    deviceToken: config.token,
    enginePort: engineHandle.port,
    rtcPort: (rtc as RtcBridge | null)?.port,
    // Re-read the file instead of the startup snapshot: a restarted engine rotates the token
    // and would otherwise reject every later connection from this agent.
    getEngineToken: () => engineTokenFromFile(engineHandle.status.tokenFile) ?? engineHandle.token,
    hello,
    log,
    paused: pauseState.paused,
    onPausedChange: (paused) => {
      writePauseState(paused);
      log.info(paused ? '自动重连已暂停（人工强制重连仍可用）' : '自动重连已恢复');
    },
    rtcSessions: async () => {
      if (!rtc) return [];
      const response = await fetch(`http://127.0.0.1:${rtc.port}/sessions`, { signal: AbortSignal.timeout(1200) });
      if (!response.ok) throw new Error('无法获取桥会话列表 ' + response.status);
      const value = await response.json() as { sessions?: Array<{ id: string; viewerId?: string; codec: string; ip: string | null; userAgent: string | null; openedAt: number }> };
      return Array.isArray(value.sessions) ? value.sessions : [];
    },
    onCommand: async (action) => {
      if (action !== 'pause' || !rtc) return;
      const response = await fetch(`http://127.0.0.1:${rtc.port}/sessions`, { signal: AbortSignal.timeout(1200) });
      if (!response.ok) throw new Error('无法获取桥会话列表 ' + response.status);
      const value = await response.json() as { sessions?: Array<{ id: string }> };
      if (!Array.isArray(value.sessions)) throw new Error('桥会话列表格式错误');
      await Promise.all(value.sessions.map(async session => {
        const closed = await fetch(`http://127.0.0.1:${rtc!.port}/sessions/${encodeURIComponent(session.id)}`, { method: 'DELETE', signal: AbortSignal.timeout(1500) });
        if (!closed.ok && closed.status !== 404) throw new Error('未能关闭桥会话 ' + closed.status);
      }));
    },
    // A rejected device token is not an engine/bridge failure: keep the agent
    // and CU alive instead of reaping CU. The user can fix enrollment and
    // restart the agent explicitly.
    onFatal: (message) => {
      log.error(message);
      log.warn('agent 与 CU 服务保持运行；修复注册信息后执行 desk down && desk up -d');
    },
  });

  tunnel.start();
  // A slow status command may outlast an interval. Never let overlapping checks decide
  // the fate of the same process independently.
  let checking = false;
  engineWatch = setInterval(() => {
    if (stopping || checking) return;
    checking = true;
    void (async () => {
      try {
        if (await checkEngine(engineHandle) || stopping) return;
        if (engineRecovery) return;
        log.error(`desk 引擎已停止响应 127.0.0.1:${engineHandle.port}，后台恢复（CU 服务保持可用）`);
        engineRecovery = recoverEngineLoop(engineHandle).finally(() => { engineRecovery = null; });
      } catch (error) {
        log.error('引擎检查异常（agent 与 CU 保持运行）: ' + (error as Error).message);
      } finally {
        checking = false;
      }
    })();
  }, 5000);
  engineWatch.unref();

  log.info(`设备: ${bold(config.name)} (${config.slug})`);
  log.info(`控制入口: ${config.viewerHost}`);
  if (process.env.DEVICES_DAEMON !== '1') {
    log.info(dim('前台运行中，Ctrl-C 退出；后台常驻用 desk up -d'));
  }
  await new Promise<void>(() => { /* 常驻 */ });
  return 0;
}

async function cmdStatus(flags: Parsed['flags']): Promise<number> {
  const config = loadConfig();
  const daemon = daemonStatus();
  const control = await engineControlStatus();
  const session = control && control.ok === true
    ? { state: String(control.state ?? (control.ready ? 'ready' : 'stopped')), port: typeof control.port === 'number' ? control.port : undefined }
    : null;
  let relayOk: boolean | null = null;
  if (config) {
    try {
      const response = await fetch(`${config.serverUrl}/api/health`, { signal: AbortSignal.timeout(6000) });
      relayOk = response.ok;
    } catch { relayOk = false; }
  }
  const report = {
    version: packageVersion(),
    enrolled: Boolean(config),
    device: config ? { name: config.name, slug: config.slug, serverUrl: config.serverUrl, viewerHost: config.viewerHost } : null,
    daemon,
    session: session ? { state: session.state, port: session.port } : null,
    relayReachable: relayOk,
  };
  if (flags.json === true) {
    process.stdout.write(JSON.stringify(report, null, 2) + '\n');
    return 0;
  }
  console.log('');
  console.log(`  ${bold(BRAND)} ${dim('v' + report.version)}`);
  console.log('');
  if (config) {
    console.log(`  设备          ${config.name} (${config.slug})`);
    console.log(`  控制地址      ${config.viewerHost}`);
    console.log(`  relay         ${config.serverUrl} ${relayOk === null ? '' : relayOk ? green('可达') : red('不可达')}`);
  } else {
    console.log(`  设备          ${yellow('未注册 — desk enroll <serverUrl> --code <CODE>')}`);
  }
  console.log(`  后台 agent    ${daemon.running ? green(`运行中 (pid ${daemon.pid})`) : dim('未运行')}`);
  console.log(`  desk 引擎     ${session ? `${session.state} :${session.port ?? '?'}` : dim('未启动')}`);
  console.log('');
  return 0;
}

async function cmdLan(flags: Parsed['flags']): Promise<number> {
  const port = numberFlag(flags, 'port', 8080);
  const proxyPort = numberFlag(flags, 'proxy-port', port + 1);
  const bind = typeof flags.bind === 'string' ? flags.bind : '0.0.0.0';
  await runLan({ port, proxyPort, bind, json: flags.json === true, log }, log);
  return 0;
}

async function cmdLogs(flags: Parsed['flags']): Promise<number> {
  const count = numberFlag(flags, 'n', 80);
  const lines = tailLines(logPath(), count);
  if (lines.length === 0) { log.info(`暂无日志（${logPath()}）`); return 0; }
  console.log(lines.join('\n'));
  return 0;
}

function cmdService(action: string | undefined): number {
  if (action === 'install') { serviceInstall(log); return 0; }
  if (action === 'uninstall') { serviceUninstall(log); return 0; }
  if (action === 'status') { console.log(serviceStatus()); return 0; }
  throw new Error('用法: desk service install|uninstall|status');
}

async function cmdDoctor(flags: Parsed['flags']): Promise<number> {
  return runDoctor({ json: flags.json === true, open: flags.open === true, port: numberFlag(flags, 'port', 8080) }, log);
}

export async function main(argv: string[] = process.argv.slice(2)): Promise<number> {
  const parsed = parse(argv);
  if (parsed.flags.help === true || parsed.flags.h === true || parsed.command === undefined || parsed.command === 'help') {
    console.log(HELP);
    return 0;
  }
  switch (parsed.command) {
    case 'version': console.log(packageVersion()); return 0;
    case 'enroll': return cmdEnroll(parsed.positionals[0], parsed.flags);
    case 'up': return cmdUp(parsed.flags);
    case 'down': await stopDaemon(log); return 0;
    case 'status': return cmdStatus(parsed.flags);
    case 'lan': return cmdLan(parsed.flags);
    case 'doctor': return cmdDoctor(parsed.flags);
    case 'service': return cmdService(parsed.positionals[0]);
    case 'logs': return cmdLogs(parsed.flags);
    default: throw new Error(`未知命令: ${parsed.command}（devices --help）`);
  }
}

/**
 * 判断当前模块是否被直接执行。
 * npm 安装后的 bin 是指向 dist 的软链，argv[1] 与 import.meta.url 不同，
 * 必须用 realpath 归一化后再比较，否则全局安装的 CLI 会静默不执行。
 */
function isMainEntry(): boolean {
  const arg = process.argv[1];
  if (!arg) return false;
  try {
    return realpathSync(arg) === realpathSync(fileURLToPath(import.meta.url));
  } catch {
    return false;
  }
}

if (isMainEntry()) {
  main()
    .then((code) => process.exit(code))
    .catch((error: unknown) => {
      const message = error instanceof Error ? error.message : String(error);
      console.error(red('错误: ') + message);
      process.exit(1);
    });
}
