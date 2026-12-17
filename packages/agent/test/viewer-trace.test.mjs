import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';

const html = readFileSync(new URL('../../../go/internal/bridge/viewer.html', import.meta.url), 'utf8');
const sample = runInNewContext('(' + html.slice(html.indexOf('function rtcSample('), html.indexOf('let samplingPeer')) + ')');
function read(time, frames, prev, host = frames) {
  return sample({ id: 'stream', framesDecoded: frames, bytesReceived: frames * 12500, totalDecodeTime: frames / 100 },
    { currentRoundTripTime: 0.012 }, null, null, 'connected', { hostFramesReceived: host, bridgeFramesSent: frames - 2, sampledAtMs: time }, time, prev);
}
test('viewer uses elapsed time and keeps unknown counters separate from zero', () => {
  const start = read(100, 20);
  assert.equal(start.sample.fps, null);
  assert.equal(start.sample.stale, null);
  const { sample } = read(2100, 60, start.current, 80);
  assert.equal(sample.hostFps, 30);
  assert.equal(sample.fps, 20);
  assert.equal(sample.mbps, 2);
  assert.equal(sample.rttMs, 12);
  assert.equal(sample.networkMs, null);
  assert.equal(sample.bridgeFps, 20);
  assert.equal(sample.hostFpsSource, 'engine-video-frames-read-per-rtc-session');
  assert.equal(sample.transportState, 'rtc-live');
  assert.equal(sample.jitterBufferMs, null);
  assert.ok(Math.abs(sample.decodeMs - 10) < 0.001);
  const stalled = read(2100, 20, start.current).sample;
  assert.equal(stalled.stale, true);
  assert.equal(stalled.transportState, 'rtc-live');
  assert.equal(stalled.videoState, 'stalled');
  assert.equal(read(2100, 5, start.current).sample.hostFps, null);
});


test('trace summary reports percentile samples and continuous frame stalls', () => {
  assert.match(html, /document\.addEventListener\('pointermove', revealUI/);
  assert.match(html, /document\.addEventListener\('keydown', revealUI/);
  const source = html.slice(html.indexOf('function percentile('), html.indexOf("document.getElementById('trace')"));
  const summarize = samples => runInNewContext(source + '\nsummarizeTrace(samples)', { samples });
  const result = summarize([
    { local: 'host', remote: 'srflx', transportState: 'rtc-live', stale: false, fps: 20, rttMs: 10, width: 3840, height: 2160 },
    { local: 'host', remote: 'srflx', transportState: 'rtc-live', stale: true, fps: 0, rttMs: 30, width: 3840, height: 2160 },
    { local: 'host', remote: 'srflx', transportState: 'rtc-live', videoState: 'stalled', stale: true, fps: 0, rttMs: 50, width: 3840, height: 2160 },
  ]);
  assert.equal(result.sampleCount, 3);
  assert.equal(result.stalledSamples, 1);
  assert.equal(result.maxConsecutiveStaleSamples, 2);
  assert.equal(result.rttMs.p50, 30);
  assert.equal(result.rttMs.p95, 50);
  assert.equal(result.resolutions[0], '3840x2160');
  assert.equal(result.hostFps.count, 0);
});
