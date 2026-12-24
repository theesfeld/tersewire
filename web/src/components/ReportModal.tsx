import { useEffect, useId, useState, type FormEvent } from 'react';
import { createPortal } from 'react-dom';
import { api, isAPIError } from '../api/client';
import { useAppStore } from '../store/useAppStore';
import type { ReportReason } from '../types/api';
import { Avatar } from './Avatar';
import { AlertCircleIcon, CloseIcon } from './Icons';

interface ReasonOption {
  id: ReportReason;
  label: string;
  description: string;
}

const REPORT_REASONS: ReadonlyArray<ReasonOption> = [
  {
    id: 'spam',
    label: 'Spam',
    description: 'Unsolicited promotion, repetitive replies, or automated noise',
  },
  {
    id: 'harassment',
    label: 'Harassment',
    description: 'Targeted abuse, threats, or sustained intimidation',
  },
  {
    id: 'impersonation',
    label: 'Impersonation',
    description: 'Pretending to be another person or organization',
  },
  {
    id: 'illegal',
    label: 'Illegal content',
    description: 'Content that violates applicable law',
  },
  {
    id: 'other',
    label: 'Other',
    description: 'Another violation of this instance’s rules',
  },
];

const MAX_DETAILS_CHARS = 500;

/**
 * Portal Moderation Report Modal (`z-[100]`) bound to `useAppStore.reportModal`.
 * Allows authenticated users to report a specific post or account to instance staff.
 */
export function ReportModal() {
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <ReportModalContent key={currentUserId ?? 'guest'} />;
}

