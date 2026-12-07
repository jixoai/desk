#!/usr/bin/env node
// 产出「单个可发布包」release/：两个 bin（devices / devices-relay），无运行时依赖。
// 同一份产物既用于 npm 发布，也用于 Docker 镜像（见 deploy/runtime.mjs 的替代）。
import { build } from 'esbuild';
import { cpSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync, chmodSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = join(fileURLToPath(import.meta.url), '..', '..');
const out = join(root, 'release');
const dist = join(out, 'dist');

const agentPkg = JSON.parse(readFileSync(join(root, 'packages/agent/package.json'), 'utf8'));
const version = agentPkg.version;

rmSync(out, { recursive: true, force: true });
mkdirSync(dist, { recursive: true });

const shared = {
  bundle: true,
  platform: 'node',
  format: 'esm',
  target: 'node22',
  // ws 是 CJS，内部有动态 require，打进 ESM 会炸；作为普通依赖声明即可。
  // bufferutil / utf-8-validate 是 ws 的可选原生加速模块，缺失时静默降级。
  external: ['ws', 'bufferutil', 'utf-8-validate'],
  // esbuild 会保留入口文件自带的 shebang，不要再加 banner（否则第 2 行出现重复 shebang 直接语法错误）
  logLevel: 'warning',
};

await build({ ...shared, entryPoints: [join(root, 'packages/agent/src/cli.ts')], outfile: join(dist, 'devices.js') });
await build({ ...shared, entryPoints: [join(root, 'packages/relay/src/cli.ts')], outfile: join(dist, 'devices-relay.js') });

const webDist = join(root, 'packages/web/dist');
if (existsSync(join(webDist, 'index.html'))) {
  cpSync(webDist, join(dist, 'web'), { recursive: true });
} else {
  console.warn('警告: packages/web/dist 不存在，控制台将不可用（先 pnpm build）');
}

const pkg = {
  name: '@jixo/devices',
  version,
  description: 'Register NATed devices with your own relay and control them from a browser (screen-relay based).',
  license: 'MIT',
  author: 'Gaubee',
  repository: { type: 'git', url: 'git+https://github.com/Gaubee/devices.git' },
  homepage: 'https://github.com/Gaubee/devices#readme',
  bugs: { url: 'https://github.com/Gaubee/devices/issues' },
  type: 'module',
  engines: { node: '>=22' },
  bin: { devices: './dist/devices.js', 'devices-relay': './dist/devices-relay.js' },
  files: ['dist', 'README.md', 'LICENSE'],
  dependencies: { ws: '^8.18.3' },
  keywords: ['remote-desktop', 'screen-relay', 'self-hosted', 'reverse-tunnel', 'webrtc', 'remote-control', 'cli'],
  publishConfig: { access: 'public' },
};
writeFileSync(join(out, 'package.json'), JSON.stringify(pkg, null, 2) + '\n');

for (const file of ['README.md', 'LICENSE']) {
  const from = join(root, file);
  if (existsSync(from)) cpSync(from, join(out, file));
}
for (const file of ['devices.js', 'devices-relay.js']) chmodSync(join(dist, file), 0o755);

console.log(`release/ 已生成：@jixo/devices@${version}（2 个 bin，依赖仅 ws）`);
