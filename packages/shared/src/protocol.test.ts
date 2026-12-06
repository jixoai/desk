import assert from 'node:assert/strict';
import { test } from 'node:test';
import { FrameDecoder, FrameType, MAX_HEAD_SIZE, TUNNEL_HEADER_SIZE, encodeFrame } from './protocol.js';

test('帧头是 9 字节：type / streamId / length 均为大端', () => {
  const frame = encodeFrame(FrameType.Data, 0x01020304, Buffer.from('hi'));
  assert.equal(TUNNEL_HEADER_SIZE, 9);
  assert.equal(frame.length, 9 + 2);
  assert.equal(frame.readUInt8(0), FrameType.Data);
  assert.equal(frame.readUInt32BE(1), 0x01020304);
  assert.equal(frame.readUInt32BE(5), 2);
  assert.equal(frame.subarray(9).toString(), 'hi');
});

test('streamId 按无符号处理', () => {
  const frame = encodeFrame(FrameType.Open, 0xffffffff, '');
  assert.equal(frame.readUInt32BE(1), 0xffffffff);
});

test('字符串 payload 按 UTF-8 编码', () => {
  const frame = encodeFrame(FrameType.Open, 1, 'GET / HTTP/1.1\r\n\r\n');
  assert.equal(frame.subarray(TUNNEL_HEADER_SIZE).toString('utf8'), 'GET / HTTP/1.1\r\n\r\n');
});

test('解码器还原一个消息里的多帧', () => {
  const chunk = Buffer.concat([
    encodeFrame(FrameType.Open, 1, 'GET / HTTP/1.1\r\n\r\n'),
    encodeFrame(FrameType.Data, 2, 'hello'),
    encodeFrame(FrameType.End, 2),
  ]);
  const frames = new FrameDecoder().push(chunk);
  assert.equal(frames.length, 3);
  assert.deepEqual(frames.map((f) => [f.type, f.streamId, f.payload.toString()]), [
    [FrameType.Open, 1, 'GET / HTTP/1.1\r\n\r\n'],
    [FrameType.Data, 2, 'hello'],
    [FrameType.End, 2, ''],
  ]);
});

test('解码器跨分片累积，未收齐时不产出', () => {
  const decoder = new FrameDecoder();
  const frame = encodeFrame(FrameType.Data, 7, 'abcdef');
  assert.equal(decoder.push(frame.subarray(0, 4)).length, 0);
  assert.equal(decoder.push(frame.subarray(4, 8)).length, 0);
  const frames = decoder.push(frame.subarray(8));
  assert.equal(frames.length, 1);
  assert.equal(frames[0]!.streamId, 7);
  assert.equal(frames[0]!.payload.toString(), 'abcdef');
});

test('逐字节投递也能正确重组', () => {
  const decoder = new FrameDecoder();
  const frame = encodeFrame(FrameType.Data, 3, 'xyz');
  const got = [];
  for (const byte of frame) got.push(...decoder.push(Buffer.from([byte])));
  assert.equal(got.length, 1);
  assert.equal(got[0]!.payload.toString(), 'xyz');
});

test('超长 length 字段触发复位，不抛异常', () => {
  const bogus = Buffer.alloc(TUNNEL_HEADER_SIZE);
  bogus.writeUInt8(FrameType.Data, 0);
  bogus.writeUInt32BE(1, 1);
  bogus.writeUInt32BE(0x7fffffff, 5);
  const decoder = new FrameDecoder();
  assert.deepEqual(decoder.push(bogus), []);
  // 复位后仍可正常解析新帧
  const frames = decoder.push(encodeFrame(FrameType.Data, 9, 'ok'));
  assert.equal(frames.length, 1);
  assert.equal(frames[0]!.payload.toString(), 'ok');
});

test('请求头上限为 64 KiB', () => {
  assert.equal(MAX_HEAD_SIZE, 64 * 1024);
});
