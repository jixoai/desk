#!/usr/bin/env node
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { readFileSync, writeFileSync } from 'node:fs';
import { setTimeout as delay } from 'node:timers/promises';
import { once } from 'node:events';
import { pathToFileURL } from 'node:url';

const [bridgeBinary, wsModule, streamFile, codec, container, rawWidth, rawHeight, playwrightModule, chrome, outputFile, traceFile, screenshotFile] = process.argv.slice(2);
assert.ok(screenshotFile, 'Pass desk-rtc binary, ws module, encoded stream, codec, container, dimensions, Playwright module, Chrome, JSON output, trace and screenshot paths');
assert.ok(['hevc', 'av1'].includes(codec), 'codec must be hevc or av1');
assert.ok(['annexb', 'ivf'].includes(container), 'container must be annexb or ivf');
const width = Number(rawWidth), height = Number(rawHeight);

const require = createRequire(import.meta.url);
const { WebSocketServer, WebSocket } = require(wsModule);
const streamBytes = readFileSync(streamFile);
const encoded = container === 'ivf' ? splitIvfFrames(streamBytes) : splitHevcAccessUnits(streamBytes);
assert.ok(encoded.length >= 20, `expected at least 20 ${codec.toUpperCase()} frames, got ${encoded.length}`);

function splitHevcAccessUnits(data) {
  const starts = [];
  for (let i = 0; i < data.length - 3;) {
    if (data[i] === 0 && data[i + 1] === 0 && data[i + 2] === 0 && data[i + 3] === 1) { starts.push([i, 4]); i += 4; }
    else if (data[i] === 0 && data[i + 1] === 0 && data[i + 2] === 1) { starts.push([i, 3]); i += 3; }
    else i++;
  }
  const units = [];
  let pending = [], current = [];
  for (let i = 0; i < starts.length; i++) {
    const [position, prefix] = starts[i];
    const end = starts[i + 1]?.[0] ?? data.length;
    const nal = Buffer.from(data.subarray(position + prefix, end));
    if (nal.length < 2) continue;
    const type = (nal[0] >> 1) & 0x3f;
    const bytes = Buffer.concat([Buffer.from([0, 0, 0, 1]), nal]);
    if (type === 35) {
      if (current.length) units.push(current);
      current = [...pending, bytes];
      pending = [];
    } else if (current.length) current.push(bytes);
    else pending.push(bytes);
  }
  if (current.length) units.push(current);
  return units.map(nals => {
    const vcl = nals.find(nal => { const type = (nal[4] >> 1) & 0x3f; return type <= 31; });
    const type = vcl ? (vcl[4] >> 1) & 0x3f : -1;
    return { data: Buffer.concat(nals), keyframe: type >= 16 && type <= 21, nalTypes: nals.map(nal => (nal[4] >> 1) & 0x3f) };
  });
}

function splitIvfFrames(data) {
  assert.equal(data.toString('ascii', 0, 4), 'DKIF', 'AV1 input must use the IVF container');
  assert.equal(data.readUInt16LE(12), width);
  assert.equal(data.readUInt16LE(14), height);
  const frames = [];
  let offset = 32;
  while (offset + 12 <= data.length) {
    const size = data.readUInt32LE(offset);
    offset += 12;
    if (offset + size > data.length) throw new Error('truncated IVF frame');
    frames.push({ data: Buffer.from(data.subarray(offset, offset + size)), keyframe: frames.length === 0 });
    offset += size;
  }
  return frames;
}

function freePort() {
  return new Promise((resolve, reject) => {
    const probe = createServer();
    probe.once('error', reject);
    probe.listen(0, '127.0.0.1', () => {
      const { port } = probe.address();
      probe.close(error => error ? reject(error) : resolve(port));
    });
  });
}

function nslVideoFrame(unit, sequence, captureUs) {
  const video = Buffer.alloc(12 + unit.data.length);
  video.writeUInt16BE(width, 0);
  video.writeUInt16BE(height, 2);
  video.writeBigUInt64BE(BigInt(captureUs), 4);
  unit.data.copy(video, 12);
  const message = Buffer.alloc(20 + video.length);
  message.write('NSL1', 0, 'ascii');
  message.writeUInt8(1, 4);
  message.writeUInt8(1, 5);
  message.writeUInt16BE(unit.keyframe ? 1 : 0, 6);
  message.writeUInt32BE(1, 8);
  message.writeUInt32BE(sequence, 12);
  message.writeUInt32BE(video.length, 16);
  video.copy(message, 20);
  return message;
}

