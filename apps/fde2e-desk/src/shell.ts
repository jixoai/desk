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

const ENGINE_PERMISSIONS_FILE = "/engine-permissions.json";

/**
 * 权限的归属是 desk-engine.app（dev.fde2e.engine），不是本应用。
 *
 * desk-engine.app 把 TCC 探针每秒写到 ${dataDir}/engine-permissions.json；本应用
 * 读这份快照，而不是问自己的 AXIsProcessTrusted（后者只会得到 false，因为权限
 * 从来不属于 fde2e desk.app）。
 */
export function parseEngineProbe(raw: string | null): Probe | null {
  if (raw === null || raw.trim() === "") return null;
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    return {
      accessibility: parsed.accessibility === true,
      screenRecording: parsed.screenRecording === true,
      inputMonitoring: typeof parsed.inputMonitoring === "number" ? parsed.inputMonitoring : 2,
    };
  } catch {
    return null;
  }
}

// desk-engine.app 与 agent 共用的状态目录（XDG_STATE_HOME 默认 ~/.local/state/fde2e-desk）；
// nsh 运行时没有 node:fs，探测文件内容由异步刷新路径（refreshProbe）用 process.run 读取。
let cachedEngineProbe: Probe | null = null;

export function readProbe(): Probe {
  if (cachedEngineProbe !== null) return cachedEngineProbe;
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

/**
 * 从 desk-engine.app 的权限快照刷新探针（异步，只用 process.run）。
 * 权限归 dev.fde2e.engine，本应用自己的 TCC 探针只作兜底。
 */
export async function refreshProbe(): Promise<void> {
  try {
    const file = os.homedir() + "/.local/state/fde2e-desk" + ENGINE_PERMISSIONS_FILE;
    const output = await process.run("/bin/cat", [file]);
    const parsed = parseEngineProbe(String(output.stdout ?? ""));
    if (parsed !== null) {
      cachedEngineProbe = parsed;
      probe.set(parsed);
      return;
    }
  } catch { /* fall back to local probe */ }
  probe.set({
    accessibility: Permissions.accessibility(),
    screenRecording: Permissions.screenRecording(),
    inputMonitoring: Permissions.inputMonitoring(),
  });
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
  // 策略写在服务定义里（plist 的 EnvironmentVariables），所以改了就要同步一次；
  // 服务在跑时这一步等于重启守护进程，否则下次安装时才生效。
  if (serviceRunning()) applyServiceConfig();
}

/**
 * 编码策略作为环境变量交给 `desk service install`：由它写进 LaunchAgent 的
 * EnvironmentVariables，守护进程启动时才读得到。
 *
 * 必须用 `export` 而不是把赋值拼在 `exec` 后面：`exec VAR=value cmd` 在 sh 里
 * 会把 `VAR=value` 当成要执行的命令名，直接 "not found"，命令根本不会跑。
 */
function codecEnvExports(): string[] {
  const env = toEnv(codecPolicy());
  // 不要 JSON.stringify：它编码的是 JS 字面量，会带上引号。这两条既要作为 shell 命令
  // 执行，也要被写进 LaunchAgent 的 EnvironmentVariables——plist 里存的就是原样字符串，
  // launchd 不会削引号，于是 DESK_CODEC 真实内容变成 "hevc,h264"（含引号），
  // 引擎把它当 codec 名解析，直接报 Invalid codec。环境变量的值本来就不需要引号。
  return [
    'export DESK_CODEC=' + env.DESK_CODEC,
    'export DESK_RTC_FORCE_CODECS=' + env.DESK_RTC_FORCE_CODECS,
  ];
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

/** desk-engine.app 所在路径（授权列表里显示的是 desk-engine，不是 fde2e desk）。 */
export function engineBundlePath(): string {
  // 安装位置固定为 /Applications（install-engine-app.sh 的默认落点）。
  return "/Applications/desk-engine.app";
}

/**
 * 请求某项授权：先让系统弹出授权对话框（并把本应用登记进隐私列表），
 * 再深链到对应面板，最后记下「已提交」让流程继续。
 *
 * 关键：macOS 只把**主动请求过**的应用列进隐私面板。不请求直接开面板，
 * 用户在里面找不到本应用，也就无从勾选——这是先前的真实故障。
 */
export function requestPermission(id: string): void {
  // 让 desk-engine.app 主动请求（系统才会把 dev.fde2e.engine 列进隐私面板）；
  // 本应用自己的 TCC 请求没有意义，权限不归它。
  const kind = id === "accessibility" ? "accessibility" : "screen";
  void process.run("/usr/bin/open", ["-g", "-n", "-a", engineBundlePath() || "/Applications/desk-engine.app", "--args", "--request-permission", kind])
    .catch((error) => { console.log("[onboarding] 系统授权请求失败：" + String(error)); });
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
    // 权限记在 dev.fde2e.engine 名下：只重置它，不动本应用的记录。
    const output = await process.run("/bin/sh", ["-c", [
      "ok=0",
      "for svc in ScreenCapture Accessibility ListenEvent; do",
      "  /usr/bin/tccutil reset $svc dev.fde2e.engine >/dev/null 2>&1 || ok=1",
      "done",
      "pkill -f 'desk-engine.app/Contents/MacOS/desk-engine' >/dev/null 2>&1 || true",
      "exit $ok",
    ].join("\n")]);
    ok = String(output.stdout ?? "") !== "1";
  } catch (error) {
    console.log("[onboarding] 重置授权记录失败：" + String(error));
  }
  submitted.set([]);
  await persistState();
  await refreshProbe();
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
  const bundle = engineBundlePath();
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
    void refreshProbe().then(() => {
      const current = probe();
      const step = coachStep();
      if (step !== null) {
        const done = step === "accessibility" ? current.accessibility : current.screenRecording;
        if (done) coachStep.set(null);
      }
    });
  }, 1500);
}

