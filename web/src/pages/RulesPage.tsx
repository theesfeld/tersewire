import { Fragment, useEffect, useState, type ReactNode } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { AlertCircleIcon, ArrowLeftIcon, TersewireLogo } from '../components/Icons';
import { useAppStore } from '../store/useAppStore';
import type { RulesResponse } from '../types/api';

type MarkdownBlock =
  | { type: 'h1' | 'h2' | 'h3'; text: string }
  | { type: 'hr' }
  | { type: 'blockquote'; lines: string[] }
  | { type: 'ul'; items: string[] }
  | { type: 'ol'; items: string[] }
  | { type: 'p'; text: string };

/**
 * Pure-React Markdown block parser (strictly React elements, zero raw HTML injection).
 * Supports headings, bullet/numbered lists, blockquotes, horizontal rules, and paragraphs.
 */
function parseMarkdownBlocks(raw: string): MarkdownBlock[] {
  const normalized = raw.replace(/\r\n?/g, '\n');
  const lines = normalized.split('\n');
  const blocks: MarkdownBlock[] = [];

  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    const trimmed = line.trim();

    if (trimmed === '') {
      i += 1;
      continue;
    }

    // Horizontal rule
    if (/^(-{3,}|\*{3,}|_{3,})$/.test(trimmed)) {
      blocks.push({ type: 'hr' });
      i += 1;
      continue;
    }

    // Headings (#, ##, ###)
    const headingMatch = /^(#{1,3})\s+(.+)$/.exec(trimmed);
    if (headingMatch) {
      const level = headingMatch[1].length;
      const text = headingMatch[2].trim();
      blocks.push({
        type: level === 1 ? 'h1' : level === 2 ? 'h2' : 'h3',
        text,
      });
      i += 1;
      continue;
    }

    // Blockquote (> ...)
    if (trimmed.startsWith('>')) {
      const quoteLines: string[] = [];
      while (i < lines.length && lines[i].trim().startsWith('>')) {
        quoteLines.push(lines[i].trim().replace(/^>\s?/, ''));
        i += 1;
      }
      blocks.push({ type: 'blockquote', lines: quoteLines });
      continue;
    }

    // Unordered list (- or *)
    if (/^[-*+]\s+/.test(trimmed)) {
      const items: string[] = [];
      while (i < lines.length && /^[-*+]\s+/.test(lines[i].trim())) {
        items.push(lines[i].trim().replace(/^[-*+]\s+/, ''));
        i += 1;
      }
      blocks.push({ type: 'ul', items });
      continue;
    }

    // Ordered list (1. ...)
    if (/^\d+\.\s+/.test(trimmed)) {
      const items: string[] = [];
      while (i < lines.length && /^\d+\.\s+/.test(lines[i].trim())) {
        items.push(lines[i].trim().replace(/^\d+\.\s+/, ''));
        i += 1;
      }
      blocks.push({ type: 'ol', items });
      continue;
    }

    // Paragraph (join contiguous non-structural lines)
    const paraLines: string[] = [];
    while (i < lines.length) {
      const cur = lines[i].trim();
      if (
        cur === '' ||
        /^(-{3,}|\*{3,}|_{3,})$/.test(cur) ||
        /^#{1,3}\s+/.test(cur) ||
        cur.startsWith('>') ||
        /^[-*+]\s+/.test(cur) ||
        /^\d+\.\s+/.test(cur)
      ) {
        break;
      }
      paraLines.push(cur);
      i += 1;
    }
    if (paraLines.length > 0) {
      blocks.push({ type: 'p', text: paraLines.join(' ') });
    }
  }

  return blocks;
}

/**
 * Pure-React inline emphasis parser (`code`, **bold**, *italic*) — never injects raw HTML.
 */
