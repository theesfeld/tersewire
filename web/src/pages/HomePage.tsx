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

type HomeTab = FeedKey | `list:${string}`;

function isListTab(tab: HomeTab): tab is `list:${string}` {
  return tab.startsWith('list:');
}

function extractListId(tab: `list:${string}`): string {
  return tab.slice(5);
}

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
 * - Strictly reverse-chronological tabs: Following | Latest (if enabled) | Pinned Lists.
 * - ZERO "For You" / algorithmic ranking tab.
 * - Inline Composer below header when signed in.
 * - Timeline Read-Position Marker (`You're caught up to here` divider + Jump to unread / Mark caught up pills).
 * - Live "Show N new posts" bar driven by SSE pendingNewPosts (never auto-jumps scroll).
 * - Infinite scroll via IntersectionObserver + "Load more" fallback with Snowflake cursor.
 */
export function HomePage() {
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <HomePageContent key={currentUserId ?? 'guest'} />;
}

function HomePageContent() {
  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const postsById = useAppStore((s) => s.posts);
  const pendingNewPosts = useAppStore((s) => s.pendingNewPosts);
  const pinnedLists = useAppStore((s) => s.pinnedLists);
  const fetchPinnedLists = useAppStore((s) => s.fetchPinnedLists);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const clearPendingNewPosts = useAppStore((s) => s.clearPendingNewPosts);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const addToast = useAppStore((s) => s.addToast);

  const showLatestTab = config.enable_global_latest_tab !== false;

  const [activeTab, setActiveTab] = useState<HomeTab>(() =>
    !showLatestTab || (currentUser && currentUser.following_count > 0)
      ? 'following'
      : 'latest',
  );
  const [userChoseTab, setUserChoseTab] = useState(false);

  const [postIds, setPostIds] = useState<string[]>([]);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [loadingNew, setLoadingNew] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Timeline Read-Position Marker state
  const [markerPostId, setMarkerPostId] = useState<string | null>(null);
  const [savingMarker, setSavingMarker] = useState(false);

  const sentinelRef = useRef<HTMLDivElement>(null);
  const markerDividerRef = useRef<HTMLDivElement>(null);
  const activeTabRef = useRef<HomeTab>(activeTab);
  const requestIdRef = useRef(0);
  const feedAbortRef = useRef<AbortController | null>(null);
  const currentUserId = currentUser?.id ?? null;
  const followingCount = currentUser?.following_count ?? 0;

  // Keep activeTabRef in sync with activeTab for post-await stale-tab guards
  useEffect(() => {
    activeTabRef.current = activeTab;
  }, [activeTab]);

  // Abort any in-flight timeline request on unmount
  useEffect(() => {
    return () => {
      feedAbortRef.current?.abort();
      feedAbortRef.current = null;
      requestIdRef.current += 1;
    };
  }, []);

  // Refresh pinned lists whenever signed-in user changes
  useEffect(() => {
    if (!authChecked || !currentUserId) return;
    void fetchPinnedLists();
  }, [authChecked, currentUserId, fetchPinnedLists]);

  // Force Following tab if global Latest tab is disabled, or if an active pinned list is removed
  useEffect(() => {
    if (!authChecked) return;
    if (!showLatestTab && activeTab === 'latest') {
      setActiveTab('following');
      return;
    }
    if (isListTab(activeTab)) {
      const listId = extractListId(activeTab);
      if (!currentUserId || (pinnedLists.length > 0 && !pinnedLists.some((l) => l.id === listId))) {
        setActiveTab(showLatestTab ? 'latest' : 'following');
      }
    }
  }, [authChecked, showLatestTab, activeTab, currentUserId, pinnedLists]);

  // Choose default tab once auth settles: Following if Latest disabled or signed in & following >= 1
  useEffect(() => {
    if (!authChecked || userChoseTab) return;
    if (!showLatestTab || (currentUserId && followingCount > 0)) {
      setActiveTab('following');
    } else {
      setActiveTab('latest');
    }
  }, [authChecked, showLatestTab, currentUserId, followingCount, userChoseTab]);

  const fetchFeed = useCallback(
    async (tab: HomeTab, mode: 'initial' | 'refresh' | 'more', cursor?: string) => {
      const state = useAppStore.getState();
      const signedInUser = state.currentUser;
      const expectedUserId = signedInUser?.id ?? null;
      const latestAllowed = state.config.enable_global_latest_tab !== false;
      if (
        (!signedInUser && state.config.allow_guest_browsing === false) ||
        (tab === 'latest' && !latestAllowed) ||
        ((tab === 'following' || isListTab(tab)) && !signedInUser)
      ) {
        feedAbortRef.current?.abort();
        feedAbortRef.current = null;
        requestIdRef.current += 1;
        setPostIds([]);
        setNextCursor(undefined);
        setHasMore(false);
        setMarkerPostId(null);
        setLoading(false);
        setLoadingMore(false);
        setLoadingNew(false);
        setError(null);
        return;
      }

      feedAbortRef.current?.abort();
      const controller = new AbortController();
      feedAbortRef.current = controller;
      const reqId = ++requestIdRef.current;

      if (mode === 'initial') {
        setPostIds([]);
        setNextCursor(undefined);
        setHasMore(false);
        setMarkerPostId(null);
        setLoading(true);
        setLoadingMore(false);
        setLoadingNew(false);
        setError(null);
      } else if (mode === 'more') {
        setLoadingMore(true);
      } else {
        setLoadingNew(true);
      }

      try {
        const timelinePromise =
          tab === 'following'
            ? api.getFollowingTimeline(cursor, 20, controller.signal)
            : tab === 'latest'
              ? api.getLatestTimeline(cursor, 20, controller.signal)
              : api.getListTimeline(extractListId(tab), cursor, 20, controller.signal);

        const markerPromise =
          mode === 'initial' && signedInUser
            ? api.getTimelineMarker(tab, controller.signal).catch(() => ({ marker: null }))
            : null;

        const [page, markerRes] = await Promise.all([
          timelinePromise,
          markerPromise ?? Promise.resolve(null),
        ]);

        if (
          controller.signal.aborted ||
          reqId !== requestIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }

        const items = page.items ?? [];
        upsertPosts(items);
        const incomingIds = items.map((p) => p.id);

        if (mode === 'initial') {
          setPostIds(incomingIds);
          setNextCursor(page.next_cursor);
          setHasMore(Boolean(page.has_more && page.next_cursor));
          if (markerRes) {
            setMarkerPostId(markerRes.marker?.last_read_post_id ?? null);
          } else if (!signedInUser) {
            setMarkerPostId(null);
          }
          if (!isListTab(tab)) {
            clearPendingNewPosts(tab);
          }
        } else if (mode === 'refresh') {
          setPostIds((prev) => mergeUniqueIds(incomingIds, prev));
          if (!isListTab(tab)) {
            clearPendingNewPosts(tab);
          }
        } else {
          setPostIds((prev) => mergeUniqueIds(prev, incomingIds));
          setNextCursor(page.next_cursor);
          setHasMore(Boolean(page.has_more && page.next_cursor));
        }
        setError(null);
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== requestIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        const message = isAPIError(err)
          ? err.message
          : 'Could not load timeline. Please try again.';
        setError(message);
      } finally {
        if (feedAbortRef.current === controller) {
          feedAbortRef.current = null;
        }
        if (
          !controller.signal.aborted &&
          reqId === requestIdRef.current &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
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
    if (activeTab === 'latest' && !showLatestTab) return;
    void fetchFeed(activeTab, 'initial');
    return () => {
      feedAbortRef.current?.abort();
      feedAbortRef.current = null;
      requestIdRef.current += 1;
    };
  }, [authChecked, activeTab, showLatestTab, currentUserId, fetchFeed]);

  // Optimistically prepend newly created top-level/quote posts (inline or modal)
  const prependPost = useCallback((post: Post) => {
    if (post.in_reply_to_post_id) return;
    if (isListTab(activeTab)) return;
    setPostIds((prev) => mergeUniqueIds([post.id], prev));
  }, [activeTab]);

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

  function handleSelectTab(nextTab: HomeTab) {
    setUserChoseTab(true);
    if (nextTab === activeTab) {
      window.scrollTo({ top: 0, behavior: 'smooth' });
      if (!isListTab(nextTab) && pendingNewPosts[nextTab] > 0) {
        void fetchFeed(nextTab, 'refresh');
      }
      return;
    }
    activeTabRef.current = nextTab;
    setActiveTab(nextTab);
  }

  function handlePostDeleted(deletedId: string) {
    setPostIds((prev) => prev.filter((id) => id !== deletedId));
  }

  async function handleMarkCaughtUp(postId: string) {
    if (!currentUser || savingMarker) return;
    const expectedUserId = currentUser.id;
    const targetTab = activeTab;
    setSavingMarker(true);
    try {
      const { marker } = await api.setTimelineMarker(targetTab, postId);
      if (
        activeTabRef.current !== targetTab ||
        useAppStore.getState().currentUser?.id !== expectedUserId
      ) {
        return;
      }
      setMarkerPostId(marker?.last_read_post_id ?? postId);
      addToast('Marked caught up');
    } catch (err) {
      if (
        activeTabRef.current !== targetTab ||
        useAppStore.getState().currentUser?.id !== expectedUserId
      ) {
        return;
      }
      addToast(isAPIError(err) ? err.message : 'Could not save read position', 'error');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setSavingMarker(false);
      }
    }
  }

  function handleJumpToUnread() {
    markerDividerRef.current?.scrollIntoView({ behavior: 'smooth', block: 'center' });
  }

  const pendingCount = isListTab(activeTab) ? 0 : pendingNewPosts[activeTab];
  const activePinnedList = isListTab(activeTab)
    ? pinnedLists.find((l) => l.id === extractListId(activeTab)) ?? null
    : null;

  const visiblePosts: Post[] = [];
  for (const id of postIds) {
    const post = postsById[id];
    if (post) {
      visiblePosts.push(post);
    }
  }

  const topPostId = visiblePosts[0]?.id ?? null;
  const markerIndex = markerPostId
    ? visiblePosts.findIndex((p) => p.id === markerPostId)
    : -1;
  const hasUnreadAboveMarker = markerIndex > 0;
  const isCaughtUpAtTop = Boolean(topPostId && markerPostId === topPostId);

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky 53px Translucent Header: Following | Latest | Pinned Chronological Lists */}
      <div
        role="tablist"
        aria-label="Home timelines"
        className="tw-sticky-header flex w-full items-stretch overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
      >
        <button
          type="button"
          role="tab"
          aria-selected={activeTab === 'following'}
          title="Reverse-chronological · Newest first"
          onClick={() => handleSelectTab('following')}
          className={`relative flex shrink-0 flex-1 items-center justify-center whitespace-nowrap border-0 bg-transparent px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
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
            className={`relative flex shrink-0 flex-1 items-center justify-center whitespace-nowrap border-0 bg-transparent px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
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

        {currentUser &&
          pinnedLists.map((list) => {
            const tabKey: HomeTab = `list:${list.id}`;
            const selected = activeTab === tabKey;
            return (
              <button
                key={list.id}
                type="button"
                role="tab"
                aria-selected={selected}
                title={`Pinned list: ${list.name} · Reverse-chronological`}
                onClick={() => handleSelectTab(tabKey)}
                className={`relative flex shrink-0 flex-1 items-center justify-center whitespace-nowrap border-0 bg-transparent px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
                  selected
                    ? 'font-bold text-[var(--text-primary)]'
                    : 'font-medium text-[var(--text-secondary)]'
                }`}
              >
                <span className="max-w-[140px] truncate">{list.name}</span>
                {selected && (
                  <span
                    aria-hidden="true"
                    className="absolute bottom-0 h-[4px] min-w-[56px] rounded-full bg-[var(--accent)]"
                  />
                )}
              </button>
            );
          })}
      </div>

      {/* Inline Composer below header when signed in (desktop/tablet; mobile uses FAB) */}
      {currentUser && !isListTab(activeTab) && (
        <div className="border-b border-[var(--border-primary)] max-[687px]:hidden">
          <Composer mode="inline" onPosted={prependPost} />
        </div>
      )}

      {/* Timeline Read-Position Micro-Pill Bar */}
      {currentUser && !loading && visiblePosts.length > 0 && topPostId && (
        <div className="flex items-center justify-between gap-2 border-b border-[var(--border-primary)] bg-[var(--bg-secondary)]/50 px-4 py-1.5 text-[12px] text-[var(--text-secondary)]">
          <span className="truncate">
            {hasUnreadAboveMarker
              ? `${markerIndex} new ${markerIndex === 1 ? 'post' : 'posts'} since last read`
              : isCaughtUpAtTop
                ? 'Caught up to newest post'
                : 'Reverse-chronological'}
          </span>
          <div className="flex shrink-0 items-center gap-1.5">
            {hasUnreadAboveMarker && (
              <button
                type="button"
                onClick={handleJumpToUnread}
                className="inline-flex h-6 items-center rounded-full border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2.5 text-[12px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
              >
                Jump to unread
              </button>
            )}
            {!isCaughtUpAtTop && (
              <button
                type="button"
                disabled={savingMarker}
                onClick={() => void handleMarkCaughtUp(topPostId)}
                className="inline-flex h-6 items-center rounded-full border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2.5 text-[12px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
              >
                {savingMarker ? 'Saving…' : 'Mark caught up'}
              </button>
            )}
          </div>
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
            {showLatestTab
              ? 'Sign in to build your reverse-chronological Following feed, or browse the live Latest stream right now.'
              : 'Sign in to build your reverse-chronological Following feed.'}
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
        isListTab(activeTab) ? (
          <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
            <BrandMascot size={108} className="mb-5" />
            <h1 className="m-0 text-[28px] font-extrabold leading-[34px] text-[var(--text-primary)]">
              {activePinnedList ? `${activePinnedList.name} is quiet` : 'No posts in this list'}
            </h1>
            <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
              Posts from members of this chronological list will appear here newest first.
            </p>
            <Link
              to={`/lists/${encodeURIComponent(extractListId(activeTab))}`}
              className="mt-5 inline-flex h-[40px] items-center justify-center rounded-full border border-[var(--border-subtle)] px-5 text-[14px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
            >
              Manage list
            </Link>
          </div>
        ) : activeTab === 'following' ? (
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
        <section
          aria-label={
            activeTab === 'following'
              ? 'Following timeline'
              : activeTab === 'latest'
                ? 'Latest timeline'
                : `${activePinnedList?.name ?? 'Pinned list'} timeline`
          }
        >
          {visiblePosts.map((post) => (
            <div key={post.id}>
              {markerPostId === post.id && (
                <div
                  ref={markerDividerRef}
                  role="separator"
                  aria-label="Read position marker"
                  className="flex items-center gap-3 border-b border-[var(--border-primary)] bg-[var(--bg-secondary)]/60 px-4 py-2 text-[12px] font-semibold text-[var(--text-secondary)]"
                >
                  <span aria-hidden="true" className="h-px flex-1 bg-[var(--border-subtle)]" />
                  <span>You&apos;re caught up to here</span>
                  <span aria-hidden="true" className="h-px flex-1 bg-[var(--border-subtle)]" />
                </div>
              )}
              <PostCard post={post} onDeleted={handlePostDeleted} />
            </div>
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