// 守护进程由 launchd 拥有：应用不再 spawn 前台子进程，只下命令、读状态。
//
// 为什么必须这样：把服务当应用子进程，就只能用 ps/kill 猜状态，而「停止」与「启动」
// 之间天然存在竞态——上一次 down 还没走完就点启动，新起的进程会被同一次 down 顺手杀掉，
// 表现为「点了停止后再也起不来」。launchd 成为唯一所有者后 KeepAlive 负责崩溃拉起，
// 应用退出不影响服务，两个动作也由 launchd 串行执行。
const SERVICE_LABEL = 'com.fde2e.desk';

/** 把常见安装位补进 PATH 再执行 desk（GUI 进程继承的 PATH 里没有 node / desk）。 */
function deskScript(body: string): string {
  return [
    'PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"',
    'export PATH',
    'if ! command -v desk >/dev/null 2>&1; then',
    '  echo "找不到 desk 命令：请先在终端安装命令行（npm i -g @fde2e/desk）"',
    '  exit 127',
    'fi',
    ...codecEnvExports(),
    'exec desk ' + body,
  ].join('\n');
}

function pushLine(line: string): void {
  serviceLines.set(serviceLines().slice(-60).concat([line]));
}

function reportRun(output: { stdout?: unknown; stderr?: unknown }): void {
  const text = (String(output.stdout ?? '') + String(output.stderr ?? '')).trim();
  for (const line of text.split('\n').filter(Boolean).slice(-6)) pushLine(line);
}

/**
 * 以 launchd 为准刷新服务状态。
 *
 * 读 launchctl 而不是 ps：ps 只能说明「有个进程长得像」，launchd 才知道这个标签有没有
 * 加载、pid 与上次退出码是多少——这才是服务状态的唯一真源。
 */
