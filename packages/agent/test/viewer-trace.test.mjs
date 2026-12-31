import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';

const html = readFileSync(new URL('../../../go/internal/bridge/viewer.html', import.meta.url), 'utf8');
const sample = runInNewContext('(' + html.slice(html.indexOf('function rtcSample('), html.indexOf('function appendTrace(')) + ')');
function read(time, frames, prev, host = frames) {
  return sample({ id: 'stream', framesDecoded: frames, bytesReceived: frames * 12500, totalDecodeTime: frames / 100 },
    { currentRoundTripTime: 0.012 }, null, null, 'connected', {
      hostFramesReceived: host,
      bridgeFramesSent: frames - 2,
      bridgePayloadBytesSent: frames * 15000,
      sampledAtMs: time,
      hostFrameGapMsMax: 42.5,
      captureFrameIntervalMsMax: 33.3,
      bridgeWriteMsMax: 1.4,
      engineMetrics: { sender_queue_ms: 3.5, ack_rtt_ms: 0.9, oldest_frame_ms: 6.2, target_bitrate_bps: 16_000_000 },
    }, time, prev);
}
test('viewer uses elapsed time and keeps unknown counters separate from zero', () => {
  const start = read(100, 20);
  assert.equal(start.sample.fps, null);
  assert.equal(start.sample.stale, null);
  assert.equal(start.sample.bridgeMbps, null);
  const { sample } = read(2100, 60, start.current, 80);
  assert.equal(sample.hostFps, 30);
  assert.equal(sample.fps, 20);
  assert.equal(sample.mbps, 2);
  assert.equal(sample.bridgeMbps, 2.4);
  assert.equal(sample.framesDecoded, 60);
  assert.equal(sample.rttMs, 12);
  assert.equal(sample.networkMs, null);
  assert.equal(sample.bridgeFps, 20);
  assert.equal(sample.hostFrameGapMsMax, 42.5);
  assert.equal(sample.captureFrameIntervalMsMax, 33.3);
  assert.equal(sample.bridgeWriteMsMax, 1.4);
  assert.equal(sample.engineSenderQueueMs, 3.5);
  assert.equal(sample.engineAckRttMs, 0.9);
  assert.equal(sample.engineOldestFrameMs, 6.2);
  assert.equal(sample.engineTargetBitrateMbps, 16);
  assert.equal(sample.hostFpsSource, 'engine-video-frames-read-per-rtc-session');
  assert.equal(sample.transportState, 'rtc-live');
  assert.equal(sample.jitterBufferMs, null);
  assert.ok(Math.abs(sample.decodeMs - 10) < 0.001);
  const stalled = read(2100, 20, start.current).sample;
  assert.equal(stalled.stale, true);
  assert.equal(stalled.transportState, 'rtc-live');
  assert.equal(stalled.videoState, 'stalled');
  assert.equal(read(2100, 5, start.current).sample.hostFps, null);
  assert.equal(read(2100, 60, { ...start.current, bridgeBytes: null }).sample.bridgeMbps, null);
  assert.equal(read(2100, 60, { ...start.current, hostTime: 1100 }).sample.bridgeFps, 40);
  assert.equal(read(2100, 60, { ...start.current, hostTime: 2100 }).sample.bridgeFps, null);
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
    { kind: 'event', event: 'connection_lost' },
  ]);
  assert.equal(result.sampleCount, 3);
  assert.equal(result.interruptedAttempts, 1);
  assert.equal(result.stalledSamples, 1);
  assert.equal(result.maxConsecutiveStaleSamples, 2);
  assert.equal(result.rttMs.p50, 30);
  assert.equal(result.rttMs.p95, 50);
  assert.equal(result.resolutions[0], '3840x2160');
  assert.equal(result.hostFps.count, 0);
});

test('viewer carries an explicit codec through reconnect offers only', () => {
  const source = html.slice(html.indexOf('function endpoint('), html.indexOf('let remotePlatform'));
  const endpoint = runInNewContext('(' + source + ')', {
    URL,
    location: { href: 'https://viewer.example/__rtc/viewer?viewer=debug-viewer&codec=hevc' },
    viewerId: 'debug-viewer',
    forceNext: false,
    requestedCodec: 'hevc',
    codecFallbackReason: null,
    validCodecs: new Set(['h264', 'hevc', 'h265', 'av1']),
    viewOnly: false,
  });

  const offer = new URL(endpoint('/__rtc/offer'));
  assert.equal(offer.searchParams.get('codec'), 'hevc');
  assert.equal(offer.searchParams.get('viewer'), 'debug-viewer');
  assert.equal(new URL(endpoint('/__rtc/ice')).searchParams.has('codec'), false);
});

