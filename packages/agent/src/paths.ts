import { homedir, platform } from 'node:os';
import { join } from 'node:path';

export const isMac = platform() === 'darwin';
export const isLinux = platform() === 'linux';

function xdgDir(kind: 'config' | 'state'): string {
  const fromEnv = process.env[kind === 'config' ? 'XDG_CONFIG_HOME' : 'XDG_STATE_HOME'];
  const fallback = kind === 'config' ? join(homedir(), '.config') : join(homedir(), '.local', 'state');
  return join(fromEnv || fallback, 'gaubee-devices');
}

export const configDir = (): string => xdgDir('config');
export const stateDir = (): string => xdgDir('state');
export const configPath = (): string => join(configDir(), 'config.json');
export const pidPath = (): string => join(stateDir(), 'agent.pid');
export const logPath = (): string => join(stateDir(), 'agent.log');
