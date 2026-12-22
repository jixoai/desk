#!/usr/bin/env node
// 产出「单个可发布包」release/：两个 bin（desk / desk-relay），运行时依赖仅 ws。
// 同一份产物既用于 npm 发布，也用于 Docker 镜像（见 deploy/runtime.mjs 的替代）。
import { build } from 'esbuild';
import { spawnSync } from 'node:child_process';
import { cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync, chmodSync } from 'node:fs';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { fileURLToPath } from 'node:url';

const root = join(fileURLToPath(import.meta.url), '..', '..');
const out = join(root, 'release');
const dist = join(out, 'dist');

const agentPkg = JSON.parse(readFileSync(join(root, 'packages/agent/package.json'), 'utf8'));
const version = agentPkg.version;
const screenRelayRepository = 'https://github.com/jixoai/screen-relay.git';
const screenRelayRevision = 'ac44b348deae5809c47c7fb75c1d5c4711f8486f';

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

// Publish native binaries (WebRTC bridge + CU service) for the Node platforms
// supported by the CLI.
const nativeTargets = [
  { platform: 'darwin', arch: 'arm64', goos: 'darwin', goarch: 'arm64' },
  { platform: 'darwin', arch: 'x64', goos: 'darwin', goarch: 'amd64' },
  { platform: 'linux', arch: 'arm64', goos: 'linux', goarch: 'arm64' },
  { platform: 'linux', arch: 'x64', goos: 'linux', goarch: 'amd64' },
  { platform: 'win32', arch: 'arm64', goos: 'windows', goarch: 'arm64', ext: '.exe' },
  { platform: 'win32', arch: 'x64', goos: 'windows', goarch: 'amd64', ext: '.exe' },
];
// 构建期打版本戳：运行时才知道自己是不是旧内核。
const pkgVersion = agentPkg.version ?? '0.0.0';
const commit = (() => {
  const out = spawnSync('git', ['rev-parse', '--short', 'HEAD'], { encoding: 'utf8' });
  return out.status === 0 ? out.stdout.trim() : 'unknown';
})();
const ldflags = [
  '-s', '-w',
  '-X', 'github.com/jixoai/desk/go/internal/bridge.BuildVersion=' + pkgVersion,
  '-X', 'github.com/jixoai/desk/go/internal/bridge.BuildCommit=' + commit,
  '-X', 'github.com/jixoai/desk/go/internal/bridge.BuildBuiltAt=' + new Date().toISOString(),
].join(' ');
const nativeBinaries = [
  // Go source package -> shipped filename -> linker flags (bridge version stamp only).
  ['./cmd/desk-rtc', 'desk-rtc', ldflags],
  // desk-cu uses syscalls only; CGO stays disabled so cross-builds are portable.
  ['./cmd/desk-cu', 'desk-cu', null],
];
for (const target of nativeTargets) {
  const targetDir = join(out, 'bin', `${target.platform}-${target.arch}`);
  mkdirSync(targetDir, { recursive: true });
  for (const [entry, name, linkFlags] of nativeBinaries) {
    const binary = join(targetDir, `${name}${target.ext ?? ''}`);
    const built = spawnSync('go', [
      '-C', join(root, 'go'), 'build',
      ...(linkFlags ? ['-ldflags', linkFlags] : []),
      '-o', binary, entry,
    ], {
      stdio: 'inherit',
      env: { ...process.env, GOOS: target.goos, GOARCH: target.goarch, CGO_ENABLED: '0' },
    });
    if (built.error || built.status !== 0) {
      const detail = built.error?.message ?? (built.signal ? `signal ${built.signal}` : `exit code ${built.status}`);
      throw new Error(`${name} 构建失败：${target.platform}-${target.arch} (${detail})`);
    }
    chmodSync(binary, 0o755);
  }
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
  bin: {
    desk: './dist/desk.js',
    'desk-relay': './dist/desk-relay.js',
    'screen-relay': './node_modules/screen-relay/dist/cli/relay.mjs',
  },
  files: ['dist', 'bin', 'README.md', 'LICENSE', 'engine-source-revision.txt'],
  dependencies: { ws: '^8.18.3', 'screen-relay': '0.2.0' },
  bundledDependencies: ['screen-relay'],
  keywords: ['remote-desktop', 'screen-relay', 'self-hosted', 'reverse-tunnel', 'webrtc', 'remote-control', 'cli'],
  publishConfig: { access: 'public' },
};
writeFileSync(join(out, 'package.json'), JSON.stringify(pkg, null, 2) + '\n');

