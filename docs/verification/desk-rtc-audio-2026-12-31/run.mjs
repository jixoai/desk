#!/usr/bin/env node
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createServer } from 'node:http';
import { readFileSync, writeFileSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { once } from 'node:events';
import { setTimeout as delay } from 'node:timers/promises';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';

const [bridgeBinary, wsModule, playwrightModule, chrome, h264File, opusPacketsFile, outDir] = process.argv.slice(2);
assert.ok(outDir, 'usage: run.mjs bridge ws playwright chrome h264 opusPackets outDir');
const require = createRequire(import.meta.url);
const { WebSocketServer, WebSocket } = require(wsModule);

// --- fixtures ---
const h264Bytes = readFileSync(h264File);
function splitH264(data) {
  const starts = [];
  for (let i = 0; i + 4 < data.length;) {
    if (data[i] === 0 && data[i + 1] === 0 && data[i + 2] === 0 && data[i + 3] === 1) { starts.push([i, 4]); i += 4; }
    else if (data[i] === 0 && data[i + 1] === 0 && data[i + 2] === 1) { starts.push([i, 3]); i += 3; }
    else i++;
  }
  const units = [];
  let current = [];
  for (let i = 0; i < starts.length; i++) {
    const [position, prefix] = starts[i];
    const end = starts[i + 1]?.[0] ?? data.length;
    const nal = data.subarray(position + prefix, end);
    if (nal.length < 1) continue;
    const type = nal[0] & 0x1f;
    const bytes = Buffer.concat([Buffer.from([0, 0, 0, 1]), nal]);
    if (type === 9 || type === 7 || type === 8) current.push(bytes);
    else {
      current.push(bytes);
      if (type === 1 || type === 5) { units.push({ data: Buffer.concat(current), keyframe: current.some(b => (b[4] & 0x1f) === 5) }); current = []; }
    }
  }
  if (current.length) units.push({ data: Buffer.concat(current), keyframe: false });
  return units.filter(u => u.data.length > 4);
}
const encoded = splitH264(h264Bytes);
assert.ok(encoded.length > 20, `expected H264 access units, got ${encoded.length}`);
const opusPackets = JSON.parse(readFileSync(opusPacketsFile, 'utf8')).map(text => Buffer.from(text, 'base64'));
assert.ok(opusPackets.length > 20, 'expected opus packets');

function nsl(type, flags, generation, sequence, payload) {
  const message = Buffer.alloc(20 + payload.length);
  message.write('NSL1', 0, 'ascii');
  message.writeUInt8(1, 4);
  message.writeUInt8(type, 5);
  message.writeUInt16BE(flags, 6);
  message.writeUInt32BE(generation, 8);
  message.writeUInt32BE(sequence, 12);
  message.writeUInt32BE(payload.length, 16);
  payload.copy(message, 20);
  return message;
}
function videoFrame(unit, sequence, captureUs) {
  const video = Buffer.alloc(12 + unit.data.length);
  video.writeUInt16BE(640, 0);
  video.writeUInt16BE(360, 2);
  video.writeBigUInt64BE(BigInt(captureUs), 4);
  unit.data.copy(video, 12);
  return nsl(1, unit.keyframe ? 1 : 0, 1, sequence, video);
}
function audioFrame(packet, sequence, captureUs) {
  const payload = Buffer.alloc(8 + packet.length);
  payload.writeBigUInt64BE(BigInt(captureUs), 0);
  packet.copy(payload, 8);
  return nsl(8, 0, 1, sequence, payload);
}
function cursorMessage(sequence) {
  const rgba = Buffer.from([255, 0, 0, 255]);
  const payload = Buffer.alloc(8 + rgba.length);
  payload.writeUInt16BE(1, 0); payload.writeUInt16BE(1, 2); rgba.copy(payload, 8);
  return nsl(6, 0, 1, sequence, payload);
}

// --- fake engine ---
let clipboardText = '';
let streamAccepted = false;
let audioQueryCount = 0;
const inputRecords = [];
let sentFrames = 0, sentAudio = 0, ackCount = 0;
let videoTimer, audioTimer, cursorTimer;
const startedAt = process.hrtime.bigint() / 1000n;
const sockets = new WebSocketServer({ noServer: true, perMessageDeflate: false, maxPayload: 8 << 20,
  handleProtocols(protocols) { return protocols.has('nsl1') ? 'nsl1' : false; },
});
const fakeEngine = createServer((request, response) => {
  const url = new URL(request.url ?? '/', 'http://localhost');
  if (url.pathname === '/capabilities') {
    response.writeHead(200, { 'content-type': 'application/json', 'cache-control': 'no-store' });
    response.end(JSON.stringify({ lanes: [{ codec: 'h264', encoder: 'fake-h264', hardware: true, state: 'hardware_active', encoded: sentFrames, subscribers: 1 }], audio: true, audio_info: { output: true } }));
  } else if (url.pathname === '/clipboard' && request.method === 'GET') {
    response.writeHead(200, { 'content-type': 'application/json', 'cache-control': 'no-store' });
    response.end(JSON.stringify({ text: clipboardText }));
  } else if (url.pathname === '/clipboard' && request.method === 'POST') {
    const chunks = [];
    request.on('data', chunk => chunks.push(Buffer.from(chunk)));
    request.on('end', () => { clipboardText = Buffer.concat(chunks).toString('utf8'); response.writeHead(200, { 'content-length': '0' }); response.end(); });
  } else {
    response.writeHead(404, { 'content-length': '0' });
    response.end();
  }
});
fakeEngine.on('upgrade', (request, socket, head) => {
  const url = new URL(request.url ?? '/', 'http://localhost');
  if (url.pathname !== '/stream') { socket.write('HTTP/1.1 400 Bad Request\r\nConnection: close\r\nContent-Length: 0\r\n\r\n'); socket.destroy(); return; }
  sockets.handleUpgrade(request, socket, head, ws => {
    streamAccepted = true;
    if (url.searchParams.get('audio') === '1') audioQueryCount++;
    let frameIndex = 0, audioIndex = 0, cursorSeq = 0;
    const sendVideo = () => {
      if (ws.readyState !== WebSocket.OPEN) return;
      const unit = encoded[frameIndex++ % encoded.length];
      ws.send(videoFrame(unit, frameIndex, Number(process.hrtime.bigint() / 1000n - startedAt)));
      sentFrames++;
    };
    const sendAudio = () => {
      if (ws.readyState !== WebSocket.OPEN) return;
      const packet = opusPackets[audioIndex % opusPackets.length];
      ws.send(audioFrame(packet, audioIndex + 1, Number(process.hrtime.bigint() / 1000n - startedAt)));
      audioIndex++; sentAudio++;
    };
    const sendCursor = () => {
      if (ws.readyState !== WebSocket.OPEN) return;
      ws.send(cursorMessage(++cursorSeq));
    };
    ws.on('message', (raw, binary) => {
      if (!binary) return;
      const message = Buffer.from(raw);
      if (message.length < 20 || message.toString('ascii', 0, 4) !== 'NSL1') return;
      const type = message.readUInt8(5);
      if (type === 2) ackCount++;
      if (type === 3) { const record = message.subarray(20); if (record.length === 16) inputRecords.push({ type: record.readUInt8(0), code: record.readUInt16BE(2) }); }
    });
    // Engine audio state (type 10): output available, revision 1.
    ws.send(nsl(10, 0, 1, 0, Buffer.from([1, 0, 1])));
    sendVideo(); sendAudio();
    const v = setInterval(sendVideo, Math.round(1000 / 15));
    const a = setInterval(sendAudio, 20);
    const c = setInterval(sendCursor, 1000);
    ws.on('close', () => { clearInterval(v); clearInterval(a); clearInterval(c); });
  });
});

async function freePort() {
  const probe = createServer();
  probe.listen(0, '127.0.0.1');
  await once(probe, 'listening');
  const port = probe.address().port;
  await new Promise(resolve => probe.close(resolve));
  return port;
}

const stateDir = mkdtempSync(join(tmpdir(), 'desk-audio-state-'));
let bridge, browser;
const evidence = { startedAt: new Date().toISOString(), videoUnits: encoded.length, opusPackets: opusPackets.length };
try {
  fakeEngine.listen(0, '127.0.0.1');
  await once(fakeEngine, 'listening');
  const enginePort = fakeEngine.address().port;
  const bridgePort = await freePort();
  bridge = spawn(bridgeBinary, ['--engine-port', String(enginePort), '--listen', `127.0.0.1:${bridgePort}`, '--platform', 'darwin', '--state-dir', stateDir, '--debug'], { stdio: ['pipe', 'ignore', 'pipe'] });
  let bridgeLog = '';
  bridge.stderr.on('data', chunk => { bridgeLog += chunk.toString(); });
  let healthy = false;
  for (let i = 0; i < 100; i++) {
    try { if ((await fetch(`http://127.0.0.1:${bridgePort}/healthz`)).ok) { healthy = true; break; } } catch {}
    if (bridge.exitCode !== null) throw new Error('desk-rtc exited early\n' + bridgeLog);
    await delay(100);
  }
  assert.ok(healthy, 'desk-rtc health endpoint did not become ready');

  const { chromium } = await import(pathToFileURL(playwrightModule));
  browser = await chromium.launch({ executablePath: chrome, headless: false, args: ['--no-sandbox', '--disable-features=WebRtcHideLocalIpsWithMdns', '--autoplay-policy=no-user-gesture-required'] });
  const context = await browser.newContext({ viewport: { width: 1280, height: 720 } });
  await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: `http://127.0.0.1:${bridgePort}` });
  const page = await context.newPage();
  await page.route(/\/__desk\/state(?:\?.*)?$/, route => route.fulfill({ status: 200, contentType: 'application/json', body: '{"paused":false}' }));
  await page.route(/\/favicon\.ico(?:\?.*)?$/, route => route.fulfill({ status: 204, body: '' }));
  const browserErrors = [];
  page.on('pageerror', error => browserErrors.push(error.message));
  page.on('console', message => { if (message.type() === 'error') browserErrors.push(message.text()); });

  await page.goto(`http://127.0.0.1:${bridgePort}/viewer?viewer=desk-audio-browser-e2e&codec=h264`);
  await page.waitForFunction(() => window.__desk?.state === 'connected' && window.__desk.frames > 10, undefined, { timeout: 60000 });
  await page.waitForFunction(() => window.__desk?.audio?.track === true, undefined, { timeout: 15000 });
  await page.waitForFunction(() => (window.__desk?.audio?.stats?.packetsReceived ?? 0) > 10, undefined, { timeout: 15000 });
  await page.waitForTimeout(1000);

  // Sound toggle is off by default (browser autoplay safety), then unmute and verify audible energy.
  const beforeToggle = await page.evaluate(() => ({ muted: document.getElementById('a').muted, button: document.querySelector('[data-action="audio"]').textContent, pressed: document.querySelector('[data-action="audio"]').getAttribute('aria-pressed') }));
  assert.equal(beforeToggle.muted, true, 'audio must start muted');
  assert.equal(beforeToggle.pressed, 'false');
  await page.locator('#toolbar-toggle').click();
  await page.locator('[data-action="audio"]').click();
  await page.waitForTimeout(300);
  const afterToggle = await page.evaluate(() => ({ muted: document.getElementById('a').muted, button: document.querySelector('[data-action="audio"]').textContent, pressed: document.querySelector('[data-action="audio"]').getAttribute('aria-pressed') }));
  assert.equal(afterToggle.muted, false, 'sound button must unmute');
  assert.equal(afterToggle.pressed, 'true');

  // Measure decoded audio energy through WebAudio to prove real Opus decoding (not just packet counts).
  const rms = await page.evaluate(async () => {
    const audio = document.getElementById('a');
    const pc = window.__desk.pc;
    const audioTrack = audio.srcObject?.getAudioTracks?.()[0];
    if (!audioTrack) return { error: 'no audio track in audio element' };
    const ctx = new AudioContext();
    await ctx.resume();
    const source = ctx.createMediaStreamSource(new MediaStream([audioTrack]));
    const analyser = ctx.createAnalyser();
    analyser.fftSize = 2048;
    source.connect(analyser);
    await new Promise(r => setTimeout(r, 700));
    const buf = new Float32Array(analyser.fftSize);
    let max = 0, sum = 0;
    for (let i = 0; i < 20; i++) {
      analyser.getFloatTimeDomainData(buf);
      for (const v of buf) { sum += v * v; if (Math.abs(v) > max) max = Math.abs(v); }
      await new Promise(r => setTimeout(r, 25));
    }
    const result = { rms: Math.sqrt(sum / (buf.length * 20)), peak: max, srcObjectTracks: audio.srcObject.getTracks().map(t => t.kind) };
    ctx.close();
    return result;
  });
  assert.ok(!rms.error, rms.error);
  assert.ok(rms.peak > 0.01, `decoded audio peak too low: ${JSON.stringify(rms)}`);

  const audioStats = await page.evaluate(async () => {
    const report = await window.__desk.pc.getStats();
    const out = { inbound: [], audioTrack: window.__desk.audio };
    report.forEach(entry => { if (entry.type === 'inbound-rtp') out.inbound.push({ kind: entry.kind ?? entry.mediaType, packetsReceived: entry.packetsReceived, bytesReceived: entry.bytesReceived, framesDecoded: entry.framesDecoded, jitter: entry.jitter }); });
    return out;
  });
  const audioInbound = audioStats.inbound.find(x => x.kind === 'audio');
  assert.ok(audioInbound && audioInbound.packetsReceived > 10, `audio inbound-rtp packets: ${JSON.stringify(audioStats.inbound)}`);
  assert.ok(audioStats.audioTrack.state?.output === true, `audio state event should report output: ${JSON.stringify(audioStats.audioTrack)}`);

  // Input + clipboard + cursor over the same WebRTC session.
  await page.waitForFunction(() => window.__desk.pc.connectionState === 'connected' && document.querySelector('#control-toggle').getAttribute('aria-pressed') === 'true', undefined, { timeout: 15000 });
  await page.locator('video').click();
  await page.waitForTimeout(500);
  await page.keyboard.press('a');
  await page.evaluate(() => {
    const data = new DataTransfer();
    data.setData('text/plain', 'desk-audio-e2e-clipboard');
    document.querySelector('#stage').dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
  });
  for (let i = 0; i < 60 && clipboardText !== 'desk-audio-e2e-clipboard'; i++) await delay(100);
  assert.equal(clipboardText, 'desk-audio-e2e-clipboard', 'paste must reach engine clipboard');
  const cursorData = await page.locator('#cursor').getAttribute('src');
  assert.ok(cursorData?.startsWith('data:image/png'), 'cursor event must render');
  assert.ok(inputRecords.some(r => r.code === 4), 'A key must reach engine');
  assert.ok(inputRecords.some(r => r.code === 25), 'paste V must reach engine');
  assert.ok(ackCount >= 10, 'video ACKs must reach engine');
  assert.ok(audioQueryCount >= 1, 'engine must be dialed with audio=1');

  // Reconnect: a fresh peer connection must still receive audio and video.
  await page.evaluate(() => { window.initialPeer = window.__desk.pc; });
  if (await page.locator('#toolbar-actions').isHidden()) await page.locator('#toolbar-toggle').click();
  await page.locator('[data-action="connection"]').click();
  await page.locator('#reconnect-viewer').click();
  await page.waitForFunction(() => window.initialPeer.connectionState === 'closed' && window.__desk.pc !== window.initialPeer && window.__desk.frames > 10 && (window.__desk.audio?.stats?.packetsReceived ?? 0) > 5, undefined, { timeout: 60000 });
  await page.waitForTimeout(1500);
  const afterReconnect = await page.evaluate(async () => {
    const report = await window.__desk.pc.getStats();
    const out = { state: window.__desk.state, frames: window.__desk.frames, audio: window.__desk.audio };
    report.forEach(entry => { if (entry.type === 'inbound-rtp' && (entry.kind ?? entry.mediaType) === 'audio') out.audioPackets = entry.packetsReceived; });
    return out;
  });
  assert.equal(afterReconnect.state, 'connected');
  assert.ok(afterReconnect.audioPackets > 5, `audio after reconnect: ${JSON.stringify(afterReconnect)}`);
  assert.equal(afterReconnect.audio.track, true, 'audio track must survive reconnect');

  if (await page.locator('#toolbar-actions').isHidden()) await page.locator('#toolbar-toggle').click();
  await page.locator('[data-action="connection"]').click();
  await page.waitForTimeout(300);
  const audioPanel = await page.locator('#debug-audio').innerText();
  assert.match(audioPanel, /已协商/);
  await page.locator('[data-action="connection"]').click();
  await page.screenshot({ path: join(outDir, 'viewer-audio.png') });
  assert.deepEqual(browserErrors, [], `browser errors: ${browserErrors.join('; ')}`);

  evidence.result = {
    ok: true,
    videoUnits: encoded.length,
    opusPackets: opusPackets.length,
    streamAccepted,
    audioQueryCount,
    sentFrames, sentAudio, ackCount,
    inputRecords: inputRecords.length,
    beforeToggle, afterToggle, rms,
    audioStats,
    audioInbound,
    audioPanel,
    afterReconnect,
    browserErrors,
    bridgeLogTail: bridgeLog.split('\n').slice(-12),
  };
  writeFileSync(join(outDir, 'evidence.json'), JSON.stringify(evidence, null, 2) + '\n');
  console.log(JSON.stringify({ ok: true, rms, audioInbound, afterReconnect: { state: afterReconnect.state, frames: afterReconnect.frames, audioPackets: afterReconnect.audioPackets, track: afterReconnect.audio.track }, inputRecords: inputRecords.length, sentFrames, sentAudio, ackCount, audioQueryCount, audioPanel }, null, 2));
} finally {
  if (browser) await browser.close().catch(() => {});
  if (bridge && bridge.exitCode === null) { bridge.kill('SIGTERM'); await once(bridge, 'exit').catch(() => {}); }
  sockets.close();
  await new Promise(resolve => fakeEngine.close(resolve));
  rmSync(stateDir, { recursive: true, force: true });
}