test('viewer pins watch-only access on read-only offer URLs', () => {
  assert.match(html, /new URLSearchParams\(location\.hash\.slice\(1\)\)\.get\('scope'\) === 'watch'/);
  const source = html.slice(html.indexOf('function endpoint('), html.indexOf('let remotePlatform'));
  const endpoint = runInNewContext('(' + source + ')', {
    URL,
    location: { href: 'https://viewer.example/__rtc/viewer?viewer=watch-viewer&readonly=1' },
    viewerId: 'watch-viewer',
    forceNext: false,
    requestedCodec: '',
    codecFallbackReason: null,
    validCodecs: new Set(['h264', 'hevc', 'h265', 'av1']),
    viewOnly: true,
  });
  assert.equal(new URL(endpoint('/__rtc/offer')).searchParams.get('view'), 'watch');
  assert.equal(new URL(endpoint('/__rtc/ice')).searchParams.has('view'), false);
  assert.match(html, /id="control-toggle"/);
  assert.match(html, /if \(!inputClaimed\) return Promise\.reject/);
  assert.match(html, /data-keys="ControlLeft\+AltLeft\+Delete"/);
  assert.match(html, /data-clipboard="pull"/);
  assert.match(html, /data-action="screenshot"/);
  assert.match(html, /data-scale="actual"/);
});

test('codec fallback requests H.264 only and preserves the watch session', () => {
  const source = html.slice(html.indexOf('function endpoint('), html.indexOf('let remotePlatform'));
  const endpoint = runInNewContext('(' + source + ')', {
    URL, location: { href: 'https://viewer.example/__rtc/viewer?codec=hevc&view=watch' },
    viewerId: 'debug-viewer', forceNext: true, requestedCodec: 'hevc', codecFallbackReason: 'no_decoded_frame', viewOnly: true,
  });
  assert.deepEqual(Object.fromEntries(new URL(endpoint('offer')).searchParams), {
    viewer: 'debug-viewer', codec: 'h264', strictCodec: '1', view: 'watch', force: '1',
  });
  assert.equal(new URL(endpoint('ice')).searchParams.has('strictCodec'), false);
});

test('codec fallback only engages when host codecs explicitly advertise H.264', () => {
  const source = html.slice(html.indexOf('function hostAdvertisesH264('), html.indexOf('function fail(')) +
    '\n;({ hostAdvertisesH264, shouldFallbackToH264 })';
  const decide = runInNewContext(source, {});
  assert.equal(decide.hostAdvertisesH264(null), false);
  assert.equal(decide.hostAdvertisesH264({ codecs: ['hevc'] }), false);
  assert.equal(decide.hostAdvertisesH264({ codecs: ['hevc', 'h264'] }), true);
  assert.equal(decide.shouldFallbackToH264('hevc', 'set_remote_description_failed', null, null), false);
  assert.equal(decide.shouldFallbackToH264('hevc', 'set_remote_description_failed', null, { codecs: ['hevc'] }), false);
  assert.equal(decide.shouldFallbackToH264('hevc', 'set_remote_description_failed', null, { codecs: ['h264', 'hevc'] }), true);
  assert.equal(decide.shouldFallbackToH264('hevc', 'no_decoded_frame', 'no_decoded_frame', { codecs: ['h264', 'hevc'] }), false);
  assert.equal(decide.shouldFallbackToH264('h264', 'no_decoded_frame', null, { codecs: ['h264', 'hevc'] }), false);
  assert.equal(decide.shouldFallbackToH264('hevc', null, null, { codecs: ['h264', 'hevc'] }), false);
});

test('boot probes /codecs before the offer so failed answers still know H.264 availability', () => {
  assert.match(html, /fetch\(endpoint\('codecs'\), \{ cache: 'no-store'[\s\S]*?r\.ok \? r\.json\(\) : null\)/);
});

test('415 on a fallback offer clears the fallback flag and retries original codec', () => {
  assert.match(html, /response\.status === 415 && codecFallbackReason/);
  assert.match(html, /codecFallbackReason = null;/);
});

test('viewer keeps the connection panel and trace export controls available', () => {
  assert.match(html, /id="toolbar-toggle"/);
  assert.match(html, /data-action="connection"/);
  assert.match(html, /id="connection-panel"/);
  assert.match(html, /id="export-trace"/);
  assert.match(html, /id="copy-diag"/);
  assert.match(html, /data-action="stats"/);
  assert.match(html, /id="reconnect-viewer"/);
  assert.match(html, /body\.stats-pinned #hud/);
  assert.match(html, /get negotiatedCodec\(\)/);
  assert.match(html, /get hostCodecInfo\(\)/);
  assert.match(html, /decoderCodec/);
  assert.match(html, /function saveScreenshot\(\)/);
  assert.match(html, /function sendShortcut\(names\)/);
  assert.match(html, /function transferClipboard\(direction\)/);
});

test('ICE gathering timeout submits existing candidates and rejects an empty offer', async () => {
  const source = html.slice(html.indexOf('function waitForIceGathering('), html.indexOf('async function boot()'));
  const waitForGathering = runInNewContext('(' + source + ')', {
    ICE_GATHERING_TIMEOUT_MS: 5,
    setTimeout,
    clearTimeout,
  });
  const peer = {
    iceGatheringState: 'gathering',
    signalingState: 'stable',
    localDescription: { sdp: 'v=0\na=candidate:1 1 UDP 1 192.0.2.1 5000 typ host\n' },
    addEventListener() {},
    removeEventListener() {},
  };
  await waitForGathering(peer);
  await assert.rejects(waitForGathering({ ...peer, localDescription: { sdp: 'v=0\n' } }), /没有可用候选/);
});
