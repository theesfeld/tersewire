import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import { createPortal } from 'react-dom';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { Avatar } from '../components/Avatar';
import { BrandMascot } from '../components/BrandAssets';
import {
  AlertCircleIcon,
  ArrowLeftIcon,
  CloseIcon,
  EditIcon,
  ListsIcon,
  LockIcon,
  PinIcon,
  PlusIcon,
  RssIcon,
  SearchIcon,
  TrashIcon,
  UserPlusIcon,
} from '../components/Icons';
import { PostCard } from '../components/PostCard';
import { PostSkeletonList } from '../components/Skeleton';
import { withBasePath } from '../lib/basePath';
import { useAppStore } from '../store/useAppStore';
import type { Post, User, UserList } from '../types/api';

type IndexTab = 'yours' | 'discover';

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
 * Chronological Lists Page (`/lists` and `/lists/:id`)
 * - Index: Your Lists + Pinned Lists indicator + Discover Public Lists (by @handle) + New List modal.
 * - Detail: Strict reverse-chronological timeline, RSS feed link (public lists), Pin/Unpin, Edit, Manage Members, Delete.
 */
export function ListsPage() {
  const { id: listIdParam } = useParams<{ id?: string }>();
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  const accountKey = currentUserId ?? 'guest';
  if (listIdParam) {
    return <ListDetailView key={`${listIdParam}:${accountKey}`} listId={listIdParam} />;
  }
  return <ListsIndexView key={accountKey} />;
}

/* ============================================================================
 * Lists Index View (`/lists`)
 * ============================================================================ */

