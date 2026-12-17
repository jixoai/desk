import assert from 'node:assert/strict';
import { once } from 'node:events';
import http from 'node:http';
import net from 'node:net';
import { test } from 'node:test';
import { startLocalProxy } from '../dist/local-proxy.js';
import { rewriteRequestHead } from '../dist/rewrite.js';

const key = 'k'.repeat(24);
const log = { info() {}, warn() {}, error() {}, debug() {} };
const host = '127.0.0.1';

async function listen(server) {
  server.listen(0, host);
  await once(server, 'listening');
  return server.address().port;
}

function get(port, agent, path) {
  return new Promise((resolve, reject) => {
    const req = http.get({ host, port, agent, path, headers: { cookie: 'gd_lan=' + key } }, res => {
      let body = '';
      res.on('data', chunk => { body += chunk; });
      res.on('end', () => resolve([res.statusCode, body]));
      res.on('error', reject);
    });
    req.on('error', reject);
    req.setTimeout(3000, () => req.destroy(new Error('request timeout')));
  });
}

test('a keep-alive client can alternate between bridge and engine across engine restarts', async t => {
  const agent = new http.Agent({ keepAlive: true, maxSockets: 1 });
  let generation = 1;
  const bridge = http.createServer((req, res) => {
    res.statusCode = req.url === '/__rtc/healthz' ? 200 : 404;
    res.end('bridge');
  });
  const engine = http.createServer((req, res) => {
    res.statusCode = req.url === '/capabilities' ? 200 : 404;
    res.end(req.headers.authorization === 'Bearer generation' + generation ? 'engine' : 'stale');
  });
  const blocker = net.createServer();
  const listenPort = await listen(blocker);
  await new Promise(resolve => blocker.close(resolve));
  const proxy = startLocalProxy({ listenHost: host, listenPort, enginePort: await listen(engine),
    rtcPort: await listen(bridge), key, log, getEngineToken: () => 'generation' + generation });
  t.after(() => {
    agent.destroy();
    proxy.close();
    for (const srv of [engine, bridge]) { srv.closeAllConnections(); srv.close(); }
  });
  await proxy.listening;
  assert.deepEqual(await get(proxy.port, agent, '/__rtc/healthz'), [200, 'bridge']);
  assert.deepEqual(await get(proxy.port, agent, '/capabilities'), [200, 'engine']);
  generation++;
  assert.deepEqual(await get(proxy.port, agent, '/capabilities'), [200, 'engine']);
  assert.deepEqual(await get(proxy.port, agent, '/__rtc/healthz'), [200, 'bridge']);
});

test('WebSocket upgrades retain the original upgrade handshake', () => {
  const crlf = String.fromCharCode(13, 10);
  const head = ['GET /stream HTTP/1.1','Host: localhost','Connection: Upgrade',
    'Upgrade: websocket','Sec-WebSocket-Protocol: nsl1','',''].join(crlf);
  const rewritten = rewriteRequestHead(Buffer.from(head), { token: 'session', closeHttp: true }).toString();
  assert.match(rewritten, /Connection: Upgrade/i);
  assert.match(rewritten, /Upgrade: websocket/i);
  assert.match(rewritten, /Sec-WebSocket-Protocol: nsl1, bearer.session/);
  assert.doesNotMatch(rewritten, /Connection: close/i);
});
