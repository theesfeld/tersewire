import { useCallback, useEffect, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api, isAPIError, type NotificationFilter } from '../api/client';
import { Avatar } from '../components/Avatar';
import { BrandMascot } from '../components/BrandAssets';
import {
  AlertCircleIcon,
  LikeIcon,
  ProfileIcon,
  QuoteIcon,
  ReplyIcon,
  RepostIcon,
} from '../components/Icons';
import { PostRichText } from '../components/RichText';
import { PostSkeletonList } from '../components/Skeleton';
import { formatExactTime, formatRelativeTime } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { Notification, NotificationType } from '../types/api';

function getActionCopy(type: NotificationType): string {
  switch (type) {
    case 'LIKE':
      return 'liked your post';
    case 'REPOST':
      return 'reposted your post';
    case 'REPLY':
      return 'replied to your post';
    case 'QUOTE':
      return 'quoted your post';
    case 'MENTION':
      return 'mentioned you';
    case 'FOLLOW':
      return 'followed you';
    case 'FOLLOW_REQUEST':
      return 'requested to follow you';
  }
}

function NotificationTypeIcon({ type }: { type: NotificationType }) {
  switch (type) {
    case 'LIKE':
      return <LikeIcon size={24} active className="text-[var(--like)]" />;
    case 'REPOST':
      return <RepostIcon size={24} className="text-[var(--repost)]" />;
    case 'REPLY':
      return <ReplyIcon size={22} className="text-[var(--accent)]" />;
    case 'QUOTE':
      return <QuoteIcon size={22} className="text-[var(--accent)]" />;
    case 'MENTION':
      return (
        <span
          aria-hidden="true"
          className="text-[22px] font-extrabold leading-none text-[var(--accent)]"
        >
          @
        </span>
      );
    case 'FOLLOW':
    case 'FOLLOW_REQUEST':
      return <ProfileIcon size={24} active className="text-[var(--accent)]" />;
  }
}

/**
 * Notifications Page (`/notifications`)
 * - Sticky header ("Notifications") + TWO TABS: All | Mentions.
 * - Automatically calls `api.markNotificationsRead()` and resets `unreadNotifications` to 0 on view.
 * - Distinct icon per type, Actor avatar & display name (ZERO badges), action copy, timestamp, and post snippet.
 */
export function NotificationsPage() {
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <NotificationsPageContent key={currentUserId ?? 'guest'} />;
}

