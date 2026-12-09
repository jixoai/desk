import { effect, mount, Text, View } from "nsh";
import { Application, Window, Tray } from "nsh/desktop";
import { Button } from "nsh/base";
import {
  MAIN_STEPS,
  STEP_META,
  allGranted,
  allResolved,
  inputMonitoringGranted,
  needsRestart,
  nextStepId,
  stepState,
} from "./src/model";
import type { PermissionId, StepState } from "./src/model";
import { closeCoachWindow, openCoachWindow } from "./src/coach-window";
import {
  bootstrap,
  codecPolicy,
  cycleCodec,
  device,
  loadCodecPolicy,
  offeredLanes,
  runningKernel,
  openPane,
  probe,
  recheckAfterRestart,
  refreshOfferedLanes,
  refreshProbe,
  refreshServiceState,
  requestPermission,
  resetPermissions,
  restartApp,
  restoring,
  revealApp,
  serviceExternal,
  serviceLines,
  serviceRunning,
  startService,
  stopService,
  submitted,
} from "./src/shell";
import { CodecChips } from "./src/CodecChips";
import { laneStates } from "./src/codec-policy";

// 状态要有颜色语义：一眼能分辨"已生效 / 等重启 / 还没做"。
// 全灰的芯片等于没有信息。
const CHIP: Record<StepState, { label: string; box: string; text: string; dot: string }> = {
  granted: { label: "已授权", box: "bg-emerald-950", text: "text-emerald-300", dot: "bg-emerald-400" },
  submitted: { label: "待重启生效", box: "bg-amber-950", text: "text-amber-300", dot: "bg-amber-400" },
  pending: { label: "待授权", box: "bg-muted", text: "text-muted-foreground", dot: "bg-muted-foreground" },
};

function openUrl(url: string): void {
  void process.run("/usr/bin/open", [url]);
}

/** 主按钮：实心。Button 自身没有外观，外观由里面的 View 负责。 */
function PrimaryButton(props: { label: string; onPress: () => void }) {
  return (
    <Button onPress={props.onPress}>
      <View class="px-4 py-2.5 rounded-lg bg-primary">
        <Text class="text-sm font-medium text-primary-foreground">{props.label}</Text>
      </View>
    </Button>
  );
}

/** 次按钮：描边。 */
function SecondaryButton(props: { label: string; onPress: () => void }) {
  return (
    <Button onPress={props.onPress}>
      <View class="px-4 py-2.5 rounded-lg border border-border">
        <Text class="text-sm text-foreground">{props.label}</Text>
      </View>
    </Button>
  );
}

function StatusChip(props: { state: StepState }) {
  return (
    <View class={"px-2.5 py-1 rounded-md " + CHIP[props.state].box}>
      <Text class={"text-xs " + CHIP[props.state].text}>{CHIP[props.state].label}</Text>
    </View>
  );
}

function StepRow(props: { id: PermissionId; onPress: () => void }) {
  const state = (): StepState => stepState(probe(), submitted(), props.id);
  const meta = STEP_META[props.id];
  return (
    <Button onPress={props.onPress}>
      <View class="flex flex-row items-center gap-4 p-4 rounded-xl border border-border bg-card">
        <View class={"w-2.5 h-2.5 rounded-full " + CHIP[state()].dot} />
        <View class="flex flex-col flex-1 gap-1">
          <Text class="text-sm font-medium text-foreground">{meta.title}</Text>
          <Text class="text-xs text-muted-foreground">{meta.what}</Text>
        </View>
        <StatusChip state={state()} />
        <Text class="text-xs text-muted-foreground">{state() === "granted" ? "查看 ›" : "去设置 ›"}</Text>
      </View>
    </Button>
  );
}

function Header() {
  const configured = (): boolean => device() !== null;
  return (
    <View class="flex flex-row items-center gap-3">
      <View class="w-9 h-9 rounded-xl bg-primary items-center justify-center">
        <Text class="text-base font-semibold text-primary-foreground">d</Text>
      </View>
      <View class="flex flex-col">
        <Text class="text-base font-semibold text-foreground">fde2e desk</Text>
        <Text class="text-xs text-muted-foreground">用浏览器远程控制这台 Mac</Text>
      </View>
      <View class="flex-1" />
      <View class="px-2.5 py-1 rounded-md bg-muted">
        <Text class="text-xs text-muted-foreground">{configured() ? "已注册设备" : "未注册"}</Text>
      </View>
    </View>
  );
}

