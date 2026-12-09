// 系统与文件的副作用集中在这里，界面只做呈现。
//
// 探针是同步 Rust 调用（微秒级），所以"读一次"很便宜；界面在窗口重新获得
// 焦点时重新读一次，用户从系统设置切回来就能立刻看到最新状态。

import { signal } from "nsh";
import { nextStepId, prunedSubmitted } from "./model";
import { DEFAULT_POLICY, cycleAdmission, migratePolicy, toEnv } from "./codec-policy";
import type { Admission, CodecId, LaneOffer, Policy } from "./codec-policy";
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
/** 服务是否在运行——以系统实况为准，不只看本应用是否持有子进程。 */
export const serviceRunning = signal(false);
/** 有另一个实例（终端 desk up、LaunchAgent、上次没停干净的应用）在跑。 */
export const serviceExternal = signal(false);
/** 宿主当前真正对外提供的 lane（含承载方式），来自服务的 /codecs；服务没跑时为空。 */
export const offeredLanes = signal<LaneOffer[]>([]);

export interface KernelVersion {
  version: string;
  commit: string;
  builtAt: string;
}

/** 正在运行的内核版本（桥自报）；服务没跑时为 null。 */
export const runningKernel = signal<KernelVersion | null>(null);
export const codecPolicy = signal<Policy>({ ...DEFAULT_POLICY });
export const restoring = signal(true);

/** 重新读探针；窗口重新获得焦点、或用户点"重新检测"时调用。 */
export function refreshProbe(): void {
  probe.set(readProbe());
}

const CODEC_POLICY_FILE = "/codecs.json";

function codecPolicyFile(): string | null {
  const dir = process.dataDir;
  return dir === null ? null : dir + CODEC_POLICY_FILE;
}

/** 读出用户上次保存的编码档位；读不到就用默认（全部自动）。 */
export async function loadCodecPolicy(): Promise<void> {
  const file = codecPolicyFile();
  if (file === null) return;
  try {
    const raw = JSON.parse(await fs.readFile(file, "utf8")) as unknown;
    codecPolicy.set(migratePolicy(raw));
  } catch { /* 首次运行没有这个文件 */ }
}

/** 切到下一档并立即落盘：策略只影响下次启动，所以不做重启提示。 */
export async function cycleCodec(id: CodecId): Promise<void> {
  const next = { ...codecPolicy() };
  next[id] = cycleAdmission(next[id]);
  codecPolicy.set(next);
  const file = codecPolicyFile();
  if (file === null) return;
  try {
    await fs.writeFile(file, JSON.stringify(next, null, 2) + "\n");
  } catch (error) {
    console.log("[codecs] 保存失败：" + String(error));
  }
}