function renderInlineMarkdown(text: string): ReactNode[] {
  const tokenRegex = /(`[^`]+`|\*\*[^*]+\*\*|\*[^*]+\*)/g;
  const parts: ReactNode[] = [];
  let lastIndex = 0;
  let match: RegExpExecArray | null;
  let keyIdx = 0;

  while ((match = tokenRegex.exec(text)) !== null) {
    if (match.index > lastIndex) {
      parts.push(<Fragment key={`t-${keyIdx++}`}>{text.slice(lastIndex, match.index)}</Fragment>);
    }

    const token = match[0];
    if (token.startsWith('`') && token.endsWith('`') && token.length > 2) {
      parts.push(
        <code
          key={`c-${keyIdx++}`}
          className="rounded-[4px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-1.5 py-0.5 font-mono text-[13px] text-[var(--text-primary)]"
        >
          {token.slice(1, -1)}
        </code>,
      );
    } else if (token.startsWith('**') && token.endsWith('**') && token.length > 4) {
      parts.push(
        <strong key={`b-${keyIdx++}`} className="font-bold text-[var(--text-primary)]">
          {token.slice(2, -2)}
        </strong>,
      );
    } else if (token.startsWith('*') && token.endsWith('*') && token.length > 2) {
      parts.push(
        <em key={`i-${keyIdx++}`} className="italic">
          {token.slice(1, -1)}
        </em>,
      );
    } else {
      parts.push(<Fragment key={`r-${keyIdx++}`}>{token}</Fragment>);
    }

    lastIndex = match.index + token.length;
  }

  if (lastIndex < text.length) {
    parts.push(<Fragment key={`t-${keyIdx++}`}>{text.slice(lastIndex)}</Fragment>);
  }

  return parts;
}

/**
 * Clean X-styled `/rules` page fetching `api.getRules()` and safely rendering
 * operator markdown rules alongside Tersewire's core architectural guarantees.
 */
export function RulesPage() {
  const navigate = useNavigate();
  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);

  const [rules, setRules] = useState<RulesResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [reloadTick, setReloadTick] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    setLoading(true);
    setError(null);

    api
      .getRules(controller.signal)
      .then((res) => {
        if (controller.signal.aborted) return;
        setRules(res);
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        setError(isAPIError(err) ? err.message : 'Unable to load instance rules right now.');
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setLoading(false);
        }
      });

    return () => controller.abort();
  }, [reloadTick]);

  const instanceName = config.name?.trim() || 'Tersewire';
  const maxPostChars = config.max_post_chars || 256;
  const rulesMarkdown = rules?.rules_markdown?.trim() ?? '';
  const contactEmail = rules?.contact_email?.trim() || config.contact_email?.trim() || '';
  const blocks = rulesMarkdown ? parseMarkdownBlocks(rulesMarkdown) : [];

  const coreGuarantees = [
    'Strictly reverse-chronological timelines — zero algorithmic ranking or "For You" feeds',
    `Concise posts capped at ${maxPostChars} characters (graphemes)`,
    'Zero links in profile bios — enforced at database, API, and interface layers',
    'Zero verification badges, checkmarks, paid tiers, ads, or AI widgets',
    'Zero user reach or engagement analytics — plain read-only view counters only',
    '100% self-hosted — zero external CDNs, font fetches, or third-party trackers',
  ] as const;

  function handleBack() {
    if (window.history.length > 1) {
      navigate(-1);
    } else {
      navigate(currentUser || config.allow_guest_browsing ? '/home' : '/');
    }
  }

  return (
    <div className="flex min-h-[100dvh] flex-1 flex-col bg-[var(--bg-primary)] text-[var(--text-primary)]">
      {/* Sticky Header */}
      <header className="tw-sticky-header flex items-center gap-4 px-4">
        <button
          type="button"
          onClick={handleBack}
          aria-label="Back"
          className="flex h-[36px] w-[36px] shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <ArrowLeftIcon size={20} />
        </button>

        <div className="min-w-0 flex-1">
          <h1 className="m-0 truncate text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
            Instance Rules
          </h1>
          <p className="m-0 truncate text-[13px] leading-4 text-[var(--text-secondary)]">
            {instanceName}
          </p>
        </div>

        <Link
          to={currentUser || config.allow_guest_browsing ? '/home' : '/'}
          aria-label={instanceName}
          className="flex h-[34px] w-[34px] shrink-0 items-center justify-center rounded-full text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <TersewireLogo size={22} />
        </Link>
      </header>

      <div className="mx-auto flex w-full max-w-[600px] flex-1 flex-col gap-6 px-4 py-6 sm:px-6">
        {/* Operator Rules Section */}
        <section aria-label="Community rules">
          {loading ? (
            <div className="flex flex-col gap-3 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-5">
              <div className="tw-skeleton h-5 w-2/5 rounded-full" />
              <div className="tw-skeleton h-4 w-full rounded-full" />
              <div className="tw-skeleton h-4 w-5/6 rounded-full" />
              <div className="tw-skeleton h-4 w-3/4 rounded-full" />
            </div>
          ) : error ? (
            <div
              role="alert"
              className="flex flex-col items-start gap-3 rounded-[16px] border border-[var(--danger-border)] bg-[var(--danger-tint)] p-4 text-[14px] text-[var(--danger)]"
            >
              <div className="flex items-start gap-2.5">
                <AlertCircleIcon size={18} className="mt-0.5 shrink-0" />
                <span>{error}</span>
              </div>
              <button
                type="button"
                onClick={() => setReloadTick((n) => n + 1)}
                className="inline-flex h-[34px] items-center rounded-full border border-[var(--danger-border)] bg-transparent px-4 text-[13px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)]"
              >
                Retry
              </button>
            </div>
          ) : blocks.length > 0 ? (
            <article className="flex flex-col gap-3.5 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-primary)] p-5">
              {blocks.map((block, idx) => {
                switch (block.type) {
                  case 'h1':
                    return (
                      <h2
                        key={idx}
                        className="mb-0 mt-1 text-[22px] font-extrabold leading-7 text-[var(--text-primary)] first:mt-0"
                      >
                        {renderInlineMarkdown(block.text)}
                      </h2>
                    );
                  case 'h2':
                    return (
                      <h3
                        key={idx}
                        className="mb-0 mt-2 text-[18px] font-extrabold leading-6 text-[var(--text-primary)] first:mt-0"
                      >
                        {renderInlineMarkdown(block.text)}
                      </h3>
                    );
                  case 'h3':
                    return (
                      <h4
                        key={idx}
                        className="mb-0 mt-1 text-[16px] font-bold leading-5 text-[var(--text-primary)] first:mt-0"
                      >
                        {renderInlineMarkdown(block.text)}
                      </h4>
                    );
                  case 'hr':
                    return <hr key={idx} className="my-1 border-0 border-t border-[var(--border-primary)]" />;
                  case 'blockquote':
                    return (
                      <blockquote
                        key={idx}
                        className="m-0 border-l-[3px] border-[var(--accent)] pl-3.5 text-[15px] leading-6 text-[var(--text-secondary)]"
                      >
                        {block.lines.map((line, lineIdx) => (
                          <p key={lineIdx} className="m-0">
                            {renderInlineMarkdown(line)}
                          </p>
                        ))}
                      </blockquote>
                    );
                  case 'ul':
                    return (
                      <ul
                        key={idx}
                        className="m-0 list-disc space-y-1.5 pl-5 text-[15px] leading-6 text-[var(--text-primary)]"
                      >
                        {block.items.map((item, itemIdx) => (
                          <li key={itemIdx}>{renderInlineMarkdown(item)}</li>
                        ))}
                      </ul>
                    );
                  case 'ol':
                    return (
                      <ol
                        key={idx}
                        className="m-0 list-decimal space-y-1.5 pl-5 text-[15px] leading-6 text-[var(--text-primary)]"
                      >
                        {block.items.map((item, itemIdx) => (
                          <li key={itemIdx}>{renderInlineMarkdown(item)}</li>
                        ))}
                      </ol>
                    );
                  case 'p':
                    return (
                      <p
                        key={idx}
                        className="m-0 text-[15px] leading-6 text-[var(--text-primary)]"
                      >
                        {renderInlineMarkdown(block.text)}
                      </p>
                    );
                }
              })}
            </article>
          ) : (
            <div className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-5">
              <h2 className="m-0 text-[17px] font-extrabold leading-6 text-[var(--text-primary)]">
                Community Guidelines
              </h2>
              <p className="mb-0 mt-1.5 text-[14px] leading-5 text-[var(--text-secondary)]">
                The operator of {instanceName} has not published custom community rules yet. All
                accounts follow the core Tersewire guarantees listed below.
              </p>
            </div>
          )}
        </section>

        {/* Core Tersewire Guarantees */}
        <section
          aria-label="Tersewire core guarantees"
          className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-5"
        >
          <h2 className="m-0 text-[17px] font-extrabold leading-6 text-[var(--text-primary)]">
            Core Tersewire Guarantees
          </h2>
          <p className="mb-0 mt-1 text-[13px] leading-5 text-[var(--text-secondary)]">
            Architectural invariants enforced across every Tersewire server:
          </p>
          <ul className="mb-0 mt-3 list-disc space-y-2 pl-5 text-[14px] leading-5 text-[var(--text-primary)]">
            {coreGuarantees.map((item) => (
              <li key={item}>{item}</li>
            ))}
          </ul>
        </section>

        {/* Operator Contact */}
        {contactEmail && (
          <section
            aria-label="Operator contact"
            className="flex flex-wrap items-center justify-between gap-3 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-5 py-4"
          >
            <div>
              <h2 className="m-0 text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                Instance Operator Contact
              </h2>
              <p className="mb-0 mt-0.5 text-[13px] leading-4 text-[var(--text-secondary)]">
                Questions about moderation, reports, or this server
              </p>
            </div>
            <a
              href={`mailto:${contactEmail}`}
              className="inline-flex h-[36px] items-center rounded-full border border-[var(--border-subtle)] px-4 font-mono text-[13px] font-semibold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
            >
              {contactEmail}
            </a>
          </section>
        )}
      </div>
    </div>
  );
}
