import assert from "node:assert/strict";
import { test } from "node:test";

const { isCodecOptionUnsupported, isMissingWindowsAudio } = await import("../dist/engine.js");

test("detects unsupported codec option with colon syntax", () => {
  assert.equal(isCodecOptionUnsupported("Unknown option: --codec"), true);
});

test("detects unsupported codec option with quoted syntax", () => {
  assert.equal(isCodecOptionUnsupported("Error: Unknown option '--codec'."), true);
  assert.equal(isCodecOptionUnsupported('Unknown option "--codec"'), true);
});

test("does not mistake unrelated option errors for codec incompatibility", () => {
  assert.equal(isCodecOptionUnsupported("Unknown option '--port'."), false);
  assert.equal(isCodecOptionUnsupported("invalid value for --codec"), false);
});

test("recognizes the Windows missing playback device error", () => {
  assert.equal(isMissingWindowsAudio("audio: no default playback device; waiting for one"), true);
  assert.equal(isMissingWindowsAudio("audio output started"), false);
});