export async function refreshServiceState(): Promise<void> {
  try {
    // 为什么用 launchctl list 而不是 `launchctl print gui/<uid>/<label>`：
    // LaunchAgent 建在 Aqua 会话里，print 的 gui 域会回「Domain does not support
    // specified action」（125），看起来像没装，实际是查错了域。list <label> 只要标签
    // 在 launchd 里就成功，是这里唯一可靠的判据；PID 列再区分「加载了」与「进程活着」。
    const output = await process.run('/bin/sh', ['-c', [
      'PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"',
      'export PATH',
      'launchctl list ' + SERVICE_LABEL + ' 2>/dev/null || exit 0',
    ].join('\n')]);
    const stdout = String(output.stdout ?? '');
    if (stdout.trim() === '') {
      // 标签不在 launchd 里 = 没有受管实例。手动的 desk up -d 仍可能在线，但那是
      // 用户自己起的，不该让应用声称「本应用在提供服务」。
      serviceRunning.set(false);
      serviceExternal.set(false);
      return;
    }
    // 输出形如 { "PID" = 1234; ... }：没有 PID 键说明标签在、进程没起来（刚崩或被按需拉起）。
    const pid = /"PID"\s*=\s*(\d+)/.exec(stdout);
    serviceRunning.set(pid !== null);
    // launchd 没在跑、但有进程在提供服务 = 用户手动起的（终端 desk up -d、或上次没停干净）。
    // 这不是「本应用托管」的状态，界面要如实说清楚，否则用户以为关了窗口服务就停了。
    serviceExternal.set(pid === null && await manualInstanceRunning());
  } catch (error) {
    console.log('[service] 探测失败：' + String(error));
    serviceRunning.set(false);
  }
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
        .filter((lane): lane is { codec?: unknown; hardware?: unknown; encoding?: unknown; subscribers?: unknown } => lane !== null && typeof lane === "object")
        .filter((lane) => typeof lane.codec === "string")
        .map((lane) => ({
          codec: String(lane.codec),
          hardware: lane.hardware === true,
          // 老版本桥不报 encoding：给 null，界面按"空闲"显示，不谎称在编码。
          encoding: typeof lane.encoding === "boolean" ? lane.encoding : null,
          // 引擎不报订阅者数（老版本）时给 null：不把"没上报"当成"没人用"。
          subscribers: typeof lane.subscribers === "number" ? lane.subscribers : null,
        }));
      offeredLanes.set(lanes);
      return;
    }
    // 老版本桥只报 codecs 名字，没有承载方式：此时不猜，交给界面显示"未确认"。
    const list = Array.isArray(body.codecs) ? body.codecs.filter((codec): codec is string => typeof codec === "string") : [];
    offeredLanes.set(list.map((codec) => ({ codec, hardware: null, encoding: null, subscribers: null })));
  } catch {
    offeredLanes.set([]);
  }
}

/**
 * 启动服务 = 交给 launchd 托管。
 *
 * 应用不再持有子进程：服务是否活着由 launchd 决定，应用重启或退出都不影响它。
 */
/**
 * 有没有不受 launchd 管辖、但确实在提供服务的实例。
 *
 * 只查进程名不够：relay-engine 可能是残留。这里以「agent 进程 + pid 文件」两条旁证判断，
 * 与 CLI 自己的判定口径保持一致。
 */
async function manualInstanceRunning(): Promise<boolean> {
  try {
    const output = await process.run('/bin/sh', ['-c', [
      'PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"',
      'export PATH',
      "pgrep -f '[d]esk.js up' >/dev/null 2>&1 && echo AGENT || true",
    ].join('\n')]);
    return String(output.stdout ?? '').includes('AGENT');
  } catch {
    return false;
  }
}

export function startService(): void {
  if (serviceRunning()) return;
  pushLine('正在交给 launchd 托管…');
  runServiceInstall('启动失败：');
}

/**
 * 重新写入服务定义（等价于重启守护进程）。
 *
 * 编码策略是服务定义的一部分，所以策略变更也必须走这条路径，否则改了档位
 * 只是改了一个没人读的 JSON 文件。
 */
export function applyServiceConfig(): void {
  pushLine('正在应用配置…');
  runServiceInstall('应用失败：');
}

function runServiceInstall(failureLabel: string): void {
  void process.run('/bin/sh', ['-c', deskScript('service install')])
    .then(async (output) => { reportRun(output); await refreshServiceState(); })
    .catch(async (error) => { pushLine(failureLabel + String(error)); await refreshServiceState(); });
}

/** 停止服务 = 让 launchd 卸载标签并移除自启（不会被自动拉起）。 */
export function stopService(): void {
  pushLine('正在停止…');
  void process.run('/bin/sh', ['-c', deskScript('service uninstall')])
    .then(async (output) => {
      reportRun(output);
      offeredLanes.set([]);
      runningKernel.set(null);
      await refreshServiceState();
    })
    .catch(async (error) => { pushLine('停止失败：' + String(error)); await refreshServiceState(); });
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
  await refreshProbe();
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