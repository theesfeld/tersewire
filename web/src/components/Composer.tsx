import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ChangeEvent,
  type ClipboardEvent,
  type DragEvent,
  type FormEvent,
  type KeyboardEvent as ReactKeyboardEvent,
} from 'react';
import { createPortal } from 'react-dom';
import { Link } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import {
  countGraphemes,
  formatExactTime,
  formatRelativeTime,
  sliceByGraphemes,
} from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { Media, Post } from '../types/api';
import { Avatar } from './Avatar';
import { CharacterRing } from './CharacterRing';
import { EmojiPicker } from './EmojiPicker';
import { AlertCircleIcon, CloseIcon, EmojiIcon, ImageIcon } from './Icons';
import { MediaGrid } from './MediaGrid';
import { PostRichText } from './RichText';

export type ComposerMode = 'inline' | 'modal' | 'reply';

export interface ComposerProps {
  mode?: ComposerMode;
  replyTo?: Post | null;
  quoteOf?: Post | null;
  placeholder?: string;
  autoFocus?: boolean;
  onPosted?: (post: Post) => void;
  className?: string;
}

interface AttachmentDraft {
  localId: string;
  file: File;
  previewUrl: string;
  media: Media | null;
  altText: string;
  uploading: boolean;
}

const ACCEPTED_MIME_TYPES = new Set([
  'image/jpeg',
  'image/png',
  'image/gif',
  'image/webp',
]);
const ACCEPTED_FILE_EXTENSIONS = /\.(jpe?g|png|gif|webp)$/i;
const MAX_ALT_TEXT_CHARS = 1000;
const MAX_TEXTAREA_HEIGHT = 360;

let draftCounter = 0;

function isSupportedImageFile(file: File): boolean {
  if (file.type && ACCEPTED_MIME_TYPES.has(file.type.toLowerCase())) {
    return true;
  }
  return ACCEPTED_FILE_EXTENSIONS.test(file.name);
}

/**
 * X-exact Post / Reply / Quote Composer.
 * - Reads max_post_chars (default 256) and max_media_per_post (default 4) from server config.
 * - Unicode grapheme counting via Intl.Segmenter + live overflow highlight mirror backdrop.
 * - Local media upload via picker, drag-and-drop, and clipboard paste with ALT text editor.
 * - Local EmojiPicker inserting at active caret position.
 * - Cmd/Ctrl + Enter submits; unauthenticated interaction opens login modal.
 */