function ReportModalContent() {
  const reportModal = useAppStore((s) => s.reportModal);
  const closeReportModal = useAppStore((s) => s.closeReportModal);
  const addToast = useAppStore((s) => s.addToast);

  const { open, targetPost, targetUser } = reportModal;

  const [reason, setReason] = useState<ReportReason>('spam');
  const [details, setDetails] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [errorMessage, setErrorMessage] = useState<string | null>(null);

  const titleId = useId();
  const detailsId = useId();

  // Reset fields whenever modal opens for a new target or closes
  useEffect(() => {
    if (open) {
      setReason('spam');
      setDetails('');
      setErrorMessage(null);
      setSubmitting(false);
    } else {
      setSubmitting(false);
    }
  }, [open, targetPost?.id, targetUser?.id]);

  // Body scroll lock & Escape handler
  useEffect(() => {
    if (!open) return;

    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape' && !submitting) {
        event.preventDefault();
        event.stopPropagation();
        closeReportModal();
      }
    }

    window.addEventListener('keydown', handleKeyDown, { capture: true });
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener('keydown', handleKeyDown, { capture: true });
    };
  }, [open, submitting, closeReportModal]);

  if (!open || typeof document === 'undefined' || (!targetPost && !targetUser)) {
    return null;
  }

  const effectiveUser = targetPost?.author ?? targetUser;
  const postSnippet = targetPost?.body?.trim() ?? '';
  const truncatedSnippet =
    postSnippet.length > 180 ? `${postSnippet.slice(0, 177).trimEnd()}…` : postSnippet;

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (submitting) return;
    const expectedUserId = useAppStore.getState().currentUser?.id;
    if (!expectedUserId) return;

    setSubmitting(true);
    setErrorMessage(null);

    try {
      await api.createReport({
        ...(targetPost ? { target_post_id: targetPost.id } : {}),
        ...(effectiveUser ? { target_user_handle: effectiveUser.handle } : {}),
        reason,
        details: details.trim(),
      });
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      addToast('Report submitted for review');
      closeReportModal();
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      if (isAPIError(err) && err.message) {
        setErrorMessage(err.message);
      } else if (err instanceof Error && err.message) {
        setErrorMessage(err.message);
      } else {
        setErrorMessage('Could not submit report. Please try again.');
      }
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setSubmitting(false);
      }
    }
  }

  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      onClick={() => {
        if (!submitting) closeReportModal();
      }}
      className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4 max-[687px]:p-0"
    >
      <div
        onClick={(event) => event.stopPropagation()}
        className="flex max-h-[90dvh] w-full max-w-[540px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)] max-[687px]:h-[100dvh] max-[687px]:max-h-[100dvh] max-[687px]:max-w-none max-[687px]:rounded-none max-[687px]:border-0"
      >
        {/* Top Bar */}
        <div className="flex h-[53px] shrink-0 items-center justify-between border-b border-[var(--border-primary)] px-3">
          <div className="flex items-center gap-3">
            <button
              type="button"
              disabled={submitting}
              onClick={closeReportModal}
              aria-label="Close"
              className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
            >
              <CloseIcon size={20} />
            </button>
            <h2
              id={titleId}
              className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
            >
              {targetPost ? 'Report post' : 'Report account'}
            </h2>
          </div>
        </div>

        {/* Form Body */}
        <form onSubmit={handleSubmit} className="flex flex-1 flex-col gap-5 overflow-y-auto p-5">
          {/* Target Summary */}
          <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-3.5">
            {targetPost ? (
              <div className="flex flex-col gap-1.5">
                <div className="flex items-center gap-2">
                  <Avatar
                    src={targetPost.author.avatar_url}
                    handle={targetPost.author.handle}
                    displayName={targetPost.author.display_name}
                    size={24}
                    hoverOverlay={false}
                  />
                  <span className="truncate text-[14px] font-bold text-[var(--text-primary)]">
                    {targetPost.author.display_name}
                  </span>
                  <span className="truncate text-[13px] text-[var(--text-secondary)]">
                    @{targetPost.author.handle}
                  </span>
                </div>
                <p className="m-0 whitespace-pre-wrap break-words text-[14px] leading-5 text-[var(--text-primary)]">
                  {truncatedSnippet ||
                    (targetPost.media.length > 0
                      ? `[Post with ${targetPost.media.length} media attachment${targetPost.media.length === 1 ? '' : 's'}]`
                      : '[Post]')}
                </p>
              </div>
            ) : effectiveUser ? (
              <div className="flex items-center gap-3">
                <Avatar
                  src={effectiveUser.avatar_url}
                  handle={effectiveUser.handle}
                  displayName={effectiveUser.display_name}
                  size={40}
                  hoverOverlay={false}
                />
                <div className="min-w-0 flex-1">
                  <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                    {effectiveUser.display_name}
                  </div>
                  <div className="truncate text-[14px] leading-4 text-[var(--text-secondary)]">
                    @{effectiveUser.handle}
                  </div>
                </div>
              </div>
            ) : null}
          </div>

          {errorMessage && (
            <div
              role="alert"
              className="flex items-start gap-2.5 rounded-[12px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3.5 py-3 text-[14px] leading-5 text-[var(--danger)]"
            >
              <AlertCircleIcon size={18} className="mt-0.5 shrink-0" />
              <span>{errorMessage}</span>
            </div>
          )}

          {/* Reason Radio Cards */}
          <fieldset className="m-0 border-0 p-0">
            <legend className="mb-2.5 text-[14px] font-bold text-[var(--text-primary)]">
              Why are you reporting this?
            </legend>
            <div role="radiogroup" aria-label="Report reason" className="flex flex-col gap-2">
              {REPORT_REASONS.map((opt) => {
                const selected = reason === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    role="radio"
                    aria-checked={selected}
                    disabled={submitting}
                    onClick={() => setReason(opt.id)}
                    className={`flex items-start gap-3 rounded-[12px] border px-3.5 py-3 text-left transition-colors ${
                      selected
                        ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                        : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                    }`}
                  >
                    <span
                      aria-hidden="true"
                      className={`mt-0.5 flex h-4 w-4 shrink-0 items-center justify-center rounded-full border-2 ${
                        selected
                          ? 'border-[var(--accent)] bg-[var(--accent)]'
                          : 'border-[var(--border-subtle)]'
                      }`}
                    />
                    <span className="flex flex-col">
                      <span className="text-[14px] font-bold leading-5 text-[var(--text-primary)]">
                        {opt.label}
                      </span>
                      <span className="text-[13px] leading-4 text-[var(--text-secondary)]">
                        {opt.description}
                      </span>
                    </span>
                  </button>
                );
              })}
            </div>
          </fieldset>

          {/* Optional Details */}
          <div>
            <div className="rounded-[8px] border border-[var(--border-subtle)] bg-transparent px-3 py-2 focus-within:border-[var(--accent)]">
              <div className="flex items-center justify-between text-[12px] leading-4 text-[var(--text-secondary)]">
                <label htmlFor={detailsId}>Additional details (optional)</label>
                <span className="tw-nums">
                  {details.length} / {MAX_DETAILS_CHARS}
                </span>
              </div>
              <textarea
                id={detailsId}
                rows={3}
                maxLength={MAX_DETAILS_CHARS}
                disabled={submitting}
                value={details}
                onChange={(event) => setDetails(event.target.value)}
                placeholder="Share helpful context for instance moderators…"
                className="mt-1 w-full resize-none border-0 bg-transparent text-[15px] leading-5 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
              />
            </div>
          </div>

          {/* Actions */}
          <div className="mt-auto flex items-center justify-end gap-2.5 pt-1">
            <button
              type="button"
              disabled={submitting}
              onClick={closeReportModal}
              className="inline-flex h-[40px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={submitting}
              className="inline-flex h-[40px] items-center justify-center rounded-full border-0 bg-[var(--danger)] px-5 text-[14px] font-bold text-white transition-colors hover:bg-[var(--danger-hover)] disabled:pointer-events-none disabled:opacity-60"
            >
              {submitting ? 'Submitting…' : 'Submit report'}
            </button>
          </div>
        </form>
      </div>
    </div>,
    document.body,
  );
}
