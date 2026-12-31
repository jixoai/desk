import assert from "node:assert/strict";
import { test } from "node:test";
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const { normalizePermissions, resolveEngineBinary, resolveEngineViewerDir, engineTokenFromFile, engineSocketPath, engineTokenPath } = await import("../dist/engine-control.js");

test("normalizePermissions maps boolean and numeric TCC probes", () => {
  assert.deepEqual(normalizePermissions({ screenRecording: true, accessibility: false, inputMonitoring: 0 }), {
    screenRecording: true, accessibility: false, inputMonitoring: 0,
  });
  assert.deepEqual(normalizePermissions({ screenRecording: 1, accessibility: 1, inputMonitoring: 2 }), {
    screenRecording: true, accessibility: true, inputMonitoring: 2,
  });
  assert.deepEqual(normalizePermissions(null), { screenRecording: false, accessibility: false, inputMonitoring: 2 });
});

test("engine socket and token paths follow XDG_STATE_HOME and explicit overrides", () => {
  const previousState = process.env.XDG_STATE_HOME;
  const previousSocket = process.env.DESK_ENGINE_SOCKET;
  const previousToken = process.env.DESK_ENGINE_TOKEN_FILE;
  const root = mkdtempSync(join(tmpdir(), "desk-engine-paths-"));
  try {
    delete process.env.DESK_ENGINE_SOCKET;
    delete process.env.DESK_ENGINE_TOKEN_FILE;
    process.env.XDG_STATE_HOME = root;
    assert.equal(engineSocketPath(), join(root, "fde2e-desk", "desk-engine.sock"));
    assert.equal(engineTokenPath(), join(root, "fde2e-desk", "engine.token"));
    process.env.DESK_ENGINE_SOCKET = "/custom/engine.sock";
    process.env.DESK_ENGINE_TOKEN_FILE = "/custom/token";
    assert.equal(engineSocketPath(), "/custom/engine.sock");
    assert.equal(engineTokenPath(), "/custom/token");
  } finally {
    if (previousState === undefined) delete process.env.XDG_STATE_HOME; else process.env.XDG_STATE_HOME = previousState;
    if (previousSocket === undefined) delete process.env.DESK_ENGINE_SOCKET; else process.env.DESK_ENGINE_SOCKET = previousSocket;
    if (previousToken === undefined) delete process.env.DESK_ENGINE_TOKEN_FILE; else process.env.DESK_ENGINE_TOKEN_FILE = previousToken;
    rmSync(root, { recursive: true, force: true });
  }
});

test("engine token file reader tolerates missing and empty files", () => {
  const root = mkdtempSync(join(tmpdir(), "desk-engine-token-"));
  try {
    assert.equal(engineTokenFromFile(null), null);
    assert.equal(engineTokenFromFile(join(root, "missing")), null);
    const empty = join(root, "empty");
    writeFileSync(empty, "");
    assert.equal(engineTokenFromFile(empty), null);
    const token = join(root, "token");
    writeFileSync(token, "a".repeat(64) + "\n");
    assert.equal(engineTokenFromFile(token), "a".repeat(64));
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("packaged engine binary and viewer resolution prefer reviewable layouts", () => {
  const root = mkdtempSync(join(tmpdir(), "desk-engine-layout-"));
  try {
    const here = join(root, "release", "dist");
    mkdirSync(here, { recursive: true });
    const platformDir = join(root, "release", "bin", process.platform + "-" + process.arch);
    mkdirSync(platformDir, { recursive: true });
    const exe = process.platform === "win32" ? "relay-engine.exe" : "relay-engine";
    const binary = join(platformDir, exe);
    writeFileSync(binary, "");
    if (process.platform !== "win32") chmodSync(binary, 0o755);
    const viewer = join(platformDir, "viewer");
    mkdirSync(viewer, { recursive: true });
    writeFileSync(join(viewer, "index.html"), "<html>");
    writeFileSync(join(viewer, "viewer.js"), "//");
    const previous = process.env.DESK_ENGINE_BIN;
    delete process.env.DESK_ENGINE_BIN;
    try {
      assert.equal(resolveEngineBinary(here), binary);
      assert.equal(resolveEngineViewerDir(binary, here), viewer);
    } finally {
      if (previous === undefined) delete process.env.DESK_ENGINE_BIN; else process.env.DESK_ENGINE_BIN = previous;
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
