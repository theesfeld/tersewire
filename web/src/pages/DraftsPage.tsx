import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { api, isAPIError } from '../api/client';
import { BrandMascot } from '../components/BrandAssets';
import {
  AlertCircleIcon,
  CalendarIcon,
  ClockIcon,
  EditIcon,
  PlusIcon,
  SendIcon,
  TrashIcon,
} from '../components/Icons';
import { countGraphemes, formatExactTime, formatRelativeTime } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { PostDraft } from '../types/api';

type DraftsTab = 'drafts' | 'scheduled';

/** Converts an ISO timestamp string to local `YYYY-MM-DDTHH:mm` for `<input type="datetime-local">`. */
function toLocalDateTimeInput(iso?: string | null): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function formatPollDuration(minutes: number): string {
  if (!minutes || minutes <= 0) return '24h';
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.round(minutes / 60);
  if (hours < 24) return `${hours}h`;
  const days = Math.round(hours / 24);
  return `${days}d`;
}

/**
 * Drafts & Scheduled Posts Page (`/drafts`)
 * - Authenticated user workspace with Drafts (`!scheduled_at`) and Scheduled (`scheduled_at` present) tabs.
 * - Supports Publish now, inline Edit / Schedule (including clearing schedule), New draft, and Delete.
 */
export function DraftsPage() {
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <DraftsPageContent key={currentUserId ?? 'guest'} />;
}

