import assert from "node:assert/strict";
import { test } from "node:test";
import net from "node:net";

const { startLocalProxy } = await import("../dist/local-proxy.js");

const log = { info() {}, warn() {}, error() {}, debug() {} };

const options = (port) => ({
  listenHost: "127.0.0.1",
  listenPort: port,
  enginePort: 1,
  getEngineToken: () => null,
  key: "k".repeat(24),
  log,
});

// 端口被占用时必须 reject，而不是打一行日志就把句柄交出去：调用方会据此以为代理可用，
// 打印访问地址后永远等待。这个契约正是「孤儿桥」的根因，所以单独钉住。
test("a proxy that cannot bind rejects instead of reporting success", async () => {
  const blocker = net.createServer();
  await new Promise((resolve) => blocker.listen(0, "127.0.0.1", resolve));
  const port = blocker.address().port;
  try {
    const proxy = startLocalProxy(options(port));
    await assert.rejects(proxy.listening, /EADDRINUSE/);
    proxy.close();
  } finally {
    await new Promise((resolve) => blocker.close(resolve));
  }
});

test("a proxy on a free port resolves only once it is accepting", async () => {
  const probe = net.createServer();
  await new Promise((resolve) => probe.listen(0, "127.0.0.1", resolve));
  const port = probe.address().port;
  await new Promise((resolve) => probe.close(resolve));

  const proxy = startLocalProxy(options(port));
  await proxy.listening;
  assert.equal(proxy.port, port);
  // 真的能接受连接，而不只是 resolve 了一个 Promise。
  await new Promise((resolve, reject) => {
    const socket = net.connect(port, "127.0.0.1");
    socket.once("connect", () => { socket.destroy(); resolve(); });
    socket.once("error", reject);
  });
  proxy.close();
});