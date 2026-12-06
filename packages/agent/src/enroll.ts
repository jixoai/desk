import { hostname, platform, arch } from 'node:os';
import { normalizeCode, type EnrollResponse } from '@gaubee/devices-shared';
import { normalizeServerUrl, saveConfig } from './config.js';
import { packageVersion } from './version.js';
import type { Logger } from './log.js';

export interface EnrollOptions {
  serverUrl: string;
  code: string;
  name?: string;
}

export async function enrollDevice(options: EnrollOptions, log: Logger): Promise<EnrollResponse> {
  const serverUrl = normalizeServerUrl(options.serverUrl);
  const code = normalizeCode(options.code);
  if (code.length < 6) throw new Error('注册码格式不正确');

  let response: Response;
  try {
    response = await fetch(`${serverUrl}/api/devices/enroll`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        code,
        name: options.name,
        hostname: hostname(),
        platform: platform(),
        arch: arch(),
        agentVersion: packageVersion(),
      }),
      signal: AbortSignal.timeout(20_000),
    });
  } catch (error) {
    throw new Error(`无法连接 relay (${serverUrl}): ${(error as Error).message}`);
  }
  if (!response.ok) {
    const body = (await response.json().catch(() => ({}))) as { error?: string; message?: string };
    const reason = body.error === 'invalid_code' ? '注册码无效或已过期' : body.error ?? `HTTP ${response.status}`;
    throw new Error(`注册失败: ${reason}${body.message ? ` — ${body.message}` : ''}`);
  }
  const data = (await response.json()) as EnrollResponse;
  saveConfig({
    serverUrl,
    deviceId: data.device.id,
    slug: data.device.slug,
    token: data.token,
    viewerHost: data.viewerHost,
    name: data.device.name,
  });
  log.info(`已注册设备 "${data.device.name}"`);
  return data;
}