function Wizard() {
  const current = (): PermissionId | null => nextStepId(probe(), submitted());
  const resolved = (): boolean => allResolved(probe(), submitted());
  const restart = (): boolean => needsRestart(probe(), submitted());
  // 待生效（已提交但探针还没看见）的那几项，用名字说清，别讲"新授权"这种含糊话
  const pendingTitles = (): string =>
    MAIN_STEPS.filter((id) => stepState(probe(), submitted(), id) === "submitted")
      .map((id) => STEP_META[id].title)
      .join("、");

  const grant = (id: PermissionId): void => {
    requestPermission(id);
    openCoachWindow();
  };

  // "重启后再检测"不能只是重读探针：重启后仍未生效时，要把该项退回待授权，
  // 否则流程卡死在"还差重启一次"，引导也不会再出现。
  const recheck = async (): Promise<void> => {
    await recheckAfterRestart();
    if (nextStepId(probe(), submitted()) !== null) openCoachWindow();
  };

  return (
    <View class="flex flex-col gap-5">
      <View class="flex flex-col gap-2">
        <Text class="text-2xl font-semibold text-foreground">
          {resolved() ? "还差重启一次" : "完成两步系统授权"}
        </Text>
        <Text class="text-sm text-muted-foreground">
          {resolved()
            ? pendingTitles() + " 的授权已提交，但 macOS 要在应用重启后才生效。"
            : "屏幕画面与远程操作分别需要一项系统权限。勾完后重启一次即可。"}
        </Text>
      </View>

      {/* 不放进度条：0% 时它只是一条横线，会被当成分割线；进度由每行的状态芯片表达。 */}

      <View class="flex flex-col gap-3">
        {MAIN_STEPS.map((id) => (
          <StepRow id={id} onPress={() => { grant(id); }} />
        ))}
      </View>

      {current() !== null ? (
        <View class="flex flex-col gap-4 p-5 rounded-xl border border-border bg-card">
          <View class="flex flex-col gap-2">
            <Text class="text-sm font-medium text-foreground">为什么需要{STEP_META[current() as PermissionId].title}</Text>
            <Text class="text-sm text-muted-foreground">{STEP_META[current() as PermissionId].why}</Text>
          </View>
          {/* 实机结论：主动请求过的应用不一定出现在列表里，用户会找不到可勾的开关。
              所以必须把"列表里有 / 没有"两条路径都写清楚，不能假设它已自动出现。 */}
          <View class="flex flex-col gap-2 p-3 rounded-lg bg-muted">
            <Text class="text-xs font-medium text-foreground">列表里已经有 fde2e desk：打开它右边的开关。</Text>
            <View class="h-px bg-border" />
            <Text class="text-xs font-medium text-foreground">列表里没有它（最常见）：</Text>
            <Text class="text-xs text-muted-foreground">
              · 点列表下方的「＋」，选择「应用程序」里的 fde2e desk；
            </Text>
            <Text class="text-xs text-muted-foreground">
              · 或者点「在访达中显示」，把访达里的 fde2e desk 直接拖进列表。
            </Text>
          </View>
          <Text class="text-xs text-muted-foreground">
            点「打开系统设置」后会浮出一张引导卡，停在系统设置上方、不抢焦点；勾上后它会自己变绿。
          </Text>
          <View class="flex flex-row gap-2">
            <PrimaryButton label="打开系统设置" onPress={() => { grant(current() as PermissionId); }} />
            <SecondaryButton label="在访达中显示" onPress={() => { void revealApp(); }} />
            <SecondaryButton label="重新检测" onPress={() => { refreshProbe(); }} />
          </View>
        </View>
      ) : null}

      {resolved() && restart() ? (
        <View class="flex flex-col gap-4 p-5 rounded-xl border border-border bg-card">
          <View class="flex flex-col gap-2">
            <Text class="text-sm font-medium text-foreground">重启 fde2e desk 生效</Text>
            <Text class="text-sm text-muted-foreground">
              已提交的授权在重启前探针看不见，所以这里不会假装已授权。重启后会自动复检。
            </Text>
            <Text class="text-xs text-muted-foreground">
              若重启后仍未生效，多半是系统里那条记录绑的还是旧版本应用的签名：开关看着是开的，
              探针却读不到。点下面的「重置授权记录」清掉它，再重新勾一次即可。
            </Text>
          </View>
          <View class="flex flex-row gap-2">
            <PrimaryButton label="退出并重新打开" onPress={() => { void restartApp(); }} />
            <SecondaryButton label="重启后再检测" onPress={() => { void recheck(); }} />
            <SecondaryButton label="重置授权记录" onPress={() => { void resetPermissions(); }} />
          </View>
        </View>
      ) : null}

      <View class="flex flex-row items-center gap-3 p-4 rounded-xl border border-border">
        <View class={"w-2.5 h-2.5 rounded-full " + (inputMonitoringGranted(probe()) ? "bg-primary" : "bg-muted-foreground")} />
        <View class="flex flex-col flex-1 gap-1">
          <View class="flex flex-row items-center gap-2">
            <Text class="text-sm text-muted-foreground">输入监控</Text>
            <View class="px-1.5 py-0.5 rounded bg-muted">
              <Text class="text-xs text-muted-foreground">可选</Text>
            </View>
          </View>
          <Text class="text-xs text-muted-foreground">
            {inputMonitoringGranted(probe()) ? "已随面板授权，快捷键捕获可用。" : "未开启不影响远程操作，只是本机快捷键捕获不可用。"}
          </Text>
        </View>
        <SecondaryButton label="去设置" onPress={() => { openPane("input_monitoring"); }} />
      </View>
    </View>
  );
}