/** 当前档位对应的环境变量，注入到 desk up 的 shell 前缀里。 */
function codecEnvPrefix(): string {
  const env = toEnv(codecPolicy());
  return "DESK_CODEC=" + JSON.stringify(env.DESK_CODEC) + " DESK_RTC_FORCE_CODECS=" + JSON.stringify(env.DESK_RTC_FORCE_CODECS) + " ";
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
function startScript(): string {
  return [
    'PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"',
    "export PATH",
    "if ! command -v desk >/dev/null 2>&1; then",
    '  echo "找不到 desk 命令：请先在终端安装命令行（npm i -g @fde2e/desk）"',
    "  exit 127",
    "fi",
    // 编码档位只能在这里注入：nsh 的 spawn 不覆盖子进程环境，而 sh 前缀是普通 shell 语法。
    "exec " + codecEnvPrefix() + "desk up",
  ].join("\n");
}

function spawnDeskUp(): ReturnType<typeof process.spawn> {
  return process.spawn("/bin/sh", ["-c", startScript()], { lines: true, stdin: "null" });
}

/**
 * 以系统实况刷新服务状态。
 *
 * 只看「本应用有没有子进程」是不够的：终端里 desk up -d、LaunchAgent、或上一次没停干净
 * 的实例都会让设备仍然在线，而界面却显示未启动。这里同时看进程与 pid 文件，并把
 * 「有实例在跑但不是本应用拉起的」单独标出来，用户才知道该点停止还是去终端处理。
 */
export async function refreshServiceState(): Promise<void> {
  const script = [
    'PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"',
    "export PATH",
    "pgrep -f '[d]esk.js up' >/dev/null 2>&1 && echo AGENT_RUNNING || echo AGENT_STOPPED",
    'if [ -f "$HOME/.local/state/fde2e-desk/agent.pid" ]; then echo PID_FILE; fi',
  ].join("\n");
  let running = false;
  let pidFile = false;
  try {
    const output = await process.run("/bin/sh", ["-c", script]);
    const stdout = String(output.stdout ?? "");
    running = stdout.includes("AGENT_RUNNING");
    pidFile = stdout.includes("PID_FILE");
  } catch (error) {
    console.log("[service] 探测失败：" + String(error));
  }
  const owned = service !== null;
  serviceRunning.set(owned || running);
  serviceExternal.set(!owned && running && pidFile);
}

/** 读服务实际对外提供的 lane（桥的 /codecs）；服务没跑就保持空。 */
export async function refreshOfferedLanes(): Promise<void> {
  const script = [
    'PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"',
    "export PATH",
    "PORT=$(ps -eo command | grep '[d]esk-rtc --engine-port' | head -1 | sed -E 's/.*--listen[ =]([^ ]+).*/\\1/')",
    'if [ -n "$PORT" ]; then curl -s --noproxy "*" -m 2 "http://127.0.0.1:${PORT##*:}/codecs"; echo; curl -s --noproxy "*" -m 2 "http://127.0.0.1:${PORT##*:}/version"; fi',
  ].join("\n");
  try {
    const output = await process.run("/bin/sh", ["-c", script]);
    const raw = String(output.stdout ?? "");
    // 一次 shell 调用取两个端点，输出是"JSON 换行 JSON"：拆开分别解析，任一缺失都不影响另一个。
    const chunks = raw.split(/\n(?=\{)/).map((part) => part.trim()).filter(Boolean);
    const parsed = chunks.map((chunk) => { try { return JSON.parse(chunk) as Record<string, unknown>; } catch { return null; } });
    const version = parsed.find((item) => item !== null && typeof item.version === "string") as
      | { version: string; commit?: unknown; builtAt?: unknown }
      | undefined;
    runningKernel.set(version === undefined ? null : {
      version: version.version,
      commit: typeof version.commit === "string" ? version.commit : "unknown",
      builtAt: typeof version.builtAt === "string" ? version.builtAt : "unknown",
    });
    const body = (parsed.find((item) => item !== null && (item.lanes !== undefined || item.codecs !== undefined)) ?? {}) as { codecs?: unknown; lanes?: unknown };
    if (Array.isArray(body.lanes)) {
      const lanes = body.lanes
        .filter((lane): lane is { codec?: unknown; hardware?: unknown } => lane !== null && typeof lane === "object")
        .filter((lane) => typeof lane.codec === "string")
        .map((lane) => ({ codec: String(lane.codec), hardware: lane.hardware === true }));
      offeredLanes.set(lanes);
      return;
    }
    // 老版本桥只报 codecs 名字，没有承载方式：此时不猜，交给界面显示"未确认"。
    const list = Array.isArray(body.codecs) ? body.codecs.filter((codec): codec is string => typeof codec === "string") : [];
    offeredLanes.set(list.map((codec) => ({ codec, hardware: null })));
  } catch {
    offeredLanes.set([]);
  }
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

/**
 * 停止服务。
 *
 * 先杀本应用持有的子进程，再执行 desk down：只杀子进程会留下 agent 拉起的 detach 形态
 * 与外部实例，那正是「界面显示已停止、设备却还在线」的来源。
 */
export function stopService(): void {
  if (service !== null) {
    service.kill();
    service = null;
  }
  const script = [
    'PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"',
    "export PATH",
    "command -v desk >/dev/null 2>&1 && desk down >/dev/null 2>&1",
    "exit 0",
  ].join("\n");
  void process.run("/bin/sh", ["-c", script]).catch(() => {});
  serviceRunning.set(false);
  serviceExternal.set(false);
  offeredLanes.set([]);
  runningKernel.set(null);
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