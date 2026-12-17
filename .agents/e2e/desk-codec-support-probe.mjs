#!/usr/bin/env node
import assert from 'node:assert/strict';
import { writeFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

const [playwrightModule, chrome, outputFile] = process.argv.slice(2);
assert.ok(outputFile, 'Pass Playwright module, Chrome executable and output JSON file');
const { chromium } = await import(pathToFileURL(playwrightModule));
const browser = await chromium.launch({ executablePath: chrome, headless: false, args: ['--no-sandbox', '--disable-features=WebRtcHideLocalIpsWithMdns'] });
try {
  const page = await browser.newPage();
  await page.goto('data:text/html,<meta charset="utf-8"><title>Desk codec capability probe</title>');
  const result = await page.evaluate(async () => {
    const cases = [
      { name: 'h264', codec: 'avc1.640028', mime: 'video/mp4; codecs="avc1.640028"' },
      { name: 'hevc', codec: 'hvc1.1.6.L123.B0', mime: 'video/mp4; codecs="hvc1.1.6.L123.B0"' },
      { name: 'av1', codec: 'av01.0.08M.08', mime: 'video/mp4; codecs="av01.0.08M.08"' },
    ];
    const webCodecs = {};
    const mediaCapabilities = {};
    for (const item of cases) {
      try {
        const result = await VideoDecoder.isConfigSupported({ codec: item.codec, codedWidth: 3840, codedHeight: 2160, hardwareAcceleration: 'prefer-hardware', optimizeForLatency: true });
        webCodecs[item.name] = { supported: result.supported, codec: result.config?.codec ?? null, hardwareAcceleration: result.config?.hardwareAcceleration ?? null };
      } catch (error) { webCodecs[item.name] = { error: String(error) }; }
      try {
        const result = await navigator.mediaCapabilities.decodingInfo({ type: 'media-source', video: { contentType: item.mime, width: 3840, height: 2160, bitrate: 12000000, framerate: 30 } });
        mediaCapabilities[item.name] = { supported: result.supported, smooth: result.smooth, powerEfficient: result.powerEfficient };
      } catch (error) { mediaCapabilities[item.name] = { error: String(error) }; }
    }
    const rtp = RTCRtpReceiver.getCapabilities('video');
    return {
      userAgent: navigator.userAgent,
      webCodecsAvailable: typeof VideoDecoder !== 'undefined',
      webrtcRtpVideoCodecs: rtp?.codecs.map(codec => ({ mimeType: codec.mimeType, clockRate: codec.clockRate, sdpFmtpLine: codec.sdpFmtpLine ?? null })) ?? null,
      webCodecs,
      mediaCapabilities,
      caveat: 'Browser-reported capability only. It does not prove that a received HEVC/AV1 stream decoded or that an encoder used hardware.',
    };
  });
  writeFileSync(outputFile, JSON.stringify(result, null, 2) + '\n');
  console.log(JSON.stringify(result, null, 2));
} finally { await browser.close(); }
