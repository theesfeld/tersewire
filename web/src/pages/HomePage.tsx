import { useCallback, useEffect, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { BrandMascot } from '../components/BrandAssets';
import { POST_CREATED_EVENT } from '../components/ComposeModal';
import { Composer } from '../components/Composer';
import { AlertCircleIcon } from '../components/Icons';
import { PostCard } from '../components/PostCard';
import { PostSkeletonList } from '../components/Skeleton';
import { LOAD_NEW_POSTS_EVENT } from '../hooks/useKeyboardShortcuts';
import { useAppStore, type FeedKey } from '../store/useAppStore';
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
 * Home Timeline (`/home`)
 * - Two equal tabs ONLY: Following | Latest (strictly reverse-chronological; ZERO "For You" tab).
 * - Inline Composer below header when signed in.
 * - Live "Show N new posts" bar driven by SSE pendingNewPosts (never auto-jumps scroll).
 * - Infinite scroll via IntersectionObserver + "Load more" fallback with Snowflake cursor.
 */
export function HomePage() {
  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const postsById = useAppStore((s) => s.posts);
  const pendingNewPosts = useAppStore((s) => s.pendingNewPosts);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const clearPendingNewPosts = useAppStore((s) => s.clearPendingNewPosts);
  const openAuthModal = useAppStore((s) => s.openAuthModal);

  const showLatestTab = config.enable_global_latest_tab !== false || !currentUser;

  const [activeTab, setActiveTab] = useState<FeedKey>('latest');
  const [userChoseTab, setUserChoseTab] = useState(false);

  const [postIds, setPostIds] = useState<string[]>([]);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [loadingNew, setLoadingNew] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const sentinelRef = useRef<HTMLDivElement>(null);
  const requestIdRef = useRef(0);
  const currentUserId = currentUser?.id ?? null;
  const followingCount = currentUser?.following_count ?? 0;

  // Force Following tab if global Latest tab is disabled while signed in
  useEffect(() => {
    if (!authChecked) return;
    if (!showLatestTab && activeTab === 'latest') {
      setActiveTab('following');
    }
  }, [authChecked, showLatestTab, activeTab]);

  // Choose default tab once auth settles: Following if Latest disabled or signed in & following >= 1
  useEffect(() => {
    if (!authChecked || userChoseTab) return;
    if (!showLatestTab || (currentUserId && followingCount > 0)) {
      setActiveTab('following');
    } else {
      setActiveTab('latest');
    }
  }, [authChecked, showLatestTab, currentUserId, followingCount, userChoseTab]);

  // Reset user tab choice on sign-in / sign-out transitions
  const prevUserIdRef = useRef<string | null | undefined>(undefined);
  useEffect(() => {
    if (!authChecked) return;
    if (prevUserIdRef.current !== undefined && prevUserIdRef.current !== currentUserId) {
      setUserChoseTab(false);
    }
    prevUserIdRef.current = currentUserId;
  }, [authChecked, currentUserId]);

  const fetchFeed = useCallback(
    async (tab: FeedKey, mode: 'initial' | 'refresh' | 'more', cursor?: string) => {
      if (tab === 'following' && !useAppStore.getState().currentUser) {
        setPostIds([]);
        setNextCursor(undefined);
        setHasMore(false);
        setLoading(false);
        setLoadingMore(false);
        setLoadingNew(false);
        setError(null);
        return;
      }

      const reqId = ++requestIdRef.current;

      if (mode === 'initial') {
        setLoading(true);
        setError(null);
      } else if (mode === 'more') {
        setLoadingMore(true);
      } else {
        setLoadingNew(true);
      }

      try {
        const page =
          tab === 'following'
            ? await api.getFollowingTimeline(cursor, 20)
            : await api.getLatestTimeline(cursor, 20);

        if (reqId !== requestIdRef.current) return;

        const items = page.items ?? [];
        upsertPosts(items);
        const incomingIds = items.map((p) => p.id);

        if (mode === 'initial') {
          setPostIds(incomingIds);
          setNextCursor(page.next_cursor);
          setHasMore(Boolean(page.has_more && page.next_cursor));
          clearPendingNewPosts(tab);
        } else if (mode === 'refresh') {
          setPostIds((prev) => mergeUniqueIds(incomingIds, prev));
          clearPendingNewPosts(tab);
        } else {
          setPostIds((prev) => mergeUniqueIds(prev, incomingIds));
          setNextCursor(page.next_cursor);
          setHasMore(Boolean(page.has_more && page.next_cursor));
        }
        setError(null);
      } catch (err) {
        if (reqId !== requestIdRef.current) return;
        const message = isAPIError(err)
          ? err.message
          : 'Could not load timeline. Please try again.';
        setError(message);
      } finally {
        if (reqId === requestIdRef.current) {
          setLoading(false);
          setLoadingMore(false);
          setLoadingNew(false);
        }
      }
    },
    [upsertPosts, clearPendingNewPosts],
  );

  // Initial load whenever activeTab or signed-in user changes
  useEffect(() => {
    if (!authChecked) return;
    void fetchFeed(activeTab, 'initial');
  }, [authChecked, activeTab, currentUserId, fetchFeed]);

  // Optimistically prepend newly created top-level/quote posts (inline or modal)
  const prependPost = useCallback((post: Post) => {
    if (post.in_reply_to_post_id) return;
    setPostIds((prev) => mergeUniqueIds([post.id], prev));
  }, []);

  useEffect(() => {
    function handlePostCreated(event: Event) {
      const custom = event as CustomEvent<Post>;
      if (custom.detail?.id) {
        prependPost(custom.detail);
      }
    }

    window.addEventListener(POST_CREATED_EVENT, handlePostCreated);
    return () => {
      window.removeEventListener(POST_CREATED_EVENT, handlePostCreated);
    };
  }, [prependPost]);

  // Listen to `.` keyboard shortcut (LOAD_NEW_POSTS_EVENT)
  useEffect(() => {
    function handleLoadNewShortcut() {
      void fetchFeed(activeTab, 'refresh');
    }

    window.addEventListener(LOAD_NEW_POSTS_EVENT, handleLoadNewShortcut);
    return () => {
      window.removeEventListener(LOAD_NEW_POSTS_EVENT, handleLoadNewShortcut);
    };
  }, [activeTab, fetchFeed]);

  // Infinite scroll sentinel
  useEffect(() => {
    const sentinel = sentinelRef.current;
    if (!sentinel || !hasMore || loading || loadingMore || !nextCursor) {
      return;
    }

    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          void fetchFeed(activeTab, 'more', nextCursor);
        }
      },
      { rootMargin: '320px 0px' },
    );

    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [activeTab, hasMore, loading, loadingMore, nextCursor, fetchFeed]);

  function handleSelectTab(nextTab: FeedKey) {
    setUserChoseTab(true);
    if (nextTab === activeTab) {
      window.scrollTo({ top: 0, behavior: 'smooth' });
      if (pendingNewPosts[nextTab] > 0) {
        void fetchFeed(nextTab, 'refresh');
      }
      return;
    }
    setActiveTab(nextTab);
  }

  function handlePostDeleted(deletedId: string) {
    setPostIds((prev) => prev.filter((id) => id !== deletedId));
  }

  const pendingCount = pendingNewPosts[activeTab];
  const visiblePosts: Post[] = [];
  for (const id of postIds) {
    const post = postsById[id];
    if (post) {
      visiblePosts.push(post);
    }
  }

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky 53px Translucent Header: Following | Latest (or Following-only when Latest disabled) */}
      <div
        role="tablist"
        aria-label="Home timelines"
        className="tw-sticky-header flex w-full items-stretch"
      >
        <button
          type="button"
          role="tab"
          aria-selected={activeTab === 'following'}
          title="Reverse-chronological · Newest first"
          onClick={() => handleSelectTab('following')}
          className={`relative flex flex-1 items-center justify-center border-0 bg-transparent px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
            activeTab === 'following'
              ? 'font-bold text-[var(--text-primary)]'
              : 'font-medium text-[var(--text-secondary)]'
          }`}
        >
          <span>Following</span>
          {activeTab === 'following' && (
            <span
              aria-hidden="true"
              className="absolute bottom-0 h-[4px] min-w-[70px] rounded-full bg-[var(--accent)]"
            />
          )}
        </button>

        {showLatestTab && (
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === 'latest'}
            title="Reverse-chronological · Newest first"
            onClick={() => handleSelectTab('latest')}
            className={`relative flex flex-1 items-center justify-center border-0 bg-transparent px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
              activeTab === 'latest'
                ? 'font-bold text-[var(--text-primary)]'
                : 'font-medium text-[var(--text-secondary)]'
            }`}
          >
            <span>Latest</span>
            {activeTab === 'latest' && (
              <span
                aria-hidden="true"
                className="absolute bottom-0 h-[4px] min-w-[56px] rounded-full bg-[var(--accent)]"
              />
            )}
          </button>
        )}
      </div>

      {/* Inline Composer below header when signed in (desktop/tablet; mobile uses FAB) */}
      {currentUser && (
        <div className="border-b border-[var(--border-primary)] max-[687px]:hidden">
          <Composer mode="inline" onPosted={prependPost} />
        </div>
      )}

      {/* Live "Show N new posts" Bar from SSE Stream (never auto-jumps scroll) */}
      {pendingCount > 0 && !(activeTab === 'following' && !currentUser) && (
        <button
          type="button"
          disabled={loadingNew}
          onClick={() => void fetchFeed(activeTab, 'refresh')}
          className="tw-nums flex h-[48px] w-full items-center justify-center border-0 border-b border-[var(--border-primary)] bg-transparent text-[15px] font-normal text-[var(--accent)] transition-colors hover:bg-[var(--bg-post-hover)] disabled:opacity-60"
        >
          {loadingNew
            ? 'Loading new posts…'
            : `Show ${pendingCount.toLocaleString('en-US')} new ${pendingCount === 1 ? 'post' : 'posts'}`}
        </button>
      )}

      {/* Guest state on Following tab */}
      {authChecked && !currentUser && activeTab === 'following' ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
          <BrandMascot size={108} className="mb-5" />
          <h1 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
            Follow people you care about
          </h1>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            Sign in to build your reverse-chronological Following feed, or browse the live Latest
            stream right now.
          </p>
          <div className="mt-6 flex flex-wrap items-center gap-3">
            <button
              type="button"
              onClick={() => openAuthModal('login')}
              className="inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
            >
              Sign in
            </button>
            {showLatestTab && (
              <button
                type="button"
                onClick={() => handleSelectTab('latest')}
                className="inline-flex h-[44px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
              >
                Browse Latest
              </button>
            )}
          </div>
        </div>
      ) : loading ? (
        <PostSkeletonList count={6} />
      ) : error && visiblePosts.length === 0 ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
          <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
          <p className="m-0 text-[15px] leading-5 text-[var(--text-secondary)]">{error}</p>
          <button
            type="button"
            onClick={() => void fetchFeed(activeTab, 'initial')}
            className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Try again
          </button>
        </div>
      ) : visiblePosts.length === 0 ? (
        activeTab === 'following' ? (
          <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
            <BrandMascot size={108} className="mb-5" />
            <h1 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
              Welcome to {config.name || 'Tersewire'}
            </h1>
            <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
              {showLatestTab
                ? 'Your Following timeline is strictly chronological. Switch to Latest or explore accounts to start following people.'
                : 'Your Following timeline is strictly chronological. Explore accounts to start following people.'}
            </p>
            <div className="mt-6 flex flex-wrap items-center gap-3">
              {showLatestTab && (
                <button
                  type="button"
                  onClick={() => handleSelectTab('latest')}
                  className="inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
                >
                  Switch to Latest
                </button>
              )}
              <Link
                to="/explore"
                className="inline-flex h-[44px] items-center justify-center rounded-full border border-[var(--border-subtle)] px-5 text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
              >
                Explore
              </Link>
            </div>
          </div>
        ) : (
          <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
            <BrandMascot size={108} className="mb-5" />
            <h1 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
              Nothing on the wire yet
            </h1>
            <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
              Be the first to publish a short post to the reverse-chronological timeline.
            </p>
          </div>
        )
      ) : (
        <section aria-label={activeTab === 'following' ? 'Following timeline' : 'Latest timeline'}>
          {visiblePosts.map((post) => (
            <PostCard key={post.id} post={post} onDeleted={handlePostDeleted} />
          ))}

          {/* Infinite Scroll Sentinel + Load More Fallback */}
          {hasMore && nextCursor ? (
            <div ref={sentinelRef} className="flex flex-col items-center py-5">
              {loadingMore ? (
                <span
                  aria-label="Loading more posts"
                  className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                />
              ) : (
                <button
                  type="button"
                  onClick={() => void fetchFeed(activeTab, 'more', nextCursor)}
                  className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                >
                  Load more
                </button>
              )}
            </div>
          ) : (
            <div className="px-4 py-8 text-center text-[13px] text-[var(--text-secondary)]">
              You&apos;re all caught up · Reverse-chronological
            </div>
          )}
        </section>
      )}
    </div>
  );
}
