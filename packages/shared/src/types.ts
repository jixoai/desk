/** 持久化的设备记录（token 只存 sha256）。 */
export interface DeviceRecord {
  id: string;
  name: string;
  slug: string;
  platform: string;
  arch: string;
  hostname: string;
  tokenHash: string;
  createdAt: number;
  lastSeenAt: number | null;
}

/** 暴露给前端的设备信息（不含任何密钥）。 */
export interface PublicDevice {
  id: string;
  name: string;
  slug: string;
  platform: string;
  arch: string;
  hostname: string;
  online: boolean;
  lastSeenAt: number | null;
  createdAt: number;
  /** viewer 的完整 origin，如 https://mac-mini-7k2q.gaubee.com */
  viewerHost: string;
}

export interface EnrollCodeRecord {
  codeHash: string;
  createdAt: number;
  expiresAt: number;
}

export interface PersistedState {
  version: 1;
  devices: DeviceRecord[];
  enrollCodes: EnrollCodeRecord[];
}

export interface EnrollRequest {
  code: string;
  name?: string;
  hostname?: string;
  platform?: string;
  arch?: string;
  agentVersion?: string;
}

export interface EnrollResponse {
  device: PublicDevice;
  /** 设备长期凭据，仅在注册时返回一次。 */
  token: string;
  viewerHost: string;
  serverUrl: string;
}

export interface LoginRequest { password: string }
export interface MeResponse { authenticated: boolean }
export interface DevicesResponse { devices: PublicDevice[] }
export interface EnrollCodeResponse { code: string; expiresAt: number }
export interface OpenResponse { url: string; viewerHost: string }
export interface HealthResponse { ok: true; version: string; name: string }
export interface ApiError { error: string; message?: string }

/** agent 连接 /agent 后发送的问候帧。 */
export interface AgentHello {
  type: 'hello';
  slug: string;
  name?: string;
  platform?: string;
  arch?: string;
  hostname?: string;
  agentVersion?: string;
}

/** ~/.config/gaubee-devices/config.json */
export interface AgentConfigFile {
  serverUrl: string;
  deviceId: string;
  slug: string;
  token: string;
  viewerHost: string;
  name: string;
}
