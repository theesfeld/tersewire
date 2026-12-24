import { useCallback, useEffect, useId } from 'react';
import { createPortal } from 'react-dom';
import { useAppStore, type FontSize } from '../store/useAppStore';
import type { AccentColor, ThemeMode } from '../types/api';
import { Avatar } from './Avatar';
import {
  BookmarkIcon,
  CloseIcon,
  LikeIcon,
  ReplyIcon,
  RepostIcon,
  ViewsIcon,
} from './Icons';

export interface DisplayModalProps {
  /** Optional controlled open state; defaults to store `displayModalOpen`. */
  open?: boolean;
  /** Optional close handler; defaults to `setDisplayModalOpen(false)`. */
  onClose?: () => void;
}

const FONT_SIZE_OPTIONS: ReadonlyArray<{
  value: FontSize;
  label: string;
  pxLabel: string;
}> = [
  { value: 'compact', label: 'Compact', pxLabel: '14px' },
  { value: 'default', label: 'Default', pxLabel: '15px' },
  { value: 'large', label: 'Large', pxLabel: '17px' },
];

const ACCENT_SWATCHES: ReadonlyArray<{
  value: AccentColor;
  label: string;
  hex: string;
  checkColor: string;
}> = [
  { value: 'blue', label: 'Blue', hex: '#1D9BF0', checkColor: '#FFFFFF' },
  { value: 'yellow', label: 'Yellow', hex: '#FFD400', checkColor: '#0F1419' },
  { value: 'pink', label: 'Pink', hex: '#F91880', checkColor: '#FFFFFF' },
  { value: 'purple', label: 'Purple', hex: '#7856FF', checkColor: '#FFFFFF' },
  { value: 'orange', label: 'Orange', hex: '#FF7A00', checkColor: '#FFFFFF' },
  { value: 'green', label: 'Green', hex: '#00BA7C', checkColor: '#FFFFFF' },
];

const THEME_OPTIONS: ReadonlyArray<{
  value: ThemeMode;
  label: string;
  bg: string;
  text: string;
  border: string;
}> = [
  {
    value: 'light',
    label: 'Light',
    bg: '#FFFFFF',
    text: '#0F1419',
    border: '#CFD9DE',
  },
  {
    value: 'dim',
    label: 'Dim',
    bg: '#15202B',
    text: '#F7F9F9',
    border: '#38444D',
  },
  {
    value: 'lights-out',
    label: 'Lights out',
    bg: '#000000',
    text: '#E7E9EA',
    border: '#2F3336',
  },
];

