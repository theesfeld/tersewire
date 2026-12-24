import { useEffect, useRef, useState, type MouseEvent } from 'react';
import { createPortal } from 'react-dom';
import { Link, useNavigate } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { useTrackPostView } from '../hooks/useViewTracker';
import { withBasePath } from '../lib/basePath';
import {
  countGraphemes,
  formatCount,
  formatExactTime,
  formatFullCount,
  formatRelativeTime,
} from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { Poll, Post, PostEdit } from '../types/api';
import { Avatar } from './Avatar';
import {
  AlertCircleIcon,
  BlockIcon,
  BookmarkIcon,
  ClockIcon,
  CloseIcon,
  LikeIcon,
  LinkIcon,
  MoreHorizontalIcon,
  MuteIcon,
  QuoteIcon,
  ReplyIcon,
  RepostIcon,
  ShareIcon,
  TrashIcon,
  ViewsIcon,
} from './Icons';
import { MediaGrid } from './MediaGrid';
import { PostRichText } from './RichText';

function PinInlineIcon({ size = 16, className }: { size?: number; className?: string }) {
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
        d="M15 4.5 19.5 9l-2 2-1.5-.5-3.5 3.5.5 3-1.5 1.5-3.25-3.25L4 19.5l4.25-4.25L5 12l1.5-1.5 3 .5 3.5-3.5-.5-1.5 2.5-1.5Z"
        stroke="currentColor"
        strokeWidth={1.75}
        strokeLinejoin="round"
        strokeLinecap="round"
      />
    </svg>
  );
}

function PollCheckIcon({ size = 15, className }: { size?: number; className?: string }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className={className}
    >
      <circle cx="12" cy="12" r="9" stroke="currentColor" strokeWidth={1.85} />
      <path
        d="m8.5 12.25 2.25 2.25 4.75-5"
        stroke="currentColor"
        strokeWidth={2}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function formatPollRemaining(expiresAt: string, expired: boolean): string {
  if (expired) return 'Final results';
  const expMs = new Date(expiresAt).getTime();
  if (Number.isNaN(expMs)) return 'Final results';
  const diffMs = expMs - Date.now();
  if (diffMs <= 0) return 'Final results';
  const totalMin = Math.max(1, Math.ceil(diffMs / 60000));
  if (totalMin < 60) {
    return `${totalMin}m left`;
  }
  const totalHours = Math.floor(totalMin / 60);
  if (totalHours < 24) {
    return `${totalHours}h left`;
  }
  const days = Math.floor(totalHours / 24);
  return `${days}d left`;
}

export type PostCardVariant = 'feed' | 'focal' | 'ancestor';

export interface PostCardProps {
  post: Post;
  variant?: PostCardVariant;
  hasThreadLineAbove?: boolean;
  hasThreadLineBelow?: boolean;
  onDeleted?: (id: string) => void;
  className?: string;
}

function isInteractiveTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return Boolean(
    target.closest(
      'a, button, input, textarea, select, [role="button"], [role="link"], [role="menu"], [role="menuitem"], [role="dialog"]',
    ),
  );
}

async function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fallback below
    }
  }
  if (typeof document === 'undefined') return false;
  try {
    const textarea = document.createElement('textarea');
    textarea.value = text;
    textarea.setAttribute('readonly', '');
    textarea.style.position = 'fixed';
    textarea.style.opacity = '0';
    textarea.style.pointerEvents = 'none';
    document.body.appendChild(textarea);
    textarea.select();
    const ok = document.execCommand('copy');
    document.body.removeChild(textarea);
    return ok;
  } catch {
    return false;
  }
}

function pluralize(count: number, singular: string, plural: string): string {
  return count === 1 ? singular : plural;
}

/**
 * Pixel-accurate X.com Post Card supporting feed, ancestor, and focal thread views.
 * - Zero verification badges or checkmarks.
 * - Plain read-only view counters (never an analytics modal), gated by config.enable_view_counters.
 * - Live normalized store hydration for optimistic like/repost/bookmark/mute/block updates.
 */
