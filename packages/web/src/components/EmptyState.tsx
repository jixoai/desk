import { Button } from './Button';
import { MonitorIcon, PlusIcon } from './Icons';

export interface EmptyStateProps {
  onAdd: () => void;
}

/** 设备为空时的居中引导。 */
export function EmptyState({ onAdd }: EmptyStateProps) {
  return (
    <div className="flex flex-col items-center justify-center rounded-2xl border border-border bg-surface px-6 py-16 text-center sm:py-20">
      <span className="flex size-11 items-center justify-center rounded-xl border border-border bg-muted text-fg-subtle">
        <MonitorIcon size={20} />
      </span>
      <h2 className="mt-4 text-[15px] font-semibold tracking-tight text-fg">还没有设备</h2>
      <p className="mt-1.5 max-w-xs text-[13px] leading-6 text-fg-muted">
        在需要远程控制的电脑上运行一条命令，即可在这里管理它。
      </p>
      <Button
        variant="primary"
        size="md"
        className="mt-5"
        icon={<PlusIcon size={15} />}
        onClick={onAdd}
      >
        添加设备
      </Button>
    </div>
  );
}
