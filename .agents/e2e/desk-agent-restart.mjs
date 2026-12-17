#!/usr/bin/env node
import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { promisify } from 'node:util';
import { pathToFileURL } from 'node:url';

const [origin, deviceId, cookieFile, playwrightModule, chrome, deskCli, enginePort, tokenFile, agentLog, traceFile] = process.argv.slice(2);
assert.ok(traceFile, 'Pass relay origin, device ID, cookie file, Playwright module, Chrome, desk CLI, engine port, token file, agent log, and trace path');
const base = new URL(origin);
assert.equal(base.hostname, '127.0.0.1', 'Use an isolated loopback relay');
const cookie = readFileSync(cookieFile, 'utf8').trim();
const stateDir = process.env.XDG_STATE_HOME;
assert.ok(stateDir, 'Set isolated XDG_STATE_HOME');
const pidFile = `${stateDir}/fde2e-desk/agent.pid`;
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

function bridgeProcesses(output) {
  return output.split(/\r?\n/).flatMap(line => {
    const match = line.trim().match(/^(\d+)\s+(\d+)\s+(.*)$/);
    if (!match || !match[3].includes('desk-rtc') || !new RegExp(`(?:^|\\s)--engine-port\\s+${enginePort}(?:\\s|$)`).test(match[3])) return [];
    return [{ pid: Number(match[1]), ppid: Number(match[2]), args: match[3] }];
  });
}

const processList = (await run('ps', ['-axo', 'pid=,ppid=,args='])).stdout;
const oldAgentPid = Number(readFileSync(pidFile, 'utf8').trim());
const oldBridges = bridgeProcesses(processList);
assert.equal(oldBridges.length, 1, 'exactly one bridge must run before restarting the agent');
const oldBridgePid = oldBridges[0].pid;
const oldBridgePort = Number(readFileSync(agentLog, 'utf8').match(/WebRTC 桥就绪: 127\.0\.0\.1:(\d+)/g)?.at(-1)?.match(/:(\d+)$/)?.[1]);
assert.ok(oldBridgePort);

const browser = await chromium.launch({ executablePath: chrome, headless: false, args: ['--no-sandbox', '--disable-features=WebRtcHideLocalIpsWithMdns'] });
try {
  const page = await browser.newPage();
  await page.goto((await api('devices/' + encodeURIComponent(deviceId) + '/open', 'POST', {})).url);
  await page.waitForFunction(() => window.__desk?.state === 'connected' && window.__desk.frames > 20, undefined, { timeout: 90000 });
  const before = await page.evaluate(() => ({ frames: window.__desk.frames, size: [document.querySelector('video').videoWidth, document.querySelector('video').videoHeight] }));
  const oldPeer = await page.evaluateHandle(() => window.__desk.pc);
  const oldToken = readFileSync(tokenFile, 'utf8');
  const startedAt = Date.now();

  await run(deskCli, ['down'], { timeout: 45000 });
  await run(deskCli, ['up', '-d', '--port', String(enginePort)], { timeout: 30000 });

  let online = false;
  let newAgentPid = 0;
  let bridges = [];
  for (let attempt = 0; attempt < 180; attempt++) {
    try { online = (await api('devices')).devices.find(item => item.id === deviceId)?.online === true; } catch { online = false; }
    try { newAgentPid = Number(readFileSync(pidFile, 'utf8').trim()); } catch { newAgentPid = 0; }
    const output = (await run('ps', ['-axo', 'pid=,ppid=,args='])).stdout;
    bridges = output.split(/\r?\n/).flatMap(line => {
      const match = line.trim().match(/^(\d+)\s+(\d+)\s+(.*)$/);
      if (!match || !match[3].includes('desk-rtc') || !new RegExp(`(?:^|\\s)--engine-port\\s+${enginePort}(?:\\s|$)`).test(match[3])) return [];
      const port = Number(match[3].match(/--listen\s+127\.0\.0\.1:(\d+)/)?.[1]);
      return [{ pid: Number(match[1]), ppid: Number(match[2]), port }];
    });
    if (online && newAgentPid && newAgentPid !== oldAgentPid && bridges.length === 1 && bridges[0].ppid === newAgentPid) break;
    await new Promise(resolve => setTimeout(resolve, 1000));
  }
  assert.ok(online, 'device must return online through the restarted agent');
  assert.ok(newAgentPid && newAgentPid !== oldAgentPid, 'agent PID must change');
  assert.equal(bridges.length, 1, 'exactly one bridge must run after restart');
  assert.equal(bridges[0].ppid, newAgentPid, 'bridge must be owned by the new agent');
  await page.waitForFunction(old => window.__desk?.pc && window.__desk.pc !== old &&
    window.__desk.state === 'connected' && window.__desk.frames > 20, oldPeer, { timeout: 120000 });
  const reconnectMs = Date.now() - startedAt;
  const after = await page.evaluate(() => ({ frames: window.__desk.frames, size: [document.querySelector('video').videoWidth, document.querySelector('video').videoHeight] }));
  assert.notEqual(readFileSync(tokenFile, 'utf8'), oldToken, 'engine token must rotate on agent restart');
  await page.waitForTimeout(12000);
  const stable = await page.evaluate(() => ({ state: window.__desk.state, frames: window.__desk.frames,
    size: [document.querySelector('video').videoWidth, document.querySelector('video').videoHeight] }));
  assert.equal(stable.state, 'connected', 'new peer must remain connected after recovery');
  assert.ok(stable.frames >= after.frames + 20, 'new peer must keep decoding frames after recovery');
  await oldPeer.dispose();

  const download = page.waitForEvent('download');
  await page.locator('#trace').evaluate(button => button.click());
  await (await download).saveAs(traceFile);
  const [meta, ...samples] = readFileSync(traceFile, 'utf8').trim().split(String.fromCharCode(10)).map(JSON.parse);
  assert.ok(meta.summary.pairs.length > 0);
  assert.ok(samples.some(row => row.transportState === 'rtc-live' && row.peerConnection === 'connected' && row.fps > 0));
  assert.ok(samples.slice(-8).every(row => row.transportState === 'rtc-live' && row.peerConnection === 'connected' && row.fps > 0),
    'the trailing trace window must prove sustained frames after recovery');
  console.log(JSON.stringify({
    before, after, stable, oldAgentPid, newAgentPid, oldBridgePid, newBridgePid: bridges[0].pid,
    oldBridgePort, newBridgePort: bridges[0].port, bridgeCountAfter: bridges.length,
    tokenRotated: true, reconnectMs,
    pairs: meta.summary.pairs, liveSamples: meta.summary.liveSamples, traceSamples: samples.length,
  }));
} finally { await browser.close(); }