const fakeEngine = createServer((request, response) => {
  const url = new URL(request.url ?? '/', 'http://localhost');
  if (url.pathname === '/capabilities') {
    response.writeHead(200, { 'content-type': 'application/json', 'cache-control': 'no-store' });
    response.end(JSON.stringify({ lanes: [{ codec, encoder: 'pre-encoded-test-stream', hardware: false, state: 'software_active', encoded: sentFrames, subscribers: 1 }] }));
  } else if (url.pathname === '/clipboard' && request.method === 'GET') {
    response.writeHead(200, { 'content-type': 'application/json', 'cache-control': 'no-store' });
    response.end(JSON.stringify({ text: clipboardText }));
  } else if (url.pathname === '/clipboard' && request.method === 'POST') {
    const chunks = [];
    request.on('data', chunk => chunks.push(Buffer.from(chunk)));
    request.on('end', () => {
      clipboardText = Buffer.concat(chunks).toString('utf8');
      response.writeHead(200, { 'content-length': '0' });
      response.end();
    });
  } else {
    response.writeHead(404, { 'content-length': '0' });
    response.end();
  }
});
const sockets = new WebSocketServer({ noServer: true, perMessageDeflate: false, maxPayload: 8 << 20,
  handleProtocols(protocols) { return protocols.has('nsl1') ? 'nsl1' : false; },
});
let sentFrames = 0;
let sequence = 0;
let streamAccepted = false;
let ownerStreamAccepted = false;
let ackCount = 0;
let cursorFramesSent = 0;
let clipboardText = '';
let clipboardNoticeSent = false;
const inputRecords = [];
let senderTimer = null;
let cursorTimer = null;
const startedAt = process.hrtime.bigint() / 1000n;
fakeEngine.on('upgrade', (request, socket, head) => {
  const url = new URL(request.url ?? '/', 'http://localhost');
  if (url.pathname !== '/stream' || url.searchParams.get('codec') !== codec) {
    socket.write('HTTP/1.1 400 Bad Request\r\nConnection: close\r\nContent-Length: 0\r\n\r\n');
    socket.destroy();
    return;
  }
  sockets.handleUpgrade(request, socket, head, ws => sockets.emit('connection', ws, request));
});
sockets.on('connection', (ws, request) => {
  streamAccepted = true;
  const url = new URL(request.url ?? '/', 'http://localhost');
  if (url.searchParams.get('take') === '1') ownerStreamAccepted = true;
  let index = 0;
  const sendFrame = () => {
    if (ws.readyState !== WebSocket.OPEN) return;
    const unit = encoded[index++ % encoded.length];
    ws.send(nslVideoFrame(unit, sequence++, Number(process.hrtime.bigint() / 1000n - startedAt)));
    sentFrames++;
  };
  ws.on('message', (raw, binary) => {
    if (!binary) return;
    const message = Buffer.from(raw);
    if (message.length < 20 || message.toString('ascii', 0, 4) !== 'NSL1') return;
    const type = message.readUInt8(5);
    if (type === 2) ackCount++;
    if (type === 3) {
      const record = message.subarray(20);
      if (record.length === 16) inputRecords.push({ type: record.readUInt8(0), code: record.readUInt16BE(2) });
    }
  });
  const sendCursor = () => {
    if (ws.readyState !== WebSocket.OPEN) return;
    const rgba = Buffer.from([255, 0, 0, 255]);
    const payload = Buffer.alloc(8 + rgba.length);
    payload.writeUInt16BE(1, 0); payload.writeUInt16BE(1, 2);
    payload.writeUInt16BE(0, 4); payload.writeUInt16BE(0, 6); rgba.copy(payload, 8);
    const message = Buffer.alloc(20 + payload.length);
    message.write('NSL1', 0, 'ascii'); message.writeUInt8(1, 4); message.writeUInt8(6, 5);
    message.writeUInt32BE(1, 8); message.writeUInt32BE(cursorFramesSent++, 12); message.writeUInt32BE(payload.length, 16);
    payload.copy(message, 20); ws.send(message);
    if (clipboardText && !clipboardNoticeSent) {
      const notice = Buffer.alloc(20);
      notice.write('NSL1', 0, 'ascii'); notice.writeUInt8(1, 4); notice.writeUInt8(7, 5);
      notice.writeUInt32BE(1, 8); notice.writeUInt32BE(cursorFramesSent, 12); notice.writeUInt32BE(0, 16);
      ws.send(notice);
      clipboardNoticeSent = true;
    }
  };
  sendFrame();
  senderTimer = setInterval(sendFrame, Math.round(1000 / 15));
  cursorTimer = setInterval(sendCursor, 1000);
  ws.on('close', () => {
    if (senderTimer) clearInterval(senderTimer);
    if (cursorTimer) clearInterval(cursorTimer);
    senderTimer = cursorTimer = null;
  });
});

