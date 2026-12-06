import { cn } from '../lib/utils';

export interface StatusDotProps {
  online: boolean;
  className?: string;
}

/** 在线状态点：在线为绿色，离线为中性灰；带低对比外圈以增加可读性。 */
export function StatusDot({ online, className }: StatusDotProps) {
  return (
    <span
      className={cn(
        'inline-block size-2 shrink-0 rounded-full ring-[3px]',
        online ? 'bg-success ring-success/15' : 'bg-fg-subtle/55 ring-fg-subtle/10',
        className,
      )}
      aria-hidden="true"
    />
  );
}
