import { effect, mount, signal, Text, View } from "nsh";
import { Application, Window, Tray } from "nsh/desktop";
import {
  Alert,
  Badge,
  Button,
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
  Empty,
  NativeShell,
  Row,
  Section,
  Spinner,
  text,
} from "./src/ui/solid-glass";
import type { ShellItem } from "./src/ui/solid-glass";
import { StatusBadge, ToneDot } from "./src/ui/status";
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
import { openCoachWindow } from "./src/coach-window";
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
import { PAGES, initialPage, routeFor } from "./src/ui-routing";
import type { PageId } from "./src/ui-routing";
import {
  inputMonitoringPresentation,
  servicePresentation,
  stepPresentation,
} from "./src/ui-state";

// NativeShell 自己的控件文案；不传就会落回英文默认值。
const SHELL_LABELS = {
  collapseSidebar: "收起侧边栏",
  expandSidebar: "展开侧边栏",
  openMenu: "打开菜单",
  closeMenu: "关闭菜单",
  light: "浅色",
  dark: "深色",
  switchToLight: "切换到浅色外观",
  switchToDark: "切换到深色外观",
  more: "更多",
  moreToolbarActions: "更多工具栏操作",
  allPages: "所有页面",
  close: "关闭",
};

function openUrl(url: string): void {
  void process.run("/usr/bin/open", [url]);
}

function DeviceBadge() {
  return (
    <StatusBadge
      tone={() => device() !== null ? "outline" : "secondary"}
      label={() => device() !== null ? "已注册设备" : "未注册"}
    />
  );
}

function ServiceBadge() {
  const view = () => servicePresentation(serviceRunning(), serviceExternal());
  return <StatusBadge dot tone={() => view().badgeTone} label={() => view().label} />;
}

/** 授权步骤卡：整张卡可点，状态由 SG Badge/Dot 表达，不再手写芯片外观。 */
function StepRow(props: { id: PermissionId; onPress: () => void }) {
  const state = (): StepState => stepState(probe(), submitted(), props.id);
  const view = () => stepPresentation(state());
  const meta = STEP_META[props.id];
  return (
    <Card
      onPress={props.onPress}
      accessibilityLabel={meta.title + "：" + view().label}
    >
      <CardContent style={{ flexDirection: "row", alignItems: "center", gap: 12 }}>
        <ToneDot tone={() => view().dot} />
        <View style={{ flex: 1, minWidth: 0, gap: 2 }}>
          <CardTitle>{meta.title}</CardTitle>
          <CardDescription>{meta.what}</CardDescription>
        </View>
        <StatusBadge tone={() => view().badgeTone} label={() => view().label} />
        <Badge tone="outline" label={view().action} />
      </CardContent>
    </Card>
  );
}

