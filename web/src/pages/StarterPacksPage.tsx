import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { createPortal } from 'react-dom';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { Avatar } from '../components/Avatar';
import { BrandMascot } from '../components/BrandAssets';
import {
  AlertCircleIcon,
  ArrowLeftIcon,
  CloseIcon,
  PlusIcon,
  StarterPacksIcon,
  TrashIcon,
  UserPlusIcon,
} from '../components/Icons';
import { UserRowSkeletonList } from '../components/Skeleton';
import { UserRow } from '../components/UserRow';
import { formatRelativeTime } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { StarterPack, User } from '../types/api';

function parseMemberHandles(raw: string): string[] {
  const parts = raw
    .split(/[\s,]+/)
    .map((s) => s.trim().replace(/^@+/, ''))
    .filter(Boolean);
  const seen = new Set<string>();
  const unique: string[] = [];
  for (const h of parts) {
    const key = h.toLowerCase();
    if (!seen.has(key)) {
      seen.add(key);
      unique.push(h);
    }
  }
  return unique;
}

/**
 * Starter Packs Page (`/starter-packs` and `/starter-packs/:slug`)
 * - Index: Browse community Starter Packs + Create Starter Pack modal for signed-in users.
 * - Detail: Hydrated creator & members list, one-click "Follow all" CTA, individual Follow buttons, owner Delete.
 */
export function StarterPacksPage() {
  const { slug } = useParams<{ slug?: string }>();
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  const userKey = currentUserId ?? 'guest';
  if (slug) {
    return <StarterPackDetailView key={`${slug}:${userKey}`} slug={slug} />;
  }
  return <StarterPacksIndexView key={userKey} />;
}

/* ============================================================================
 * Starter Packs Index View (`/starter-packs`)
 * ============================================================================ */

