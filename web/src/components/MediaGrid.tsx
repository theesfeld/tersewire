import { useEffect, useRef, useState } from 'react';
import { resolveAssetUrl } from '../lib/basePath';
import type { Media } from '../types/api';
import { CloseIcon } from './Icons';

export interface MediaGridProps {
  media: readonly Media[];
  /** Called with the clicked image's index (0..3) to open the lightbox. */
  onOpen?: (index: number) => void;
  /** Optional compact cap for quoted post cards. */
  compact?: boolean;
  className?: string;
}

/**
 * Exact X.com 1 / 2 / 3 / 4 image grid layout with accessible ALT description popovers.
 * - 1 image: natural aspect clamped to max-height 510px
 * - 2 images: 2-column 16:9 split
 * - 3 images: left tall (grid-row: span 2) + 2 stacked on right (16:9)
 * - 4 images: 2x2 16:9 grid
 */
export function MediaGrid({
  media,
  onOpen,
  compact = false,
  className = '',
}: MediaGridProps) {
  const items = media.slice(0, 4);
  const [activeAltIndex, setActiveAltIndex] = useState<number | null>(null);
  const containerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (activeAltIndex === null) return;

    function handlePointerDown(event: MouseEvent) {
      if (
        containerRef.current &&
        !containerRef.current.contains(event.target as Node)
      ) {
        setActiveAltIndex(null);
      }
    }

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.stopPropagation();
        setActiveAltIndex(null);
      }
    }

    document.addEventListener('mousedown', handlePointerDown);
    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handlePointerDown);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [activeAltIndex]);

  if (items.length === 0) {
    return null;
  }

  const count = items.length;
  const activeAltMedia =
    activeAltIndex !== null ? items[activeAltIndex] : undefined;

  return (
    <div ref={containerRef} className={`relative ${className}`}>
      <div
        className="tw-media-grid"
        data-count={count}
        style={compact ? { marginTop: '8px' } : undefined}
      >
        {items.map((item, idx) => {
          const isSingle = count === 1;
          const singleAspectStyle =
            isSingle && item.width > 0 && item.height > 0
              ? {
                  aspectRatio: `${item.width} / ${item.height}`,
                  maxHeight: compact ? '280px' : '510px',
                  minHeight: compact ? '140px' : '200px',
                }
              : isSingle && compact
                ? { maxHeight: '280px', minHeight: '140px' }
                : undefined;

          return (
            <div
              key={item.id || `${item.url}-${idx}`}
              className="relative h-full w-full min-h-0 min-w-0 bg-[var(--bg-secondary)]"
            >
              <button
                type="button"
                onClick={(event) => {
                  event.stopPropagation();
                  setActiveAltIndex(null);
                  onOpen?.(idx);
                }}
                aria-label={
                  item.alt_text
                    ? `Open image ${idx + 1} of ${count}: ${item.alt_text}`
                    : `Open image ${idx + 1} of ${count}`
                }
                className="group block h-full w-full cursor-pointer border-0 bg-transparent p-0 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[var(--accent)]"
              >
                <img
                  src={resolveAssetUrl(item.url)}
                  alt={item.alt_text || ''}
                  width={item.width > 0 ? item.width : undefined}
                  height={item.height > 0 ? item.height : undefined}
                  loading="lazy"
                  decoding="async"
                  draggable={false}
                  style={singleAspectStyle}
                  className={
                    isSingle
                      ? 'block w-full object-cover transition-opacity duration-150 group-hover:opacity-95'
                      : 'block h-full w-full object-cover transition-opacity duration-150 group-hover:opacity-95'
                  }
                />
              </button>

              {item.alt_text.trim().length > 0 && (
                <button
                  type="button"
                  onClick={(event) => {
                    event.stopPropagation();
                    setActiveAltIndex((prev) => (prev === idx ? null : idx));
                  }}
                  aria-expanded={activeAltIndex === idx}
                  aria-haspopup="dialog"
                  aria-label="Show image description"
                  title="Image description"
                  className="absolute bottom-2 left-2 z-10 rounded-[4px] bg-black/75 px-1.5 py-0.5 text-[11px] font-bold leading-4 tracking-[0.03em] text-white backdrop-blur-[2px] transition-colors hover:bg-black/90 focus-visible:outline-2 focus-visible:outline-[var(--accent)]"
                >
                  ALT
                </button>
              )}
            </div>
          );
        })}
      </div>

      {activeAltMedia && activeAltMedia.alt_text.trim().length > 0 && (
        <div
          role="dialog"
          aria-label="Image description"
          onClick={(event) => event.stopPropagation()}
          className="tw-popover tw-fade-in absolute bottom-2 left-2 z-[var(--z-popover)] w-[min(360px,calc(100%-16px))] p-3.5 text-[var(--text-primary)]"
        >
          <div className="mb-1.5 flex items-center justify-between gap-2">
            <span className="text-[13px] font-bold leading-4 text-[var(--text-primary)]">
              Image description
            </span>
            <button
              type="button"
              onClick={(event) => {
                event.stopPropagation();
                setActiveAltIndex(null);
              }}
              aria-label="Close image description"
              className="flex h-7 w-7 items-center justify-center rounded-full text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            >
              <CloseIcon size={16} />
            </button>
          </div>
          <p className="m-0 max-h-[180px] overflow-y-auto whitespace-pre-wrap break-words text-[14px] leading-5 text-[var(--text-secondary)]">
            {activeAltMedia.alt_text}
          </p>
        </div>
      )}
    </div>
  );
}