function ListsIndexView() {
  const navigate = useNavigate();

  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const pinnedLists = useAppStore((s) => s.pinnedLists);
  const fetchPinnedLists = useAppStore((s) => s.fetchPinnedLists);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const addToast = useAppStore((s) => s.addToast);

  const [activeTab, setActiveTab] = useState<IndexTab>('yours');
  const [myLists, setMyLists] = useState<UserList[]>([]);
  const [loadingMyLists, setLoadingMyLists] = useState(true);
  const [myListsError, setMyListsError] = useState<string | null>(null);
  const [togglingPinId, setTogglingPinId] = useState<string | null>(null);

  // Discover public lists by owner handle
  const [discoverHandle, setDiscoverHandle] = useState('');
  const [discoveredOwner, setDiscoveredOwner] = useState<string | null>(null);
  const [discoveredLists, setDiscoveredLists] = useState<UserList[]>([]);
  const [discoverLoading, setDiscoverLoading] = useState(false);
  const [discoverError, setDiscoverError] = useState<string | null>(null);
  const [peopleSuggestions, setPeopleSuggestions] = useState<User[]>([]);

  // New List modal state
  const [createOpen, setCreateOpen] = useState(false);
  const [newName, setNewName] = useState('');
  const [newDescription, setNewDescription] = useState('');
  const [newIsPrivate, setNewIsPrivate] = useState(false);
  const [creating, setCreating] = useState(false);

  const myListsReqIdRef = useRef(0);
  const myListsAbortRef = useRef<AbortController | null>(null);
  const discoverAbortRef = useRef<AbortController | null>(null);

  const pinnedIdSet = new Set(pinnedLists.map((l) => l.id));

  const loadMyLists = useCallback(async () => {
    myListsAbortRef.current?.abort();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) {
      myListsAbortRef.current = null;
      myListsReqIdRef.current += 1;
      setMyLists([]);
      setLoadingMyLists(false);
      return;
    }
    const controller = new AbortController();
    myListsAbortRef.current = controller;
    const reqId = ++myListsReqIdRef.current;

    setLoadingMyLists(true);
    setMyListsError(null);
    try {
      const { lists } = await api.listLists(undefined, controller.signal);
      if (
        controller.signal.aborted ||
        reqId !== myListsReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setMyLists(Array.isArray(lists) ? lists : []);
      void fetchPinnedLists();
    } catch (err) {
      if (
        controller.signal.aborted ||
        reqId !== myListsReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setMyListsError(isAPIError(err) ? err.message : 'Could not load your lists.');
    } finally {
      if (myListsAbortRef.current === controller) {
        myListsAbortRef.current = null;
      }
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId && !controller.signal.aborted && reqId === myListsReqIdRef.current) {
        setLoadingMyLists(false);
      }
    }
  }, [fetchPinnedLists]);

  const currentUserId = currentUser?.id ?? null;

  useEffect(() => {
    return () => {
      discoverAbortRef.current?.abort();
      discoverAbortRef.current = null;
    };
  }, []);

  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId) {
      myListsAbortRef.current?.abort();
      myListsAbortRef.current = null;
      myListsReqIdRef.current += 1;
      setMyLists([]);
      setLoadingMyLists(false);
      return;
    }
    void loadMyLists();
    return () => {
      myListsAbortRef.current?.abort();
      myListsAbortRef.current = null;
      myListsReqIdRef.current += 1;
    };
  }, [authChecked, currentUserId, loadMyLists]);

  // Escape handler for New List modal
  useEffect(() => {
    if (!createOpen) return;
    function onKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        setCreateOpen(false);
      }
    }
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [createOpen]);

  // Debounced people autocomplete in Discover tab
  useEffect(() => {
    if (activeTab !== 'discover') {
      setPeopleSuggestions([]);
      return;
    }
    const clean = discoverHandle.trim().replace(/^@+/, '');
    if (!clean) {
      setPeopleSuggestions([]);
      return;
    }
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    const controller = new AbortController();
    const timer = window.setTimeout(() => {
      api
        .searchPeople(clean, undefined, 5, controller.signal)
        .then((page) => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setPeopleSuggestions(page.items ?? []);
          }
        })
        .catch(() => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setPeopleSuggestions([]);
          }
        });
    }, 200);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [activeTab, discoverHandle]);

  async function handleDiscoverByHandle(rawHandle: string) {
    const clean = rawHandle.trim().replace(/^@+/, '');
    if (!clean) return;
    discoverAbortRef.current?.abort();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    const controller = new AbortController();
    discoverAbortRef.current = controller;
    setDiscoverHandle(clean);
    setPeopleSuggestions([]);
    setDiscoverLoading(true);
    setDiscoverError(null);
    try {
      const { lists } = await api.listLists(clean, controller.signal);
      if (
        controller.signal.aborted ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setDiscoveredOwner(clean);
      setDiscoveredLists(Array.isArray(lists) ? lists : []);
    } catch (err) {
      if (
        controller.signal.aborted ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setDiscoveredOwner(clean);
      setDiscoveredLists([]);
      setDiscoverError(
        isAPIError(err) ? err.message : `Could not find public lists for @${clean}.`,
      );
    } finally {
      if (discoverAbortRef.current === controller) {
        discoverAbortRef.current = null;
      }
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId && !controller.signal.aborted) {
        setDiscoverLoading(false);
      }
    }
  }

  async function handleTogglePin(list: UserList) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) {
      openAuthModal('login');
      return;
    }
    if (togglingPinId) return;
    const isPinned = pinnedIdSet.has(list.id) || Boolean(list.is_pinned);
    setTogglingPinId(list.id);
    try {
      if (isPinned) {
        await api.unpinList(list.id);
        if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
        addToast(`Unpinned "${list.name}"`);
      } else {
        await api.pinList(list.id);
        if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
        addToast(`Pinned "${list.name}" to Home`);
      }
      await fetchPinnedLists();
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setMyLists((prev) =>
        prev.map((item) => (item.id === list.id ? { ...item, is_pinned: !isPinned } : item)),
      );
      setDiscoveredLists((prev) =>
        prev.map((item) => (item.id === list.id ? { ...item, is_pinned: !isPinned } : item)),
      );
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(
        isAPIError(err) ? err.message : 'Could not update pinned lists (max 5 pinned).',
        'error',
      );
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setTogglingPinId(null);
      }
    }
  }

  async function handleCreateList(event: FormEvent) {
    event.preventDefault();
    const trimmedName = newName.trim();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!trimmedName || creating || !expectedUserId) return;
    setCreating(true);
    try {
      const { list } = await api.createList({
        name: trimmedName,
        description: newDescription.trim(),
        is_private: newIsPrivate,
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setMyLists((prev) => [list, ...prev]);
      setCreateOpen(false);
      setNewName('');
      setNewDescription('');
      setNewIsPrivate(false);
      addToast(`Created list "${list.name}"`);
      navigate(`/lists/${encodeURIComponent(list.id)}`);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not create list.', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setCreating(false);
      }
    }
  }

  function renderListRow(list: UserList) {
    const isPinned = pinnedIdSet.has(list.id) || Boolean(list.is_pinned);
    return (
      <div
        key={list.id}
        className="flex items-start justify-between gap-3 border-b border-[var(--border-primary)] px-4 py-3.5 transition-colors hover:bg-[var(--bg-post-hover)]"
      >
        <Link
          to={`/lists/${encodeURIComponent(list.id)}`}
          className="flex min-w-0 flex-1 items-start gap-3"
        >
          <div className="mt-0.5 flex h-10 w-10 shrink-0 items-center justify-center rounded-[12px] bg-[var(--bg-tertiary)] text-[var(--accent)]">
            <ListsIcon size={20} />
          </div>
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                {list.name}
              </span>
              {list.is_private && (
                <span
                  title="Private list"
                  aria-label="Private list"
                  className="inline-flex items-center text-[var(--text-secondary)]"
                >
                  <LockIcon size={14} />
                </span>
              )}
              {isPinned && (
                <span className="inline-flex items-center gap-1 rounded-full bg-[var(--accent-tint)] px-2 py-0.5 text-[11px] font-bold text-[var(--accent)]">
                  <PinIcon size={11} active />
                  Pinned
                </span>
              )}
            </div>

            {list.description.trim().length > 0 && (
              <p className="mb-0 mt-1 line-clamp-2 text-[14px] leading-5 text-[var(--text-secondary)]">
                {list.description}
              </p>
            )}

            <div className="mt-1.5 flex flex-wrap items-center gap-2 text-[13px] text-[var(--text-secondary)]">
              <span className="tw-nums">
                {list.member_count} {list.member_count === 1 ? 'member' : 'members'}
              </span>
              {list.owner && (
                <>
                  <span aria-hidden="true">·</span>
                  <span className="truncate">@{list.owner.handle}</span>
                </>
              )}
            </div>
          </div>
        </Link>

        {currentUser && (
          <button
            type="button"
            disabled={togglingPinId === list.id}
            onClick={() => void handleTogglePin(list)}
            aria-label={isPinned ? `Unpin ${list.name}` : `Pin ${list.name}`}
            title={isPinned ? 'Unpin from Home' : 'Pin to Home (max 5)'}
            className={`mt-1 inline-flex h-9 shrink-0 items-center gap-1.5 rounded-full border px-3 text-[13px] font-bold transition-colors disabled:opacity-50 ${
              isPinned
                ? 'border-[var(--accent)] bg-[var(--accent-tint)] text-[var(--accent)] hover:bg-[var(--bg-hover)]'
                : 'border-[var(--border-subtle)] bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <PinIcon size={14} active={isPinned} />
            <span className="hidden sm:inline">{isPinned ? 'Pinned' : 'Pin'}</span>
          </button>
        )}
      </div>
    );
  }

  const externalPinnedLists = pinnedLists.filter((l) => l.owner_id !== currentUser?.id);

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Header */}
      <div className="tw-sticky-header flex items-center justify-between gap-3 px-4">
        <div className="min-w-0">
          <h1 className="m-0 truncate text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            Lists
          </h1>
          {currentUser && (
            <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
              @{currentUser.handle} · {pinnedLists.length}/5 pinned
            </div>
          )}
        </div>

        {currentUser && (
          <button
            type="button"
            onClick={() => setCreateOpen(true)}
            className="inline-flex h-[34px] shrink-0 items-center gap-1.5 rounded-full border-0 bg-[var(--accent)] px-4 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            <PlusIcon size={16} />
            <span>New List</span>
          </button>
        )}
      </div>

      {/* Tabs */}
      <div
        role="tablist"
        aria-label="Lists sections"
        className="grid h-[48px] grid-cols-2 border-b border-[var(--border-primary)]"
      >
        <button
          type="button"
          role="tab"
          aria-selected={activeTab === 'yours'}
          onClick={() => setActiveTab('yours')}
          className="relative flex items-center justify-center border-0 bg-transparent text-[15px] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <span
            className={
              activeTab === 'yours'
                ? 'font-bold text-[var(--text-primary)]'
                : 'font-medium text-[var(--text-secondary)]'
            }
          >
            Your Lists
          </span>
          {activeTab === 'yours' && (
            <span className="absolute bottom-0 h-[4px] w-16 rounded-full bg-[var(--accent)]" />
          )}
        </button>

        <button
          type="button"
          role="tab"
          aria-selected={activeTab === 'discover'}
          onClick={() => setActiveTab('discover')}
          className="relative flex items-center justify-center border-0 bg-transparent text-[15px] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <span
            className={
              activeTab === 'discover'
                ? 'font-bold text-[var(--text-primary)]'
                : 'font-medium text-[var(--text-secondary)]'
            }
          >
            Discover Public Lists
          </span>
          {activeTab === 'discover' && (
            <span className="absolute bottom-0 h-[4px] w-24 rounded-full bg-[var(--accent)]" />
          )}
        </button>
      </div>

      {/* Tab Content */}
      {activeTab === 'yours' ? (
        authChecked && !currentUser ? (
          <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
            <BrandMascot size={108} className="mb-5" />
            <h2 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
              Curate chronological feeds
            </h2>
            <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
              Sign in to build custom reverse-chronological Lists and pin up to 5 to your Home timeline.
            </p>
            <button
              type="button"
              onClick={() => openAuthModal('login')}
              className="mt-6 inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
            >
              Sign in
            </button>
          </div>
        ) : loadingMyLists ? (
          <div className="space-y-3 p-4" role="status" aria-label="Loading lists">
            {Array.from({ length: 4 }, (_, idx) => (
              <div key={idx} className="flex items-center gap-3 py-2">
                <div className="tw-skeleton h-10 w-10 shrink-0 rounded-[12px] bg-[var(--bg-secondary)]" />
                <div className="flex-1 space-y-2">
                  <div className="tw-skeleton h-4 w-36 rounded-full bg-[var(--bg-tertiary)]" />
                  <div className="tw-skeleton h-3 w-52 rounded-full bg-[var(--bg-secondary)]" />
                </div>
              </div>
            ))}
          </div>
        ) : myListsError ? (
          <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
            <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
            <p className="m-0 text-[15px] text-[var(--text-secondary)]">{myListsError}</p>
            <button
              type="button"
              onClick={() => void loadMyLists()}
              className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)]"
            >
              Try again
            </button>
          </div>
        ) : (
          <div>
            {/* Pinned Lists Quick Strip */}
            {pinnedLists.length > 0 && (
              <div className="border-b border-[var(--border-primary)] bg-[var(--bg-secondary)]/50 px-4 py-3">
                <div className="mb-2 flex items-center justify-between text-[13px] font-bold text-[var(--text-secondary)]">
                  <span>Pinned to Home ({pinnedLists.length}/5)</span>
                </div>
                <div className="flex flex-wrap gap-2">
                  {pinnedLists.map((pl) => (
                    <Link
                      key={pl.id}
                      to={`/lists/${encodeURIComponent(pl.id)}`}
                      className="inline-flex items-center gap-1.5 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-1 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:border-[var(--accent)] hover:text-[var(--accent)]"
                    >
                      <PinIcon size={12} active className="text-[var(--accent)]" />
                      <span className="max-w-[140px] truncate">{pl.name}</span>
                      {pl.is_private && <LockIcon size={12} className="text-[var(--text-secondary)]" />}
                    </Link>
                  ))}
                </div>
              </div>
            )}

            {myLists.length === 0 ? (
              <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-12">
                <BrandMascot size={108} className="mb-5" />
                <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
                  You haven&apos;t created any Lists yet
                </h2>
                <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
                  Create a public or private List to follow a focused group of accounts in pure reverse-chronological order.
                </p>
                <button
                  type="button"
                  onClick={() => setCreateOpen(true)}
                  className="mt-5 inline-flex h-[42px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
                >
                  Create your first List
                </button>
              </div>
            ) : (
              <div>{myLists.map((list) => renderListRow(list))}</div>
            )}
          </div>
        )
      ) : (
        /* Discover Public Lists Tab */
        <div className="flex flex-1 flex-col">
          <div className="border-b border-[var(--border-primary)] p-4">
            <form
              onSubmit={(event) => {
                event.preventDefault();
                void handleDiscoverByHandle(discoverHandle);
              }}
              className="flex items-center gap-2"
            >
              <div className="flex h-[40px] flex-1 items-center gap-2 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3.5 focus-within:border-[var(--accent)] focus-within:bg-[var(--bg-primary)]">
                <SearchIcon size={17} className="shrink-0 text-[var(--text-secondary)]" />
                <input
                  type="text"
                  value={discoverHandle}
                  onChange={(event) => setDiscoverHandle(event.target.value)}
                  placeholder="Browse public lists by @handle"
                  aria-label="Look up public lists by handle"
                  className="w-full min-w-0 border-0 bg-transparent text-[14px] text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]"
                />
                {discoverHandle && (
                  <button
                    type="button"
                    onClick={() => {
                      setDiscoverHandle('');
                      setPeopleSuggestions([]);
                    }}
                    aria-label="Clear search"
                    className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full border-0 bg-[var(--accent)] text-[var(--accent-text-on)]"
                  >
                    <CloseIcon size={12} />
                  </button>
                )}
              </div>
              <button
                type="submit"
                disabled={discoverLoading || discoverHandle.trim().replace(/^@+/, '').length === 0}
                className="h-[40px] shrink-0 rounded-full border-0 bg-[var(--accent)] px-4 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
              >
                {discoverLoading ? 'Searching…' : 'Browse'}
              </button>
            </form>

            {peopleSuggestions.length > 0 && (
              <div className="mt-2 overflow-hidden rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-elevated)]">
                {peopleSuggestions.map((person) => (
                  <button
                    key={person.id}
                    type="button"
                    onClick={() => void handleDiscoverByHandle(person.handle)}
                    className="flex w-full items-center gap-2.5 border-0 bg-transparent px-3 py-2 text-left transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <Avatar user={person} size={32} hoverOverlay={false} />
                    <div className="min-w-0">
                      <div className="truncate text-[14px] font-bold text-[var(--text-primary)]">
                        {person.display_name}
                      </div>
                      <div className="truncate text-[12px] text-[var(--text-secondary)]">
                        @{person.handle}
                      </div>
                    </div>
                  </button>
                ))}
              </div>
            )}
          </div>

          {discoverError && (
            <div className="px-4 py-6 text-center text-[14px] text-[var(--danger)]">
              {discoverError}
            </div>
          )}

          {discoveredOwner && !discoverError && (
            <div>
              <div className="border-b border-[var(--border-primary)] bg-[var(--bg-secondary)]/40 px-4 py-2 text-[13px] font-bold text-[var(--text-secondary)]">
                Public lists by @{discoveredOwner}
              </div>
              {discoveredLists.length === 0 ? (
                <p className="m-0 px-4 py-8 text-center text-[14px] text-[var(--text-secondary)]">
                  @{discoveredOwner} has no public lists.
                </p>
              ) : (
                discoveredLists.map((list) => renderListRow(list))
              )}
            </div>
          )}

          {externalPinnedLists.length > 0 && (
            <div>
              <div className="border-b border-[var(--border-primary)] bg-[var(--bg-secondary)]/40 px-4 py-2 text-[13px] font-bold text-[var(--text-secondary)]">
                Community lists you pinned
              </div>
              {externalPinnedLists.map((list) => renderListRow(list))}
            </div>
          )}

          {!discoveredOwner && externalPinnedLists.length === 0 && (
            <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-10">
              <h2 className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
                Explore public Lists
              </h2>
              <p className="mb-0 mt-2 text-[14px] leading-5 text-[var(--text-secondary)]">
                Search any user&apos;s handle above to view their public chronological Lists and pin your favorites to Home.
              </p>
            </div>
          )}
        </div>
      )}

      {/* New List Modal */}
      {createOpen &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="tw-create-list-title"
            onClick={() => setCreateOpen(false)}
            className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="w-full max-w-[460px] overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)]"
            >
              <div className="flex items-center justify-between border-b border-[var(--border-primary)] px-4 py-3">
                <div className="flex items-center gap-3">
                  <button
                    type="button"
                    onClick={() => setCreateOpen(false)}
                    aria-label="Close"
                    className="flex h-8 w-8 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                  >
                    <CloseIcon size={18} />
                  </button>
                  <h2
                    id="tw-create-list-title"
                    className="m-0 text-[18px] font-bold text-[var(--text-primary)]"
                  >
                    Create a new List
                  </h2>
                </div>
              </div>

              <form onSubmit={(event) => void handleCreateList(event)} className="space-y-4 p-4">
                <div>
                  <label
                    htmlFor="tw-new-list-name"
                    className="mb-1.5 block text-[13px] font-bold text-[var(--text-secondary)]"
                  >
                    Name
                  </label>
                  <input
                    id="tw-new-list-name"
                    type="text"
                    required
                    maxLength={60}
                    autoFocus
                    value={newName}
                    onChange={(event) => setNewName(event.target.value)}
                    placeholder="e.g. Systems Engineering"
                    className="h-11 w-full rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 text-[15px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                </div>

                <div>
                  <label
                    htmlFor="tw-new-list-desc"
                    className="mb-1.5 block text-[13px] font-bold text-[var(--text-secondary)]"
                  >
                    Description
                  </label>
                  <textarea
                    id="tw-new-list-desc"
                    rows={3}
                    maxLength={160}
                    value={newDescription}
                    onChange={(event) => setNewDescription(event.target.value)}
                    placeholder="What is this list about?"
                    className="w-full resize-none rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-2.5 text-[15px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                </div>

                <label className="flex cursor-pointer items-center justify-between gap-3 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)]/50 px-3.5 py-3">
                  <div>
                    <div className="flex items-center gap-1.5 text-[15px] font-bold text-[var(--text-primary)]">
                      <LockIcon size={15} />
                      <span>Make private</span>
                    </div>
                    <div className="text-[13px] text-[var(--text-secondary)]">
                      Only you can see this list. Private lists have no public RSS feed.
                    </div>
                  </div>
                  <input
                    type="checkbox"
                    checked={newIsPrivate}
                    onChange={(event) => setNewIsPrivate(event.target.checked)}
                    className="h-5 w-5 shrink-0 accent-[var(--accent)]"
                  />
                </label>

                <div className="flex justify-end gap-2 pt-2">
                  <button
                    type="button"
                    onClick={() => setCreateOpen(false)}
                    className="h-10 rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[14px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                  >
                    Cancel
                  </button>
                  <button
                    type="submit"
                    disabled={creating || newName.trim().length === 0}
                    className="h-10 rounded-full border-0 bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
                  >
                    {creating ? 'Creating…' : 'Create List'}
                  </button>
                </div>
              </form>
            </div>
          </div>,
          document.body,
        )}
    </div>
  );
}

/* ============================================================================
 * List Detail & Chronological Timeline View (`/lists/:id`)
 * ============================================================================ */

function ListDetailView({ listId }: { listId: string }) {
  const navigate = useNavigate();

  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const postsById = useAppStore((s) => s.posts);
  const pinnedLists = useAppStore((s) => s.pinnedLists);
  const fetchPinnedLists = useAppStore((s) => s.fetchPinnedLists);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const addToast = useAppStore((s) => s.addToast);

  const [list, setList] = useState<UserList | null>(null);
  const [members, setMembers] = useState<User[]>([]);
  const [loadingMeta, setLoadingMeta] = useState(true);
  const [metaError, setMetaError] = useState<string | null>(null);

  const [postIds, setPostIds] = useState<string[]>([]);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);
  const [loadingPosts, setLoadingPosts] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [postsError, setPostsError] = useState<string | null>(null);

  const [togglingPin, setTogglingPin] = useState(false);

  // Edit List modal
  const [editOpen, setEditOpen] = useState(false);
  const [editName, setEditName] = useState('');
  const [editDescription, setEditDescription] = useState('');
  const [editIsPrivate, setEditIsPrivate] = useState(false);
  const [savingEdit, setSavingEdit] = useState(false);

  // Manage Members modal
  const [membersOpen, setMembersOpen] = useState(false);
  const [memberHandleInput, setMemberHandleInput] = useState('');
  const [memberSuggestions, setMemberSuggestions] = useState<User[]>([]);
  const [mutatingMember, setMutatingMember] = useState<string | null>(null);

  // Delete confirmation modal
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [deleting, setDeleting] = useState(false);

  const sentinelRef = useRef<HTMLDivElement>(null);
  const metaReqIdRef = useRef(0);
  const metaAbortRef = useRef<AbortController | null>(null);
  const timelineReqIdRef = useRef(0);
  const timelineAbortRef = useRef<AbortController | null>(null);

  const currentUserId = currentUser?.id ?? null;
  const allowGuestBrowsing = config.allow_guest_browsing;
  const isOwner = Boolean(currentUser && list && currentUser.id === list.owner_id);
  const isPinned = Boolean(
    list && (pinnedLists.some((l) => l.id === list.id) || list.is_pinned),
  );
  const showRss = Boolean(list && !list.is_private && config.enable_rss !== false);

  const loadListMeta = useCallback(async () => {
    metaAbortRef.current?.abort();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    const controller = new AbortController();
    metaAbortRef.current = controller;
    const reqId = ++metaReqIdRef.current;

    setList(null);
    setMembers([]);
    setLoadingMeta(true);
    setMetaError(null);
    try {
      const res = await api.getList(listId, controller.signal);
      if (
        controller.signal.aborted ||
        reqId !== metaReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setList(res.list);
      const listMembers = Array.isArray(res.members) ? res.members : [];
      setMembers(listMembers);
      if (listMembers.length > 0) {
        upsertUsers(listMembers);
      }
      if (res.list.owner) {
        upsertUsers([res.list.owner]);
      }
    } catch (err) {
      if (
        controller.signal.aborted ||
        reqId !== metaReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setMetaError(isAPIError(err) ? err.message : 'Could not load list.');
    } finally {
      if (metaAbortRef.current === controller) {
        metaAbortRef.current = null;
      }
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId && !controller.signal.aborted && reqId === metaReqIdRef.current) {
        setLoadingMeta(false);
      }
    }
  }, [listId, upsertUsers]);

  const loadTimeline = useCallback(
    async (mode: 'initial' | 'more', cursor?: string) => {
      timelineAbortRef.current?.abort();
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      const controller = new AbortController();
      timelineAbortRef.current = controller;
      const reqId = ++timelineReqIdRef.current;

      if (mode === 'initial') {
        setPostIds([]);
        setNextCursor(undefined);
        setHasMore(false);
        setLoadingPosts(true);
        setLoadingMore(false);
        setPostsError(null);
      } else {
        setLoadingMore(true);
      }
      try {
        const page = await api.getListTimeline(listId, cursor, 20, controller.signal);
        if (
          controller.signal.aborted ||
          reqId !== timelineReqIdRef.current ||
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
        setNextCursor(page.next_cursor);
        setHasMore(Boolean(page.has_more && page.next_cursor));
        setPostsError(null);
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== timelineReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setPostsError(isAPIError(err) ? err.message : 'Could not load list timeline.');
      } finally {
        if (timelineAbortRef.current === controller) {
          timelineAbortRef.current = null;
        }
        if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId && !controller.signal.aborted && reqId === timelineReqIdRef.current) {
          setLoadingPosts(false);
          setLoadingMore(false);
        }
      }
    },
    [listId, upsertPosts],
  );

  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId && allowGuestBrowsing === false) {
      metaAbortRef.current?.abort();
      metaAbortRef.current = null;
      metaReqIdRef.current += 1;
      timelineAbortRef.current?.abort();
      timelineAbortRef.current = null;
      timelineReqIdRef.current += 1;
      setList(null);
      setMembers([]);
      setPostIds([]);
      setNextCursor(undefined);
      setHasMore(false);
      setLoadingMeta(false);
      setLoadingPosts(false);
      return;
    }
    void loadListMeta();
    void loadTimeline('initial');
    return () => {
      metaAbortRef.current?.abort();
      metaAbortRef.current = null;
      metaReqIdRef.current += 1;
      timelineAbortRef.current?.abort();
      timelineAbortRef.current = null;
      timelineReqIdRef.current += 1;
    };
  }, [authChecked, currentUserId, allowGuestBrowsing, loadListMeta, loadTimeline]);

  // Infinite scroll for list timeline
  useEffect(() => {
    const sentinel = sentinelRef.current;
    if (!sentinel || !hasMore || loadingPosts || loadingMore || !nextCursor) return;

    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          void loadTimeline('more', nextCursor);
        }
      },
      { rootMargin: '320px 0px' },
    );

    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [hasMore, loadingPosts, loadingMore, nextCursor, loadTimeline]);

  // Escape handler for modals
  useEffect(() => {
    if (!editOpen && !membersOpen && !deleteOpen) return;
    function onKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        setEditOpen(false);
        setMembersOpen(false);
        setDeleteOpen(false);
      }
    }
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [editOpen, membersOpen, deleteOpen]);

  // Debounced member search inside Manage Members modal
  useEffect(() => {
    if (!membersOpen || !isOwner) {
      setMemberSuggestions([]);
      return;
    }
    const clean = memberHandleInput.trim().replace(/^@+/, '');
    if (!clean) {
      setMemberSuggestions([]);
      return;
    }
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    const controller = new AbortController();
    const timer = window.setTimeout(() => {
      api
        .searchPeople(clean, undefined, 5, controller.signal)
        .then((page) => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            const existingIds = new Set(members.map((m) => m.id));
            setMemberSuggestions((page.items ?? []).filter((u) => !existingIds.has(u.id)));
          }
        })
        .catch(() => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setMemberSuggestions([]);
          }
        });
    }, 180);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [membersOpen, isOwner, memberHandleInput, members]);

  async function handleTogglePin() {
    if (!list) return;
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) {
      openAuthModal('login');
      return;
    }
    if (togglingPin) return;
    setTogglingPin(true);
    try {
      if (isPinned) {
        await api.unpinList(list.id);
        if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
        addToast(`Unpinned "${list.name}"`);
      } else {
        await api.pinList(list.id);
        if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
        addToast(`Pinned "${list.name}" to Home`);
      }
      await fetchPinnedLists();
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setList((prev) => (prev ? { ...prev, is_pinned: !isPinned } : prev));
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(
        isAPIError(err) ? err.message : 'Could not update pin state (max 5 pinned lists).',
        'error',
      );
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setTogglingPin(false);
      }
    }
  }

  function handleOpenEdit() {
    if (!list) return;
    setEditName(list.name);
    setEditDescription(list.description);
    setEditIsPrivate(list.is_private);
    setEditOpen(true);
  }

  async function handleSaveEdit(event: FormEvent) {
    event.preventDefault();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!list || savingEdit || !expectedUserId) return;
    const trimmed = editName.trim();
    if (!trimmed) return;
    setSavingEdit(true);
    try {
      const { list: updated } = await api.updateList(list.id, {
        name: trimmed,
        description: editDescription.trim(),
        is_private: editIsPrivate,
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setList(updated);
      setEditOpen(false);
      void fetchPinnedLists();
      addToast('List updated');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not update list.', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSavingEdit(false);
      }
    }
  }

  async function handleAddMember(rawHandle: string) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!list || !expectedUserId) return;
    const clean = rawHandle.trim().replace(/^@+/, '');
    if (!clean || mutatingMember) return;
    setMutatingMember(`add:${clean}`);
    try {
      await api.addListMember(list.id, clean);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setMemberHandleInput('');
      setMemberSuggestions([]);
      addToast(`Added @${clean} to ${list.name}`);
      await loadListMeta();
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      void loadTimeline('initial');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : `Could not add @${clean}.`, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setMutatingMember(null);
      }
    }
  }

  async function handleRemoveMember(handle: string) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!list || mutatingMember || !expectedUserId) return;
    setMutatingMember(`rem:${handle}`);
    try {
      await api.removeListMember(list.id, handle);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(`Removed @${handle} from ${list.name}`);
      await loadListMeta();
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      void loadTimeline('initial');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : `Could not remove @${handle}.`, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setMutatingMember(null);
      }
    }
  }

  async function handleConfirmDelete() {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!list || deleting || !expectedUserId) return;
    setDeleting(true);
    try {
      await api.deleteList(list.id);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      await fetchPinnedLists();
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(`Deleted list "${list.name}"`);
      navigate('/lists', { replace: true });
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not delete list.', 'error');
      setDeleting(false);
    }
  }

  const visiblePosts: Post[] = [];
  for (const pid of postIds) {
    const p = postsById[pid];
    if (p) visiblePosts.push(p);
  }

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Header */}
      <div className="tw-sticky-header flex items-center gap-3 px-3">
        <button
          type="button"
          onClick={() => navigate('/lists')}
          aria-label="Back to Lists"
          className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <ArrowLeftIcon size={20} />
        </button>
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <h1 className="m-0 truncate text-[19px] font-bold leading-6 text-[var(--text-primary)]">
              {list ? list.name : 'List'}
            </h1>
            {list?.is_private && (
              <span title="Private list" className="text-[var(--text-secondary)]">
                <LockIcon size={15} />
              </span>
            )}
          </div>
          {list && (
            <div className="tw-nums truncate text-[13px] leading-4 text-[var(--text-secondary)]">
              {list.member_count} {list.member_count === 1 ? 'member' : 'members'} · Reverse-chronological
            </div>
          )}
        </div>
      </div>

      {loadingMeta ? (
        <div className="border-b border-[var(--border-primary)] p-4">
          <div className="tw-skeleton h-6 w-48 rounded-full bg-[var(--bg-tertiary)]" />
          <div className="tw-skeleton mt-2 h-4 w-72 rounded-full bg-[var(--bg-secondary)]" />
        </div>
      ) : metaError || !list ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
          <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
          <p className="m-0 text-[15px] text-[var(--text-secondary)]">
            {metaError ?? 'List not found.'}
          </p>
          <Link
            to="/lists"
            className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)]"
          >
            Back to Lists
          </Link>
        </div>
      ) : (
        <>
          {/* List Metadata & Action Bar */}
          <div className="border-b border-[var(--border-primary)] px-4 py-4">
            <div className="flex flex-wrap items-center gap-2">
              <h2 className="m-0 text-[22px] font-extrabold leading-7 text-[var(--text-primary)]">
                {list.name}
              </h2>
              {list.is_private && (
                <span className="inline-flex items-center gap-1 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-2.5 py-0.5 text-[12px] font-bold text-[var(--text-secondary)]">
                  <LockIcon size={12} />
                  Private
                </span>
              )}
            </div>

            {list.description.trim().length > 0 && (
              <p className="mb-0 mt-2 whitespace-pre-wrap break-words text-[15px] leading-5 text-[var(--text-primary)]">
                {list.description}
              </p>
            )}

            <div className="mt-2.5 flex flex-wrap items-center gap-2 text-[14px] text-[var(--text-secondary)]">
              {list.owner && (
                <Link
                  to={`/${encodeURIComponent(list.owner.handle)}`}
                  className="inline-flex items-center gap-1.5 hover:underline"
                >
                  <Avatar user={list.owner} size={20} hoverOverlay={false} />
                  <span className="font-bold text-[var(--text-primary)]">
                    {list.owner.display_name}
                  </span>
                  <span>@{list.owner.handle}</span>
                </Link>
              )}
              <span aria-hidden="true">·</span>
              <button
                type="button"
                onClick={() => setMembersOpen(true)}
                className="tw-nums border-0 bg-transparent p-0 text-[14px] font-bold text-[var(--text-primary)] hover:underline"
              >
                {list.member_count} {list.member_count === 1 ? 'Member' : 'Members'}
              </button>
            </div>

            {/* Action Buttons */}
            <div className="mt-3.5 flex flex-wrap items-center gap-2">
              {currentUser && (
                <button
                  type="button"
                  disabled={togglingPin}
                  onClick={() => void handleTogglePin()}
                  className={`inline-flex h-[34px] items-center gap-1.5 rounded-full border px-3.5 text-[13px] font-bold transition-colors disabled:opacity-50 ${
                    isPinned
                      ? 'border-[var(--accent)] bg-[var(--accent-tint)] text-[var(--accent)] hover:bg-[var(--bg-hover)]'
                      : 'border-[var(--border-subtle)] bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                  }`}
                >
                  <PinIcon size={14} active={isPinned} />
                  <span>{isPinned ? 'Pinned' : 'Pin to Home'}</span>
                </button>
              )}

              {showRss && (
                <a
                  href={withBasePath(`/rss/lists/${encodeURIComponent(list.id)}.xml`)}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex h-[34px] items-center gap-1.5 rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                >
                  <RssIcon size={14} className="text-[var(--accent)]" />
                  <span>RSS</span>
                </a>
              )}

              {isOwner && (
                <>
                  <button
                    type="button"
                    onClick={() => setMembersOpen(true)}
                    className="inline-flex h-[34px] items-center gap-1.5 rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <UserPlusIcon size={14} />
                    <span>Manage members</span>
                  </button>

                  <button
                    type="button"
                    onClick={handleOpenEdit}
                    className="inline-flex h-[34px] items-center gap-1.5 rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <EditIcon size={14} />
                    <span>Edit</span>
                  </button>

                  <button
                    type="button"
                    onClick={() => setDeleteOpen(true)}
                    className="inline-flex h-[34px] items-center gap-1.5 rounded-full border border-[var(--danger-border)] bg-transparent px-3.5 text-[13px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)]"
                  >
                    <TrashIcon size={14} />
                    <span>Delete</span>
                  </button>
                </>
              )}
            </div>
          </div>

          {/* Reverse-Chronological List Timeline */}
          {loadingPosts ? (
            <PostSkeletonList count={4} />
          ) : postsError && visiblePosts.length === 0 ? (
            <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
              <AlertCircleIcon size={28} className="mb-2 text-[var(--danger)]" />
              <p className="m-0 text-[14px] text-[var(--text-secondary)]">{postsError}</p>
              <button
                type="button"
                onClick={() => void loadTimeline('initial')}
                className="mt-3 rounded-full border-0 bg-[var(--accent)] px-4 py-1.5 text-[14px] font-bold text-[var(--accent-text-on)]"
              >
                Try again
              </button>
            </div>
          ) : visiblePosts.length === 0 ? (
            <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-12">
              <h3 className="m-0 text-[22px] font-extrabold leading-7 text-[var(--text-primary)]">
                No posts in this List yet
              </h3>
              <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
                {list.member_count === 0
                  ? 'Add accounts to this List to see their posts in reverse-chronological order.'
                  : 'When members of this List publish posts, they will appear here newest-first.'}
              </p>
              {isOwner && (
                <button
                  type="button"
                  onClick={() => setMembersOpen(true)}
                  className="mt-4 inline-flex h-[40px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)]"
                >
                  Add members
                </button>
              )}
            </div>
          ) : (
            <section aria-label={`${list.name} timeline`}>
              {visiblePosts.map((post) => (
                <PostCard
                  key={post.id}
                  post={post}
                  onDeleted={(deletedId) =>
                    setPostIds((prev) => prev.filter((id) => id !== deletedId))
                  }
                />
              ))}

              {hasMore && nextCursor && (
                <div ref={sentinelRef} className="flex flex-col items-center py-5">
                  {loadingMore ? (
                    <span
                      aria-label="Loading more posts"
                      className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                    />
                  ) : (
                    <button
                      type="button"
                      onClick={() => void loadTimeline('more', nextCursor)}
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

      {/* Edit List Modal */}
      {editOpen &&
        list &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="tw-edit-list-title"
            onClick={() => setEditOpen(false)}
            className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="w-full max-w-[460px] overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)]"
            >
              <div className="flex items-center gap-3 border-b border-[var(--border-primary)] px-4 py-3">
                <button
                  type="button"
                  onClick={() => setEditOpen(false)}
                  aria-label="Close"
                  className="flex h-8 w-8 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                >
                  <CloseIcon size={18} />
                </button>
                <h2
                  id="tw-edit-list-title"
                  className="m-0 text-[18px] font-bold text-[var(--text-primary)]"
                >
                  Edit List
                </h2>
              </div>

              <form onSubmit={(event) => void handleSaveEdit(event)} className="space-y-4 p-4">
                <div>
                  <label
                    htmlFor="tw-edit-list-name"
                    className="mb-1.5 block text-[13px] font-bold text-[var(--text-secondary)]"
                  >
                    Name
                  </label>
                  <input
                    id="tw-edit-list-name"
                    type="text"
                    required
                    maxLength={60}
                    value={editName}
                    onChange={(event) => setEditName(event.target.value)}
                    className="h-11 w-full rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 text-[15px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                </div>

                <div>
                  <label
                    htmlFor="tw-edit-list-desc"
                    className="mb-1.5 block text-[13px] font-bold text-[var(--text-secondary)]"
                  >
                    Description
                  </label>
                  <textarea
                    id="tw-edit-list-desc"
                    rows={3}
                    maxLength={160}
                    value={editDescription}
                    onChange={(event) => setEditDescription(event.target.value)}
                    className="w-full resize-none rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-2.5 text-[15px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                </div>

                <label className="flex cursor-pointer items-center justify-between gap-3 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)]/50 px-3.5 py-3">
                  <div>
                    <div className="flex items-center gap-1.5 text-[15px] font-bold text-[var(--text-primary)]">
                      <LockIcon size={15} />
                      <span>Private list</span>
                    </div>
                    <div className="text-[13px] text-[var(--text-secondary)]">
                      Only visible to you; disables public RSS feed.
                    </div>
                  </div>
                  <input
                    type="checkbox"
                    checked={editIsPrivate}
                    onChange={(event) => setEditIsPrivate(event.target.checked)}
                    className="h-5 w-5 shrink-0 accent-[var(--accent)]"
                  />
                </label>

                <div className="flex justify-end gap-2 pt-2">
                  <button
                    type="button"
                    onClick={() => setEditOpen(false)}
                    className="h-10 rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[14px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                  >
                    Cancel
                  </button>
                  <button
                    type="submit"
                    disabled={savingEdit || editName.trim().length === 0}
                    className="h-10 rounded-full border-0 bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)] disabled:opacity-50"
                  >
                    {savingEdit ? 'Saving…' : 'Save'}
                  </button>
                </div>
              </form>
            </div>
          </div>,
          document.body,
        )}

      {/* Manage / View Members Modal */}
      {membersOpen &&
        list &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="tw-list-members-title"
            onClick={() => setMembersOpen(false)}
            className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="flex max-h-[80dvh] w-full max-w-[480px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)]"
            >
              <div className="flex items-center gap-3 border-b border-[var(--border-primary)] px-4 py-3">
                <button
                  type="button"
                  onClick={() => setMembersOpen(false)}
                  aria-label="Close"
                  className="flex h-8 w-8 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                >
                  <CloseIcon size={18} />
                </button>
                <h2
                  id="tw-list-members-title"
                  className="m-0 text-[18px] font-bold text-[var(--text-primary)]"
                >
                  {isOwner ? 'Manage members' : 'List members'} ({members.length})
                </h2>
              </div>

              {isOwner && (
                <div className="border-b border-[var(--border-primary)] p-4">
                  <form
                    onSubmit={(event) => {
                      event.preventDefault();
                      void handleAddMember(memberHandleInput);
                    }}
                    className="flex items-center gap-2"
                  >
                    <input
                      type="text"
                      value={memberHandleInput}
                      onChange={(event) => setMemberHandleInput(event.target.value)}
                      placeholder="Add member by @handle"
                      aria-label="Member handle to add"
                      className="h-10 flex-1 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                    />
                    <button
                      type="submit"
                      disabled={
                        Boolean(mutatingMember) ||
                        memberHandleInput.trim().replace(/^@+/, '').length === 0
                      }
                      className="h-10 shrink-0 rounded-full border-0 bg-[var(--accent)] px-4 text-[14px] font-bold text-[var(--accent-text-on)] disabled:opacity-50"
                    >
                      Add
                    </button>
                  </form>

                  {memberSuggestions.length > 0 && (
                    <div className="mt-2 overflow-hidden rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-primary)]">
                      {memberSuggestions.map((person) => (
                        <button
                          key={person.id}
                          type="button"
                          disabled={Boolean(mutatingMember)}
                          onClick={() => void handleAddMember(person.handle)}
                          className="flex w-full items-center justify-between gap-2.5 border-0 bg-transparent px-3 py-2 text-left transition-colors hover:bg-[var(--bg-hover)]"
                        >
                          <div className="flex min-w-0 items-center gap-2.5">
                            <Avatar user={person} size={32} hoverOverlay={false} />
                            <div className="min-w-0">
                              <div className="truncate text-[14px] font-bold text-[var(--text-primary)]">
                                {person.display_name}
                              </div>
                              <div className="truncate text-[12px] text-[var(--text-secondary)]">
                                @{person.handle}
                              </div>
                            </div>
                          </div>
                          <span className="shrink-0 text-[12px] font-bold text-[var(--accent)]">
                            + Add
                          </span>
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              )}

              <div className="min-h-0 flex-1 overflow-y-auto">
                {members.length === 0 ? (
                  <p className="m-0 px-4 py-8 text-center text-[14px] text-[var(--text-secondary)]">
                    No members in this List yet.
                  </p>
                ) : (
                  members.map((member) => (
                    <div
                      key={member.id}
                      className="flex items-center justify-between gap-3 border-b border-[var(--border-primary)] px-4 py-3 last:border-b-0"
                    >
                      <Link
                        to={`/${encodeURIComponent(member.handle)}`}
                        onClick={() => setMembersOpen(false)}
                        className="flex min-w-0 flex-1 items-center gap-3"
                      >
                        <Avatar user={member} size={38} hoverOverlay={false} />
                        <div className="min-w-0">
                          <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)] hover:underline">
                            {member.display_name}
                          </div>
                          <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
                            @{member.handle}
                          </div>
                        </div>
                      </Link>
                      {isOwner && (
                        <button
                          type="button"
                          disabled={mutatingMember === `rem:${member.handle}`}
                          onClick={() => void handleRemoveMember(member.handle)}
                          className="h-8 shrink-0 rounded-full border border-[var(--danger-border)] bg-transparent px-3 text-[12px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)] disabled:opacity-50"
                        >
                          Remove
                        </button>
                      )}
                    </div>
                  ))
                )}
              </div>
            </div>
          </div>,
          document.body,
        )}

      {/* Delete List Confirmation Modal */}
      {deleteOpen &&
        list &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="tw-delete-list-title"
            onClick={() => setDeleteOpen(false)}
            className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="w-full max-w-[320px] rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] p-6 shadow-[var(--shadow-popover)]"
            >
              <h2
                id="tw-delete-list-title"
                className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]"
              >
                Delete List?
              </h2>
              <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
                This permanently deletes &ldquo;{list.name}&rdquo; and cannot be undone.
              </p>

              <div className="mt-6 flex flex-col gap-3">
                <button
                  type="button"
                  disabled={deleting}
                  onClick={() => void handleConfirmDelete()}
                  className="h-[44px] w-full rounded-full border-0 bg-[var(--danger)] text-[15px] font-bold text-white transition-colors hover:bg-[var(--danger-hover)] disabled:opacity-60"
                >
                  {deleting ? 'Deleting…' : 'Delete'}
                </button>
                <button
                  type="button"
                  disabled={deleting}
                  onClick={() => setDeleteOpen(false)}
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
