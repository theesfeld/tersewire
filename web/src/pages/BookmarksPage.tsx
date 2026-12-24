import { useCallback, useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { api, isAPIError } from '../api/client';
import { BrandMascot } from '../components/BrandAssets';
import { AlertCircleIcon, TrashIcon } from '../components/Icons';
import { PostCard } from '../components/PostCard';
import { PostSkeletonList } from '../components/Skeleton';
import { useAppStore } from '../store/useAppStore';
import type { Post } from '../types/api';

function mergeUniqueIds(primary: string[], secondary: string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const id of primary) {
    if (!seen.has(id)) {
      seen.add(id);
      out.push(id);
    }
  }
  for (const id of secondary) {
    if (!seen.has(id)) {
      seen.add(id);
      out.push(id);
    }
  }
  return out;
}

/**
 * Bookmarks Page (`/bookmarks`)
 * - Sticky header ("Bookmarks" + "@handle") + "Clear all" button with inline confirm modal.
 * - Reverse-chronological bookmarked posts with cursor pagination.
 * - Unbookmarking any post smoothly removes it from the list immediately.
 */
export function BookmarksPage() {
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const postsById = useAppStore((s) => s.posts);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const addToast = useAppStore((s) => s.addToast);

  const [postIds, setPostIds] = useState<string[]>([]);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const [confirmClearOpen, setConfirmClearOpen] = useState(false);
  const [clearing, setClearing] = useState(false);

  const sentinelRef = useRef<HTMLDivElement>(null);
  const reqIdRef = useRef(0);

  const fetchBookmarks = useCallback(
    async (mode: 'initial' | 'more', cursor?: string) => {
      if (!useAppStore.getState().currentUser) {
        setPostIds([]);
        setHasMore(false);
        setNextCursor(undefined);
        setLoading(false);
        return;
      }

      const reqId = ++reqIdRef.current;
      if (mode === 'initial') {
        setLoading(true);
        setError(null);
      } else {
        setLoadingMore(true);
      }

      try {
        const page = await api.getBookmarks(cursor, 20);
        if (reqId !== reqIdRef.current) return;

        const items = page.items ?? [];
        upsertPosts(items);
        const ids = items.map((p) => p.id);

        if (mode === 'initial') {
          setPostIds(ids);
        } else {
          setPostIds((prev) => mergeUniqueIds(prev, ids));
        }
        setNextCursor(page.next_cursor);
        setHasMore(Boolean(page.has_more && page.next_cursor));
        setError(null);
      } catch (err) {
        if (reqId !== reqIdRef.current) return;
        setError(isAPIError(err) ? err.message : 'Could not load bookmarks.');
      } finally {
        if (reqId === reqIdRef.current) {
          setLoading(false);
          setLoadingMore(false);
        }
      }
    },
    [upsertPosts],
  );

  useEffect(() => {
    if (!authChecked) return;
    if (!currentUser) {
      setLoading(false);
      return;
    }
    void fetchBookmarks('initial');
  }, [authChecked, currentUser, fetchBookmarks]);

  // Escape handler for inline confirm dialog
  useEffect(() => {
    if (!confirmClearOpen) return;

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        setConfirmClearOpen(false);
      }
    }

    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, [confirmClearOpen]);

  // Infinite scroll sentinel
  useEffect(() => {
    const sentinel = sentinelRef.current;
    if (!sentinel || !hasMore || loading || loadingMore || !nextCursor) return;

    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          void fetchBookmarks('more', nextCursor);
        }
      },
      { rootMargin: '320px 0px' },
    );

    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [hasMore, loading, loadingMore, nextCursor, fetchBookmarks]);

  // Keep visible list synced: removing a bookmark immediately drops the post from view
  const visiblePosts: Post[] = [];
  for (const id of postIds) {
    const post = postsById[id];
    if (!post) continue;
    const target = post.repost_of ?? post;
    if (target.bookmarked === false) continue;
    visiblePosts.push(post);
  }

  async function handleConfirmClearAll() {
    if (clearing) return;
    setClearing(true);
    try {
      await api.clearBookmarks();
      const clearedPosts = visiblePosts.map((p) => {
        const target = p.repost_of ?? p;
        return {
          ...target,
          bookmarked: false,
          bookmark_count: Math.max(0, target.bookmark_count - 1),
        };
      });
      if (clearedPosts.length > 0) {
        upsertPosts(clearedPosts);
      }
      setPostIds([]);
      setNextCursor(undefined);
      setHasMore(false);
      setConfirmClearOpen(false);
      addToast('Cleared all Bookmarks');
    } catch (err) {
      addToast(isAPIError(err) ? err.message : 'Could not clear bookmarks', 'error');
    } finally {
      setClearing(false);
    }
  }

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Header */}
      <div className="tw-sticky-header flex items-center justify-between gap-3 px-4">
        <div className="min-w-0">
          <h1 className="m-0 truncate text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            Bookmarks
          </h1>
          {currentUser && (
            <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
              @{currentUser.handle}
            </div>
          )}
        </div>

        {currentUser && visiblePosts.length > 0 && (
          <button
            type="button"
            onClick={() => setConfirmClearOpen(true)}
            className="inline-flex h-[32px] shrink-0 items-center gap-1.5 rounded-full border border-[var(--danger-border)] bg-transparent px-3 text-[13px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)]"
          >
            <TrashIcon size={15} />
            <span>Clear all</span>
          </button>
        )}
      </div>

      {/* Guest Guard */}
      {authChecked && !currentUser ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
          <BrandMascot size={108} className="mb-5" />
          <h2 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
            Save posts for later
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            Sign in to bookmark posts and come back to them anytime.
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
        <PostSkeletonList count={5} />
      ) : error && visiblePosts.length === 0 ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
          <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
          <p className="m-0 text-[15px] text-[var(--text-secondary)]">{error}</p>
          <button
            type="button"
            onClick={() => void fetchBookmarks('initial')}
            className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Try again
          </button>
        </div>
      ) : visiblePosts.length === 0 ? (
        <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-12">
          <BrandMascot size={108} className="mb-5" />
          <h2 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
            Save posts for later
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            Bookmark posts to easily find them again in the future. Your bookmarks are private.
          </p>
        </div>
      ) : (
        <section aria-label="Bookmarked posts">
          {visiblePosts.map((post) => (
            <PostCard
              key={post.id}
              post={post}
              onDeleted={(deletedId) =>
                setPostIds((prev) => prev.filter((pid) => pid !== deletedId))
              }
            />
          ))}

          {hasMore && nextCursor && (
            <div ref={sentinelRef} className="flex flex-col items-center py-5">
              {loadingMore ? (
                <span
                  aria-label="Loading more bookmarks"
                  className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                />
              ) : (
                <button
                  type="button"
                  onClick={() => void fetchBookmarks('more', nextCursor)}
                  className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                >
                  Load more
                </button>
              )}
            </div>
          )}
        </section>
      )}

      {/* Clear All Confirmation Modal */}
      {confirmClearOpen &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="tw-clear-bookmarks-title"
            onClick={() => setConfirmClearOpen(false)}
            className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="w-full max-w-[320px] rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] p-6 shadow-[var(--shadow-popover)]"
            >
              <h2
                id="tw-clear-bookmarks-title"
                className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]"
              >
                Clear all Bookmarks?
              </h2>
              <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
                This can&apos;t be undone and you&apos;ll remove all posts you&apos;ve added to your
                Bookmarks.
              </p>

              <div className="mt-6 flex flex-col gap-3">
                <button
                  type="button"
                  disabled={clearing}
                  onClick={() => void handleConfirmClearAll()}
                  className="h-[44px] w-full rounded-full border-0 bg-[var(--danger)] text-[15px] font-bold text-white transition-colors hover:bg-[var(--danger-hover)] disabled:opacity-60"
                >
                  {clearing ? 'Clearing…' : 'Clear'}
                </button>
                <button
                  type="button"
                  disabled={clearing}
                  onClick={() => setConfirmClearOpen(false)}
                  className="h-[44px] w-full rounded-full border border-[var(--border-subtle)] bg-transparent text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                >
                  Cancel
                </button>
              </div>
            </div>
          </div>,
          document.body,
        )}
    </div>
  );
}
