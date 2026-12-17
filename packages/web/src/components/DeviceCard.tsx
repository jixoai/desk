import { useState } from 'react';
import { Modal } from './Modal';
import { formatPlatform, formatRelativeTime } from '../lib/utils';
import type { PublicDevice } from '../types';
import { Button } from './Button';
import { ArrowUpRightIcon, ClockIcon, PencilIcon, TrashIcon } from './Icons';
import { StatusDot } from './StatusDot';

/** 内核版本行：三块分开写，缺一块就写"未知"，不合并成一个数字。 */
export function kernelLines(device: PublicDevice): string[] {
  const kernel = device.kernel;
  if (!kernel) return ['内核 未上报'];
  return [
    'agent ' + (kernel.agent || '未知'),
    '桥 ' + (kernel.bridge || '未知'),
    '引擎 ' + (kernel.engine ?? '未知'),
  ];
}

export interface DeviceCardProps {
  device: PublicDevice;
  /** 该设备的内核版本落后于最新上报版本时为 true。 */
  outdated?: boolean;
  opening: boolean;
  onOpen: (device: PublicDevice) => void;
  onRename: (device: PublicDevice) => void;
  onDelete: (device: PublicDevice) => void;
  onConnectionCommand: (device: PublicDevice, action: 'pause' | 'resume') => Promise<void>;
}

