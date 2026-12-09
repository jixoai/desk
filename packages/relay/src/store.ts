import { mkdirSync, readFileSync, renameSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import {
  makeSlug, nowMs, randomCode, sha256hex, type DeviceRecord, type EnrollCodeRecord, type PersistedState,
} from '@fde2e/desk-shared';
import type { RelayConfig } from './config.js';

const CODE_TTL_MS = 10 * 60 * 1000;

export class Store {
  private state: PersistedState = { version: 1, devices: [], enrollCodes: [] };
  private readonly statePath: string;

  constructor(private readonly config: RelayConfig) {
    mkdirSync(config.dataDir, { recursive: true });
    this.statePath = join(config.dataDir, 'state.json');
    this.load();
  }

  private load(): void {
    try {
      const raw = JSON.parse(readFileSync(this.statePath, 'utf8')) as PersistedState;
      if (raw && raw.version === 1 && Array.isArray(raw.devices)) {
        this.state = { version: 1, devices: raw.devices, enrollCodes: raw.enrollCodes ?? [] };
      }
    } catch { /* 首次启动 */ }
  }

  private save(): void {
    mkdirSync(this.config.dataDir, { recursive: true });
    const tmp = `${this.statePath}.tmp`;
    writeFileSync(tmp, JSON.stringify(this.state, null, 2) + '\n');
    renameSync(tmp, this.statePath);
  }

  devices(): DeviceRecord[] { return this.state.devices; }
  findDeviceById(id: string): DeviceRecord | undefined { return this.state.devices.find((device) => device.id === id); }
  findDeviceBySlug(slug: string): DeviceRecord | undefined { return this.state.devices.find((device) => device.slug === slug); }
  findDeviceByToken(token: string): DeviceRecord | undefined {
    const hash = sha256hex(token);
    return this.state.devices.find((device) => device.tokenHash === hash);
  }

  /** 生成新设备记录（slug 去重、避开保留名）。 */
  createDevice(input: { name: string; hostname: string; platform: string; arch: string; token: string }): DeviceRecord {
    const taken = new Set(this.state.devices.map((device) => device.slug));
    const slug = makeSlug(input.name || input.hostname || 'device', taken, this.config.reservedSlugs);
    const record: DeviceRecord = {
      id: `dev_${randomCode(16).toLowerCase()}`,
      name: input.name || input.hostname || slug,
      slug,
      platform: input.platform,
      arch: input.arch,
      hostname: input.hostname,
      tokenHash: sha256hex(input.token),
      createdAt: nowMs(),
      lastSeenAt: null,
    };
    this.state.devices.push(record);
    this.save();
    return record;
  }

  updateDevice(id: string, patch: Partial<Pick<DeviceRecord, 'name' | 'lastSeenAt' | 'tokenHash' | 'hostname' | 'platform' | 'arch' | 'kernel'>>): DeviceRecord | undefined {
    const device = this.findDeviceById(id);
    if (!device) return undefined;
    Object.assign(device, patch);
    this.save();
    return device;
  }

  deleteDevice(id: string): boolean {
    const before = this.state.devices.length;
    this.state.devices = this.state.devices.filter((device) => device.id !== id);
    if (this.state.devices.length === before) return false;
    this.save();
    return true;
  }

  /** 生成注册码，返回明文（只存摘要）。 */
  createEnrollCode(): { code: string; expiresAt: number } {
    this.pruneEnrollCodes();
    const code = randomCode(10);
    const record: EnrollCodeRecord = { codeHash: sha256hex(code), createdAt: nowMs(), expiresAt: nowMs() + CODE_TTL_MS };
    this.state.enrollCodes.push(record);
    this.save();
    return { code, expiresAt: record.expiresAt };
  }

  /** 消费注册码（一次性）。返回是否有效。 */
  consumeEnrollCode(code: string): boolean {
    this.pruneEnrollCodes();
    const hash = sha256hex(code.trim().toUpperCase());
    const index = this.state.enrollCodes.findIndex((record) => record.codeHash === hash);
    if (index === -1) return false;
    this.state.enrollCodes.splice(index, 1);
    this.save();
    return true;
  }

  private pruneEnrollCodes(): void {
    const now = nowMs();
    const before = this.state.enrollCodes.length;
    this.state.enrollCodes = this.state.enrollCodes.filter((record) => record.expiresAt > now);
    if (this.state.enrollCodes.length !== before) this.save();
  }
}
