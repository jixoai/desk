#!/usr/bin/env node
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { createServer, request as httpRequest } from 'node:http';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { once } from 'node:events';
import { setTimeout as delay } from 'node:timers/promises';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';

const [relayCli, wsModule, playwrightModule, chrome, outputFile] = process.argv.slice(2);
assert.ok(outputFile, 'Pass packaged desk-relay CLI, ws module, Playwright module, Chrome executable and output JSON path');
const require = createRequire(import.meta.url);
const WebSocket = require(wsModule);
const root = mkdtempSync(join(tmpdir(), 'desk-relay-domain-package-'));
const dataDir = join(root, 'relay-data');
const adminPassword = 'relay-domain-test-password';
const cookieSecret = 'relay-domain-test-cookie-secret-32-bytes';

async function freePort() {
  const server = createServer();
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const port = server.address().port;
  await new Promise(resolve => server.close(resolve));
  return port;
}

function rawRequest(port, host, path, headers = {}) {
  return new Promise((resolve, reject) => {
    const request = httpRequest({ hostname: '127.0.0.1', port, path, headers: { Host: host, ...headers }, agent: false }, response => {
      const chunks = [];
      response.on('data', chunk => chunks.push(chunk));
      response.on('end', () => resolve({ status: response.statusCode, headers: response.headers, body: Buffer.concat(chunks).toString() }));
    });
    request.setTimeout(5000, () => request.destroy(new Error('HTTP request timed out')));
    request.once('error', reject);
    request.end();
  });
}

