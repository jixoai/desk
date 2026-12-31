import { spawnSync } from 'node:child_process';
import { chmodSync, mkdirSync, rmSync, writeFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { isLinux, isMac, logPath } from './paths.js';
import type { Logger } from './log.js';

const LABEL = 'com.fde2e.desk';
const UNIT = 'fde2e-desk.service';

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

/**
 * RTC/ICE 与编码策略必须随服务定义一起落到 plist/systemd，而不是只存在于安装者的 shell 里。
 *
 * 守护进程由 launchd 拉起，它的环境来自这里的 EnvironmentVariables；如果只把
 * DESK_CODEC 放在 `desk service install` 的父进程环境里，装完就丢了，策略等于没生效。
 */
const SERVICE_ENV_KEYS = [
  'DESK_ENGINE_APP',
  'DESK_ENGINE_SOCKET',
  'DESK_ENGINE_TOKEN_FILE',
  'DESK_ENGINE_DIRECT',
  'DESK_ENGINE_BIN',
  'DESK_ENGINE_VIEWER_DIR',
  'SCREEN_RELAY_AUDIO_OUTPUT',
  'SCREEN_RELAY_FPS',
  'SCREEN_RELAY_ENCODER',
  'SCREEN_RELAY_BITRATE_MIN',
  'SCREEN_RELAY_BITRATE_START',
  'SCREEN_RELAY_BITRATE_MAX',
  'DESK_CODEC',
  'DESK_RTC_FORCE_CODECS',
  'DESK_RTC_ALLOW_SOFTWARE_CODECS',
  'DESK_STUN_SERVERS',
  'DESK_TURN_SERVER',
  'DESK_TURN_USERNAME',
  'DESK_TURN_CREDENTIAL',
  'DESK_TURN_SHARED_SECRET',
] as const;

function serviceEnvPairs(): Array<[string, string]> {
  const pairs: Array<[string, string]> = [];
  for (const key of SERVICE_ENV_KEYS) {
    const value = process.env[key];
    // 空字符串是有效值（表示"一个编码都不要"），所以只跳过 undefined。
    if (value !== undefined) pairs.push([key, value]);
  }
  return pairs;
}

function macEnvDict(envPath: string): string {
  const entries = ["<key>PATH</key><string>" + escapeXml(envPath) + "</string>"];
  for (const [key, value] of serviceEnvPairs()) {
    entries.push("<key>" + key + "</key><string>" + escapeXml(value) + "</string>");
  }
  return entries.join("");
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
  <dict>${macEnvDict(envPath)}</dict>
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
  const environment = serviceEnvPairs()
    .map(([key, value]) => `\nEnvironment=${escapeSystemdValue(`${key}=${value}`)}`)
    .join('');
  return `[Unit]
Description=Devices agent (fde2e-desk)
After=network-online.target

[Service]
Type=simple
ExecStart=${process.execPath} ${cliPath()} up --foreground
Restart=always
RestartSec=5
Environment=${escapeSystemdValue(`PATH=${envPath}`)}${environment}

[Install]
WantedBy=default.target
`;
}

function escapeSystemdValue(value: string): string {
  return `"${value.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/%/g, '%%').replace(/\n/g, '\\n').replace(/\r/g, '\\r').replace(/\t/g, '\\t')}"`;
}

function escapeXml(value: string): string {
  return value.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
}

/**
 * 装入 LaunchAgent，并容忍 launchd 拆除旧实例时的竞态。
 *
 * `bootout` 只是发出卸载请求，旧进程可能还在退出；此时立刻 `bootstrap` 会被拒绝并报
 * 一个毫无指向性的 `Bootstrap failed: 5: Input/output error`。重装服务是常见操作，
 * 不该要求调用者自己先 bootout 再等一会儿，所以这里短暂重试。
 */
function bootstrapService(uid: number, path: string): void {
  const domain = 'gui/' + uid;
  let last = '';
  for (let attempt = 0; attempt < 20; attempt++) {
    const result = spawnSync('launchctl', ['bootstrap', domain, path], { encoding: 'utf8' });
    if (result.status === 0) return;
    last = (result.stderr || result.stdout || '').trim() || String(result.status);
    spawnSync('sleep', ['0.25']);
  }
  throw new Error('launchctl bootstrap 失败: ' + last);
}

export function serviceInstall(log: Logger): void {
  if (isMac) {
    const path = macPlistPath();
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, macPlist(), { mode: 0o600 });
    chmodSync(path, 0o600);
    const uid = process.getuid?.() ?? 501;
    run('launchctl', ['bootout', `gui/${uid}/${LABEL}`], true);
    bootstrapService(uid, path);
    run('launchctl', ['kickstart', '-k', `gui/${uid}/${LABEL}`], true);
    log.info(`已安装 LaunchAgent: ${path}`);
    log.info('开机自启 + 崩溃自动重启已生效。用 desk status / desk logs 查看状态。');
    return;
  }
  if (isLinux) {
    const path = linuxUnitPath();
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, linuxUnit(), { mode: 0o600 });
    chmodSync(path, 0o600);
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
