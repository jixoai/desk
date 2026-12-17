import type { RelayConfig } from './config.js';
import { LoginLimiter } from './auth.js';
import { Store } from './store.js';
import { TunnelManager } from './tunnel.js';
import { writeServerNames } from './nginx.js';
import type { Logger } from './log.js';
import type { ConnectionRecord } from '@fde2e/desk-shared';

export interface DeviceRoster { connections: ConnectionRecord[]; paused: boolean; updatedAt: number }
export interface PendingDeviceCommand { deviceId: string; resolve: (value: { ok: boolean; paused: boolean } | null) => void; timer: NodeJS.Timeout }

export interface RelayContext {
  config: RelayConfig;
  store: Store;
  tunnels: TunnelManager;
  limiter: LoginLimiter;
  log: Logger;
  rosters: Map<string, DeviceRoster>;
  commands: Map<string, PendingDeviceCommand>;
}

export function createContext(config: RelayConfig, log: Logger): RelayContext {
  const store = new Store(config);
  const ctx: RelayContext = { config, store, tunnels: new TunnelManager(log), limiter: new LoginLimiter(), log, rosters: new Map(), commands: new Map() };
  writeServerNames(config, store.devices());
  return ctx;
}
