import { useRef, useState, type FormEvent } from 'react';
import { getErrorMessage } from '../api';
import type { PublicDevice } from '../types';
import { Button } from './Button';
import { AlertIcon } from './Icons';
import { Modal } from './Modal';

export interface RenameDialogProps {
  device: PublicDevice;
  onClose: () => void;
  /** 保存成功后由父组件刷新数据；失败时抛出错误，由本组件展示。 */
  onSave: (name: string) => Promise<void>;
}

const MAX_NAME_LENGTH = 64;

export function RenameDialog({ device, onClose, onSave }: RenameDialogProps) {
  const [name, setName] = useState(device.name);
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);

  const handleSubmit = async (event: FormEvent) => {
    event.preventDefault();
    if (saving) return;

    const trimmed = name.trim();
    if (!trimmed) {
      setError('设备名称不能为空');
      inputRef.current?.focus();
      return;
    }
    if (trimmed === device.name) {
      onClose();
      return;
    }

    setSaving(true);
    setError(null);
    try {
      await onSave(trimmed);
      onClose();
    } catch (saveError) {
      setError(getErrorMessage(saveError, '重命名失败，请重试'));
      setSaving(false);
    }
  };

  return (
    <Modal
      title="重命名设备"
      description="名称会显示在控制台和设备列表中。"
      size="sm"
      onClose={onClose}
      footer={
        <>
          <Button variant="secondary" size="md" onClick={onClose} disabled={saving}>
            取消
          </Button>
          <Button
            form="rename-device-form"
            type="submit"
            variant="primary"
            size="md"
            loading={saving}
          >
            {saving ? '保存中…' : '保存'}
          </Button>
        </>
      }
    >
      <form id="rename-device-form" onSubmit={handleSubmit} noValidate>
        <label htmlFor="device-name" className="mb-1.5 block text-[12.5px] font-medium text-fg">
          设备名称
        </label>
        <input
          id="device-name"
          ref={inputRef}
          data-autofocus
          type="text"
          value={name}
          maxLength={MAX_NAME_LENGTH}
          onChange={(event) => {
            setName(event.target.value);
            if (error) setError(null);
          }}
          placeholder="例如：MacBook Pro"
          aria-invalid={error ? true : undefined}
          aria-describedby={error ? 'rename-device-error' : undefined}
          disabled={saving}
          className="h-9 w-full rounded-lg border border-border bg-canvas px-3 text-sm text-fg transition-colors placeholder:text-fg-subtle hover:border-border-strong focus:border-accent focus:ring-2 focus:ring-accent/15 disabled:opacity-60"
        />
        {error ? (
          <p
            id="rename-device-error"
            role="alert"
            className="mt-2 flex items-start gap-1.5 text-[12.5px] leading-5 text-danger"
          >
            <AlertIcon size={13} className="mt-0.5 shrink-0" />
            {error}
          </p>
        ) : null}
      </form>
    </Modal>
  );
}
