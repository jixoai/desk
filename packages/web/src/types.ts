/**
 * 控制面 API 的公开类型，与 packages/shared/src/types.ts 中的冻结契约保持一致。
 * 前端不直接依赖 shared 包，避免把 Node 侧的类型/依赖带进浏览器构建。
 */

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
