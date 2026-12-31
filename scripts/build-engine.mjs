#!/usr/bin/env node
// 构建 desk 自有引擎内核并放进发布包：
//   - 宿主平台：编译 engine/（C++17 + ScreenCaptureKit/VideoToolbox 或 Linux/Windows 后端），
//     产物放 release/bin/<platform>-<arch>/relay-engine 与 viewer/；
//   - macOS：额外构建并安装 desk-engine.app（稳定 launcher + 版本化内核），
//     让 TCC 权限归因到 dev.fde2e.engine。
import { spawnSync } from 'node:child_process';
import { chmodSync, cpSync, existsSync, mkdirSync, rmSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = join(fileURLToPath(import.meta.url), '..', '..');
const agentPkg = JSON.parse((await import('node:fs')).readFileSync(join(root, 'packages/agent/package.json'), 'utf8'));
const version = agentPkg.version ?? '0.0.0';
const targetDir = join(root, 'release', 'bin', `${process.platform}-${process.arch}`);
const modes = new Set(process.argv.slice(2));

function run(command, args, options = {}) {
  const result = spawnSync(command, args, { stdio: 'inherit', ...options });
  if (result.error || result.status !== 0) {
    const detail = result.error?.message ?? (result.signal ? `signal ${result.signal}` : `exit code ${result.status}`);
    throw new Error(`${command} ${args.join(' ')} failed (${detail})`);
  }
}

/** Can this host build the vendored C++ engine right now? */
export function engineBuildable() {
  if (process.env.DESK_SKIP_ENGINE === '1') return false;
  if (process.platform === 'win32') {
    // Windows engine builds run inside MSYS2 in dedicated CI jobs.
    return false;
  }
  const pkgs = process.platform === 'darwin'
    ? ['x264', 'opus', 'libwebsockets', 'libavcodec', 'libavutil']
    : ['x264', 'opus', 'libwebsockets'];
  const check = spawnSync('pkg-config', ['--exists', ...pkgs], { encoding: 'utf8' });
  return !check.error && check.status === 0;
}

export function buildEngineBinary({ outDir = targetDir } = {}) {
  const jobs = String(process.env.DESK_ENGINE_JOBS || (() => {
    const result = spawnSync('sysctl', ['-n', 'hw.ncpu'], { encoding: 'utf8' });
    if (result.status === 0) return result.stdout.trim();
    return '4';
  })());
  run('make', ['-C', join(root, 'engine'), `-j${jobs}`, `ENGINE_VERSION=${version}`, 'relay-engine']);
  mkdirSync(outDir, { recursive: true });
  const name = process.platform === 'win32' ? 'relay-engine.exe' : 'relay-engine';
  const binary = join(outDir, name);
  rmSync(binary, { force: true });
  cpSync(join(root, 'engine', 'relay-engine'), binary);
  chmodSync(binary, 0o755);
  const viewerOut = join(outDir, 'viewer');
  rmSync(viewerOut, { recursive: true, force: true });
  run(process.execPath, [join(root, 'apps/desk-engine/scripts/build-viewer.mjs'), viewerOut], {
    env: { ...process.env, NODE_PATH: join(root, 'node_modules') },
  });
  return binary;
}

if (import.meta.url === `file://${process.argv[1]}`) {
  const binary = buildEngineBinary();
  console.log(`relay-engine ${version} → ${binary}`);
  if (process.platform === 'darwin') {
    run('bash', [join(root, 'apps/desk-engine/scripts/build.sh')]);
  }
}
