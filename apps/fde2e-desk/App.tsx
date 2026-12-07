import { mount, Text, View } from "nsh";
import { Window } from "nsh/desktop";
import { Button, Progress } from "nsh/base";
import {
  MAIN_STEPS,
  STEP_META,
  allGranted,
  allResolved,
  inputMonitoringGranted,
  needsRestart,
  nextStepId,
  progressPercent,
  stepState,
} from "./src/model";
import type { PermissionId, StepState } from "./src/model";
import {
  bootstrap,
  device,
  markSubmitted,
  openPane,
  probe,
  quitApp,
  refreshProbe,
  restoring,
  serviceLines,
  serviceRunning,
  startService,
  stopService,
  submitted,
} from "./src/shell";

const CHIP_LABEL: Record<StepState, string> = {
  granted: "已授权",
  submitted: "待重启生效",
  pending: "待授权",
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
    <View class="px-2.5 py-1 rounded-md bg-muted">
      <Text class="text-xs text-muted-foreground">{CHIP_LABEL[props.state]}</Text>
    </View>
  );
}

function StepRow(props: { id: PermissionId; onPress: () => void }) {
  const state = (): StepState => stepState(probe(), submitted(), props.id);
  const meta = STEP_META[props.id];
  return (
    <Button onPress={props.onPress}>
      <View class="flex flex-row items-center gap-4 p-4 rounded-xl border border-border bg-card">
        <View class={"w-2.5 h-2.5 rounded-full " + (state() === "granted" ? "bg-primary" : "bg-muted-foreground")} />
        <View class="flex flex-col flex-1 gap-1">
          <Text class="text-sm font-medium text-foreground">{meta.title}</Text>
          <Text class="text-xs text-muted-foreground">{meta.what}</Text>
        </View>
        <StatusChip state={state()} />
        <Text class="text-xs text-muted-foreground">{state() === "pending" ? "去设置" : "查看"}</Text>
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
  const percent = (): number => progressPercent(probe(), submitted());

  const grant = (id: PermissionId): void => {
    markSubmitted(id);
    openPane(id);
  };

  return (
    <View class="flex flex-col gap-5">
      <View class="flex flex-col gap-2">
        <Text class="text-2xl font-semibold text-foreground">
          {resolved() ? "还差重启一次" : "完成两步系统授权"}
        </Text>
        <Text class="text-sm text-muted-foreground">
          {resolved()
            ? "新授权已就位。macOS 在应用重启前看不到它，所以需要重启一次。"
            : "屏幕画面与远程操作分别需要一项系统权限。全部勾完后重启一次即可。"}
        </Text>
      </View>

      <Progress
        value={percent()}
        trackClass="h-1.5 rounded-full bg-muted overflow-hidden"
        indicatorClass="h-1.5 rounded-full bg-primary"
      />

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
          <Text class="text-xs text-muted-foreground">
            在系统设置里勾选「fde2e desk」后回到这里——状态会在窗口重新获得焦点时自动刷新。
          </Text>
          <View class="flex flex-row gap-2">
            <PrimaryButton label="打开系统设置" onPress={() => { grant(current() as PermissionId); }} />
            <SecondaryButton label="已勾选，重新检测" onPress={() => { refreshProbe(); }} />
          </View>
        </View>
      ) : null}

      {resolved() && restart() ? (
        <View class="flex flex-col gap-4 p-5 rounded-xl border border-border bg-card">
          <View class="flex flex-col gap-2">
            <Text class="text-sm font-medium text-foreground">重启 fde2e desk 生效</Text>
            <Text class="text-sm text-muted-foreground">
              已提交的授权在重启前探针看不见，这里不会假装已授权。重启后会自动复检；若仍未生效会再次提示。
            </Text>
          </View>
          <View class="flex flex-row gap-2">
            <PrimaryButton label="退出并重新打开" onPress={() => { quitApp(); }} />
            <SecondaryButton label="我已重启，重新检测" onPress={() => { refreshProbe(); }} />
          </View>
        </View>
      ) : null}

      <View class="flex flex-row items-center gap-3 p-4 rounded-xl border border-border">
        <View class={"w-2.5 h-2.5 rounded-full " + (inputMonitoringGranted(probe()) ? "bg-primary" : "bg-muted-foreground")} />
        <View class="flex flex-col flex-1 gap-1">
          <Text class="text-sm text-foreground">输入监控（可选）</Text>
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
  const viewerHost = (): string => {
    const current = info();
    return current !== null && current.viewerHost !== undefined ? current.viewerHost : "";
  };

  return (
    <View class="flex flex-col gap-5">
      <View class="flex flex-col gap-2">
        <Text class="text-2xl font-semibold text-foreground">这台 Mac 已就绪</Text>
        <Text class="text-sm text-muted-foreground">权限已确认。启动本机服务后，用浏览器打开控制地址即可接管。</Text>
      </View>

      <View class="flex flex-col gap-3 p-5 rounded-xl border border-border bg-card">
        <View class="flex flex-row items-center justify-between">
          <Text class="text-xs text-muted-foreground">设备</Text>
          <Text class="text-sm text-foreground">{info() !== null && info()!.name !== undefined ? info()!.name! : "未注册"}</Text>
        </View>
        <View class="flex flex-row items-center justify-between">
          <Text class="text-xs text-muted-foreground">控制地址</Text>
          <Text class="text-sm text-foreground">{viewerHost() === "" ? "注册后生成" : viewerHost()}</Text>
        </View>
      </View>

      <View class="flex flex-row gap-2">
        {running() ? (
          <PrimaryButton label="停止服务" onPress={() => { stopService(); }} />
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
        本机服务随应用一起退出；需要常驻后台与开机自启，在后续版本里提供。
      </Text>
    </View>
  );
}

function App() {
  const ready = (): boolean => allGranted(probe());
  return (
    <View class="flex-1 bg-background items-center justify-center p-10">
      <View class="flex flex-col gap-8 w-full" style={{ maxWidth: 720 }}>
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

bootstrap();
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