export function Composer({
  mode = 'inline',
  replyTo = null,
  quoteOf = null,
  placeholder,
  autoFocus = false,
  onPosted,
  className = '',
}: ComposerProps) {
  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const setCurrentUser = useAppStore((s) => s.setCurrentUser);
  const addToast = useAppStore((s) => s.addToast);

  const maxChars = config.max_post_chars > 0 ? config.max_post_chars : 256;
  const maxMedia = config.max_media_per_post > 0 ? config.max_media_per_post : 4;

  const [body, setBody] = useState('');
  const [attachments, setAttachments] = useState<AttachmentDraft[]>([]);
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);
  const [isDragging, setIsDragging] = useState(false);

  const [emojiOpen, setEmojiOpen] = useState(false);
  const [emojiPlacement, setEmojiPlacement] = useState<'bottom' | 'top'>('bottom');

  // ALT text mini-modal state
  const [editingAltId, setEditingAltId] = useState<string | null>(null);
  const [altDraftText, setAltDraftText] = useState('');

  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const mirrorRef = useRef<HTMLDivElement>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const emojiButtonRef = useRef<HTMLButtonElement>(null);
  const dragDepthRef = useRef(0);
  const selectionRef = useRef<{ start: number; end: number }>({ start: 0, end: 0 });
  const activeDraftIdsRef = useRef<Set<string>>(new Set());
  const objectUrlsRef = useRef<Set<string>>(new Set());

  const isReply = mode === 'reply' || Boolean(replyTo);
  const isModal = mode === 'modal';
  const minTextareaHeight = isModal ? 120 : 52;

  const resolvedPlaceholder =
    placeholder ??
    (isReply ? 'Post your reply' : quoteOf ? 'Add a comment' : 'What is happening?!');

  const charCount = useMemo(() => countGraphemes(body), [body]);
  const { within, overflow } = useMemo(
    () => sliceByGraphemes(body, maxChars),
    [body, maxChars],
  );
  const isOverLimit = charCount > maxChars;
  const isUploading = attachments.some((item) => item.uploading);
  const readyMediaIds = useMemo(
    () =>
      attachments
        .map((item) => item.media?.id)
        .filter((id): id is string => Boolean(id)),
    [attachments],
  );

  const hasContent =
    body.trim().length > 0 || readyMediaIds.length > 0 || Boolean(quoteOf);
  const canSubmit = hasContent && !isOverLimit && !isUploading && !submitting;

  // Track active draft IDs for safe async upload reconciliation
  useEffect(() => {
    activeDraftIdsRef.current = new Set(attachments.map((a) => a.localId));
  }, [attachments]);

  // Revoke any remaining blob URLs on unmount
  useEffect(() => {
    const urls = objectUrlsRef.current;
    return () => {
      for (const url of urls) {
        URL.revokeObjectURL(url);
      }
      urls.clear();
    };
  }, []);

  // Optional autoFocus
  useEffect(() => {
    if (autoFocus && currentUser) {
      textareaRef.current?.focus();
    }
  }, [autoFocus, currentUser]);

  // Auto-resize textarea and keep overflow mirror scroll aligned
  useLayoutEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = 'auto';
    const nextHeight = Math.min(Math.max(el.scrollHeight, minTextareaHeight), MAX_TEXTAREA_HEIGHT);
    el.style.height = `${nextHeight}px`;
    if (mirrorRef.current) {
      mirrorRef.current.scrollTop = el.scrollTop;
    }
  }, [body, minTextareaHeight]);

  // Escape handler for ALT text mini-modal
  useEffect(() => {
    if (!editingAltId) return;

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        setEditingAltId(null);
      }
    }

    document.addEventListener('keydown', handleKeyDown, true);
    return () => {
      document.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [editingAltId]);

  const requireAuth = useCallback((): boolean => {
    if (!currentUser) {
      openAuthModal('login');
      return false;
    }
    return true;
  }, [currentUser, openAuthModal]);

  const handleFilesSelected = useCallback(
    async (incomingFiles: File[]) => {
      if (!requireAuth()) return;
      if (incomingFiles.length === 0) return;

      const validFiles: File[] = [];
      let hadInvalid = false;

      for (const file of incomingFiles) {
        if (isSupportedImageFile(file)) {
          validFiles.push(file);
        } else {
          hadInvalid = true;
        }
      }

      if (hadInvalid) {
        addToast('Only JPEG, PNG, GIF, and WebP images are supported', 'error');
      }

      if (validFiles.length === 0) return;

      const remainingSlots = maxMedia - attachments.length;
      if (remainingSlots <= 0) {
        addToast(`You can attach up to ${maxMedia} images per post`, 'error');
        return;
      }

      if (validFiles.length > remainingSlots) {
        addToast(`Only the first ${remainingSlots} image${remainingSlots === 1 ? '' : 's'} can be added (max ${maxMedia})`, 'error');
      }

      const filesToUpload = validFiles.slice(0, remainingSlots);
      const newDrafts: AttachmentDraft[] = filesToUpload.map((file) => {
        draftCounter += 1;
        const previewUrl = URL.createObjectURL(file);
        objectUrlsRef.current.add(previewUrl);
        return {
          localId: `draft-${Date.now()}-${draftCounter}`,
          file,
          previewUrl,
          media: null,
          altText: '',
          uploading: true,
        };
      });

      setSubmitError(null);
      setAttachments((prev) => [...prev, ...newDrafts]);

      await Promise.all(
        newDrafts.map(async (draft) => {
          try {
            const { media } = await api.uploadMedia(draft.file);
            if (!activeDraftIdsRef.current.has(draft.localId)) {
              return;
            }
            setAttachments((prev) =>
              prev.map((item) =>
                item.localId === draft.localId
                  ? { ...item, media, uploading: false }
                  : item,
              ),
            );
          } catch (err) {
            URL.revokeObjectURL(draft.previewUrl);
            objectUrlsRef.current.delete(draft.previewUrl);
            setAttachments((prev) =>
              prev.filter((item) => item.localId !== draft.localId),
            );
            if (isAPIError(err) && err.status === 401) {
              openAuthModal('login');
            } else {
              const message =
                isAPIError(err) && err.message
                  ? err.message
                  : 'Image upload failed';
              addToast(message, 'error');
            }
          }
        }),
      );
    },
    [addToast, attachments.length, maxMedia, openAuthModal, requireAuth],
  );

  function handleRemoveAttachment(localId: string) {
    setAttachments((prev) => {
      const target = prev.find((item) => item.localId === localId);
      if (target) {
        URL.revokeObjectURL(target.previewUrl);
        objectUrlsRef.current.delete(target.previewUrl);
      }
      return prev.filter((item) => item.localId !== localId);
    });
    if (editingAltId === localId) {
      setEditingAltId(null);
    }
  }

  function openAltEditor(draft: AttachmentDraft) {
    setEditingAltId(draft.localId);
    setAltDraftText(draft.altText);
  }

  async function handleSaveAltText() {
    if (!editingAltId) return;
    const trimmed = altDraftText.trim();
    if (countGraphemes(trimmed) > MAX_ALT_TEXT_CHARS) {
      addToast(`Image description must be ${MAX_ALT_TEXT_CHARS} characters or fewer`, 'error');
      return;
    }

    const target = attachments.find((item) => item.localId === editingAltId);
    const targetId = editingAltId;
    setEditingAltId(null);
    if (!target) return;

    // If text did not change, nothing to re-upload
    if (trimmed === target.altText) return;

    setAttachments((prev) =>
      prev.map((item) =>
        item.localId === targetId
          ? { ...item, altText: trimmed, uploading: true }
          : item,
      ),
    );

    try {
      const { media } = await api.uploadMedia(target.file, trimmed);
      if (!activeDraftIdsRef.current.has(targetId)) return;
      setAttachments((prev) =>
        prev.map((item) =>
          item.localId === targetId
            ? { ...item, media, altText: trimmed, uploading: false }
            : item,
        ),
      );
    } catch (err) {
      if (!activeDraftIdsRef.current.has(targetId)) return;
      setAttachments((prev) =>
        prev.map((item) =>
          item.localId === targetId ? { ...item, uploading: false } : item,
        ),
      );
      const message =
        isAPIError(err) && err.message
          ? err.message
          : 'Could not save image description';
      addToast(message, 'error');
    }
  }

  function handleFileInputChange(event: ChangeEvent<HTMLInputElement>) {
    const files = event.target.files ? Array.from(event.target.files) : [];
    event.target.value = '';
    if (files.length > 0) {
      void handleFilesSelected(files);
    }
  }

  function handlePaste(event: ClipboardEvent<HTMLTextAreaElement>) {
    const clipboardFiles: File[] = [];
    const items = event.clipboardData?.items;
    if (items) {
      for (const item of Array.from(items)) {
        if (item.kind === 'file' && item.type.startsWith('image/')) {
          const file = item.getAsFile();
          if (file) clipboardFiles.push(file);
        }
      }
    } else if (event.clipboardData?.files) {
      for (const file of Array.from(event.clipboardData.files)) {
        if (file.type.startsWith('image/')) {
          clipboardFiles.push(file);
        }
      }
    }

    if (clipboardFiles.length > 0) {
      event.preventDefault();
      void handleFilesSelected(clipboardFiles);
    }
  }

  function handleDragEnter(event: DragEvent<HTMLFormElement>) {
    if (!event.dataTransfer?.types?.includes('Files')) return;
    event.preventDefault();
    dragDepthRef.current += 1;
    setIsDragging(true);
  }

  function handleDragOver(event: DragEvent<HTMLFormElement>) {
    if (!event.dataTransfer?.types?.includes('Files')) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = 'copy';
  }

  function handleDragLeave(event: DragEvent<HTMLFormElement>) {
    if (!event.dataTransfer?.types?.includes('Files')) return;
    event.preventDefault();
    dragDepthRef.current = Math.max(0, dragDepthRef.current - 1);
    if (dragDepthRef.current === 0) {
      setIsDragging(false);
    }
  }

  function handleDrop(event: DragEvent<HTMLFormElement>) {
    event.preventDefault();
    dragDepthRef.current = 0;
    setIsDragging(false);
    const files = event.dataTransfer?.files
      ? Array.from(event.dataTransfer.files)
      : [];
    if (files.length > 0) {
      void handleFilesSelected(files);
    }
  }

  function syncSelection() {
    const el = textareaRef.current;
    if (!el) return;
    selectionRef.current = {
      start: el.selectionStart ?? body.length,
      end: el.selectionEnd ?? body.length,
    };
  }

  function handleToggleEmojiPicker() {
    if (!requireAuth()) return;
    syncSelection();
    if (!emojiOpen && emojiButtonRef.current) {
      const rect = emojiButtonRef.current.getBoundingClientRect();
      const spaceBelow = window.innerHeight - rect.bottom;
      const spaceAbove = rect.top;
      setEmojiPlacement(spaceBelow < 380 && spaceAbove > 380 ? 'top' : 'bottom');
    }
    setEmojiOpen((prev) => !prev);
  }

  function handleSelectEmoji(emoji: string) {
    const el = textareaRef.current;
    const start = el ? (el.selectionStart ?? selectionRef.current.start) : selectionRef.current.start;
    const end = el ? (el.selectionEnd ?? selectionRef.current.end) : selectionRef.current.end;

    const clampedStart = Math.max(0, Math.min(start, body.length));
    const clampedEnd = Math.max(clampedStart, Math.min(end, body.length));
    const nextBody = `${body.slice(0, clampedStart)}${emoji}${body.slice(clampedEnd)}`;
    const nextCaret = clampedStart + emoji.length;

    setBody(nextBody);
    setSubmitError(null);
    selectionRef.current = { start: nextCaret, end: nextCaret };

    requestAnimationFrame(() => {
      const target = textareaRef.current;
      if (target) {
        target.focus();
        target.setSelectionRange(nextCaret, nextCaret);
      }
    });
  }

  async function submitPost() {
    if (!requireAuth()) return;
    if (!canSubmit) return;

    setSubmitting(true);
    setSubmitError(null);
    setEmojiOpen(false);

    try {
      const { post } = await api.createPost({
        body,
        media_ids: readyMediaIds.length > 0 ? readyMediaIds : undefined,
        in_reply_to_post_id: replyTo?.id,
        quote_of_id: quoteOf?.id,
      });

      const storeState = useAppStore.getState();
      const postsToUpsert: Post[] = [post];

      if (replyTo) {
        const latestParent = storeState.posts[replyTo.id] ?? replyTo;
        postsToUpsert.push({
          ...latestParent,
          reply_count: latestParent.reply_count + 1,
        });
      }

      if (quoteOf) {
        const latestQuoted = storeState.posts[quoteOf.id] ?? quoteOf;
        postsToUpsert.push({
          ...latestQuoted,
          quote_count: latestQuoted.quote_count + 1,
        });
      }

      upsertPosts(postsToUpsert);

      if (storeState.currentUser) {
        setCurrentUser({
          ...storeState.currentUser,
          post_count: storeState.currentUser.post_count + 1,
        });
      }

      // Clear composer state and release blob URLs
      for (const draft of attachments) {
        URL.revokeObjectURL(draft.previewUrl);
        objectUrlsRef.current.delete(draft.previewUrl);
      }
      setBody('');
      setAttachments([]);
      setEditingAltId(null);

      addToast(isReply ? 'Reply sent' : 'Your post was sent');
      onPosted?.(post);
    } catch (err) {
      if (isAPIError(err) && err.status === 401) {
        openAuthModal('login');
      } else {
        const message =
          isAPIError(err) && err.message
            ? err.message
            : 'Could not send post. Please try again.';
        setSubmitError(message);
        addToast(message, 'error');
      }
    } finally {
      setSubmitting(false);
    }
  }

  function handleFormSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    void submitPost();
  }

  function handleTextareaKeyDown(event: ReactKeyboardEvent<HTMLTextAreaElement>) {
    if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') {
      event.preventDefault();
      void submitPost();
    }
  }

  const editingDraft = editingAltId
    ? attachments.find((item) => item.localId === editingAltId) ?? null
    : null;
  const altDraftCount = useMemo(() => countGraphemes(altDraftText), [altDraftText]);
  const isAltOverLimit = altDraftCount > MAX_ALT_TEXT_CHARS;

  const altModal =
    editingDraft && typeof document !== 'undefined'
      ? createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-label="Edit image description"
            onClick={() => setEditingAltId(null)}
            className="tw-fade-in fixed inset-0 z-[110] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="flex w-full max-w-[540px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-2xl"
            >
              {/* Modal Header */}
              <div className="flex h-[53px] items-center justify-between border-b border-[var(--border-primary)] px-4">
                <div className="flex items-center gap-4">
                  <button
                    type="button"
                    onClick={() => setEditingAltId(null)}
                    aria-label="Close image description editor"
                    className="flex h-[34px] w-[34px] items-center justify-center rounded-full text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <CloseIcon size={20} />
                  </button>
                  <h2 className="m-0 text-[18px] font-bold leading-6 text-[var(--text-primary)]">
                    Edit image description
                  </h2>
                </div>

                <button
                  type="button"
                  disabled={isAltOverLimit}
                  onClick={() => void handleSaveAltText()}
                  className="inline-flex h-8 items-center justify-center rounded-full bg-[var(--btn-inverted-bg)] px-4 text-[14px] font-bold text-[var(--btn-inverted-text)] transition-colors hover:bg-[var(--btn-inverted-hover)] disabled:cursor-not-allowed disabled:opacity-50"
                >
                  Save
                </button>
              </div>

              {/* Image Preview */}
              <div className="flex max-h-[260px] items-center justify-center overflow-hidden bg-[var(--bg-secondary)] p-3">
                <img
                  src={editingDraft.previewUrl}
                  alt={altDraftText || 'Preview'}
                  className="max-h-[236px] max-w-full rounded-[12px] object-contain"
                />
              </div>

              {/* Description Textarea */}
              <div className="p-4">
                <div className="mb-1.5 flex items-center justify-between text-[13px] leading-4">
                  <label
                    htmlFor="tw-alt-text-input"
                    className="font-bold text-[var(--text-primary)]"
                  >
                    Description
                  </label>
                  <span
                    className={`tw-nums ${
                      isAltOverLimit
                        ? 'font-bold text-[var(--danger)]'
                        : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {altDraftCount.toLocaleString('en-US')} /{' '}
                    {MAX_ALT_TEXT_CHARS.toLocaleString('en-US')}
                  </span>
                </div>
                <textarea
                  id="tw-alt-text-input"
                  value={altDraftText}
                  onChange={(event) => setAltDraftText(event.target.value)}
                  onKeyDown={(event) => {
                    if ((event.metaKey || event.ctrlKey) && event.key === 'Enter' && !isAltOverLimit) {
                      event.preventDefault();
                      void handleSaveAltText();
                    }
                  }}
                  rows={4}
                  autoFocus
                  placeholder="Describe this image for people with visual impairments."
                  className={`w-full resize-none rounded-[8px] border bg-[var(--bg-primary)] p-3 text-[15px] leading-5 text-[var(--text-primary)] placeholder:text-[var(--text-secondary)] focus:outline-none ${
                    isAltOverLimit
                      ? 'border-[var(--danger)]'
                      : 'border-[var(--border-subtle)] focus:border-[var(--accent)]'
                  }`}
                />
              </div>
            </div>
          </div>,
          document.body,
        )
      : null;

  return (
    <>
      <form
        onSubmit={handleFormSubmit}
        onDragEnter={handleDragEnter}
        onDragOver={handleDragOver}
        onDragLeave={handleDragLeave}
        onDrop={handleDrop}
        onClick={() => {
          if (!currentUser) {
            openAuthModal('login');
          }
        }}
        className={`relative ${
          isModal ? 'px-4 pb-3 pt-2' : 'px-4 py-3'
        } ${
          isDragging
            ? 'rounded-[12px] bg-[var(--accent-tint)] outline-2 outline-dashed outline-[var(--accent)] -outline-offset-2'
            : ''
        } ${className}`}
      >
        {/* Reply context indicator */}
        {replyTo && (
          <div className="mb-2 pl-[52px] text-[15px] leading-5 text-[var(--text-secondary)]">
            Replying to{' '}
            <Link
              to={`/${encodeURIComponent(replyTo.author.handle)}`}
              onClick={(event) => event.stopPropagation()}
              className="text-[var(--accent)] hover:underline"
            >
              @{replyTo.author.handle}
            </Link>
          </div>
        )}

        <div className="flex items-start gap-3">
          {/* Left 40px Avatar */}
          <div className="shrink-0 pt-0.5">
            <Avatar
              user={currentUser}
              handle={currentUser?.handle ?? 'guest'}
              displayName={currentUser?.display_name ?? '?'}
              size={40}
              hoverOverlay={false}
            />
          </div>

          {/* Right Composer Column */}
          <div className="min-w-0 flex-1">
            {/* Textarea + Pixel-Aligned Overflow Highlight Mirror */}
            <div className="relative w-full">
              <div
                ref={mirrorRef}
                aria-hidden="true"
                className="pointer-events-none absolute inset-0 overflow-hidden whitespace-pre-wrap break-words py-1 text-[20px] leading-[24px] text-transparent"
              >
                <span>{within}</span>
                {overflow.length > 0 && (
                  <mark className="rounded-[2px] bg-[var(--overflow-bg)] text-transparent">
                    {overflow}
                  </mark>
                )}
                {body.endsWith('\n') ? '\n ' : ''}
              </div>

              <textarea
                ref={textareaRef}
                value={body}
                onChange={(event) => {
                  if (!requireAuth()) return;
                  setBody(event.target.value);
                  setSubmitError(null);
                  selectionRef.current = {
                    start: event.target.selectionStart ?? event.target.value.length,
                    end: event.target.selectionEnd ?? event.target.value.length,
                  };
                }}
                onFocus={() => {
                  if (!currentUser) {
                    textareaRef.current?.blur();
                    openAuthModal('login');
                  }
                }}
                onSelect={syncSelection}
                onKeyUp={syncSelection}
                onClick={syncSelection}
                onScroll={(event) => {
                  if (mirrorRef.current) {
                    mirrorRef.current.scrollTop = event.currentTarget.scrollTop;
                  }
                }}
                onKeyDown={handleTextareaKeyDown}
                onPaste={handlePaste}
                placeholder={resolvedPlaceholder}
                aria-label={resolvedPlaceholder}
                rows={isModal ? 4 : 2}
                style={{ minHeight: `${minTextareaHeight}px`, maxHeight: `${MAX_TEXTAREA_HEIGHT}px` }}
                className="relative z-[1] block w-full resize-none overflow-y-auto bg-transparent py-1 text-[20px] leading-[24px] text-[var(--text-primary)] placeholder:text-[var(--text-secondary)] focus:outline-none"
              />
            </div>

            {/* Inline Submit Error */}
            {submitError && (
              <div
                role="alert"
                className="mt-2 flex items-center gap-2 rounded-[10px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3 py-2 text-[14px] leading-5 text-[var(--danger)]"
              >
                <AlertCircleIcon size={16} className="shrink-0" />
                <span>{submitError}</span>
              </div>
            )}

            {/* Media Preview Grid (Exact 1/2/3/4 Layout) */}
            {attachments.length > 0 && (
              <div
                className="tw-media-grid"
                data-count={attachments.length}
              >
                {attachments.map((draft, idx) => {
                  const hasAlt = draft.altText.trim().length > 0;
                  return (
                    <div
                      key={draft.localId}
                      className="relative h-full w-full min-h-0 min-w-0 bg-[var(--bg-secondary)]"
                    >
                      <img
                        src={draft.previewUrl}
                        alt={draft.altText || `Attachment ${idx + 1}`}
                        draggable={false}
                        className={`block w-full object-cover ${
                          attachments.length === 1
                            ? 'max-h-[340px] min-h-[160px]'
                            : 'h-full'
                        } ${draft.uploading ? 'opacity-65' : 'opacity-100'} transition-opacity`}
                      />

                      {/* Upload spinner overlay */}
                      {draft.uploading && (
                        <div
                          aria-label="Uploading image"
                          className="pointer-events-none absolute inset-0 flex items-center justify-center bg-black/35"
                        >
                          <span className="h-7 w-7 animate-spin rounded-full border-[2.5px] border-white/30 border-t-white" />
                        </div>
                      )}

                      {/* Top-right remove button */}
                      <button
                        type="button"
                        onClick={(event) => {
                          event.stopPropagation();
                          handleRemoveAttachment(draft.localId);
                        }}
                        aria-label={`Remove image ${idx + 1}`}
                        title="Remove"
                        className="absolute right-2 top-2 z-10 flex h-[30px] w-[30px] items-center justify-center rounded-full bg-black/75 text-white backdrop-blur-[2px] transition-colors hover:bg-black/90"
                      >
                        <CloseIcon size={16} />
                      </button>

                      {/* Bottom-left + ALT / ALT ✓ button */}
                      <button
                        type="button"
                        onClick={(event) => {
                          event.stopPropagation();
                          openAltEditor(draft);
                        }}
                        aria-label={
                          hasAlt
                            ? `Edit image description for image ${idx + 1}`
                            : `Add image description for image ${idx + 1}`
                        }
                        className="absolute bottom-2 left-2 z-10 rounded-[4px] bg-black/75 px-2 py-0.5 text-[12px] font-bold leading-4 text-white backdrop-blur-[2px] transition-colors hover:bg-black/90"
                      >
                        {hasAlt ? 'ALT \u2713' : '+ ALT'}
                      </button>
                    </div>
                  );
                })}
              </div>
            )}

            {/* Embedded Quote Preview Card */}
            {quoteOf && (
              <div className="mt-3 overflow-hidden rounded-[16px] border border-[var(--border-primary)] p-3">
                <div className="flex min-w-0 items-center gap-1.5 text-[14px] leading-5">
                  <Avatar user={quoteOf.author} size={20} hoverOverlay={false} />
                  <span className="truncate font-bold text-[var(--text-primary)]">
                    {quoteOf.author.display_name}
                  </span>
                  <span className="truncate text-[var(--text-secondary)]">
                    @{quoteOf.author.handle}
                  </span>
                  <span aria-hidden="true" className="shrink-0 text-[var(--text-secondary)]">
                    ·
                  </span>
                  <time
                    dateTime={quoteOf.created_at}
                    title={formatExactTime(quoteOf.created_at)}
                    className="shrink-0 whitespace-nowrap text-[var(--text-secondary)]"
                  >
                    {formatRelativeTime(quoteOf.created_at)}
                  </time>
                </div>

                {quoteOf.body.length > 0 && (
                  <div className="mt-1 whitespace-pre-wrap break-words text-[14px] leading-5 text-[var(--text-primary)]">
                    <PostRichText body={quoteOf.body} />
                  </div>
                )}

                {quoteOf.media && quoteOf.media.length > 0 && (
                  <MediaGrid media={quoteOf.media} compact />
                )}
              </div>
            )}

            {/* Bottom Toolbar & Submit Row */}
            <div className="mt-3 flex items-center justify-between border-t border-[var(--border-primary)] pt-3">
              {/* Left Toolbar: Media + Emoji */}
              <div className="relative -ml-2 flex items-center gap-1">
                <input
                  ref={fileInputRef}
                  type="file"
                  accept="image/jpeg,image/png,image/gif,image/webp"
                  multiple
                  onChange={handleFileInputChange}
                  className="hidden"
                />

                <button
                  type="button"
                  disabled={attachments.length >= maxMedia}
                  onClick={(event) => {
                    event.stopPropagation();
                    if (!requireAuth()) return;
                    fileInputRef.current?.click();
                  }}
                  aria-label="Add photos"
                  title={
                    attachments.length >= maxMedia
                      ? `Maximum ${maxMedia} images attached`
                      : 'Media'
                  }
                  className="flex h-[34px] w-[34px] items-center justify-center rounded-full text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)] disabled:cursor-not-allowed disabled:opacity-40"
                >
                  <ImageIcon size={20} />
                </button>

                <button
                  ref={emojiButtonRef}
                  type="button"
                  onMouseDown={(event) => event.stopPropagation()}
                  onClick={(event) => {
                    event.stopPropagation();
                    handleToggleEmojiPicker();
                  }}
                  aria-haspopup="dialog"
                  aria-expanded={emojiOpen}
                  aria-label="Add emoji"
                  title="Emoji"
                  className="flex h-[34px] w-[34px] items-center justify-center rounded-full text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                >
                  <EmojiIcon size={20} />
                </button>

                {emojiOpen && (
                  <div
                    className={`absolute left-0 z-[var(--z-popover)] ${
                      emojiPlacement === 'top' ? 'bottom-full mb-2' : 'top-full mt-2'
                    }`}
                  >
                    <EmojiPicker
                      onSelect={handleSelectEmoji}
                      onClose={() => setEmojiOpen(false)}
                    />
                  </div>
                )}
              </div>

              {/* Right Cluster: CharacterRing + Divider + Post Pill */}
              <div className="flex items-center gap-3">
                {charCount > 0 && (
                  <>
                    <CharacterRing count={charCount} max={maxChars} />
                    <span
                      aria-hidden="true"
                      className="h-6 w-px bg-[var(--border-primary)]"
                    />
                  </>
                )}

                <span
                  onClick={(event) => {
                    if (!currentUser) {
                      event.preventDefault();
                      event.stopPropagation();
                      openAuthModal('login');
                    }
                  }}
                  className="inline-flex"
                >
                  <button
                    type="submit"
                    disabled={!canSubmit}
                    className="inline-flex h-9 min-w-[68px] items-center justify-center rounded-full bg-[var(--accent)] px-4 text-[15px] font-bold leading-5 text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:pointer-events-none disabled:opacity-50"
                  >
                    {submitting ? (
                      <span
                        aria-label="Sending"
                        className="h-4 w-4 animate-spin rounded-full border-2 border-current border-t-transparent"
                      />
                    ) : isReply ? (
                      'Reply'
                    ) : (
                      'Post'
                    )}
                  </button>
                </span>
              </div>
            </div>
          </div>
        </div>
      </form>

      {altModal}
    </>
  );
}
