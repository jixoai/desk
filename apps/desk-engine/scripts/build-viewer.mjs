#!/usr/bin/env node
// 把 engine/viewer（screen-relay fork 的 viewer 源）构建成内嵌资源：
// index.html + viewer.js。只依赖 desk 根的 esbuild，避免引入 screen-relay 的完整 CLI 依赖树。
import { createRequire } from 'node:module';
const requireFromRepo = createRequire(new URL('../../../package.json', import.meta.url));
const esbuild = requireFromRepo('esbuild');
const build = esbuild.build;
import { copyFileSync, mkdirSync, readFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const repoRoot = resolve(fileURLToPath(new URL('../../..', import.meta.url)));
const viewerDir = join(repoRoot, 'engine/viewer');
const outDir = process.argv[2];
if (!outDir) throw new Error('usage: build-viewer.mjs <out-dir>');
mkdirSync(outDir, { recursive: true });

const browserOptions = { bundle: true, format: 'iife', platform: 'browser', target: 'es2020' };

const worklet = await build({
  entryPoints: [join(viewerDir, 'audio-worklet.ts')],
  write: false,
  ...browserOptions,
});
const workletText = worklet.outputFiles[0].text;

await build({
  entryPoints: [join(viewerDir, 'main.ts')],
  outfile: join(outDir, 'viewer.js'),
  ...browserOptions,
  globalName: 'relayViewer',
  define: { __RELAY_AUDIO_WORKLET__: JSON.stringify(workletText) },
});
copyFileSync(join(viewerDir, 'index.html'), join(outDir, 'index.html'));
const html = readFileSync(join(outDir, 'index.html'), 'utf8');
if (!html.includes('viewer.js')) throw new Error('viewer index.html does not reference viewer.js');
console.log(`viewer built: ${outDir}`);
