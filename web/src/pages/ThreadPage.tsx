import { useCallback, useEffect, useRef, useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { POST_CREATED_EVENT } from '../components/ComposeModal';
import { Composer } from '../components/Composer';
import { AlertCircleIcon, ArrowLeftIcon } from '../components/Icons';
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
 * Post Thread / Detail View (`/:handle/status/:id`)
 * - Sticky back header ("Post")
 * - Ancestor chain with continuous vertical thread lines
 * - Focal post (smoothly scrolled into view when ancestors exist)
 * - Inline reply Composer
 * - Chronological replies with cursor "Load more replies" pagination
 */
export function ThreadPage() {
  const { id } = useParams<{ handle?: string; id: string }>();
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <ThreadPageContent key={`${id ?? ''}:${currentUserId ?? 'guest'}`} id={id} />;
}

function ThreadPageContent({ id }: { id?: string }) {
  const navigate = useNavigate();

  const postsById = useAppStore((s) => s.posts);
  const authChecked = useAppStore((s) => s.authChecked);
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  const allowGuestBrowsing = useAppStore((s) => s.config.allow_guest_browsing);
  const upsertPosts = useAppStore((s) => s.upsertPosts);

  const [ancestorIds, setAncestorIds] = useState<string[]>([]);
  const [focalId, setFocalId] = useState<string | null>(null);
  const [replyIds, setReplyIds] = useState<string[]>([]);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);

  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notFound, setNotFound] = useState(false);

  const focalRef = useRef<HTMLDivElement>(null);
  const hasScrolledRef = useRef<string | null>(null);
  const threadReqIdRef = useRef(0);
  const threadAbortRef = useRef<AbortController | null>(null);

  const loadThread = useCallback(
    async (postId: string) => {
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      threadAbortRef.current?.abort();
      const controller = new AbortController();
      threadAbortRef.current = controller;
      const reqId = ++threadReqIdRef.current;

      setLoading(true);
      setLoadingMore(false);
      setError(null);
      setNotFound(false);
      setAncestorIds([]);
      setFocalId(null);
      setReplyIds([]);
      setNextCursor(undefined);
      setHasMore(false);

      try {
        const res = await api.getThread(postId, undefined, 25, controller.signal);
        if (
          controller.signal.aborted ||
          reqId !== threadReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }

        const ancestors = res.ancestors ?? [];
        const replies = res.replies ?? [];
        const allPosts: Post[] = [...ancestors, res.post, ...replies];
        upsertPosts(allPosts);

        setAncestorIds(ancestors.map((p) => p.id));
        setFocalId(res.post.id);
        setReplyIds(replies.map((p) => p.id));
        setNextCursor(res.next_cursor);
        setHasMore(Boolean(res.has_more && res.next_cursor));
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== threadReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        if (isAPIError(err) && err.status === 404) {
          setNotFound(true);
        } else {
          setError(isAPIError(err) ? err.message : 'Could not load post thread.');
        }
      } finally {
        if (threadAbortRef.current === controller) {
          threadAbortRef.current = null;
        }
        if (
          !controller.signal.aborted &&
          reqId === threadReqIdRef.current &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          setLoading(false);
        }
      }
    },
    [upsertPosts],
  );

  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId && allowGuestBrowsing === false) return;
    if (!id) {
      threadAbortRef.current?.abort();
      threadAbortRef.current = null;
      threadReqIdRef.current += 1;
      setAncestorIds([]);
      setFocalId(null);
      setReplyIds([]);
      setNextCursor(undefined);
      setHasMore(false);
      setNotFound(true);
      setLoading(false);
      setLoadingMore(false);
      return;
    }

    hasScrolledRef.current = null;
    void loadThread(id);
    return () => {
      threadAbortRef.current?.abort();
      threadAbortRef.current = null;
      threadReqIdRef.current += 1;
    };
  }, [authChecked, currentUserId, allowGuestBrowsing, id, loadThread]);

  // Smoothly scroll to focal post when ancestors exist
  useEffect(() => {
    if (loading || !focalId || ancestorIds.length === 0) return;
    if (hasScrolledRef.current === focalId) return;

    hasScrolledRef.current = focalId;
    const prefersReduced =
      typeof window !== 'undefined' &&
      typeof window.matchMedia === 'function' &&
      window.matchMedia('(prefers-reduced-motion: reduce)').matches;

    requestAnimationFrame(() => {
      focalRef.current?.scrollIntoView({
        behavior: prefersReduced ? 'auto' : 'smooth',
        block: 'start',
      });
    });
  }, [loading, focalId, ancestorIds.length]);

  const appendReply = useCallback((reply: Post) => {
    setReplyIds((prev) => mergeUniqueIds(prev, [reply.id]));
  }, []);

  // Also capture replies authored via ComposeModal for this thread
  useEffect(() => {
    if (!focalId) return;

    function handlePostCreated(event: Event) {
      const custom = event as CustomEvent<Post>;
      if (custom.detail && custom.detail.in_reply_to_post_id === focalId) {
        appendReply(custom.detail);
      }
    }

    window.addEventListener(POST_CREATED_EVENT, handlePostCreated);
    return () => {
      window.removeEventListener(POST_CREATED_EVENT, handlePostCreated);
    };
  }, [focalId, appendReply]);

  async function handleLoadMoreReplies() {
    if (!id || !nextCursor || loadingMore) return;
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    threadAbortRef.current?.abort();
    const controller = new AbortController();
    threadAbortRef.current = controller;
    const reqId = ++threadReqIdRef.current;

    setLoadingMore(true);
    try {
      const res = await api.getThread(id, nextCursor, 25, controller.signal);
      if (
        controller.signal.aborted ||
        reqId !== threadReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      const replies = res.replies ?? [];
      upsertPosts(replies);
      setReplyIds((prev) => mergeUniqueIds(prev, replies.map((p) => p.id)));
      setNextCursor(res.next_cursor);
      setHasMore(Boolean(res.has_more && res.next_cursor));
    } catch (err) {
      if (
        controller.signal.aborted ||
        reqId !== threadReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setError(isAPIError(err) ? err.message : 'Could not load more replies.');
    } finally {
      if (threadAbortRef.current === controller) {
        threadAbortRef.current = null;
      }
      if (
        !controller.signal.aborted &&
        reqId === threadReqIdRef.current &&
        (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
      ) {
        setLoadingMore(false);
      }
    }
  }

  function handleBack() {
    if (window.history.length > 1) {
      navigate(-1);
    } else {
      navigate('/home');
    }
  }

  const ancestors: Post[] = ancestorIds
    .map((pid) => postsById[pid])
    .filter((p): p is Post => Boolean(p));
  const focalPost = focalId && focalId === id ? postsById[focalId] ?? null : null;
  const replies: Post[] = replyIds
    .map((pid) => postsById[pid])
    .filter((p): p is Post => Boolean(p));

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Back Header */}
      <div className="tw-sticky-header flex items-center gap-5 px-4">
        <button
          type="button"
          onClick={handleBack}
          aria-label="Back"
          className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <ArrowLeftIcon size={20} />
        </button>
        <h1 className="m-0 text-[20px] font-bold leading-6 text-[var(--text-primary)]">Post</h1>
      </div>

      {loading ? (
        <PostSkeletonList count={4} />
      ) : notFound ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
          <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
            This post doesn&apos;t exist
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            It may have been deleted or the link may be incorrect.
          </p>
          <Link
            to="/home"
            className="mt-5 inline-flex h-[40px] items-center justify-center rounded-full bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Back to Home
          </Link>
        </div>
      ) : error && !focalPost ? (
        <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
          <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
          <p className="m-0 text-[15px] text-[var(--text-secondary)]">{error}</p>
          {id && (
            <button
              type="button"
              onClick={() => void loadThread(id)}
              className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
            >
              Try again
            </button>
          )}
        </div>
      ) : focalPost ? (
        <div>
          {/* Ancestor Chain */}
          {ancestors.length > 0 && (
            <section aria-label="Parent posts">
              {ancestors.map((ancestor, idx) => (
                <PostCard
                  key={ancestor.id}
                  post={ancestor}
                  variant="ancestor"
                  hasThreadLineAbove={idx > 0}
                  hasThreadLineBelow
                />
              ))}
            </section>
          )}

          {/* Focal Post */}
          <div ref={focalRef} className="scroll-mt-[53px]">
            <PostCard
              post={focalPost}
              variant="focal"
              hasThreadLineAbove={ancestors.length > 0}
              onDeleted={() => navigate('/home', { replace: true })}
            />
          </div>

          {/* Inline Reply Composer */}
          <div className="border-b border-[var(--border-primary)]">
            <Composer mode="reply" replyTo={focalPost} onPosted={appendReply} />
          </div>

          {/* Chronological Replies */}
          <section aria-label="Replies">
            {replies.length === 0 ? (
              <div className="px-4 py-10 text-center text-[15px] text-[var(--text-secondary)]">
                No replies yet. Be the first to reply.
              </div>
            ) : (
              replies.map((reply) => (
                <PostCard
                  key={reply.id}
                  post={reply}
                  variant="feed"
                  onDeleted={(deletedId) =>
                    setReplyIds((prev) => prev.filter((pid) => pid !== deletedId))
                  }
                />
              ))
            )}

            {hasMore && nextCursor && (
              <div className="flex justify-center border-b border-[var(--border-primary)] py-4">
                <button
                  type="button"
                  disabled={loadingMore}
                  onClick={() => void handleLoadMoreReplies()}
                  className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)] disabled:opacity-60"
                >
                  {loadingMore ? 'Loading replies…' : 'Load more replies'}
                </button>
              </div>
            )}
          </section>
        </div>
      ) : null}
    </div>
  );
}
