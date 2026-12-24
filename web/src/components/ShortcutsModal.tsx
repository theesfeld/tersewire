import { Fragment, useEffect } from 'react';
import { createPortal } from 'react-dom';
import { CloseIcon, KeyboardIcon } from './Icons';

export interface ShortcutsModalProps {
  open: boolean;
  onClose: () => void;
}

interface ShortcutRow {
  label: string;
  /** Each inner array is a key chord or alternative; separator joins groups. */
  keys: readonly string[];
  joiner?: 'then' | 'or' | '+' | '/';
}

interface ShortcutGroup {
  title: string;
  items: readonly ShortcutRow[];
}

const SHORTCUT_GROUPS: readonly ShortcutGroup[] = [
  {
    title: 'Navigation',
    items: [
      { label: 'Next / Previous post', keys: ['j', 'k'], joiner: '/' },
      { label: 'Open focused post', keys: ['Enter', 'o'], joiner: 'or' },
      { label: 'Focus search', keys: ['/'] },
      { label: 'Load new posts & scroll to top', keys: ['.'] },
      { label: 'Go to Home', keys: ['g', 'h'], joiner: 'then' },
      { label: 'Go to Explore', keys: ['g', 'e'], joiner: 'then' },
      { label: 'Go to Notifications', keys: ['g', 'n'], joiner: 'then' },
      { label: 'Go to Bookmarks', keys: ['g', 'b'], joiner: 'then' },
      { label: 'Go to Profile', keys: ['g', 'p'], joiner: 'then' },
    ],
  },
  {
    title: 'Actions',
    items: [
      { label: 'Like / Unlike focused post', keys: ['l'] },
      { label: 'Repost / Quote focused post', keys: ['t'] },
      { label: 'Reply to focused post', keys: ['r'] },
      { label: 'Bookmark / Unbookmark focused post', keys: ['b'] },
    ],
  },
  {
    title: 'Composer',
    items: [
      { label: 'New post', keys: ['n'] },
      { label: 'Submit active post or reply', keys: ['Cmd/Ctrl', 'Enter'], joiner: '+' },
      { label: 'Close modal, popover, or blur input', keys: ['Esc'] },
      { label: 'Toggle keyboard shortcuts', keys: ['?'] },
    ],
  },
];

/**
 * Clean X-style modal listing all keyboard shortcuts grouped by Navigation, Actions, and Composer.
 */
export function ShortcutsModal({ open, onClose }: ShortcutsModalProps) {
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

  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby="tw-shortcuts-modal-title"
      onClick={onClose}
      className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
    >
      <div
        onClick={(event) => event.stopPropagation()}
        className="flex max-h-[88dvh] w-full max-w-[600px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)]"
      >
        {/* Sticky Header */}
        <div className="flex h-[53px] shrink-0 items-center gap-4 border-b border-[var(--border-primary)] px-4">
          <button
            type="button"
            onClick={onClose}
            aria-label="Close keyboard shortcuts"
            className="flex h-[34px] w-[34px] items-center justify-center rounded-full text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <CloseIcon size={20} />
          </button>
          <div className="flex items-center gap-2">
            <KeyboardIcon size={20} className="text-[var(--accent)]" />
            <h2
              id="tw-shortcuts-modal-title"
              className="m-0 text-[20px] font-bold leading-6 text-[var(--text-primary)]"
            >
              Keyboard shortcuts
            </h2>
          </div>
        </div>

        {/* Shortcut Groups */}
        <div className="overflow-y-auto px-5 py-4">
          <div className="grid grid-cols-1 gap-6 sm:grid-cols-2">
            {SHORTCUT_GROUPS.map((group) => (
              <section
                key={group.title}
                className={group.title === 'Navigation' ? 'sm:row-span-2' : ''}
              >
                <h3 className="mb-2.5 mt-0 text-[13px] font-bold uppercase tracking-wider text-[var(--text-secondary)]">
                  {group.title}
                </h3>
                <ul className="m-0 list-none space-y-2 p-0">
                  {group.items.map((row) => (
                    <li
                      key={row.label}
                      className="flex items-center justify-between gap-3 rounded-[8px] py-1 text-[14px] leading-5"
                    >
                      <span className="text-[var(--text-primary)]">{row.label}</span>
                      <span className="flex shrink-0 items-center gap-1">
                        {row.keys.map((keyLabel, idx) => (
                          <Fragment key={`${row.label}-${keyLabel}-${idx}`}>
                            {idx > 0 && row.joiner && (
                              <span className="px-0.5 text-[11px] font-medium text-[var(--text-secondary)]">
                                {row.joiner}
                              </span>
                            )}
                            <kbd className="inline-flex h-[26px] min-w-[26px] items-center justify-center rounded-[6px] border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-1.5 font-mono text-[12px] font-bold leading-none text-[var(--text-primary)]">
                              {keyLabel}
                            </kbd>
                          </Fragment>
                        ))}
                      </span>
                    </li>
                  ))}
                </ul>
              </section>
            ))}
          </div>
        </div>

        {/* Footer Hint */}
        <div className="border-t border-[var(--border-primary)] px-5 py-3 text-[13px] text-[var(--text-secondary)]">
          Shortcuts are disabled while typing in text fields, except{' '}
          <kbd className="rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-1 py-0.5 font-mono text-[11px] font-bold text-[var(--text-primary)]">
            Cmd/Ctrl+Enter
          </kbd>{' '}
          and{' '}
          <kbd className="rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-1 py-0.5 font-mono text-[11px] font-bold text-[var(--text-primary)]">
            Esc
          </kbd>
          .
        </div>
      </div>
    </div>,
    document.body,
  );
}