function StarterPacksIndexView() {
  const navigate = useNavigate();

  const currentUser = useAppStore((s) => s.currentUser);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const addToast = useAppStore((s) => s.addToast);

  const [packs, setPacks] = useState<StarterPack[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  // Create modal state
  const [createOpen, setCreateOpen] = useState(false);
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [handlesText, setHandlesText] = useState('');
  const [creating, setCreating] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);

  // People quick-add search inside Create modal
  const [searchTerm, setSearchTerm] = useState('');
  const [searchResults, setSearchResults] = useState<User[]>([]);

  const packsAbortRef = useRef<AbortController | null>(null);
  const packsReqIdRef = useRef(0);

  const parsedHandles = useMemo(() => parseMemberHandles(handlesText), [handlesText]);

  const loadPacks = useCallback(async () => {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    packsAbortRef.current?.abort();
    const controller = new AbortController();
    packsAbortRef.current = controller;
    const reqId = ++packsReqIdRef.current;

    setLoading(true);
    setError(null);
    try {
      const { starter_packs } = await api.listStarterPacks(controller.signal);
      if (
        controller.signal.aborted ||
        reqId !== packsReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      const list = Array.isArray(starter_packs) ? starter_packs : [];
      const owners = list.map((p) => p.owner).filter((u): u is User => Boolean(u));
      if (owners.length > 0) upsertUsers(owners);
      setPacks(list);
    } catch (err) {
      if (
        controller.signal.aborted ||
        reqId !== packsReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setError(isAPIError(err) ? err.message : 'Could not load Starter Packs.');
    } finally {
      if (packsAbortRef.current === controller) {
        packsAbortRef.current = null;
      }
      if (
        !controller.signal.aborted &&
        reqId === packsReqIdRef.current &&
        (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
      ) {
        setLoading(false);
      }
    }
  }, [upsertUsers]);

  useEffect(() => {
    void loadPacks();
    return () => {
      packsAbortRef.current?.abort();
      packsAbortRef.current = null;
      packsReqIdRef.current += 1;
    };
  }, [loadPacks]);

  // Escape dismissal for Create modal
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

  // Debounced people search helper for adding members
  useEffect(() => {
    if (!createOpen) {
      setSearchResults([]);
      return;
    }
    const clean = searchTerm.trim().replace(/^@+/, '');
    if (!clean) {
      setSearchResults([]);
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
            const added = new Set(parsedHandles.map((h) => h.toLowerCase()));
            setSearchResults(
              (page.items ?? []).filter((u) => !added.has(u.handle.toLowerCase())),
            );
          }
        })
        .catch(() => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setSearchResults([]);
          }
        });
    }, 180);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [createOpen, searchTerm, parsedHandles]);

  function handleAppendHandle(handle: string) {
    const current = parseMemberHandles(handlesText);
    if (!current.some((h) => h.toLowerCase() === handle.toLowerCase())) {
      const next = [...current, handle].join(', ');
      setHandlesText(next);
    }
    setSearchTerm('');
    setSearchResults([]);
  }

  async function handleCreatePack(event: FormEvent) {
    event.preventDefault();
    const expectedUserId = currentUser?.id;
    if (!expectedUserId || creating) return;
    const trimmedName = name.trim();
    if (!trimmedName) {
      setCreateError('Pack name is required.');
      return;
    }
    if (parsedHandles.length === 0) {
      setCreateError('Add at least one account handle.');
      return;
    }

    setCreating(true);
    setCreateError(null);
    try {
      const { starter_pack } = await api.createStarterPack({
        name: trimmedName,
        description: description.trim(),
        member_handles: parsedHandles,
      });
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setCreateOpen(false);
      setName('');
      setDescription('');
      setHandlesText('');
      setSearchTerm('');
      addToast(`Created Starter Pack "${starter_pack.name}"`);
      navigate(`/starter-packs/${encodeURIComponent(starter_pack.slug)}`);
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : 'Could not create Starter Pack.';
      setCreateError(msg);
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setCreating(false);
      }
    }
  }

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Header */}
      <div className="tw-sticky-header flex items-center justify-between gap-3 px-4">
        <div className="min-w-0">
          <h1 className="m-0 truncate text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            Starter Packs
          </h1>
          <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
            Follow curated groups of accounts in one click
          </div>
        </div>

        {currentUser && (
          <button
            type="button"
            onClick={() => {
              setCreateError(null);
              setCreateOpen(true);
            }}
            className="inline-flex h-[34px] shrink-0 items-center gap-1.5 rounded-full border-0 bg-[var(--accent)] px-4 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            <PlusIcon size={16} />
            <span className="hidden sm:inline">Create Starter Pack</span>
            <span className="sm:hidden">Create</span>
          </button>
        )}
      </div>

      {loading ? (
        <div className="space-y-3 p-4" role="status" aria-label="Loading Starter Packs">
          {Array.from({ length: 4 }, (_, idx) => (
            <div
              key={idx}
              className="rounded-[16px] border border-[var(--border-primary)] p-4"
            >
              <div className="tw-skeleton h-5 w-44 rounded-full bg-[var(--bg-tertiary)]" />
              <div className="tw-skeleton mt-2 h-3.5 w-28 rounded-full bg-[var(--bg-secondary)]" />
              <div className="tw-skeleton mt-3 h-3.5 w-[85%] rounded-full bg-[var(--bg-secondary)]" />
            </div>
          ))}
        </div>
      ) : error ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
          <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
          <p className="m-0 text-[15px] text-[var(--text-secondary)]">{error}</p>
          <button
            type="button"
            onClick={() => void loadPacks()}
            className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)]"
          >
            Try again
          </button>
        </div>
      ) : packs.length === 0 ? (
        <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-12">
          <BrandMascot size={108} className="mb-5" />
          <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
            No Starter Packs yet
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            Starter Packs help newcomers discover interesting accounts on this instance without any algorithmic recommendations.
          </p>
          {currentUser && (
            <button
              type="button"
              onClick={() => {
                setCreateError(null);
                setCreateOpen(true);
              }}
              className="mt-5 inline-flex h-[42px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
            >
              Create the first Starter Pack
            </button>
          )}
        </div>
      ) : (
        <div className="flex flex-col gap-3 p-4">
          {packs.map((pack) => (
            <Link
              key={pack.id}
              to={`/starter-packs/${encodeURIComponent(pack.slug)}`}
              className="group block rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-primary)] p-4 transition-colors hover:border-[var(--border-subtle)] hover:bg-[var(--bg-post-hover)]"
            >
              <div className="flex items-start justify-between gap-3">
                <div className="flex min-w-0 items-center gap-3">
                  <div className="flex h-11 w-11 shrink-0 items-center justify-center rounded-[12px] bg-[var(--accent-tint)] text-[var(--accent)]">
                    <StarterPacksIcon size={22} />
                  </div>
                  <div className="min-w-0">
                    <h2 className="m-0 truncate text-[17px] font-extrabold leading-5 text-[var(--text-primary)] group-hover:underline">
                      {pack.name}
                    </h2>
                    <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[13px] text-[var(--text-secondary)]">
                      {pack.owner ? (
                        <>
                          <span>by @{pack.owner.handle}</span>
                          <span aria-hidden="true">·</span>
                        </>
                      ) : null}
                      <span className="tw-nums font-medium">
                        {pack.member_count} {pack.member_count === 1 ? 'account' : 'accounts'}
                      </span>
                      {pack.created_at && (
                        <>
                          <span aria-hidden="true">·</span>
                          <span>{formatRelativeTime(pack.created_at)}</span>
                        </>
                      )}
                    </div>
                  </div>
                </div>
              </div>

              {pack.description.trim().length > 0 && (
                <p className="mb-0 mt-3 line-clamp-2 text-[14px] leading-5 text-[var(--text-secondary)]">
                  {pack.description}
                </p>
              )}
            </Link>
          ))}
        </div>
      )}

      {/* Create Starter Pack Modal */}
      {createOpen &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="tw-create-pack-title"
            onClick={() => setCreateOpen(false)}
            className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="flex max-h-[85dvh] w-full max-w-[480px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)]"
            >
              <div className="flex items-center gap-3 border-b border-[var(--border-primary)] px-4 py-3">
                <button
                  type="button"
                  onClick={() => setCreateOpen(false)}
                  aria-label="Close"
                  className="flex h-8 w-8 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                >
                  <CloseIcon size={18} />
                </button>
                <h2
                  id="tw-create-pack-title"
                  className="m-0 text-[18px] font-bold text-[var(--text-primary)]"
                >
                  Create Starter Pack
                </h2>
              </div>

              <form
                onSubmit={(event) => void handleCreatePack(event)}
                className="min-h-0 flex-1 space-y-4 overflow-y-auto p-4"
              >
                <div>
                  <label
                    htmlFor="tw-pack-name"
                    className="mb-1.5 block text-[13px] font-bold text-[var(--text-secondary)]"
                  >
                    Name
                  </label>
                  <input
                    id="tw-pack-name"
                    type="text"
                    required
                    maxLength={80}
                    autoFocus
                    value={name}
                    onChange={(event) => setName(event.target.value)}
                    placeholder="e.g. Self-Hosters & Linux Devs"
                    className="h-11 w-full rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 text-[15px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                </div>

                <div>
                  <label
                    htmlFor="tw-pack-desc"
                    className="mb-1.5 block text-[13px] font-bold text-[var(--text-secondary)]"
                  >
                    Description
                  </label>
                  <textarea
                    id="tw-pack-desc"
                    rows={2}
                    maxLength={240}
                    value={description}
                    onChange={(event) => setDescription(event.target.value)}
                    placeholder="Who should follow this Starter Pack?"
                    className="w-full resize-none rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-2.5 text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                </div>

                <div>
                  <label
                    htmlFor="tw-pack-handles"
                    className="mb-1.5 block text-[13px] font-bold text-[var(--text-secondary)]"
                  >
                    Member handles (comma or space separated)
                  </label>
                  <textarea
                    id="tw-pack-handles"
                    rows={3}
                    value={handlesText}
                    onChange={(event) => {
                      setHandlesText(event.target.value);
                      if (createError) setCreateError(null);
                    }}
                    placeholder="@ada, @linus, grace"
                    className="w-full resize-none rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-2.5 text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                  {parsedHandles.length > 0 && (
                    <div className="mt-2 flex flex-wrap gap-1.5">
                      {parsedHandles.map((h) => (
                        <span
                          key={h.toLowerCase()}
                          className="inline-flex items-center rounded-full bg-[var(--bg-secondary)] px-2.5 py-0.5 text-[12px] font-medium text-[var(--text-primary)]"
                        >
                          @{h}
                        </span>
                      ))}
                    </div>
                  )}
                </div>

                {/* Quick people finder */}
                <div>
                  <label
                    htmlFor="tw-pack-search-people"
                    className="mb-1.5 block text-[12px] font-bold text-[var(--text-secondary)]"
                  >
                    Quick-add by searching accounts
                  </label>
                  <input
                    id="tw-pack-search-people"
                    type="text"
                    value={searchTerm}
                    onChange={(event) => setSearchTerm(event.target.value)}
                    placeholder="Search to append @handle…"
                    className="h-9 w-full rounded-[10px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 text-[13px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                  {searchResults.length > 0 && (
                    <div className="mt-1.5 overflow-hidden rounded-[10px] border border-[var(--border-primary)] bg-[var(--bg-primary)]">
                      {searchResults.map((person) => (
                        <button
                          key={person.id}
                          type="button"
                          onClick={() => handleAppendHandle(person.handle)}
                          className="flex w-full items-center justify-between gap-2 border-0 bg-transparent px-3 py-2 text-left transition-colors hover:bg-[var(--bg-hover)]"
                        >
                          <div className="flex min-w-0 items-center gap-2">
                            <Avatar user={person} size={28} hoverOverlay={false} />
                            <div className="min-w-0">
                              <div className="truncate text-[13px] font-bold text-[var(--text-primary)]">
                                {person.display_name}
                              </div>
                              <div className="truncate text-[12px] text-[var(--text-secondary)]">
                                @{person.handle}
                              </div>
                            </div>
                          </div>
                          <span className="text-[12px] font-bold text-[var(--accent)]">+ Add</span>
                        </button>
                      ))}
                    </div>
                  )}
                </div>

                {createError && (
                  <p role="alert" className="m-0 text-[13px] text-[var(--danger)]">
                    {createError}
                  </p>
                )}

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
                    disabled={creating || name.trim().length === 0 || parsedHandles.length === 0}
                    className="h-10 rounded-full border-0 bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
                  >
                    {creating ? 'Creating…' : 'Create Starter Pack'}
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
 * Starter Pack Detail View (`/starter-packs/:slug`)
 * ============================================================================ */

