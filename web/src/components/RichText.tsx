import { Fragment, useMemo, type MouseEvent } from 'react';
import { Link } from 'react-router-dom';
import { tokenizeBio, tokenizePostBody } from '../lib/text';

export interface PostRichTextProps {
  body: string;
  className?: string;
}

export interface BioRichTextProps {
  bio: string;
  className?: string;
}

function stopPropagation(event: MouseEvent<HTMLAnchorElement>) {
  event.stopPropagation();
}

/**
 * Renders a post body with interactive @mentions, #hashtags, and clean truncated https:// URLs.
 * Stops click propagation on links so clicking entities inside a PostCard never double-fires navigation.
 */
export function PostRichText({ body, className }: PostRichTextProps) {
  const segments = useMemo(() => tokenizePostBody(body), [body]);

  if (segments.length === 0) {
    return null;
  }

  return (
    <span className={className}>
      {segments.map((seg, idx) => {
        if (seg.type === 'mention') {
          return (
            <Link
              key={`m-${idx}-${seg.value}`}
              to={`/${encodeURIComponent(seg.value)}`}
              onClick={stopPropagation}
              className="text-[var(--accent)] hover:underline"
            >
              @{seg.value}
            </Link>
          );
        }

        if (seg.type === 'hashtag') {
          return (
            <Link
              key={`h-${idx}-${seg.value}`}
              to={`/search?q=${encodeURIComponent(`#${seg.value}`)}`}
              onClick={stopPropagation}
              className="text-[var(--accent)] hover:underline"
            >
              #{seg.value}
            </Link>
          );
        }

        if (seg.type === 'url' && /^https?:\/\//i.test(seg.value)) {
          return (
            <a
              key={`u-${idx}-${seg.value}`}
              href={seg.value}
              target="_blank"
              rel="noopener noreferrer"
              onClick={stopPropagation}
              title={seg.value}
              className="text-[var(--accent)] hover:underline"
            >
              {seg.display ?? seg.value}
            </a>
          );
        }

        return <Fragment key={`t-${idx}`}>{seg.value}</Fragment>;
      })}
    </span>
  );
}

/**
 * Renders a profile bio with @mentions and #hashtags ONLY.
 * Strictly NEVER linkifies URLs or domains (Anti-Bloat Invariant #4).
 */
export function BioRichText({ bio, className }: BioRichTextProps) {
  const segments = useMemo(() => tokenizeBio(bio), [bio]);

  if (segments.length === 0) {
    return null;
  }

  return (
    <span className={className}>
      {segments.map((seg, idx) => {
        if (seg.type === 'mention') {
          return (
            <Link
              key={`bm-${idx}-${seg.value}`}
              to={`/${encodeURIComponent(seg.value)}`}
              onClick={stopPropagation}
              className="text-[var(--accent)] hover:underline"
            >
              @{seg.value}
            </Link>
          );
        }

        if (seg.type === 'hashtag') {
          return (
            <Link
              key={`bh-${idx}-${seg.value}`}
              to={`/search?q=${encodeURIComponent(`#${seg.value}`)}`}
              onClick={stopPropagation}
              className="text-[var(--accent)] hover:underline"
            >
              #{seg.value}
            </Link>
          );
        }

        return <Fragment key={`bt-${idx}`}>{seg.value}</Fragment>;
      })}
    </span>
  );
}
