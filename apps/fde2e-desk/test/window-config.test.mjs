// Static source-text drift guard for the two window contracts that cannot
// share one minSize: the main window is 860×700 / min 760×560, while the coach
// panel is a fixed 460×480 transparent, non-focusable overlay. This test does
// NOT run AppKit or prove runtime window constraints; it only fails if a later
// edit changes nsh.json or removes the explicit coach options. Real min/max
// enforcement is checked on macOS during the manual walkthrough (task 5.4).
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "../../..");
const nsh = JSON.parse(readFileSync(resolve(ROOT, "apps/fde2e-desk/nsh.json"), "utf8"));
const coach = readFileSync(resolve(ROOT, "apps/fde2e-desk/src/coach-window.tsx"), "utf8");

const cases = [];
function test(name, fn) {
  try {
    fn();
    cases.push("ok   " + name);
  } catch (error) {
    cases.push("FAIL " + name + " -> " + error.message);
    process.exitCode = 1;
  }
}

test("主窗口是 860×700，最小 760×560", () => {
  assert.deepEqual(nsh.window.defaultSize, { width: 860, height: 700 });
  assert.deepEqual(nsh.window.minSize, { width: 760, height: 560 });
  assert.equal(nsh.window.transparent, true);
  assert.equal(nsh.window.titleBar.style, "hidden");
});

test("coach 面板固定 460×480 且不被主窗口 minSize 夹住", () => {
  assert.match(coach, /defaultSize:\s*\{\s*width:\s*460,\s*height:\s*480\s*\}/);
  assert.match(coach, /minSize:\s*\{\s*width:\s*460,\s*height:\s*480\s*\}/);
  assert.match(coach, /maxSize:\s*\{\s*width:\s*460,\s*height:\s*480\s*\}/);
  assert.match(coach, /resizable:\s*false/);
});

test("coach 仍是透明、无边框、不抢焦点浮窗", () => {
  assert.match(coach, /kind:\s*"panel"/);
  assert.match(coach, /transparent:\s*true/);
  assert.match(coach, /frame:\s*"none"/);
  assert.match(coach, /focusable:\s*false/);
  assert.match(coach, /activate:\s*false/);
  assert.match(coach, /pointerEvents:\s*"box-none"/);
});

console.log(cases.join("\n"));
console.log("\n" + cases.filter((line) => line.startsWith("ok")).length + "/" + cases.length + " passed");
