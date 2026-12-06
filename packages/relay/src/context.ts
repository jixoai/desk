import type { RelayConfig } from './config.js';
import { LoginLimiter } from './auth.js';
import { Store } from './store.js';
import { TunnelManager } from './tunnel.js';
import type { Logger } from './log.js';

export interface RelayContext {
  config: RelayConfig;
  store: Store;
  tunnels: TunnelManager;
  limiter: LoginLimiter;
  log: Logger;
}

export function createContext(config: RelayConfig, log: Logger): RelayContext {
  return { config, store: new Store(config), tunnels: new TunnelManager(log), limiter: new LoginLimiter(), log };
}
