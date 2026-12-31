import { spawnSync } from 'node:child_process';
import { BRAND } from '@fde2e/desk-shared';
import { loadConfig } from './config.js';
import { isMac } from './paths.js';
import { packageVersion } from './version.js';
import { engineControlStatus, engineLogPath, engineTokenPath, ensureEngineAppRunning, normalizePermissions, readEnginePermissions, requestEnginePermission, resetEnginePermissions, resolveEngineApp, resolveEngineBinary } from './engine-control.js';
import type { Logger } from './log.js';

const PANES = {
  screen: 'x-apple.systempreferences:com.apple.settings.PrivacySecurity.extension?Privacy_ScreenCapture',
  accessibility: 'x-apple.systempreferences:com.apple.settings.PrivacySecurity.extension?Privacy_Accessibility',
};

function openPane(kind: keyof typeof PANES): void {
  if (!isMac) return;
  spawnSync('open', [PANES[kind]], { stdio: 'ignore' });
}

export async function runDoctor(options: { json: boolean; open: boolean; port: number }, log: Logger): Promise<number> {
  const report: Record<string, unknown> = { version: packageVersion(), platform: process.platform };
  let ok = true;

  const app = resolveEngineApp();
  report.engineApp = app;
  if (isMac) {
    if (!app) {
      report.engineAppError = '未找到 desk-engine.app（装到 /Applications 或 ~/Applications，或用 DESK_ENGINE_APP 指定）';
      ok = false;
    } else {
      const running = await ensureEngineAppRunning();
      report.engineAppRunning = running;
      if (!running) {
        report.engineAppError = 'desk-engine.app 无法响应控制口';
        ok = false;
      }
    }
    const status = await engineControlStatus();
    report.engine = status ? {
      state: status.state, port: status.port, ready: status.ready,
      engineVersion: status.engineVersion, error: status.error,
    } : null;
    const permissions = readEnginePermissions() ?? (status && status.permissions ? normalizePermissions(status.permissions) : null);
    report.permissions = permissions;
    if (permissions) {
      if (!permissions.screenRecording || !permissions.accessibility) {
        ok = false;
        if (options.open) {
          // 先让 bundle 主动请求，系统才会把 dev.fde2e.engine 列进隐私面板。
          for (const kind of [...(!permissions.screenRecording ? ['screen' as const] : []), ...(!permissions.accessibility ? ['accessibility' as const] : [])]) {
            await requestEnginePermission(kind);
          }
          openPane(!permissions.screenRecording ? 'screen' : 'accessibility');
        }
      }
    } else {
      report.permissionsError = 'desk-engine.app 尚未上报权限快照（启动后重试）';
      ok = false;
    }
  } else {
    const binary = resolveEngineBinary();
    report.engine = binary ? { binary } : null;
    if (!binary) {
      report.engineError = '未找到 relay-engine 内核（DESK_ENGINE_BIN 或发布包内置）';
      ok = false;
    }
  }

  const config = loadConfig();
  report.enrolled = Boolean(config);
  if (config) {
    report.device = { name: config.name, slug: config.slug, serverUrl: config.serverUrl, viewerHost: config.viewerHost };
    try {
      const response = await fetch(`${config.serverUrl}/api/health`, { signal: AbortSignal.timeout(10_000) });
      report.relayReachable = response.ok;
      if (!response.ok) ok = false;
    } catch (error) {
      report.relayReachable = false;
      report.relayError = (error as Error).message;
      ok = false;
    }
  }

  if (options.json) {
    process.stdout.write(JSON.stringify(report, null, 2) + '\n');
  } else {
    const line = (name: string, value: unknown) => console.log(`  ${name.padEnd(18)} ${String(value)}`);
    console.log('');
    console.log(`  ${BRAND} doctor`);
    console.log('');
    line('version', report.version);
    if (isMac) line('desk-engine.app', report.engineApp ?? '未找到');
    else line('relay-engine', report.engine ? (report.engine as { binary?: string }).binary ?? '未找到' : '未找到');
    const perms = report.permissions as ReturnType<typeof normalizePermissions> | null | undefined;
    if (perms) {
      line('屏幕录制', perms.screenRecording ? '已授权' : '未授权');
      line('辅助功能', perms.accessibility ? '已授权' : '未授权');
    }
    line('enrolled', config ? `${config.name} (${config.slug})` : '否');
    if (config) line('relay', config.serverUrl);
    line('relay reachable', report.relayReachable ?? '未知');
    console.log('');
    if (!ok) {
      console.log('  需要处理:');
      if (isMac && report.engineAppError) console.log('    ' + report.engineAppError);
      if (perms && (!perms.screenRecording || !perms.accessibility)) {
        console.log('    macOS 权限未授予。权限归 desk-engine.app（dev.fde2e.engine）所有，请到「系统设置 > 隐私与安全性」打开:');
        if (!perms.screenRecording) console.log('      · 屏幕录制：勾选 desk-engine');
        if (!perms.accessibility) console.log('      · 辅助功能：勾选 desk-engine');
        console.log('    勾选后重启 desk-engine.app（desk down && desk up 或重启服务）即可生效。');
        if (isMac) console.log('    （加 --open 可直接请求权限并打开对应设置面板）');
      }
      if (!config) console.log('    先注册设备: desk enroll <serverUrl> --code <CODE>');
      console.log('');
    }
    if (config) {
      console.log(`  控制入口: ${config.viewerHost}`);
      console.log('');
    }
  }
  return ok ? 0 : 1;
}
