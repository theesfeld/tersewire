import { useCallback, useRef } from 'react';
import { api } from '../api/client';
import { useAppStore } from '../store/useAppStore';

const FLUSH_INTERVAL_MS = 2000;
const MAX_BATCH_SIZE = 50;

/**
 * Session-scoped deduplication set so each post is reported at most once per tab session.
 */
const seenPostIds = new Set<string>();

/**
 * Pending batch queue waiting to be flushed to POST /api/v1/posts/views.
 */
const pendingPostIds = new Set<string>();

/**
 * Active DOM node -> postId map used by the shared singleton IntersectionObserver.
 */
const observedElements = new WeakMap<Element, string>();

let sharedObserver: IntersectionObserver | null = null;
let flushTimer: ReturnType<typeof setTimeout> | null = null;
let lifecycleListenersAttached = false;

/**
 * Cancels any scheduled deferred view flush and clears queued post IDs (e.g. on logout).
 */
export function clearPendingViews(): void {
  if (flushTimer !== null) {
    clearTimeout(flushTimer);
    flushTimer = null;
  }
  pendingPostIds.clear();
}

function flushViews(keepalive = false): void {
  if (flushTimer !== null) {
    clearTimeout(flushTimer);
    flushTimer = null;
  }

  if (pendingPostIds.size === 0) return;

  const { currentUser, config } = useAppStore.getState();
  if (!currentUser && config.allow_guest_browsing === false) {
    pendingPostIds.clear();
    return;
  }

  const ids = Array.from(pendingPostIds);
  pendingPostIds.clear();

  // Chunk into batches of MAX_BATCH_SIZE (API contract caps each request at 50 IDs)
  for (let i = 0; i < ids.length; i += MAX_BATCH_SIZE) {
    const chunk = ids.slice(i, i + MAX_BATCH_SIZE);
    api.recordViews(chunk, { keepalive }).catch(() => {
      // Plain view counter silently ignores errors
    });
  }
}

function scheduleFlush(): void {
  if (pendingPostIds.size >= MAX_BATCH_SIZE) {
    flushViews(false);
    return;
  }
  if (flushTimer === null) {
    flushTimer = setTimeout(() => {
      flushTimer = null;
      flushViews(false);
    }, FLUSH_INTERVAL_MS);
  }
}

function attachLifecycleListeners(): void {
  if (lifecycleListenersAttached || typeof window === 'undefined') return;
  lifecycleListenersAttached = true;

  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') {
      flushViews(true);
    }
  });

  window.addEventListener('pagehide', () => {
    flushViews(true);
  });
}

function getSharedObserver(): IntersectionObserver | null {
  if (typeof IntersectionObserver === 'undefined') {
    return null;
  }

  if (!sharedObserver) {
    attachLifecycleListeners();
    sharedObserver = new IntersectionObserver(
      (entries) => {
        let queuedAny = false;
        for (const entry of entries) {
          if (!entry.isIntersecting || entry.intersectionRatio < 0.5) {
            continue;
          }
          const postId = observedElements.get(entry.target);
          sharedObserver?.unobserve(entry.target);
          observedElements.delete(entry.target);

          if (postId && !seenPostIds.has(postId)) {
            seenPostIds.add(postId);
            pendingPostIds.add(postId);
            queuedAny = true;
          }
        }
        if (queuedAny) {
          scheduleFlush();
        }
      },
      { threshold: 0.5 },
    );
  }

  return sharedObserver;
}

/**
 * Returns a ref callback that tracks when a post card becomes >= 50% visible in the viewport.
 * Queues deduplicated post IDs into a shared batch buffer flushed every 2s via `api.recordViews`.
 */
export function useTrackPostView(postId: string): (node: HTMLElement | null) => void {
  const prevNodeRef = useRef<HTMLElement | null>(null);

  return useCallback(
    (node: HTMLElement | null) => {
      const observer = getSharedObserver();
      const prevNode = prevNodeRef.current;

      if (prevNode && prevNode !== node) {
        observer?.unobserve(prevNode);
        observedElements.delete(prevNode);
        prevNodeRef.current = null;
      }

      if (!node || !postId || !observer || seenPostIds.has(postId)) {
        return;
      }

      observedElements.set(node, postId);
      observer.observe(node);
      prevNodeRef.current = node;
    },
    [postId],
  );
}
