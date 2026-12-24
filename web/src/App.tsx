import { useEffect } from 'react';
import { BrowserRouter, Link, Navigate, Route, Routes } from 'react-router-dom';
import { subscribeToStream } from './api/stream';
import { AppShell } from './components/AppShell';
import { AuthModal } from './components/AuthModal';
import { ComposeModal } from './components/ComposeModal';
import { DisplayModal } from './components/DisplayModal';
import { TersewireLogo } from './components/Icons';
import { LightboxModal } from './components/LightboxModal';
import { ShortcutsModal } from './components/ShortcutsModal';
import { ToastContainer } from './components/ToastContainer';
import { useKeyboardShortcuts } from './hooks/useKeyboardShortcuts';
import { BookmarksPage } from './pages/BookmarksPage';
import { ExplorePage } from './pages/ExplorePage';
import { HomePage } from './pages/HomePage';
import { NotificationsPage } from './pages/NotificationsPage';
import { ProfilePage } from './pages/ProfilePage';
import { SettingsPage } from './pages/SettingsPage';
import { ThreadPage } from './pages/ThreadPage';
import { useAppStore } from './store/useAppStore';

function NotFoundPage() {
  return (
    <div className="mx-auto flex max-w-[380px] flex-1 flex-col items-start justify-center px-6 py-16">
      <TersewireLogo size={36} className="mb-4 text-[var(--text-primary)]" />
      <h1 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
        Page not found
      </h1>
      <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
        Hmm&hellip; this page doesn&apos;t exist. Head back to the reverse-chronological timeline.
      </p>
      <Link
        to="/home"
        className="mt-6 inline-flex h-[44px] items-center justify-center rounded-full bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
      >
        Back to Home
      </Link>
    </div>
  );
}

function AppContent() {
  const bootstrap = useAppStore((s) => s.bootstrap);
  const shortcutsModalOpen = useAppStore((s) => s.shortcutsModalOpen);
  const setShortcutsModalOpen = useAppStore((s) => s.setShortcutsModalOpen);
  const lightbox = useAppStore((s) => s.lightbox);
  const closeLightbox = useAppStore((s) => s.closeLightbox);
  const toasts = useAppStore((s) => s.toasts);
  const dismissToast = useAppStore((s) => s.dismissToast);

  // Register global X-style keyboard shortcuts inside Router context
  useKeyboardShortcuts();

  // Bootstrap server config, current user session, active tags, and unread notification count
  useEffect(() => {
    void bootstrap();
  }, [bootstrap]);

  // Connect live SSE stream for new posts, notifications, and post deletions
  useEffect(() => {
    const unsubscribe = subscribeToStream((event) => {
      const state = useAppStore.getState();

      if (event.type === 'new_post') {
        // Ignore own freshly published posts (already prepended optimistically)
        if (event.author_id && state.currentUser && event.author_id === state.currentUser.id) {
          return;
        }
        // Ignore if already present in store
        if (event.post_id && state.posts[event.post_id]) {
          return;
        }

        state.bumpPendingNewPosts('latest', 1);

        if (state.currentUser && state.currentUser.following_count > 0) {
          const cachedAuthor = event.author_id ? state.usersById[event.author_id] : undefined;
          if (!cachedAuthor || cachedAuthor.is_following !== false) {
            state.bumpPendingNewPosts('following', 1);
          }
        }
        return;
      }

      if (event.type === 'notification') {
        if (state.currentUser) {
          state.setUnreadNotifications(state.unreadNotifications + 1);
        }
        return;
      }

      if (event.type === 'post_deleted' && event.post_id) {
        state.removePost(event.post_id);
      }
    });

    return unsubscribe;
  }, []);

  return (
    <>
      <AppShell>
        <Routes>
          <Route path="/" element={<Navigate to="/home" replace />} />
          <Route path="/home" element={<HomePage />} />
          <Route path="/explore" element={<ExplorePage />} />
          <Route path="/search" element={<ExplorePage />} />
          <Route path="/notifications" element={<NotificationsPage />} />
          <Route path="/bookmarks" element={<BookmarksPage />} />
          <Route path="/settings" element={<SettingsPage />} />
          <Route path="/:handle/status/:id" element={<ThreadPage />} />
          <Route path="/post/:id" element={<ThreadPage />} />
          <Route path="/:handle/followers" element={<ProfilePage initialView="followers" />} />
          <Route path="/:handle/following" element={<ProfilePage initialView="following" />} />
          <Route path="/:handle" element={<ProfilePage />} />
          <Route path="*" element={<NotFoundPage />} />
        </Routes>
      </AppShell>

      {/* Global Portals & Overlays */}
      <AuthModal />
      <ComposeModal />
      <DisplayModal />
      <ShortcutsModal
        open={shortcutsModalOpen}
        onClose={() => setShortcutsModalOpen(false)}
      />
      {lightbox && (
        <LightboxModal
          media={lightbox.media}
          index={lightbox.index}
          onClose={closeLightbox}
        />
      )}
      <ToastContainer toasts={toasts} onDismiss={dismissToast} />
    </>
  );
}

export default function App() {
  return (
    <BrowserRouter>
      <AppContent />
    </BrowserRouter>
  );
}
