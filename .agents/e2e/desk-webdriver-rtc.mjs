#!/usr/bin/env node
// Standard WebDriver harness for Safari and Windows Chrome. The link file is private.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { readFile, writeFile } from 'node:fs/promises';
import { setTimeout as delay } from 'node:timers/promises';

const [browserName, linkFile, outputPrefix, rawSeconds = '35'] = process.argv.slice(2);
assert.ok(['safari', 'chrome'].includes(browserName) && linkFile && outputPrefix,
  'WEBDRIVER_URL=http://127.0.0.1:4444 node desk-webdriver-rtc.mjs safari|chrome LINK_FILE OUTPUT_PREFIX [SECONDS]');
const origin = process.env.WEBDRIVER_URL || 'http://127.0.0.1:4444';
const viewerLink = (await readFile(linkFile, 'utf8')).trim();
const seconds = Number(rawSeconds);
assert.ok(Number.isFinite(seconds) && seconds >= 10 && seconds <= 300);
const capabilities = { browserName };
if (browserName === 'chrome') {
  capabilities['goog:chromeOptions'] = { args: ['--disable-accelerated-video-decode'] };
}
let id;

const packageSha256 = process.env.DESK_PACKAGE_TARBALL
  ? createHash('sha256').update(readFileSync(process.env.DESK_PACKAGE_TARBALL)).digest('hex')
  : null;
const result = { packageSha256, startedAt: new Date().toISOString(), browserName, requestedCapabilities: capabilities,
  connectivityPassed: false, mediaStabilityPassed: false, success: false };
async function request(path, body) {
  const response = await fetch(origin + path, { method: body === undefined ? 'GET' : 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(40000) });
  const payload = await response.json();
  if (!response.ok || payload.value?.error) throw new Error(payload.value?.message || 'WebDriver HTTP ' + response.status);
  return payload.value;
}
async function evaluate(script, args = []) { return request(`/session/${id}/execute/sync`, { script, args }); }
try {
  const session = await request('/session', { capabilities: { alwaysMatch: capabilities } });
  id = session.sessionId;
  assert.ok(id, 'WebDriver did not return a session id');
  result.capabilities = session.capabilities;
  await request(`/session/${id}/timeouts`, { script: 6000, pageLoad: 30000, implicit: 0 });
  await request(`/session/${id}/url`, { url: viewerLink });
  const current = await request(`/session/${id}/url`);
  result.authRedirectPath = new URL(current).pathname;
  if (result.authRedirectPath === '/') await request(`/session/${id}/url`, { url: new URL('/__rtc/viewer', current).href });
  result.environment = await evaluate('return { userAgent:navigator.userAgent, platform:navigator.platform, origin:location.origin };');
  result.snapshots = [];
  const deadline = Date.now() + seconds * 1000;
  while (Date.now() < deadline) {
    const snapshot = await request(`/session/${id}/execute/async`, { script: `
      const done = arguments[arguments.length - 1];
      (async () => {
        const peer = window.__desk?.pc, video = document.querySelector('video');
        const rows = [];
        const report = peer && await Promise.race([peer.getStats(),new Promise(resolve=>setTimeout(()=>resolve(null),2000))]);
        report?.forEach(entry => {
          if(entry.type === 'inbound-rtp' && (entry.kind ?? entry.mediaType) === 'video') rows.push({
            type:entry.type,framesDecoded:entry.framesDecoded,framesDropped:entry.framesDropped,
            codec:report.get(entry.codecId)?.mimeType,
            decoderImplementation:entry.decoderImplementation,powerEfficientDecoder:entry.powerEfficientDecoder,
            frameWidth:entry.frameWidth,frameHeight:entry.frameHeight });
          if(entry.type === 'transport' && entry.selectedCandidatePairId) {
            const pair = report.get(entry.selectedCandidatePairId);
            const local = pair && report.get(pair.localCandidateId), remote = pair && report.get(pair.remoteCandidateId);
            rows.push({type:'pair',local:local?.candidateType,remote:remote?.candidateType,rttMs:pair?.currentRoundTripTime*1000});
          }
        });
        return {wall:new Date().toISOString(),state:window.__desk?.state,stats:rows,video:video?{
          width:video.videoWidth,height:video.videoHeight,frames:video.getVideoPlaybackQuality?.().totalVideoFrames??video.webkitDecodedFrameCount}:null};
      })().then(done,error=>done({error:error.message}));`, args: [] });
    result.snapshots.push(snapshot);
    if (snapshot.error) throw new Error(snapshot.error);
    await delay(1000);
  }
  const traceText = await request(`/session/${id}/execute/async`, { script: `
    const done=arguments[arguments.length-1],original=URL.createObjectURL;
    let completed=false;
    function finish(value){if(completed)return;completed=true;URL.createObjectURL=original;done(value);}
    URL.createObjectURL=function(blob){
      if(blob.type==='application/x-ndjson')void blob.text().then(text=>finish({text}),error=>finish({error:error.message}));
      return original.call(URL,blob);
    };
    const button=document.getElementById('trace');
    if(button)button.click();else finish({error:'viewer trace export button missing'});
    setTimeout(()=>finish({error:'viewer trace export timed out'}),3000);`, args: [] });
  if (!traceText.text) throw new Error(traceText.error || 'trace missing');
  const rows = traceText.text.trim().split('\n').map(JSON.parse);
  result.traceSummary = rows[0].summary;
  const sampleRows = rows.filter(row => row.kind === 'sample');
  result.samples = sampleRows.length || rows[0].summary?.sampleCount || 0;
  result.liveSamples = sampleRows.filter(row => row.transportState === 'rtc-live').length;
  result.connectedSamples = sampleRows.filter(row => row.peerConnection === 'connected').length;
  result.resolution = [...new Set(sampleRows.filter(row => row.width && row.height).map(row => `${row.width}x${row.height}`))];
  result.trace = outputPrefix + '-trace.jsonl';
  await writeFile(result.trace, traceText.text);
  const last = result.snapshots.at(-1), summary = result.traceSummary;
  result.connectivityPassed = last.state === 'connected' && result.connectedSamples >= 5 && summary.pairs.length > 0;
  result.mediaStabilityPassed = last.video?.frames > 20 && summary.sampleCount >= 5 && summary.stalledSamples === 0 &&
    summary.staleSamples === 0 && (summary.interruptedAttempts ?? 0) === 0;
  result.success = result.connectivityPassed && result.mediaStabilityPassed;
} catch (error) { result.error = error.message; }
finally {
  if (id) {
    try {
      const response = await fetch(origin + '/session/' + id, { method: 'DELETE', signal: AbortSignal.timeout(10000) });
      result.teardownPassed = response.ok;
    } catch { result.teardownPassed = false; }
    result.success &&= result.teardownPassed;
  }
  result.endedAt = new Date().toISOString();
  await writeFile(outputPrefix + '.json', JSON.stringify(result, null, 2) + '\n');
  console.log(JSON.stringify({ success: result.success, environment: result.environment,
    samples: result.traceSummary?.sampleCount, stalledSamples: result.traceSummary?.stalledSamples, error: result.error }));
  if (!result.success) process.exitCode = 1;
}
