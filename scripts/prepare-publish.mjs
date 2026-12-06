#!/usr/bin/env node
// npm publish 不会像 pnpm publish 那样改写 workspace: 协议依赖，
// 因此发布前把 `workspace:*` 替换成实际版本号。只改 package.json，不改仓库源码。
import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = join(fileURLToPath(import.meta.url), '..', '..');
const PKG_DIRS = ['shared', 'agent', 'relay'];

const versions = new Map();
for (const dir of PKG_DIRS) {
  const pkg = JSON.parse(readFileSync(join(root, 'packages', dir, 'package.json'), 'utf8'));
  versions.set(pkg.name, pkg.version);
}

let changed = 0;
for (const dir of PKG_DIRS) {
  const path = join(root, 'packages', dir, 'package.json');
  const raw = readFileSync(path, 'utf8');
  const pkg = JSON.parse(raw);
  for (const field of ['dependencies', 'devDependencies', 'peerDependencies', 'optionalDependencies']) {
    const deps = pkg[field];
    if (!deps) continue;
    for (const [name, range] of Object.entries(deps)) {
      if (typeof range !== 'string' || !range.startsWith('workspace:')) continue;
      const version = versions.get(name);
      if (!version) throw new Error(`${pkg.name}: 无法解析 workspace 依赖 ${name}`);
      deps[name] = `^${version}`;
      changed++;
    }
  }
  writeFileSync(path, JSON.stringify(pkg, null, 2) + '\n');
}

console.log(`prepare-publish: 改写 ${changed} 个 workspace 依赖，版本 ${[...versions].map(([n, v]) => `${n}@${v}`).join(', ')}`);
