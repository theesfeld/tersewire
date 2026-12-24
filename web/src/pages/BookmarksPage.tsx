import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import { createPortal } from 'react-dom';
import { api, isAPIError } from '../api/client';
import { BrandMascot } from '../components/BrandAssets';
import {
  AlertCircleIcon,
  CloseIcon,
  PlusIcon,
  SearchIcon,
  TrashIcon,
} from '../components/Icons';
import { PostCard } from '../components/PostCard';
import { PostSkeletonList } from '../components/Skeleton';
import { useAppStore } from '../store/useAppStore';
import type { BookmarkFolder, Post } from '../types/api';

type FolderFilter = 'all' | 'unfiled' | string;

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

function FolderInlineIcon({ size = 14, className }: { size?: number; className?: string }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className={className}
    >
      <path
        d="M3.5 6.5A2 2 0 0 1 5.5 4.5h4.2l2 2.25H18.5a2 2 0 0 1 2 2v8.75a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2V6.5Z"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinejoin="round"
      />
    </svg>
  );
}

/**
 * Bookmarks Page (`/bookmarks`)
 * - Sticky header ("Bookmarks" + "@handle") + "Clear all" button with inline confirm modal.
 * - Instant Search Bookmarks input (`api.getBookmarks(..., folderId, q)`).
 * - Bookmark Folders pill bar (`All`, `Unfiled`, custom folders, inline create/rename/delete).
 * - Move-to-folder dropdown on each bookmarked post (`api.assignBookmarkFolder`).
 * - Unbookmarking any post smoothly removes it from the list immediately.
 */
export function BookmarksPage() {
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <BookmarksPageContent key={currentUserId ?? 'guest'} />;
}

