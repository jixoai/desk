import { chmodSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname } from 'node:path';
import type { AgentConfigFile } from '@gaubee/devices-shared';
import { configPath } from './paths.js';

export function loadConfig(): AgentConfigFile | null {
  try {
    const raw = JSON.parse(readFileSync(configPath(), 'utf8')) as AgentConfigFile;
    if (!raw?.serverUrl || !raw?.token || !raw?.slug) return null;
    return raw;
  } catch {
    return null;
  }
}

export function saveConfig(config: AgentConfigFile): void {
  const path = configPath();
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, JSON.stringify(config, null, 2) + '\n', { mode: 0o600 });
  try { chmodSync(path, 0o600); } catch { /* best effort */ }
}

export function requireConfig(): AgentConfigFile {
  const config = loadConfig();
  if (!config) {
    throw new Error('尚未注册设备。先运行: devices enroll <serverUrl> --code <CODE>');
  }
  return config;
}

export function normalizeServerUrl(input: string): string {
  const url = new URL(input.includes('://') ? input : `https://${input}`);
  if (url.protocol !== 'https:' && url.protocol !== 'http:') throw new Error('serverUrl 必须是 http(s) 地址');
  url.pathname = url.pathname.replace(/\/+$/, '');
  url.search = '';
  url.hash = '';
  return url.toString().replace(/\/$/, '');
}
