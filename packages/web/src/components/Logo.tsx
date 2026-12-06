import { cn } from '../lib/utils';
import { MonitorIcon } from './Icons';

export interface LogoProps {
  size?: number;
  className?: string;
}

/** 品牌标记：近黑（深色模式下近白）圆角方块 + 显示器图形。 */
export function Logo({ size = 28, className }: LogoProps) {
  return (
    <span
      className={cn(
        'inline-flex shrink-0 items-center justify-center rounded-[7px] bg-primary text-primary-fg',
        className,
      )}
      style={{ width: size, height: size }}
      aria-hidden="true"
    >
      <MonitorIcon size={Math.round(size * 0.56)} />
    </span>
  );
}