function BookmarksPageContent() {
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const postsById = useAppStore((s) => s.posts);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const addToast = useAppStore((s) => s.addToast);

  // Folders state
  const [folders, setFolders] = useState<BookmarkFolder[]>([]);
  const [selectedFolder, setSelectedFolder] = useState<FolderFilter>('all');
  const [creatingFolder, setCreatingFolder] = useState(false);
  const [newFolderName, setNewFolderName] = useState('');
  const [savingFolder, setSavingFolder] = useState(false);
  const [renamingFolderId, setRenamingFolderId] = useState<string | null>(null);
  const [renameFolderName, setRenameFolderName] = useState('');
  const [movingPostId, setMovingPostId] = useState<string | null>(null);

  // Instant search state
  const [searchInput, setSearchInput] = useState('');
  const [debouncedQuery, setDebouncedQuery] = useState('');

  // Bookmarks list state
  const [postIds, setPostIds] = useState<string[]>([]);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const [confirmClearOpen, setConfirmClearOpen] = useState(false);
  const [clearing, setClearing] = useState(false);

  const sentinelRef = useRef<HTMLDivElement>(null);
  const selectedFolderRef = useRef<FolderFilter>(selectedFolder);
  const reqIdRef = useRef(0);
  const bookmarksAbortRef = useRef<AbortController | null>(null);
  const foldersAbortRef = useRef<AbortController | null>(null);

  const selectFolder = useCallback((folder: FolderFilter) => {
    selectedFolderRef.current = folder;
    setSelectedFolder(folder);
  }, []);

  useEffect(() => {
    selectedFolderRef.current = selectedFolder;
  }, [selectedFolder]);

  // Debounce search query (250ms)
  useEffect(() => {
    const timer = setTimeout(() => {
      setDebouncedQuery(searchInput.trim());
    }, 250);
    return () => clearTimeout(timer);
  }, [searchInput]);

  const fetchFolders = useCallback(async () => {
    foldersAbortRef.current?.abort();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) {
      foldersAbortRef.current = null;
      setFolders([]);
      return;
    }
    const controller = new AbortController();
    foldersAbortRef.current = controller;
    try {
      const { folders: list } = await api.listBookmarkFolders(controller.signal);
      if (
        controller.signal.aborted ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setFolders(Array.isArray(list) ? list : []);
    } catch {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      // Non-critical; keep existing folder state
    } finally {
      if (foldersAbortRef.current === controller) {
        foldersAbortRef.current = null;
      }
    }
  }, []);

  const fetchBookmarks = useCallback(
    async (
      mode: 'initial' | 'more',
      folderFilter: FolderFilter,
      query: string,
      cursor?: string,
    ) => {
      bookmarksAbortRef.current?.abort();
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      if (!expectedUserId) {
        bookmarksAbortRef.current = null;
        reqIdRef.current += 1;
        setPostIds([]);
        setHasMore(false);
        setNextCursor(undefined);
        setLoading(false);
        return;
      }

      const controller = new AbortController();
      bookmarksAbortRef.current = controller;
      const reqId = ++reqIdRef.current;
      if (mode === 'initial') {
        setPostIds([]);
        setNextCursor(undefined);
        setHasMore(false);
        setLoading(true);
        setLoadingMore(false);
        setError(null);
      } else {
        setLoadingMore(true);
      }

      const folderParam =
        folderFilter === 'all'
          ? undefined
          : folderFilter === 'unfiled'
            ? '0'
            : folderFilter;

      try {
        const page = await api.getBookmarks(
          cursor,
          20,
          folderParam,
          query || undefined,
          controller.signal,
        );
        if (
          controller.signal.aborted ||
          reqId !== reqIdRef.current ||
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
        setError(null);
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== reqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setError(isAPIError(err) ? err.message : 'Could not load bookmarks.');
      } finally {
        if (bookmarksAbortRef.current === controller) {
          bookmarksAbortRef.current = null;
        }
        if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId && !controller.signal.aborted && reqId === reqIdRef.current) {
          setLoading(false);
          setLoadingMore(false);
        }
      }
    },
    [upsertPosts],
  );

  const currentUserId = currentUser?.id ?? null;

  // Load folders when user signs in
  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId) {
      foldersAbortRef.current?.abort();
      foldersAbortRef.current = null;
      setFolders([]);
      return;
    }
    void fetchFolders();
    return () => {
      foldersAbortRef.current?.abort();
      foldersAbortRef.current = null;
    };
  }, [authChecked, currentUserId, fetchFolders]);

  // Reload bookmarks whenever auth, selected folder, or debounced search query changes
  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId) {
      bookmarksAbortRef.current?.abort();
      bookmarksAbortRef.current = null;
      reqIdRef.current += 1;
      setLoading(false);
      return;
    }
    void fetchBookmarks('initial', selectedFolder, debouncedQuery);
    return () => {
      bookmarksAbortRef.current?.abort();
      bookmarksAbortRef.current = null;
      reqIdRef.current += 1;
    };
  }, [authChecked, currentUserId, selectedFolder, debouncedQuery, fetchBookmarks]);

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
          void fetchBookmarks('more', selectedFolder, debouncedQuery, nextCursor);
        }
      },
      { rootMargin: '320px 0px' },
    );

    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [hasMore, loading, loadingMore, nextCursor, selectedFolder, debouncedQuery, fetchBookmarks]);

  // Keep visible list synced: removing a bookmark immediately drops the post from view
  const visiblePosts: Post[] = [];
  for (const id of postIds) {
    const post = postsById[id];
    if (!post) continue;
    const target = post.repost_of ?? post;
    if (target.bookmarked === false) continue;
    visiblePosts.push(post);
  }

  const activeFolderObj =
    selectedFolder !== 'all' && selectedFolder !== 'unfiled'
      ? folders.find((f) => f.id === selectedFolder) ?? null
      : null;

  async function handleCreateFolder(event: FormEvent) {
    event.preventDefault();
    const trimmed = newFolderName.trim();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!trimmed || savingFolder || !expectedUserId) return;
    setSavingFolder(true);
    try {
      const { folder } = await api.createBookmarkFolder(trimmed);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setFolders((prev) => [...prev, folder]);
      setNewFolderName('');
      setCreatingFolder(false);
      selectFolder(folder.id);
      addToast(`Created folder "${folder.name}"`);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not create folder', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSavingFolder(false);
      }
    }
  }

  async function handleRenameFolder(event: FormEvent) {
    event.preventDefault();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!renamingFolderId || savingFolder || !expectedUserId) return;
    const trimmed = renameFolderName.trim();
    if (!trimmed) return;
    setSavingFolder(true);
    try {
      const { folder } = await api.renameBookmarkFolder(renamingFolderId, trimmed);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setFolders((prev) => prev.map((f) => (f.id === folder.id ? { ...f, name: folder.name } : f)));
      setRenamingFolderId(null);
      setRenameFolderName('');
      addToast(`Renamed folder to "${folder.name}"`);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not rename folder', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSavingFolder(false);
      }
    }
  }

  async function handleDeleteFolder(folder: BookmarkFolder) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (savingFolder || !expectedUserId) return;
    setSavingFolder(true);
    try {
      await api.deleteBookmarkFolder(folder.id);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setFolders((prev) => prev.filter((f) => f.id !== folder.id));
      const clearedFromDeletedFolder = visiblePosts
        .filter((p) => {
          const t = p.repost_of ?? p;
          return p.bookmark_folder_id === folder.id || t.bookmark_folder_id === folder.id;
        })
        .map((p) =>
          p.repost_of
            ? {
                ...p,
                bookmark_folder_id: null,
                repost_of: { ...p.repost_of, bookmark_folder_id: null },
              }
            : { ...p, bookmark_folder_id: null },
        );
      if (clearedFromDeletedFolder.length > 0) {
        upsertPosts(clearedFromDeletedFolder);
      }
      if (selectedFolderRef.current === folder.id) {
        selectFolder('all');
      }
      setRenamingFolderId(null);
      addToast(`Deleted folder "${folder.name}"`);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not delete folder', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSavingFolder(false);
      }
    }
  }

  async function handleAssignFolder(post: Post, rawFolderId: string) {
    const target = post.repost_of ?? post;
    const targetId = target.id;
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (movingPostId || !expectedUserId) return;
    const targetFolderId = rawFolderId === '' ? null : rawFolderId;
    setMovingPostId(targetId);
    try {
      await api.assignBookmarkFolder(targetId, targetFolderId);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const targetName = targetFolderId
        ? (folders.find((f) => f.id === targetFolderId)?.name ?? 'folder')
        : 'Unfiled';
      addToast(`Moved bookmark to ${targetName}`);

      // Immediately update bookmark_folder_id in normalized post store
      const updatedPost: Post =
        post.repost_of && post.id !== target.id
          ? {
              ...post,
              bookmark_folder_id: targetFolderId,
              repost_of: {
                ...post.repost_of,
                bookmark_folder_id: targetFolderId,
              },
            }
          : {
              ...post,
              bookmark_folder_id: targetFolderId,
            };
      upsertPosts([updatedPost]);

      // Drop from current filtered view if it no longer belongs here
      const currentFolder = selectedFolderRef.current;
      if (
        (currentFolder === 'unfiled' && targetFolderId !== null) ||
        (currentFolder !== 'all' &&
          currentFolder !== 'unfiled' &&
          currentFolder !== targetFolderId)
      ) {
        setPostIds((prev) => prev.filter((id) => id !== post.id && id !== targetId));
      }
      void fetchFolders();
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not move bookmark', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setMovingPostId(null);
      }
    }
  }

  async function handleConfirmClearAll() {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (clearing || !expectedUserId) return;
    setClearing(true);
    try {
      await api.clearBookmarks();
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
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
      void fetchFolders();
      addToast('Cleared all Bookmarks');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not clear bookmarks', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setClearing(false);
      }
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

        {currentUser && visiblePosts.length > 0 && selectedFolder === 'all' && !debouncedQuery && (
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

      {/* Signed-in Search + Folders Pill Bar */}
      {currentUser && (
        <div className="border-b border-[var(--border-primary)] px-4 py-3">
          {/* Instant Search Input */}
          <div className="flex h-[40px] items-center gap-2 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3.5 focus-within:border-[var(--accent)] focus-within:bg-[var(--bg-primary)]">
            <SearchIcon size={17} className="shrink-0 text-[var(--text-secondary)]" />
            <input
              type="search"
              value={searchInput}
              onChange={(event) => setSearchInput(event.target.value)}
              placeholder="Search Bookmarks"
              aria-label="Search bookmarks"
              className="w-full min-w-0 border-0 bg-transparent text-[14px] leading-5 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]"
            />
            {searchInput.length > 0 && (
              <button
                type="button"
                onClick={() => setSearchInput('')}
                aria-label="Clear bookmark search"
                className="flex h-6 w-6 shrink-0 items-center justify-center rounded-full border-0 bg-[var(--accent)] text-[var(--accent-text-on)]"
              >
                <CloseIcon size={13} />
              </button>
            )}
          </div>

          {/* Folder Pills Row */}
          <div
            role="tablist"
            aria-label="Bookmark folders"
            className="mt-2.5 flex items-center gap-2 overflow-x-auto pb-0.5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
          >
            <button
              type="button"
              role="tab"
              aria-selected={selectedFolder === 'all'}
              onClick={() => {
                selectFolder('all');
                setRenamingFolderId(null);
              }}
              className={`h-8 shrink-0 rounded-full border px-3.5 text-[13px] font-bold transition-colors ${
                selectedFolder === 'all'
                  ? 'border-[var(--accent)] bg-[var(--accent)] text-[var(--accent-text-on)]'
                  : 'border-[var(--border-subtle)] bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              All
            </button>

            <button
              type="button"
              role="tab"
              aria-selected={selectedFolder === 'unfiled'}
              onClick={() => {
                selectFolder('unfiled');
                setRenamingFolderId(null);
              }}
              className={`h-8 shrink-0 rounded-full border px-3.5 text-[13px] font-bold transition-colors ${
                selectedFolder === 'unfiled'
                  ? 'border-[var(--accent)] bg-[var(--accent)] text-[var(--accent-text-on)]'
                  : 'border-[var(--border-subtle)] bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              Unfiled
            </button>

            {folders.map((folder) => {
              const isSelected = selectedFolder === folder.id;
              return (
                <button
                  key={folder.id}
                  type="button"
                  role="tab"
                  aria-selected={isSelected}
                  onClick={() => {
                    selectFolder(folder.id);
                    setRenamingFolderId(null);
                  }}
                  className={`inline-flex h-8 shrink-0 items-center gap-1.5 rounded-full border px-3.5 text-[13px] font-bold transition-colors ${
                    isSelected
                      ? 'border-[var(--accent)] bg-[var(--accent)] text-[var(--accent-text-on)]'
                      : 'border-[var(--border-subtle)] bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                  }`}
                >
                  <FolderInlineIcon size={13} />
                  <span className="max-w-[120px] truncate">{folder.name}</span>
                  {typeof folder.item_count === 'number' && (
                    <span className="tw-nums text-[12px] opacity-80">{folder.item_count}</span>
                  )}
                </button>
              );
            })}

            <button
              type="button"
              onClick={() => {
                setCreatingFolder((prev) => !prev);
                setRenamingFolderId(null);
              }}
              className="inline-flex h-8 shrink-0 items-center gap-1 rounded-full border border-dashed border-[var(--border-subtle)] bg-transparent px-3 text-[13px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
            >
              <PlusIcon size={14} />
              <span>New folder</span>
            </button>
          </div>

          {/* Inline New Folder Creator */}
          {creatingFolder && (
            <form
              onSubmit={(event) => void handleCreateFolder(event)}
              className="mt-2.5 flex items-center gap-2"
            >
              <input
                type="text"
                value={newFolderName}
                maxLength={50}
                autoFocus
                onChange={(event) => setNewFolderName(event.target.value)}
                placeholder="Folder name (e.g. Research, Recipes)"
                aria-label="New folder name"
                className="h-9 flex-1 rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
              />
              <button
                type="submit"
                disabled={savingFolder || newFolderName.trim().length === 0}
                className="h-9 rounded-full border-0 bg-[var(--accent)] px-4 text-[13px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
              >
                Create
              </button>
              <button
                type="button"
                onClick={() => {
                  setCreatingFolder(false);
                  setNewFolderName('');
                }}
                className="h-9 rounded-full border border-[var(--border-subtle)] bg-transparent px-3 text-[13px] font-bold text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
              >
                Cancel
              </button>
            </form>
          )}

          {/* Selected Folder Actions (Rename / Delete) */}
          {activeFolderObj && (
            <div className="mt-2.5 flex flex-wrap items-center justify-between gap-2 rounded-[10px] bg-[var(--bg-secondary)] px-3 py-2 text-[13px]">
              {renamingFolderId === activeFolderObj.id ? (
                <form
                  onSubmit={(event) => void handleRenameFolder(event)}
                  className="flex flex-1 items-center gap-2"
                >
                  <input
                    type="text"
                    value={renameFolderName}
                    maxLength={50}
                    autoFocus
                    onChange={(event) => setRenameFolderName(event.target.value)}
                    aria-label="Rename folder"
                    className="h-8 flex-1 rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2.5 text-[13px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                  <button
                    type="submit"
                    disabled={savingFolder || renameFolderName.trim().length === 0}
                    className="h-8 rounded-full border-0 bg-[var(--accent)] px-3 text-[12px] font-bold text-[var(--accent-text-on)] disabled:opacity-50"
                  >
                    Save
                  </button>
                  <button
                    type="button"
                    onClick={() => {
                      setRenamingFolderId(null);
                      setRenameFolderName('');
                    }}
                    className="h-8 rounded-full border border-[var(--border-subtle)] bg-transparent px-2.5 text-[12px] font-bold text-[var(--text-secondary)]"
                  >
                    Cancel
                  </button>
                </form>
              ) : (
                <>
                  <span className="font-bold text-[var(--text-primary)]">
                    Folder: {activeFolderObj.name}
                  </span>
                  <div className="flex items-center gap-2">
                    <button
                      type="button"
                      onClick={() => {
                        setRenamingFolderId(activeFolderObj.id);
                        setRenameFolderName(activeFolderObj.name);
                      }}
                      className="rounded-full border border-[var(--border-subtle)] bg-transparent px-3 py-1 text-[12px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                    >
                      Rename
                    </button>
                    <button
                      type="button"
                      disabled={savingFolder}
                      onClick={() => void handleDeleteFolder(activeFolderObj)}
                      className="rounded-full border border-[var(--danger-border)] bg-transparent px-3 py-1 text-[12px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)] disabled:opacity-50"
                    >
                      Delete folder
                    </button>
                  </div>
                </>
              )}
            </div>
          )}
        </div>
      )}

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
            onClick={() => void fetchBookmarks('initial', selectedFolder, debouncedQuery)}
            className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Try again
          </button>
        </div>
      ) : visiblePosts.length === 0 ? (
        <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-12">
          <BrandMascot size={108} className="mb-5" />
          <h2 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
            {debouncedQuery
              ? 'No matching bookmarks'
              : activeFolderObj
                ? `"${activeFolderObj.name}" is empty`
                : selectedFolder === 'unfiled'
                  ? 'No unfiled bookmarks'
                  : 'Save posts for later'}
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            {debouncedQuery
              ? `No bookmarked posts matched "${debouncedQuery}".`
              : activeFolderObj
                ? 'Assign any bookmarked post to this folder using the Move to folder selector.'
                : 'Bookmark posts to easily find them again in the future. Your bookmarks are private.'}
          </p>
        </div>
      ) : (
        <section aria-label="Bookmarked posts">
          {visiblePosts.map((post) => {
            const target = post.repost_of ?? post;
            const targetId = target.id;
            const currentFolderId =
              post.bookmark_folder_id !== undefined
                ? (post.bookmark_folder_id ?? '')
                : target.bookmark_folder_id !== undefined
                  ? (target.bookmark_folder_id ?? '')
                  : selectedFolder !== 'all' && selectedFolder !== 'unfiled'
                    ? selectedFolder
                    : '';
            return (
              <div key={post.id} className="border-b border-[var(--border-primary)]">
                <PostCard
                  post={post}
                  className="!border-b-0"
                  onDeleted={(deletedId) =>
                    setPostIds((prev) => prev.filter((pid) => pid !== deletedId))
                  }
                />
                {folders.length > 0 && (
                  <div className="flex items-center justify-end gap-2 bg-[var(--bg-secondary)]/40 px-4 py-1.5 text-[12px] text-[var(--text-secondary)]">
                    <FolderInlineIcon size={13} className="shrink-0" />
                    <label htmlFor={`tw-move-bm-${targetId}`} className="sr-only">
                      Move bookmark to folder
                    </label>
                    <select
                      id={`tw-move-bm-${targetId}`}
                      disabled={movingPostId === targetId}
                      value={currentFolderId}
                      onChange={(event) => void handleAssignFolder(post, event.target.value)}
                      className="rounded-full border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2.5 py-0.5 text-[12px] font-medium text-[var(--text-primary)] outline-none focus:border-[var(--accent)] disabled:opacity-50"
                    >
                      <option value="">Unfiled</option>
                      {folders.map((f) => (
                        <option key={f.id} value={f.id}>
                          {f.name}
                        </option>
                      ))}
                    </select>
                  </div>
                )}
              </div>
            );
          })}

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
                  onClick={() =>
                    void fetchBookmarks('more', selectedFolder, debouncedQuery, nextCursor)
                  }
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
