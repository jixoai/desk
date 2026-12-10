import { test } from 'node:test';
import assert from 'node:assert/strict';
import { engineLostAfter } from '../dist/engine.js';

// 重启门槛判错会伤到用户：太松则抖动就重启（画面中断），太紧则引擎真死了也不救。
test('一次探测失败不足以重启', () => {
  assert.equal(engineLostAfter(1), false);
});

test('连续两次失败才重启', () => {
  assert.equal(engineLostAfter(2), true);
  assert.equal(engineLostAfter(3), true);
});

test('零次失败不重启', () => {
  assert.equal(engineLostAfter(0), false);
});
