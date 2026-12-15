import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const { resolveWindowsScreenRelayCli } = await import("../dist/screen-relay.js");

test("Windows global npm prefix resolves the package JS bin, not its shell shim", () => {
  const prefix = mkdtempSync(join(tmpdir(), "desk-screen-relay-"));
  const packageDir = join(prefix, "node_modules", "screen-relay");
  const entry = join(packageDir, "dist", "cli.js");
  mkdirSync(join(packageDir, "dist"), { recursive: true });
  writeFileSync(join(packageDir, "package.json"), JSON.stringify({
    bin: { "screen-relay": "dist/cli.js" },
  }));
  writeFileSync(entry, "");

  try {
    assert.equal(resolveWindowsScreenRelayCli([prefix]), entry);
  } finally {
    rmSync(prefix, { recursive: true, force: true });
  }
});

test("Windows global package lookup skips invalid prefixes", () => {
  const prefix = mkdtempSync(join(tmpdir(), "desk-screen-relay-empty-"));
  try {
    assert.equal(resolveWindowsScreenRelayCli([prefix]), null);
  } finally {
    rmSync(prefix, { recursive: true, force: true });
  }
});

test("Windows global package lookup accepts a string bin entry", () => {
  const prefix = mkdtempSync(join(tmpdir(), "desk-screen-relay-string-"));
  const packageDir = join(prefix, "node_modules", "screen-relay");
  const entry = join(packageDir, "cli.js");
  mkdirSync(packageDir, { recursive: true });
  writeFileSync(join(packageDir, "package.json"), JSON.stringify({ bin: "cli.js" }));
  writeFileSync(entry, "");

  try {
    assert.equal(resolveWindowsScreenRelayCli([prefix]), entry);
  } finally {
    rmSync(prefix, { recursive: true, force: true });
  }
});
