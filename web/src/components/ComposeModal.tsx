import { useEffect, useId, useRef } from 'react';
import { createPortal } from 'react-dom';
import { resolveAssetUrl } from '../lib/basePath';
import { formatExactTime, formatRelativeTime } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { Post } from '../types/api';
import { Avatar } from './Avatar';
import { Composer } from './Composer';
import { CloseIcon } from './Icons';
import { PostRichText } from './RichText';

export const POST_CREATED_EVENT = 'tersewire:post-created';

/**
 * Portal modal for composing a new post, reply, or quote post.
 * Bound to `useAppStore.composeModal` (`open`, `replyTo`, `quoteOf`, `closeCompose`).
 * Dispatches `'tersewire:post-created'` on window when a post succeeds so active feeds update immediately.
 */
export function ComposeModal() {
  const composeModal = useAppStore((s) => s.composeModal);
  const closeCompose = useAppStore((s) => s.closeCompose);
  const titleId = useId();
  const backdropMouseDownRef = useRef(false);

  const { open, replyTo, quoteOf } = composeModal;

  useEffect(() => {
    if (!open) return;

    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape' && !event.defaultPrevented) {
        event.preventDefault();
        closeCompose();
      }
    }

    window.addEventListener('keydown', handleKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener('keydown', handleKeyDown);
    };
  }, [open, closeCompose]);

  if (!open || typeof document === 'undefined') {
    return null;
  }

  const modalTitle = replyTo ? 'Reply' : quoteOf ? 'Quote post' : 'Compose post';

  function handlePosted(post: Post) {
    window.dispatchEvent(new CustomEvent<Post>(POST_CREATED_EVENT, { detail: post }));
    closeCompose();
  }

  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      onMouseDown={(event) => {
        backdropMouseDownRef.current =
          event.target === event.currentTarget &&
          !document.querySelector('[data-composer-popover="true"]');
      }}
      onClick={(event) => {
        if (event.target === event.currentTarget && backdropMouseDownRef.current) {
          closeCompose();
        }
        backdropMouseDownRef.current = false;
      }}
      className="tw-fade-in fixed inset-0 z-[100] flex items-start justify-center bg-[var(--bg-backdrop)] px-4 pt-[5vh] max-[687px]:items-stretch max-[687px]:p-0"
    >
      <div
        onClick={(event) => event.stopPropagation()}
        className="flex max-h-[90dvh] w-full max-w-[600px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)] max-[687px]:h-[100dvh] max-[687px]:max-h-[100dvh] max-[687px]:max-w-none max-[687px]:rounded-none max-[687px]:border-0"
      >
        {/* Top Modal Bar */}
        <div className="flex h-[53px] shrink-0 items-center justify-between px-4">
          <button
            type="button"
            onClick={closeCompose}
            aria-label="Close composer"
            className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <CloseIcon size={20} />
          </button>

          <h2 id={titleId} className="sr-only">
            {modalTitle}
          </h2>

          <div className="w-[34px]" aria-hidden="true" />
        </div>

        {/* Scrollable Content: Optional Parent Reply Preview + Composer */}
        <div className="overflow-y-auto">
          {replyTo && (
            <div className="px-4 pt-1">
              <div className="flex gap-3">
                {/* Left 40px Avatar + Continuous 2px Thread Connector */}
                <div className="flex w-[40px] shrink-0 flex-col items-center">
                  <Avatar user={replyTo.author} size={40} hoverOverlay={false} />
                  <div
                    aria-hidden="true"
                    className="mt-1 min-h-[28px] w-[2px] flex-1 rounded-full bg-[var(--thread-line)]"
                  />
                </div>

                {/* Parent Post Preview */}
                <div className="min-w-0 flex-1 pb-2">
                  <div className="flex min-w-0 items-center gap-1 text-[15px] leading-5">
                    <span className="max-w-[60%] shrink-0 truncate font-bold text-[var(--text-primary)]">
                      {replyTo.author.display_name}
                    </span>
                    <span className="min-w-0 truncate text-[var(--text-secondary)]">
                      @{replyTo.author.handle}
                    </span>
                    <span aria-hidden="true" className="shrink-0 text-[var(--text-secondary)]">
                      ·
                    </span>
                    <time
                      dateTime={replyTo.created_at}
                      title={formatExactTime(replyTo.created_at)}
                      className="shrink-0 whitespace-nowrap text-[var(--text-secondary)]"
                    >
                      {formatRelativeTime(replyTo.created_at)}
                    </time>
                  </div>

                  {replyTo.body.length > 0 && (
                    <div className="tw-post-body mt-1">
                      <PostRichText body={replyTo.body} />
                    </div>
                  )}

                  {replyTo.media && replyTo.media.length > 0 && (
                    <div className="mt-2 flex items-center gap-2">
                      {replyTo.media.slice(0, 4).map((item, idx) => (
                        <img
                          key={item.id}
                          src={resolveAssetUrl(item.url)}
                          alt={item.alt_text || `Attachment ${idx + 1}`}
                          className="h-12 w-12 rounded-[8px] border border-[var(--border-primary)] object-cover"
                        />
                      ))}
                    </div>
                  )}
                </div>
              </div>
            </div>
          )}

          <Composer
            key={`${replyTo?.id ?? 'new'}-${quoteOf?.id ?? 'none'}`}
            mode="modal"
            replyTo={replyTo}
            quoteOf={quoteOf}
            autoFocus
            onPosted={handlePosted}
          />
        </div>
      </div>
    </div>,
    document.body,
  );
}
