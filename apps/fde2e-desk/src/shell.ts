// 系统与文件的副作用集中在这里，界面只做呈现。
//
// 探针是同步 Rust 调用（微秒级），所以"读一次"很便宜；界面在窗口重新获得
// 焦点时重新读一次，用户从系统设置切回来就能立刻看到最新状态。

import { signal } from "nsh";
import { nextStepId, prunedSubmitted } from "./model";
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

/** 引导浮窗当前指向哪一项权限；`null` 时浮窗关闭。 */
export const coachStep = signal<string | null>(null);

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

async function persistState(): Promise<void> {
  const path = stateFile();
  if (path === null) return;
  try {
    await fs.mkdir(path.slice(0, path.lastIndexOf("/")), { recursive: true });
    await fs.writeFile(path, JSON.stringify({ submitted: submitted() }));
  } catch (error) {
    console.log("[onboarding] 状态落盘失败：" + String(error));
  }
}

/** 用户点了"去授权"：记下"已提交"，让步骤卡推进到下一步。 */
export function markSubmitted(id: string): void {
  if (submitted().indexOf(id) >= 0) return;
  submitted.set(submitted().concat([id]));
  void persistState();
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

/**
 * 请求某项授权：先让系统弹出授权对话框（并把本应用登记进隐私列表），
 * 再深链到对应面板，最后记下「已提交」让流程继续。
 *
 * 关键：macOS 只把**主动请求过**的应用列进隐私面板。不请求直接开面板，
 * 用户在里面找不到本应用，也就无从勾选——这是先前的真实故障。
 */
export function requestPermission(id: string): void {
  try {
    if (id === "accessibility") {
      Permissions.requestAccessibility();
    } else if (id === "screen_recording") {
      Permissions.requestScreenRecording();
    }
  } catch (error) {
    console.log("[onboarding] 系统授权请求失败：" + String(error));
  }
  openPane(id);
  markSubmitted(id);
  coachStep.set(id);
}

/** 关掉引导浮窗（用户已勾完，或主动收起）。 */
export function closeCoach(): void {
  coachStep.set(null);
}

/**
 * 重启后的复查：重新读探针，把"探针依然没看见"的项从「已提交」里摘掉。
 *
 * 为什么必须摘：submitted 是乐观状态（用户点了就算提交），它会落盘并跨重启保留。
 * 如果重启后探针仍看不见（最常见原因：系统里勾的是旧版本应用、或根本没勾上），
 * 而 submitted 还留着它，nextStepId 就会一直是 null —— 引导浮窗再也不会出现，
 * 用户被永久卡在"还差重启一次"。摘掉之后流程退回到"待授权"，引导重新浮出。
 *
 * 注意：这里不打开浮窗，避免 shell 与 coach-window 循环依赖；
 * 打开时机由界面层决定。
 */
export async function recheckAfterRestart(): Promise<void> {
  const snapshot = readProbe();
  probe.set(snapshot);
  const kept = prunedSubmitted(snapshot, submitted());
  if (kept.length !== submitted().length) {
    submitted.set(kept);
    await persistState();
  }
}

/**
 * 重置本应用的 TCC 授权记录，并把流程退回「待授权」重新走一遍。
 *
 * 什么时候需要：切换签名身份之后，系统里那条旧记录会一直占着应用名，但它的
 * 代码要求已经匹配不上新二进制——面板里开关看着是开的，探针却一直是 false。
 * 这时只有清掉旧记录、让系统按当前签名重新登记，授权才可能真正生效。
 */
export async function resetPermissions(): Promise<void> {
  let ok = false;
  try {
    ok = Permissions.resetPermissions();
  } catch (error) {
    console.log("[onboarding] 重置授权记录失败：" + String(error));
  }
  submitted.set([]);
  await persistState();
  probe.set(readProbe());
  console.log(
    "[onboarding] 重置授权记录：" + (ok ? "完成" : "部分失败，请在系统设置里确认列表已清空"),
  );
}

/**
 * 在访达里选中应用本身，让用户可以直接把它拖进授权列表。
 *
 * macOS 的隐私列表支持"把应用拖进去"；应用已经主动请求过时通常自动出现，
 * 没有出现时这就是最直观的补救路径。
 */
export async function revealApp(): Promise<void> {
  const bundle = Permissions.appBundlePath();
  if (bundle === "") return;
  try {
    await process.run("/usr/bin/open", ["-R", bundle]);
  } catch (error) {
    console.log("[onboarding] 访达定位失败：" + String(error));
  }
}

/** 轮询探针：用户切到系统设置勾选时，界面能自己变绿，不必来回点。 */
function startProbePolling(): void {
  const scope = globalThis as unknown as { setInterval?: (callback: () => void, ms: number) => unknown };
  if (typeof scope.setInterval !== "function") return;
  scope.setInterval(() => {
    const snapshot = readProbe();
    const current = probe();
    if (
      snapshot.accessibility !== current.accessibility ||
      snapshot.screenRecording !== current.screenRecording ||
      snapshot.inputMonitoring !== current.inputMonitoring
    ) {
      probe.set(snapshot);
      const step = coachStep();
      if (step !== null) {
        const done = step === "accessibility" ? snapshot.accessibility : snapshot.screenRecording;
        if (done) coachStep.set(null);
      }
    }
  }, 1500);
}

let service: { kill: () => void } | null = null;

/**
 * 为什么绕一层 /bin/sh：GUI 应用拉起的子进程继承的是 launchd 的 PATH
 * （只有 /usr/bin:/bin:/usr/sbin:/sbin），而 nsh 的 spawn 不能覆盖子进程环境。
 * 后果有两层：装在家目录的 desk 不在 PATH 上；即使找到 desk，它作为 npm 脚本
 * 用的是 `#!/usr/bin/env node`，也会因为 PATH 里没有 node 而启动失败。
 * 所以先用 sh 把常见安装位补进 PATH，再 exec——这样 node 和 desk 都能解析，
 * 而 /bin/sh 是绝对路径，正好符合 nsh 「精确名或绝对路径」的授权约束。
 */
const START_SCRIPT = [
  'PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"',
  "export PATH",
  "if ! command -v desk >/dev/null 2>&1; then",
  '  echo "找不到 desk 命令：请先在终端安装命令行（npm i -g @fde2e/desk）"',
  "  exit 127",
  "fi",
  "exec desk up",
].join("\n");

function spawnDeskUp(): ReturnType<typeof process.spawn> {
  return process.spawn("/bin/sh", ["-c", START_SCRIPT], { lines: true, stdin: "null" });
}

export function startService(): void {
  if (service !== null) return;
  serviceLines.set([]);
  serviceRunning.set(true);
  const push = (line: string): void => {
    serviceLines.set(serviceLines().slice(-60).concat([line]));
  };
  try {
    const child = spawnDeskUp();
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
    push("终端里安装命令行后重试：npm i -g @fde2e/desk");
  }
}

export function stopService(): void {
  if (service === null) return;
  service.kill();
  service = null;
  serviceRunning.set(false);
}

/**
 * 重启生效：先请系统拉起同一个应用包的新实例，再退出当前实例。
 *
 * nsh 没有 Application.restart，所以用 `open -n <bundle>` 显式重开：
 * - 用包路径而不是应用名，避免同名歧义；
 * - `open` 只是把启动请求交给 LaunchServices 就返回，新实例的启动与
 *   本实例退出并行发生，不会出现「退了没起来」。
 */
export async function restartApp(): Promise<void> {
  const bundle = Permissions.appBundlePath();
  console.log("[onboarding] 重启：bundle=" + (bundle === "" ? "(不在应用包内)" : bundle));
  if (bundle !== "") {
    try {
      await process.run("/usr/bin/open", ["-n", bundle]);
    } catch (error) {
      console.log("[onboarding] 拉起新实例失败：" + String(error));
    }
  }
  process.exit(0);
}

/** 启动时恢复上次的"已提交"集合，并读取设备注册信息。 */
export async function bootstrap(): Promise<void> {
  const snapshot = readProbe();
  // 自检旁证：日志系统不落盘时，用文件记录"JS 跑到这了 + 探针真值"
  try {
    const dir = process.dataDir;
    if (dir !== null) {
      await fs.writeFile(
        dir + "/boot.txt",
        new Date().toISOString() +
          " accessibility=" + snapshot.accessibility +
          " screenRecording=" + snapshot.screenRecording +
          " inputMonitoring=" + snapshot.inputMonitoring,
      );
    }
  } catch (error) {
    // 标记失败不阻断流程
  }
  console.log(
    "[onboarding] 探针 accessibility=" + snapshot.accessibility +
      " screenRecording=" + snapshot.screenRecording +
      " inputMonitoring=" + snapshot.inputMonitoring,
  );
  const asStrings = (value: unknown): string[] =>
    Array.isArray(value) ? value.filter((item: unknown): item is string => typeof item === "string") : [];

  const path = stateFile();
  if (path !== null) {
    try {
      const text = await fs.readFile(path, "utf8");
      const parsed = JSON.parse(text);
      if (parsed !== null) {
        submitted.set(asStrings(parsed.submitted));
      }
    } catch {
      // 首次运行没有状态文件。
    }
  }

  await loadDevice();
  restoring.set(false);
  startProbePolling();

  // 还有主步骤没着落时，把当前指向它的引导位置记下来；
  // 窗口由界面层在 bootstrap 之后打开（见 src/coach-window.tsx）。
  const pending = nextStepId(snapshot, submitted());
  if (pending !== null) {
    coachStep.set(pending);
    console.log("[onboarding] 待引导：" + pending);
  }
  console.log(
    "[onboarding] 已提交=" + JSON.stringify(submitted()) +
      " 已注册=" + (device() !== null) +
      " 就绪=" + (probe().accessibility && probe().screenRecording),
  );
}