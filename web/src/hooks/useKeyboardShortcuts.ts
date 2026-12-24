import { useEffect, useRef } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { useAppStore } from '../store/useAppStore';

const CHORD_TIMEOUT_MS = 1000;
export const LOAD_NEW_POSTS_EVENT = 'tersewire:load-new';

function normalizePathname(pathname: string): string {
  if (pathname.length > 1 && pathname.endsWith('/')) {
    return pathname.replace(/\/+$/, '');
  }
  return pathname;
}

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') {
    return true;
  }
  if (target.isContentEditable) {
    return true;
  }
  return Boolean(target.closest('[contenteditable="true"], [contenteditable=""]'));
}

function isInteractiveControl(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return Boolean(target.closest('a, button, summary, [role="button"], [role="link"]'));
}

function prefersReducedMotion(): boolean {
  return (
    typeof window !== 'undefined' &&
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(prefers-reduced-motion: reduce)').matches
  );
}

function getPostArticles(): HTMLElement[] {
  return Array.from(document.querySelectorAll<HTMLElement>('[data-post-id]'));
}

function isFocusedPostVisible(focusedPostId: string | null): focusedPostId is string {
  if (!focusedPostId) return false;
  const escaped =
    typeof CSS !== 'undefined' && typeof CSS.escape === 'function'
      ? CSS.escape(focusedPostId)
      : focusedPostId.replace(/["\\]/g, '\\$&');
  return Boolean(document.querySelector(`[data-post-id="${escaped}"]`));
}

function resolveCanonicalPostId(rawPostId: string): string {
  const post = useAppStore.getState().posts[rawPostId];
  if (post?.repost_of && !post.body) {
    return post.repost_of.id;
  }
  return rawPostId;
}

/**
 * Registers global X-style keyboard navigation and action shortcuts.
 * Must be called inside a `<BrowserRouter>` context.
 */
export function useKeyboardShortcuts(): void {
  const location = useLocation();
  const navigate = useNavigate();
  const chordPrefixRef = useRef<string | null>(null);
  const chordTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const normalizedPath = normalizePathname(location.pathname);

  // Clear stale post focus whenever the route changes
  useEffect(() => {
    const store = useAppStore.getState();
    if (store.focusedPostId !== null) {
      store.setFocusedPostId(null);
    }
  }, [location.pathname]);

  useEffect(() => {
    const clearChord = () => {
      chordPrefixRef.current = null;
      if (chordTimerRef.current !== null) {
        clearTimeout(chordTimerRef.current);
        chordTimerRef.current = null;
      }
    };

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented) return;

      const store = useAppStore.getState();

      // Disable app-shell shortcuts on incomplete setup, /setup, and standalone logged-out landing/rules pages
      if (
        !store.config.setup_completed ||
        normalizedPath === '/setup' ||
        (!store.currentUser && (normalizedPath === '/' || normalizedPath === '/rules'))
      ) {
        clearChord();
        return;
      }

      const key = event.key;

      // Escape always closes topmost modal/lightbox or blurs active editable input
      if (key === 'Escape') {
        clearChord();
        if (store.lightbox) {
          event.preventDefault();
          store.closeLightbox();
          return;
        }
        if (store.shortcutsModalOpen) {
          event.preventDefault();
          store.setShortcutsModalOpen(false);
          return;
        }
        if (store.displayModalOpen) {
          event.preventDefault();
          store.setDisplayModalOpen(false);
          return;
        }
        if (store.reportModal.open) {
          event.preventDefault();
          store.closeReportModal();
          return;
        }
        if (store.composeModal.open) {
          event.preventDefault();
          store.closeCompose();
          return;
        }
        if (store.authModal.open) {
          event.preventDefault();
          store.closeAuthModal();
          return;
        }
        if (isEditableTarget(event.target) && event.target instanceof HTMLElement) {
          event.target.blur();
          return;
        }
        if (store.focusedPostId) {
          store.setFocusedPostId(null);
        }
        return;
      }

      // Ignore all other shortcuts while typing in editable fields or with modifier keys
      if (isEditableTarget(event.target)) {
        clearChord();
        return;
      }
      if (event.metaKey || event.ctrlKey || event.altKey) {
        clearChord();
        return;
      }

      // `?` toggles the shortcuts modal unless another modal/lightbox is blocking
      const hasOtherDomModal = Array.from(
        document.querySelectorAll<HTMLElement>('[role="dialog"][aria-modal="true"]'),
      ).some((el) => el.getAttribute('aria-labelledby') !== 'tw-shortcuts-modal-title');

      const hasBlockingModal =
        Boolean(store.lightbox) ||
        store.displayModalOpen ||
        store.composeModal.open ||
        store.authModal.open ||
        store.reportModal.open ||
        hasOtherDomModal;

      if (key === '?') {
        if (!hasBlockingModal) {
          event.preventDefault();
          clearChord();
          store.setShortcutsModalOpen(!store.shortcutsModalOpen);
        }
        return;
      }

      // Do not trigger feed/navigation shortcuts while any modal or lightbox is open
      if (hasBlockingModal || store.shortcutsModalOpen) {
        clearChord();
        return;
      }

      const lower = key.toLowerCase();

      // Handle second key of `g` navigation chord
      if (chordPrefixRef.current === 'g') {
        clearChord();
        switch (lower) {
          case 'h':
            event.preventDefault();
            navigate('/home');
            return;
          case 'e':
            event.preventDefault();
            navigate('/explore');
            return;
          case 'n':
            event.preventDefault();
            navigate('/notifications');
            return;
          case 'b':
            event.preventDefault();
            navigate('/bookmarks');
            return;
          case 'p':
            event.preventDefault();
            if (store.currentUser) {
              navigate(`/${store.currentUser.handle}`);
            } else {
              store.openAuthModal('login');
            }
            return;
          default:
            break;
        }
      }

      // Start `g` chord
      if (key === 'g') {
        chordPrefixRef.current = 'g';
        chordTimerRef.current = setTimeout(() => {
          chordPrefixRef.current = null;
          chordTimerRef.current = null;
        }, CHORD_TIMEOUT_MS);
        return;
      }

      const scrollBehavior: ScrollBehavior = prefersReducedMotion() ? 'auto' : 'smooth';

      // Next / previous post navigation
      if (key === 'j' || key === 'k') {
        const articles = getPostArticles();
        if (articles.length === 0) return;

        event.preventDefault();
        const currentId = store.focusedPostId;
        const currentIndex = currentId
          ? articles.findIndex((el) => el.dataset.postId === currentId)
          : -1;

        let nextIndex: number;
        if (key === 'j') {
          nextIndex = currentIndex < 0 ? 0 : Math.min(currentIndex + 1, articles.length - 1);
        } else {
          nextIndex = currentIndex < 0 ? 0 : Math.max(currentIndex - 1, 0);
        }

        const nextArticle = articles[nextIndex];
        const nextPostId = nextArticle?.dataset.postId;
        if (nextPostId) {
          store.setFocusedPostId(nextPostId);
          nextArticle.scrollIntoView({ block: 'nearest', behavior: scrollBehavior });
        }
        return;
      }

      // Open focused post thread
      if (key === 'o' || (key === 'Enter' && !isInteractiveControl(event.target))) {
        if (!isFocusedPostVisible(store.focusedPostId)) return;
        event.preventDefault();
        const canonicalId = resolveCanonicalPostId(store.focusedPostId);
        const post = store.posts[canonicalId] ?? store.posts[store.focusedPostId];
        if (post?.author?.handle) {
          navigate(`/${post.author.handle}/status/${post.id}`);
        } else {
          navigate(`/post/${canonicalId}`);
        }
        return;
      }

      // Focused post engagement shortcuts
      if (key === 'l' || key === 't' || key === 'r' || key === 'b') {
        if (!isFocusedPostVisible(store.focusedPostId)) return;
        event.preventDefault();
        const canonicalId = resolveCanonicalPostId(store.focusedPostId);
        const post = store.posts[canonicalId] ?? store.posts[store.focusedPostId];

        switch (key) {
          case 'l':
            void store.toggleLike(canonicalId);
            break;
          case 't':
            void store.toggleRepost(canonicalId);
            break;
          case 'b':
            void store.toggleBookmark(canonicalId);
            break;
          case 'r':
            if (post) {
              store.openCompose({ replyTo: post });
            }
            break;
        }
        return;
      }

      // New post composer
      if (key === 'n') {
        event.preventDefault();
        store.openCompose();
        return;
      }

      // Focus search input
      if (key === '/') {
        event.preventDefault();
        const searchInput = document.querySelector<HTMLInputElement>('[data-search-input]');
        if (searchInput) {
          searchInput.focus();
          searchInput.select();
        } else {
          navigate('/explore');
          requestAnimationFrame(() => {
            const delayedInput = document.querySelector<HTMLInputElement>('[data-search-input]');
            delayedInput?.focus();
          });
        }
        return;
      }

      // Load pending new posts & scroll to top
      if (key === '.') {
        event.preventDefault();
        window.dispatchEvent(new CustomEvent(LOAD_NEW_POSTS_EVENT));
        window.scrollTo({ top: 0, behavior: scrollBehavior });
      }
    };

    window.addEventListener('keydown', handleKeyDown);
    return () => {
      window.removeEventListener('keydown', handleKeyDown);
      clearChord();
    };
  }, [navigate, normalizedPath]);
}
