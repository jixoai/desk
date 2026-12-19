// 页面路由纯断言：全绿自动进服务页、重置回授权页、手动复查不被反复抢走。
import assert from "node:assert/strict";
import { PAGES, initialPage, routeFor } from "../src/ui-routing.ts";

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

test("首帧：未全绿进授权页，全绿直接进服务页", () => {
  assert.equal(initialPage(false), "permissions");
  assert.equal(initialPage(true), "service");
});

test("首次全绿时从授权页自动进入服务页", () => {
  assert.equal(routeFor("permissions", true, false), "service");
});

test("用户手动回授权页复查时保持当前页", () => {
  assert.equal(routeFor("permissions", true, true), "permissions");
});

test("权限被重置时从服务页回到授权页", () => {
  assert.equal(routeFor("service", false, true), "permissions");
  assert.equal(routeFor("permissions", false, true), "permissions");
});

test("未全绿时停留在服务页不强制跳转（页面自己给出授权引导）", () => {
  assert.equal(routeFor("service", false, false), "service");
});

test("页面元数据覆盖授权与服务两页", () => {
  assert.deepEqual(PAGES.map((page) => page.id), ["permissions", "service"]);
  assert.ok(PAGES.every((page) => page.title.length > 0 && page.detail.length > 0));
});

console.log(cases.join("\n"));
console.log("\n" + cases.filter((line) => line.startsWith("ok")).length + "/" + cases.length + " passed");
