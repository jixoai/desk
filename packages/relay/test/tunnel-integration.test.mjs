
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createServer, request as httpRequest } from 'node:http';
import { mkdtempSync, rmSync } from 'node:fs';
import { connect } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';
import { WebSocket } from 'ws';

const PORT = Number(process.env.TEST_RELAY_PORT ?? 18431);
const APP = 'http://127.0.0.1:' + PORT;

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function waitHealthy(timeoutMs = 20000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try { if ((await fetch(APP + '/healthz')).ok) return; } catch { /* not up yet */ }
    await sleep(100);
  }
  throw new Error('relay did not become healthy');
}

/** Raw request so Host and Cookie can be controlled; resolves on the complete response. */
function rawRequest({ host, path, method = 'GET', headers = {}, body, chunked = false }) {
  return new Promise((resolve, reject) => {
    const allHeaders = { Host: host, ...headers };
    // Without content-length Node's own client switches to chunked framing, which is exactly
    // the case the relay has to normalize. Setting the header by hand would send raw bytes
    // under a chunked declaration and the server would reject the request as malformed.
    void chunked;
    // agent:false keeps every call on a fresh connection: the tunnel answers with its own
    // Connection:close framing, so a pooled socket would desync the next request.
    const req = httpRequest({ host: '127.0.0.1', port: PORT, path, method, headers: allHeaders, agent: false }, (res) => {
      const chunks = [];
      res.on('data', (chunk) => chunks.push(chunk));
      res.on('end', () => resolve({
        status: res.statusCode,
        headers: res.headers,
        body: Buffer.concat(chunks).toString(),
      }));
    });
    req.setTimeout(8000, () => req.destroy(new Error('request timed out')));
    // Surface transport failures as a response so a failing step names itself.
    req.on('error', (error) => resolve({ status: 0, headers: {}, body: 'TRANSPORT: ' + error.message }));
    if (body !== undefined) req.write(body);
    req.end();
  });
}

function encodeFrame(type, id, payload) {
  const head = Buffer.alloc(9);
  head.writeUInt8(type, 0);
  head.writeUInt32BE(id, 1);
  head.writeUInt32BE(payload ? payload.length : 0, 5);
  return Buffer.concat([head, payload ?? Buffer.alloc(0)]);
}

function decodeFrames(buf) {
  const frames = [];
  let offset = 0;
  while (buf.length - offset >= 9) {
    const type = buf.readUInt8(offset);
    const id = buf.readUInt32BE(offset + 1);
    const length = buf.readUInt32BE(offset + 5);
    if (buf.length - offset - 9 < length) break;
    frames.push({ type, id, payload: buf.subarray(offset + 9, offset + 9 + length) });
    offset += 9 + length;
  }
  return frames;
}

/** Stand-in agent: speaks the tunnel protocol and proxies each stream to a local upstream. */
function startFakeAgent(token, upstreamPort) {
  const ws = new WebSocket('ws://127.0.0.1:' + PORT + '/agent', {
    headers: { authorization: 'Bearer ' + token, host: '127.0.0.1:' + PORT },
  });
  const sockets = new Map();
  const frames = [];
  ws.on('message', (data, binary) => {
    if (!binary) {
      const msg = JSON.parse(data.toString());
      if (msg.type === 'command') ws.send(JSON.stringify({ type: 'command-result', id: msg.id, ok: true, paused: msg.action === 'pause' }));
      return;
    }
    for (const frame of decodeFrames(Buffer.from(data))) {
      frames.push({ type: frame.type, id: frame.id, head: frame.type === 1 ? frame.payload.toString('latin1') : undefined });
      if (frame.type === 1) {
        // Mirror the real agent: the upstream connection is async, so a body that the relay
        // closes early must be replayed after the head is actually written.
        const socket = connect({ host: '127.0.0.1', port: upstreamPort }, () => {
          socket.write(frame.payload);
          if (socket.__pending?.length) {
            socket.write(socket.__pending);
            socket.__pending = Buffer.alloc(0);
          }
          if (socket.__endAfterFlush) socket.end();
        });
        socket.on('data', (chunk) => ws.send(encodeFrame(2, frame.id, chunk)));
        socket.on('end', () => ws.send(encodeFrame(3, frame.id)));
        socket.on('close', () => ws.send(encodeFrame(4, frame.id)));
        socket.on('error', () => ws.send(encodeFrame(4, frame.id)));
        sockets.set(frame.id, socket);
      } else if (frame.type === 2) {
        const sink = sockets.get(frame.id);
        if (sink && !sink.connecting) sink.write(frame.payload);
        else if (sink) sink.__pending = (sink.__pending ?? Buffer.alloc(0)).length ? Buffer.concat([sink.__pending, frame.payload]) : frame.payload;
      } else if (frame.type === 3) {
        const sink = sockets.get(frame.id);
        if (!sink) continue;
        if (sink.connecting) sink.__endAfterFlush = true;
        else sink.end();
      } else if (frame.type === 4) {
        sockets.get(frame.id)?.destroy();
        sockets.delete(frame.id);
      }
    }
  });
  return new Promise((resolve, reject) => {
    ws.on('open', () => resolve({ ws, frames }));
    ws.on('error', reject);
  });
}

