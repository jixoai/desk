/**
 * 控制面 API 的公开类型，与 packages/shared/src/types.ts 中的冻结契约保持一致。
 * 前端不直接依赖 shared 包，避免把 Node 侧的类型/依赖带进浏览器构建。
 */

/** 一次内核运行的版本指纹：三块各自独立发布，逐块显示才知道哪块旧了。 */
export interface KernelInfo {
  /** 被控端 agent（@fde2e/desk-agent）版本。 */
  agent: string;
  /** WebRTC 桥（desk-rtc）的构建版本，含提交号。 */
  bridge: string;
  /** 采集编码引擎 screen-relay 版本；拿不到时为 null。 */
  engine: string | null;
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
  /** 内核版本；旧版 agent 不上报时为 null。 */
  kernel: KernelInfo | null;
  rosterAvailable: boolean;
  connections: ConnectionRecord[];
  paused: boolean;
}

export interface ConnectionRecord { id: string; role: 'viewer' | 'media'; transports: ('ws' | 'rtc')[]; ip: string | null; userAgent: string | null; openedAt: number; codec: string | null }

export interface MeResponse {
  authenticated: boolean;
}

export interface DevicesResponse {
  devices: PublicDevice[];
}

export interface EnrollCodeResponse {
  /** 10 位 Crockford Base32，可能不含连字符。 */
  code: string;
  /** 过期时间（Unix 毫秒）。 */
  expiresAt: number;
}

export interface OpenResponse {
  url: string;
  viewerHost: string;
}

export interface RenameDeviceResponse {
  device: PublicDevice;
}
