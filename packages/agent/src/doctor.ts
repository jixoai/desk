import { spawn } from 'node:child_process';
import { BRAND } from '@gaubee/devices-shared';
import { loadConfig } from './config.js';
import { isMac } from './paths.js';
import { packageVersion } from './version.js';
import { resolveScreenRelayCli, runScreenRelay, screenRelayStatus } from './screen-relay.js';
import type { Logger } from './log.js';

const PANES = {
  screen: 'x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture',
  accessibility: 'x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility',
};

function openPane(kind: keyof typeof PANES): void {
  if (!isMac) return;
  spawn('open', [PANES[kind]], { detached: true, stdio: 'ignore' }).unref();
}

export async function runDoctor(options: { json: boolean; open: boolean; port: number }, log: Logger): Promise<number> {
  const report: Record<string, unknown> = { version: packageVersion(), platform: process.platform };
  let ok = true;

  try {
    report.screenRelayCli = resolveScreenRelayCli();
  } catch (error) {
    report.screenRelayCli = null;
    report.screenRelayError = (error as Error).message;
    ok = false;
  }

  if (report.screenRelayCli) {
    const doctor = await runScreenRelay(['doctor'], { timeoutMs: 60_000 });
    const text = (doctor.stdout + doctor.stderr).trim();
    report.screenRelayDoctor = text;
    const permissionsFailed = /permissions:\s*fail|permission is missing/i.test(text);
    const engineMissing = /relay-engine not found|backend.*not built/i.test(text);
    if (permissionsFailed) {
      ok = false;
      if (options.open) { openPane('screen'); openPane('accessibility'); }
    }
    if (engineMissing) ok = false;
  }

  const status = await screenRelayStatus();
  report.session = status ? { state: status.state, port: status.port, url: status.url } : null;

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
    line('screen-relay', report.screenRelayCli ?? '未找到');
    line('session', status ? `${status.state} :${status.port}` : '未启动');
    line('enrolled', config ? `${config.name} (${config.slug})` : '否');
    if (config) line('relay', config.serverUrl);
    line('relay reachable', report.relayReachable ?? '未知');
    console.log('');
    if (typeof report.screenRelayDoctor === 'string') {
      console.log('  screen-relay doctor:');
      for (const textLine of report.screenRelayDoctor.split('\n')) console.log(`    ${textLine}`);
      console.log('');
    }
    if (!ok) {
      console.log('  需要处理:');
      if (typeof report.screenRelayDoctor === 'string' && /permission is missing/i.test(report.screenRelayDoctor)) {
        console.log('    macOS 权限未授予。请到「系统设置 > 隐私与安全性」打开:');
        console.log('      · 屏幕与系统音频录制');
        console.log('      · 辅助功能');
        console.log('    勾选「启动本命令的终端 App」（Terminal / iTerm / DeepSeek Harness 等），');
        console.log('    然后完全退出并重新打开该 App，再运行 devices up / devices lan。');
        if (isMac) console.log('    （加 --open 可直接打开对应设置面板）');
      }
      if (!config) console.log('    先注册设备: devices enroll <serverUrl> --code <CODE>');
      console.log('');
    }
    if (config) {
      console.log(`  控制入口: ${config.viewerHost}`);
      console.log('');
    }
  }
  return ok ? 0 : 1;
}