import test from 'node:test';
import assert from 'node:assert/strict';
import { codecMime, pickCodec } from '../../dist/viewer/codec-choice.mjs';

const decodable = (...mimes) => new Set(mimes);

test('AV1 wins when both sides support it', () => {
  const picked = pickCodec(['hevc', 'h264', 'av1'], decodable('video/av1', 'video/h265', 'video/h264'));
  assert.equal(picked, 'av1');
});

test('falls back to HEVC when the browser cannot decode AV1', () => {
  // 典型情况：宿主有 AV1 硬编，但这台客户端只解 H.26x。
  const picked = pickCodec(['hevc', 'h264', 'av1'], decodable('video/h265', 'video/h264'));
  assert.equal(picked, 'hevc');
});

test('never picks a codec the host does not advertise', () => {
  // M1 宿主：/codecs 只有 hevc 与 h264，即使浏览器有 AV1 也不能请求。
  const picked = pickCodec(['hevc', 'h264'], decodable('video/av1', 'video/h265', 'video/h264'));
  assert.equal(picked, 'hevc');
});

test('H.264 remains the universal fallback', () => {
  assert.equal(pickCodec(['h264'], decodable('video/h264')), 'h264');
  assert.equal(pickCodec([], decodable('video/h264')), 'h264');
});

test('an unreadable capability report does not exclude candidates', () => {
  // 浏览器隐藏 getCapabilities 时，只按宿主能力选，而不是一律退回 H.264。
  assert.equal(pickCodec(['hevc', 'h264'], null), 'hevc');
  assert.equal(pickCodec(['av1', 'hevc', 'h264'], null), 'av1');
});

test('a browser that decodes nothing still gets H.264 rather than an impossible lane', () => {
  assert.equal(pickCodec(['av1', 'hevc', 'h264'], decodable('video/vp8')), 'h264');
});

test('codecMime maps the names the bridge uses', () => {
  assert.equal(codecMime('av1'), 'video/av1');
  assert.equal(codecMime('hevc'), 'video/h265');
  assert.equal(codecMime('h264'), 'video/h264');
  assert.equal(codecMime('unknown'), 'video/h264');
});
