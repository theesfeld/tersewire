import { useEffect, useState, type CSSProperties, type MouseEvent } from 'react';
import type { User } from '../types/api';
import { resolveAssetUrl } from '../lib/basePath';
import { generateAvatarDataUri } from '../lib/text';

export type AvatarSize = 20 | 32 | 40 | 48 | 134;

export interface AvatarProps {
  /** User object (reads avatar_url, handle, display_name). */
  user?: Pick<User, 'handle' | 'display_name' | 'avatar_url'> | null;
  /** Optional explicit image URL override (e.g. local preview during profile edit). */
  src?: string | null;
  /** Handle fallback when `user` is omitted. */
  handle?: string;
  /** Display name fallback when `user` is omitted. */
  displayName?: string;
  /** Pixel diameter: standard presets are 20 | 32 | 40 | 48 | 134. Defaults to 40. */
  size?: AvatarSize | number;
  /** Renders the 4px profile cutout border matching var(--bg-primary). */
  ring?: boolean;
  /** Enables subtle X-style hover dim overlay. Defaults to true. */
  hoverOverlay?: boolean;
  /** Custom alt text; defaults to "{displayName} (@handle)". */
  alt?: string;
  className?: string;
  style?: CSSProperties;
  onClick?: (event: MouseEvent<HTMLButtonElement>) => void;
}

/**
 * Circular user avatar with local deterministic SVG fallback and subtle hover dim overlay.
 * Zero external avatar services and zero verification badges.
 */
export function Avatar({
  user,
  src,
  handle: handleProp,
  displayName: displayNameProp,
  size = 40,
  ring = false,
  hoverOverlay = true,
  alt,
  className = '',
  style,
  onClick,
}: AvatarProps) {
  const handle = handleProp ?? user?.handle ?? '';
  const displayName = displayNameProp ?? user?.display_name ?? '';
  const rawUrl = resolveAssetUrl(src !== undefined ? src : user?.avatar_url);

  const [imgFailed, setImgFailed] = useState(false);

  useEffect(() => {
    setImgFailed(false);
  }, [rawUrl]);

  const fallbackUri = generateAvatarDataUri(handle, displayName);
  const resolvedSrc = rawUrl && !imgFailed ? rawUrl : fallbackUri;
  const resolvedAlt =
    alt ??
    (displayName && handle
      ? `${displayName} (@${handle})`
      : displayName || (handle ? `@${handle}` : 'User avatar'));

  const dimensionStyle: CSSProperties = {
    width: `${size}px`,
    height: `${size}px`,
    ...(ring
      ? {
          border: '4px solid var(--bg-primary)',
        }
      : undefined),
    ...style,
  };

  const baseClassName = [
    'group relative inline-flex shrink-0 select-none overflow-hidden rounded-full bg-[var(--bg-tertiary)]',
    ring ? 'box-content' : '',
    className,
  ]
    .filter(Boolean)
    .join(' ');

  const content = (
    <>
      <img
        src={resolvedSrc}
        alt={resolvedAlt}
        width={size}
        height={size}
        draggable={false}
        decoding="async"
        loading={size >= 100 ? 'eager' : 'lazy'}
        onError={() => {
          if (rawUrl && !imgFailed) {
            setImgFailed(true);
          }
        }}
        className="block h-full w-full object-cover"
      />
      {hoverOverlay && (
        <span
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 rounded-full bg-black/0 transition-colors duration-150 group-hover:bg-black/15"
        />
      )}
    </>
  );

  if (onClick) {
    return (
      <button
        type="button"
        onClick={onClick}
        aria-label={resolvedAlt}
        className={`${baseClassName} cursor-pointer border-0 p-0 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent)]`}
        style={dimensionStyle}
      >
        {content}
      </button>
    );
  }

  return (
    <span className={baseClassName} style={dimensionStyle}>
      {content}
    </span>
  );
}