test('viewer traffic crosses the tunnel for GET and for a body without content-length', async (t) => {
  const dataDir = mkdtempSync(join(tmpdir(), 'desk-relay-test-'));
  const received = [];
  const upstream = createServer((req, res) => {
    const chunks = [];
    req.on('data', (chunk) => chunks.push(chunk));
    req.on('end', () => {
      const body = Buffer.concat(chunks);
      received.push({ method: req.method, url: req.url, body: body.toString(), headers: req.headers });
      res.writeHead(200, { 'content-type': 'text/plain' });
      res.end(req.method + ' ' + body.length);
    });
  });
  await new Promise((resolve) => upstream.listen(0, '127.0.0.1', resolve));
  const upstreamPort = upstream.address().port;

  const relay = spawn(process.execPath, [fileURLToPath(new URL('../dist/cli.js', import.meta.url))], {
    env: {
      ...process.env,
      HOST: '127.0.0.1',
      PORT: String(PORT),
      DATA_DIR: dataDir,
      ADMIN_PASSWORD: 'testpass',
      COOKIE_SECRET: 'test-secret',
      APP_ORIGIN: APP,
      EXTRA_APP_HOSTS: '127.0.0.1',
      LOG_LEVEL: process.env.RELAY_TEST_DEBUG === '1' ? 'debug' : 'info',
    },
    stdio: ['ignore', 'ignore', 'inherit'],
  });
  t.after(() => {
    relay.kill('SIGKILL');
    upstream.close();
    rmSync(dataDir, { recursive: true, force: true });
  });

  await waitHealthy();

  const login = await fetch(APP + '/api/login', {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ password: 'testpass' }),
  });
  assert.equal(login.status, 204, 'admin login');
  const session = (login.headers.get('set-cookie') ?? '').split(';')[0];

  const codeRes = await fetch(APP + '/api/enroll-code', { method: 'POST', headers: { cookie: session } });
  const { code } = await codeRes.json();

  const enroll = await fetch(APP + '/api/devices/enroll', {
    method: 'POST',
    headers: { 'content-type': 'application/json', origin: APP },
    // The API hands out a display-formatted code while the store hashes the raw characters.
    body: JSON.stringify({ code: code.replace(/[^A-Za-z0-9]/g, ''), name: 'test-device' }),
  });
  const enrollText = await enroll.text();
  assert.equal(enroll.status, 200, 'device enroll: ' + enrollText);
  const enrolled = JSON.parse(enrollText);

  const agent = await startFakeAgent(enrolled.token, upstreamPort);
  await sleep(400);
  const list = async () => (await (await fetch(APP + '/api/devices', { headers: { cookie: session } })).json()).devices[0];
  assert.deepEqual((await list()).connections, []);
  assert.equal((await list()).rosterAvailable, false);
  const control = id => APP + '/api/devices/' + id + '/connections/command';
  assert.equal((await fetch(control('missing'), { method: 'POST', headers: { cookie: session } })).status, 404);
  assert.equal((await fetch(control(enrolled.device.id), { method: 'PATCH', headers: { cookie: session } })).status, 405);
  assert.equal((await fetch(control(enrolled.device.id), { method: 'DELETE', headers: { cookie: session } })).status, 405);
  agent.ws.send(JSON.stringify({ type: 'roster', paused: false, pausedUntil: null, connections: [
    { id:'viewer:test', role:'viewer', transports:['rtc'], ip:null, userAgent:null, openedAt:Date.now(), codec:'h264' },
  ] }));
  for (let i = 0; i < 30 && (await list()).connections.length === 0; i++) await sleep(20);
  assert.equal((await list()).connections[0]?.id, 'viewer:test');
  assert.equal((await list()).rosterAvailable, true);
  for (const action of ['pause', 'resume']) {
    const response = await fetch(APP + '/api/devices/' + enrolled.device.id + '/connections/command', {
      method:'POST', headers:{cookie:session,'content-type':'application/json'}, body:JSON.stringify({action}),
    });
    assert.equal(response.status, 200);
    const result = await response.json();
    assert.equal(result.ok, true);
    assert.equal(result.paused, action === 'pause');
    assert.ok(result.id);
  }


  const open = await fetch(APP + '/api/devices/' + enrolled.device.id + '/open', {
    method: 'POST',
    headers: { cookie: session },
  });
  const openText = await open.text();
  assert.equal(open.status, 200, 'device online: ' + openText);
  const { url, viewerHost } = JSON.parse(openText);
  assert.match(viewerHost, /^http:\/\/test-device-[a-f0-9]{4}\.localhost:\d+$/, 'loopback IPv4 origin defaults to a valid localhost viewer domain');

  const viewerHostHeader = viewerHost.replace(/^https?:\/\//, '');
  const ticket = new URL(url);
  const auth = await rawRequest({ host: viewerHostHeader, path: ticket.pathname + ticket.search });
  assert.equal(auth.status, 302, 'viewer ticket accepted');
  assert.match(auth.headers.location, /^\/__rtc\/viewer\?viewer=[A-Za-z0-9_-]+$/,  'authorized control opens the WebRTC viewer');
  const viewerCookie = (auth.headers['set-cookie'] ?? [''])[0].split(';')[0];
  assert.match(viewerCookie, /^gd_view=/, 'viewer cookie issued');

  const watchTicket = new URL(url);
  watchTicket.searchParams.set('view', 'watch');
  watchTicket.searchParams.set('codec', 'hevc');
  const watchAuth = await rawRequest({ host: viewerHostHeader, path: watchTicket.pathname + watchTicket.search });
  assert.equal(watchAuth.status, 302, 'watch-only viewer ticket accepted');
  const watchLocation = new URL(watchAuth.headers.location, 'http://viewer.test');
  assert.equal(watchLocation.searchParams.get('view'), 'watch');
  assert.equal(watchLocation.searchParams.get('codec'), 'hevc');

  const scopeTicket = new URL(url);
  scopeTicket.searchParams.set('scope', 'watch');
  const scopeAuth = await rawRequest({ host: viewerHostHeader, path: scopeTicket.pathname + scopeTicket.search });
  assert.equal(new URL(scopeAuth.headers.location, 'http://viewer.test').searchParams.get('view'), 'watch');

  const get = await rawRequest({ host: viewerHostHeader, path: '/probe', headers: { cookie: viewerCookie } });
  const trace = JSON.stringify(agent.frames);
  assert.equal(get.status, 200, 'GET reaches the device (' + get.status + ' ' + get.body + ') frames=' + trace);
  assert.equal(get.body, 'GET 0');

  // The browser's offer POST carries a content-length; that is the path production uses.
  const post = await rawRequest({
    host: viewerHostHeader,
    path: '/probe',
    method: 'POST',
    headers: { cookie: viewerCookie, 'content-length': '5', 'content-type': 'application/sdp' },
    body: 'HELLO',
  });
  assert.equal(post.status, 200, 'chunked POST reaches the device: ' + post.status + ' ' + post.body + ' upstream=' + JSON.stringify(received) + ' frames=' + JSON.stringify(agent.frames));
  assert.equal(post.body, 'POST 5', 'the body arrives exactly once, got: ' + post.body);
});
