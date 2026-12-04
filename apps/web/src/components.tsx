import { Children, useId, useLayoutEffect, useRef } from 'react';
import type { ComponentPropsWithoutRef, FormEvent, ReactNode } from 'react';
import {
  AlertCircle,
  ArrowUpRight,
  Check,
  LoaderCircle,
  Plus,
  RefreshCw,
  Trash2,
  X,
} from 'lucide-react';
import './dialog.css';

export function ErrorBanner({ error, retry }: { error?: string; retry?: () => void }) {
  return error ? (
    <div className="error-banner" role="alert">
      <AlertCircle size={17} />
      <span>{error}</span>
      {retry && (
        <button className="text-button" onClick={retry}>
          重试
        </button>
      )}
    </div>
  ) : null;
}
export function Loading() {
  return (
    <div className="loading" role="status">
      <LoaderCircle size={21} className="spin" />
      <span>正在加载工作空间…</span>
    </div>
  );
}
export function Empty({
  icon,
  title,
  description,
  action,
}: {
  icon?: ReactNode;
  title: string;
  description: string;
  action?: ReactNode;
}) {
  return (
    <div className="empty-state">
      <div className="empty-icon">{icon ?? <Plus size={23} />}</div>
      <h3>{title}</h3>
      <p>{description}</p>
      {action}
    </div>
  );
}
export function PageHeader({
  eyebrow,
  title,
  description,
  action,
}: {
  eyebrow?: string;
  title: string;
  description: string;
  action?: ReactNode;
}) {
  return (
    <div className="page-heading">
      <div>
        {eyebrow && <div className="eyebrow">{eyebrow}</div>}
        <h1>{title}</h1>
        {description && <p>{description}</p>}
      </div>
      {action && <div className="heading-actions">{action}</div>}
    </div>
  );
}
export function RefreshButton({ onClick }: { onClick: () => void }) {
  return (
    <button
      className="button secondary icon-button"
      onClick={onClick}
      aria-label="刷新数据"
      title="刷新数据"
    >
      <RefreshCw size={16} />
    </button>
  );
}

export function DeleteIconButton({
  label,
  title = label,
  className,
  ...props
}: Omit<ComponentPropsWithoutRef<'button'>, 'children' | 'type' | 'aria-label'> & {
  label: string;
}) {
  return (
    <button
      {...props}
      type="button"
      className={['button', 'icon-button', 'delete-icon-button', className]
        .filter(Boolean)
        .join(' ')}
      aria-label={label}
      title={title}
    >
      <Trash2 size={18} aria-hidden="true" />
    </button>
  );
}

const statusNames: Record<string, string> = {
  PENDING: '等待执行',
  QUEUED: '已入队',
  WAITING: '等待审批或处理',
  RUNNING: '执行中',
  SUCCESS: '成功',
  FAILED: '失败',
  PARTIAL_FAILED: '部分失败',
  PARTIAL_SUCCESS: '部分成功',
  CANCEL_REQUESTED: '正在取消',
  CANCELLED: '已取消',
  TIMED_OUT: '已超时',
  NEEDS_ATTENTION: '需要检查',
  ONLINE: '连接正常',
  OFFLINE: '连接失败',
  UNKNOWN: '未检测',
  HEALTHY: '检查通过',
  UNHEALTHY: '检查失败',
  NOT_CHECKED: '尚未检查',
  ACTIVE: '已启用',
  DISABLED: '已禁用',
  SKIPPED: '已跳过',
};
export function Status({ value }: { value: string }) {
  const tone = ['SUCCESS', 'ONLINE', 'ACTIVE', 'HEALTHY'].includes(value)
    ? 'green'
    : ['FAILED', 'OFFLINE', 'TIMED_OUT', 'PARTIAL_FAILED', 'UNHEALTHY'].includes(value)
      ? 'red'
      : [
            'RUNNING',
            'PENDING',
            'QUEUED',
            'WAITING',
            'CANCEL_REQUESTED',
            'NEEDS_ATTENTION',
            'PARTIAL_SUCCESS',
          ].includes(value)
        ? 'amber'
        : 'gray';
  return (
    <span className={`status ${tone}`}>
      <span />
      {statusNames[value] ?? value}
    </span>
  );
}

function outsideDialog(dialog: HTMLDialogElement, x: number, y: number) {
  const box = dialog.getBoundingClientRect();
  return x < box.left || x > box.right || y < box.top || y > box.bottom;
}

