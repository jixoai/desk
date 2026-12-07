// 系统与文件的副作用集中在这里，界面只做呈现。
//
// 探针是同步 Rust 调用（微秒级），所以"读一次"很便宜；界面在窗口重新获得
// 焦点时重新读一次，用户从系统设置切回来就能立刻看到最新状态。

import { signal } from "nsh";
import * as fs from "fs/promises";
import * as os from "os";
import { Permissions } from "fde2e-desk-native";
import type { Probe } from "./model";

export type DeviceConfig = {
  name?: string;
  slug?: string;
  viewerHost?: string;
  serverUrl?: string;
};

export function readProbe(): Probe {
  return {
    accessibility: Permissions.accessibility(),
    screenRecording: Permissions.screenRecording(),
    inputMonitoring: Permissions.inputMonitoring(),
  };
}

export const probe = signal<Probe>(readProbe());
export const submitted = signal<string[]>([]);
export const device = signal<DeviceConfig | null>(null);
export const serviceLines = signal<string[]>([]);
export const serviceRunning = signal(false);
export const restoring = signal(true);

/** 重新读探针；窗口重新获得焦点、或用户点"重新检测"时调用。 */
export function refreshProbe(): void {
  probe.set(readProbe());
}

function stateFile(): string | null {
  const dir = process.dataDir;
  return dir === null ? null : dir + "/onboarding.json";
}

async function persistState(ids: string[]): Promise<void> {
  const path = stateFile();
  if (path === null) return;
  try {
    await fs.mkdir(path.slice(0, path.lastIndexOf("/")), { recursive: true });
    await fs.writeFile(path, JSON.stringify({ submitted: ids }));
  } catch {
    // 落盘失败不影响本次流程，只是下次启动少一个提示。
  }
}

/** 用户点了"去授权"：记下"已提交"，让步骤卡推进到下一步。 */
export function markSubmitted(id: string): void {
  if (submitted().indexOf(id) >= 0) return;
  const next = submitted().concat([id]);
  submitted.set(next);
  void persistState(next);
}

export async function loadDevice(): Promise<void> {
  try {
    const path = os.homedir() + "/.config/fde2e-desk/config.json";
    const text = await fs.readFile(path, "utf8");
    const parsed = JSON.parse(text);
    device.set({
      name: parsed.name,
      slug: parsed.slug,
      viewerHost: parsed.viewerHost,
      serverUrl: parsed.serverUrl,
    });
  } catch {
    device.set(null);
  }
}

/** 深链到对应的系统设置面板。 */
export function openPane(id: string): void {
  Permissions.openSettings(id);
}

let service: { kill: () => void } | null = null;

export function startService(): void {
  if (service !== null) return;
  serviceLines.set([]);
  serviceRunning.set(true);
  const push = (line: string): void => {
    serviceLines.set(serviceLines().slice(-60).concat([line]));
  };
  try {
    const child = process.spawn("desk", ["up"], { lines: true, stdin: "null" });
    service = { kill: () => child.kill() };
    child.on("stdout", push);
    child.on("stderr", push);
    child.on("exit", (result) => {
      service = null;
      serviceRunning.set(false);
      const reason = result.code === null || result.code === undefined ? String(result.signal) : String(result.code);
      push("服务已退出（" + reason + "）");
    });
  } catch (error) {
    service = null;
    serviceRunning.set(false);
    push("启动失败：" + String(error));
  }
}

export function stopService(): void {
  if (service === null) return;
  service.kill();
  service = null;
  serviceRunning.set(false);
}

/** 退出应用；重新打开后探针就是最新状态。 */
export function quitApp(): void {
  process.exit(0);
}

/** 启动时恢复上次的"已提交"集合，并读取设备注册信息。 */
export async function bootstrap(): Promise<void> {
  const snapshot = readProbe();
  console.log(
    "[onboarding] 探针 accessibility=" + snapshot.accessibility +
      " screenRecording=" + snapshot.screenRecording +
      " inputMonitoring=" + snapshot.inputMonitoring,
  );
  const path = stateFile();
  if (path !== null) {
    try {
      const text = await fs.readFile(path, "utf8");
      const parsed = JSON.parse(text);
      if (parsed !== null && Array.isArray(parsed.submitted)) {
        submitted.set(
          parsed.submitted.filter((value: unknown): value is string => typeof value === "string"),
        );
      }
    } catch {
      // 首次运行没有状态文件。
    }
  }
  await loadDevice();
  restoring.set(false);
  console.log(
    "[onboarding] 已提交=" + JSON.stringify(submitted()) +
      " 已注册=" + (device() !== null) +
      " 就绪=" + (probe().accessibility && probe().screenRecording),
  );
}