function Ready() {
  const info = (): ReturnType<typeof device> => device();
  const running = (): boolean => serviceRunning();
  const lines = (): string[] => serviceLines();
  // 内核版本来自桥的自报，而不是应用自己以为的版本：两者不一致时才是真问题。
  const kernelLabel = (): string => {
    const kernel = runningKernel();
    // 内核是「服务端在跑的版本」，服务没跑就没有值，显示占位而不是状态词。
    if (kernel === null) return running() ? "读取中…" : "—";
    const commit = kernel.commit === "unknown" ? "" : " · " + kernel.commit;
    return kernel.version + commit;
  };
  // 标题跟随真实状态，避免「已就绪」和「服务没跑」同时出现在一屏。
  const headline = (): string => {
    if (running()) return "这台 Mac 可以被接管";
    if (serviceExternal()) return "有实例在运行，但不受本窗口管理";
    return "这台 Mac 已就绪";
  };
  const subline = (): string => {
    if (running()) return "服务已交给系统托管：关掉窗口也在线，浏览器直接用控制地址接管。";
    if (serviceExternal()) return "设备当前在线，但那个实例是手动起的。先停掉它，再从这里统一管理。";
    return "权限已确认。启动本机服务后，用浏览器打开控制地址即可接管。";
  };

  const viewerHost = (): string => {
    const current = info();
    return current !== null && current.viewerHost !== undefined ? current.viewerHost : "";
  };

  return (
    <View class="flex flex-col gap-5">
      <View class="flex flex-col gap-2">
        <Text class="text-2xl font-semibold text-foreground">{headline()}</Text>
        <Text class="text-sm text-muted-foreground">{subline()}</Text>
      </View>

      <View class="flex flex-col gap-3 p-5 rounded-xl border border-border bg-card">
        <View class="flex flex-row items-center justify-between">
          <Text class="text-xs text-muted-foreground">设备</Text>
          <Text class="text-sm text-foreground">{info() !== null && info()!.name !== undefined ? info()!.name! : "未注册"}</Text>
        </View>
        <View class="flex flex-row items-center justify-between">
          <Text class="text-xs text-muted-foreground">内核</Text>
          <Text class="text-sm text-foreground">{kernelLabel()}</Text>
        </View>
        <View class="flex flex-row items-center justify-between">
          <Text class="text-xs text-muted-foreground">控制地址</Text>
          <Text class="text-sm text-foreground">{viewerHost() === "" ? "注册后生成" : viewerHost()}</Text>
        </View>
      </View>

      {serviceExternal() ? (
        <View class="flex flex-row items-start gap-2 p-3 rounded-lg border border-amber-900 bg-amber-950/40">
          <Text class="text-xs leading-5 text-amber-300">
            有手动启动的实例在运行（终端 desk up -d 或上次没停干净），它不受系统托管。要在本窗口统一管理，先停掉它再点启动。
          </Text>
        </View>
      ) : null}

      <CodecChips
        policy={codecPolicy}
        states={() => laneStates(codecPolicy(), offeredLanes(), running())}
        onCycle={(id) => { void cycleCodec(id); }}
      />

      <View class="flex flex-row gap-2">
        {running() ? (
          <PrimaryButton label="停止并取消自启" onPress={() => { stopService(); }} />
        ) : (
          <PrimaryButton label="启动本机服务" onPress={() => { startService(); }} />
        )}
        <SecondaryButton
          label="打开控制台"
          onPress={() => {
            const url = viewerHost();
            if (url !== "") openUrl(url);
          }}
        />
        <SecondaryButton label="重新检测权限" onPress={() => { refreshProbe(); }} />
      </View>

      {lines().length > 0 ? (
        <View class="flex flex-col gap-1 p-4 rounded-xl border border-border bg-card">
          {lines().slice(-8).map((line) => (
            <Text class="text-xs text-muted-foreground">{line}</Text>
          ))}
        </View>
      ) : null}

      <Text class="text-xs text-muted-foreground">
        服务交给系统托管：关闭窗口不会停止服务，崩溃会自动重启，登录后自动运行。
      </Text>
    </View>
  );
}

