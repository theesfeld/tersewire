import { useEffect, useState } from 'react';
import { AlertCircleIcon } from './Icons';

export type ToastTone = 'default' | 'error' | 'accent' | 'danger';

export interface ToastItem {
  id: string;
  message: string;
  tone?: ToastTone;
}

export interface ToastContainerProps {
  toasts: readonly ToastItem[];
  onDismiss: (id: string) => void;
}

function ToastPill({
  toast,
  onDismiss,
}: {
  toast: ToastItem;
  onDismiss: (id: string) => void;
}) {
  const [visible, setVisible] = useState(false);

  useEffect(() => {
    const frame = window.requestAnimationFrame(() => setVisible(true));
    return () => window.cancelAnimationFrame(frame);
  }, []);

  const isDanger = toast.tone === 'error' || toast.tone === 'danger';

  return (
    <button
      type="button"
      role={isDanger ? 'alert' : 'status'}
      onClick={() => onDismiss(toast.id)}
      title="Click to dismiss"
      style={{
        backgroundColor: isDanger ? 'var(--danger)' : 'var(--accent)',
        color: isDanger ? '#ffffff' : 'var(--accent-text-on)',
      }}
      className={`pointer-events-auto inline-flex max-w-[min(420px,calc(100vw-32px))] cursor-pointer items-center gap-2 rounded-full border-0 px-5 py-2.5 text-left text-[15px] font-medium leading-5 shadow-[0_6px_20px_rgba(0,0,0,0.35)] transition-[opacity,transform] duration-200 ease-out hover:brightness-95 active:scale-[0.98] ${
        visible ? 'translate-y-0 opacity-100' : 'translate-y-2.5 opacity-0'
      }`}
    >
      {isDanger && <AlertCircleIcon size={17} className="shrink-0" />}
      <span className="break-words">{toast.message}</span>
    </button>
  );
}

/**
 * Floating bottom-center pill toasts (--accent or --danger tone).
 * Smooth slide-up fade entrance; click any toast to dismiss immediately.
 */
export function ToastContainer({ toasts, onDismiss }: ToastContainerProps) {
  if (toasts.length === 0) {
    return null;
  }

  return (
    <div
      aria-live="polite"
      aria-atomic="false"
      className="pointer-events-none fixed inset-x-0 bottom-[24px] z-[150] flex flex-col items-center gap-2 px-4 max-[687px]:bottom-[72px]"
    >
      {toasts.map((toast) => (
        <ToastPill key={toast.id} toast={toast} onDismiss={onDismiss} />
      ))}
    </div>
  );
}
