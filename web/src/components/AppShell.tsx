import {
  useEffect,
  useMemo,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from 'react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { formatFullCount } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { User } from '../types/api';
import { Avatar } from './Avatar';
import {
  BookmarksIcon,
  CloseIcon,
  ComposeIcon,
  DisplayIcon,
  DraftsIcon,
  ExploreIcon,
  HashIcon,
  HomeIcon,
  KeyboardIcon,
  ListsIcon,
  LogoutIcon,
  MessagesIcon,
  MoreHorizontalIcon,
  NotificationsIcon,
  ProfileIcon,
  SearchIcon,
  SettingsIcon,
  StarterPacksIcon,
  TersewireLogo,
} from './Icons';

export interface AppShellProps {
  children: ReactNode;
}

const SEARCH_HINTS = [
  { syntax: 'from:ada', label: 'Posts from a specific handle' },
  { syntax: '#systems', label: 'Posts with a hashtag' },
  { syntax: '"exact phrase"', label: 'Match an exact phrase' },
] as const;

/**
 * Exact X.com 3-column responsive shell for Tersewire:
 * - Left sticky sidebar (275px XL / 68–88px compact / mobile drawer + 53px bottom nav + 56px FAB)
 * - Center column (600px fixed with 1px side borders)
 * - Right sticky rail (350px desktop, hidden <1024px) with live Search popover, Active Tags, Keyboard Shortcuts
 * - Sticky bottom guest banner when logged out
 *
 * Minimal, strictly reverse-chronological navigation with zero account badges or bloat.
 */
export function AppShell({ children }: AppShellProps) {
  const location = useLocation();
  const navigate = useNavigate();

  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const unreadNotifications = useAppStore((s) => s.unreadNotifications);
  const unreadDMs = useAppStore((s) => s.unreadDMs);
  const pendingFollowing = useAppStore((s) => s.pendingNewPosts.following);
  const pendingLatest = useAppStore((s) => s.pendingNewPosts.latest);
  const activeTags = useAppStore((s) => s.activeTags);
  const displayModalOpen = useAppStore((s) => s.displayModalOpen);

  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const openCompose = useAppStore((s) => s.openCompose);
  const setDisplayModalOpen = useAppStore((s) => s.setDisplayModalOpen);
  const setShortcutsModalOpen = useAppStore((s) => s.setShortcutsModalOpen);
  const logout = useAppStore((s) => s.logout);

  const [accountMenuOpen, setAccountMenuOpen] = useState(false);
  const [mobileDrawerOpen, setMobileDrawerOpen] = useState(false);

  // Right-rail Search state
  const [searchQuery, setSearchQuery] = useState('');
  const [searchFocused, setSearchFocused] = useState(false);
  const [peopleResults, setPeopleResults] = useState<User[]>([]);
  const [searchingPeople, setSearchingPeople] = useState(false);

  const accountMenuRef = useRef<HTMLDivElement>(null);
  const searchBoxRef = useRef<HTMLDivElement>(null);
  const searchInputRef = useRef<HTMLInputElement>(null);

  const pathname = location.pathname;
  const isHomeActive = pathname === '/' || pathname === '/home';
  const isExploreActive = pathname.startsWith('/explore') || pathname.startsWith('/search');
  const isNotificationsActive = pathname.startsWith('/notifications');
  const isMessagesActive = pathname.startsWith('/messages');
  const isListsActive = pathname.startsWith('/lists');
  const isBookmarksActive = pathname.startsWith('/bookmarks');
  const isStarterPacksActive = pathname.startsWith('/starter-packs');
  const isDraftsActive = pathname.startsWith('/drafts');
  const isSettingsActive = pathname.startsWith('/settings');
  const isProfileActive = Boolean(
    currentUser &&
      pathname.toLowerCase().startsWith(`/${currentUser.handle.toLowerCase()}`) &&
      !pathname.includes('/status/'),
  );

  const showDMsNav = Boolean(currentUser) && config.enable_dms !== false;
  const guestBrowsingBlocked = !currentUser && config.allow_guest_browsing === false;
  const hideRightSearch =
    guestBrowsingBlocked || pathname.startsWith('/explore') || pathname.startsWith('/search');
  const effectivePendingLatest = config.enable_global_latest_tab !== false ? pendingLatest : 0;
  const hasPendingHomePosts = pendingFollowing + effectivePendingLatest > 0;
  const showGuestBanner = authChecked && !currentUser;

  const currentUserId = currentUser?.id ?? null;

  // Close menus/drawer on navigation
  useEffect(() => {
    setAccountMenuOpen(false);
    setMobileDrawerOpen(false);
    setSearchFocused(false);
  }, [pathname, location.search]);

  // Clear right-rail search state & menus on sign-in / sign-out transitions
  useEffect(() => {
    setSearchQuery('');
    setSearchFocused(false);
    setPeopleResults([]);
    setSearchingPeople(false);
    setAccountMenuOpen(false);
    setMobileDrawerOpen(false);
  }, [currentUserId]);

  // Close account popover & search popover on outside click
  useEffect(() => {
    if (!accountMenuOpen && !searchFocused) return;

    function handlePointerDown(event: MouseEvent) {
      const target = event.target as Node | null;
      if (accountMenuOpen && accountMenuRef.current && !accountMenuRef.current.contains(target)) {
        setAccountMenuOpen(false);
      }
      if (searchFocused && searchBoxRef.current && !searchBoxRef.current.contains(target)) {
        setSearchFocused(false);
      }
    }

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        if (accountMenuOpen) setAccountMenuOpen(false);
        if (searchFocused) {
          setSearchFocused(false);
          searchInputRef.current?.blur();
        }
      }
    }

    document.addEventListener('mousedown', handlePointerDown);
    window.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handlePointerDown);
      window.removeEventListener('keydown', handleKeyDown);
    };
  }, [accountMenuOpen, searchFocused]);

  // Lock body scroll and listen for Escape while mobile drawer is open
  useEffect(() => {
    if (!mobileDrawerOpen) return;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        setMobileDrawerOpen(false);
      }
    }

    window.addEventListener('keydown', handleKeyDown);
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener('keydown', handleKeyDown);
    };
  }, [mobileDrawerOpen]);

  // Debounced live people search for right-rail typeahead
  useEffect(() => {
    const trimmed = searchQuery.trim();
    if (!searchFocused || !trimmed || hideRightSearch || guestBrowsingBlocked) {
      setPeopleResults([]);
      setSearchingPeople(false);
      return;
    }

    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    const controller = new AbortController();
    setSearchingPeople(true);

    const timer = window.setTimeout(() => {
      const cleanQuery = trimmed.replace(/^[@#]/, '');
      if (!cleanQuery) {
        setPeopleResults([]);
        setSearchingPeople(false);
        return;
      }
      api
        .searchPeople(cleanQuery, undefined, 5, controller.signal)
        .then((page) => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setPeopleResults(page.items ?? []);
            setSearchingPeople(false);
          }
        })
        .catch(() => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setPeopleResults([]);
            setSearchingPeople(false);
          }
        });
    }, 200);

    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [searchQuery, searchFocused, hideRightSearch, guestBrowsingBlocked, currentUserId]);

  // Matching hashtags from store activeTags for right-rail typeahead
  const matchingTags = useMemo(() => {
    const trimmed = searchQuery.trim();
    if (!trimmed) return [];
    const normalized = trimmed.replace(/^#/, '').toLowerCase();
    if (!normalized) return activeTags.slice(0, 4);
    return activeTags
      .filter((item) => item.tag.toLowerCase().includes(normalized))
      .slice(0, 4);
  }, [searchQuery, activeTags]);

  function handleSearchSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const trimmed = searchQuery.trim();
    if (!trimmed) return;
    setSearchFocused(false);
    searchInputRef.current?.blur();
    navigate(`/search?q=${encodeURIComponent(trimmed)}`);
  }

  function handleProfileNavClick() {
    if (currentUser) {
      navigate(`/${currentUser.handle}`);
    } else {
      openAuthModal('login');
    }
  }

  async function handleLogout() {
    setAccountMenuOpen(false);
    setMobileDrawerOpen(false);
    await logout();
  }

  const unreadLabel = unreadNotifications > 99 ? '99+' : String(unreadNotifications);
  const unreadDMsLabel = unreadDMs > 99 ? '99+' : String(unreadDMs);

  return (
    <div className="tw-shell">
      {/* =====================================================================
       * Left Sticky Navigation Rail (Desktop XL 275px / Compact 68-88px)
       * ===================================================================== */}
      <header className="tw-left-rail">
        <div className="flex flex-col items-center pt-1 xl:items-start">
          {/* Brand Mark */}
          <Link
            to="/home"
            aria-label="Tersewire Home"
            className="mb-1 flex h-[48px] w-[48px] items-center justify-center rounded-full text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <TersewireLogo size={28} />
          </Link>

          {/* Primary Navigation */}
          <nav aria-label="Primary" className="flex w-full flex-col items-center gap-0.5 xl:items-start">
            <Link
              to="/home"
              title="Home"
              aria-current={isHomeActive ? 'page' : undefined}
              className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
            >
              <span className="relative inline-flex shrink-0">
                <HomeIcon size={26} active={isHomeActive} />
                {hasPendingHomePosts && (
                  <span
                    aria-label="New posts available"
                    className="absolute -right-[2px] -top-[2px] h-[7px] w-[7px] rounded-full bg-[var(--accent)]"
                  />
                )}
              </span>
              <span className={`hidden xl:inline ${isHomeActive ? 'font-bold' : 'font-normal'}`}>
                Home
              </span>
            </Link>

            <Link
              to="/explore"
              title="Explore"
              aria-current={isExploreActive ? 'page' : undefined}
              className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
            >
              <ExploreIcon size={26} active={isExploreActive} className="shrink-0" />
              <span className={`hidden xl:inline ${isExploreActive ? 'font-bold' : 'font-normal'}`}>
                Explore
              </span>
            </Link>

            <Link
              to="/notifications"
              title="Notifications"
              aria-current={isNotificationsActive ? 'page' : undefined}
              className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
            >
              <span className="relative inline-flex shrink-0">
                <NotificationsIcon size={26} active={isNotificationsActive} />
                {unreadNotifications > 0 && (
                  <span
                    aria-label={`${unreadNotifications} unread notifications`}
                    className="tw-nums absolute -right-[5px] -top-[5px] flex h-[18px] min-w-[18px] items-center justify-center rounded-full border-[1.5px] border-[var(--bg-primary)] bg-[var(--accent)] px-[4px] text-[11px] font-bold leading-none text-[var(--accent-text-on)]"
                  >
                    {unreadLabel}
                  </span>
                )}
              </span>
              <span
                className={`hidden xl:inline ${isNotificationsActive ? 'font-bold' : 'font-normal'}`}
              >
                Notifications
              </span>
            </Link>

            {showDMsNav && (
              <Link
                to="/messages"
                title="Messages"
                aria-current={isMessagesActive ? 'page' : undefined}
                className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
              >
                <span className="relative inline-flex shrink-0">
                  <MessagesIcon size={26} active={isMessagesActive} />
                  {unreadDMs > 0 && (
                    <span
                      aria-label={`${unreadDMs} unread messages`}
                      className="tw-nums absolute -right-[5px] -top-[5px] flex h-[18px] min-w-[18px] items-center justify-center rounded-full border-[1.5px] border-[var(--bg-primary)] bg-[var(--accent)] px-[4px] text-[11px] font-bold leading-none text-[var(--accent-text-on)]"
                    >
                      {unreadDMsLabel}
                    </span>
                  )}
                </span>
                <span
                  className={`hidden xl:inline ${isMessagesActive ? 'font-bold' : 'font-normal'}`}
                >
                  Messages
                </span>
              </Link>
            )}

            {currentUser && (
              <Link
                to="/lists"
                title="Lists"
                aria-current={isListsActive ? 'page' : undefined}
                className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
              >
                <ListsIcon size={26} active={isListsActive} className="shrink-0" />
                <span
                  className={`hidden xl:inline ${isListsActive ? 'font-bold' : 'font-normal'}`}
                >
                  Lists
                </span>
              </Link>
            )}

            <Link
              to="/bookmarks"
              title="Bookmarks"
              aria-current={isBookmarksActive ? 'page' : undefined}
              className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
            >
              <BookmarksIcon size={26} active={isBookmarksActive} className="shrink-0" />
              <span
                className={`hidden xl:inline ${isBookmarksActive ? 'font-bold' : 'font-normal'}`}
              >
                Bookmarks
              </span>
            </Link>

            <Link
              to="/starter-packs"
              title="Starter Packs"
              aria-current={isStarterPacksActive ? 'page' : undefined}
              className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
            >
              <StarterPacksIcon size={26} active={isStarterPacksActive} className="shrink-0" />
              <span
                className={`hidden xl:inline ${isStarterPacksActive ? 'font-bold' : 'font-normal'}`}
              >
                Starter Packs
              </span>
            </Link>

            {currentUser && (
              <Link
                to="/drafts"
                title="Drafts"
                aria-current={isDraftsActive ? 'page' : undefined}
                className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
              >
                <DraftsIcon size={26} active={isDraftsActive} className="shrink-0" />
                <span
                  className={`hidden xl:inline ${isDraftsActive ? 'font-bold' : 'font-normal'}`}
                >
                  Drafts
                </span>
              </Link>
            )}

            {currentUser ? (
              <Link
                to={`/${currentUser.handle}`}
                title="Profile"
                aria-current={isProfileActive ? 'page' : undefined}
                className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
              >
                <ProfileIcon size={26} active={isProfileActive} className="shrink-0" />
                <span
                  className={`hidden xl:inline ${isProfileActive ? 'font-bold' : 'font-normal'}`}
                >
                  Profile
                </span>
              </Link>
            ) : (
              <button
                type="button"
                title="Profile"
                onClick={handleProfileNavClick}
                className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full border-0 bg-transparent p-2.5 text-[20px] font-normal leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
              >
                <ProfileIcon size={26} className="shrink-0" />
                <span className="hidden xl:inline">Profile</span>
              </button>
            )}

            <button
              type="button"
              title="Display"
              aria-haspopup="dialog"
              onClick={() => setDisplayModalOpen(true)}
              className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full border-0 bg-transparent p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
            >
              <DisplayIcon size={26} active={displayModalOpen} className="shrink-0" />
              <span
                className={`hidden xl:inline ${displayModalOpen ? 'font-bold' : 'font-normal'}`}
              >
                Display
              </span>
            </button>

            <Link
              to="/settings"
              title="Settings"
              aria-current={isSettingsActive ? 'page' : undefined}
              className="group flex h-[46px] w-fit items-center gap-[20px] rounded-full p-2.5 text-[20px] leading-6 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:pr-6"
            >
              <SettingsIcon size={26} active={isSettingsActive} className="shrink-0" />
              <span
                className={`hidden xl:inline ${isSettingsActive ? 'font-bold' : 'font-normal'}`}
              >
                Settings
              </span>
            </Link>
          </nav>

          {/* Prominent Post CTA */}
          <button
            type="button"
            onClick={() => openCompose()}
            aria-label="Compose new post"
            className="mt-3 flex h-[50px] w-[50px] items-center justify-center rounded-full border-0 bg-[var(--accent)] text-[17px] font-bold leading-5 text-[var(--accent-text-on)] shadow-[0_4px_12px_rgba(0,0,0,0.2)] transition-colors hover:bg-[var(--accent-hover)] xl:h-[52px] xl:w-[233px]"
          >
            <ComposeIcon size={24} className="xl:hidden" />
            <span className="hidden xl:inline">Post</span>
          </button>
        </div>

        {/* Bottom Account Pill / Sign-in Pill */}
        <div
          ref={accountMenuRef}
          className={`relative my-3 w-full ${showGuestBanner ? 'mb-24' : ''}`}
        >
          {currentUser ? (
            <>
              {accountMenuOpen && (
                <div
                  role="menu"
                  aria-label="Account menu"
                  className="tw-popover tw-fade-in absolute bottom-[calc(100%+8px)] left-0 z-[var(--z-popover)] w-[280px] overflow-hidden rounded-[16px] py-2"
                >
                  <div className="border-b border-[var(--border-primary)] px-4 py-2.5">
                    <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                      {currentUser.display_name}
                    </div>
                    <div className="truncate text-[14px] leading-5 text-[var(--text-secondary)]">
                      @{currentUser.handle}
                    </div>
                  </div>
                  <button
                    type="button"
                    role="menuitem"
                    onClick={() => {
                      setAccountMenuOpen(false);
                      navigate('/settings');
                    }}
                    className="flex w-full items-center gap-3 border-0 bg-transparent px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <SettingsIcon size={18} />
                    <span>Settings</span>
                  </button>
                  <button
                    type="button"
                    role="menuitem"
                    onClick={() => {
                      setAccountMenuOpen(false);
                      setDisplayModalOpen(true);
                    }}
                    className="flex w-full items-center gap-3 border-0 bg-transparent px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <DisplayIcon size={18} />
                    <span>Display</span>
                  </button>
                  <div className="my-1 border-t border-[var(--border-primary)]" />
                  <button
                    type="button"
                    role="menuitem"
                    onClick={() => void handleLogout()}
                    className="flex w-full items-center gap-3 border-0 bg-transparent px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <LogoutIcon size={18} />
                    <span className="truncate">Log out @{currentUser.handle}</span>
                  </button>
                </div>
              )}

              <button
                type="button"
                onClick={() => setAccountMenuOpen((prev) => !prev)}
                aria-expanded={accountMenuOpen}
                aria-haspopup="menu"
                aria-label={`Account menu for @${currentUser.handle}`}
                className="flex w-full items-center justify-center gap-3 rounded-full border-0 bg-transparent p-2.5 text-left transition-colors hover:bg-[var(--bg-hover)] xl:justify-between xl:p-3"
              >
                <div className="flex min-w-0 items-center gap-3">
                  <Avatar user={currentUser} size={40} hoverOverlay={false} />
                  <div className="hidden min-w-0 xl:block">
                    <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                      {currentUser.display_name}
                    </div>
                    <div className="truncate text-[15px] leading-5 text-[var(--text-secondary)]">
                      @{currentUser.handle}
                    </div>
                  </div>
                </div>
                <MoreHorizontalIcon
                  size={19}
                  className="hidden shrink-0 text-[var(--text-primary)] xl:block"
                />
              </button>
            </>
          ) : (
            <div className="flex flex-col items-center gap-2 xl:items-stretch xl:px-1">
              <button
                type="button"
                onClick={() => openAuthModal('login')}
                aria-label="Sign in"
                className="flex h-[44px] w-[44px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] xl:w-full"
              >
                <ProfileIcon size={20} className="xl:hidden" />
                <span className="hidden xl:inline">Sign in</span>
              </button>
            </div>
          )}
        </div>
      </header>

      {/* =====================================================================
       * Center Column (600px max-width with 1px borders)
       * ===================================================================== */}
      <main
        className={`tw-main-col ${
          showGuestBanner ? 'pb-24 max-[687px]:pb-[calc(148px+env(safe-area-inset-bottom,0px))]' : ''
        }`}
      >
        {/* Mobile Top Bar (<688px only via .tw-mobile-header) */}
        <div className="tw-mobile-header">
          <button
            type="button"
            onClick={() => setMobileDrawerOpen(true)}
            aria-label="Open navigation menu"
            className="flex h-9 w-9 items-center justify-center rounded-full border-0 bg-transparent p-0 transition-colors hover:bg-[var(--bg-hover)]"
          >
            {currentUser ? (
              <Avatar user={currentUser} size={32} hoverOverlay={false} />
            ) : (
              <span className="flex h-8 w-8 items-center justify-center rounded-full border border-[var(--border-subtle)] text-[var(--text-primary)]">
                <ProfileIcon size={18} />
              </span>
            )}
          </button>

          <Link
            to="/home"
            aria-label="Tersewire Home"
            className="flex h-9 w-9 items-center justify-center rounded-full text-[var(--text-primary)]"
          >
            <TersewireLogo size={26} />
          </Link>

          <button
            type="button"
            onClick={() => setDisplayModalOpen(true)}
            aria-label="Display settings"
            className="flex h-9 w-9 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <DisplayIcon size={21} />
          </button>
        </div>

        {children}
      </main>

      {/* =====================================================================
       * Right Sticky Rail (350px desktop, hidden <1024px)
       * ===================================================================== */}
      <aside aria-label="Sidebar" className="tw-right-rail">
        <div className={`flex flex-col gap-4 ${showGuestBanner ? 'pb-24' : ''}`}>
          {/* Search Pill + Live Typeahead Popover (hidden on /explore & /search) */}
          {!hideRightSearch && (
            <div ref={searchBoxRef} className="relative pt-1">
              <form onSubmit={handleSearchSubmit} role="search">
                <div
                  className={`flex h-[44px] items-center gap-3 rounded-full border px-4 transition-colors ${
                    searchFocused
                      ? 'border-[var(--accent)] bg-[var(--bg-primary)]'
                      : 'border-transparent bg-[var(--bg-tertiary)]'
                  }`}
                >
                  <SearchIcon
                    size={18}
                    className={`shrink-0 ${
                      searchFocused ? 'text-[var(--accent)]' : 'text-[var(--text-secondary)]'
                    }`}
                  />
                  <input
                    ref={searchInputRef}
                    data-search-input="true"
                    type="search"
                    value={searchQuery}
                    onChange={(event) => setSearchQuery(event.target.value)}
                    onFocus={() => setSearchFocused(true)}
                    placeholder="Search"
                    aria-label="Search Tersewire"
                    autoComplete="off"
                    spellCheck={false}
                    className="w-full min-w-0 border-0 bg-transparent text-[15px] leading-5 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)] [&::-webkit-search-cancel-button]:hidden"
                  />
                  {searchQuery && (
                    <button
                      type="button"
                      onClick={() => {
                        setSearchQuery('');
                        searchInputRef.current?.focus();
                      }}
                      aria-label="Clear search"
                      className="flex h-[22px] w-[22px] shrink-0 items-center justify-center rounded-full border-0 bg-[var(--accent)] text-[var(--accent-text-on)] transition-opacity hover:opacity-90"
                    >
                      <CloseIcon size={13} />
                    </button>
                  )}
                </div>
              </form>

              {/* Typeahead Popover */}
              {searchFocused && (
                <div
                  role="listbox"
                  aria-label="Search suggestions"
                  className="tw-popover tw-fade-in absolute left-0 right-0 top-[calc(100%+6px)] z-[var(--z-popover)] max-h-[420px] overflow-y-auto rounded-[16px]"
                >
                  {searchQuery.trim() === '' ? (
                    <div className="p-4">
                      <p className="m-0 text-[14px] text-[var(--text-secondary)]">
                        Try searching for people, keywords, or hashtags
                      </p>
                      <div className="mt-3 flex flex-col gap-1">
                        {SEARCH_HINTS.map((hint) => (
                          <button
                            key={hint.syntax}
                            type="button"
                            onClick={() => {
                              setSearchQuery(hint.syntax);
                              searchInputRef.current?.focus();
                            }}
                            className="flex items-center justify-between rounded-[8px] border-0 bg-transparent px-2.5 py-2 text-left transition-colors hover:bg-[var(--bg-hover)]"
                          >
                            <code className="font-mono text-[13px] font-semibold text-[var(--accent)]">
                              {hint.syntax}
                            </code>
                            <span className="text-[12px] text-[var(--text-secondary)]">
                              {hint.label}
                            </span>
                          </button>
                        ))}
                      </div>
                    </div>
                  ) : (
                    <div className="py-1.5">
                      {/* Direct full-text query action */}
                      <button
                        type="button"
                        onClick={() => {
                          const q = searchQuery.trim();
                          setSearchFocused(false);
                          navigate(`/search?q=${encodeURIComponent(q)}`);
                        }}
                        className="flex w-full items-center gap-3 border-0 bg-transparent px-4 py-3 text-left text-[15px] leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                      >
                        <SearchIcon size={18} className="shrink-0 text-[var(--text-secondary)]" />
                        <span className="truncate">
                          Search for <span className="font-bold">&ldquo;{searchQuery.trim()}&rdquo;</span>
                        </span>
                      </button>

                      {/* Matching Hashtags */}
                      {matchingTags.length > 0 && (
                        <div className="border-t border-[var(--border-primary)] py-1">
                          {matchingTags.map((item) => (
                            <Link
                              key={item.tag}
                              to={`/search?q=${encodeURIComponent(`#${item.tag}`)}`}
                              onClick={() => setSearchFocused(false)}
                              className="flex items-center justify-between gap-3 px-4 py-2.5 transition-colors hover:bg-[var(--bg-hover)]"
                            >
                              <div className="flex min-w-0 items-center gap-2.5">
                                <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-[var(--bg-tertiary)] text-[var(--text-secondary)]">
                                  <HashIcon size={16} />
                                </span>
                                <span className="truncate text-[15px] font-bold text-[var(--text-primary)]">
                                  #{item.tag}
                                </span>
                              </div>
                              <span className="tw-nums shrink-0 text-[13px] text-[var(--text-secondary)]">
                                {formatFullCount(item.post_count)}{' '}
                                {item.post_count === 1 ? 'post' : 'posts'}
                              </span>
                            </Link>
                          ))}
                        </div>
                      )}

                      {/* Live Matching People */}
                      <div className="border-t border-[var(--border-primary)] py-1">
                        {searchingPeople && peopleResults.length === 0 ? (
                          <div className="px-4 py-3 text-[13px] text-[var(--text-secondary)]">
                            Searching people…
                          </div>
                        ) : peopleResults.length > 0 ? (
                          peopleResults.map((person) => (
                            <Link
                              key={person.id}
                              to={`/${person.handle}`}
                              onClick={() => setSearchFocused(false)}
                              className="flex items-center gap-3 px-4 py-2.5 transition-colors hover:bg-[var(--bg-hover)]"
                            >
                              <Avatar user={person} size={40} hoverOverlay={false} />
                              <div className="min-w-0 flex-1">
                                <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                                  {person.display_name}
                                </div>
                                <div className="truncate text-[14px] leading-5 text-[var(--text-secondary)]">
                                  @{person.handle}
                                </div>
                              </div>
                            </Link>
                          ))
                        ) : (
                          <div className="px-4 py-2.5 text-[13px] text-[var(--text-secondary)]">
                            No matching accounts
                          </div>
                        )}
                      </div>
                    </div>
                  )}
                </div>
              )}
            </div>
          )}

          {/* Active Tags Card */}
          {!guestBrowsingBlocked && (
            <section
              aria-labelledby="tw-rail-active-tags-heading"
              className="overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-primary)]"
            >
              <div className="px-4 pb-2 pt-3">
                <h2
                  id="tw-rail-active-tags-heading"
                  className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]"
                >
                  Active tags
                </h2>
                <p className="mb-0 mt-0.5 text-[13px] leading-4 text-[var(--text-secondary)]">
                  24h post counts · Unranked
                </p>
              </div>

              {activeTags.length > 0 ? (
                <ul className="m-0 list-none p-0">
                  {activeTags.slice(0, 6).map((item) => (
                    <li key={item.tag}>
                      <Link
                        to={`/search?q=${encodeURIComponent(`#${item.tag}`)}`}
                        className="block px-4 py-2.5 transition-colors hover:bg-[var(--bg-post-hover)]"
                      >
                        <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                          #{item.tag}
                        </div>
                        <div className="tw-nums mt-0.5 text-[13px] leading-4 text-[var(--text-secondary)]">
                          {formatFullCount(item.post_count)}{' '}
                          {item.post_count === 1 ? 'post' : 'posts'}
                        </div>
                      </Link>
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="m-0 px-4 py-3 text-[14px] leading-5 text-[var(--text-secondary)]">
                  No active tags in the last 24 hours.
                </p>
              )}

              <Link
                to="/explore"
                className="block px-4 py-3 text-[15px] leading-5 text-[var(--accent)] transition-colors hover:bg-[var(--bg-post-hover)]"
              >
                Show more
              </Link>
            </section>
          )}

          {/* Keyboard Shortcuts Card */}
          <section
            aria-labelledby="tw-rail-shortcuts-heading"
            className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-primary)] p-4"
          >
            <div className="flex items-center gap-2">
              <KeyboardIcon size={18} className="text-[var(--text-secondary)]" />
              <h2
                id="tw-rail-shortcuts-heading"
                className="m-0 text-[15px] font-bold leading-5 text-[var(--text-primary)]"
              >
                Keyboard shortcuts
              </h2>
            </div>

            <div className="mt-3 space-y-2 text-[13px] leading-4">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[var(--text-secondary)]">Navigate posts</span>
                <span className="flex items-center gap-1">
                  <kbd className="inline-flex h-[22px] min-w-[22px] items-center justify-center rounded-[5px] border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-1.5 font-mono text-[11px] font-bold text-[var(--text-primary)]">
                    j
                  </kbd>
                  <span className="text-[var(--text-secondary)]">/</span>
                  <kbd className="inline-flex h-[22px] min-w-[22px] items-center justify-center rounded-[5px] border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-1.5 font-mono text-[11px] font-bold text-[var(--text-primary)]">
                    k
                  </kbd>
                </span>
              </div>

              <div className="flex items-center justify-between gap-2">
                <span className="text-[var(--text-secondary)]">New post</span>
                <kbd className="inline-flex h-[22px] min-w-[22px] items-center justify-center rounded-[5px] border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-1.5 font-mono text-[11px] font-bold text-[var(--text-primary)]">
                  n
                </kbd>
              </div>

              <div className="flex items-center justify-between gap-2">
                <span className="text-[var(--text-secondary)]">Search</span>
                <kbd className="inline-flex h-[22px] min-w-[22px] items-center justify-center rounded-[5px] border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-1.5 font-mono text-[11px] font-bold text-[var(--text-primary)]">
                  /
                </kbd>
              </div>

              <div className="flex items-center justify-between gap-2">
                <span className="text-[var(--text-secondary)]">All shortcuts</span>
                <kbd className="inline-flex h-[22px] min-w-[22px] items-center justify-center rounded-[5px] border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-1.5 font-mono text-[11px] font-bold text-[var(--text-primary)]">
                  ?
                </kbd>
              </div>
            </div>

            <button
              type="button"
              onClick={() => setShortcutsModalOpen(true)}
              className="mt-3 border-0 bg-transparent p-0 text-[14px] font-medium leading-5 text-[var(--accent)] hover:underline"
            >
              All shortcuts
            </button>
          </section>

          {/* Minimal Anti-Bloat Footer */}
          <footer className="px-4 text-[13px] leading-[18px] text-[var(--text-secondary)]">
            Tersewire · Reverse-chronological · No algorithms · No badges · No bio links
          </footer>
        </div>
      </aside>

      {/* =====================================================================
       * Mobile Slide-Over Drawer (<688px)
       * ===================================================================== */}
      {mobileDrawerOpen && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label="Account navigation"
          onClick={() => setMobileDrawerOpen(false)}
          className="tw-fade-in fixed inset-0 z-[100] bg-[var(--bg-backdrop)] min-[688px]:hidden"
        >
          <div
            onClick={(event) => event.stopPropagation()}
            className="flex h-full w-[280px] max-w-[82vw] flex-col overflow-y-auto border-r border-[var(--border-primary)] bg-[var(--bg-primary)] shadow-[var(--shadow-popover)]"
          >
            <div className="flex items-center justify-between border-b border-[var(--border-primary)] px-4 py-3">
              <span className="text-[17px] font-bold text-[var(--text-primary)]">Account info</span>
              <button
                type="button"
                onClick={() => setMobileDrawerOpen(false)}
                aria-label="Close navigation menu"
                className="flex h-9 w-9 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
              >
                <CloseIcon size={20} />
              </button>
            </div>

            {currentUser ? (
              <div className="border-b border-[var(--border-primary)] p-4">
                <Link
                  to={`/${currentUser.handle}`}
                  onClick={() => setMobileDrawerOpen(false)}
                  className="inline-block"
                >
                  <Avatar user={currentUser} size={40} />
                </Link>
                <div className="mt-2 truncate text-[17px] font-bold leading-5 text-[var(--text-primary)]">
                  {currentUser.display_name}
                </div>
                <div className="truncate text-[14px] leading-5 text-[var(--text-secondary)]">
                  @{currentUser.handle}
                </div>
                <div className="tw-nums mt-3 flex items-center gap-4 text-[14px] leading-[18px]">
                  <Link
                    to={`/${currentUser.handle}/following`}
                    onClick={() => setMobileDrawerOpen(false)}
                    className="hover:underline"
                  >
                    <span className="font-bold text-[var(--text-primary)]">
                      {formatFullCount(currentUser.following_count)}
                    </span>{' '}
                    <span className="text-[var(--text-secondary)]">Following</span>
                  </Link>
                  <Link
                    to={`/${currentUser.handle}/followers`}
                    onClick={() => setMobileDrawerOpen(false)}
                    className="hover:underline"
                  >
                    <span className="font-bold text-[var(--text-primary)]">
                      {formatFullCount(currentUser.follower_count)}
                    </span>{' '}
                    <span className="text-[var(--text-secondary)]">Followers</span>
                  </Link>
                </div>
              </div>
            ) : (
              <div className="flex flex-col gap-2 border-b border-[var(--border-primary)] p-4">
                <p className="m-0 text-[15px] font-bold text-[var(--text-primary)]">
                  Join Tersewire
                </p>
                <p className="m-0 text-[13px] text-[var(--text-secondary)]">
                  Chronological posts. Zero algorithms.
                </p>
                <div className="mt-2 flex gap-2">
                  <button
                    type="button"
                    onClick={() => {
                      setMobileDrawerOpen(false);
                      openAuthModal('login');
                    }}
                    className="flex-1 rounded-full border border-[var(--border-subtle)] bg-transparent py-2 text-[14px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                  >
                    Log in
                  </button>
                  <button
                    type="button"
                    onClick={() => {
                      setMobileDrawerOpen(false);
                      openAuthModal('signup');
                    }}
                    className="flex-1 rounded-full border-0 bg-[var(--accent)] py-2 text-[14px] font-bold text-[var(--accent-text-on)] hover:bg-[var(--accent-hover)]"
                  >
                    Sign up
                  </button>
                </div>
              </div>
            )}

            <nav aria-label="Mobile menu" className="flex flex-col py-2">
              {currentUser && (
                <Link
                  to={`/${currentUser.handle}`}
                  onClick={() => setMobileDrawerOpen(false)}
                  className="flex items-center gap-4 px-4 py-3 text-[17px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                >
                  <ProfileIcon size={22} />
                  <span>Profile</span>
                </Link>
              )}

              {showDMsNav && (
                <Link
                  to="/messages"
                  onClick={() => setMobileDrawerOpen(false)}
                  className="flex items-center justify-between gap-4 px-4 py-3 text-[17px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                >
                  <span className="flex items-center gap-4">
                    <MessagesIcon size={22} />
                    <span>Messages</span>
                  </span>
                  {unreadDMs > 0 && (
                    <span className="tw-nums inline-flex h-[20px] min-w-[20px] items-center justify-center rounded-full bg-[var(--accent)] px-1.5 text-[11px] font-bold text-[var(--accent-text-on)]">
                      {unreadDMsLabel}
                    </span>
                  )}
                </Link>
              )}

              {currentUser && (
                <Link
                  to="/lists"
                  onClick={() => setMobileDrawerOpen(false)}
                  className="flex items-center gap-4 px-4 py-3 text-[17px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                >
                  <ListsIcon size={22} />
                  <span>Lists</span>
                </Link>
              )}

              <Link
                to="/bookmarks"
                onClick={() => setMobileDrawerOpen(false)}
                className="flex items-center gap-4 px-4 py-3 text-[17px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
              >
                <BookmarksIcon size={22} />
                <span>Bookmarks</span>
              </Link>

              <Link
                to="/starter-packs"
                onClick={() => setMobileDrawerOpen(false)}
                className="flex items-center gap-4 px-4 py-3 text-[17px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
              >
                <StarterPacksIcon size={22} />
                <span>Starter Packs</span>
              </Link>

              {currentUser && (
                <Link
                  to="/drafts"
                  onClick={() => setMobileDrawerOpen(false)}
                  className="flex items-center gap-4 px-4 py-3 text-[17px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                >
                  <DraftsIcon size={22} />
                  <span>Drafts</span>
                </Link>
              )}

              <button
                type="button"
                onClick={() => {
                  setMobileDrawerOpen(false);
                  setDisplayModalOpen(true);
                }}
                className="flex w-full items-center gap-4 border-0 bg-transparent px-4 py-3 text-left text-[17px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
              >
                <DisplayIcon size={22} />
                <span>Display</span>
              </button>

              <Link
                to="/settings"
                onClick={() => setMobileDrawerOpen(false)}
                className="flex items-center gap-4 px-4 py-3 text-[17px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
              >
                <SettingsIcon size={22} />
                <span>Settings</span>
              </Link>

              {currentUser && (
                <>
                  <div className="my-2 border-t border-[var(--border-primary)]" />
                  <button
                    type="button"
                    onClick={() => void handleLogout()}
                    className="flex w-full items-center gap-4 border-0 bg-transparent px-4 py-3 text-left text-[16px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                  >
                    <LogoutIcon size={20} />
                    <span>Log out</span>
                  </button>
                </>
              )}
            </nav>
          </div>
        </div>
      )}

      {/* =====================================================================
       * Mobile Fixed Bottom Navigation Bar (<688px) & Compose FAB
       * ===================================================================== */}
      <nav aria-label="Mobile navigation" className="tw-mobile-bottom-nav">
        <Link
          to="/home"
          aria-label="Home"
          aria-current={isHomeActive ? 'page' : undefined}
          className="relative flex h-full flex-1 items-center justify-center text-[var(--text-primary)]"
        >
          <span className="relative inline-flex">
            <HomeIcon size={26} active={isHomeActive} />
            {hasPendingHomePosts && (
              <span className="absolute -right-[2px] -top-[2px] h-[7px] w-[7px] rounded-full bg-[var(--accent)]" />
            )}
          </span>
        </Link>

        <Link
          to="/explore"
          aria-label="Explore"
          aria-current={isExploreActive ? 'page' : undefined}
          className="flex h-full flex-1 items-center justify-center text-[var(--text-primary)]"
        >
          <ExploreIcon size={26} active={isExploreActive} />
        </Link>

        <Link
          to="/notifications"
          aria-label="Notifications"
          aria-current={isNotificationsActive ? 'page' : undefined}
          className="flex h-full flex-1 items-center justify-center text-[var(--text-primary)]"
        >
          <span className="relative inline-flex">
            <NotificationsIcon size={26} active={isNotificationsActive} />
            {unreadNotifications > 0 && (
              <span className="tw-nums absolute -right-[5px] -top-[5px] flex h-[18px] min-w-[18px] items-center justify-center rounded-full border-[1.5px] border-[var(--bg-primary)] bg-[var(--accent)] px-[4px] text-[11px] font-bold leading-none text-[var(--accent-text-on)]">
                {unreadLabel}
              </span>
            )}
          </span>
        </Link>

        {showDMsNav ? (
          <Link
            to="/messages"
            aria-label="Messages"
            aria-current={isMessagesActive ? 'page' : undefined}
            className="flex h-full flex-1 items-center justify-center text-[var(--text-primary)]"
          >
            <span className="relative inline-flex">
              <MessagesIcon size={26} active={isMessagesActive} />
              {unreadDMs > 0 && (
                <span className="tw-nums absolute -right-[5px] -top-[5px] flex h-[18px] min-w-[18px] items-center justify-center rounded-full border-[1.5px] border-[var(--bg-primary)] bg-[var(--accent)] px-[4px] text-[11px] font-bold leading-none text-[var(--accent-text-on)]">
                  {unreadDMsLabel}
                </span>
              )}
            </span>
          </Link>
        ) : (
          <Link
            to="/bookmarks"
            aria-label="Bookmarks"
            aria-current={isBookmarksActive ? 'page' : undefined}
            className="flex h-full flex-1 items-center justify-center text-[var(--text-primary)]"
          >
            <BookmarksIcon size={26} active={isBookmarksActive} />
          </Link>
        )}
      </nav>

      {/* Mobile Compose FAB */}
      {!isMessagesActive && (
        <button
          type="button"
          onClick={() => openCompose()}
          aria-label="Compose new post"
          style={
            showGuestBanner
              ? { bottom: 'calc(136px + env(safe-area-inset-bottom, 0px))' }
              : undefined
          }
          className="tw-compose-fab border-0"
        >
          <ComposeIcon size={24} />
        </button>
      )}

      {/* =====================================================================
       * Sticky Bottom Guest Banner (when authChecked && !currentUser)
       * ===================================================================== */}
      {showGuestBanner && (
        <div
          role="region"
          aria-label="Sign in prompt"
          className="fixed inset-x-0 bottom-0 z-30 bg-[var(--accent)] text-[var(--accent-text-on)] shadow-[0_-2px_14px_rgba(0,0,0,0.3)] max-[687px]:bottom-[calc(var(--mobile-nav-height)+env(safe-area-inset-bottom,0px))]"
        >
          <div className="mx-auto flex max-w-[1265px] items-center justify-between gap-4 px-4 py-3 xl:pl-[285px]">
            <div className="min-w-0">
              <div className="truncate text-[16px] font-extrabold leading-5 sm:text-[20px] sm:leading-6">
                Chronological posts. Zero algorithms.
              </div>
              <div className="hidden text-[14px] leading-5 opacity-90 sm:block">
                Sign in to post, reply, follow, and bookmark on Tersewire.
              </div>
            </div>

            <div className="flex shrink-0 items-center gap-2.5">
              <button
                type="button"
                onClick={() => openAuthModal('login')}
                className="h-[36px] rounded-full border border-current/60 bg-transparent px-4 text-[14px] font-bold leading-none text-current transition-colors hover:bg-black/10"
              >
                Log in
              </button>
              <button
                type="button"
                onClick={() => openAuthModal('signup')}
                className="h-[36px] rounded-full border-0 bg-white px-4 text-[14px] font-bold leading-none text-[#0f1419] transition-colors hover:bg-white/90"
              >
                Sign up
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