function DraftsPageContent() {
  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const addToast = useAppStore((s) => s.addToast);

  const maxPostChars = config.max_post_chars > 0 ? config.max_post_chars : 256;

  const [activeTab, setActiveTab] = useState<DraftsTab>('drafts');
  const [drafts, setDrafts] = useState<PostDraft[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  // Inline create draft form
  const [creatingOpen, setCreatingOpen] = useState(false);
  const [newBody, setNewBody] = useState('');
  const [newScheduleLocal, setNewScheduleLocal] = useState('');
  const [savingNew, setSavingNew] = useState(false);

  // Inline edit state for an existing draft
  const [editingId, setEditingId] = useState<string | null>(null);
  const [editBody, setEditBody] = useState('');
  const [editScheduleLocal, setEditScheduleLocal] = useState('');
  const [savingEdit, setSavingEdit] = useState(false);

  // Per-item busy action state
  const [busyId, setBusyId] = useState<string | null>(null);

  const reqIdRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  const loadDrafts = useCallback(async () => {
    abortRef.current?.abort();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) {
      abortRef.current = null;
      reqIdRef.current += 1;
      setDrafts([]);
      setLoading(false);
      return;
    }
    const controller = new AbortController();
    abortRef.current = controller;
    const reqId = ++reqIdRef.current;

    setDrafts([]);
    setLoading(true);
    setError(null);
    try {
      const { drafts: list } = await api.listDrafts(controller.signal);
      if (
        controller.signal.aborted ||
        reqId !== reqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      const unpublished = (Array.isArray(list) ? list : []).filter(
        (d) => !d.published_post_id,
      );
      setDrafts(unpublished);
    } catch (err) {
      if (
        controller.signal.aborted ||
        reqId !== reqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setError(isAPIError(err) ? err.message : 'Could not load drafts.');
    } finally {
      if (abortRef.current === controller) {
        abortRef.current = null;
      }
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId && !controller.signal.aborted && reqId === reqIdRef.current) {
        setLoading(false);
      }
    }
  }, []);

  const currentUserId = currentUser?.id ?? null;

  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId) {
      abortRef.current?.abort();
      abortRef.current = null;
      reqIdRef.current += 1;
      setDrafts([]);
      setLoading(false);
      return;
    }
    void loadDrafts();
    return () => {
      abortRef.current?.abort();
      abortRef.current = null;
      reqIdRef.current += 1;
    };
  }, [authChecked, currentUserId, loadDrafts]);

  const unscheduledDrafts = useMemo(
    () => drafts.filter((d) => !d.scheduled_at),
    [drafts],
  );

  const scheduledDrafts = useMemo(
    () =>
      drafts
        .filter((d) => Boolean(d.scheduled_at))
        .sort((a, b) => {
          const ta = new Date(a.scheduled_at ?? '').getTime();
          const tb = new Date(b.scheduled_at ?? '').getTime();
          return ta - tb;
        }),
    [drafts],
  );

  const visibleDrafts = activeTab === 'drafts' ? unscheduledDrafts : scheduledDrafts;

  function startEditing(draft: PostDraft) {
    setEditingId(draft.id);
    setEditBody(draft.body);
    setEditScheduleLocal(toLocalDateTimeInput(draft.scheduled_at));
  }

  function cancelEditing() {
    setEditingId(null);
    setEditBody('');
    setEditScheduleLocal('');
  }

  async function handleCreateDraft(event: FormEvent) {
    event.preventDefault();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (savingNew || !expectedUserId) return;
    const trimmed = newBody.trim();
    if (!trimmed) {
      addToast('Draft body cannot be empty.', 'error');
      return;
    }
    if (countGraphemes(newBody) > maxPostChars) {
      addToast(`Draft exceeds ${maxPostChars} characters.`, 'error');
      return;
    }

    let scheduledISO: string | null = null;
    if (newScheduleLocal.trim()) {
      const parsed = new Date(newScheduleLocal);
      if (Number.isNaN(parsed.getTime())) {
        addToast('Invalid schedule date and time.', 'error');
        return;
      }
      scheduledISO = parsed.toISOString();
    }

    setSavingNew(true);
    try {
      const { draft } = await api.createDraft({
        body: newBody,
        scheduled_at: scheduledISO,
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setDrafts((prev) => [draft, ...prev]);
      setNewBody('');
      setNewScheduleLocal('');
      setCreatingOpen(false);
      setActiveTab(draft.scheduled_at ? 'scheduled' : 'drafts');
      addToast(draft.scheduled_at ? 'Post scheduled' : 'Saved to Drafts');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not save draft.', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSavingNew(false);
      }
    }
  }

  async function handleSaveEdit(draft: PostDraft, event: FormEvent) {
    event.preventDefault();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (savingEdit || !expectedUserId) return;
    const hasMedia = Array.isArray(draft.media_ids) && draft.media_ids.length > 0;
    if (editBody.trim().length === 0 && !hasMedia) {
      addToast('Draft cannot be empty.', 'error');
      return;
    }
    if (countGraphemes(editBody) > maxPostChars) {
      addToast(`Draft exceeds ${maxPostChars} characters.`, 'error');
      return;
    }

    let scheduledISO: string | null = null;
    if (editScheduleLocal.trim()) {
      const parsed = new Date(editScheduleLocal);
      if (Number.isNaN(parsed.getTime())) {
        addToast('Invalid schedule date and time.', 'error');
        return;
      }
      scheduledISO = parsed.toISOString();
    }

    setSavingEdit(true);
    try {
      const { draft: updated } = await api.updateDraft(draft.id, {
        body: editBody,
        media_ids: draft.media_ids ?? [],
        in_reply_to_post_id: draft.in_reply_to_post_id ?? null,
        quote_of_id: draft.quote_of_id ?? null,
        poll_options: draft.poll_options ?? [],
        poll_duration_min: draft.poll_duration_min ?? 0,
        scheduled_at: scheduledISO,
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setDrafts((prev) => prev.map((d) => (d.id === updated.id ? updated : d)));
      cancelEditing();
      addToast(updated.scheduled_at ? 'Scheduled post updated' : 'Draft updated');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not update draft.', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSavingEdit(false);
      }
    }
  }

  async function handlePublishNow(draft: PostDraft) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (busyId || !expectedUserId) return;
    setBusyId(draft.id);
    try {
      const hasPoll = Array.isArray(draft.poll_options) && draft.poll_options.length >= 2;
      const { post } = await api.createPost({
        body: draft.body,
        media_ids: draft.media_ids && draft.media_ids.length > 0 ? draft.media_ids : undefined,
        in_reply_to_post_id: draft.in_reply_to_post_id ?? undefined,
        quote_of_id: draft.quote_of_id ?? undefined,
        poll: hasPoll
          ? {
              options: draft.poll_options,
              duration_min: draft.poll_duration_min > 0 ? draft.poll_duration_min : 1440,
            }
          : undefined,
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      // Clean up the draft row before upserting the post so no concurrent reload can re-insert it
      try {
        await api.deleteDraft(draft.id);
      } catch {
        // Post is already published even if draft cleanup fails transiently
      }
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      upsertPosts([post]);
      setDrafts((prev) => prev.filter((d) => d.id !== draft.id));
      if (editingId === draft.id) cancelEditing();
      addToast('Published post');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not publish draft.', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setBusyId(null);
      }
    }
  }

  async function handleDeleteDraft(draft: PostDraft) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (busyId || !expectedUserId) return;
    setBusyId(draft.id);
    try {
      await api.deleteDraft(draft.id);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setDrafts((prev) => prev.filter((d) => d.id !== draft.id));
      if (editingId === draft.id) cancelEditing();
      addToast(draft.scheduled_at ? 'Scheduled post deleted' : 'Draft deleted');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not delete draft.', 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setBusyId(null);
      }
    }
  }

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Header */}
      <div className="tw-sticky-header flex items-center justify-between gap-3 px-4">
        <div className="min-w-0">
          <h1 className="m-0 truncate text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            Drafts
          </h1>
          {currentUser && (
            <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
              @{currentUser.handle}
            </div>
          )}
        </div>

        {currentUser && (
          <button
            type="button"
            onClick={() => setCreatingOpen((prev) => !prev)}
            className="inline-flex h-[34px] shrink-0 items-center gap-1.5 rounded-full border-0 bg-[var(--accent)] px-4 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            <PlusIcon size={16} />
            <span>New draft</span>
          </button>
        )}
      </div>

      {/* Guest Guard */}
      {authChecked && !currentUser ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
          <BrandMascot size={108} className="mb-5" />
          <h2 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
            Drafts &amp; scheduled posts
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            Sign in to save unfinished posts as private drafts or schedule them to publish automatically.
          </p>
          <button
            type="button"
            onClick={() => openAuthModal('login')}
            className="mt-6 inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Sign in
          </button>
        </div>
      ) : (
        <>
          {/* Inline New Draft Creator */}
          {creatingOpen && (
            <form
              onSubmit={(event) => void handleCreateDraft(event)}
              className="border-b border-[var(--border-primary)] bg-[var(--bg-secondary)]/40 p-4"
            >
              <label htmlFor="tw-new-draft-body" className="sr-only">
                Draft post text
              </label>
              <textarea
                id="tw-new-draft-body"
                rows={3}
                autoFocus
                value={newBody}
                onChange={(event) => setNewBody(event.target.value)}
                placeholder="Write a draft or schedule a post for later…"
                className="w-full resize-none rounded-[12px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-2.5 text-[15px] leading-5 text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
              />
              <div className="mt-3 flex flex-wrap items-center justify-between gap-3">
                <div className="flex flex-wrap items-center gap-2">
                  <label
                    htmlFor="tw-new-draft-schedule"
                    className="inline-flex items-center gap-1.5 text-[13px] font-medium text-[var(--text-secondary)]"
                  >
                    <CalendarIcon size={15} />
                    <span>Schedule (optional):</span>
                  </label>
                  <input
                    id="tw-new-draft-schedule"
                    type="datetime-local"
                    value={newScheduleLocal}
                    onChange={(event) => setNewScheduleLocal(event.target.value)}
                    className="h-9 rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2.5 text-[13px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  />
                  {newScheduleLocal && (
                    <button
                      type="button"
                      onClick={() => setNewScheduleLocal('')}
                      className="border-0 bg-transparent px-1 text-[12px] font-bold text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
                    >
                      Clear
                    </button>
                  )}
                </div>

                <div className="flex items-center gap-2">
                  <span
                    className={`tw-nums text-[12px] ${
                      countGraphemes(newBody) > maxPostChars
                        ? 'font-bold text-[var(--danger)]'
                        : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {countGraphemes(newBody)}/{maxPostChars}
                  </span>
                  <button
                    type="button"
                    onClick={() => {
                      setCreatingOpen(false);
                      setNewBody('');
                      setNewScheduleLocal('');
                    }}
                    className="h-9 rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[13px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                  >
                    Cancel
                  </button>
                  <button
                    type="submit"
                    disabled={
                      savingNew ||
                      newBody.trim().length === 0 ||
                      countGraphemes(newBody) > maxPostChars
                    }
                    className="h-9 rounded-full border-0 bg-[var(--accent)] px-4 text-[13px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
                  >
                    {savingNew
                      ? 'Saving…'
                      : newScheduleLocal
                        ? 'Schedule'
                        : 'Save draft'}
                  </button>
                </div>
              </div>
            </form>
          )}

          {/* Tabs: Drafts | Scheduled */}
          <div
            role="tablist"
            aria-label="Draft categories"
            className="grid h-[48px] grid-cols-2 border-b border-[var(--border-primary)]"
          >
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'drafts'}
              onClick={() => setActiveTab('drafts')}
              className="relative flex items-center justify-center gap-1.5 border-0 bg-transparent text-[15px] transition-colors hover:bg-[var(--bg-hover)]"
            >
              <span
                className={
                  activeTab === 'drafts'
                    ? 'font-bold text-[var(--text-primary)]'
                    : 'font-medium text-[var(--text-secondary)]'
                }
              >
                Drafts
              </span>
              {unscheduledDrafts.length > 0 && (
                <span className="tw-nums rounded-full bg-[var(--bg-tertiary)] px-2 py-0.5 text-[12px] font-bold text-[var(--text-secondary)]">
                  {unscheduledDrafts.length}
                </span>
              )}
              {activeTab === 'drafts' && (
                <span className="absolute bottom-0 h-[4px] w-14 rounded-full bg-[var(--accent)]" />
              )}
            </button>

            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'scheduled'}
              onClick={() => setActiveTab('scheduled')}
              className="relative flex items-center justify-center gap-1.5 border-0 bg-transparent text-[15px] transition-colors hover:bg-[var(--bg-hover)]"
            >
              <span
                className={
                  activeTab === 'scheduled'
                    ? 'font-bold text-[var(--text-primary)]'
                    : 'font-medium text-[var(--text-secondary)]'
                }
              >
                Scheduled
              </span>
              {scheduledDrafts.length > 0 && (
                <span className="tw-nums rounded-full bg-[var(--accent-tint)] px-2 py-0.5 text-[12px] font-bold text-[var(--accent)]">
                  {scheduledDrafts.length}
                </span>
              )}
              {activeTab === 'scheduled' && (
                <span className="absolute bottom-0 h-[4px] w-20 rounded-full bg-[var(--accent)]" />
              )}
            </button>
          </div>

          {loading ? (
            <div className="space-y-3 p-4" role="status" aria-label="Loading drafts">
              {Array.from({ length: 3 }, (_, idx) => (
                <div
                  key={idx}
                  className="rounded-[12px] border border-[var(--border-primary)] p-4"
                >
                  <div className="tw-skeleton h-4 w-[88%] rounded-full bg-[var(--bg-tertiary)]" />
                  <div className="tw-skeleton mt-2 h-4 w-[62%] rounded-full bg-[var(--bg-secondary)]" />
                  <div className="tw-skeleton mt-4 h-7 w-40 rounded-full bg-[var(--bg-secondary)]" />
                </div>
              ))}
            </div>
          ) : error ? (
            <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
              <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
              <p className="m-0 text-[15px] text-[var(--text-secondary)]">{error}</p>
              <button
                type="button"
                onClick={() => void loadDrafts()}
                className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)]"
              >
                Try again
              </button>
            </div>
          ) : visibleDrafts.length === 0 ? (
            <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-12">
              <BrandMascot size={108} className="mb-5" />
              <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
                {activeTab === 'drafts' ? 'No saved drafts' : 'No scheduled posts'}
              </h2>
              <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
                {activeTab === 'drafts'
                  ? 'Save works in progress from the composer or create a draft above to finish later.'
                  : 'Schedule posts to publish automatically at a future date and time.'}
              </p>
              <button
                type="button"
                onClick={() => setCreatingOpen(true)}
                className="mt-5 inline-flex h-[40px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
              >
                {activeTab === 'drafts' ? 'Write a draft' : 'Schedule a post'}
              </button>
            </div>
          ) : (
            <section aria-label={activeTab === 'drafts' ? 'Saved drafts' : 'Scheduled posts'}>
              {visibleDrafts.map((draft) => {
                const isEditing = editingId === draft.id;
                const isBusy = busyId === draft.id;
                const hasPoll =
                  Array.isArray(draft.poll_options) && draft.poll_options.length > 0;
                const mediaCount = Array.isArray(draft.media_ids) ? draft.media_ids.length : 0;

                return (
                  <article
                    key={draft.id}
                    className="border-b border-[var(--border-primary)] px-4 py-4"
                  >
                    {isEditing ? (
                      <form
                        onSubmit={(event) => void handleSaveEdit(draft, event)}
                        className="space-y-3"
                      >
                        <textarea
                          rows={4}
                          autoFocus
                          value={editBody}
                          onChange={(event) => setEditBody(event.target.value)}
                          aria-label="Edit draft text"
                          className="w-full resize-none rounded-[12px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-2.5 text-[15px] leading-5 text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                        />

                        <div className="flex flex-wrap items-center gap-2">
                          <label
                            htmlFor={`tw-edit-sched-${draft.id}`}
                            className="inline-flex items-center gap-1.5 text-[13px] font-medium text-[var(--text-secondary)]"
                          >
                            <CalendarIcon size={15} />
                            <span>Schedule:</span>
                          </label>
                          <input
                            id={`tw-edit-sched-${draft.id}`}
                            type="datetime-local"
                            value={editScheduleLocal}
                            onChange={(event) => setEditScheduleLocal(event.target.value)}
                            className="h-9 rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2.5 text-[13px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                          />
                          {editScheduleLocal && (
                            <button
                              type="button"
                              onClick={() => setEditScheduleLocal('')}
                              className="rounded-full border border-[var(--border-subtle)] bg-transparent px-2.5 py-1 text-[12px] font-bold text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                            >
                              Clear schedule
                            </button>
                          )}
                        </div>

                        <div className="flex items-center justify-between gap-2 pt-1">
                          <span
                            className={`tw-nums text-[12px] ${
                              countGraphemes(editBody) > maxPostChars
                                ? 'font-bold text-[var(--danger)]'
                                : 'text-[var(--text-secondary)]'
                            }`}
                          >
                            {countGraphemes(editBody)}/{maxPostChars}
                          </span>

                          <div className="flex items-center gap-2">
                            <button
                              type="button"
                              disabled={savingEdit}
                              onClick={cancelEditing}
                              className="h-9 rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[13px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                            >
                              Cancel
                            </button>
                            <button
                              type="submit"
                              disabled={
                                savingEdit ||
                                (editBody.trim().length === 0 && mediaCount === 0) ||
                                countGraphemes(editBody) > maxPostChars
                              }
                              className="h-9 rounded-full border-0 bg-[var(--accent)] px-4 text-[13px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
                            >
                              {savingEdit ? 'Saving…' : 'Save changes'}
                            </button>
                          </div>
                        </div>
                      </form>
                    ) : (
                      <>
                        {/* Badges & Schedule Header */}
                        <div className="mb-2 flex flex-wrap items-center gap-2 text-[12px]">
                          {draft.scheduled_at && (
                            <span className="inline-flex items-center gap-1.5 rounded-full bg-[var(--accent-tint)] px-2.5 py-1 font-bold text-[var(--accent)]">
                              <ClockIcon size={13} />
                              <span>Scheduled for {formatExactTime(draft.scheduled_at)}</span>
                            </span>
                          )}

                          {hasPoll && (
                            <span className="inline-flex items-center rounded-full border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-2.5 py-0.5 font-bold text-[var(--text-primary)]">
                              Poll · {draft.poll_options.length} options ·{' '}
                              {formatPollDuration(draft.poll_duration_min)}
                            </span>
                          )}

                          {mediaCount > 0 && (
                            <span className="inline-flex items-center rounded-full border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-2.5 py-0.5 font-medium text-[var(--text-secondary)]">
                              {mediaCount} {mediaCount === 1 ? 'attachment' : 'attachments'}
                            </span>
                          )}

                          {draft.in_reply_to_post_id && (
                            <span className="inline-flex items-center rounded-full border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-2.5 py-0.5 font-medium text-[var(--text-secondary)]">
                              Reply
                            </span>
                          )}

                          {draft.quote_of_id && (
                            <span className="inline-flex items-center rounded-full border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-2.5 py-0.5 font-medium text-[var(--text-secondary)]">
                              Quote post
                            </span>
                          )}
                        </div>

                        {/* Draft Body */}
                        {draft.body.trim().length > 0 ? (
                          <p className="m-0 whitespace-pre-wrap break-words text-[15px] leading-5 text-[var(--text-primary)]">
                            {draft.body}
                          </p>
                        ) : (
                          <p className="m-0 italic text-[14px] text-[var(--text-secondary)]">
                            (Media-only draft)
                          </p>
                        )}

                        {/* Poll Options Preview */}
                        {hasPoll && (
                          <div className="mt-2.5 flex flex-wrap gap-1.5">
                            {draft.poll_options.map((opt, idx) => (
                              <span
                                key={`${draft.id}-opt-${idx}`}
                                className="rounded-[8px] border border-[var(--border-primary)] bg-[var(--bg-secondary)]/60 px-2.5 py-1 text-[12px] text-[var(--text-secondary)]"
                              >
                                {idx + 1}. {opt}
                              </span>
                            ))}
                          </div>
                        )}

                        {/* Footer: Updated time & Actions */}
                        <div className="mt-3.5 flex flex-wrap items-center justify-between gap-2">
                          <span className="text-[12px] text-[var(--text-secondary)]">
                            Updated {formatRelativeTime(draft.updated_at)}
                          </span>

                          <div className="flex flex-wrap items-center gap-2">
                            <button
                              type="button"
                              disabled={isBusy}
                              onClick={() => void handlePublishNow(draft)}
                              className="inline-flex h-[32px] items-center gap-1.5 rounded-full border-0 bg-[var(--accent)] px-3.5 text-[13px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
                            >
                              <SendIcon size={13} />
                              <span>{isBusy ? 'Publishing…' : 'Publish now'}</span>
                            </button>

                            <button
                              type="button"
                              disabled={isBusy}
                              onClick={() => startEditing(draft)}
                              className="inline-flex h-[32px] items-center gap-1.5 rounded-full border border-[var(--border-subtle)] bg-transparent px-3 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
                            >
                              <EditIcon size={13} />
                              <span>Edit / Schedule</span>
                            </button>

                            <button
                              type="button"
                              disabled={isBusy}
                              onClick={() => void handleDeleteDraft(draft)}
                              aria-label="Delete draft"
                              className="inline-flex h-[32px] items-center gap-1 rounded-full border border-[var(--danger-border)] bg-transparent px-3 text-[13px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)] disabled:opacity-50"
                            >
                              <TrashIcon size={13} />
                              <span>Delete</span>
                            </button>
                          </div>
                        </div>
                      </>
                    )}
                  </article>
                );
              })}
            </section>
          )}
        </>
      )}
    </div>
  );
}
