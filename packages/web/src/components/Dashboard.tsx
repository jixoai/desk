import { useCallback, useEffect, useRef, useState } from 'react';
import { api, ApiError, getErrorMessage } from '../api';
import { isOlderVersion, newestKernel } from '../lib/utils';
import type { PublicDevice } from '../types';
import { AddDeviceDialog } from './AddDeviceDialog';
import { Button, IconButton } from './Button';
import { ConfirmDeleteDialog } from './ConfirmDeleteDialog';
import { DeviceCard, DeviceCardSkeleton } from './DeviceCard';
import { EmptyState } from './EmptyState';
import { AlertIcon, LogoutIcon, PlusIcon, RefreshIcon } from './Icons';
import { Logo } from './Logo';
import { RenameDialog } from './RenameDialog';
import { StatusDot } from './StatusDot';
import { useToast } from './Toast';

const POLL_INTERVAL_MS = 4000;

type DialogState =
  | { kind: 'closed' }
  | { kind: 'add' }
  | { kind: 'rename'; device: PublicDevice }
  | { kind: 'delete'; device: PublicDevice };

export interface DashboardProps {
  /** 退出登录；失败也由 App 负责切回登录态。 */
  onLogout: () => Promise<void>;
}

export function Dashboard({ onLogout }: DashboardProps) {
  const toast = useToast();

  const [devices, setDevices] = useState<PublicDevice[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [dialog, setDialog] = useState<DialogState>({ kind: 'closed' });
  const [openingId, setOpeningId] = useState<string | null>(null);
  const [loggingOut, setLoggingOut] = useState(false);

  const mountedRef = useRef(true);
  const requestSeqRef = useRef(0);
  const addBaselineRef = useRef<Set<string> | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  /** 拉取设备列表；用请求序号丢弃过期响应，避免轮询与手动刷新互相覆盖。 */
  const refresh = useCallback(async (): Promise<void> => {
    const seq = ++requestSeqRef.current;
    try {
      const list = await api.listDevices();
      if (!mountedRef.current || seq !== requestSeqRef.current) return;
      setDevices(list);
      setLoadError(null);
    } catch (error) {
      if (!mountedRef.current || seq !== requestSeqRef.current) return;
      if (error instanceof ApiError && error.status === 401) return; // 全局处理器会切回登录态
      setLoadError(getErrorMessage(error, '无法加载设备列表'));
    }
  }, []);

  // 4 秒轮询；页面隐藏时暂停请求，回到前台立即刷新一次。
  // generation 用来保证同一时刻只有一条轮询链，避免可见性切换与在途请求叠加出双链。
  useEffect(() => {
    let disposed = false;
    let timer: number | undefined;
    let generation = 0;

    function schedule(currentGeneration: number) {
      if (disposed || currentGeneration !== generation) return;
      timer = window.setTimeout(() => {
        void tick(currentGeneration);
      }, POLL_INTERVAL_MS);
    }

    async function tick(currentGeneration: number) {
      if (disposed || currentGeneration !== generation) return;
      if (document.hidden) {
        schedule(currentGeneration);
        return;
      }
      await refresh();
      schedule(currentGeneration);
    }

    function handleVisibilityChange() {
      if (document.hidden) return;
      window.clearTimeout(timer);
      generation += 1;
      void tick(generation);
    }

    document.addEventListener('visibilitychange', handleVisibilityChange);
    void tick(generation);

    return () => {
      disposed = true;
      generation += 1;
      window.clearTimeout(timer);
      document.removeEventListener('visibilitychange', handleVisibilityChange);
    };
  }, [refresh]);

  const closeDialog = useCallback(() => {
    addBaselineRef.current = null;
    setDialog({ kind: 'closed' });
  }, []);

  const openAddDialog = useCallback(() => {
    // 首屏数据尚未到达时不建立空基线：等第一次列表到达后再取基线，避免误报「设备已添加」。
    addBaselineRef.current = devices
      ? new Set(devices.map((device) => device.id))
      : null;
    setDialog({ kind: 'add' });
  }, [devices]);

  // 添加弹窗打开时继续轮询：一旦出现基线之外的新设备，关闭弹窗并提示。
  useEffect(() => {
    if (dialog.kind !== 'add' || devices === null) return;
    if (!addBaselineRef.current) {
      addBaselineRef.current = new Set(devices.map((device) => device.id));
      return;
    }
    const baseline = addBaselineRef.current;
    const added = devices.find((device) => !baseline.has(device.id));
    if (!added) return;

    addBaselineRef.current = null;
    setDialog({ kind: 'closed' });
    toast.success('设备已添加');
    void refresh();
  }, [devices, dialog.kind, refresh, toast]);

  const handleOpen = useCallback(
    async (device: PublicDevice) => {
      if (!device.online) {
        toast.error('设备离线', '请等待设备重新上线后再试');
        return;
      }
      setOpeningId(device.id);
      try {
        const { url } = await api.openDevice(device.id);
        window.open(url, '_blank', 'noopener');
        void refresh();
      } catch (error) {
        if (error instanceof ApiError && error.status === 409) {
          toast.error('设备当前离线', '请刷新设备状态后重试');
        } else {
          toast.error('无法打开控制台', getErrorMessage(error, '请稍后重试'));
        }
      } finally {
        setOpeningId(null);
      }
    },
    [refresh, toast],
  );

  const handleSaveRename = useCallback(
    async (name: string) => {
      if (dialog.kind !== 'rename') return;
      const updated = await api.renameDevice(dialog.device.id, name);
      setDevices((current) =>
        current ? current.map((item) => (item.id === updated.id ? updated : item)) : current,
      );
      toast.success('已重命名');
      void refresh();
    },
    [dialog, refresh, toast],
  );

  const handleConnectionCommand = useCallback(async (device: PublicDevice, action: 'pause' | 'resume') => {
    try {
      const result = await api.connectionCommand(device.id, action);
      setDevices((current) => current ? current.map((item) => item.id === device.id ? { ...item, paused: result.paused } : item) : current);
      await refresh();
      toast.success(result.paused ? '自动重连已暂停' : '自动重连已恢复');
    } catch (error) { toast.error('设备命令未确认', getErrorMessage(error, '设备可能离线或响应超时')); void refresh(); }
  }, [refresh, toast]);

  const handleConfirmDelete = useCallback(async () => {
    if (dialog.kind !== 'delete') return;
    await api.deleteDevice(dialog.device.id);
    setDevices((current) =>
      current ? current.filter((item) => item.id !== dialog.device.id) : current,
    );
    toast.success('设备已删除');
    void refresh();
  }, [dialog, refresh, toast]);

  const handleLogout = useCallback(async () => {
    if (loggingOut) return;
    setLoggingOut(true);
    try {
      await onLogout();
    } finally {
      if (mountedRef.current) setLoggingOut(false);
    }
  }, [loggingOut, onLogout]);

  // 以"上报过的最新 agent 版本"为基准标记落后设备：控制台不需要知道发布版本，
  // 也能一眼看出哪台机器还在跑旧内核。
  const newest = devices ? newestKernel(devices) : null;
  const onlineCount = devices ? devices.filter((device) => device.online).length : 0;
  const totalCount = devices ? devices.length : 0;

  const subtitle =
    devices === null
      ? loadError
        ? '暂时无法连接控制面'
        : '正在加载设备…'
      : `在线 ${onlineCount} 台 · 共 ${totalCount} 台`;

  return (
    <div className="min-h-dvh">
      <header className="sticky top-0 z-30 border-b border-border bg-canvas/85 backdrop-blur-md">
        <div className="mx-auto flex h-14 max-w-5xl items-center justify-between gap-3 px-4 sm:px-6">
          <div className="flex min-w-0 items-center gap-2.5">
            <Logo size={24} />
            <span className="truncate text-[13.5px] font-semibold tracking-tight text-fg">
              Desk
            </span>
            <span className="hidden rounded border border-border px-1.5 py-0.5 text-[10.5px] font-medium uppercase tracking-[0.08em] text-fg-subtle sm:inline">
              控制台
            </span>
          </div>
          <div className="flex items-center gap-1">
            <span className="mr-1 hidden text-[11.5px] text-fg-subtle sm:inline">
              每 4 秒自动刷新
            </span>
            <IconButton label="退出登录" onClick={() => void handleLogout()} loading={loggingOut}>
              <LogoutIcon size={15} />
            </IconButton>
          </div>
        </div>
      </header>

      <main className="mx-auto w-full max-w-5xl px-4 pb-16 pt-8 sm:px-6 sm:pt-10">
        <div className="flex flex-wrap items-end justify-between gap-3">
          <div className="min-w-0">
            <h1 className="text-[20px] font-semibold leading-7 tracking-tight text-fg">设备</h1>
            <p
              className="mt-1 flex items-center gap-1.5 text-[13px] text-fg-muted"
              aria-live="polite"
            >
              {devices !== null ? <StatusDot online={onlineCount > 0} /> : null}
              <span>{subtitle}</span>
            </p>
          </div>
          <Button
            variant="primary"
            size="md"
            icon={<PlusIcon size={15} />}
            onClick={openAddDialog}
          >
            添加设备
          </Button>
        </div>

        {loadError && devices !== null ? (
          <div className="mt-4 flex items-center gap-2 rounded-lg border border-border bg-surface px-3 py-2 text-[12.5px] text-fg-muted">
            <AlertIcon size={13} className="shrink-0 text-fg-subtle" />
            <span>暂时无法刷新设备列表，正在自动重试…</span>
            <button
              type="button"
              className="ml-auto rounded-md px-2 py-0.5 text-[12px] font-medium text-fg-muted transition-colors hover:bg-muted hover:text-fg"
              onClick={() => void refresh()}
            >
              立即重试
            </button>
          </div>
        ) : null}

        <div className="mt-6">
          {devices === null ? (
            loadError ? (
              <LoadErrorState onRetry={() => void refresh()} />
            ) : (
              <div
                className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3"
                role="status"
                aria-busy="true"
              >
                <span className="sr-only">正在加载设备…</span>
                <DeviceCardSkeleton />
                <DeviceCardSkeleton />
                <DeviceCardSkeleton />
              </div>
            )
          ) : devices.length === 0 ? (
            <EmptyState onAdd={openAddDialog} />
          ) : (
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
              {devices.map((device) => (
                <DeviceCard
                  key={device.id}
                  device={device}
                  outdated={newest !== null && device.kernel !== null && isOlderVersion(device.kernel.agent, newest)}
                  opening={openingId === device.id}
                  onOpen={handleOpen}
                  onRename={(target) => setDialog({ kind: 'rename', device: target })}
                  onDelete={(target) => setDialog({ kind: 'delete', device: target })}
                  onConnectionCommand={handleConnectionCommand}
                />
              ))}
            </div>
          )}
        </div>

        <p className="mt-8 text-center text-[12px] leading-5 text-fg-subtle">
          控制会话经由加密隧道转发，设备无需开放公网端口。
        </p>
      </main>

      {dialog.kind === 'add' ? <AddDeviceDialog onClose={closeDialog} /> : null}

      {dialog.kind === 'rename' ? (
        <RenameDialog
          device={dialog.device}
          onClose={closeDialog}
          onSave={handleSaveRename}
        />
      ) : null}

      {dialog.kind === 'delete' ? (
        <ConfirmDeleteDialog
          device={dialog.device}
          onClose={closeDialog}
          onConfirm={handleConfirmDelete}
        />
      ) : null}
    </div>
  );
}

function LoadErrorState({ onRetry }: { onRetry: () => void }) {
  return (
    <div className="flex flex-col items-center justify-center rounded-2xl border border-border bg-surface px-6 py-16 text-center">
      <span className="flex size-11 items-center justify-center rounded-xl border border-border bg-muted text-fg-subtle">
        <AlertIcon size={20} />
      </span>
      <h2 className="mt-4 text-[15px] font-semibold tracking-tight text-fg">无法加载设备列表</h2>
      <p className="mt-1.5 max-w-xs text-[13px] leading-6 text-fg-muted">
        请检查网络连接。页面会自动重试，也可以手动刷新。
      </p>
      <Button variant="secondary" size="md" className="mt-5" icon={<RefreshIcon size={14} />} onClick={onRetry}>
        重试
      </Button>
    </div>
  );
}