function StarterPackDetailView({ slug }: { slug: string }) {
  const navigate = useNavigate();

  const currentUser = useAppStore((s) => s.currentUser);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const addToast = useAppStore((s) => s.addToast);

  const [pack, setPack] = useState<StarterPack | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [followingAll, setFollowingAll] = useState(false);
  const [followAllResult, setFollowAllResult] = useState<string | null>(null);

  const [deleteOpen, setDeleteOpen] = useState(false);
  const [deleting, setDeleting] = useState(false);

  const packReqIdRef = useRef(0);
  const packAbortRef = useRef<AbortController | null>(null);

  const loadPack = useCallback(async () => {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    packAbortRef.current?.abort();
    const controller = new AbortController();
    packAbortRef.current = controller;
    const reqId = ++packReqIdRef.current;

    setLoading(true);
    setError(null);
    try {
      const { starter_pack } = await api.getStarterPack(slug, controller.signal);
      if (
        controller.signal.aborted ||
        reqId !== packReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setPack(starter_pack);
      if (starter_pack.owner) {
        upsertUsers([starter_pack.owner], false);
      }
      if (Array.isArray(starter_pack.members) && starter_pack.members.length > 0) {
        upsertUsers(starter_pack.members, true);
      }
    } catch (err) {
      if (
        controller.signal.aborted ||
        reqId !== packReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setError(isAPIError(err) ? err.message : 'Starter Pack not found.');
    } finally {
      if (packAbortRef.current === controller) {
        packAbortRef.current = null;
      }
      if (
        !controller.signal.aborted &&
        reqId === packReqIdRef.current &&
        (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
      ) {
        setLoading(false);
      }
    }
  }, [slug, upsertUsers]);

  useEffect(() => {
    void loadPack();
    return () => {
      packAbortRef.current?.abort();
      packAbortRef.current = null;
      packReqIdRef.current += 1;
    };
  }, [loadPack]);

  // Escape handler for Delete confirmation modal
  useEffect(() => {
    if (!deleteOpen) return;
    function onKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        setDeleteOpen(false);
      }
    }
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [deleteOpen]);

  const isOwner = Boolean(currentUser && pack && currentUser.id === pack.owner_id);
  const members = pack?.members ?? [];

  async function handleFollowAll() {
    if (!pack) return;
    if (!currentUser) {
      openAuthModal('login');
      return;
    }
    if (followingAll) return;

    const expectedUserId = currentUser.id;
    setFollowingAll(true);
    setFollowAllResult(null);
    try {
      const res = await api.followAllStarterPack(pack.slug);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;

      const followed = res.followed ?? 0;
      const requested = res.requested ?? 0;

      let summary: string;
      if (followed > 0 && requested > 0) {
        summary = `Followed ${followed} ${followed === 1 ? 'account' : 'accounts'} and requested ${requested} protected ${requested === 1 ? 'account' : 'accounts'}.`;
      } else if (followed > 0) {
        summary = `Followed ${followed} ${followed === 1 ? 'account' : 'accounts'}.`;
      } else if (requested > 0) {
        summary = `Requested ${requested} protected ${requested === 1 ? 'account' : 'accounts'}.`;
      } else {
        summary = 'You already follow everyone in this Starter Pack.';
      }

      setFollowAllResult(summary);
      addToast(summary);

      // Refresh hydrated member states so every row reflects updated following/requested flags
      packAbortRef.current?.abort();
      const refreshController = new AbortController();
      packAbortRef.current = refreshController;
      const refreshReqId = ++packReqIdRef.current;

      const { starter_pack: refreshed } = await api.getStarterPack(
        pack.slug,
        refreshController.signal,
      );
      if (
        refreshController.signal.aborted ||
        refreshReqId !== packReqIdRef.current ||
        useAppStore.getState().currentUser?.id !== expectedUserId
      ) {
        return;
      }
      setPack(refreshed);
      if (refreshed.owner) {
        upsertUsers([refreshed.owner], false);
      }
      if (Array.isArray(refreshed.members) && refreshed.members.length > 0) {
        upsertUsers(refreshed.members, true);
      }
    } catch (err) {
      if (err instanceof DOMException && err.name === 'AbortError') return;
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      addToast(
        isAPIError(err) ? err.message : 'Could not follow accounts in this Starter Pack.',
        'error',
      );
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setFollowingAll(false);
      }
    }
  }

  async function handleConfirmDelete() {
    const expectedUserId = currentUser?.id;
    if (!pack || !expectedUserId || deleting) return;
    setDeleting(true);
    try {
      await api.deleteStarterPack(pack.id);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      addToast(`Deleted Starter Pack "${pack.name}"`);
      navigate('/starter-packs', { replace: true });
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not delete Starter Pack.', 'error');
      setDeleting(false);
    }
  }

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Header */}
      <div className="tw-sticky-header flex items-center gap-3 px-3">
        <button
          type="button"
          onClick={() => navigate('/starter-packs')}
          aria-label="Back to Starter Packs"
          className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <ArrowLeftIcon size={20} />
        </button>
        <div className="min-w-0 flex-1">
          <h1 className="m-0 truncate text-[19px] font-bold leading-6 text-[var(--text-primary)]">
            {pack ? pack.name : 'Starter Pack'}
          </h1>
          {pack && (
            <div className="tw-nums truncate text-[13px] leading-4 text-[var(--text-secondary)]">
              {pack.member_count} {pack.member_count === 1 ? 'account' : 'accounts'}
            </div>
          )}
        </div>
      </div>

      {loading ? (
        <div>
          <div className="border-b border-[var(--border-primary)] p-4">
            <div className="tw-skeleton h-6 w-52 rounded-full bg-[var(--bg-tertiary)]" />
            <div className="tw-skeleton mt-2 h-4 w-72 rounded-full bg-[var(--bg-secondary)]" />
            <div className="tw-skeleton mt-4 h-10 w-36 rounded-full bg-[var(--bg-tertiary)]" />
          </div>
          <UserRowSkeletonList count={5} />
        </div>
      ) : error || !pack ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
          <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
          <p className="m-0 text-[15px] text-[var(--text-secondary)]">
            {error ?? 'Starter Pack not found.'}
          </p>
          <Link
            to="/starter-packs"
            className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)]"
          >
            Browse Starter Packs
          </Link>
        </div>
      ) : (
        <>
          {/* Pack Hero Card */}
          <div className="border-b border-[var(--border-primary)] px-4 py-5">
            <div className="flex items-start gap-3">
              <div className="flex h-12 w-12 shrink-0 items-center justify-center rounded-[14px] bg-[var(--accent-tint)] text-[var(--accent)]">
                <StarterPacksIcon size={24} />
              </div>
              <div className="min-w-0 flex-1">
                <h2 className="m-0 text-[22px] font-extrabold leading-7 text-[var(--text-primary)]">
                  {pack.name}
                </h2>
                {pack.owner && (
                  <Link
                    to={`/${encodeURIComponent(pack.owner.handle)}`}
                    className="mt-1 inline-flex items-center gap-1.5 text-[14px] text-[var(--text-secondary)] hover:underline"
                  >
                    <Avatar user={pack.owner} size={20} hoverOverlay={false} />
                    <span>Curated by</span>
                    <span className="font-bold text-[var(--text-primary)]">
                      {pack.owner.display_name}
                    </span>
                    <span>@{pack.owner.handle}</span>
                  </Link>
                )}
              </div>
            </div>

            {pack.description.trim().length > 0 && (
              <p className="mb-0 mt-3 whitespace-pre-wrap break-words text-[15px] leading-5 text-[var(--text-primary)]">
                {pack.description}
              </p>
            )}

            <div className="mt-4 flex flex-wrap items-center gap-2.5">
              <button
                type="button"
                disabled={followingAll || members.length === 0}
                onClick={() => void handleFollowAll()}
                className="inline-flex h-[40px] items-center gap-2 rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
              >
                <UserPlusIcon size={17} />
                <span>{followingAll ? 'Following…' : 'Follow all'}</span>
              </button>

              {isOwner && (
                <button
                  type="button"
                  onClick={() => setDeleteOpen(true)}
                  className="inline-flex h-[40px] items-center gap-1.5 rounded-full border border-[var(--danger-border)] bg-transparent px-4 text-[14px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)]"
                >
                  <TrashIcon size={15} />
                  <span>Delete pack</span>
                </button>
              )}
            </div>

            {followAllResult && (
              <div
                role="status"
                className="mt-3 rounded-[12px] border border-[var(--border-primary)] bg-[var(--accent-tint)] px-3.5 py-2.5 text-[14px] font-medium text-[var(--text-primary)]"
              >
                {followAllResult}
              </div>
            )}
          </div>

          {/* Members List */}
          <section aria-label="Accounts in this Starter Pack">
            <div className="border-b border-[var(--border-primary)] bg-[var(--bg-secondary)]/40 px-4 py-2 text-[13px] font-bold text-[var(--text-secondary)]">
              Accounts in this pack ({members.length})
            </div>

            {members.length === 0 ? (
              <p className="m-0 px-4 py-10 text-center text-[15px] text-[var(--text-secondary)]">
                This Starter Pack currently has no active accounts.
              </p>
            ) : (
              members.map((member) => (
                <UserRow
                  key={member.id}
                  user={member}
                  className="border-b border-[var(--border-primary)]"
                />
              ))
            )}
          </section>
        </>
      )}

      {/* Delete Confirmation Modal */}
      {deleteOpen &&
        pack &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="tw-delete-pack-title"
            onClick={() => setDeleteOpen(false)}
            className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="w-full max-w-[320px] rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] p-6 shadow-[var(--shadow-popover)]"
            >
              <h2
                id="tw-delete-pack-title"
                className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]"
              >
                Delete Starter Pack?
              </h2>
              <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
                This permanently removes &ldquo;{pack.name}&rdquo;. Accounts you already followed will stay followed.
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
