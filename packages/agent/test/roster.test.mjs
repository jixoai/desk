import assert from "node:assert/strict";
import { test } from "node:test";

// 这两个判定决定「暂停期间谁能进来」，判错的后果是对称的：
// 太松 = 重连风暴止不住；太紧 = 管理端把自己锁在门外。所以单独测。
const { isForcedRetry, streamKind } = await import("../dist/tunnel.js");

test("force=1 被识别为人工重连", () => {
  assert.equal(isForcedRetry("/stream?force=1"), true);
  assert.equal(isForcedRetry("/__rtc/offer?force=1"), true);
  assert.equal(isForcedRetry("/stream?codec=hevc&force=1"), true);
  assert.equal(isForcedRetry("/stream?force=1&codec=hevc"), true);
});

test("没有 force=1 的不是人工重连", () => {
  assert.equal(isForcedRetry("/stream"), false);
  assert.equal(isForcedRetry("/stream?codec=hevc"), false);
  // 相近但不同的值不能误判成强制：否则暂停就形同虚设。
  assert.equal(isForcedRetry("/stream?force=0"), false);
  assert.equal(isForcedRetry("/stream?force=true"), false);
  assert.equal(isForcedRetry("/stream?notforce=1"), false);
  assert.equal(isForcedRetry("/stream?xforce=1"), false);
});

test("force 只认完整键值对，不被前缀/后缀骗过", () => {
  assert.equal(isForcedRetry("/stream?force=10"), false);
  assert.equal(isForcedRetry("/stream?force=1x"), false);
  assert.equal(isForcedRetry("/stream?codec=hevc&force=1&audio=1"), true);
});

test("连接分类：视频流、RTC 会话、普通请求", () => {
  assert.equal(streamKind("/stream"), "video");
  assert.equal(streamKind("/__rtc/offer"), "rtc");
  assert.equal(streamKind("/__rtc/session/123"), "rtc");
  assert.equal(streamKind("/"), "other");
  assert.equal(streamKind("/capabilities"), "other");
  // 前缀相近的不能误判成视频流。
  assert.equal(streamKind("/streaming"), "other");
  assert.equal(streamKind("/stream/extra"), "other");
});

test('routing parameters are removed without sorting the engine flags', async () => {
  const { stripRoutingQuery } = await import('../dist/tunnel.js');
  const actual = stripRoutingQuery(Buffer.from('GET /stream?take=1&viewer=one&clipboard=1&force=1 HTTP/1.1\r\n\r\n'));
  assert.equal(actual.toString(), 'GET /stream?take=1&clipboard=1 HTTP/1.1\r\n\r\n');
});
