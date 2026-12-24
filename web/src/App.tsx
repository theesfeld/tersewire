import { lazy, Suspense, useEffect } from 'react';
import { BrowserRouter, Link, Navigate, Route, Routes, useLocation } from 'react-router-dom';
import { subscribeToStream, timelineStream } from './api/stream';
import { AppShell } from './components/AppShell';
import { AuthModal } from './components/AuthModal';
import { BrandMascot } from './components/BrandAssets';
import { ComposeModal } from './components/ComposeModal';
import { DisplayModal } from './components/DisplayModal';
import { LightboxModal } from './components/LightboxModal';
import { ReportModal } from './components/ReportModal';
import { ShortcutsModal } from './components/ShortcutsModal';
import { ToastContainer } from './components/ToastContainer';
import { useKeyboardShortcuts } from './hooks/useKeyboardShortcuts';
import { getBasePath, withBasePath } from './lib/basePath';
import { HomePage } from './pages/HomePage';
import { useAppStore } from './store/useAppStore';

const BookmarksPage = lazy(() =>
  import('./pages/BookmarksPage').then((m) => ({ default: m.BookmarksPage })),
);
const ExplorePage = lazy(() =>
  import('./pages/ExplorePage').then((m) => ({ default: m.ExplorePage })),
);
const NotificationsPage = lazy(() =>
  import('./pages/NotificationsPage').then((m) => ({ default: m.NotificationsPage })),
);
const ThreadPage = lazy(() =>
  import('./pages/ThreadPage').then((m) => ({ default: m.ThreadPage })),
);
const SetupPage = lazy(() => import('./pages/SetupPage').then((m) => ({ default: m.SetupPage })));
const AdminPage = lazy(() => import('./pages/AdminPage').then((m) => ({ default: m.AdminPage })));
const ProfilePage = lazy(() =>
  import('./pages/ProfilePage').then((m) => ({ default: m.ProfilePage })),
);
const SettingsPage = lazy(() =>
  import('./pages/SettingsPage').then((m) => ({ default: m.SettingsPage })),
);
const WelcomePage = lazy(() =>
  import('./pages/WelcomePage').then((m) => ({ default: m.WelcomePage })),
);
const RulesPage = lazy(() => import('./pages/RulesPage').then((m) => ({ default: m.RulesPage })));
const MessagesPage = lazy(() =>
  import('./pages/MessagesPage').then((m) => ({ default: m.MessagesPage })),
);
const ListsPage = lazy(() => import('./pages/ListsPage').then((m) => ({ default: m.ListsPage })));
const StarterPacksPage = lazy(() =>
  import('./pages/StarterPacksPage').then((m) => ({ default: m.StarterPacksPage })),
);
const DraftsPage = lazy(() =>
  import('./pages/DraftsPage').then((m) => ({ default: m.DraftsPage })),
);

const GUEST_ALLOWED_PATHS = new Set<string>(['/', '/rules', '/setup', '/admin', '/settings']);

function normalizePathname(pathname: string): string {
  if (pathname.length > 1 && pathname.endsWith('/')) {
    return pathname.replace(/\/+$/, '');
  }
  return pathname;
}

function isGuestAllowedPath(pathname: string): boolean {
  return GUEST_ALLOWED_PATHS.has(normalizePathname(pathname));
}

function RouteFallback() {
  return (
    <div className="flex min-h-[50dvh] flex-1 items-center justify-center">
      <div className="h-7 w-7 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]" />
    </div>
  );
}

