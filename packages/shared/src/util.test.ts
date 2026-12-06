import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  DEFAULT_RESERVED_SLUGS,
  formatCode,
  hashPassword,
  hostnameFromHostHeader,
  hostFromOrigin,
  isValidSlug,
  makeSlug,
  normalizeCode,
  slugify,
  verifyPassword,
} from './util.js';

test('注册码归一化：忽略分隔符、转大写、易混字符映射', () => {
  assert.equal(normalizeCode('abc-de fgh'), 'ABCDEFGH');
  assert.equal(normalizeCode('O0Il1'), '00111');
  assert.equal(normalizeCode('  p5jfq-1q90v  '), 'P5JFQ1Q90V');
});

test('注册码展示为 5-5 分组', () => {
  // 注意 normalizeCode 会把 I/L 映射成 1（Crockford 字母表不含 I/L/O/U）
  assert.equal(formatCode('abcdefghjk'), 'ABCDE-FGHJK');
  assert.equal(formatCode('abcde fghij'), 'ABCDE-FGH1J');
  assert.equal(formatCode('abc'), 'ABC');
});

test('slugify 产出 DNS 安全标签', () => {
  assert.equal(slugify('My Mac Mini!'), 'my-mac-mini');
  assert.equal(slugify('  --Hello__World--  '), 'hello-world');
  assert.equal(slugify('我的电脑'), 'device');
  assert.equal(slugify(''), 'device');
  assert.ok(slugify('x'.repeat(100)).length <= 24);
});

test('makeSlug 形如 <base>-<4 hex> 且合法', () => {
  const slug = makeSlug('Mac Mini', new Set());
  assert.match(slug, /^mac-mini-[0-9a-f]{4}$/);
  assert.ok(isValidSlug(slug));
  assert.ok(slug.length <= 40);
});

test('makeSlug 避开已占用与保留名', () => {
  const reserved = new Set(DEFAULT_RESERVED_SLUGS);
  assert.ok(!reserved.has(makeSlug('devices', new Set(), reserved)));
  const taken = new Set<string>();
  const a = makeSlug('box', taken);
  taken.add(a);
  const b = makeSlug('box', taken);
  assert.notEqual(a, b);
});

test('isValidSlug 边界', () => {
  assert.equal(isValidSlug('a'), true);
  assert.equal(isValidSlug('abc-123'), true);
  assert.equal(isValidSlug('-abc'), false);
  assert.equal(isValidSlug('abc-'), false);
  assert.equal(isValidSlug('ABC'), false);
  assert.equal(isValidSlug('a'.repeat(40)), true);
  assert.equal(isValidSlug('a'.repeat(41)), false);
  assert.equal(isValidSlug('a_b'), false);
});

test('密码摘要可验证且不含明文', () => {
  const stored = hashPassword('correct horse battery staple');
  assert.match(stored, /^scrypt\$[0-9a-f]{32}\$[0-9a-f]{128}$/);
  assert.ok(!stored.includes('correct horse'));
  assert.equal(verifyPassword('correct horse battery staple', stored), true);
  assert.equal(verifyPassword('wrong password', stored), false);
});

test('密码摘要每次加盐不同', () => {
  assert.notEqual(hashPassword('same'), hashPassword('same'));
});

test('非法摘要格式直接拒绝', () => {
  assert.equal(verifyPassword('x', ''), false);
  assert.equal(verifyPassword('x', 'plain$x$y'), false);
  assert.equal(verifyPassword('x', 'scrypt$only-salt'), false);
});

test('Host 头解析：小写化并去端口', () => {
  assert.equal(hostnameFromHostHeader('Example.COM:8080'), 'example.com');
  assert.equal(hostnameFromHostHeader('devices.gaubee.com'), 'devices.gaubee.com');
  assert.equal(hostnameFromHostHeader('  MAC.local:18080 '), 'mac.local');
  assert.equal(hostnameFromHostHeader('[::1]:80'), '[::1]');
  assert.equal(hostnameFromHostHeader(undefined), '');
  assert.equal(hostnameFromHostHeader(''), '');
});

test('Origin 解析出 host', () => {
  assert.equal(hostFromOrigin('https://devices.gaubee.com'), 'devices.gaubee.com');
  assert.equal(hostFromOrigin('http://127.0.0.1:18080'), '127.0.0.1:18080');
  assert.equal(hostFromOrigin('not a url'), '');
});
