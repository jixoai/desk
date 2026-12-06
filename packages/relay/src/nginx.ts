import { mkdirSync, renameSync, writeFileSync } from 'node:fs';
import { dirname } from 'node:path';
import type { RelayConfig } from './config.js';
import type { DeviceRecord } from '@gaubee/devices-shared';

/**
 * 生成 viewer 域的精确 server_name 片段。
 *
 * 为什么需要：宿主机上 `*.gaubee.com` 的通配 server 优先级高于正则 server_name，
 * 所以 <slug>.gaubee.com 会被主站抢走；精确名优先级最高，必须逐个列出。
 * 宿主机上的同步脚本监听该文件变化并 reload edge nginx。
 */
export function writeServerNames(config: RelayConfig, devices: DeviceRecord[]): void {
  const path = config.serverNamesPath;
  if (!path) return;
  const names = devices.map((device) => `${device.slug}.${config.viewerDomain}`).join(' ');
  const content = [
    '# 自动生成，请勿手改：Gaubee Devices 设备 viewer 的精确 server_name。',
    '# 精确名优先于 *.gaubee.com 通配（容器内 relay 写入，宿主机脚本同步后 reload）。',
    `server_name ${names || `__no_devices__.${config.viewerDomain}`};`,
    '',
  ].join('\n');
  mkdirSync(dirname(path), { recursive: true });
  const tmp = `${path}.tmp`;
  writeFileSync(tmp, content);
  renameSync(tmp, path);
}