export function PostCard({
  post,
  variant = 'feed',
  hasThreadLineAbove = false,
  hasThreadLineBelow = false,
  onDeleted,
  className = '',
}: PostCardProps) {
  const navigate = useNavigate();

  // Read live normalized outer post & unwrap bare reposts
  const liveOuterPost = useAppStore((s) => s.posts[post.id]) ?? post;
  const isBareRepost = Boolean(liveOuterPost.repost_of);
  const displayPostId = isBareRepost ? liveOuterPost.repost_of!.id : liveOuterPost.id;

  const liveInnerPost = useAppStore((s) => s.posts[displayPostId]);
  const displayPost: Post =
    liveInnerPost ?? (isBareRepost ? liveOuterPost.repost_of! : liveOuterPost);

  const liveAuthor =
    useAppStore(
      (s) =>
        s.usersById[displayPost.author_id] ??
        s.usersByHandle[displayPost.author.handle.toLowerCase()],
    ) ?? displayPost.author;

  const liveReposter =
    useAppStore((s) =>
      isBareRepost
        ? (s.usersById[liveOuterPost.author_id] ??
          s.usersByHandle[liveOuterPost.author.handle.toLowerCase()])
        : undefined,
    ) ?? (isBareRepost ? liveOuterPost.author : null);

  const quotedId = displayPost.quote_of?.id ?? displayPost.quote_of_id;
  const liveQuotedPost =
    useAppStore((s) => (quotedId ? s.posts[quotedId] : undefined)) ?? displayPost.quote_of;

  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const focusedPostId = useAppStore((s) => s.focusedPostId);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const openCompose = useAppStore((s) => s.openCompose);
  const openReportModal = useAppStore((s) => s.openReportModal);
  const openLightbox = useAppStore((s) => s.openLightbox);
  const toggleLike = useAppStore((s) => s.toggleLike);
  const toggleRepost = useAppStore((s) => s.toggleRepost);
  const toggleBookmark = useAppStore((s) => s.toggleBookmark);
  const deletePost = useAppStore((s) => s.deletePost);
  const toggleMute = useAppStore((s) => s.toggleMute);
  const toggleBlock = useAppStore((s) => s.toggleBlock);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const setCurrentUser = useAppStore((s) => s.setCurrentUser);
  const addToast = useAppStore((s) => s.addToast);

  const showViewCounters = config.enable_view_counters !== false;
  const maxPostChars = config.max_post_chars > 0 ? config.max_post_chars : 256;
  const editWindowMin = config.post_edit_window_min > 0 ? config.post_edit_window_min : 15;

  const viewTrackerRef = useTrackPostView(displayPost.id);

  const [menuOpen, setMenuOpen] = useState(false);
  const [repostMenuOpen, setRepostMenuOpen] = useState(false);
  const [likeAnimating, setLikeAnimating] = useState(false);

  // v2 Poll, Edit, History & Pin state
  const [votingPollPos, setVotingPollPos] = useState<number | null>(null);
  const [editModalOpen, setEditModalOpen] = useState(false);
  const [editDraftBody, setEditDraftBody] = useState('');
  const [savingEdit, setSavingEdit] = useState(false);
  const [editError, setEditError] = useState<string | null>(null);

  const [historyModalOpen, setHistoryModalOpen] = useState(false);
  const [loadingHistory, setLoadingHistory] = useState(false);
  const [editHistory, setEditHistory] = useState<PostEdit[]>([]);
  const [historyError, setHistoryError] = useState<string | null>(null);
  const [pinning, setPinning] = useState(false);

  const menuContainerRef = useRef<HTMLDivElement>(null);
  const repostContainerRef = useRef<HTMLDivElement>(null);
  const likeTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const isFocal = variant === 'focal';
  const isOwnPost = currentUser?.id === displayPost.author_id;
  const isFocused =
    !isFocal && (focusedPostId === displayPost.id || focusedPostId === liveOuterPost.id);
  const isPinnedPost = Boolean(liveOuterPost.is_pinned || displayPost.is_pinned);
  const isPinnedByMe = Boolean(
    isOwnPost && (displayPost.is_pinned || currentUser?.pinned_post_id === displayPost.id),
  );
  const wasEdited = (displayPost.edit_count ?? 0) > 0;
  const createdMs = new Date(displayPost.created_at).getTime();
  const isWithinEditWindow =
    !Number.isNaN(createdMs) && Date.now() - createdMs <= editWindowMin * 60 * 1000;
  const canEditPost =
    isOwnPost && !isBareRepost && config.enable_post_editing !== false && isWithinEditWindow;

  const authorProfilePath = `/${encodeURIComponent(liveAuthor.handle)}`;
  const permalinkPath = `${authorProfilePath}/status/${encodeURIComponent(displayPost.id)}`;
  const exactTime = formatExactTime(displayPost.created_at);
  const relativeTime = formatRelativeTime(displayPost.created_at);

  // Clean up spring animation timer on unmount
  useEffect(() => {
    return () => {
      if (likeTimerRef.current !== null) {
        clearTimeout(likeTimerRef.current);
      }
    };
  }, []);

  // Outside-click & Escape dismissal for ··· overflow menu
  useEffect(() => {
    if (!menuOpen) return;

    function handleMouseDown(event: globalThis.MouseEvent) {
      if (
        menuContainerRef.current &&
        !menuContainerRef.current.contains(event.target as Node)
      ) {
        setMenuOpen(false);
      }
    }

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        setMenuOpen(false);
      }
    }

    document.addEventListener('mousedown', handleMouseDown);
    document.addEventListener('keydown', handleKeyDown, true);
    return () => {
      document.removeEventListener('mousedown', handleMouseDown);
      document.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [menuOpen]);

  // Outside-click & Escape dismissal for Repost/Quote popover
  useEffect(() => {
    if (!repostMenuOpen) return;

    function handleMouseDown(event: globalThis.MouseEvent) {
      if (
        repostContainerRef.current &&
        !repostContainerRef.current.contains(event.target as Node)
      ) {
        setRepostMenuOpen(false);
      }
    }

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        setRepostMenuOpen(false);
      }
    }

    document.addEventListener('mousedown', handleMouseDown);
    document.addEventListener('keydown', handleKeyDown, true);
    return () => {
      document.removeEventListener('mousedown', handleMouseDown);
      document.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [repostMenuOpen]);

  // Escape dismissal for Edit Post / Edit History modals
  useEffect(() => {
    if (!editModalOpen && !historyModalOpen) return;

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        setEditModalOpen(false);
        setHistoryModalOpen(false);
      }
    }

    document.addEventListener('keydown', handleKeyDown, true);
    return () => {
      document.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [editModalOpen, historyModalOpen]);

  function ensurePostInStore() {
    if (!useAppStore.getState().posts[displayPost.id]) {
      upsertPosts([displayPost]);
    }
  }

  function ensureAuthorInStore() {
    if (!useAppStore.getState().usersByHandle[liveAuthor.handle.toLowerCase()]) {
      upsertUsers([liveAuthor]);
    }
  }

  function handleCardClick(event: MouseEvent<HTMLElement>) {
    if (isFocal) return;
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
    if (isInteractiveTarget(event.target)) return;
    const selection = window.getSelection()?.toString();
    if (selection && selection.length > 0) return;

    navigate(permalinkPath);
  }

  async function handleCopyLink(event?: MouseEvent) {
    event?.stopPropagation();
    setMenuOpen(false);
    const canonicalUrl = `${window.location.origin}${withBasePath(`/${liveAuthor.handle}/status/${displayPost.id}`)}`;
    const copied = await copyTextToClipboard(canonicalUrl);
    if (copied) {
      addToast('Copied link to post');
    } else {
      addToast('Could not copy link', 'error');
    }
  }

  async function handleDelete(event: MouseEvent) {
    event.stopPropagation();
    setMenuOpen(false);
    const expectedUserId = currentUser?.id ?? null;
    ensurePostInStore();
    await deletePost(displayPost.id);
    if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
    if (!useAppStore.getState().posts[displayPost.id]) {
      onDeleted?.(displayPost.id);
    }
  }

  function handleOpenEditModal(event: MouseEvent) {
    event.stopPropagation();
    setMenuOpen(false);
    setEditDraftBody(displayPost.body);
    setEditError(null);
    setEditModalOpen(true);
  }

  async function handleSaveEdit() {
    if (!currentUser || savingEdit) return;
    const trimmed = editDraftBody.trim();
    if (trimmed.length === 0) {
      setEditError('Post cannot be empty.');
      return;
    }
    if (countGraphemes(editDraftBody) > maxPostChars) {
      setEditError(`Post exceeds ${maxPostChars} characters.`);
      return;
    }

    const expectedUserId = currentUser.id;
    setSavingEdit(true);
    setEditError(null);
    try {
      const { post: updated } = await api.editPost(displayPost.id, editDraftBody);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      upsertPosts([updated]);
      setEditModalOpen(false);
      addToast('Post updated');
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : 'Could not update post';
      setEditError(msg);
      addToast(msg, 'error');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setSavingEdit(false);
      }
    }
  }

  async function handleOpenHistoryModal(event: MouseEvent) {
    event.stopPropagation();
    const expectedUserId = currentUser?.id ?? null;
    setHistoryModalOpen(true);
    setLoadingHistory(true);
    setHistoryError(null);
    try {
      const { edits } = await api.getPostHistory(displayPost.id);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setEditHistory(Array.isArray(edits) ? edits : []);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setHistoryError(isAPIError(err) ? err.message : 'Could not load edit history.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setLoadingHistory(false);
      }
    }
  }

  async function handleTogglePin(event: MouseEvent) {
    event.stopPropagation();
    setMenuOpen(false);
    if (!currentUser || pinning) return;

    const expectedUserId = currentUser.id;
    setPinning(true);
    const prevPinnedId = currentUser.pinned_post_id ?? null;
    try {
      if (isPinnedByMe) {
        await api.unpinPost(displayPost.id);
        const latestState = useAppStore.getState();
        if (latestState.currentUser?.id !== expectedUserId) return;
        setCurrentUser({ ...latestState.currentUser, pinned_post_id: null });
        upsertPosts([{ ...displayPost, is_pinned: false }]);
        addToast('Unpinned from your profile');
      } else {
        await api.pinPost(displayPost.id);
        const latestState = useAppStore.getState();
        if (latestState.currentUser?.id !== expectedUserId) return;
        setCurrentUser({ ...latestState.currentUser, pinned_post_id: displayPost.id });
        const storePosts = latestState.posts;
        const updates: Post[] = [{ ...displayPost, is_pinned: true }];
        if (prevPinnedId && prevPinnedId !== displayPost.id && storePosts[prevPinnedId]) {
          updates.push({ ...storePosts[prevPinnedId], is_pinned: false });
        }
        upsertPosts(updates);
        addToast('Pinned to your profile');
      }
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      addToast(isAPIError(err) ? err.message : 'Could not update pinned post', 'error');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setPinning(false);
      }
    }
  }

  async function handleVotePoll(event: MouseEvent, position: number) {
    event.stopPropagation();
    if (!currentUser) {
      openAuthModal('login');
      return;
    }
    if (votingPollPos !== null) return;
    const expectedUserId = currentUser.id;
    setVotingPollPos(position);
    try {
      const { poll: updatedPoll } = await api.votePoll(displayPost.id, position);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      upsertPosts([{ ...displayPost, poll: updatedPoll }]);
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      if (isAPIError(err) && err.status === 401) {
        openAuthModal('login');
      } else {
        addToast(isAPIError(err) ? err.message : 'Could not submit vote', 'error');
      }
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setVotingPollPos(null);
      }
    }
  }

  function handleMuteToggle(event: MouseEvent) {
    event.stopPropagation();
    setMenuOpen(false);
    ensureAuthorInStore();
    void toggleMute(liveAuthor.handle);
  }

  function handleBlockToggle(event: MouseEvent) {
    event.stopPropagation();
    setMenuOpen(false);
    ensureAuthorInStore();
    void toggleBlock(liveAuthor.handle);
  }

  function handleReplyClick(event: MouseEvent) {
    event.stopPropagation();
    ensurePostInStore();
    openCompose({ replyTo: displayPost });
  }

  function handleRepostAction(event: MouseEvent) {
    event.stopPropagation();
    setRepostMenuOpen(false);
    ensurePostInStore();
    void toggleRepost(displayPost.id);
  }

  function handleQuoteAction(event: MouseEvent) {
    event.stopPropagation();
    setRepostMenuOpen(false);
    ensurePostInStore();
    openCompose({ quoteOf: displayPost });
  }

  function handleLikeClick(event: MouseEvent) {
    event.stopPropagation();
    ensurePostInStore();
    if (currentUser && !displayPost.liked) {
      setLikeAnimating(true);
      if (likeTimerRef.current !== null) {
        clearTimeout(likeTimerRef.current);
      }
      likeTimerRef.current = setTimeout(() => {
        setLikeAnimating(false);
        likeTimerRef.current = null;
      }, 360);
    }
    void toggleLike(displayPost.id);
  }

  function handleBookmarkClick(event: MouseEvent) {
    event.stopPropagation();
    ensurePostInStore();
    void toggleBookmark(displayPost.id);
  }

  function handleQuotedCardClick(event: MouseEvent<HTMLDivElement>) {
    event.stopPropagation();
    if (!liveQuotedPost) return;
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
    if (isInteractiveTarget(event.target)) return;
    const selection = window.getSelection()?.toString();
    if (selection && selection.length > 0) return;
    navigate(
      `/${encodeURIComponent(liveQuotedPost.author.handle)}/status/${encodeURIComponent(liveQuotedPost.id)}`,
    );
  }

  const overflowMenu = (
    <div ref={menuContainerRef} className="relative shrink-0">
      <button
        type="button"
        onClick={(event) => {
          event.stopPropagation();
          setRepostMenuOpen(false);
          setMenuOpen((prev) => !prev);
        }}
        aria-haspopup="menu"
        aria-expanded={menuOpen}
        aria-label="More options"
        className="flex h-[34px] w-[34px] items-center justify-center rounded-full text-[var(--text-secondary)] transition-colors hover:bg-[var(--accent-tint)] hover:text-[var(--accent)] focus-visible:outline-2 focus-visible:outline-[var(--accent)]"
      >
        <MoreHorizontalIcon size={18.75} />
      </button>

      {menuOpen && (
        <div
          role="menu"
          aria-label="Post actions"
          onClick={(event) => event.stopPropagation()}
          className="tw-popover tw-fade-in absolute right-0 top-full z-[var(--z-popover)] mt-1 min-w-[230px] overflow-hidden py-1"
        >
          <button
            type="button"
            role="menuitem"
            onClick={(event) => void handleCopyLink(event)}
            className="flex w-full items-center gap-3 px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <LinkIcon size={18} className="shrink-0 text-[var(--text-secondary)]" />
            <span>Copy link</span>
          </button>

          {isOwnPost ? (
            <>
              {canEditPost && (
                <button
                  type="button"
                  role="menuitem"
                  onClick={handleOpenEditModal}
                  className="flex w-full items-center gap-3 px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                >
                  <QuoteIcon size={18} className="shrink-0 text-[var(--text-secondary)]" />
                  <span>Edit post</span>
                </button>
              )}

              {!isBareRepost && !displayPost.in_reply_to_post_id && (
                <button
                  type="button"
                  role="menuitem"
                  disabled={pinning}
                  onClick={(event) => void handleTogglePin(event)}
                  className="flex w-full items-center gap-3 px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-60"
                >
                  <PinInlineIcon size={18} className="shrink-0 text-[var(--text-secondary)]" />
                  <span>{isPinnedByMe ? 'Unpin from profile' : 'Pin to profile'}</span>
                </button>
              )}

              <button
                type="button"
                role="menuitem"
                onClick={(event) => void handleDelete(event)}
                className="flex w-full items-center gap-3 px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)]"
              >
                <TrashIcon size={18} className="shrink-0" />
                <span>Delete</span>
              </button>
            </>
          ) : (
            <>
              <button
                type="button"
                role="menuitem"
                onClick={handleMuteToggle}
                className="flex w-full items-center gap-3 px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
              >
                <MuteIcon size={18} className="shrink-0 text-[var(--text-secondary)]" />
                <span className="truncate">
                  {liveAuthor.is_muting ? 'Unmute' : 'Mute'} @{liveAuthor.handle}
                </span>
              </button>
              <button
                type="button"
                role="menuitem"
                onClick={handleBlockToggle}
                className={`flex w-full items-center gap-3 px-4 py-3 text-left text-[15px] font-bold leading-5 transition-colors ${
                  liveAuthor.is_blocking
                    ? 'text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                    : 'text-[var(--danger)] hover:bg-[var(--danger-tint)]'
                }`}
              >
                <BlockIcon size={18} className="shrink-0" />
                <span className="truncate">
                  {liveAuthor.is_blocking ? 'Unblock' : 'Block'} @{liveAuthor.handle}
                </span>
              </button>
              {currentUser && (
                <button
                  type="button"
                  role="menuitem"
                  onClick={(event) => {
                    event.stopPropagation();
                    setMenuOpen(false);
                    openReportModal({ targetPost: displayPost });
                  }}
                  className="flex w-full items-center gap-3 px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)]"
                >
                  <AlertCircleIcon size={18} className="shrink-0" />
                  <span>Report post</span>
                </button>
              )}
            </>
          )}
        </div>
      )}
    </div>
  );

  const repostPopover = repostMenuOpen && (
    <div
      role="menu"
      aria-label="Repost options"
      onClick={(event) => event.stopPropagation()}
      className="tw-popover tw-fade-in absolute left-0 top-full z-[var(--z-popover)] mt-1 min-w-[168px] overflow-hidden py-1"
    >
      <button
        type="button"
        role="menuitem"
        onClick={handleRepostAction}
        className="flex w-full items-center gap-3 px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
      >
        <RepostIcon
          size={18}
          className={
            displayPost.reposted ? 'text-[var(--repost)]' : 'text-[var(--text-secondary)]'
          }
        />
        <span>{displayPost.reposted ? 'Undo repost' : 'Repost'}</span>
      </button>
      <button
        type="button"
        role="menuitem"
        onClick={handleQuoteAction}
        className="flex w-full items-center gap-3 px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
      >
        <QuoteIcon size={18} className="text-[var(--text-secondary)]" />
        <span>Quote</span>
      </button>
    </div>
  );

  const quotedPostSection =
    liveQuotedPost ? (
      <div
        role="link"
        tabIndex={0}
        onClick={handleQuotedCardClick}
        onKeyDown={(event) => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            event.stopPropagation();
            navigate(
              `/${encodeURIComponent(liveQuotedPost.author.handle)}/status/${encodeURIComponent(liveQuotedPost.id)}`,
            );
          }
        }}
        className="mt-3 cursor-pointer overflow-hidden rounded-[16px] border border-[var(--border-primary)] p-3 transition-colors duration-150 hover:bg-[var(--bg-post-hover)] focus-visible:outline-2 focus-visible:outline-[var(--accent)]"
      >
        <div className="flex items-center gap-1.5 min-w-0 text-[15px] leading-5">
          <Avatar user={liveQuotedPost.author} size={20} hoverOverlay={false} />
          <span className="max-w-[60%] shrink-0 truncate font-bold text-[var(--text-primary)]">
            {liveQuotedPost.author.display_name}
          </span>
          <span className="min-w-0 truncate text-[var(--text-secondary)]">
            @{liveQuotedPost.author.handle}
          </span>
          <span aria-hidden="true" className="shrink-0 text-[var(--text-secondary)]">
            ·
          </span>
          <time
            dateTime={liveQuotedPost.created_at}
            title={formatExactTime(liveQuotedPost.created_at)}
            className="shrink-0 whitespace-nowrap text-[var(--text-secondary)]"
          >
            {formatRelativeTime(liveQuotedPost.created_at)}
          </time>
        </div>

        {liveQuotedPost.body.length > 0 && (
          <div className="mt-1 whitespace-pre-wrap break-words text-[15px] leading-5 text-[var(--text-primary)]">
            <PostRichText body={liveQuotedPost.body} />
          </div>
        )}

        {liveQuotedPost.media && liveQuotedPost.media.length > 0 && (
          <MediaGrid
            media={liveQuotedPost.media}
            compact
            onOpen={(idx) => openLightbox(liveQuotedPost.media, idx)}
          />
        )}
      </div>
    ) : displayPost.quote_of_id ? (
      <div
        onClick={(event) => event.stopPropagation()}
        className="mt-3 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-4 py-3 text-[15px] leading-5 text-[var(--text-secondary)]"
      >
        This post is unavailable.
      </div>
    ) : null;

  const renderPoll = (poll: Poll) => {
    const hasVoted = poll.viewer_vote !== undefined && poll.viewer_vote !== null;
    const showResults = poll.expired || hasVoted;
    const maxVotes = poll.options.reduce((max, o) => Math.max(max, o.vote_count), 0);

    return (
      <div
        onClick={(event) => event.stopPropagation()}
        className="mt-3 flex flex-col gap-2"
        aria-label="Poll"
      >
        {poll.options.map((option) => {
          const computedPercent =
            typeof option.percent === 'number'
              ? Math.round(option.percent)
              : poll.total_votes > 0
                ? Math.round((option.vote_count / poll.total_votes) * 100)
                : 0;
          const isViewerChoice = hasVoted && poll.viewer_vote === option.position;
          const isLeader = showResults && maxVotes > 0 && option.vote_count === maxVotes;

          if (!showResults) {
            const isVotingThis = votingPollPos === option.position;
            return (
              <button
                key={option.position}
                type="button"
                disabled={votingPollPos !== null}
                onClick={(event) => void handleVotePoll(event, option.position)}
                className="flex min-h-[38px] w-full items-center justify-center rounded-full border border-[var(--accent)] bg-transparent px-4 py-1.5 text-[14px] font-bold leading-5 text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)] disabled:opacity-60"
              >
                <span className="truncate">
                  {isVotingThis ? 'Voting…' : option.label}
                </span>
              </button>
            );
          }

          return (
            <div
              key={option.position}
              className="relative flex min-h-[36px] w-full items-center justify-between gap-2 overflow-hidden rounded-[8px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3 py-1.5 text-[14px] leading-5"
            >
              <div
                aria-hidden="true"
                style={{ width: `${Math.max(computedPercent, computedPercent > 0 ? 3 : 0)}%` }}
                className={`pointer-events-none absolute inset-y-0 left-0 rounded-[8px] transition-all duration-300 ${
                  isViewerChoice || isLeader
                    ? 'bg-[var(--accent-tint)]'
                    : 'bg-[var(--bg-tertiary)]'
                }`}
              />
              <span
                className={`relative z-[1] flex min-w-0 items-center gap-1.5 truncate text-[var(--text-primary)] ${
                  isViewerChoice || isLeader ? 'font-bold' : 'font-normal'
                }`}
              >
                <span className="truncate">{option.label}</span>
                {isViewerChoice && (
                  <PollCheckIcon
                    size={15}
                    className="shrink-0 text-[var(--accent)]"
                  />
                )}
              </span>
              <span
                className={`tw-nums relative z-[1] shrink-0 text-[14px] text-[var(--text-primary)] ${
                  isViewerChoice || isLeader ? 'font-bold' : 'font-normal'
                }`}
              >
                {computedPercent}%
              </span>
            </div>
          );
        })}

        <div className="tw-nums flex items-center gap-1.5 pt-0.5 text-[13px] leading-4 text-[var(--text-secondary)]">
          <span>
            {formatFullCount(poll.total_votes)} {pluralize(poll.total_votes, 'vote', 'votes')}
          </span>
          <span aria-hidden="true">·</span>
          <span>{formatPollRemaining(poll.expires_at, poll.expired)}</span>
        </div>
      </div>
    );
  };

  const pollSection = displayPost.poll ? renderPoll(displayPost.poll) : null;

  const editDraftCount = countGraphemes(editDraftBody);
  const editOverLimit = editDraftCount > maxPostChars;

  const editModal =
    editModalOpen && typeof document !== 'undefined'
      ? createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-label="Edit post"
            onClick={() => setEditModalOpen(false)}
            className="tw-fade-in fixed inset-0 z-[110] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="flex w-full max-w-[540px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)]"
            >
              <div className="flex h-[53px] items-center justify-between border-b border-[var(--border-primary)] px-4">
                <div className="flex items-center gap-4">
                  <button
                    type="button"
                    onClick={() => setEditModalOpen(false)}
                    aria-label="Close edit post"
                    className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <CloseIcon size={20} />
                  </button>
                  <h2 className="m-0 text-[18px] font-bold leading-6 text-[var(--text-primary)]">
                    Edit post
                  </h2>
                </div>

                <button
                  type="button"
                  disabled={savingEdit || editOverLimit || editDraftBody.trim().length === 0}
                  onClick={() => void handleSaveEdit()}
                  className="inline-flex h-8 items-center justify-center rounded-full border-0 bg-[var(--accent)] px-4 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:cursor-not-allowed disabled:opacity-50"
                >
                  {savingEdit ? 'Saving…' : 'Save'}
                </button>
              </div>

              <div className="p-4">
                {editError && (
                  <div
                    role="alert"
                    className="mb-3 flex items-center gap-2 rounded-[10px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3 py-2 text-[14px] text-[var(--danger)]"
                  >
                    <AlertCircleIcon size={16} className="shrink-0" />
                    <span>{editError}</span>
                  </div>
                )}

                <textarea
                  value={editDraftBody}
                  onChange={(event) => {
                    setEditDraftBody(event.target.value);
                    if (editError) setEditError(null);
                  }}
                  onKeyDown={(event) => {
                    if (
                      (event.metaKey || event.ctrlKey) &&
                      event.key === 'Enter' &&
                      !editOverLimit &&
                      editDraftBody.trim().length > 0
                    ) {
                      event.preventDefault();
                      void handleSaveEdit();
                    }
                  }}
                  rows={5}
                  autoFocus
                  aria-label="Post text"
                  className={`w-full resize-none rounded-[10px] border bg-[var(--bg-primary)] p-3 text-[16px] leading-6 text-[var(--text-primary)] placeholder:text-[var(--text-secondary)] focus:outline-none ${
                    editOverLimit
                      ? 'border-[var(--danger)]'
                      : 'border-[var(--border-subtle)] focus:border-[var(--accent)]'
                  }`}
                />

                <div className="mt-2 flex items-center justify-between text-[13px] text-[var(--text-secondary)]">
                  <span>Previous versions are saved in edit history.</span>
                  <span
                    className={`tw-nums ${
                      editOverLimit ? 'font-bold text-[var(--danger)]' : ''
                    }`}
                  >
                    {editDraftCount} / {maxPostChars}
                  </span>
                </div>
              </div>
            </div>
          </div>,
          document.body,
        )
      : null;

  const historyModal =
    historyModalOpen && typeof document !== 'undefined'
      ? createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-label="Edit history"
            onClick={() => setHistoryModalOpen(false)}
            className="tw-fade-in fixed inset-0 z-[110] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="flex max-h-[82dvh] w-full max-w-[540px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)]"
            >
              <div className="flex h-[53px] shrink-0 items-center gap-4 border-b border-[var(--border-primary)] px-4">
                <button
                  type="button"
                  onClick={() => setHistoryModalOpen(false)}
                  aria-label="Close edit history"
                  className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                >
                  <CloseIcon size={20} />
                </button>
                <h2 className="m-0 text-[18px] font-bold leading-6 text-[var(--text-primary)]">
                  Edit history
                </h2>
              </div>

              <div className="overflow-y-auto p-4">
                {/* Latest version */}
                <div className="rounded-[12px] border border-[var(--accent)] bg-[var(--bg-secondary)] p-3.5">
                  <div className="mb-1.5 flex items-center justify-between gap-2 text-[12px] text-[var(--text-secondary)]">
                    <span className="font-bold uppercase tracking-wider text-[var(--accent)]">
                      Latest version
                    </span>
                    <span className="inline-flex items-center gap-1">
                      <ClockIcon size={13} />
                      <span>
                        {formatExactTime(displayPost.edited_at ?? displayPost.created_at)}
                      </span>
                    </span>
                  </div>
                  <div className="whitespace-pre-wrap break-words text-[15px] leading-5 text-[var(--text-primary)]">
                    <PostRichText body={displayPost.body} />
                  </div>
                </div>

                {/* Previous versions */}
                <div className="mt-4">
                  <div className="mb-2 text-[12px] font-bold uppercase tracking-wider text-[var(--text-secondary)]">
                    Previous versions
                  </div>

                  {loadingHistory ? (
                    <div className="flex items-center justify-center py-8">
                      <span
                        aria-label="Loading edit history"
                        className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                      />
                    </div>
                  ) : historyError ? (
                    <div
                      role="alert"
                      className="rounded-[10px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3 py-2.5 text-[14px] text-[var(--danger)]"
                    >
                      {historyError}
                    </div>
                  ) : editHistory.length === 0 ? (
                    <p className="m-0 py-4 text-[14px] text-[var(--text-secondary)]">
                      No earlier revisions recorded.
                    </p>
                  ) : (
                    <div className="flex flex-col gap-2.5">
                      {editHistory.map((rev, idx) => (
                        <div
                          key={rev.id}
                          className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-primary)] p-3.5"
                        >
                          <div className="mb-1 flex items-center justify-between gap-2 text-[12px] text-[var(--text-secondary)]">
                            <span className="font-semibold">
                              Version {editHistory.length - idx}
                            </span>
                            <time dateTime={rev.edited_at}>
                              {formatExactTime(rev.edited_at)}
                            </time>
                          </div>
                          <div className="whitespace-pre-wrap break-words text-[15px] leading-5 text-[var(--text-primary)]">
                            {rev.previous_body}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </div>
            </div>
          </div>,
          document.body,
        )
      : null;

  /* ============================================================================
   * Focal Thread Detail Variant
   * ============================================================================ */
  if (isFocal) {
    return (
      <>
        <article
          ref={viewTrackerRef}
          data-post-id={displayPost.id}
          className={`px-4 ${hasThreadLineAbove ? 'pt-0' : 'pt-3'} ${className}`}
        >
          {hasThreadLineAbove && (
            <div className="flex gap-3">
              <div className="flex w-[40px] shrink-0 justify-center">
                <div
                  aria-hidden="true"
                  className="mb-1 h-2 w-[2px] rounded-full bg-[var(--thread-line)]"
                />
              </div>
              <div className="flex-1" />
            </div>
          )}

          {isPinnedPost && !isBareRepost && (
            <div className="mb-2 flex items-center gap-2.5 pl-[26px] text-[13px] font-bold leading-4 text-[var(--text-secondary)]">
              <PinInlineIcon size={14} className="shrink-0" />
              <span>Pinned</span>
            </div>
          )}

          {isBareRepost && liveReposter && (
            <div className="mb-2 flex items-center gap-2.5 pl-[26px] text-[13px] font-bold leading-4 text-[var(--text-secondary)]">
              <RepostIcon size={14} className="shrink-0" />
              <Link
                to={`/${encodeURIComponent(liveReposter.handle)}`}
                className="truncate hover:underline"
              >
                Reposted by {liveReposter.display_name}
              </Link>
            </div>
          )}

          {/* Stacked Author Header */}
          <div className="flex items-start justify-between gap-3">
            <div className="flex min-w-0 items-center gap-3">
              <Link
                to={authorProfilePath}
                aria-label={`${liveAuthor.display_name} (@${liveAuthor.handle})`}
                className="shrink-0 rounded-full focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent)]"
              >
                <Avatar user={liveAuthor} size={40} />
              </Link>
              <div className="min-w-0">
                <Link
                  to={authorProfilePath}
                  className="block truncate text-[15px] font-bold leading-5 text-[var(--text-primary)] hover:underline"
                >
                  {liveAuthor.display_name}
                </Link>
                <Link
                  to={authorProfilePath}
                  className="block truncate text-[15px] font-normal leading-5 text-[var(--text-secondary)]"
                >
                  @{liveAuthor.handle}
                </Link>
              </div>
            </div>

            <div className="-mr-2">{overflowMenu}</div>
          </div>

          {/* Optional Reply-To Line */}
          {displayPost.in_reply_to_handle && (
            <div className="mt-3 text-[15px] leading-5 text-[var(--text-secondary)]">
              Replying to{' '}
              <Link
                to={`/${encodeURIComponent(displayPost.in_reply_to_handle)}`}
                className="text-[var(--accent)] hover:underline"
              >
                @{displayPost.in_reply_to_handle}
              </Link>
            </div>
          )}

          {/* Larger 17px/24px Focal Body */}
          {displayPost.body.length > 0 && (
            <div className="tw-detail-body mt-3">
              <PostRichText body={displayPost.body} />
            </div>
          )}

          {/* Native Poll */}
          {pollSection}

          {/* Media Attachments */}
          {displayPost.media && displayPost.media.length > 0 && (
            <MediaGrid
              media={displayPost.media}
              onOpen={(idx) => openLightbox(displayPost.media, idx)}
            />
          )}

          {/* Quoted Post */}
          {quotedPostSection}

          {/* Full Exact Timestamp, Edited Link & Plain View Count */}
          <div className="flex flex-wrap items-center gap-1.5 border-b border-[var(--border-primary)] py-4 text-[15px] leading-5 text-[var(--text-secondary)]">
            <time dateTime={displayPost.created_at} className="tw-nums">
              {exactTime}
            </time>
            {wasEdited && (
              <>
                <span aria-hidden="true">·</span>
                <button
                  type="button"
                  onClick={(event) => void handleOpenHistoryModal(event)}
                  className="border-0 bg-transparent p-0 text-[15px] font-medium text-[var(--accent)] hover:underline"
                >
                  Edited
                </button>
              </>
            )}
            {showViewCounters && (
              <>
                <span aria-hidden="true">·</span>
                <span
                  role="status"
                  title="Plain counter · Not used for ranking"
                  aria-label={`${formatFullCount(displayPost.view_count)} ${pluralize(displayPost.view_count, 'view', 'views')}. Plain counter, not used for ranking`}
                  className="inline-flex cursor-default select-none items-center gap-1"
                >
                  <strong className="tw-nums font-bold text-[var(--text-primary)]">
                    {formatFullCount(displayPost.view_count)}
                  </strong>
                  <span>{pluralize(displayPost.view_count, 'View', 'Views')}</span>
                </span>
              </>
            )}
          </div>

          {/* Plain Horizontal Counter Strip (Zero Analytics Links) */}
          <div className="flex flex-wrap items-center gap-x-5 gap-y-2 border-b border-[var(--border-primary)] py-3.5 text-[14px] leading-[18px] text-[var(--text-secondary)]">
            <span className="inline-flex items-center gap-1">
              <strong className="tw-nums font-bold text-[var(--text-primary)]">
                {formatFullCount(displayPost.repost_count)}
              </strong>
              <span>{pluralize(displayPost.repost_count, 'Repost', 'Reposts')}</span>
            </span>
            <span className="inline-flex items-center gap-1">
              <strong className="tw-nums font-bold text-[var(--text-primary)]">
                {formatFullCount(displayPost.quote_count)}
              </strong>
              <span>{pluralize(displayPost.quote_count, 'Quote', 'Quotes')}</span>
            </span>
            <span className="inline-flex items-center gap-1">
              <strong className="tw-nums font-bold text-[var(--text-primary)]">
                {formatFullCount(displayPost.like_count)}
              </strong>
              <span>{pluralize(displayPost.like_count, 'Like', 'Likes')}</span>
            </span>
            <span className="inline-flex items-center gap-1">
              <strong className="tw-nums font-bold text-[var(--text-primary)]">
                {formatFullCount(displayPost.bookmark_count)}
              </strong>
              <span>{pluralize(displayPost.bookmark_count, 'Bookmark', 'Bookmarks')}</span>
            </span>
            {showViewCounters && (
              <span
                role="status"
                title="Plain counter · Not used for ranking"
                className="inline-flex cursor-default select-none items-center gap-1"
              >
                <strong className="tw-nums font-bold text-[var(--text-primary)]">
                  {formatFullCount(displayPost.view_count)}
                </strong>
                <span>{pluralize(displayPost.view_count, 'View', 'Views')}</span>
              </span>
            )}
          </div>

          {/* Full-Width Icon Action Bar */}
          <div className="flex h-12 items-center justify-around border-b border-[var(--border-primary)] text-[var(--text-secondary)]">
            <button
              type="button"
              onClick={handleReplyClick}
              aria-label="Reply"
              title="Reply"
              className="flex h-10 w-10 items-center justify-center rounded-full transition-colors hover:bg-[var(--accent-tint)] hover:text-[var(--accent)]"
            >
              <ReplyIcon size={22} />
            </button>

            <div ref={repostContainerRef} className="relative">
              <button
                type="button"
                onClick={(event) => {
                  event.stopPropagation();
                  setMenuOpen(false);
                  setRepostMenuOpen((prev) => !prev);
                }}
                aria-haspopup="menu"
                aria-expanded={repostMenuOpen}
                aria-label={displayPost.reposted ? 'Reposted. Repost or quote' : 'Repost or quote'}
                title="Repost"
                className={`flex h-10 w-10 items-center justify-center rounded-full transition-colors hover:bg-[var(--repost-tint)] hover:text-[var(--repost)] ${
                  displayPost.reposted ? 'text-[var(--repost)]' : ''
                }`}
              >
                <RepostIcon size={22} />
              </button>
              {repostPopover}
            </div>

            <button
              type="button"
              onClick={handleLikeClick}
              aria-pressed={displayPost.liked}
              aria-label={displayPost.liked ? 'Unlike' : 'Like'}
              title={displayPost.liked ? 'Unlike' : 'Like'}
              className={`relative flex h-10 w-10 items-center justify-center rounded-full transition-colors hover:bg-[var(--like-tint)] hover:text-[var(--like)] ${
                displayPost.liked ? 'text-[var(--like)]' : ''
              }`}
            >
              {likeAnimating && <span className="tw-heart-burst-ring" aria-hidden="true" />}
              <span className={likeAnimating ? 'tw-animate-heart inline-flex' : 'inline-flex'}>
                <LikeIcon size={22} active={displayPost.liked} />
              </span>
            </button>

            <button
              type="button"
              onClick={handleBookmarkClick}
              aria-pressed={displayPost.bookmarked}
              aria-label={displayPost.bookmarked ? 'Remove bookmark' : 'Bookmark'}
              title={displayPost.bookmarked ? 'Remove bookmark' : 'Bookmark'}
              className={`flex h-10 w-10 items-center justify-center rounded-full transition-colors hover:bg-[var(--bookmark-tint)] hover:text-[var(--bookmark)] ${
                displayPost.bookmarked ? 'text-[var(--bookmark)]' : ''
              }`}
            >
              <BookmarkIcon size={22} active={displayPost.bookmarked} />
            </button>

            <button
              type="button"
              onClick={(event) => void handleCopyLink(event)}
              aria-label="Share post link"
              title="Copy link"
              className="flex h-10 w-10 items-center justify-center rounded-full transition-colors hover:bg-[var(--accent-tint)] hover:text-[var(--accent)]"
            >
              <ShareIcon size={22} />
            </button>
          </div>
        </article>
        {editModal}
        {historyModal}
      </>
    );
  }

  /* ============================================================================
   * Feed & Ancestor Variant
   * ============================================================================ */
  const replyCountText = formatCount(displayPost.reply_count);
  const repostCountText = formatCount(displayPost.repost_count);
  const likeCountText = formatCount(displayPost.like_count);
  const viewCountText = formatCount(displayPost.view_count);
  const bookmarkCountText = formatCount(displayPost.bookmark_count);

  const showBottomBorder = !hasThreadLineBelow;

  return (
    <>
      <article
        ref={viewTrackerRef}
        data-post-id={displayPost.id}
        onClick={handleCardClick}
        className={`cursor-pointer px-4 transition-colors duration-150 hover:bg-[var(--bg-post-hover)] ${
          showBottomBorder ? 'border-b border-[var(--border-primary)]' : ''
        } ${hasThreadLineAbove && !isBareRepost ? 'pt-0' : 'pt-3'} ${
          hasThreadLineBelow ? 'pb-0' : 'pb-3'
        } ${isFocused ? 'tw-post-selected' : ''} ${className}`}
      >
        {/* Pinned Header */}
        {isPinnedPost && !isBareRepost && (
          <div className="mb-1 flex items-center gap-2.5 pl-[26px] text-[13px] font-bold leading-4 text-[var(--text-secondary)]">
            <PinInlineIcon size={14} className="shrink-0" />
            <span>Pinned</span>
          </div>
        )}

        {/* Bare Repost Header */}
        {isBareRepost && liveReposter && (
          <div className="mb-1 flex items-center gap-2.5 pl-[26px] text-[13px] font-bold leading-4 text-[var(--text-secondary)]">
            <RepostIcon size={14} className="shrink-0" />
            <Link
              to={`/${encodeURIComponent(liveReposter.handle)}`}
              onClick={(event) => event.stopPropagation()}
              className="truncate hover:underline"
            >
              Reposted by {liveReposter.display_name}
            </Link>
          </div>
        )}

        <div className="flex gap-3">
          {/* Left Avatar + Thread Connector Column (40px fixed) */}
          <div className="flex w-[40px] shrink-0 flex-col items-center">
            {hasThreadLineAbove && !isBareRepost && (
              <div
                aria-hidden="true"
                className="mb-1 h-2 w-[2px] rounded-full bg-[var(--thread-line)]"
              />
            )}

            <Link
              to={authorProfilePath}
              onClick={(event) => event.stopPropagation()}
              aria-label={`${liveAuthor.display_name} (@${liveAuthor.handle})`}
              className="shrink-0 rounded-full focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--accent)]"
            >
              <Avatar user={liveAuthor} size={40} />
            </Link>

            {hasThreadLineBelow && (
              <div
                aria-hidden="true"
                className="mt-1 min-h-[16px] w-[2px] flex-1 bg-[var(--thread-line)]"
              />
            )}
          </div>

          {/* Right Content Column */}
          <div
            className={`min-w-0 flex-1 ${
              hasThreadLineAbove && !isBareRepost ? 'pt-3' : ''
            } ${hasThreadLineBelow ? 'pb-3' : ''}`}
          >
            {/* Author Header Row */}
            <div className="flex items-start justify-between gap-2">
              <div className="flex min-w-0 flex-1 items-center gap-x-1 text-[15px] leading-5">
                <Link
                  to={authorProfilePath}
                  onClick={(event) => event.stopPropagation()}
                  className="max-w-[55%] shrink-0 truncate font-bold text-[var(--text-primary)] hover:underline"
                >
                  {liveAuthor.display_name}
                </Link>
                <Link
                  to={authorProfilePath}
                  onClick={(event) => event.stopPropagation()}
                  className="min-w-0 truncate font-normal text-[var(--text-secondary)]"
                >
                  @{liveAuthor.handle}
                </Link>
                <span aria-hidden="true" className="shrink-0 text-[var(--text-secondary)]">
                  ·
                </span>
                <Link
                  to={permalinkPath}
                  onClick={(event) => event.stopPropagation()}
                  title={exactTime}
                  aria-label={exactTime}
                  className="shrink-0 whitespace-nowrap text-[var(--text-secondary)] hover:underline"
                >
                  <time dateTime={displayPost.created_at}>{relativeTime}</time>
                </Link>
                {wasEdited && (
                  <>
                    <span aria-hidden="true" className="shrink-0 text-[var(--text-secondary)]">
                      ·
                    </span>
                    <button
                      type="button"
                      onClick={(event) => void handleOpenHistoryModal(event)}
                      title="View edit history"
                      className="shrink-0 whitespace-nowrap border-0 bg-transparent p-0 text-[13px] font-medium text-[var(--text-secondary)] hover:text-[var(--accent)] hover:underline"
                    >
                      Edited
                    </button>
                  </>
                )}
              </div>

              <div className="-mr-2 -mt-1.5 shrink-0">{overflowMenu}</div>
            </div>

            {/* Reply-To Indicator */}
            {displayPost.in_reply_to_handle && (
              <div className="mt-0.5 text-[15px] leading-5 text-[var(--text-secondary)]">
                Replying to{' '}
                <Link
                  to={`/${encodeURIComponent(displayPost.in_reply_to_handle)}`}
                  onClick={(event) => event.stopPropagation()}
                  className="text-[var(--accent)] hover:underline"
                >
                  @{displayPost.in_reply_to_handle}
                </Link>
              </div>
            )}

            {/* Post Body */}
            {displayPost.body.length > 0 && (
              <div className="tw-post-body mt-0.5">
                <PostRichText body={displayPost.body} />
              </div>
            )}

            {/* Native Poll */}
            {pollSection}

            {/* Media Grid */}
            {displayPost.media && displayPost.media.length > 0 && (
              <MediaGrid
                media={displayPost.media}
                onOpen={(idx) => openLightbox(displayPost.media, idx)}
              />
            )}

            {/* Embedded Quoted Post */}
            {quotedPostSection}

            {/* Feed Action Bar */}
            <div className="-ml-2 mt-2 flex items-center justify-between text-[var(--text-secondary)]">
              {/* Reply */}
              <button
                type="button"
                onClick={handleReplyClick}
                aria-label={
                  displayPost.reply_count > 0
                    ? `Reply (${formatFullCount(displayPost.reply_count)})`
                    : 'Reply'
                }
                title="Reply"
                className="group inline-flex items-center transition-colors hover:text-[var(--accent)]"
              >
                <span className="flex h-[34px] w-[34px] items-center justify-center rounded-full transition-colors group-hover:bg-[var(--accent-tint)]">
                  <ReplyIcon size={18.75} />
                </span>
                {replyCountText && (
                  <span className="tw-nums pr-1 text-[13px] leading-4">{replyCountText}</span>
                )}
              </button>

              {/* Repost / Quote */}
              <div ref={repostContainerRef} className="relative">
                <button
                  type="button"
                  onClick={(event) => {
                    event.stopPropagation();
                    setMenuOpen(false);
                    setRepostMenuOpen((prev) => !prev);
                  }}
                  aria-haspopup="menu"
                  aria-expanded={repostMenuOpen}
                  aria-label={
                    displayPost.reposted
                      ? `Reposted (${formatFullCount(displayPost.repost_count)})`
                      : displayPost.repost_count > 0
                        ? `Repost (${formatFullCount(displayPost.repost_count)})`
                        : 'Repost'
                  }
                  title="Repost"
                  className={`group inline-flex items-center transition-colors hover:text-[var(--repost)] ${
                    displayPost.reposted ? 'text-[var(--repost)]' : ''
                  }`}
                >
                  <span className="flex h-[34px] w-[34px] items-center justify-center rounded-full transition-colors group-hover:bg-[var(--repost-tint)]">
                    <RepostIcon size={18.75} />
                  </span>
                  {repostCountText && (
                    <span className="tw-nums pr-1 text-[13px] leading-4">{repostCountText}</span>
                  )}
                </button>
                {repostPopover}
              </div>

              {/* Like */}
              <button
                type="button"
                onClick={handleLikeClick}
                aria-pressed={displayPost.liked}
                aria-label={
                  displayPost.liked
                    ? `Unlike (${formatFullCount(displayPost.like_count)})`
                    : displayPost.like_count > 0
                      ? `Like (${formatFullCount(displayPost.like_count)})`
                      : 'Like'
                }
                title={displayPost.liked ? 'Unlike' : 'Like'}
                className={`group inline-flex items-center transition-colors hover:text-[var(--like)] ${
                  displayPost.liked ? 'text-[var(--like)]' : ''
                }`}
              >
                <span className="relative flex h-[34px] w-[34px] items-center justify-center rounded-full transition-colors group-hover:bg-[var(--like-tint)]">
                  {likeAnimating && <span className="tw-heart-burst-ring" aria-hidden="true" />}
                  <span className={likeAnimating ? 'tw-animate-heart inline-flex' : 'inline-flex'}>
                    <LikeIcon size={18.75} active={displayPost.liked} />
                  </span>
                </span>
                {likeCountText && (
                  <span className="tw-nums pr-1 text-[13px] leading-4">{likeCountText}</span>
                )}
              </button>

              {/* Plain Read-Only View Counter (Strictly non-interactive, zero analytics modal) */}
              {showViewCounters && (
                <span
                  role="status"
                  title="Plain counter · Not used for ranking"
                  aria-label={`${formatFullCount(displayPost.view_count)} ${pluralize(displayPost.view_count, 'view', 'views')}. Plain counter, not used for ranking`}
                  onClick={(event) => event.stopPropagation()}
                  className="inline-flex cursor-default select-none items-center text-[var(--text-secondary)]"
                >
                  <span className="flex h-[34px] w-[34px] items-center justify-center">
                    <ViewsIcon size={18.75} />
                  </span>
                  {viewCountText && (
                    <span className="tw-nums pr-1 text-[13px] leading-4">{viewCountText}</span>
                  )}
                </span>
              )}

              {/* Right Cluster: Bookmark + Share */}
              <div className="flex items-center gap-0.5">
                <button
                  type="button"
                  onClick={handleBookmarkClick}
                  aria-pressed={displayPost.bookmarked}
                  aria-label={displayPost.bookmarked ? 'Remove bookmark' : 'Bookmark'}
                  title={displayPost.bookmarked ? 'Remove bookmark' : 'Bookmark'}
                  className={`group inline-flex items-center transition-colors hover:text-[var(--bookmark)] ${
                    displayPost.bookmarked ? 'text-[var(--bookmark)]' : ''
                  }`}
                >
                  <span className="flex h-[34px] w-[34px] items-center justify-center rounded-full transition-colors group-hover:bg-[var(--bookmark-tint)]">
                    <BookmarkIcon size={18.75} active={displayPost.bookmarked} />
                  </span>
                  {bookmarkCountText && (
                    <span className="tw-nums pr-1 text-[13px] leading-4">
                      {bookmarkCountText}
                    </span>
                  )}
                </button>

                <button
                  type="button"
                  onClick={(event) => void handleCopyLink(event)}
                  aria-label="Share post link"
                  title="Copy link"
                  className="flex h-[34px] w-[34px] items-center justify-center rounded-full transition-colors hover:bg-[var(--accent-tint)] hover:text-[var(--accent)]"
                >
                  <ShareIcon size={18.75} />
                </button>
              </div>
            </div>
          </div>
        </div>
      </article>
      {editModal}
      {historyModal}
    </>
  );
}
