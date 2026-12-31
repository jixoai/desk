import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { readFile, writeFile } from 'node:fs/promises';
import { chromium } from 'playwright-core';

const [viewerLinkPath, artifactPrefix] = process.argv.slice(2);
const packageSha256 = process.env.DESK_PACKAGE_TARBALL
  ? createHash('sha256').update(readFileSync(process.env.DESK_PACKAGE_TARBALL)).digest('hex')
  : null;
assert.ok(viewerLinkPath && artifactPrefix && process.env.CHROME_BIN,
  'CHROME_BIN=<chrome> node desk-public-rtc.mjs <viewer-link-file> <artifact-prefix>');
const viewerLink = (await readFile(viewerLinkPath, 'utf8')).trim();
async function bounded(pending, timeoutMs) {
  let timer;
  try {
    return await Promise.race([pending, new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error('browser operation timed out')), timeoutMs);
    })]);
  } finally { clearTimeout(timer); }
}
const browser = await chromium.launch({
  executablePath: process.env.CHROME_BIN,
  headless: false,
  args: ['--no-sandbox', '--disable-features=WebRtcHideLocalIpsWithMdns'],
});
let result;

try {
  const page = await browser.newPage({ acceptDownloads: true });
  const pageErrors = [];
  const failedRequests = [];
  page.on('pageerror', error => pageErrors.push(error.message));
  page.on('requestfailed', request => failedRequests.push({
    path: new URL(request.url()).pathname,
    error: request.failure()?.errorText,
  }));
  const startedAt = new Date().toISOString();
  await page.goto(viewerLink, { timeout: 30000 });
  const authRedirectPath = new URL(page.url()).pathname;
  if (authRedirectPath === '/') await page.goto(new URL('/__rtc/viewer', page.url()).href);

  const snapshots = [];
  let samplingError;
  const sampleDeadline = Date.now() + 35000;
  for (let attempt = 0; attempt < 35 && Date.now() < sampleDeadline; attempt++) {
    try { snapshots.push(await bounded(page.evaluate(async () => {
      const peer = window.__desk?.pc;
      const video = document.querySelector('video');
      const pairs = [];
      if (peer) {
        const report = await Promise.race([peer.getStats(),
          new Promise(resolve => setTimeout(() => resolve(null), 1000))]);
        report?.forEach(entry => {
          if (entry.type !== 'transport' || !entry.selectedCandidatePairId) return;
          const pair = report.get(entry.selectedCandidatePairId);
          if (!pair) return;
          const local = report.get(pair.localCandidateId);
          const remote = report.get(pair.remoteCandidateId);
          pairs.push({ local: local?.candidateType, remote: remote?.candidateType,
            state: pair.state, nominated: pair.nominated,
            rttMs: Number.isFinite(pair.currentRoundTripTime) ? pair.currentRoundTripTime * 1000 : null });
        });
      }
      return { wall: new Date().toISOString(), state: window.__desk?.state,
        viewerFrames: window.__desk?.frames,
        video: video ? { width: video.videoWidth, height: video.videoHeight,
          frames: video.getVideoPlaybackQuality().totalVideoFrames } : null,
        pairs, hud: document.getElementById('hud')?.innerText,
        connecting: document.getElementById('connect')
          ? getComputedStyle(document.getElementById('connect')).display !== 'none' : null };
    }), 5000));
    } catch (error) { samplingError = error.message; break; }
    await new Promise(resolve => setTimeout(resolve, 1000));
  }

  const last = snapshots.at(-1);
  result = { packageSha256, startedAt, endedAt: new Date().toISOString(), authRedirectPath,
    viewerOrigin: new URL(page.url()).origin, userAgent: await page.evaluate(() => navigator.userAgent),
    snapshots, samplingError, pageErrors, failedRequests };
  try {
    const downloadPromise = page.waitForEvent('download', { timeout: 10000 });
    void downloadPromise.catch(() => {});
    await bounded(page.evaluate(() => document.getElementById('trace').click()), 5000);
    const download = await downloadPromise;
    const tracePath = `${artifactPrefix}-trace.jsonl`;
    await download.saveAs(tracePath);
    const rows = (await readFile(tracePath, 'utf8')).trim().split('\n').map(line => JSON.parse(line));
    result.traceSource = 'viewer-export';
    result.traceSummary = rows[0].summary;
    const sampleRows = rows.filter(row => row.kind === 'sample');
    result.samples = sampleRows.length || rows[0].summary?.sampleCount || 0;
    result.liveSamples = sampleRows.filter(row => row.transportState === 'rtc-live').length;
    result.connectedSamples = sampleRows.filter(row => row.peerConnection === 'connected').length;
    result.resolution = [...new Set(sampleRows.filter(row => row.width && row.height).map(row => `${row.width}x${row.height}`))];
  } catch (error) { result.traceExportError = error.message; }
  result.connectivityPassed = last?.state === 'connected' && result.connectedSamples >= 5 &&
    result.traceSummary?.pairs?.length > 0;
  result.mediaStabilityPassed = last?.video?.frames > 20 &&
    typeof result.traceSummary?.stalledSamples === 'number' &&
    result.traceSummary.stalledSamples === 0 && result.traceSummary.staleSamples === 0 &&
    (result.traceSummary.interruptedAttempts ?? 0) === 0;
  result.success = result.connectivityPassed && result.mediaStabilityPassed && !samplingError;
  await writeFile(`${artifactPrefix}.json`, JSON.stringify(result, null, 2) + '\n');
  if (!result.success) process.exitCode = 1;
} finally {
  try {
    await bounded(browser.close(), 30000);
    if (result) result.teardownPassed = true;
  } catch (error) {
    if (result) { result.teardownPassed = false; result.teardownError = error.message; result.success = false; }
    process.exitCode = 1;
  }
  if (result) {
    await writeFile(`${artifactPrefix}.json`, JSON.stringify(result, null, 2) + '\n');
    console.log(JSON.stringify({ success: result.success,
      connectivityPassed: result.connectivityPassed, mediaStabilityPassed: result.mediaStabilityPassed,
      teardownPassed: result.teardownPassed, teardownError: result.teardownError,
      last: result.snapshots.at(-1), traceSummary: result.traceSummary,
      samplingError: result.samplingError, traceExportError: result.traceExportError,
      pageErrors: result.pageErrors }));
  }
}