function NotificationsPageContent() {
  const navigate = useNavigate();

  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const setUnreadNotifications = useAppStore((s) => s.setUnreadNotifications);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const upsertPosts = useAppStore((s) => s.upsertPosts);

  const [filter, setFilter] = useState<NotificationFilter>('all');
  const [items, setItems] = useState<Notification[]>([]);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const sentinelRef = useRef<HTMLDivElement>(null);
  const reqIdRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    return () => {
      abortRef.current?.abort();
      abortRef.current = null;
      reqIdRef.current += 1;
    };
  }, []);

  const fetchNotifications = useCallback(
    async (activeFilter: NotificationFilter, mode: 'initial' | 'more', cursor?: string) => {
      const expectedUserId = useAppStore.getState().currentUser?.id;
      if (!expectedUserId) {
        abortRef.current?.abort();
        abortRef.current = null;
        reqIdRef.current += 1;
        setItems([]);
        setHasMore(false);
        setNextCursor(undefined);
        setLoading(false);
        setLoadingMore(false);
        setError(null);
        return;
      }

      abortRef.current?.abort();
      const controller = new AbortController();
      abortRef.current = controller;
      const reqId = ++reqIdRef.current;

      if (mode === 'initial') {
        setItems([]);
        setNextCursor(undefined);
        setHasMore(false);
        setLoading(true);
        setLoadingMore(false);
        setError(null);
      } else {
        setLoadingMore(true);
      }

      try {
        const page = await api.getNotifications(activeFilter, cursor, 25, controller.signal);
        if (
          controller.signal.aborted ||
          reqId !== reqIdRef.current ||
          useAppStore.getState().currentUser?.id !== expectedUserId
        ) {
          return;
        }

        const incoming = page.items ?? [];
        const actors = incoming.map((n) => n.actor).filter(Boolean);
        const posts = incoming.map((n) => n.post).filter((p): p is NonNullable<typeof p> => Boolean(p));
        if (actors.length > 0) upsertUsers(actors);
        if (posts.length > 0) upsertPosts(posts);

        if (mode === 'initial') {
          setItems(incoming);
        } else {
          setItems((prev) => {
            const seen = new Set(prev.map((n) => n.id));
            return [...prev, ...incoming.filter((n) => !seen.has(n.id))];
          });
        }
        setNextCursor(page.next_cursor);
        setHasMore(Boolean(page.has_more && page.next_cursor));
        setError(null);
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== reqIdRef.current ||
          useAppStore.getState().currentUser?.id !== expectedUserId
        ) {
          return;
        }
        setError(isAPIError(err) ? err.message : 'Could not load notifications.');
      } finally {
        if (abortRef.current === controller) {
          abortRef.current = null;
        }
        if (
          !controller.signal.aborted &&
          reqId === reqIdRef.current &&
          useAppStore.getState().currentUser?.id === expectedUserId
        ) {
          setLoading(false);
          setLoadingMore(false);
        }
      }
    },
    [upsertUsers, upsertPosts],
  );

  const currentUserId = currentUser?.id ?? null;

  // Fetch notifications and mark read on view
  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId) {
      abortRef.current?.abort();
      abortRef.current = null;
      reqIdRef.current += 1;
      setItems([]);
      setNextCursor(undefined);
      setHasMore(false);
      setError(null);
      setLoading(false);
      setLoadingMore(false);
      return;
    }

    void fetchNotifications(filter, 'initial');
    setUnreadNotifications(0);
    api.markNotificationsRead().catch(() => {
      // Non-blocking read receipt
    });

    return () => {
      abortRef.current?.abort();
      abortRef.current = null;
      reqIdRef.current += 1;
    };
  }, [authChecked, currentUserId, filter, fetchNotifications, setUnreadNotifications]);

  // Infinite scroll sentinel
  useEffect(() => {
    const sentinel = sentinelRef.current;
    if (!sentinel || !hasMore || loading || loadingMore || !nextCursor) return;

    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          void fetchNotifications(filter, 'more', nextCursor);
        }
      },
      { rootMargin: '320px 0px' },
    );

    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [filter, hasMore, loading, loadingMore, nextCursor, fetchNotifications]);

  function getDestination(notification: Notification): string {
    if (notification.post) {
      return `/${encodeURIComponent(notification.post.author.handle)}/status/${encodeURIComponent(notification.post.id)}`;
    }
    return `/${encodeURIComponent(notification.actor.handle)}`;
  }

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Header + Two Tabs (All | Mentions) */}
      <div className="sticky top-0 z-[var(--z-sticky)] border-b border-[var(--border-primary)] bg-[var(--bg-sticky-header)] backdrop-blur-md">
        <div className="flex h-[53px] items-center px-4">
          <h1 className="m-0 text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            Notifications
          </h1>
        </div>

        {currentUser && (
          <div role="tablist" aria-label="Notification filters" className="flex w-full">
            <button
              type="button"
              role="tab"
              aria-selected={filter === 'all'}
              onClick={() => setFilter('all')}
              className={`relative flex h-[48px] flex-1 items-center justify-center border-0 bg-transparent px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
                filter === 'all'
                  ? 'font-bold text-[var(--text-primary)]'
                  : 'font-medium text-[var(--text-secondary)]'
              }`}
            >
              <span>All</span>
              {filter === 'all' && (
                <span
                  aria-hidden="true"
                  className="absolute bottom-0 h-[4px] min-w-[52px] rounded-full bg-[var(--accent)]"
                />
              )}
            </button>

            <button
              type="button"
              role="tab"
              aria-selected={filter === 'mentions'}
              onClick={() => setFilter('mentions')}
              className={`relative flex h-[48px] flex-1 items-center justify-center border-0 bg-transparent px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
                filter === 'mentions'
                  ? 'font-bold text-[var(--text-primary)]'
                  : 'font-medium text-[var(--text-secondary)]'
              }`}
            >
              <span>Mentions</span>
              {filter === 'mentions' && (
                <span
                  aria-hidden="true"
                  className="absolute bottom-0 h-[4px] min-w-[74px] rounded-full bg-[var(--accent)]"
                />
              )}
            </button>
          </div>
        )}
      </div>

      {/* Guest Guard */}
      {authChecked && !currentUser ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
          <BrandMascot size={108} className="mb-5" />
          <h2 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
            Stay in the loop
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            Sign in to see replies, mentions, reposts, likes, and new followers in chronological
            order.
          </p>
          <button
            type="button"
            onClick={() => openAuthModal('login')}
            className="mt-6 inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Sign in
          </button>
        </div>
      ) : loading ? (
        <PostSkeletonList count={6} />
      ) : error && items.length === 0 ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
          <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
          <p className="m-0 text-[15px] text-[var(--text-secondary)]">{error}</p>
          <button
            type="button"
            onClick={() => void fetchNotifications(filter, 'initial')}
            className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Try again
          </button>
        </div>
      ) : items.length === 0 ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
          <BrandMascot size={108} className="mb-5" />
          <h2 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
            {filter === 'mentions' ? 'Nothing to see here — yet' : 'No notifications yet'}
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            {filter === 'mentions'
              ? "When someone mentions you in a post or reply, you'll find it here."
              : "From likes to reposts and replies, this is where all your activity happens."}
          </p>
        </div>
      ) : (
        <section aria-label="Notifications list">
          {items.map((n) => {
            const dest = getDestination(n);
            const actorProfilePath = `/${encodeURIComponent(n.actor.handle)}`;
            const relative = formatRelativeTime(n.created_at);
            const exact = formatExactTime(n.created_at);

            return (
              <article
                key={n.id}
                onClick={(event) => {
                  const target = event.target as HTMLElement | null;
                  if (target?.closest('a, button')) return;
                  navigate(dest);
                }}
                className={`flex cursor-pointer gap-3 border-b border-[var(--border-primary)] px-4 py-3 transition-colors duration-150 hover:bg-[var(--bg-post-hover)] ${
                  !n.read ? 'bg-[var(--bg-unread)]' : ''
                }`}
              >
                {/* Left Type Icon Column */}
                <div className="flex w-[40px] shrink-0 justify-end pt-1">
                  <NotificationTypeIcon type={n.type} />
                </div>

                {/* Right Content Column */}
                <div className="min-w-0 flex-1">
                  <div className="flex items-center justify-between gap-2">
                    <Link
                      to={actorProfilePath}
                      aria-label={`${n.actor.display_name} (@${n.actor.handle})`}
                      className="inline-flex rounded-full"
                    >
                      <Avatar user={n.actor} size={32} />
                    </Link>

                    <time
                      dateTime={n.created_at}
                      title={exact}
                      className="tw-nums shrink-0 text-[13px] leading-4 text-[var(--text-secondary)]"
                    >
                      {relative}
                    </time>
                  </div>

                  <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-primary)]">
                    <Link
                      to={actorProfilePath}
                      className="font-bold text-[var(--text-primary)] hover:underline"
                    >
                      {n.actor.display_name}
                    </Link>{' '}
                    <span className="text-[var(--text-secondary)]">{getActionCopy(n.type)}</span>
                  </p>

                  {n.post && (
                    <div className="mt-1.5 line-clamp-3 whitespace-pre-wrap break-words text-[15px] leading-5 text-[var(--text-secondary)]">
                      {n.post.body.trim().length > 0 ? (
                        <PostRichText body={n.post.body} />
                      ) : n.post.media && n.post.media.length > 0 ? (
                        <span className="italic">
                          [{n.post.media.length === 1 ? 'Photo' : `${n.post.media.length} photos`}]
                        </span>
                      ) : null}
                    </div>
                  )}
                </div>
              </article>
            );
          })}

          {hasMore && nextCursor && (
            <div ref={sentinelRef} className="flex flex-col items-center py-5">
              {loadingMore ? (
                <span
                  aria-label="Loading more notifications"
                  className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                />
              ) : (
                <button
                  type="button"
                  onClick={() => void fetchNotifications(filter, 'more', nextCursor)}
                  className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                >
                  Load more
                </button>
              )}
            </div>
          )}
        </section>
      )}
    </div>
  );
}