function App() {
  const ready = (): boolean => allGranted(probe());
  // 服务状态以系统实况为准，所以定时重读：外部实例启停、桥重启都能反映出来。
  effect(() => {
    let timer: ReturnType<typeof setInterval> | undefined;
    void loadCodecPolicy().then(() => {
      const tick = (): void => {
        void refreshServiceState();
        void refreshOfferedLanes();
      };
      tick();
      timer = setInterval(tick, 4000);
    });
    return () => { if (timer !== undefined) clearInterval(timer); };
  });
  return (
    <View class="flex-1 bg-background items-center justify-center p-8">
      <View class="flex flex-col gap-6 w-full" style={{ maxWidth: 720 }}>
        <Header />
        {restoring() ? (
          <Text class="text-sm text-muted-foreground">正在检查系统权限…</Text>
        ) : ready() ? (
          <Ready />
        ) : (
          <Wizard />
        )}
      </View>
    </View>
  );
}

void bootstrap().then(() => {
  if (nextStepId(probe(), submitted()) !== null) openCoachWindow();
});

/**
 * 常驻菜单栏：关掉窗口不等于关掉设备。
 *
 * 被控端要在浏览器随时能接管，窗口只是「查看与控制这台 Mac」的入口。窗口关闭时
 * 结束进程会让设备掉线，所以退出方式是显式的：托盘常驻，用户主动选「退出」才结束。
 * 服务的启停也不由这个进程的生死决定——它交给 launchd，应用退出服务照旧在跑。
 */
function trayTitle(): string {
  if (serviceRunning()) return "在线";
  if (serviceExternal()) return "无主实例";
  return "未启动";
}

function showMainWindow(): void {
  const ref = Window.get("main");
  if (ref === null) return;
  ref.show();
  ref.focus();
}

function mainWindowVisible(): boolean {
  const ref = Window.get("main");
  if (ref === null) return false;
  const state = ref.state();
  return state !== null && state.visible === true;
}

mount(() => (
  <Window
    id="main"
    defaultSize={{ width: 860, height: 700 }}
    defaultPosition="center"
    onFocusChange={(event) => { if (event.focused) refreshProbe(); }}
  >
    <App />
  </Window>
));

// 托盘在 mount 之后才装：effect 在首次渲染前就跑，那时 NSApplication 还没起来，
// NSStatusBar 写不进去，图标不会出现。
Application.setQuitMode("explicit");
Tray.set({
  tooltip: "fde2e desk",
  title: [{ text: "fde2e desk" }],
  menu: [
    { label: "打开窗口", onSelect: showMainWindow },
    { type: "separator" },
    { label: "退出", role: "quit" },
  ],
  onClick: () => { if (!mainWindowVisible()) showMainWindow(); },
});