function PermissionsPage() {
  const current = (): PermissionId | null => nextStepId(probe(), submitted());
  const resolved = (): boolean => allResolved(probe(), submitted());
  const restart = (): boolean => needsRestart(probe(), submitted());
  const granted = (): boolean => allGranted(probe());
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

  const headline = (): string => {
    if (granted()) return "两项系统授权已完成";
    return resolved() ? "还差重启一次" : "完成两步系统授权";
  };
  const subline = (): string => {
    if (granted()) return "权限已全部生效。可以回到「服务」页启动或查看本机服务。";
    if (resolved()) return pendingTitles() + " 的授权已提交，但 macOS 要在应用重启后才生效。";
    return "屏幕画面与远程操作分别需要一项系统权限。勾完后重启一次即可。";
  };
  const monitoring = () => inputMonitoringPresentation(inputMonitoringGranted(probe()));

  return (
    <View style={{ gap: 20 }}>
      <Section title={headline()} detail={subline()} />

      {/* 不放进度条：0% 时它只是一条横线，会被当成分割线；进度由每行的状态芯片表达。 */}
      <View style={{ gap: 10 }}>
        {MAIN_STEPS.map((id) => (
          <StepRow id={id} onPress={() => { grant(id); }} />
        ))}
      </View>

      {current() !== null ? (
        <Card>
          <CardHeader>
            <CardTitle>为什么需要{STEP_META[current() as PermissionId].title}</CardTitle>
            <CardDescription>{STEP_META[current() as PermissionId].why}</CardDescription>
          </CardHeader>
          <CardContent>
            {/* 实机结论：主动请求过的应用不一定出现在列表里，用户会找不到可勾的开关。
                所以必须把"列表里有 / 没有"两条路径都写清楚，不能假设它已自动出现。 */}
            <Alert
              tone="info"
              title="列表里已经有 desk-engine"
              description="打开它右边的开关。"
            />
            <Alert
              tone="warning"
              title="列表里没有它（最常见）"
              description="点列表下方的「＋」，选择「应用程序」里的 desk-engine；或者点「在访达中显示」，把访达里的 desk-engine 直接拖进列表。"
            />
            <Text style={{ fontSize: 12, lineHeight: 18, color: text.muted() }}>
              点「打开系统设置」后会浮出一张引导卡，停在系统设置上方、不抢焦点；勾上后它会自己变绿。
            </Text>
          </CardContent>
          <CardFooter justify="start">
            <Button variant="primary" label="打开系统设置" onPress={() => { grant(current() as PermissionId); }} />
            <Button variant="outline" label="在访达中显示" onPress={() => { void revealApp(); }} />
            <Button variant="secondary" label="重新检测" onPress={() => { void refreshProbe(); }} />
          </CardFooter>
        </Card>
      ) : null}

      {resolved() && restart() ? (
        <Card>
          <CardHeader>
            <CardTitle>重启 fde2e desk 生效</CardTitle>
            <CardDescription>
              已提交的授权在重启前探针看不见，所以这里不会假装已授权。重启后会自动复检。
            </CardDescription>
          </CardHeader>
          <CardContent>
            <Text style={{ fontSize: 12, lineHeight: 18, color: text.muted() }}>
              权限归 desk-engine（dev.fde2e.engine）所有：勾选后重启 desk-engine 即可生效，
              不需要重启 fde2e desk。若仍读不到，点「重置授权记录」清掉旧签名记录再重新勾选。
            </Text>
          </CardContent>
          <CardFooter justify="start">
            <Button variant="primary" label="退出并重新打开" onPress={() => { void restartApp(); }} />
            <Button variant="outline" label="重启后再检测" onPress={() => { void recheck(); }} />
            <Button variant="secondary" label="重置授权记录" onPress={() => { void resetPermissions(); }} />
          </CardFooter>
        </Card>
      ) : null}

      <Card>
        <CardContent style={{ flexDirection: "row", alignItems: "center", gap: 12 }}>
          <ToneDot tone={() => monitoring().dot} />
          <View style={{ flex: 1, minWidth: 0, gap: 2 }}>
            <View style={{ flexDirection: "row", alignItems: "center", gap: 6 }}>
              <Text style={{ fontSize: 14, fontWeight: "500", color: text.body() }}>{monitoring().label}</Text>
              <Badge tone="outline" label="可选" />
            </View>
            <Text style={{ fontSize: 12, lineHeight: 18, color: text.muted() }}>{monitoring().detail}</Text>
          </View>
          <Button variant="secondary" label="去设置" onPress={() => { openPane("input_monitoring"); }} />
        </CardContent>
      </Card>
    </View>
  );
}

