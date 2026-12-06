// 组装 relay 的独立运行目录：dist（含 web）+ 生产依赖，供 Docker 直接 COPY。
// 好处：镜像不需要在构建期联网装依赖，构建可复现、可在离线/国内服务器完成。
import { chmodSync, cpSync, existsSync, mkdirSync, readdirSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const root = join(here, '..');
const runtime = join(here, '.runtime');
const app = join(runtime, 'app');

rmSync(runtime, { recursive: true, force: true });
mkdirSync(app, { recursive: true });

const relayDist = join(root, 'packages/relay/dist');
if (!existsSync(join(relayDist, 'cli.js'))) {
  console.error('缺少 packages/relay/dist，请先 pnpm build');
  process.exit(1);
}
if (!existsSync(join(relayDist, 'web/index.html'))) {
  console.warn('警告: dist/web 不存在，控制台页面将返回 503（先构建 packages/web）');
}

// 1) relay 自身代码
cpSync(relayDist, join(app, 'dist'), { recursive: true });
cpSync(join(root, 'packages/relay/package.json'), join(app, 'package.json'));

// 2) 生产依赖：只有 ws 与 @gaubee/devices-shared
const nodeModules = join(app, 'node_modules');
mkdirSync(join(nodeModules, '@gaubee'), { recursive: true });

const wsDir = realpathSync(join(root, 'packages/relay/node_modules/ws'));
cpSync(wsDir, join(nodeModules, 'ws'), { recursive: true });

const sharedDir = join(root, 'packages/shared');
cpSync(join(sharedDir, 'dist'), join(nodeModules, '@gaubee/devices-shared/dist'), { recursive: true });
const sharedPkg = JSON.parse(readFileSync(join(sharedDir, 'package.json'), 'utf8'));
writeFileSync(join(nodeModules, '@gaubee/devices-shared/package.json'), JSON.stringify({
  name: sharedPkg.name,
  version: sharedPkg.version,
  type: 'module',
  main: './dist/index.js',
  exports: { '.': { types: './dist/index.d.ts', import: './dist/index.js' } },
}, null, 2) + '\n');

// 3) 镜像描述
writeFileSync(join(runtime, 'Dockerfile'), `ARG BASE_IMAGE=node:22-alpine
FROM \${BASE_IMAGE}
WORKDIR /app
ENV NODE_ENV=production PORT=18080 DATA_DIR=/data npm_config_manage_package_manager_versions=false
COPY app/ ./
RUN mkdir -p /data && chown -R node:node /data
USER node
EXPOSE 18080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \\
  CMD node -e "fetch('http://127.0.0.1:'+(process.env.PORT||18080)+'/api/health').then(r=>process.exit(r.ok?0:1)).catch(()=>process.exit(1))"
CMD ["node", "dist/cli.js"]
`);

// 统一权限：容器里以 node(uid 1000) 运行，源码文件必须是可读的
const normalize = (dir) => {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) { chmodSync(full, 0o755); normalize(full); }
    else chmodSync(full, 0o644);
  }
};
normalize(app);
chmodSync(app, 0o755);

console.log('运行时目录已就绪:', app);
