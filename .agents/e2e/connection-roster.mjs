import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';
import { setTimeout as delay } from 'node:timers/promises';

const [origin, deviceId, cookieFile, playwrightModule, chrome, traceFile] = process.argv.slice(2);
assert.ok(traceFile, 'Pass relay origin, test device ID, session cookie file, Playwright module, Chrome binary, and trace path');
const base = new URL(origin);
assert.equal(base.hostname, '127.0.0.1', 'Use an isolated loopback relay');
const cookie = readFileSync(cookieFile, 'utf8').trim();
const { chromium } = await import(pathToFileURL(playwrightModule));
async function api(path, body) {
  const response = await fetch(new URL('/api/' + path, base), {
    method: body ? 'POST' : 'GET', headers: { cookie, 'content-type': 'application/json' },
    body: JSON.stringify(body), signal: AbortSignal.timeout(12000),
  });
  assert.ok(response.ok, path + ' returned HTTP ' + response.status);
  return response.json();
}
const path = 'devices/' + encodeURIComponent(deviceId);
const device = async () => (await api('devices')).devices.find(item => item.id === deviceId);
const initial = await device();
assert.ok(initial?.online && !initial.paused && initial.connections.length === 0, 'Use an idle, online test device');
const command = action => api(path + '/connections/command', { action });
const live = page => page.waitForFunction(() => window.__desk?.state === 'connected' && window.__desk.frames > 20, undefined, { timeout: 40000 });
const browser = await chromium.launch({ executablePath: chrome, headless: false, args: ['--disable-features=WebRtcHideLocalIpsWithMdns'] });
let paused = false;
try {
  const pages = [];
  for (let i = 0; i < 2; i++) {
    const { url } = await api(path + '/open', {});
    const target = new URL(url);
    assert.ok(target.hostname.endsWith('.localhost') && target.port === base.port);
    const page = await browser.newPage();
    await page.goto(target.href);
    await live(page);
    pages.push(page);
  }
  let rows;
  for (let i = 0; i < 20; i++) {
    rows = (await device()).connections;
    if (rows.length === 2) break;
    await delay(300);
  }
  assert.equal(rows.length, 2);
  assert.equal(new Set(rows.map(row => row.id)).size, 2);
  assert.ok(rows.every(row => row.transports.includes('rtc')));
  const page = pages[1];
  await delay(3500);
  assert.equal(await page.locator('#hud').evaluate(element => getComputedStyle(element).opacity), '0');
  await page.mouse.move(80, 80);
  await page.waitForFunction(() => getComputedStyle(document.querySelector('#hud')).opacity === '1', undefined, { timeout: 3000 });
  await page.locator('#hud').evaluate(element => element.style.pointerEvents = 'none');
  await delay(12000);
  const download = page.waitForEvent('download');
  await page.locator('#trace').evaluate(button => button.click());
  await (await download).saveAs(traceFile);
  const [meta, ...samples] = readFileSync(traceFile, 'utf8').trim().split(String.fromCharCode(10)).map(JSON.parse);
  assert.ok(meta.summary.pairs.length > 0);
  assert.ok(samples.some(row => row.transportState === 'rtc-live' && row.peerConnection === 'connected' && row.fps > 0));
  paused = true;
  const dashboard = await browser.newPage({ viewport: { width: 390, height: 844 } });
  const split = cookie.indexOf('=');
  await dashboard.context().addCookies([{ name: cookie.slice(0, split), value: cookie.slice(split + 1), url: base.href }]);
  await dashboard.goto(base.href);
  await dashboard.getByRole('article').filter({ hasText: initial.name }).getByRole('button', { name: /2 路连接/ }).click();
  const drawer = dashboard.getByRole('dialog');
  assert.equal(await drawer.getByRole('listitem').count(), 2);
  assert.ok(await drawer.evaluate(el => el.scrollWidth <= el.clientWidth));
  const clickCommand = async (name, expected) => {
    const done = dashboard.waitForResponse(r => r.url().endsWith('/connections/command'));
    await drawer.getByRole('button', { name }).click();
    const response = await done;
    assert.equal(response.status(), 200);
    assert.equal((await response.json()).paused, expected);
  };
  await clickCommand('暂停自动重连', true);
  await page.getByRole('button', { name: '强制重连' }).waitFor({ timeout: 12000 });
  await clickCommand('恢复自动重连', false);
  await live(page);
  const resumedAutomatically = await page.evaluate(() => ({ state: window.__desk.state, frames: window.__desk.frames }));
  assert.equal(resumedAutomatically.state, 'connected', 'an open viewer must reconnect automatically after resume');
  assert.ok(resumedAutomatically.frames > 20, 'the resumed peer must receive video frames');

  await clickCommand('暂停自动重连', true);
  const retry = page.getByRole('button', { name: '强制重连' });
  await retry.waitFor({ timeout: 12000 });
  await delay(2500);
  assert.ok(await retry.isVisible());
  await retry.click();
  await live(page);
  await clickCommand('恢复自动重连', false);
  assert.equal((await device()).paused, false);
  paused = false;
  console.log(JSON.stringify({ viewers: rows.length, codec: rows.map(row => row.codec), pairs: meta.summary.pairs,
    resumeAutomaticallyReconnected: true, forcedReconnect: true }));
} finally {
  if (paused) await command('resume').catch(() => {});
  await browser.close();
}
