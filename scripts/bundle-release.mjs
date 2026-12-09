#!/usr/bin/env node
// 产出「单个可发布包」release/：两个 bin（desk / desk-relay），运行时依赖仅 ws。
// 同一份产物既用于 npm 发布，也用于 Docker 镜像（见 deploy/runtime.mjs 的替代）。
import { build } from 'esbuild';
import { spawnSync } from 'node:child_process';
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

await build({ ...shared, entryPoints: [join(root, 'packages/agent/src/cli.ts')], outfile: join(dist, 'desk.js') });
await build({ ...shared, entryPoints: [join(root, 'packages/relay/src/cli.ts')], outfile: join(dist, 'desk-relay.js') });

const webDist = join(root, 'packages/web/dist');
if (existsSync(join(webDist, 'index.html'))) {
  cpSync(webDist, join(dist, 'web'), { recursive: true });
} else {
  console.warn('警告: packages/web/dist 不存在，控制台将不可用（先 pnpm build）');
}

// WebRTC 桥是 Go 二进制，随包发布；agent 会优先在 ../bin 下查找它。
// 每次打包都重新编译：go/bin 里的旧文件会被原样打进包里，而 `go build ./...`
// 只做类型检查、不产出二进制，靠它重建会静默发布旧代码。
const rtcBin = join(root, 'go/bin/desk-rtc');
// 构建期打版本戳：运行时才知道自己是不是旧内核。
const pkgVersion = agentPkg.version ?? '0.0.0';
const commit = (() => {
  const out = spawnSync('git', ['rev-parse', '--short', 'HEAD'], { encoding: 'utf8' });
  return out.status === 0 ? out.stdout.trim() : 'unknown';
})();
const ldflags = [
  '-X', 'github.com/jixoai/desk/go/internal/bridge.BuildVersion=' + pkgVersion,
  '-X', 'github.com/jixoai/desk/go/internal/bridge.BuildCommit=' + commit,
  '-X', 'github.com/jixoai/desk/go/internal/bridge.BuildBuiltAt=' + new Date().toISOString(),
].join(' ');
const built = spawnSync('go', ['-C', join(root, 'go'), 'build', '-ldflags', ldflags, '-o', 'bin/desk-rtc', './cmd/desk-rtc'], { stdio: 'inherit' });
if (built.status !== 0) throw new Error('desk-rtc 构建失败；未生成发布包');
if (existsSync(rtcBin)) {
  mkdirSync(join(out, 'bin'), { recursive: true });
  cpSync(rtcBin, join(out, 'bin/desk-rtc'));
  chmodSync(join(out, 'bin/desk-rtc'), 0o755);
} else {
  console.warn('警告: go/bin/desk-rtc 不存在，发布包将只能使用 WebSocket 模式');
}

const pkg = {
  name: '@fde2e/desk',
  version,
  description: 'Register NATed devices with your own relay and control them from a browser (screen-relay based).',
  license: 'MIT',
  author: 'jixoai',
  repository: { type: 'git', url: 'git+https://github.com/jixoai/desk.git' },
  homepage: 'https://github.com/jixoai/desk#readme',
  bugs: { url: 'https://github.com/jixoai/desk/issues' },
  type: 'module',
  engines: { node: '>=22' },
  bin: { desk: './dist/desk.js', 'desk-relay': './dist/desk-relay.js' },
  files: ['dist', 'bin', 'README.md', 'LICENSE'],
  dependencies: { ws: '^8.18.3' },
  keywords: ['remote-desktop', 'screen-relay', 'self-hosted', 'reverse-tunnel', 'webrtc', 'remote-control', 'cli'],
  publishConfig: { access: 'public' },
};
writeFileSync(join(out, 'package.json'), JSON.stringify(pkg, null, 2) + '\n');

for (const file of ['README.md', 'LICENSE']) {
  const from = join(root, file);
  if (existsSync(from)) cpSync(from, join(out, file));
}
for (const file of ['desk.js', 'desk-relay.js']) chmodSync(join(dist, file), 0o755);

console.log(`release/ 已生成：@fde2e/desk@${version}（2 个 bin，依赖仅 ws）`);
