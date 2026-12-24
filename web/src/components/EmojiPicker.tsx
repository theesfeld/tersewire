import {
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
} from 'react';
import {
  EMOJI_CATEGORIES,
  searchEmojis,
  type EmojiEntry,
} from '../lib/emojis';
import { CloseIcon, SearchIcon } from './Icons';

export interface EmojiPickerProps {
  onSelect: (emoji: string) => void;
  onClose?: () => void;
  className?: string;
}

const GRID_COLUMNS = 8;

/**
 * Local zero-network Unicode emoji picker popover.
 * Features 8 category tabs, instant local keyword search, keyboard arrow navigation,
 * and hover preview bar. Zero external assets or CDN sprite sheets.
 */
export function EmojiPicker({
  onSelect,
  onClose,
  className = '',
}: EmojiPickerProps) {
  const [activeCategoryId, setActiveCategoryId] = useState<string>(
    EMOJI_CATEGORIES[0].id,
  );
  const [query, setQuery] = useState('');
  const [hovered, setHovered] = useState<EmojiEntry | null>(null);

  const rootRef = useRef<HTMLDivElement>(null);
  const searchInputRef = useRef<HTMLInputElement>(null);
  const gridRef = useRef<HTMLDivElement>(null);

  const trimmedQuery = query.trim();

  const activeCategory = useMemo(
    () =>
      EMOJI_CATEGORIES.find((cat) => cat.id === activeCategoryId) ??
      EMOJI_CATEGORIES[0],
    [activeCategoryId],
  );

  const visibleEmojis: readonly EmojiEntry[] = useMemo(() => {
    if (trimmedQuery.length > 0) {
      return searchEmojis(trimmedQuery);
    }
    return activeCategory.emojis;
  }, [trimmedQuery, activeCategory]);

  useEffect(() => {
    searchInputRef.current?.focus();
  }, []);

  useEffect(() => {
    if (!onClose) return;

    function handleMouseDown(event: MouseEvent) {
      if (rootRef.current && !rootRef.current.contains(event.target as Node)) {
        onClose?.();
      }
    }

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        onClose?.();
      }
    }

    document.addEventListener('mousedown', handleMouseDown);
    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handleMouseDown);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [onClose]);

  function handleGridKeyDown(
    event: ReactKeyboardEvent<HTMLButtonElement>,
    index: number,
  ) {
    let nextIndex: number | null = null;

    if (event.key === 'ArrowRight') {
      nextIndex = Math.min(index + 1, visibleEmojis.length - 1);
    } else if (event.key === 'ArrowLeft') {
      nextIndex = Math.max(index - 1, 0);
    } else if (event.key === 'ArrowDown') {
      nextIndex = Math.min(index + GRID_COLUMNS, visibleEmojis.length - 1);
    } else if (event.key === 'ArrowUp') {
      if (index - GRID_COLUMNS < 0) {
        event.preventDefault();
        searchInputRef.current?.focus();
        return;
      }
      nextIndex = index - GRID_COLUMNS;
    }

    if (nextIndex !== null && nextIndex !== index) {
      event.preventDefault();
      const target = gridRef.current?.querySelector<HTMLButtonElement>(
        `[data-emoji-idx="${nextIndex}"]`,
      );
      target?.focus();
    }
  }

  return (
    <div
      ref={rootRef}
      role="dialog"
      aria-label="Emoji picker"
      onClick={(event) => event.stopPropagation()}
      className={`tw-popover tw-fade-in flex h-[360px] w-[320px] max-w-[calc(100vw-24px)] flex-col overflow-hidden rounded-[16px] bg-[var(--bg-elevated)] ${className}`}
    >
      {/* Search bar */}
      <div className="border-b border-[var(--border-primary)] p-2.5">
        <div className="relative flex items-center">
          <SearchIcon
            size={16}
            className="pointer-events-none absolute left-3 text-[var(--text-secondary)]"
          />
          <input
            ref={searchInputRef}
            type="text"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === 'ArrowDown' && visibleEmojis.length > 0) {
                event.preventDefault();
                gridRef.current
                  ?.querySelector<HTMLButtonElement>('[data-emoji-idx="0"]')
                  ?.focus();
              } else if (event.key === 'Enter' && visibleEmojis.length > 0) {
                event.preventDefault();
                onSelect(visibleEmojis[0].emoji);
              }
            }}
            placeholder="Search emojis"
            aria-label="Search emojis"
            className="h-9 w-full rounded-full border border-[var(--border-primary)] bg-[var(--bg-secondary)] pl-9 pr-8 text-[14px] text-[var(--text-primary)] placeholder:text-[var(--text-secondary)] focus:border-[var(--accent)] focus:bg-[var(--bg-primary)] focus:outline-none"
          />
          {query.length > 0 && (
            <button
              type="button"
              onClick={() => {
                setQuery('');
                searchInputRef.current?.focus();
              }}
              aria-label="Clear emoji search"
              className="absolute right-2 flex h-5 w-5 items-center justify-center rounded-full bg-[var(--text-secondary)] text-[var(--bg-primary)] hover:opacity-90"
            >
              <CloseIcon size={12} />
            </button>
          )}
        </div>
      </div>

      {/* 8 Category Tabs */}
      <div
        role="tablist"
        aria-label="Emoji categories"
        className="grid grid-cols-8 border-b border-[var(--border-primary)] px-1"
      >
        {EMOJI_CATEGORIES.map((category) => {
          const isSelected =
            trimmedQuery.length === 0 && category.id === activeCategoryId;
          return (
            <button
              key={category.id}
              type="button"
              role="tab"
              aria-selected={isSelected}
              aria-label={category.label}
              title={category.label}
              onClick={() => {
                setActiveCategoryId(category.id);
                if (trimmedQuery.length > 0) {
                  setQuery('');
                }
              }}
              className={`relative flex h-9 items-center justify-center rounded-[6px] text-[17px] transition-colors hover:bg-[var(--bg-hover)] ${
                isSelected ? 'opacity-100' : 'opacity-65 hover:opacity-100'
              }`}
            >
              <span aria-hidden="true">{category.icon}</span>
              {isSelected && (
                <span
                  aria-hidden="true"
                  className="absolute inset-x-1.5 bottom-0 h-[3px] rounded-full bg-[var(--accent)]"
                />
              )}
            </button>
          );
        })}
      </div>

      {/* Section label */}
      <div className="px-3 pb-1 pt-2 text-[12px] font-bold leading-4 text-[var(--text-secondary)]">
        {trimmedQuery.length > 0
          ? `Search results (${visibleEmojis.length})`
          : activeCategory.label}
      </div>

      {/* Emoji grid */}
      <div
        ref={gridRef}
        role="tabpanel"
        aria-label={
          trimmedQuery.length > 0 ? 'Search results' : activeCategory.label
        }
        className="flex-1 overflow-y-auto px-2 pb-2"
      >
        {visibleEmojis.length === 0 ? (
          <div className="flex h-full flex-col items-center justify-center px-4 text-center text-[14px] text-[var(--text-secondary)]">
            No emojis found for &ldquo;{trimmedQuery}&rdquo;
          </div>
        ) : (
          <div className="grid grid-cols-8 gap-0.5">
            {visibleEmojis.map((entry, idx) => (
              <button
                key={`${entry.name}-${idx}`}
                type="button"
                data-emoji-idx={idx}
                onClick={() => onSelect(entry.emoji)}
                onMouseEnter={() => setHovered(entry)}
                onFocus={() => setHovered(entry)}
                onKeyDown={(event) => handleGridKeyDown(event, idx)}
                aria-label={entry.name}
                title={entry.name}
                className="flex h-9 w-9 items-center justify-center rounded-[8px] text-[20px] leading-none transition-colors hover:bg-[var(--bg-hover)] focus-visible:bg-[var(--bg-hover)] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[var(--accent)]"
              >
                {entry.emoji}
              </button>
            ))}
          </div>
        )}
      </div>

      {/* Preview Footer */}
      <div className="flex h-8 shrink-0 items-center gap-2 border-t border-[var(--border-primary)] px-3 text-[12px] text-[var(--text-secondary)]">
        {hovered ? (
          <>
            <span className="text-[16px] leading-none" aria-hidden="true">
              {hovered.emoji}
            </span>
            <span className="truncate font-medium text-[var(--text-primary)]">
              {hovered.name}
            </span>
          </>
        ) : (
          <span>Select an emoji</span>
        )}
      </div>
    </div>
  );
}
