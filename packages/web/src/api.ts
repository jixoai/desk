import type {
  DevicesResponse,
  EnrollCodeResponse,
  MeResponse,
  OpenResponse,
  PublicDevice,
  RenameDeviceResponse,
} from './types';

/** 统一的 API 错误：status = 0 表示网络层失败，而不是后端返回的 HTTP 状态码。 */
export class ApiError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, code?: string, message?: string) {
    super(message ?? code ?? `HTTP ${status}`);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
  }
}

type UnauthorizedHandler = () => void;

let unauthorizedHandler: UnauthorizedHandler | null = null;

/**
 * 注册全局 401 处理器：任何已鉴权请求返回 401 时触发，用于把 UI 切回登录态。
 * 登录接口与 /api/me 不触发（它们的 401 属于正常业务分支）。
 */
export function setUnauthorizedHandler(handler: UnauthorizedHandler | null): void {
  unauthorizedHandler = handler;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  let response: Response;
  try {
    response = await fetch(path, {
      credentials: 'same-origin',
      ...init,
      headers: {
        Accept: 'application/json',
        ...(init.body === undefined ? {} : { 'Content-Type': 'application/json' }),
        ...init.headers,
      },
    });
  } catch {
    throw new ApiError(0, 'network_error', '网络连接失败，请检查网络后重试');
  }

  if (response.status === 204) {
    return undefined as T;
  }

  const text = await response.text();
  let payload: unknown = null;
  if (text) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }

  if (!response.ok) {
    const code = isRecord(payload) && typeof payload.error === 'string' ? payload.error : undefined;
    const message =
      isRecord(payload) && typeof payload.message === 'string' ? payload.message : undefined;
    throw new ApiError(response.status, code, message);
  }

  return payload as T;
}

/** 已鉴权请求：401 时通知全局处理器（会跳回登录态），再把错误抛给调用方。 */
async function authRequest<T>(path: string, init: RequestInit = {}): Promise<T> {
  try {
    return await request<T>(path, init);
  } catch (error) {
    if (error instanceof ApiError && error.status === 401) {
      unauthorizedHandler?.();
    }
    throw error;
  }
}

/** 把错误翻译成适合直接展示在界面上的中文文案。 */
export function getErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof ApiError) {
    if (error.status === 401) return '登录已过期，请重新登录';
    if (error.status === 409) return '设备当前离线，请稍后再试';
    if (error.code === 'network_error') return error.message;
  }
  return fallback;
}

export const api = {
  /** 启动时探测会话；401 视为未登录而不是错误。 */
  checkSession: async (): Promise<boolean> => {
    try {
      const me = await request<MeResponse>('/api/me');
      return me.authenticated === true;
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) return false;
      throw error;
    }
  },

  login: (password: string): Promise<void> =>
    request<void>('/api/login', {
      method: 'POST',
      body: JSON.stringify({ password }),
    }),

  logout: (): Promise<void> => request<void>('/api/logout', { method: 'POST' }),

  listDevices: async (): Promise<PublicDevice[]> => {
    const payload = await authRequest<DevicesResponse>('/api/devices');
    return payload.devices;
  },

  createEnrollCode: (): Promise<EnrollCodeResponse> =>
    authRequest<EnrollCodeResponse>('/api/enroll-code', { method: 'POST' }),

  openDevice: (deviceId: string): Promise<OpenResponse> =>
    authRequest<OpenResponse>(`/api/devices/${encodeURIComponent(deviceId)}/open`, {
      method: 'POST',
    }),

  connectionCommand: (deviceId: string, action: 'pause' | 'resume'): Promise<{ ok: boolean; paused: boolean }> =>
    authRequest(`/api/devices/${encodeURIComponent(deviceId)}/connections/command`, {
      method: 'POST', body: JSON.stringify({ action }),
    }),

  renameDevice: async (deviceId: string, name: string): Promise<PublicDevice> => {
    const payload = await authRequest<RenameDeviceResponse>(
      `/api/devices/${encodeURIComponent(deviceId)}`,
      { method: 'PATCH', body: JSON.stringify({ name }) },
    );
    return payload.device;
  },

  deleteDevice: (deviceId: string): Promise<void> =>
    authRequest<void>(`/api/devices/${encodeURIComponent(deviceId)}`, { method: 'DELETE' }),
};