const port = await freePort();
const origin = `http://127.0.0.1:${port}`;
const relay = spawn(process.execPath, [relayCli], {
  env: { ...process.env, HOST: '127.0.0.1', PORT: String(port), APP_ORIGIN: origin, DATA_DIR: dataDir,
    ADMIN_PASSWORD: adminPassword, COOKIE_SECRET: cookieSecret, EXTRA_APP_HOSTS: '' },
  stdio: ['ignore', 'pipe', 'pipe'],
});
let output = '';
relay.stdout.on('data', chunk => { output += chunk.toString(); });
relay.stderr.on('data', chunk => { output += chunk.toString(); });
let agent, browser;
try {
  let ready = false;
  for (let i = 0; i < 100; i++) {
    try {
      const response = await fetch(origin + '/api/health');
      if (response.ok) { ready = true; break; }
    } catch { /* wait for server */ }
    if (relay.exitCode !== null) throw new Error('Packaged desk-relay exited early\n' + output);
    await delay(100);
  }
  assert.ok(ready, 'packaged relay did not become ready');

  const login = await fetch(origin + '/api/login', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ password: adminPassword }) });
  assert.equal(login.status, 204);
  const cookie = login.headers.get('set-cookie').split(';')[0];
  const codeResponse = await fetch(origin + '/api/enroll-code', { method: 'POST', headers: { cookie } });
  assert.equal(codeResponse.status, 200);
  const { code } = await codeResponse.json();
  const enrollment = await fetch(origin + '/api/devices/enroll', {
    method: 'POST', headers: { 'content-type': 'application/json', origin },
    body: JSON.stringify({ code: code.replace(/[^A-Za-z0-9]/g, ''), name: 'relay-loopback' }),
  });
  const enrollmentText = await enrollment.text();
  assert.equal(enrollment.status, 200, enrollmentText);
  const enrolled = JSON.parse(enrollmentText);
  const slug = enrolled.device.slug;

  agent = new WebSocket(`ws://127.0.0.1:${port}/agent`, { headers: { authorization: `Bearer ${enrolled.token}`, host: `127.0.0.1:${port}` } });
  await once(agent, 'open');
  agent.send(JSON.stringify({ type: 'hello', slug, name: 'relay-loopback', hostname: 'loopback-test', platform: 'darwin', arch: 'arm64' }));
  agent.on('message', (data, binary) => {
    if (!binary) return;
    const frame = Buffer.from(data);
    if (frame.length < 9 || frame.readUInt8(0) !== 1) return;
    const streamId = frame.readUInt32BE(1), head = frame.subarray(9).toString('latin1');
    if (!head.startsWith('GET /__rtc/viewer')) return;
    const body = '<!doctype html><meta charset="utf-8"><title>packaged viewer route</title><main id="route-result">packaged-relay-viewer-route-ok</main>';
    const response = Buffer.from(`HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: ${Buffer.byteLength(body)}\r\nConnection: close\r\n\r\n${body}`);
    const dataFrame = Buffer.alloc(9 + response.length);
    dataFrame.writeUInt8(2, 0); dataFrame.writeUInt32BE(streamId, 1); dataFrame.writeUInt32BE(response.length, 5); response.copy(dataFrame, 9);
    const endFrame = Buffer.alloc(9); endFrame.writeUInt8(3, 0); endFrame.writeUInt32BE(streamId, 1);
    agent.send(dataFrame); agent.send(endFrame);
  });
  let online = false;
  for (let i = 0; i < 50; i++) {
    const response = await fetch(origin + '/api/devices', { headers: { cookie } });
    const devices = (await response.json()).devices;
    online = devices.find(device => device.id === enrolled.device.id)?.online === true;
    if (online) break;
    await delay(100);
  }
  assert.ok(online, 'fake device agent must become online');

  const openResponse = await fetch(origin + '/api/devices/' + encodeURIComponent(enrolled.device.id) + '/open', { method: 'POST', headers: { cookie } });
  assert.equal(openResponse.status, 200);
  const { url: viewerUrl, viewerHost } = await openResponse.json();
  const expectedViewerHost = `http://${slug}.localhost:${port}`;
  assert.equal(viewerHost, expectedViewerHost, 'loopback IPv4 APP_ORIGIN must derive localhost viewer domain');
  const ticket = new URL(viewerUrl);
  const routed = await rawRequest(port, new URL(viewerHost).host, ticket.pathname + ticket.search);
  assert.equal(routed.status, 302, `packaged relay must route the ticketed localhost viewer: ${routed.status} ${routed.body}`);
  assert.match(routed.headers.location, /^\/__rtc\/viewer\?viewer=/);
  assert.match(routed.headers['set-cookie']?.[0] ?? '', /^gd_view=/);

  const { chromium } = await import(pathToFileURL(playwrightModule));
  browser = await chromium.launch({ executablePath: chrome, headless: false, args: ['--no-sandbox', '--disable-features=WebRtcHideLocalIpsWithMdns'] });
  const page = await browser.newPage();
  const browserErrors = [];
  page.on('pageerror', error => browserErrors.push(error.message));
  await page.goto(viewerUrl);
  await page.locator('#route-result').waitFor({ timeout: 10000 });
  assert.equal(await page.locator('#route-result').textContent(), 'packaged-relay-viewer-route-ok');
  const browserRoute = { finalUrl: page.url(), title: await page.title(), body: await page.locator('#route-result').textContent(), errors: browserErrors };
  assert.equal(new URL(browserRoute.finalUrl).hostname, `${slug}.localhost`);

  const result = { packageName: '@fde2e/desk', version: '0.1.1', appOrigin: origin,
    derivedViewerHost: viewerHost, expectedViewerHost, ticketedViewerRouteStatus: routed.status,
    viewerRedirect: routed.headers.location, browserRoute, online: true,
    caveat: 'The packaged Relay loopback viewer hostname, ticket authorization and browser route were tested. The fake agent only returns a viewer marker page, so this does not validate public NAT traversal or video/WebRTC media.' };
  await import('node:fs/promises').then(fs => fs.writeFile(outputFile, JSON.stringify(result, null, 2) + '\n'));
  console.log(JSON.stringify(result, null, 2));
} finally {
  if (browser) await browser.close().catch(() => {});
  if (agent) { agent.close(); }
  if (relay.exitCode === null) {
    relay.kill('SIGTERM');
    await Promise.race([once(relay, 'exit'), delay(3000)]);
    if (relay.exitCode === null) relay.kill('SIGKILL');
  }
  rmSync(root, { recursive: true, force: true });
}
