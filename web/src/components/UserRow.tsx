import { useState, type MouseEvent, type ReactNode } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useAppStore } from '../store/useAppStore';
import type { User } from '../types/api';
import { Avatar } from './Avatar';
import { BioRichText } from './RichText';

export interface UserRowProps {
  user: User;
  /** Optional custom right-side action slot (e.g. Unmute or Unblock button in Settings). */
  actionSlot?: ReactNode;
  /** Whether to render the user's bio beneath the identity header. Defaults to true. */
  showBio?: boolean;
  /** Optional callback invoked when the user navigates to this account row. */
  onSelect?: (user: User) => void;
  className?: string;
}

function isInteractiveClick(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return Boolean(
    target.closest('a, button, input, textarea, select, [role="button"], [role="link"]'),
  );
}

/**
 * Reusable X-style account row for Followers, Following, People search, and Settings lists.
 * Strictly zero verification badges/checkmarks and zero bio links.
 */
export function UserRow({
  user,
  actionSlot,
  showBio = true,
  onSelect,
  className = '',
}: UserRowProps) {
  const navigate = useNavigate();
  const [hoveringAction, setHoveringAction] = useState(false);

  const liveUser =
    useAppStore(
      (s) => s.usersByHandle[user.handle.toLowerCase()] ?? s.usersById[user.id],
    ) ?? user;

  const currentUser = useAppStore((s) => s.currentUser);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const toggleFollow = useAppStore((s) => s.toggleFollow);
  const toggleBlock = useAppStore((s) => s.toggleBlock);

  const isSelf = currentUser?.id === liveUser.id;
  const isFollowing = Boolean(liveUser.is_following);
  const isRequested = Boolean(liveUser.follow_request_pending);
  const isFollowedBy = Boolean(liveUser.is_followed_by);
  const isBlocking = Boolean(liveUser.is_blocking);
  const profilePath = `/${encodeURIComponent(liveUser.handle)}`;

  function handleRowClick(event: MouseEvent<HTMLDivElement>) {
    if (
      event.defaultPrevented ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey ||
      event.button !== 0
    ) {
      return;
    }
    if (isInteractiveClick(event.target)) {
      return;
    }
    const selection = window.getSelection()?.toString();
    if (selection && selection.length > 0) {
      return;
    }
    onSelect?.(liveUser);
    navigate(profilePath);
  }

  function handleFollowClick(event: MouseEvent<HTMLButtonElement>) {
    event.stopPropagation();
    upsertUsers([liveUser]);
    void toggleFollow(liveUser.handle);
  }

  function handleUnblockClick(event: MouseEvent<HTMLButtonElement>) {
    event.stopPropagation();
    upsertUsers([liveUser]);
    void toggleBlock(liveUser.handle);
  }

  function stopLinkPropagation(event: MouseEvent<HTMLAnchorElement>) {
    event.stopPropagation();
    onSelect?.(liveUser);
  }

  return (
    <div
      onClick={handleRowClick}
      className={`flex cursor-pointer items-start gap-3 px-4 py-3 transition-colors duration-150 hover:bg-[var(--bg-post-hover)] ${className}`}
    >
      <Link
        to={profilePath}
        onClick={stopLinkPropagation}
        aria-label={`${liveUser.display_name} (@${liveUser.handle})`}
        className="shrink-0 rounded-full focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent)]"
      >
        <Avatar user={liveUser} size={40} />
      </Link>

      <div className="min-w-0 flex-1">
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0">
            <Link
              to={profilePath}
              onClick={stopLinkPropagation}
              className="block truncate text-[15px] font-bold leading-5 text-[var(--text-primary)] hover:underline"
            >
              {liveUser.display_name}
            </Link>

            <div className="flex flex-wrap items-center gap-1.5">
              <Link
                to={profilePath}
                onClick={stopLinkPropagation}
                className="truncate text-[15px] font-normal leading-5 text-[var(--text-secondary)]"
              >
                @{liveUser.handle}
              </Link>

              {isFollowedBy && !isSelf && (
                <span className="inline-flex shrink-0 items-center rounded-[4px] bg-[var(--bg-tertiary)] px-1.5 py-0.5 text-[11px] font-medium leading-3 text-[var(--text-secondary)]">
                  Follows you
                </span>
              )}
            </div>
          </div>

          {actionSlot !== undefined ? (
            <div
              onClick={(event) => event.stopPropagation()}
              className="shrink-0"
            >
              {actionSlot}
            </div>
          ) : !isSelf ? (
            <div className="shrink-0">
              {isBlocking ? (
                <button
                  type="button"
                  onClick={handleUnblockClick}
                  onMouseEnter={() => setHoveringAction(true)}
                  onMouseLeave={() => setHoveringAction(false)}
                  onFocus={() => setHoveringAction(true)}
                  onBlur={() => setHoveringAction(false)}
                  aria-label={`Unblock @${liveUser.handle}`}
                  className="inline-flex h-[34px] min-w-[96px] items-center justify-center rounded-full bg-[var(--danger)] px-4 text-[14px] font-bold leading-4 text-white transition-colors hover:bg-[var(--danger-hover)]"
                >
                  {hoveringAction ? 'Unblock' : 'Blocked'}
                </button>
              ) : isFollowing ? (
                <button
                  type="button"
                  onClick={handleFollowClick}
                  onMouseEnter={() => setHoveringAction(true)}
                  onMouseLeave={() => setHoveringAction(false)}
                  onFocus={() => setHoveringAction(true)}
                  onBlur={() => setHoveringAction(false)}
                  aria-label={`Unfollow @${liveUser.handle}`}
                  className="tw-following-btn inline-flex !h-[34px] items-center justify-center px-4 leading-4"
                >
                  {hoveringAction ? 'Unfollow' : 'Following'}
                </button>
              ) : isRequested ? (
                <button
                  type="button"
                  onClick={handleFollowClick}
                  onMouseEnter={() => setHoveringAction(true)}
                  onMouseLeave={() => setHoveringAction(false)}
                  onFocus={() => setHoveringAction(true)}
                  onBlur={() => setHoveringAction(false)}
                  aria-label={`Cancel follow request to @${liveUser.handle}`}
                  className="inline-flex h-[34px] min-w-[96px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[14px] font-bold leading-4 text-[var(--text-primary)] transition-colors hover:border-[var(--danger-border)] hover:bg-[var(--danger-tint)] hover:text-[var(--danger)]"
                >
                  {hoveringAction ? 'Cancel' : 'Requested'}
                </button>
              ) : (
                <button
                  type="button"
                  onClick={handleFollowClick}
                  aria-label={`Follow @${liveUser.handle}`}
                  className="inline-flex h-[34px] items-center justify-center rounded-full bg-[var(--btn-inverted-bg)] px-4 text-[14px] font-bold leading-4 text-[var(--btn-inverted-text)] transition-colors hover:bg-[var(--btn-inverted-hover)]"
                >
                  Follow
                </button>
              )}
            </div>
          ) : null}
        </div>

        {showBio && liveUser.bio.trim().length > 0 && (
          <div className="mt-1 whitespace-pre-wrap break-words text-[15px] leading-5 text-[var(--text-primary)]">
            <BioRichText bio={liveUser.bio} />
          </div>
        )}
      </div>
    </div>
  );
}
