import { spawnSync } from 'node:child_process';
import { mkdirSync, rmSync, writeFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { isLinux, isMac, logPath } from './paths.js';
import type { Logger } from './log.js';

const LABEL = 'com.gaubee.devices';
const UNIT = 'gaubee-devices.service';

function cliPath(): string {
  return fileURLToPath(import.meta.url).replace(/service\.js$/, 'cli.js');
}

function run(command: string, args: string[], allowFailure = false): string {
  const result = spawnSync(command, args, { encoding: 'utf8' });
  const output = `${result.stdout ?? ''}${result.stderr ?? ''}`.trim();
  if (result.status !== 0 && !allowFailure) {
    throw new Error(`${command} ${args.join(' ')} 失败: ${output || result.status}`);
  }
  return output;
}

function macPlistPath(): string { return join(homedir(), 'Library', 'LaunchAgents', `${LABEL}.plist`); }
function linuxUnitPath(): string { return join(homedir(), '.config', 'systemd', 'user', UNIT); }

function macPlist(): string {
  const node = process.execPath;
  const script = cliPath();
  const envPath = process.env.PATH || '/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin';
  return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>${LABEL}</string>
  <key>ProgramArguments</key>
  <array>
    <string>${escapeXml(node)}</string>
    <string>${escapeXml(script)}</string>
    <string>up</string>
    <string>--foreground</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict><key>PATH</key><string>${escapeXml(envPath)}</string></dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>ProcessType</key><string>Background</string>
  <key>StandardOutPath</key><string>${escapeXml(logPath())}</string>
  <key>StandardErrorPath</key><string>${escapeXml(logPath())}</string>
</dict>
</plist>
`;
}

function linuxUnit(): string {
  const envPath = process.env.PATH || '/usr/local/bin:/usr/bin:/bin';
  return `[Unit]
Description=Devices agent (gaubee-devices)
After=network-online.target

[Service]
Type=simple
ExecStart=${process.execPath} ${cliPath()} up --foreground
Restart=always
RestartSec=5
Environment=PATH=${envPath}

[Install]
WantedBy=default.target
`;
}

function escapeXml(value: string): string {
  return value.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

export function serviceInstall(log: Logger): void {
  if (isMac) {
    const path = macPlistPath();
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, macPlist());
    const uid = process.getuid?.() ?? 501;
    run('launchctl', ['bootout', `gui/${uid}/${LABEL}`], true);
    run('launchctl', ['bootstrap', `gui/${uid}`, path]);
    run('launchctl', ['kickstart', '-k', `gui/${uid}/${LABEL}`], true);
    log.info(`已安装 LaunchAgent: ${path}`);
    log.info('开机自启 + 崩溃自动重启已生效。用 devices status / devices logs 查看状态。');
    return;
  }
  if (isLinux) {
    const path = linuxUnitPath();
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, linuxUnit());
    run('systemctl', ['--user', 'daemon-reload']);
    run('systemctl', ['--user', 'enable', '--now', UNIT]);
    log.info(`已安装 systemd 用户服务: ${path}`);
    log.info('提示: 未登录时也想保持运行，执行: sudo loginctl enable-linger $USER');
    return;
  }
  throw new Error('当前平台暂不支持 service install（仅 macOS / Linux）');
}

export function serviceUninstall(log: Logger): void {
  if (isMac) {
    const path = macPlistPath();
    const uid = process.getuid?.() ?? 501;
    run('launchctl', ['bootout', `gui/${uid}/${LABEL}`], true);
    rmSync(path, { force: true });
    log.info(`已移除 LaunchAgent: ${path}`);
    return;
  }
  if (isLinux) {
    run('systemctl', ['--user', 'disable', '--now', UNIT], true);
    rmSync(linuxUnitPath(), { force: true });
    run('systemctl', ['--user', 'daemon-reload'], true);
    log.info('已移除 systemd 用户服务');
    return;
  }
  throw new Error('当前平台暂不支持 service uninstall');
}

export function serviceStatus(): string {
  if (isMac) {
    const uid = process.getuid?.() ?? 501;
    return run('launchctl', ['print', `gui/${uid}/${LABEL}`], true) || '未安装 LaunchAgent';
  }
  if (isLinux) {
    return run('systemctl', ['--user', 'status', UNIT, '--no-pager'], true) || '未安装 systemd 服务';
  }
  return '当前平台不支持 service';
}