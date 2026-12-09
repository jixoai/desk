/** 拼接 className，过滤掉 false / null / undefined。 */
export function cn(...parts: Array<string | false | null | undefined>): string {
  return parts.filter(Boolean).join(' ');
}

const PLATFORM_LABELS: Record<string, string> = {
  darwin: 'macOS',
  linux: 'Linux',
  win32: 'Windows',
};

/** 把 Node 的 process.platform 转成人类可读的平台名。 */
export function formatPlatform(platform: string): string {
  const key = platform.trim().toLowerCase();
  if (key in PLATFORM_LABELS) return PLATFORM_LABELS[key]!;
  return platform.trim() || '未知平台';
}

/** 相对时间：刚刚 / N 分钟前 / N 小时前 / N 天前 / 具体日期。 */
export function formatRelativeTime(timestamp: number | null, now: number = Date.now()): string {
  if (timestamp === null || timestamp <= 0) return '从未上线';

  const diff = Math.max(0, now - timestamp);
  if (diff < 60_000) return '刚刚';

  const minutes = Math.floor(diff / 60_000);
  if (minutes < 60) return `${minutes} 分钟前`;

  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours} 小时前`;

  const days = Math.floor(hours / 24);
  if (days < 30) return `${days} 天前`;

  return new Date(timestamp).toLocaleDateString('zh-CN', {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
  });
}

/** 倒计时展示：mm:ss（不足 10 分钟时保留前导 0）。 */
export function formatCountdown(expiresAt: number, now: number = Date.now()): string {
  const remainingSeconds = Math.max(0, Math.ceil((expiresAt - now) / 1000));
  const minutes = Math.floor(remainingSeconds / 60);
  const seconds = remainingSeconds % 60;
  return `${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')}`;
}

/** 注册码展示为 XXXXX-XXXXX（后端会 normalize 任意分隔符）。 */
export function formatEnrollCode(code: string): string {
  const normalized = code.trim().toUpperCase().replace(/[^0-9A-Z]/g, '');
  if (normalized.length <= 5) return normalized;
  return `${normalized.slice(0, 5)}-${normalized.slice(5)}`;
}

/** 复制文本：优先 Clipboard API，非安全上下文回退到 textarea + execCommand。 */
export async function copyText(value: string): Promise<void> {
  if (navigator.clipboard && window.isSecureContext) {
    try {
      await navigator.clipboard.writeText(value);
      return;
    } catch {
      // 权限被拒绝时走回退路径
    }
  }

  const textarea = document.createElement('textarea');
  textarea.value = value;
  textarea.setAttribute('readonly', '');
  textarea.style.position = 'fixed';
  textarea.style.top = '-9999px';
  textarea.style.opacity = '0';
  document.body.appendChild(textarea);
  textarea.select();
  try {
    const copied = document.execCommand('copy');
    if (!copied) throw new Error('copy command failed');
  } finally {
    document.body.removeChild(textarea);
  }
}
/** 解析 x.y.z 版本；非数字部分忽略，便于容忍 0.1.1+abc 这类构建后缀。 */
function versionParts(version: string): number[] {
  return version
    .split('+')[0]!
    .split('.')
    .map((part) => {
      const match = part.match(/^\d+/);
      return match ? Number(match[0]) : 0;
    });
}

/** a 是否比 b 旧（比较 x.y.z 数值段）。无法解析时视为不旧，避免误报。 */
export function isOlderVersion(a: string, b: string): boolean {
  const left = versionParts(a);
  const right = versionParts(b);
  const length = Math.max(left.length, right.length);
  for (let index = 0; index < length; index += 1) {
    const l = left[index] ?? 0;
    const r = right[index] ?? 0;
    if (l !== r) return l < r;
  }
  return false;
}

/** 设备里最新的内核版本（按 agent 版本），用于标出落后设备；没有设备上报时返回 null。 */
export function newestKernel(devices: ReadonlyArray<{ kernel?: { agent: string } | null }>): string | null {
  let newest: string | null = null;
  for (const device of devices) {
    const agent = device.kernel?.agent;
    if (!agent) continue;
    if (newest === null || isOlderVersion(newest, agent)) newest = agent;
  }
  return newest;
}