export function DeviceCard({ device, outdated = false, opening, onOpen, onRename, onDelete, onConnectionCommand }: DeviceCardProps) {
  const [expanded, setExpanded] = useState(false);
  const [pending, setPending] = useState<boolean | null>(null);
  const paused = pending ?? device.paused;
  const rows = device.connections ?? [];
  const count = !device.rosterAvailable ? '连接信息未上报' : rows.length ? rows.length + ' 路连接' : '无连接';
  async function togglePause() {
    if (pending !== null) return;
    setPending(!device.paused);
    try { await onConnectionCommand(device, device.paused ? 'resume' : 'pause'); }
    finally { setPending(null); }
  }
  const lastSeen =
    device.lastSeenAt === null ? '从未上线' : `最后在线 ${formatRelativeTime(device.lastSeenAt)}`;

  return (
    <article className="flex flex-col rounded-xl border border-border bg-surface p-4 transition-colors duration-150 hover:border-border-strong sm:p-5">
      <div className="flex items-start justify-between gap-3">
        <div className="flex min-w-0 items-center gap-2.5">
          <StatusDot online={device.online} />
          <h2
            className="truncate text-[14.5px] font-medium leading-5 text-fg"
            title={device.name}
          >
            {device.name}
          </h2>
          <span className="sr-only">{device.online ? '在线' : '离线'}</span>
        </div>
        <span className="shrink-0 rounded-md border border-border bg-muted px-1.5 py-0.5 text-[11px] font-medium leading-4 text-fg-muted">
          {formatPlatform(device.platform)}
        </span>
      </div>

      <div className="mt-2.5 min-w-0 space-y-1">
        <p className="truncate font-mono text-[12px] leading-5 text-fg-muted" title={device.hostname}>
          {device.hostname || '未知主机'}
          {device.arch ? <span className="text-fg-subtle"> · {device.arch}</span> : null}
        </p>
        <p className="flex items-center gap-1.5 text-[12px] leading-5 text-fg-subtle">
          <ClockIcon size={12} className="shrink-0" />
          <span>{lastSeen}</span>
        </p>
        <p
          className="flex flex-wrap items-center gap-x-1.5 font-mono text-[11px] leading-4 text-fg-subtle"
          title={'内核版本：' + kernelLines(device).join(' · ')}
        >
          {kernelLines(device).map((line) => (
            <span key={line}>{line}</span>
          ))}
          {outdated ? (
            <span className="rounded border border-amber-500/40 bg-amber-500/10 px-1 text-[10px] font-medium text-amber-400">
              旧内核
            </span>
          ) : null}
        </p>
      </div>

      <div className="mt-4 flex items-center gap-1.5 border-t border-border pt-3">
        <span
          className="inline-flex"
          title={device.online ? undefined : '设备离线，无法连接'}
        >
          <Button
            variant={device.online ? 'primary' : 'secondary'}
            size="sm"
            icon={<ArrowUpRightIcon size={13} />}
            loading={opening}
            disabled={!device.online}
            onClick={() => onOpen(device)}
            aria-label={device.online ? `控制 ${device.name}` : `${device.name} 离线，无法控制`}
          >
            控制
          </Button>
        </span>
        <Button
          variant="ghost"
          size="sm"
          icon={<PencilIcon size={13} />}
          onClick={() => onRename(device)}
        >
          重命名
        </Button>
        <Button
          variant="ghost-danger"
          size="sm"
          className="ml-auto px-2"
          icon={<TrashIcon size={13} />}
          onClick={() => onDelete(device)}
          aria-label={`删除 ${device.name}`}
          title="删除设备"
        />
      </div>
      <button type="button" aria-haspopup="dialog" onClick={() => setExpanded(true)}
        className="mt-3 flex items-center justify-between gap-2 border-t border-border pt-3 text-xs text-fg-muted hover:text-fg">
        <span>{count}</span>
        {paused && <span className="rounded bg-amber-500/10 px-2 py-1 text-amber-500">自动重连已暂停</span>}
        <span>管理连接 ›</span>
      </button>
      {expanded && <Modal drawer title={device.name + ' · 连接管理'} description={count} onClose={() => setExpanded(false)}>
        <div className="mb-5 rounded-xl border border-border p-4">
          <p className="mb-3 text-sm leading-6 text-fg-muted">
            {!device.rosterAvailable ? '设备暂未上报连接状态。请检查设备是否在线及 agent 版本。' : paused
              ? '自动重连已暂停。观看者仍可手动强制重连。'
              : '暂停将断开当前连接，并阻止观看者自动重连。'}
          </p>
          <Button size="sm" variant="secondary" disabled={!device.online || !device.rosterAvailable || pending !== null}
            loading={pending !== null} onClick={togglePause}>{paused ? '恢复自动重连' : '暂停自动重连'}</Button>
        </div>
        <ol className="space-y-3">
          {rows.map((row, index) => (
            <li key={row.id} className="rounded-xl border border-border p-4 text-xs leading-5 text-fg-muted">
              <div className="mb-2 flex flex-wrap items-center justify-between gap-2 font-medium text-fg">
                <span>{row.role === 'viewer' ? '观看者' : '媒体'} {index + 1} · {row.id.slice(-6)}</span>
                <span>{row.transports.map(t => t === 'rtc' ? 'WebRTC' : 'WebSocket').join(' + ')} · {row.codec?.toUpperCase() ?? '编码未知'}</span>
              </div>
              <p className="break-all font-mono">{row.ip ?? 'IP 未知'}</p>
              <p>{new Date(row.openedAt).toLocaleString()} · 已连接 {Math.max(0, Math.floor((Date.now() - row.openedAt) / 1000))} 秒</p>
              <p className="mt-2 break-all text-fg-subtle">{row.userAgent ?? '浏览器信息未知'}</p>
            </li>
          ))}
        </ol>
      </Modal>}
    </article>
  );
}

/** 首屏加载骨架，保持与真实卡片一致的尺寸与结构。 */
export function DeviceCardSkeleton() {
  return (
    <div className="rounded-xl border border-border bg-surface p-4 sm:p-5" aria-hidden="true">
      <div className="animate-pulse">
        <div className="flex items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <span className="size-2 rounded-full bg-muted" />
            <span className="h-3.5 w-28 rounded bg-muted" />
          </div>
          <span className="h-4 w-14 rounded bg-muted" />
        </div>
        <div className="mt-3 space-y-2">
          <span className="block h-3 w-36 rounded bg-muted" />
          <span className="block h-3 w-24 rounded bg-muted" />
        </div>
        <div className="mt-4 flex gap-2 border-t border-border pt-3">
          <span className="h-8 w-16 rounded-lg bg-muted" />
          <span className="h-8 w-16 rounded-lg bg-muted" />
          <span className="ml-auto h-8 w-9 rounded-lg bg-muted" />
        </div>
      </div>
    </div>
  );
}
