#!/usr/bin/env node
import assert from 'node:assert/strict';
import { readFileSync, writeFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

const [origin, deviceId, cookieFile, playwrightModule, chrome, resultFile, traceFile, screenshotFile] = process.argv.slice(2);
assert.ok(screenshotFile, 'Pass Relay origin, device ID, admin cookie file, Playwright module, Chrome, result JSON, trace JSONL and screenshot paths');
const base = new URL(origin);
assert.equal(base.hostname, '127.0.0.1', 'Use the isolated loopback Relay');
const cookie = readFileSync(cookieFile, 'utf8').trim();
const { chromium } = await import(pathToFileURL(playwrightModule));
async function api(path, method = 'GET', body) {
  const response = await fetch(new URL('/api/' + path, base), {
    method, headers: { cookie, 'content-type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(10000),
  });
  assert.ok(response.ok, `${path} returned HTTP ${response.status}`);
  return response.json();
}
const device = (await api('devices')).devices.find(item => item.id === deviceId);
assert.ok(device?.online, 'device must be online after switching Relay package');
const browser = await chromium.launch({ executablePath: chrome, headless: false, args: ['--no-sandbox', '--disable-features=WebRtcHideLocalIpsWithMdns'] });
try {
  const page = await browser.newPage({ viewport: { width: 1280, height: 720 } });
  const errors = [], httpErrors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('console', message => {
    if (message.type() === 'error' && !message.location().url.endsWith('/favicon.ico')) errors.push({ message: message.text(), location: message.location() });
  });
  page.on('response', response => { if (response.status() >= 400) httpErrors.push({ status: response.status(), url: response.url() }); });
  const opened = await api(`devices/${encodeURIComponent(deviceId)}/open`, 'POST', {});
  const viewerHost = opened.viewerHost;
  assert.equal(new URL(viewerHost).hostname, `${device.slug}.localhost`);
  assert.equal(new URL(viewerHost).port, base.port);
  await page.goto(opened.url);
  await page.waitForFunction(() => window.__desk?.state === 'connected' && window.__desk.frames > 30, undefined, { timeout: 90000 });
  await page.waitForTimeout(12000);
  const download = page.waitForEvent('download');
  await page.locator('#trace').evaluate(button => button.click());
  await (await download).saveAs(traceFile);
  const [meta, ...samples] = readFileSync(traceFile, 'utf8').trim().split(String.fromCharCode(10)).map(JSON.parse);
  const video = await page.evaluate(() => ({ state: window.__desk.state, frames: window.__desk.frames,
    width: document.querySelector('video').videoWidth, height: document.querySelector('video').videoHeight }));
  assert.ok(meta.summary.pairs.length > 0);
  assert.ok(samples.length >= 8 && samples.slice(-8).every(row => row.transportState === 'rtc-live' && row.peerConnection === 'connected' && row.fps > 0));
  assert.equal(video.state, 'connected');
  assert.ok(video.frames > 30);
  assert.deepEqual(errors, [], 'viewer must not produce page or console errors');
  await page.screenshot({ path: screenshotFile });
  const result = { packageTarball: '/tmp/desk-relay-domain-fix/package-with-matching-bridges/fde2e-desk-0.1.1.tgz',
    relayHostnameOverride: false, viewerHost, viewerUrl: new URL(opened.url).origin,
    browser: await page.evaluate(() => navigator.userAgent), video, traceSamples: samples.length,
    liveSamples: meta.summary.liveSamples, trailingEightLive: true, pairs: meta.summary.pairs,
    resolution: meta.summary.resolutions, browserErrors: errors, httpErrors, traceFile, screenshotFile,
    caveat: 'This is a local loopback Relay and host-to-host ICE path. It validates package default hostname and real video routing after ticket authorization. It does not prove public NAT traversal.' };
  writeFileSync(resultFile, JSON.stringify(result, null, 2) + '\n');
  console.log(JSON.stringify(result, null, 2));
} finally { await browser.close(); }
