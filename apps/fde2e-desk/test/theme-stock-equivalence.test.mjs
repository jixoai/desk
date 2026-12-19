// 主题等价守卫：应用内的 stock 主题必须与 pin 住的 SG 主题逐字节一致。
// 任何本地颜色/视觉覆盖都会让这里失败；升级 submodule tag 时必须同步副本。
import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "../../..");
const stock = readFileSync(resolve(ROOT, "third_party/nsh-solid-glass/theme/solid-glass.json"));
const local = readFileSync(resolve(ROOT, "apps/fde2e-desk/theme.solid-glass.json"));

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

test("应用主题是 stock solid-glass.json 的逐字节副本", () => {
  assert.ok(stock.equals(local), "theme.solid-glass.json 与 pin 住的 stock 主题不一致");
});

test("nsh.json 指向 stock 主题且没有视觉覆盖入口", () => {
  const nsh = JSON.parse(readFileSync(resolve(ROOT, "apps/fde2e-desk/nsh.json"), "utf8"));
  assert.equal(nsh.theme, "./theme.solid-glass.json");
  assert.equal(nsh.window.titleBar.style, "hidden");
  assert.equal(nsh.window.transparent, true);
  assert.equal(nsh.window.titleBar.controlsOffset, undefined);
  assert.ok(nsh.window.minSize.width >= 760, "minWidth 低于 SG NativeShell 的窄窗断点");
  assert.ok(nsh.window.minSize.height >= 560, "minHeight 低于 SG NativeShell 的窄窗断点");
});

test("原有的窗口/进程/TCC 能力声明仍保留", () => {
  const nsh = JSON.parse(readFileSync(resolve(ROOT, "apps/fde2e-desk/nsh.json"), "utf8"));
  assert.equal(nsh.capabilities.windows.overlay, true);
  assert.equal(nsh.capabilities.application, true);
  assert.equal(nsh.capabilities.process.exit, true);
  assert.ok(nsh.capabilities.process.execute.includes("/bin/launchctl"));
  assert.equal(nsh.capabilities.homeDir, true);
  assert.equal(nsh.capabilities.openUrl.schemes[0], "https");
});

test("分发所需的 SG LICENSE/NOTICE 与应用 notices 都在源码树内", () => {
  assert.ok(existsSync(resolve(ROOT, "third_party/nsh-solid-glass/LICENSE")), "缺少 SG LICENSE");
  assert.ok(existsSync(resolve(ROOT, "third_party/nsh-solid-glass/NOTICE")), "缺少 SG NOTICE");
  assert.ok(existsSync(resolve(ROOT, "apps/fde2e-desk/THIRD_PARTY_NOTICES.md")), "缺少应用第三方 notices");
});

console.log(cases.join("\n"));
console.log("\n" + cases.filter((line) => line.startsWith("ok")).length + "/" + cases.length + " passed");
