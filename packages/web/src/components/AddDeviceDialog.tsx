import { useCallback, useEffect, useRef, useState } from 'react';
import { api, getErrorMessage } from '../api';
import {
  cn,
  copyText,
  formatCountdown,
  formatEnrollCode,
} from '../lib/utils';
import type { EnrollCodeResponse } from '../types';
import { Button } from './Button';
import { CheckIcon, CopyIcon } from './Icons';
import { Modal } from './Modal';
import { Spinner } from './Spinner';
import { useToast } from './Toast';

type CodeState =
  | { status: 'loading' }
  | { status: 'ready'; info: EnrollCodeResponse }
  | { status: 'error'; message: string };

type CopyTarget = 'command' | 'code';

export interface AddDeviceDialogProps {
  onClose: () => void;
}

/**
 * 添加设备：生成一次性注册码，展示可直接复制的一行命令。
 * 弹窗打开期间父组件持续轮询设备列表，出现新设备后由父组件关闭本弹窗并 toast。
 */
export function AddDeviceDialog({ onClose }: AddDeviceDialogProps) {
  const toast = useToast();
  const [state, setState] = useState<CodeState>({ status: 'loading' });
  const [now, setNow] = useState(() => Date.now());
  const [copied, setCopied] = useState<CopyTarget | null>(null);

  const requestSeqRef = useRef(0);
  const copyResetTimerRef = useRef<number | undefined>(undefined);

  const loadCode = useCallback(async () => {
    const seq = ++requestSeqRef.current;
    setState({ status: 'loading' });
    try {
      const info = await api.createEnrollCode();
      if (seq !== requestSeqRef.current) return;
      setState({ status: 'ready', info });
      setNow(Date.now());
    } catch (error) {
      if (seq !== requestSeqRef.current) return;
      setState({
        status: 'error',
        message: getErrorMessage(error, '无法生成注册码，请稍后重试'),
      });
    }
  }, []);

  useEffect(() => {
    void loadCode();
    return () => {
      requestSeqRef.current += 1;
    };
  }, [loadCode]);

  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, []);

  useEffect(
    () => () => window.clearTimeout(copyResetTimerRef.current),
    [],
  );

  const info = state.status === 'ready' ? state.info : null;
  const formattedCode = info ? formatEnrollCode(info.code) : '';
  const origin = window.location.origin;
  // 复制值时保持单行命令；展示时把 --code <code> 作为不可拆分片段，避免把注册码截断。
  const command = info ? `npx @gaubee/devices enroll ${origin} --code ${formattedCode}` : '';
  const remainingMs = info ? info.expiresAt - now : 0;
  const expired = info !== null && remainingMs <= 0;

  const markCopied = (target: CopyTarget) => {
    setCopied(target);
    window.clearTimeout(copyResetTimerRef.current);
    copyResetTimerRef.current = window.setTimeout(() => setCopied(null), 2000);
  };

  const handleCopy = async (value: string, target: CopyTarget) => {
    if (!value) return;
    try {
      await copyText(value);
      markCopied(target);
      toast.success(target === 'command' ? '命令已复制' : '注册码已复制');
    } catch {
      toast.error('复制失败', '请手动选中文本复制');
    }
  };

  return (
    <Modal
      title="添加设备"
      description="在目标设备上运行下面的命令，它就会出现在设备列表中。"
      size="lg"
      onClose={onClose}
      footer={<Button variant="ghost" size="md" onClick={onClose}>关闭</Button>}
    >
      <div className="space-y-5">
        <section>
          <div className="mb-2 flex items-center justify-between gap-3">
            <span className="text-[12.5px] font-medium text-fg-muted">在设备终端执行</span>
            {info ? (
              <span
                className={cn(
                  'tabular-nums text-[12px]',
                  expired || remainingMs < 60_000 ? 'text-danger' : 'text-fg-muted',
                )}
              >
                {expired ? '注册码已过期' : `剩余 ${formatCountdown(info.expiresAt, now)}`}
              </span>
            ) : null}
          </div>

          {state.status === 'loading' ? (
            <div className="flex h-[92px] items-center justify-center rounded-xl border border-border bg-muted/40">
              <span className="inline-flex items-center gap-2 text-[13px] text-fg-muted">
                <Spinner size={14} />
                正在生成注册码…
              </span>
            </div>
          ) : state.status === 'error' ? (
            <div className="rounded-xl border border-border bg-muted/40 px-4 py-6 text-center">
              <p className="text-[13px] text-fg-muted">{state.message}</p>
              <Button variant="secondary" size="sm" className="mt-3" onClick={() => void loadCode()}>
                重试
              </Button>
            </div>
          ) : (
            <div className="overflow-hidden rounded-xl border border-border bg-muted/40">
              <div className="flex items-center justify-between gap-2 border-b border-border px-3 py-1.5">
                <span className="font-mono text-[10.5px] uppercase tracking-[0.12em] text-fg-subtle">
                  terminal
                </span>
                <div className="flex items-center gap-1">
                  {expired ? (
                    <Button
                      variant="secondary"
                      size="sm"
                      className="h-7 px-2 text-[12px]"
                      onClick={() => void loadCode()}
                    >
                      重新生成
                    </Button>
                  ) : null}
                  <Button
                    variant="ghost"
                    size="sm"
                    className="h-7 px-2 text-[12px]"
                    icon={copied === 'command' ? <CheckIcon size={13} /> : <CopyIcon size={13} />}
                    onClick={() => void handleCopy(command, 'command')}
                    disabled={expired}
                  >
                    {copied === 'command' ? '已复制' : '复制'}
                  </Button>
                </div>
              </div>
              <pre className="whitespace-pre-wrap break-words px-3 py-3 font-mono text-[12.5px] leading-6 text-fg">
                <code>
                  {`npx @gaubee/devices enroll ${origin} `}
                  <span className="whitespace-nowrap">{`--code ${formattedCode}`}</span>
                </code>
              </pre>
            </div>
          )}
        </section>

        <section className="flex items-center justify-between gap-3 rounded-xl border border-border bg-surface px-3.5 py-3">
          <div className="min-w-0">
            <p className="text-[11px] text-fg-subtle">注册码</p>
            <p className="mt-0.5 truncate font-mono text-[15px] font-medium tracking-[0.14em] text-fg tabular-nums">
              {formattedCode || '—'}
            </p>
          </div>
          <Button
            variant="secondary"
            size="sm"
            icon={copied === 'code' ? <CheckIcon size={13} /> : <CopyIcon size={13} />}
            onClick={() => void handleCopy(formattedCode, 'code')}
            disabled={!info || expired}
          >
            {copied === 'code' ? '已复制' : '复制'}
          </Button>
        </section>

        <div className="flex items-start gap-2 text-[12.5px] leading-5 text-fg-muted">
          <span className="relative mt-1.5 flex size-1.5 shrink-0">
            <span className="absolute inline-flex size-full animate-ping rounded-full bg-success/60" />
            <span className="relative inline-flex size-1.5 rounded-full bg-success" />
          </span>
          <p>
            等待设备接入… 设备上线后此对话框会自动关闭。
            <span className="mt-0.5 block text-[12px] text-fg-subtle">
              注册码 10 分钟内有效，且仅可使用一次。
            </span>
          </p>
        </div>
      </div>
    </Modal>
  );
}
