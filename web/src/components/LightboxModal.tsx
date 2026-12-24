import { useCallback, useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import { resolveAssetUrl } from '../lib/basePath';
import type { Media } from '../types/api';
import { ChevronLeftIcon, ChevronRightIcon, CloseIcon } from './Icons';

export interface LightboxModalProps {
  media: readonly Media[];
  /** Starting image index (0-based). Alias `index` is also supported. */
  initialIndex?: number;
  /** Optional alias for initialIndex. */
  index?: number;
  onClose: () => void;
  onIndexChange?: (nextIndex: number) => void;
}

/**
 * Full-screen dark media lightbox with keyboard & button navigation,
 * counter pill, and bottom ALT text caption bar.
 */
export function LightboxModal({
  media,
  initialIndex,
  index,
  onClose,
  onIndexChange,
}: LightboxModalProps) {
  const resolvedInitial = initialIndex ?? index ?? 0;
  const maxIndex = Math.max(0, media.length - 1);
  const clampedInitial = Math.min(Math.max(resolvedInitial, 0), maxIndex);

  const [currentIndex, setCurrentIndex] = useState(clampedInitial);

  useEffect(() => {
    setCurrentIndex(clampedInitial);
  }, [clampedInitial, media]);

  const goPrev = useCallback(() => {
    setCurrentIndex((prev) => {
      if (prev <= 0) return prev;
      const next = prev - 1;
      onIndexChange?.(next);
      return next;
    });
  }, [onIndexChange]);

  const goNext = useCallback(() => {
    setCurrentIndex((prev) => {
      if (prev >= media.length - 1) return prev;
      const next = prev + 1;
      onIndexChange?.(next);
      return next;
    });
  }, [media.length, onIndexChange]);

  useEffect(() => {
    if (media.length === 0) return;

    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        onClose();
      } else if (event.key === 'ArrowLeft') {
        event.preventDefault();
        goPrev();
      } else if (event.key === 'ArrowRight') {
        event.preventDefault();
        goNext();
      }
    }

    window.addEventListener('keydown', handleKeyDown, { capture: true });
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener('keydown', handleKeyDown, { capture: true });
    };
  }, [media.length, goPrev, goNext, onClose]);

  if (media.length === 0 || typeof document === 'undefined') {
    return null;
  }

  const current = media[currentIndex] ?? media[0];
  const hasPrev = currentIndex > 0;
  const hasNext = currentIndex < media.length - 1;
  const hasAlt = current.alt_text.trim().length > 0;

  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-label="Image viewer"
      onClick={onClose}
      className="tw-fade-in fixed inset-0 z-[120] flex flex-col items-center justify-center bg-black/92 select-none"
    >
      {/* Top bar: Close button + counter pill */}
      <div className="pointer-events-none absolute inset-x-0 top-0 z-10 flex items-center justify-between px-4 py-3">
        <button
          type="button"
          onClick={(event) => {
            event.stopPropagation();
            onClose();
          }}
          aria-label="Close image viewer"
          className="pointer-events-auto flex h-9 w-9 items-center justify-center rounded-full bg-[rgba(15,20,25,0.75)] text-white transition-colors hover:bg-[rgba(39,44,48,0.88)] focus-visible:outline-2 focus-visible:outline-[var(--accent)]"
        >
          <CloseIcon size={20} />
        </button>

        {media.length > 1 && (
          <div
            aria-live="polite"
            className="tw-nums pointer-events-auto rounded-full bg-[rgba(15,20,25,0.78)] px-3 py-1 text-[13px] font-bold leading-4 text-white backdrop-blur-sm"
          >
            {currentIndex + 1} / {media.length}
          </div>
        )}

        <div className="h-9 w-9" aria-hidden="true" />
      </div>

      {/* Previous button */}
      {hasPrev && (
        <button
          type="button"
          onClick={(event) => {
            event.stopPropagation();
            goPrev();
          }}
          aria-label="Previous image"
          className="absolute left-4 top-1/2 z-10 flex h-11 w-11 -translate-y-1/2 items-center justify-center rounded-full bg-[rgba(15,20,25,0.75)] text-white transition-colors hover:bg-[rgba(39,44,48,0.9)] focus-visible:outline-2 focus-visible:outline-[var(--accent)]"
        >
          <ChevronLeftIcon size={22} />
        </button>
      )}

      {/* Focused Image */}
      <div
        className="flex max-h-full max-w-full flex-1 items-center justify-center px-14 py-16"
        onClick={onClose}
      >
        <img
          src={resolveAssetUrl(current.url)}
          alt={current.alt_text || `Image ${currentIndex + 1} of ${media.length}`}
          onClick={(event) => event.stopPropagation()}
          draggable={false}
          className="max-h-[82dvh] max-w-[90vw] rounded-[4px] object-contain shadow-2xl"
        />
      </div>

      {/* Next button */}
      {hasNext && (
        <button
          type="button"
          onClick={(event) => {
            event.stopPropagation();
            goNext();
          }}
          aria-label="Next image"
          className="absolute right-4 top-1/2 z-10 flex h-11 w-11 -translate-y-1/2 items-center justify-center rounded-full bg-[rgba(15,20,25,0.75)] text-white transition-colors hover:bg-[rgba(39,44,48,0.9)] focus-visible:outline-2 focus-visible:outline-[var(--accent)]"
        >
          <ChevronRightIcon size={22} />
        </button>
      )}

      {/* Bottom ALT caption bar */}
      {hasAlt && (
        <div
          onClick={(event) => event.stopPropagation()}
          className="absolute inset-x-0 bottom-0 z-10 flex justify-center bg-gradient-to-t from-black/95 via-black/80 to-transparent px-4 pb-4 pt-6"
        >
          <div className="flex max-h-[20dvh] w-full max-w-[720px] items-start gap-2.5 overflow-y-auto rounded-[12px] border border-white/10 bg-[rgba(15,20,25,0.85)] px-4 py-3 text-[14px] leading-5 text-white/95 backdrop-blur-md">
            <span className="mt-0.5 shrink-0 rounded-[4px] bg-white/15 px-1.5 py-0.5 text-[11px] font-bold leading-4 tracking-[0.03em] text-white">
              ALT
            </span>
            <p className="m-0 whitespace-pre-wrap break-words">{current.alt_text}</p>
          </div>
        </div>
      )}
    </div>,
    document.body,
  );
}