function ServicePage(props: { onOpenPermissions: () => void }) {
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
    <View style={{ gap: 20 }}>
      {!allGranted(probe()) ? (
        <Empty
          icon="lock"
          title="先完成系统授权"
          description="屏幕录制与辅助功能生效后，才能启动本机服务并让浏览器接管这台 Mac。"
          action={<Button variant="primary" label="去授权" onPress={props.onOpenPermissions} />}
        />
      ) : (
        <View style={{ gap: 20 }}>
          <Section title={headline()} detail={subline()} />

      <Card>
        <CardContent style={{ gap: 0 }}>
          <Row label="设备" first>
            <Text style={{ fontSize: 14, color: text.body() }}>
              {info() !== null && info()!.name !== undefined ? info()!.name! : "未注册"}
            </Text>
          </Row>
          <Row label="内核">
            <Text style={{ fontSize: 14, color: text.body() }}>{kernelLabel()}</Text>
          </Row>
          <Row label="控制地址">
            <Text style={{ fontSize: 14, color: text.body() }}>{viewerHost() === "" ? "注册后生成" : viewerHost()}</Text>
          </Row>
        </CardContent>
      </Card>

      {serviceExternal() ? (
        <Alert
          tone="warning"
          title="有手动启动的实例在运行"
          description="终端 desk up -d 或上次没停干净，它不受系统托管。要在本窗口统一管理，先停掉它再点启动。"
        />
      ) : null}

      <CodecChips
        policy={codecPolicy}
        states={() => laneStates(codecPolicy(), offeredLanes(), running())}
        onCycle={(id) => { void cycleCodec(id); }}
      />

      <View style={{ flexDirection: "row", flexWrap: "wrap", gap: 8 }}>
        {running() ? (
          <Button variant="primary" label="停止并取消自启" onPress={() => { stopService(); }} />
        ) : (
          <Button variant="primary" label="启动本机服务" onPress={() => { startService(); }} />
        )}
        <Button
          variant="outline"
          label="打开控制台"
          onPress={() => {
            const url = viewerHost();
            if (url !== "") openUrl(url);
          }}
        />
        <Button variant="secondary" label="重新检测权限" onPress={() => { void refreshProbe(); }} />
      </View>

      {lines().length > 0 ? (
        <Card>
          <CardContent style={{ gap: 2 }}>
            {lines().slice(-8).map((line) => (
              <Text style={{ fontSize: 11, lineHeight: 16, color: text.muted() }}>{line}</Text>
            ))}
          </CardContent>
        </Card>
      ) : null}

      <Text style={{ fontSize: 12, lineHeight: 18, color: text.muted() }}>
        服务交给系统托管：关闭窗口不会停止服务，崩溃会自动重启，登录后自动运行。
      </Text>
        </View>
      )}
    </View>
  );
}

function LoadingPage() {
  return (
    <View style={{ alignItems: "center", justifyContent: "center", gap: 12, paddingVertical: 80 }}>
      <Spinner accessibilityLabel="正在检查系统权限" />
      <Text style={{ fontSize: 13, color: text.muted() }}>正在检查系统权限…</Text>
    </View>
  );
}

function App() {
  const page = signal<PageId>(initialPage(allGranted(probe())));
  let previousGranted = allGranted(probe());
  // 权限全绿/被重置时切换页面；用户手动回授权页复查则保持不动。
  effect(() => {
    const now = allGranted(probe());
    const next = routeFor(page(), now, previousGranted);
    previousGranted = now;
    if (next !== page()) page.set(next);
  });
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

  const items: ShellItem[] = PAGES.map((meta) => ({
    id: meta.id,
    title: meta.title,
    icon: meta.id === "permissions" ? "shield" : "play",
    group: "fde2e desk",
    detail: meta.detail,
  }));

  return (
    <NativeShell
      items={items}
      activeId={page()}
      onNavigate={(id) => {
        if (id === "permissions" || id === "service") page.set(id);
      }}
      brand={{ name: "fde2e desk", subtitle: "用浏览器远程控制这台 Mac", glyph: "d" }}
      labels={SHELL_LABELS}
      // 没有持久化偏好存储，先跟随系统；不保留一个重启后失效的外观开关。
      appearanceToggle={false}
      headerMeta={<DeviceBadge />}
      headerActions={<ServiceBadge />}
      contentMaxWidth={760}
    >
      {restoring() ? (
        <LoadingPage />
      ) : page() === "service" ? (
        <ServicePage onOpenPermissions={() => { page.set("permissions"); }} />
      ) : (
        <PermissionsPage />
      )}
    </NativeShell>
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
    onFocusChange={(event) => { if (event.focused) void refreshProbe(); }}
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
