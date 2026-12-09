import { packageVersion } from './version.js';
import { runScreenRelay } from './screen-relay.js';
import type { Logger } from './log.js';
import type { KernelInfo } from '@fde2e/desk-shared';

let engineVersion: string | null | undefined;

/** 引擎版本只问一次：二进制在进程生命周期内不会换。 */
async function resolveEngineVersion(log: Logger): Promise<string | null> {
  if (engineVersion !== undefined) return engineVersion;
  try {
    const result = await runScreenRelay(['--version'], { timeoutMs: 15_000 });
    const line = result.stdout.split('\n').map((part) => part.trim()).find((part) => part.length > 0);
    engineVersion = result.code === 0 && line ? line : null;
  } catch (error) {
    log.debug('读取引擎版本失败: ' + String(error));
    engineVersion = null;
  }
  return engineVersion ?? null;
}

/**
 * 桥的版本戳。桥只监听回环，/version 不需要凭证；拿不到就标记为 unknown，
 * 而不是猜一个版本——"不知道"必须能显示成不知道。
 */
async function resolveBridgeVersion(rtcPort: number | undefined, log: Logger): Promise<string> {
  if (rtcPort === undefined) return 'none';
  try {
    const response = await fetch('http://127.0.0.1:' + rtcPort + '/version', {
      signal: AbortSignal.timeout(3_000),
    });
    if (!response.ok) return 'unknown';
    const body = await response.json() as { version?: unknown; commit?: unknown };
    const version = typeof body.version === 'string' ? body.version : 'unknown';
    const commit = typeof body.commit === 'string' ? body.commit : 'unknown';
    // 版本加短提交号：同一版本号重新打包也能分辨出跑的是哪次构建。
    return commit === 'unknown' ? version : version + '+' + commit;
  } catch (error) {
    log.debug('读取桥版本失败: ' + String(error));
    return 'unknown';
  }
}

/**
 * 组装这次运行的内核指纹。
 *
 * 三块独立发布、独立升级，所以必须逐个报：只报一个总版本号会让"到底是哪块旧了"无从判断，
 * 而用户真正要问的就是这个。
 */
export async function kernelInfo(rtcPort: number | undefined, log: Logger): Promise<KernelInfo> {
  return {
    agent: packageVersion(),
    bridge: await resolveBridgeVersion(rtcPort, log),
    engine: await resolveEngineVersion(log),
  };
}
