import type { ReactNode } from 'react';
import { AlertCircleIcon } from '../Icons';

export function LockBadgeIcon({ size = 15 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      <rect
        x="4.5"
        y="11"
        width="15"
        height="10"
        rx="2"
        stroke="currentColor"
        strokeWidth="1.9"
      />
      <path
        d="M8 11V7.5a4 4 0 1 1 8 0V11"
        stroke="currentColor"
        strokeWidth="1.9"
        strokeLinecap="round"
      />
    </svg>
  );
}

export function AdminErrorBanner({
  message,
  onRetry,
}: {
  message: string;
  onRetry?: () => void;
}) {
  return (
    <div
      role="alert"
      className="flex items-start justify-between gap-3 rounded-[12px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3.5 py-3 text-[14px] leading-5 text-[var(--danger)]"
    >
      <div className="flex items-start gap-2.5">
        <AlertCircleIcon size={18} className="mt-0.5 shrink-0" />
        <span>{message}</span>
      </div>
      {onRetry && (
        <button
          type="button"
          onClick={onRetry}
          className="shrink-0 rounded-full border border-[var(--danger-border)] bg-transparent px-3 py-1 text-[12px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)]"
        >
          Retry
        </button>
      )}
    </div>
  );
}

export function AdminLockedNotice({
  title,
  detail,
}: {
  title: string;
  detail?: string;
}) {
  return (
    <div className="flex items-start gap-3 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3">
      <span className="mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-full bg-[var(--bg-tertiary)] text-[var(--text-secondary)]">
        <LockBadgeIcon size={14} />
      </span>
      <div className="min-w-0">
        <div className="text-[14px] font-bold leading-5 text-[var(--text-primary)]">{title}</div>
        {detail && (
          <div className="mt-0.5 text-[12px] leading-4 text-[var(--text-secondary)]">{detail}</div>
        )}
      </div>
    </div>
  );
}

export function AdminToggleRow({
  id,
  title,
  description,
  checked,
  onChange,
  disabled = false,
}: {
  id: string;
  title: string;
  description: string;
  checked: boolean;
  onChange: (next: boolean) => void;
  disabled?: boolean;
}) {
  return (
    <label
      htmlFor={id}
      className={`flex cursor-pointer items-center justify-between gap-4 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3 transition-colors hover:border-[var(--border-subtle)] ${
        disabled ? 'cursor-not-allowed opacity-60' : ''
      }`}
    >
      <div className="min-w-0">
        <div className="text-[14px] font-bold leading-5 text-[var(--text-primary)]">{title}</div>
        <div className="mt-0.5 text-[12px] leading-4 text-[var(--text-secondary)]">
          {description}
        </div>
      </div>
      <input
        id={id}
        type="checkbox"
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
        className="h-[18px] w-[18px] shrink-0 accent-[var(--accent)]"
      />
    </label>
  );
}

export function AdminSectionHeading({
  title,
  description,
  rightSlot,
}: {
  title: string;
  description: string;
  rightSlot?: ReactNode;
}) {
  return (
    <div className="flex flex-wrap items-start justify-between gap-3">
      <div className="min-w-0">
        <h2 className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]">
          {title}
        </h2>
        <p className="mb-0 mt-0.5 text-[13px] leading-5 text-[var(--text-secondary)]">
          {description}
        </p>
      </div>
      {rightSlot}
    </div>
  );
}

export function AdminSaveBar({
  saving,
  label = 'Save changes',
  hint,
}: {
  saving: boolean;
  label?: string;
  hint?: string;
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 border-t border-[var(--border-primary)] pt-4">
      <span className="text-[12px] leading-4 text-[var(--text-secondary)]">
        {hint ?? 'Changes persist to PostgreSQL and apply immediately.'}
      </span>
      <button
        type="submit"
        disabled={saving}
        className="inline-flex h-[40px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:pointer-events-none disabled:opacity-60"
      >
        {saving ? 'Saving…' : label}
      </button>
    </div>
  );
}

export function AdminNumberField({
  id,
  label,
  value,
  onChange,
  min,
  max,
  hint,
}: {
  id: string;
  label: string;
  value: string;
  onChange: (next: string) => void;
  min: number;
  max: number;
  hint?: string;
}) {
  return (
    <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
      <label
        htmlFor={id}
        className="block text-[12px] font-medium leading-4 text-[var(--text-secondary)]"
      >
        {label}
      </label>
      <input
        id={id}
        type="number"
        min={min}
        max={max}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        className="tw-nums mt-0.5 w-full border-0 bg-transparent text-[15px] font-semibold leading-6 text-[var(--text-primary)] outline-none"
      />
      {hint && <div className="mt-0.5 text-[11px] leading-4 text-[var(--text-secondary)]">{hint}</div>}
    </div>
  );
}

export function AdminListField({
  id,
  label,
  value,
  onChange,
  placeholder,
  hint,
  rows = 3,
  mono = true,
}: {
  id: string;
  label: string;
  value: string;
  onChange: (next: string) => void;
  placeholder?: string;
  hint?: string;
  rows?: number;
  mono?: boolean;
}) {
  return (
    <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
      <label
        htmlFor={id}
        className="block text-[12px] font-medium leading-4 text-[var(--text-secondary)]"
      >
        {label}
      </label>
      <textarea
        id={id}
        rows={rows}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        className={`mt-1 w-full resize-y border-0 bg-transparent leading-5 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60 ${
          mono ? 'font-mono text-[13px]' : 'text-[14px]'
        }`}
      />
      {hint && <div className="mt-0.5 text-[11px] leading-4 text-[var(--text-secondary)]">{hint}</div>}
    </div>
  );
}