// npm screen-relay@0.2.0 does not include codec lanes. Build the pinned,
// desk-validated source once and bundle its CLI and engine source with desk so
// a normal `npm install -g @fde2e/desk` can actually launch HEVC/AV1 lanes.
const screenRelayWork = mkdtempSync(join(tmpdir(), 'desk-screen-relay-build-'));
const screenRelayPackDir = join(screenRelayWork, 'pack');
mkdirSync(screenRelayPackDir, { recursive: true });
function runChecked(command, args, options = {}) {
  const result = spawnSync(command, args, { encoding: 'utf8', ...options });
  if (result.error || result.status !== 0) {
    const detail = result.error?.message ?? result.stderr ?? result.signal ?? `exit code ${result.status}`;
    throw new Error(`${command} ${args.join(' ')} failed: ${detail}`);
  }
  return (result.stdout ?? '').trim();
}
try {
  const checkout = join(screenRelayWork, 'source');
  mkdirSync(checkout, { recursive: true });
  runChecked('git', ['init', '-q'], { cwd: checkout });
  runChecked('git', ['remote', 'add', 'origin', screenRelayRepository], { cwd: checkout });
  runChecked('git', ['fetch', '--quiet', '--depth', '1', 'origin', screenRelayRevision], { cwd: checkout });
  runChecked('git', ['checkout', '--quiet', '--detach', 'FETCH_HEAD'], { cwd: checkout });
  const actualRevision = runChecked('git', ['rev-parse', 'HEAD'], { cwd: checkout });
  if (actualRevision !== screenRelayRevision) throw new Error(`screen-relay source SHA mismatch: ${actualRevision}`);
  runChecked('npm', ['ci', '--ignore-scripts', '--no-audit', '--no-fund'], { cwd: checkout, stdio: 'inherit' });
  runChecked(process.execPath, ['build.mjs'], { cwd: checkout, stdio: 'inherit' });
  const engineTarball = runChecked('npm', ['pack', '--silent', '--pack-destination', screenRelayPackDir], { cwd: checkout }).split('\n').at(-1);
  if (!engineTarball) throw new Error('screen-relay npm pack did not produce a tarball');
  runChecked('npm', ['install', '--prefix', out, '--no-save', '--no-audit', '--no-fund', join(screenRelayPackDir, engineTarball)], { cwd: root, stdio: 'inherit' });
  const bundledCli = join(out, 'node_modules', 'screen-relay', 'dist', 'cli', 'relay.mjs');
  if (!existsSync(bundledCli)) throw new Error('bundled screen-relay CLI is missing');
  writeFileSync(join(out, 'engine-source-revision.txt'), screenRelayRevision + '\n');
  const codecHelp = runChecked(process.execPath, [bundledCli, 'up', '--help']);
  if (!codecHelp.includes('--codec')) throw new Error('bundled screen-relay CLI does not support --codec');
} finally {
  rmSync(screenRelayWork, { recursive: true, force: true });
}

for (const file of ['README.md', 'LICENSE']) {
  const from = join(root, file);
  if (existsSync(from)) cpSync(from, join(out, file));
}
for (const file of ['desk.js', 'desk-relay.js']) chmodSync(join(dist, file), 0o755);

console.log(`release/ 已生成：@fde2e/desk@${version}（3 个 CLI、${nativeTargets.length * 2} 个平台二进制：desk-rtc/desk-cu；screen-relay source ${screenRelayRevision.slice(0, 7)}）`);