function SwatchSelectedMark({ color }: { color: string }) {
  return (
    <svg width={20} height={20} viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <path
        d="M5 12.5 9.75 17.25 19 7.5"
        stroke={color}
        strokeWidth={2.75}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

/**
 * X-exact Display customization modal:
 * - Live sample Tersewire post preview (zero badges) reflecting theme/accent/font-size instantly
 * - Font size selector (Compact, Default, Large)
 * - 6 Accent color swatches (blue, yellow, pink, purple, orange, green)
 * - 3 Background theme cards (Light, Dim, Lights out)
 */
export function DisplayModal({ open: openProp, onClose: onCloseProp }: DisplayModalProps) {
  const storeOpen = useAppStore((s) => s.displayModalOpen);
  const storeSetOpen = useAppStore((s) => s.setDisplayModalOpen);
  const theme = useAppStore((s) => s.theme);
  const accent = useAppStore((s) => s.accent);
  const fontSize = useAppStore((s) => s.fontSize);
  const setTheme = useAppStore((s) => s.setTheme);
  const setAccent = useAppStore((s) => s.setAccent);
  const setFontSize = useAppStore((s) => s.setFontSize);

  const open = openProp ?? storeOpen;
  const onClose = useCallback(() => {
    if (onCloseProp) {
      onCloseProp();
    } else {
      storeSetOpen(false);
    }
  }, [onCloseProp, storeSetOpen]);
  const titleId = useId();

  useEffect(() => {
    if (!open) return;

    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        onClose();
      }
    }

    window.addEventListener('keydown', handleKeyDown, { capture: true });
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener('keydown', handleKeyDown, { capture: true });
    };
  }, [open, onClose]);

  if (!open || typeof document === 'undefined') {
    return null;
  }

  const activeFontIndex = Math.max(
    0,
    FONT_SIZE_OPTIONS.findIndex((opt) => opt.value === fontSize),
  );
  const activeFontOption = FONT_SIZE_OPTIONS[activeFontIndex] ?? FONT_SIZE_OPTIONS[1];
  const progressPct = (activeFontIndex / (FONT_SIZE_OPTIONS.length - 1)) * 100;

  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      onClick={onClose}
      className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4 max-[687px]:p-0"
    >
      <div
        onClick={(event) => event.stopPropagation()}
        className="flex max-h-[90dvh] w-full max-w-[600px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)] max-[687px]:h-[100dvh] max-[687px]:max-h-[100dvh] max-[687px]:max-w-none max-[687px]:rounded-none max-[687px]:border-0"
      >
        {/* Header */}
        <div className="flex h-[53px] shrink-0 items-center justify-between border-b border-[var(--border-primary)] px-4">
          <button
            type="button"
            onClick={onClose}
            aria-label="Close display settings"
            className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <CloseIcon size={20} />
          </button>
          <span className="text-[15px] font-bold text-[var(--text-primary)]">Display</span>
          <div className="w-[34px]" aria-hidden="true" />
        </div>

        {/* Scrollable Content */}
        <div className="overflow-y-auto px-6 py-5 sm:px-8">
          <div className="text-center">
            <h2
              id={titleId}
              className="m-0 text-[23px] font-extrabold leading-7 text-[var(--text-primary)]"
            >
              Customize your view
            </h2>
            <p className="mb-0 mt-1.5 text-[15px] leading-5 text-[var(--text-secondary)]">
              These settings affect Tersewire on this browser and apply immediately.
            </p>
          </div>

          {/* Live Sample Post Preview Card (ZERO badges) */}
          <div
            aria-label="Live post preview"
            className="mt-5 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-primary)] px-4 py-3"
          >
            <div className="flex gap-3">
              <Avatar
                handle="tersewire"
                displayName="Tersewire"
                size={40}
                hoverOverlay={false}
              />
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-1 text-[15px] leading-5">
                  <span className="truncate font-bold text-[var(--text-primary)]">Tersewire</span>
                  <span className="truncate text-[var(--text-secondary)]">@tersewire</span>
                  <span className="text-[var(--text-secondary)]">·</span>
                  <span className="shrink-0 text-[var(--text-secondary)]">2m</span>
                </div>

                <p className="tw-post-body mb-0 mt-1">
                  At the heart of{' '}
                  <span className="text-[var(--accent)]">@tersewire</span> are short,
                  reverse-chronological posts — just text, photos, and{' '}
                  <span className="text-[var(--accent)]">#signal</span> with zero algorithms.
                </p>

                <div
                  aria-hidden="true"
                  className="tw-nums mt-3 flex max-w-[420px] items-center justify-between text-[13px] text-[var(--text-secondary)]"
                >
                  <span className="inline-flex items-center gap-1.5">
                    <ReplyIcon size={17} />
                    <span>4</span>
                  </span>
                  <span className="inline-flex items-center gap-1.5 text-[var(--repost)]">
                    <RepostIcon size={17} />
                    <span>12</span>
                  </span>
                  <span className="inline-flex items-center gap-1.5 text-[var(--like)]">
                    <LikeIcon size={17} active />
                    <span>48</span>
                  </span>
                  <span className="inline-flex items-center gap-1.5">
                    <ViewsIcon size={17} />
                    <span>310</span>
                  </span>
                  <span className="inline-flex items-center text-[var(--accent)]">
                    <BookmarkIcon size={17} active />
                  </span>
                </div>
              </div>
            </div>
          </div>

          {/* Font Size Selector */}
          <section className="mt-6" aria-labelledby="tw-display-fontsize-label">
            <div className="mb-2 flex items-baseline justify-between">
              <h3
                id="tw-display-fontsize-label"
                className="m-0 text-[13px] font-bold text-[var(--text-secondary)]"
              >
                Font size
              </h3>
              <span className="tw-nums text-[13px] font-medium text-[var(--text-secondary)]">
                {activeFontOption.label} · {activeFontOption.pxLabel}
              </span>
            </div>

            <div className="rounded-[16px] bg-[var(--bg-secondary)] px-4 py-4">
              <div className="flex items-center gap-4">
                <span
                  aria-hidden="true"
                  className="shrink-0 text-[13px] font-medium text-[var(--text-primary)]"
                >
                  Aa
                </span>

                <div className="relative flex flex-1 items-center justify-between py-2">
                  {/* Track Background */}
                  <div className="pointer-events-none absolute left-2 right-2 top-1/2 h-[4px] -translate-y-1/2 rounded-full bg-[var(--border-primary)]" />
                  {/* Active Track Fill */}
                  <div
                    className="pointer-events-none absolute left-2 top-1/2 h-[4px] -translate-y-1/2 rounded-full bg-[var(--accent)] transition-[width] duration-150"
                    style={{ width: `calc((100% - 16px) * ${progressPct / 100})` }}
                  />

                  {FONT_SIZE_OPTIONS.map((opt, idx) => {
                    const selected = opt.value === fontSize;
                    const filled = idx <= activeFontIndex;
                    return (
                      <button
                        key={opt.value}
                        type="button"
                        role="radio"
                        aria-checked={selected}
                        aria-label={`${opt.label} font size (${opt.pxLabel})`}
                        onClick={() => setFontSize(opt.value)}
                        className="relative z-10 flex h-8 w-8 items-center justify-center rounded-full border-0 bg-transparent p-0 transition-transform hover:scale-110"
                      >
                        <span
                          className={`block rounded-full transition-all ${
                            selected
                              ? 'h-[16px] w-[16px] bg-[var(--accent)] ring-4 ring-[var(--accent-tint)]'
                              : filled
                                ? 'h-[12px] w-[12px] bg-[var(--accent)]'
                                : 'h-[12px] w-[12px] bg-[var(--border-subtle)]'
                          }`}
                        />
                      </button>
                    );
                  })}
                </div>

                <span
                  aria-hidden="true"
                  className="shrink-0 text-[20px] font-medium text-[var(--text-primary)]"
                >
                  Aa
                </span>
              </div>

              <div className="mt-1 grid grid-cols-3 gap-2">
                {FONT_SIZE_OPTIONS.map((opt) => {
                  const selected = opt.value === fontSize;
                  return (
                    <button
                      key={`label-${opt.value}`}
                      type="button"
                      onClick={() => setFontSize(opt.value)}
                      className={`rounded-full border-0 py-1 text-[13px] leading-4 transition-colors ${
                        selected
                          ? 'bg-[var(--accent-tint)] font-bold text-[var(--accent)]'
                          : 'bg-transparent font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
                      }`}
                    >
                      {opt.label}
                    </button>
                  );
                })}
              </div>
            </div>
          </section>

          {/* 6 Accent Color Swatches */}
          <section className="mt-6" aria-labelledby="tw-display-color-label">
            <h3
              id="tw-display-color-label"
              className="mb-2 mt-0 text-[13px] font-bold text-[var(--text-secondary)]"
            >
              Color
            </h3>

            <div
              role="radiogroup"
              aria-labelledby="tw-display-color-label"
              className="flex flex-wrap items-center justify-around gap-3 rounded-[16px] bg-[var(--bg-secondary)] px-4 py-4"
            >
              {ACCENT_SWATCHES.map((swatch) => {
                const selected = accent === swatch.value;
                return (
                  <button
                    key={swatch.value}
                    type="button"
                    role="radio"
                    aria-checked={selected}
                    aria-label={swatch.label}
                    title={swatch.label}
                    onClick={() => setAccent(swatch.value)}
                    style={{ backgroundColor: swatch.hex }}
                    className={`flex h-[40px] w-[40px] items-center justify-center rounded-full border-0 transition-transform hover:scale-105 ${
                      selected ? 'ring-2 ring-[var(--text-primary)] ring-offset-2 ring-offset-[var(--bg-secondary)]' : ''
                    }`}
                  >
                    {selected && <SwatchSelectedMark color={swatch.checkColor} />}
                  </button>
                );
              })}
            </div>
          </section>

          {/* 3 Background Theme Cards */}
          <section className="mt-6" aria-labelledby="tw-display-bg-label">
            <h3
              id="tw-display-bg-label"
              className="mb-2 mt-0 text-[13px] font-bold text-[var(--text-secondary)]"
            >
              Background
            </h3>

            <div
              role="radiogroup"
              aria-labelledby="tw-display-bg-label"
              className="grid grid-cols-1 gap-3 rounded-[16px] bg-[var(--bg-secondary)] p-3 sm:grid-cols-3"
            >
              {THEME_OPTIONS.map((option) => {
                const selected = theme === option.value;
                return (
                  <button
                    key={option.value}
                    type="button"
                    role="radio"
                    aria-checked={selected}
                    onClick={() => setTheme(option.value)}
                    style={{
                      backgroundColor: option.bg,
                      color: option.text,
                      borderColor: selected ? 'var(--accent)' : option.border,
                    }}
                    className="flex h-[62px] items-center gap-3 rounded-[8px] border-2 px-3.5 text-left transition-transform active:scale-[0.98]"
                  >
                    <span
                      aria-hidden="true"
                      style={{
                        borderColor: selected ? 'var(--accent)' : option.border,
                        backgroundColor: selected ? 'var(--accent)' : 'transparent',
                      }}
                      className="flex h-[20px] w-[20px] shrink-0 items-center justify-center rounded-full border-2"
                    >
                      {selected && (
                        <svg width={12} height={12} viewBox="0 0 24 24" fill="none">
                          <path
                            d="M5 12.5 9.75 17.25 19 7.5"
                            stroke="var(--accent-text-on)"
                            strokeWidth={3.2}
                            strokeLinecap="round"
                            strokeLinejoin="round"
                          />
                        </svg>
                      )}
                    </span>
                    <span className="truncate text-[15px] font-bold leading-5">{option.label}</span>
                  </button>
                );
              })}
            </div>
          </section>

          {/* Done CTA */}
          <div className="mt-6 flex justify-center">
            <button
              type="button"
              onClick={onClose}
              className="h-[40px] min-w-[100px] rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
            >
              Done
            </button>
          </div>
        </div>
      </div>
    </div>,
    document.body,
  );
}