function NotFoundPage() {
  return (
    <div className="mx-auto flex max-w-[380px] flex-1 flex-col items-start justify-center px-6 py-16">
      <BrandMascot size={108} className="mb-5" />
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
  const location = useLocation();
  const bootstrap = useAppStore((s) => s.bootstrap);
  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const shortcutsModalOpen = useAppStore((s) => s.shortcutsModalOpen);
  const setShortcutsModalOpen = useAppStore((s) => s.setShortcutsModalOpen);
  const lightbox = useAppStore((s) => s.lightbox);
  const closeLightbox = useAppStore((s) => s.closeLightbox);
  const toasts = useAppStore((s) => s.toasts);
  const dismissToast = useAppStore((s) => s.dismissToast);

  const normalizedPath = normalizePathname(location.pathname);
  const isSetupRoute = normalizedPath === '/setup';
  const isRootRoute = normalizedPath === '/';
  const isRulesRoute = normalizedPath === '/rules';

  // Register global X-style keyboard shortcuts inside Router context
  useKeyboardShortcuts();

  // Bootstrap server config, current user session, active tags, and unread notification count
  useEffect(() => {
    void bootstrap();
  }, [bootstrap]);

  // Keep document.title synced with live instance name
  useEffect(() => {
    document.title = config.name?.trim() || 'Tersewire';
  }, [config.name]);

  // If visitor arrives with ?invite=<code> while logged out on a configured instance, open Sign Up
  useEffect(() => {
    if (!authChecked || !config.setup_completed || currentUser || isSetupRoute) return;
    const params = new URLSearchParams(location.search);
    if (params.get('invite')?.trim()) {
      openAuthModal('signup');
    }
  }, [authChecked, config.setup_completed, currentUser, isSetupRoute, location.search, openAuthModal]);

  const isAuthenticated = Boolean(currentUser);

  // Connect live SSE stream for new posts, notifications, and post deletions
  useEffect(() => {
    if (
      !authChecked ||
      isSetupRoute ||
      !config.setup_completed ||
      (!isAuthenticated && config.allow_guest_browsing === false)
    ) {
      timelineStream.disconnect();
      return;
    }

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

        if (state.config.enable_global_latest_tab !== false) {
          state.bumpPendingNewPosts('latest', 1);
        }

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

      if (event.type === 'dm_message') {
        if (state.currentUser) {
          if (window.location.pathname !== withBasePath('/messages')) {
            state.setUnreadDMs(state.unreadDMs + 1);
          }
          window.dispatchEvent(new CustomEvent('tersewire:dm_message', { detail: event }));
        }
        return;
      }

      if (event.type === 'post_deleted' && event.post_id) {
        state.removePost(event.post_id);
      }
    });

    return unsubscribe;
  }, [
    isSetupRoute,
    authChecked,
    config.setup_completed,
    config.allow_guest_browsing,
    isAuthenticated,
  ]);

  // Redirect any non-/setup route to /setup when instance setup is incomplete
  if (authChecked && config.setup_completed === false && !isSetupRoute) {
    return <Navigate to="/setup" replace />;
  }

  // Standalone /setup route without AppShell chrome
  if (isSetupRoute) {
    return (
      <>
        <Suspense fallback={<RouteFallback />}>
          <Routes>
            <Route path="/setup" element={<SetupPage />} />
          </Routes>
        </Suspense>
        <ToastContainer toasts={toasts} onDismiss={dismissToast} />
      </>
    );
  }

  // Wait for bootstrap auth + config check before mounting non-/setup routes so private instances
  // never flash or trigger logged-out ProfilePage/ThreadPage/ExplorePage fetches prior to redirect
  if (!authChecked) {
    return (
      <div className="flex min-h-[100dvh] items-center justify-center bg-[var(--bg-primary)]">
        <RouteFallback />
      </div>
    );
  }

  // Enforce guest-browsing gate on all non-allowlisted routes when guests are disallowed
  if (
    !currentUser &&
    config.allow_guest_browsing === false &&
    !isGuestAllowedPath(normalizedPath)
  ) {
    const invite = new URLSearchParams(location.search).get('invite')?.trim();
    return <Navigate to={invite ? `/?invite=${encodeURIComponent(invite)}` : '/'} replace />;
  }

  // Root `/` renders standalone full-bleed WelcomePage when logged out, or /home when logged in
  if (isRootRoute) {
    if (currentUser) {
      return <Navigate to="/home" replace />;
    }
    return (
      <>
        <Suspense
          fallback={
            <div className="flex min-h-[100dvh] items-center justify-center bg-[var(--bg-primary)]">
              <RouteFallback />
            </div>
          }
        >
          <WelcomePage />
        </Suspense>
        <AuthModal />
        <DisplayModal />
        <ToastContainer toasts={toasts} onDismiss={dismissToast} />
      </>
    );
  }

  // Standalone clean `/rules` view when visiting as guest (inside AppShell when signed in)
  if (isRulesRoute && !currentUser) {
    return (
      <>
        <Suspense
          fallback={
            <div className="flex min-h-[100dvh] items-center justify-center bg-[var(--bg-primary)]">
              <RouteFallback />
            </div>
          }
        >
          <RulesPage />
        </Suspense>
        <AuthModal />
        <DisplayModal />
        <ToastContainer toasts={toasts} onDismiss={dismissToast} />
      </>
    );
  }

  return (
    <>
      <AppShell>
        <Suspense fallback={<RouteFallback />}>
          <Routes>
            <Route path="/" element={<Navigate to="/home" replace />} />
            <Route path="/home" element={<HomePage />} />
            <Route path="/explore" element={<ExplorePage />} />
            <Route path="/search" element={<ExplorePage />} />
            <Route path="/notifications" element={<NotificationsPage />} />
            <Route path="/messages" element={<MessagesPage />} />
            <Route path="/lists" element={<ListsPage />} />
            <Route path="/lists/:id" element={<ListsPage />} />
            <Route path="/starter-packs" element={<StarterPacksPage />} />
            <Route path="/starter-packs/:slug" element={<StarterPacksPage />} />
            <Route path="/drafts" element={<DraftsPage />} />
            <Route path="/bookmarks" element={<BookmarksPage />} />
            <Route path="/rules" element={<RulesPage />} />
            <Route path="/settings" element={<SettingsPage />} />
            <Route path="/admin" element={<AdminPage />} />
            <Route path="/:handle/status/:id" element={<ThreadPage />} />
            <Route path="/post/:id" element={<ThreadPage />} />
            <Route path="/:handle/followers" element={<ProfilePage initialView="followers" />} />
            <Route path="/:handle/following" element={<ProfilePage initialView="following" />} />
            <Route path="/:handle" element={<ProfilePage />} />
            <Route path="*" element={<NotFoundPage />} />
          </Routes>
        </Suspense>
      </AppShell>

      {/* Global Portals & Overlays */}
      <AuthModal />
      <ComposeModal />
      <ReportModal />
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
    <BrowserRouter basename={getBasePath() || undefined}>
      <AppContent />
    </BrowserRouter>
  );
}