let browser, bridge;
try {
  fakeEngine.listen(0, '127.0.0.1');
  await once(fakeEngine, 'listening');
  const enginePort = fakeEngine.address().port;
  const bridgePort = await freePort();
  bridge = spawn(bridgeBinary, ['--engine-port', String(enginePort), '--listen', '127.0.0.1:' + bridgePort, '--platform', 'darwin', '--debug'], { stdio: ['pipe', 'ignore', 'pipe'], env: { ...process.env, DESK_RTC_ALLOW_SOFTWARE_CODECS: '1' } });
  let bridgeLog = '';
  bridge.stderr.on('data', chunk => { bridgeLog += chunk.toString(); });
  let healthy = false;
  for (let i = 0; i < 100; i++) {
    try { if ((await fetch(`http://127.0.0.1:${bridgePort}/healthz`)).ok) { healthy = true; break; } } catch { /* wait for listener */ }
    if (bridge.exitCode !== null) throw new Error('desk-rtc exited early\n' + bridgeLog);
    await delay(100);
  }
  assert.ok(healthy, 'desk-rtc health endpoint did not become ready');

  const { chromium } = await import(pathToFileURL(playwrightModule));
  browser = await chromium.launch({ executablePath: chrome, headless: false, args: ['--no-sandbox', '--disable-features=WebRtcHideLocalIpsWithMdns'] });
  const page = await browser.newPage({ viewport: { width: 1280, height: 720 } });
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'], { origin: `http://127.0.0.1:${bridgePort}` });
  // The direct bridge viewer normally queries desk-agent pause state through the relay.
  // This isolated codec test has no agent or relay, so supply the active-state response.
  await page.route(/\/__desk\/state(?:\?.*)?$/, route => route.fulfill({ status: 200, contentType: 'application/json', body: '{"paused":false}' }));
  await page.route(/\/favicon\.ico(?:\?.*)?$/, route => route.fulfill({ status: 204, body: '' }));
  const browserErrors = [];
  page.on('pageerror', error => browserErrors.push(error.message));
  page.on('console', message => { if (message.type() === 'error') browserErrors.push(message.text()); });
  await page.goto(`http://127.0.0.1:${bridgePort}/viewer?viewer=desk-${codec}-browser-regression&codec=${codec}`);
  await page.waitForFunction(() => window.__desk?.state === 'connected' && window.__desk.frames > 10, undefined, { timeout: 60000 });
  await page.waitForTimeout(4000);
  const video = await page.evaluate(() => ({
    state: window.__desk?.state,
    requestedCodec: window.__desk?.requestedCodec,
    negotiatedCodec: window.__desk?.negotiatedCodec,
    frames: window.__desk?.frames,
    width: document.querySelector('video')?.videoWidth,
    height: document.querySelector('video')?.videoHeight,
    samples: window.__desk?.trace?.length ?? null,
  }));
  assert.equal(video.requestedCodec, codec);
  assert.equal(video.negotiatedCodec, codec);
  const sessions = await (await fetch(`http://127.0.0.1:${bridgePort}/sessions`)).json();
  assert.ok(sessions.sessions[0]?.id, 'bridge must publish the connected RTC session');
  const sessionId = sessions.sessions[0].id;
  let previous = {
    time: Date.now(),
    frames: video.frames,
    stats: await (await fetch(`http://127.0.0.1:${bridgePort}/sessions/${encodeURIComponent(sessionId)}/stats`)).json(),
  };
  const traceSamples = [];
  for (let i = 0; i < 6; i++) {
    await delay(1000);
    const [browserSample, stats] = await Promise.all([
      page.evaluate(async () => {
        const report = await window.__desk.pc.getStats();
        let pair = null;
        report.forEach(entry => {
          if (entry.type === 'transport' && entry.selectedCandidatePairId) pair = report.get(entry.selectedCandidatePairId);
          else if (entry.type === 'candidate-pair' && entry.selected && !pair) pair = entry;
        });
        const local = pair && report.get(pair.localCandidateId), remote = pair && report.get(pair.remoteCandidateId);
        return { state: window.__desk.state, frames: window.__desk.frames,
          width: document.querySelector('video').videoWidth, height: document.querySelector('video').videoHeight,
          rttMs: Number.isFinite(pair?.currentRoundTripTime) ? pair.currentRoundTripTime * 1000 : null,
          local: local?.candidateType ?? null, remote: remote?.candidateType ?? null };
      }),
      (await fetch(`http://127.0.0.1:${bridgePort}/sessions/${encodeURIComponent(sessionId)}/stats`)).json(),
    ]);
    const time = Date.now(), intervalMs = time - previous.time;
    const frameDelta = Math.max(0, browserSample.frames - previous.frames);
    const hostDelta = Math.max(0, stats.hostFramesReceived - previous.stats.hostFramesReceived);
    const bridgeDelta = Math.max(0, stats.bridgeFramesSent - previous.stats.bridgeFramesSent);
    traceSamples.push({ kind: 'sample', wall: new Date(time).toISOString(), intervalMs,
      transportState: browserSample.state === 'connected' && browserSample.frames > 0 ? 'rtc-live' : 'rtc-connecting',
      videoState: frameDelta ? 'flowing' : 'stalled', peerConnection: browserSample.state,
      fps: frameDelta * 1000 / intervalMs, hostFps: hostDelta * 1000 / intervalMs,
      bridgeFps: bridgeDelta * 1000 / intervalMs, codec: stats.codec,
      captureMs: null, encodeMs: null, networkMs: null, latencyMs: null,
      rttMs: browserSample.rttMs, jitterMs: null, jitterBufferMs: null, decodeMs: null,
      width: browserSample.width, height: browserSample.height, local: browserSample.local, remote: browserSample.remote,
      stale: frameDelta === 0 });
    previous = { time, frames: browserSample.frames, stats };
  }
  const percentile = (values, fraction) => {
    const sorted = values.filter(Number.isFinite).sort((a, b) => a - b);
    return sorted.length ? sorted[Math.min(sorted.length - 1, Math.ceil(sorted.length * fraction) - 1)] : null;
  };
  const pairs = [...new Set(traceSamples.map(row => row.local && row.remote ? row.local + '->' + row.remote : null).filter(Boolean))];
  const trace = [{ kind: 'meta', summary: {
    pairs, sampleCount: traceSamples.length,
    liveSamples: traceSamples.filter(row => row.transportState === 'rtc-live').length,
    stalledSamples: traceSamples.filter(row => row.videoState === 'stalled').length,
    resolutions: [...new Set(traceSamples.filter(row => row.width && row.height).map(row => `${row.width}x${row.height}`))],
    fps: { count: traceSamples.length, p50: percentile(traceSamples.map(row => row.fps), .5), p95: percentile(traceSamples.map(row => row.fps), .95) },
    hostFps: { count: traceSamples.length, p50: percentile(traceSamples.map(row => row.hostFps), .5), p95: percentile(traceSamples.map(row => row.hostFps), .95) },
    rttMs: { count: traceSamples.filter(row => row.rttMs !== null).length, p50: percentile(traceSamples.map(row => row.rttMs), .5), p95: percentile(traceSamples.map(row => row.rttMs), .95) },
  } }, ...traceSamples];
  writeFileSync(traceFile, trace.map(row => JSON.stringify(row)).join('\n') + '\n');
  await page.locator('video').click();
  await page.keyboard.press('a');
  await page.evaluate(() => {
    const data = new DataTransfer();
    data.setData('text/plain', 'desk-codec-clipboard-regression');
    document.querySelector('#stage').dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
  });
  for (let i = 0; i < 50 && clipboardText !== 'desk-codec-clipboard-regression'; i++) await delay(100);
  assert.equal(clipboardText, 'desk-codec-clipboard-regression', 'paste must reach the synthetic engine clipboard endpoint');
  for (let i = 0; i < 50; i++) {
    const remote = await page.evaluate(() => navigator.clipboard.readText().catch(() => ''));
    if (remote === 'desk-codec-clipboard-regression') break;
    await delay(100);
  }
  const remoteClipboard = await page.evaluate(() => navigator.clipboard.readText().catch(() => ''));
  const cursorDataUrl = await page.locator('#cursor').getAttribute('src');
  assert.equal(remoteClipboard, 'desk-codec-clipboard-regression', 'engine clipboard notification must reach the browser clipboard channel');
  assert.ok(cursorDataUrl?.startsWith('data:image/png'), 'cursor event must reach and render in the browser');
  assert.ok(ackCount >= 20, `expected video ACKs, received ${ackCount}`);
  assert.ok(inputRecords.some(record => record.code === 4) && inputRecords.some(record => record.code === 25), 'keyboard and paste input records must reach the engine stream');
  await page.locator('#toolbar-toggle').click();
  await page.locator('[data-action="connection"]').click();
  await page.waitForFunction(() => window.__desk.trace.some(sample => sample.bridgeMbps > 0));
  const bitratePanel = await page.locator('#debug-bitrate').innerText();
  assert.match(bitratePanel, /\/ \d+\.\d+ \/ \d+\.\d+ Mbps$/);
  await page.evaluate(() => { window.initialPeer = window.__desk.pc; });
  await page.locator('#reconnect-viewer').click();
  await page.waitForFunction(() => window.initialPeer.connectionState === 'closed' &&
    window.__desk.pc !== window.initialPeer && window.__desk.state === 'connected' && window.__desk.frames > 10);
  const reconnectedSessions = await (await fetch(`http://127.0.0.1:${bridgePort}/sessions`)).json();
  assert.equal(reconnectedSessions.sessions.length, 1, 'manual reconnect must not leave a second session');
  assert.notEqual(reconnectedSessions.sessions[0].id, sessionId);
  await page.screenshot({ path: screenshotFile });
  const sampleResponse = previous.stats;
  const result = {
    test: `${codec.toUpperCase()} ${container} frames over NSL1 through desk-rtc and Chrome WebRTC`,
    browser: await page.evaluate(() => navigator.userAgent),
    codecAdvertisedByEngine: codec,
    codecLane: { hardware: false, state: 'software_active' },
    softwareCodecsEnabledInTestBridge: true,
    codecReportedByBridge: sessions.sessions[0]?.codec ?? null,
    streamAccepted,
    encodedAccessUnits: encoded.length,
    engineFramesSent: sentFrames,
    video,
    traceSamples: traceSamples.length,
    traceSummary: trace[0].summary,
    traceFile,
    interactionRegression: { inputRecords: inputRecords.length, keyA: inputRecords.some(record => record.code === 4), pasteKeyV: inputRecords.some(record => record.code === 25), ackCount,
      clipboardSet: clipboardText, clipboardReceivedByBrowser: remoteClipboard, cursorDataUrlRendered: true },
    bridgeStats: sampleResponse,
    diagnosticsRegression: { bitratePanel, manualReconnectClosedPreviousPeer: true },
    browserErrors,
    bridgeLog,
    caveat: `Uses a synthetic pre-encoded ${codec.toUpperCase()} stream, a fake software-lane engine capability response and DESK_RTC_ALLOW_SOFTWARE_CODECS=1 in the test bridge. It validates desk bridge packetization, browser decode and control/data channels. It does not validate screen-relay hardware encoding or the production relay tunnel.`,
  };
  assert.equal(result.codecReportedByBridge, codec, `bridge session must negotiate ${codec.toUpperCase()}`);
  assert.equal(result.video.state, 'connected');
  assert.ok(result.video.frames > 10 && result.video.width === width && result.video.height === height, `Chrome must decode and display the synthetic ${codec.toUpperCase()} stream`);
  assert.ok(streamAccepted && sentFrames >= 20);
  writeFileSync(outputFile, JSON.stringify(result, null, 2) + '\n');
  console.log(JSON.stringify(result, null, 2));
} finally {
  if (browser) await browser.close().catch(() => {});
  if (bridge && bridge.exitCode === null) { bridge.kill('SIGTERM'); await Promise.race([once(bridge, 'exit'), delay(3000)]); }
  if (senderTimer) clearInterval(senderTimer);
  sockets.close();
  fakeEngine.close();
}
