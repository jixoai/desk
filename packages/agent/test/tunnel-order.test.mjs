import assert from 'node:assert/strict';
import net from 'node:net';
import { once } from 'node:events';
import { FrameType, encodeFrame } from '@fde2e/desk-shared';
import { WebSocketServer } from 'ws';
import { test } from 'node:test';
import { TunnelClient } from '../dist/tunnel.js';

test('request body arriving before TCP connect is written after the request head', async (t) => {
  const upstream = net.createServer();
  upstream.listen(0, '127.0.0.1');
  await once(upstream, 'listening');
  const upstreamPort = upstream.address().port;

  const received = new Promise((resolve, reject) => {
    upstream.once('connection', (socket) => {
      let raw = Buffer.alloc(0);
      socket.on('data', (chunk) => {
        raw = Buffer.concat([raw, chunk]);
        const end = raw.indexOf('\r\n\r\n');
        if (end < 0) return;
        const head = raw.subarray(0, end + 4).toString('latin1');
        const length = Number(head.match(/\r\ncontent-length:\s*(\d+)/i)?.[1] ?? 0);
        if (raw.length < end + 4 + length) return;
        resolve({ head, body: raw.subarray(end + 4, end + 4 + length).toString() });
        socket.end('HTTP/1.1 204 No Content\r\nContent-Length: 0\r\nConnection: close\r\n\r\n');
      });
      socket.on('error', reject);
    });
  });

  const relay = new WebSocketServer({ host: '127.0.0.1', port: 0 });
  await once(relay, 'listening');
  t.after(async () => {
    relay.close();
    await new Promise((resolve) => upstream.close(resolve));
  });

  const client = new TunnelClient({
    serverUrl: `http://127.0.0.1:${relay.address().port}`,
    deviceToken: 'test-token',
    enginePort: upstreamPort,
    getEngineToken: () => null,
    hello: { type: 'hello', slug: 'test' },
    log: { info() {}, warn() {}, error() {}, debug() {} },
  });
  t.after(() => client.stop());

  const connection = once(relay, 'connection');
  client.start();
  const [relaySocket] = await connection;
  const head = Buffer.from(
    'POST /offer HTTP/1.1\r\nHost: relay.test\r\nContent-Length: 5\r\nConnection: close\r\n\r\n',
  );
  relaySocket.send(Buffer.concat([
    encodeFrame(FrameType.Open, 7, head),
    encodeFrame(FrameType.Data, 7, Buffer.from('HELLO')),
    encodeFrame(FrameType.End, 7),
  ]));

  let timeout;
  try {
    const request = await Promise.race([
      received,
      new Promise((_, reject) => { timeout = setTimeout(() => reject(new Error('upstream request timed out')), 3000); }),
    ]);
    assert.match(request.head, /^POST \/offer HTTP\/1\.1\r\n/);
    assert.equal(request.body, 'HELLO');
  } finally {
    clearTimeout(timeout);
  }
});
