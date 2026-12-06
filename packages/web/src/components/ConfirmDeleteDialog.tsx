import { useState } from 'react';
import { getErrorMessage } from '../api';
import type { PublicDevice } from '../types';
import { Button } from './Button';
import { AlertIcon } from './Icons';
import { Modal } from './Modal';

export interface ConfirmDeleteDialogProps {
  device: PublicDevice;
  onClose: () => void;
  /** 删除成功后由父组件刷新数据；失败时抛出错误，由本组件展示。 */
  onConfirm: () => Promise<void>;
}

export function ConfirmDeleteDialog({ device, onClose, onConfirm }: ConfirmDeleteDialogProps) {
  const [error, setError] = useState<string | null>(null);
  const [deleting, setDeleting] = useState(false);

  const handleConfirm = async () => {
    if (deleting) return;
    setDeleting(true);
    setError(null);
    try {
      await onConfirm();
      onClose();
    } catch (deleteError) {
      setError(getErrorMessage(deleteError, '删除失败，请重试'));
      setDeleting(false);
    }
  };

  return (
    <Modal
      title="删除设备"
      description="此操作不可撤销。"
      size="sm"
      onClose={onClose}
      footer={
        <>
          <Button
            variant="secondary"
            size="md"
            onClick={onClose}
            disabled={deleting}
            data-autofocus
          >
            取消
          </Button>
          <Button variant="danger" size="md" loading={deleting} onClick={() => void handleConfirm()}>
            {deleting ? '删除中…' : '删除'}
          </Button>
        </>
      }
    >
      <div className="flex gap-3">
        <span className="mt-0.5 flex size-9 shrink-0 items-center justify-center rounded-full bg-danger/10 text-danger">
          <AlertIcon size={16} />
        </span>
        <div className="min-w-0 space-y-2">
          <p className="text-[13px] leading-6 text-fg-muted">
            确定要删除 <span className="font-medium text-fg">{device.name}</span> 吗？
          </p>
          {device.hostname ? (
            <p className="truncate font-mono text-[12px] leading-5 text-fg-subtle">
              {device.hostname}
            </p>
          ) : null}
          <p className="text-[13px] leading-6 text-fg-muted">
            删除后需要重新运行注册命令才能再次接入，且无法恢复。
          </p>
          {error ? (
            <p
              role="alert"
              className="flex items-start gap-1.5 text-[12.5px] leading-5 text-danger"
            >
              <AlertIcon size={13} className="mt-0.5 shrink-0" />
              {error}
            </p>
          ) : null}
        </div>
      </div>
    </Modal>
  );
}
