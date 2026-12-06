import type { RelayConfig } from './config.js';
import { LoginLimiter } from './auth.js';
import { Store } from './store.js';
import { TunnelManager } from './tunnel.js';
import { writeServerNames } from './nginx.js';
import type { Logger } from './log.js';

export interface RelayContext {
  config: RelayConfig;
  store: Store;
  tunnels: TunnelManager;
  limiter: LoginLimiter;
  log: Logger;
}

export function createContext(config: RelayConfig, log: Logger): RelayContext {
  const store = new Store(config);
  const ctx: RelayContext = { config, store, tunnels: new TunnelManager(log), limiter: new LoginLimiter(), log };
  writeServerNames(config, store.devices());
  return ctx;
}
