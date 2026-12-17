/** 一次内核运行的版本指纹：三块各自独立发布，必须逐个说清楚。 */
export interface KernelInfo {
  /** 被控端 agent（npm 包 @fde2e/desk-agent）的版本。 */
  agent: string;
  /** WebRTC 桥（Go desk-rtc）的构建版本，含提交号。 */
  bridge: string;
  /** 采集编码引擎 screen-relay 的版本；拿不到时为 null。 */
  engine: string | null;
}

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
  /** 最近一次上线时上报的内核版本；旧版 agent 不上报，因此可为空。 */
  kernel?: KernelInfo | null;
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
  /** viewer 的完整 origin，如 https://mac-mini-7k2q.fde2e.com */
  viewerHost: string;
  /** 内核版本；设备从没上报过时为 null。 */
  kernel: KernelInfo | null;
  rosterAvailable: boolean;
  connections: ConnectionRecord[];
  paused: boolean;
}

export interface ConnectionRecord {
  id: string;
  role: 'viewer' | 'media';
  transports: ('ws' | 'rtc')[];
  ip: string | null;
  userAgent: string | null;
  openedAt: number;
  codec: string | null;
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
  /** 内核版本指纹：客户端与控制台据此判断"是不是在跑旧内核"。 */
  kernel?: KernelInfo;
}

/** ~/.config/fde2e-desk/config.json */
export interface AgentConfigFile {
  serverUrl: string;
  deviceId: string;
  slug: string;
  token: string;
  viewerHost: string;
  name: string;
}
