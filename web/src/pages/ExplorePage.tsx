import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { AlertCircleIcon, CloseIcon, HashIcon, SearchIcon } from '../components/Icons';
import { PostCard } from '../components/PostCard';
import { PostSkeletonList, UserRowSkeletonList } from '../components/Skeleton';
import { UserRow } from '../components/UserRow';
import { formatFullCount } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { ActiveTag, Post, User } from '../types/api';

type SearchTab = 'latest' | 'people';

const OPERATOR_HINTS = [
  { token: 'from:ada', label: 'from:ada' },
  { token: '#systems', label: '#systems' },
  { token: '"exact phrase"', label: '"exact phrase"' },
] as const;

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
 * Explore & Search Page (`/explore` and `/search?q=...`)
 * - Sticky X-style search pill with `data-search-input="true"`, clear button, and operator hint chips.
 * - Empty query (`/explore`): Active Tags (24h pure raw counts, unranked) + Latest chronological firehose.
 * - Active query (`/search?q=...`): TWO TABS ONLY — Latest (reverse-chronological posts) & People.
 * - ZERO "Top" / algorithmic search tab.
 */
export function ExplorePage() {
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <ExplorePageContent key={currentUserId ?? 'guest'} />;
}

function ExplorePageContent() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const urlQuery = (searchParams.get('q') ?? '').trim();

  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const postsById = useAppStore((s) => s.posts);
  const storeActiveTags = useAppStore((s) => s.activeTags);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const upsertUsers = useAppStore((s) => s.upsertUsers);

  const currentUserId = currentUser?.id ?? null;
  const globalLatestEnabled = config.enable_global_latest_tab !== false;

  const [inputValue, setInputValue] = useState(urlQuery);
  const [inputFocused, setInputFocused] = useState(false);
  const [searchTab, setSearchTab] = useState<SearchTab>('latest');

  // Active tags for /explore
  const [tags, setTags] = useState<ActiveTag[]>(storeActiveTags);
  const [loadingTags, setLoadingTags] = useState(false);

  // Posts stream (either /explore Latest firehose or /search Latest posts)
  const [postIds, setPostIds] = useState<string[]>([]);
  const [postCursor, setPostCursor] = useState<string | undefined>(undefined);
  const [postHasMore, setPostHasMore] = useState(false);
  const [loadingPosts, setLoadingPosts] = useState(() => Boolean(urlQuery) || globalLatestEnabled);
  const [loadingMorePosts, setLoadingMorePosts] = useState(false);
  const [postError, setPostError] = useState<string | null>(null);

  // People results (/search People tab)
  const [people, setPeople] = useState<User[]>([]);
  const [peopleCursor, setPeopleCursor] = useState<string | undefined>(undefined);
  const [peopleHasMore, setPeopleHasMore] = useState(false);
  const [loadingPeople, setLoadingPeople] = useState(false);
  const [loadingMorePeople, setLoadingMorePeople] = useState(false);
  const [peopleError, setPeopleError] = useState<string | null>(null);

  const inputRef = useRef<HTMLInputElement>(null);
  const sentinelRef = useRef<HTMLDivElement>(null);
  const postReqIdRef = useRef(0);
  const postAbortRef = useRef<AbortController | null>(null);
  const peopleReqIdRef = useRef(0);
  const peopleAbortRef = useRef<AbortController | null>(null);

  // Abort any in-flight requests on unmount
  useEffect(() => {
    return () => {
      postAbortRef.current?.abort();
      postAbortRef.current = null;
      postReqIdRef.current += 1;
      peopleAbortRef.current?.abort();
      peopleAbortRef.current = null;
      peopleReqIdRef.current += 1;
    };
  }, []);

  // Sync URL query param into input box
  useEffect(() => {
    setInputValue(urlQuery);
  }, [urlQuery]);

  // Keep local tags hydrated from store if store updates
  useEffect(() => {
    if (storeActiveTags.length > 0 && tags.length === 0) {
      setTags(storeActiveTags);
    }
  }, [storeActiveTags, tags.length]);

  // Fetch active tags when on /explore (empty query)
  useEffect(() => {
    if (urlQuery) return;
    if (!authChecked) return;
    if (!currentUserId && config.allow_guest_browsing === false) return;
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    const controller = new AbortController();
    setLoadingTags(true);
    api
      .getActiveTags(10, controller.signal)
      .then((res) => {
        if (
          controller.signal.aborted ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setTags(Array.isArray(res.tags) ? res.tags : []);
        setLoadingTags(false);
      })
      .catch(() => {
        if (
          controller.signal.aborted ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setLoadingTags(false);
      });

    return () => controller.abort();
  }, [urlQuery, authChecked, currentUserId, config.allow_guest_browsing]);

  const fetchPosts = useCallback(
    async (query: string, mode: 'initial' | 'more', cursor?: string) => {
      const state = useAppStore.getState();
      const expectedUserId = state.currentUser?.id ?? null;

      if (
        (!expectedUserId && state.config.allow_guest_browsing === false) ||
        (!query && state.config.enable_global_latest_tab === false)
      ) {
        postAbortRef.current?.abort();
        postAbortRef.current = null;
        postReqIdRef.current += 1;
        setPostIds([]);
        setPostCursor(undefined);
        setPostHasMore(false);
        setLoadingPosts(false);
        setLoadingMorePosts(false);
        setPostError(null);
        return;
      }

      postAbortRef.current?.abort();
      const controller = new AbortController();
      postAbortRef.current = controller;
      const reqId = ++postReqIdRef.current;

      if (mode === 'initial') {
        setPostIds([]);
        setPostCursor(undefined);
        setPostHasMore(false);
        setLoadingPosts(true);
        setLoadingMorePosts(false);
        setPostError(null);
      } else {
        setLoadingMorePosts(true);
      }

      try {
        const page = query
          ? await api.searchPosts(query, cursor, 20, controller.signal)
          : await api.getLatestTimeline(cursor, 20, controller.signal);

        if (
          controller.signal.aborted ||
          reqId !== postReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }

        const items = page.items ?? [];
        upsertPosts(items);
        const ids = items.map((p) => p.id);

        if (mode === 'initial') {
          setPostIds(ids);
        } else {
          setPostIds((prev) => mergeUniqueIds(prev, ids));
        }
        setPostCursor(page.next_cursor);
        setPostHasMore(Boolean(page.has_more && page.next_cursor));
        setPostError(null);
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== postReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setPostError(isAPIError(err) ? err.message : 'Could not load posts.');
      } finally {
        if (postAbortRef.current === controller) {
          postAbortRef.current = null;
        }
        if (
          !controller.signal.aborted &&
          reqId === postReqIdRef.current &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          setLoadingPosts(false);
          setLoadingMorePosts(false);
        }
      }
    },
    [upsertPosts],
  );

  const fetchPeople = useCallback(
    async (query: string, mode: 'initial' | 'more', cursor?: string) => {
      if (!query) return;
      const state = useAppStore.getState();
      const expectedUserId = state.currentUser?.id ?? null;
      if (!expectedUserId && state.config.allow_guest_browsing === false) {
        peopleAbortRef.current?.abort();
        peopleAbortRef.current = null;
        peopleReqIdRef.current += 1;
        setPeople([]);
        setPeopleCursor(undefined);
        setPeopleHasMore(false);
        setLoadingPeople(false);
        setLoadingMorePeople(false);
        setPeopleError(null);
        return;
      }

      peopleAbortRef.current?.abort();
      const controller = new AbortController();
      peopleAbortRef.current = controller;
      const reqId = ++peopleReqIdRef.current;

      if (mode === 'initial') {
        setPeople([]);
        setPeopleCursor(undefined);
        setPeopleHasMore(false);
        setLoadingPeople(true);
        setLoadingMorePeople(false);
        setPeopleError(null);
      } else {
        setLoadingMorePeople(true);
      }

      try {
        const page = await api.searchPeople(query, cursor, 20, controller.signal);
        if (
          controller.signal.aborted ||
          reqId !== peopleReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }

        const items = page.items ?? [];
        upsertUsers(items);

        if (mode === 'initial') {
          setPeople(items);
        } else {
          setPeople((prev) => {
            const seen = new Set(prev.map((u) => u.id));
            return [...prev, ...items.filter((u) => !seen.has(u.id))];
          });
        }
        setPeopleCursor(page.next_cursor);
        setPeopleHasMore(Boolean(page.has_more && page.next_cursor));
        setPeopleError(null);
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== peopleReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setPeopleError(isAPIError(err) ? err.message : 'Could not search accounts.');
      } finally {
        if (peopleAbortRef.current === controller) {
          peopleAbortRef.current = null;
        }
        if (
          !controller.signal.aborted &&
          reqId === peopleReqIdRef.current &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          setLoadingPeople(false);
          setLoadingMorePeople(false);
        }
      }
    },
    [upsertUsers],
  );

  // Trigger fetch on query or tab changes
  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId && config.allow_guest_browsing === false) return;

    if (!urlQuery) {
      if (!globalLatestEnabled) {
        postAbortRef.current?.abort();
        postAbortRef.current = null;
        postReqIdRef.current += 1;
        setPostIds([]);
        setPostCursor(undefined);
        setPostHasMore(false);
        setLoadingPosts(false);
        setLoadingMorePosts(false);
        setPostError(null);
        return;
      }
      void fetchPosts('', 'initial');
    } else if (searchTab === 'latest') {
      void fetchPosts(urlQuery, 'initial');
    } else {
      void fetchPeople(urlQuery, 'initial');
    }

    return () => {
      postAbortRef.current?.abort();
      postAbortRef.current = null;
      postReqIdRef.current += 1;
      peopleAbortRef.current?.abort();
      peopleAbortRef.current = null;
      peopleReqIdRef.current += 1;
    };
  }, [
    urlQuery,
    searchTab,
    authChecked,
    currentUserId,
    config.allow_guest_browsing,
    globalLatestEnabled,
    fetchPosts,
    fetchPeople,
  ]);

  // Infinite scroll sentinel
  const activeHasMore =
    !urlQuery && !globalLatestEnabled
      ? false
      : urlQuery && searchTab === 'people'
        ? peopleHasMore
        : postHasMore;
  const activeLoading = urlQuery && searchTab === 'people' ? loadingPeople : loadingPosts;
  const activeLoadingMore =
    urlQuery && searchTab === 'people' ? loadingMorePeople : loadingMorePosts;
  const activeCursor = urlQuery && searchTab === 'people' ? peopleCursor : postCursor;

  useEffect(() => {
    const sentinel = sentinelRef.current;
    if (!sentinel || !activeHasMore || activeLoading || activeLoadingMore || !activeCursor) {
      return;
    }

    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          if (urlQuery && searchTab === 'people') {
            void fetchPeople(urlQuery, 'more', activeCursor);
          } else {
            void fetchPosts(urlQuery, 'more', activeCursor);
          }
        }
      },
      { rootMargin: '320px 0px' },
    );

    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [
    activeHasMore,
    activeLoading,
    activeLoadingMore,
    activeCursor,
    urlQuery,
    searchTab,
    fetchPeople,
    fetchPosts,
  ]);

  function handleSearchSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const trimmed = inputValue.trim();
    if (!trimmed) {
      navigate('/explore');
      return;
    }
    navigate(`/search?q=${encodeURIComponent(trimmed)}`);
  }

  function handleClearSearch() {
    setInputValue('');
    if (urlQuery) {
      navigate('/explore');
    }
    inputRef.current?.focus();
  }

  function handleHintClick(token: string) {
    setInputValue(token);
    navigate(`/search?q=${encodeURIComponent(token)}`);
  }

  function handlePostDeleted(deletedId: string) {
    setPostIds((prev) => prev.filter((id) => id !== deletedId));
  }

  const visiblePosts: Post[] = [];
  for (const id of postIds) {
    const post = postsById[id];
    if (post) {
      visiblePosts.push(post);
    }
  }

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Translucent Search Header */}
      <div className="sticky top-0 z-[var(--z-sticky)] border-b border-[var(--border-primary)] bg-[var(--bg-sticky-header)] backdrop-blur-md">
        <div className="px-4 pb-2.5 pt-2">
          <form onSubmit={handleSearchSubmit} role="search">
            <div
              className={`flex h-[44px] items-center gap-3 rounded-full border px-4 transition-colors ${
                inputFocused
                  ? 'border-[var(--accent)] bg-[var(--bg-primary)]'
                  : 'border-transparent bg-[var(--bg-tertiary)]'
              }`}
            >
              <SearchIcon
                size={18}
                className={`shrink-0 ${
                  inputFocused ? 'text-[var(--accent)]' : 'text-[var(--text-secondary)]'
                }`}
              />
              <input
                ref={inputRef}
                data-search-input="true"
                type="search"
                value={inputValue}
                onChange={(event) => setInputValue(event.target.value)}
                onFocus={() => setInputFocused(true)}
                onBlur={() => setInputFocused(false)}
                placeholder="Search Tersewire"
                aria-label="Search posts and people"
                autoComplete="off"
                spellCheck={false}
                className="w-full min-w-0 border-0 bg-transparent text-[15px] leading-5 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)] [&::-webkit-search-cancel-button]:hidden"
              />
              {inputValue && (
                <button
                  type="button"
                  onClick={handleClearSearch}
                  aria-label="Clear search"
                  className="flex h-[22px] w-[22px] shrink-0 items-center justify-center rounded-full border-0 bg-[var(--accent)] text-[var(--accent-text-on)] transition-opacity hover:opacity-90"
                >
                  <CloseIcon size={13} />
                </button>
              )}
            </div>
          </form>

          {/* Operator Hint Chips */}
          <div className="mt-2 flex flex-wrap items-center gap-1.5">
            <span className="text-[12px] text-[var(--text-secondary)]">Try:</span>
            {OPERATOR_HINTS.map((hint) => (
              <button
                key={hint.token}
                type="button"
                onClick={() => handleHintClick(hint.token)}
                className="rounded-full border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-2.5 py-0.5 font-mono text-[12px] leading-4 text-[var(--accent)] transition-colors hover:border-[var(--accent)] hover:bg-[var(--accent-tint)]"
              >
                {hint.label}
              </button>
            ))}
          </div>
        </div>

        {/* Search Result Tabs: TWO TABS ONLY (Latest | People) — ZERO "Top" Tab */}
        {urlQuery && (
          <div role="tablist" aria-label="Search results" className="flex w-full items-stretch">
            <button
              type="button"
              role="tab"
              aria-selected={searchTab === 'latest'}
              title="Reverse-chronological · Newest first"
              onClick={() => setSearchTab('latest')}
              className={`relative flex h-[48px] flex-1 items-center justify-center border-0 bg-transparent px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
                searchTab === 'latest'
                  ? 'font-bold text-[var(--text-primary)]'
                  : 'font-medium text-[var(--text-secondary)]'
              }`}
            >
              <span>Latest</span>
              {searchTab === 'latest' && (
                <span
                  aria-hidden="true"
                  className="absolute bottom-0 h-[4px] min-w-[56px] rounded-full bg-[var(--accent)]"
                />
              )}
            </button>

            <button
              type="button"
              role="tab"
              aria-selected={searchTab === 'people'}
              onClick={() => setSearchTab('people')}
              className={`relative flex h-[48px] flex-1 items-center justify-center border-0 bg-transparent px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
                searchTab === 'people'
                  ? 'font-bold text-[var(--text-primary)]'
                  : 'font-medium text-[var(--text-secondary)]'
              }`}
            >
              <span>People</span>
              {searchTab === 'people' && (
                <span
                  aria-hidden="true"
                  className="absolute bottom-0 h-[4px] min-w-[56px] rounded-full bg-[var(--accent)]"
                />
              )}
            </button>
          </div>
        )}
      </div>

      {/* =====================================================================
       * Empty Query (/explore): Active Tags (24h raw counts) + Latest Stream
       * ===================================================================== */}
      {!urlQuery ? (
        <>
          <section
            aria-labelledby="tw-explore-tags-heading"
            className="border-b border-[var(--border-primary)]"
          >
            <div className="flex items-baseline justify-between px-4 pb-2 pt-3">
              <h1
                id="tw-explore-tags-heading"
                className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]"
              >
                Active tags
              </h1>
              <span className="text-[13px] leading-4 text-[var(--text-secondary)]">
                Last 24h · Raw count · Unranked
              </span>
            </div>

            {loadingTags && tags.length === 0 ? (
              <div className="space-y-3 px-4 py-3" aria-hidden="true">
                {Array.from({ length: 4 }, (_, idx) => (
                  <div key={idx} className="space-y-1.5">
                    <div className="tw-skeleton h-4 w-32 rounded-full bg-[var(--bg-tertiary)]" />
                    <div className="tw-skeleton h-3 w-20 rounded-full bg-[var(--bg-secondary)]" />
                  </div>
                ))}
              </div>
            ) : tags.length > 0 ? (
              <ul className="m-0 list-none p-0">
                {tags.map((item) => (
                  <li key={item.tag}>
                    <Link
                      to={`/search?q=${encodeURIComponent(`#${item.tag}`)}`}
                      className="flex items-center justify-between gap-3 px-4 py-3 transition-colors hover:bg-[var(--bg-post-hover)]"
                    >
                      <div className="flex min-w-0 items-center gap-3">
                        <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-[var(--bg-secondary)] text-[var(--text-secondary)]">
                          <HashIcon size={17} />
                        </span>
                        <div className="min-w-0">
                          <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                            #{item.tag}
                          </div>
                          <div className="tw-nums text-[13px] leading-4 text-[var(--text-secondary)]">
                            {formatFullCount(item.post_count)}{' '}
                            {item.post_count === 1 ? 'post' : 'posts'} in last 24h
                          </div>
                        </div>
                      </div>
                    </Link>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="m-0 px-4 py-4 text-[14px] text-[var(--text-secondary)]">
                No hashtags posted in the last 24 hours.
              </p>
            )}
          </section>

          {/* Latest Reverse-Chronological Stream */}
          {globalLatestEnabled && (
            <>
              <div className="flex items-baseline justify-between border-b border-[var(--border-primary)] px-4 py-3">
                <h2 className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
                  Latest
                </h2>
                <span className="text-[13px] leading-4 text-[var(--text-secondary)]">
                  Reverse-chronological
                </span>
              </div>

              {loadingPosts ? (
                <PostSkeletonList count={5} />
              ) : postError && visiblePosts.length === 0 ? (
                <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
                  <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
                  <p className="m-0 text-[15px] text-[var(--text-secondary)]">{postError}</p>
                  <button
                    type="button"
                    onClick={() => void fetchPosts('', 'initial')}
                    className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
                  >
                    Try again
                  </button>
                </div>
              ) : visiblePosts.length === 0 ? (
                <div className="px-6 py-12 text-center text-[15px] text-[var(--text-secondary)]">
                  No posts yet.
                </div>
              ) : (
                <section aria-label="Latest posts">
                  {visiblePosts.map((post) => (
                    <PostCard key={post.id} post={post} onDeleted={handlePostDeleted} />
                  ))}

                  {postHasMore && postCursor && (
                    <div ref={sentinelRef} className="flex flex-col items-center py-5">
                      {loadingMorePosts ? (
                        <span
                          aria-label="Loading more posts"
                          className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                        />
                      ) : (
                        <button
                          type="button"
                          onClick={() => void fetchPosts('', 'more', postCursor)}
                          className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                        >
                          Load more
                        </button>
                      )}
                    </div>
                  )}
                </section>
              )}
            </>
          )}
        </>
      ) : searchTab === 'latest' ? (
        /* =====================================================================
         * Search Results: Latest (Reverse-Chronological Posts)
         * ===================================================================== */
        loadingPosts ? (
          <PostSkeletonList count={5} />
        ) : postError && visiblePosts.length === 0 ? (
          <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
            <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
            <p className="m-0 text-[15px] text-[var(--text-secondary)]">{postError}</p>
            <button
              type="button"
              onClick={() => void fetchPosts(urlQuery, 'initial')}
              className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
            >
              Try again
            </button>
          </div>
        ) : visiblePosts.length === 0 ? (
          <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
            <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
              No results for &ldquo;{urlQuery}&rdquo;
            </h2>
            <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
              Try searching for a different keyword, a <code className="font-mono">#hashtag</code>
              , or <code className="font-mono">from:handle</code>.
            </p>
          </div>
        ) : (
          <section aria-label={`Latest posts matching ${urlQuery}`}>
            {visiblePosts.map((post) => (
              <PostCard key={post.id} post={post} onDeleted={handlePostDeleted} />
            ))}

            {postHasMore && postCursor && (
              <div ref={sentinelRef} className="flex flex-col items-center py-5">
                {loadingMorePosts ? (
                  <span
                    aria-label="Loading more results"
                    className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                  />
                ) : (
                  <button
                    type="button"
                    onClick={() => void fetchPosts(urlQuery, 'more', postCursor)}
                    className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                  >
                    Load more
                  </button>
                )}
              </div>
            )}
          </section>
        )
      ) : /* =====================================================================
       * Search Results: People
       * ===================================================================== */
      loadingPeople ? (
        <UserRowSkeletonList count={6} />
      ) : peopleError && people.length === 0 ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
          <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
          <p className="m-0 text-[15px] text-[var(--text-secondary)]">{peopleError}</p>
          <button
            type="button"
            onClick={() => void fetchPeople(urlQuery, 'initial')}
            className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Try again
          </button>
        </div>
      ) : people.length === 0 ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
          <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
            No people found for &ldquo;{urlQuery}&rdquo;
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            Check the spelling of the name or handle and try again.
          </p>
        </div>
      ) : (
        <section aria-label={`People matching ${urlQuery}`}>
          {people.map((person) => (
            <UserRow
              key={person.id}
              user={person}
              className="border-b border-[var(--border-primary)]"
            />
          ))}

          {peopleHasMore && peopleCursor && (
            <div ref={sentinelRef} className="flex flex-col items-center py-5">
              {loadingMorePeople ? (
                <span
                  aria-label="Loading more people"
                  className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                />
              ) : (
                <button
                  type="button"
                  onClick={() => void fetchPeople(urlQuery, 'more', peopleCursor)}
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
