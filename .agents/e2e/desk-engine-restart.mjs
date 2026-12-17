#!/usr/bin/env node
import assert from 'node:assert/strict';
import { readFileSync, writeFileSync } from 'node:fs';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { pathToFileURL } from 'node:url';

const [origin, deviceId, cookieFile, playwrightModule, chrome, enginePort, sessionFile, tokenFile, agentLog, traceFile] = process.argv.slice(2);
assert.ok(traceFile, 'Pass isolated relay, device ID, cookie file, Playwright module, Chrome binary, engine port, supervisor session/token paths, agent log and trace path');
const base = new URL(origin);
assert.equal(base.hostname, '127.0.0.1', 'Use an isolated loopback relay');
const cookie = readFileSync(cookieFile, 'utf8').trim();
const { chromium } = await import(pathToFileURL(playwrightModule));
const run = promisify(execFile);
async function api(path, method = 'GET', body) {
  const response = await fetch(new URL('/api/' + path, base), {
    method, headers: { cookie, 'content-type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(12000),
  });
  assert.ok(response.ok, path + ' returned HTTP ' + response.status);
  return response.json();
}
const path = 'devices/' + encodeURIComponent(deviceId);
const device = async () => (await api('devices')).devices.find(item => item.id === deviceId);
const bridgePortFromLog = () => {
  const ports = [...readFileSync(agentLog, 'utf8').matchAll(/WebRTC 桥就绪: 127\.0\.0\.1:(\d+)/g)];
  return Number(ports.at(-1)?.[1]);
};
const browser = await chromium.launch({ executablePath: chrome, headless: false, args: ['--no-sandbox', '--disable-features=WebRtcHideLocalIpsWithMdns'] });
try {
  const page = await browser.newPage();
  await page.goto((await api(path + '/open', 'POST', {})).url);
  console.log('viewerOpened');
  const waitForLive = (minimum) => page.waitForFunction(n => window.__desk?.state === 'connected' && window.__desk.frames > n, minimum, { timeout: 160000 });
  await waitForLive(0);
  console.log('viewerReceivingFrames');
  const bridgePort = bridgePortFromLog();
  assert.ok(bridgePort);
  const before = await page.evaluate(() => ({ frames: window.__desk.frames, size: [document.querySelector('video').videoWidth, document.querySelector('video').videoHeight] }));
  assert.deepEqual(before.size, [3840, 2160]);
  const oldToken = readFileSync(tokenFile, 'utf8');
  const startedAt = Date.now();

  // Preserve the browser and bridge while recreating the reported supervisor startup timeout.
  await run(process.env.SCREEN_RELAY_BIN, ['down']);
  console.log('engineStopped');
  await run(process.env.SCREEN_RELAY_BIN, ['up', '-d', '--port', enginePort], { timeout: 90000 })
    .catch(error => console.log('externalStartupTimeout', /engine not ready after 30s/.test(error.stderr || '')));
  console.log('engineStartCommandReturned');

  let sawRecoveryDeadline = false;
  let maximumFrames = before.frames;
  for (let attempt = 0; attempt < 160; attempt++) {
    const status = JSON.parse(readFileSync(sessionFile, 'utf8'));
    const frames = await page.evaluate(() => window.__desk.frames);
    maximumFrames = Math.max(maximumFrames, frames);
    if (status.state === 'failed') sawRecoveryDeadline = true;
    if (status.state === 'ready' && await page.evaluate(() => window.__desk.state) === 'connected' && frames > before.frames + 20) break;
    await new Promise(resolve => setTimeout(resolve, 1000));
  }

  const finalStatus = JSON.parse(readFileSync(sessionFile, 'utf8'));
  const finalFrames = await page.evaluate(() => window.__desk.frames);
  const finalToken = readFileSync(tokenFile, 'utf8');
  assert.equal(finalStatus.state, 'ready', 'engine supervisor must return to ready');
  assert.equal(await page.evaluate(() => window.__desk.state), 'connected', 'viewer peer must remain connected');
  assert.ok(finalFrames > before.frames + 20, 'viewer must continue receiving frames after recovery');
  assert.notEqual(finalToken, oldToken, 'engine restart should rotate token');
  assert.equal(bridgePortFromLog(), bridgePort, 'bridge listener port must stay stable');

  const download = page.waitForEvent('download');
  await page.locator('#trace').evaluate(button => button.click());
  await (await download).saveAs(traceFile);
  const [meta, ...samples] = readFileSync(traceFile, 'utf8').trim().split(String.fromCharCode(10)).map(JSON.parse);
  assert.ok(meta.summary.pairs.length > 0, 'viewer trace must include an ICE candidate pair');
  assert.ok(samples.some(row => row.transportState === 'rtc-live' && row.peerConnection === 'connected' && row.fps > 0),
    'viewer trace must contain a live connected RTC sample');
  console.log(JSON.stringify({
    before, framesAfter: finalFrames, maximumFramesDuringAttempt: maximumFrames,
    elapsedMs: Date.now() - startedAt, sawRecoveryDeadline,
    outcome: sawRecoveryDeadline ? 'recovered-after-readiness-failure' : 'restarted-without-readiness-failure',
    tokenRotated: true, bridgePort,
    liveSamples: meta.summary.liveSamples, stalledSamples: meta.summary.stalledSamples, pairs: meta.summary.pairs,
    finalOnline: (await device())?.online === true,
  }));
} finally { await browser.close(); }