export function Modal({
  title,
  description,
  onClose,
  children,
  wide = false,
  busy = false,
}: {
  title: string;
  description?: string;
  onClose: () => void;
  children: ReactNode;
  wide?: boolean;
  busy?: boolean;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const backdropStart = useRef<{ x: number; y: number } | null>(null);
  const titleId = useId();
  const descriptionId = useId();
  useLayoutEffect(() => {
    const dialog = ref.current;
    if (!dialog) return;
    dialog.showModal();
    return () => {
      dialog.close();
    };
  }, []);
  return (
    <dialog
      ref={ref}
      className={`modal ${wide ? 'wide' : ''}`}
      aria-labelledby={titleId}
      aria-describedby={description ? descriptionId : undefined}
      aria-busy={busy || undefined}
      onCancel={(event) => {
        if (event.target !== event.currentTarget) return;
        event.preventDefault();
        if (!busy) onClose();
      }}
      onPointerDownCapture={(event) => {
        backdropStart.current =
          event.isPrimary &&
          event.button === 0 &&
          event.target === event.currentTarget &&
          outsideDialog(event.currentTarget, event.clientX, event.clientY)
            ? { x: event.clientX, y: event.clientY }
            : null;
      }}
      onPointerCancel={() => {
        backdropStart.current = null;
      }}
      onClick={(event) => {
        const start = backdropStart.current;
        backdropStart.current = null;
        if (
          !busy &&
          start &&
          event.target === event.currentTarget &&
          event.detail > 0 &&
          Math.hypot(event.clientX - start.x, event.clientY - start.y) <= 5 &&
          outsideDialog(event.currentTarget, event.clientX, event.clientY)
        )
          onClose();
      }}
    >
      <div className="modal-header">
        <div>
          <h2 id={titleId}>{title}</h2>
          {description && <p id={descriptionId}>{description}</p>}
        </div>
        <button
          className="icon-button bare"
          type="button"
          disabled={busy}
          onClick={onClose}
          aria-label="关闭"
        >
          <X size={20} />
        </button>
      </div>
      {children}
    </dialog>
  );
}
export function Field({
  label,
  hint,
  children,
  required = false,
}: {
  label: string;
  hint?: string;
  children: ReactNode;
  required?: boolean;
}) {
  return (
    <label className="field">
      <span>
        {label}
        {required && <span className="required"> *</span>}
      </span>
      {children}
      {hint && <small>{hint}</small>}
    </label>
  );
}
export function Form({
  id,
  onSubmit,
  children,
  busy,
  submit = '保存',
  submitDisabled = false,
  onCancel,
  error,
}: {
  id?: string;
  onSubmit: (event: FormEvent<HTMLFormElement>) => void;
  children: ReactNode;
  busy?: boolean;
  submit?: string;
  submitDisabled?: boolean;
  onCancel?: () => void;
  error?: string;
}) {
  return (
    <form id={id} onSubmit={onSubmit} aria-busy={busy || undefined}>
      <div className="form-body">
        {children}
        <ErrorBanner error={error} />
      </div>
      <div className="modal-footer">
        {onCancel && (
          <button className="button secondary" type="button" onClick={onCancel} disabled={busy}>
            取消
          </button>
        )}
        <button className="button primary" type="submit" disabled={busy || submitDisabled}>
          {busy ? <LoaderCircle className="spin" size={16} /> : <Check size={16} />}
          {busy ? '正在处理…' : submit}
        </button>
      </div>
    </form>
  );
}
export function Confirm({
  title,
  description,
  detail,
  onClose,
  onConfirm,
  busy,
  error,
  destructive = false,
  label = '确认',
}: {
  title: string;
  description: string;
  detail?: ReactNode;
  onClose: () => void;
  onConfirm: () => void;
  busy?: boolean;
  error?: string;
  destructive?: boolean;
  label?: string;
}) {
  const hasBody = Boolean(error) || Children.toArray(detail).some((child) => child !== '');
  return (
    <Modal title={title} description={description} onClose={onClose} busy={busy}>
      {hasBody && (
        <div className="form-body">
          {detail}
          <ErrorBanner error={error} />
        </div>
      )}
      <div className="modal-footer">
        <button className="button secondary" type="button" onClick={onClose} disabled={busy}>
          取消
        </button>
        <button
          className={`button ${destructive ? 'danger' : 'primary'}`}
          type="button"
          onClick={onConfirm}
          disabled={busy}
        >
          {busy && <LoaderCircle size={16} className="spin" />}
          {label}
        </button>
      </div>
    </Modal>
  );
}
export function CardLink({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a className="text-link" href={`#${href}`}>
      {children}
      <ArrowUpRight size={14} />
    </a>
  );
}
export function Section({
  title,
  subtitle,
  action,
  children,
  className = '',
  body,
}: {
  title: string;
  subtitle?: string;
  action?: ReactNode;
  children: ReactNode;
  className?: string;
  body?: 'regular' | 'compact';
}) {
  return (
    <section className={`panel ${className}`}>
      <div className="panel-header">
        <div>
          <h2>{title}</h2>
          {subtitle && <p>{subtitle}</p>}
        </div>
        {action}
      </div>
      {body ? (
        <div
          className={
            body === 'compact'
              ? 'workbench-section-body workbench-section-body--compact'
              : 'workbench-section-body'
          }
        >
          {children}
        </div>
      ) : (
        children
      )}
    </section>
  );
}
