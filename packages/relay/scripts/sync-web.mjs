// 把 packages/web 的构建产物复制到 relay 的 dist/web，随 npm 包一起分发。
import { cpSync, existsSync, mkdirSync, rmSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const source = join(here, '..', '..', 'web', 'dist');
const target = join(here, '..', 'dist', 'web');

if (!existsSync(join(source, 'index.html'))) {
  console.warn('[sync-web] 未找到 packages/web/dist，跳过（先运行 pnpm --filter @gaubee/devices-web build）');
  process.exit(0);
}
rmSync(target, { recursive: true, force: true });
mkdirSync(target, { recursive: true });
cpSync(source, target, { recursive: true });
console.log('[sync-web] 已复制 web 构建产物 ->', target);
