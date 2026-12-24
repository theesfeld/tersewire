import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { api, isAPIError, type ProfileTab } from '../api/client';
import { Avatar } from '../components/Avatar';
import { POST_CREATED_EVENT } from '../components/ComposeModal';
import { EditProfileModal } from '../components/EditProfileModal';
import {
  AlertCircleIcon,
  ArrowLeftIcon,
  BlockIcon,
  CalendarIcon,
  LinkIcon,
  LocationPinIcon,
  MoreHorizontalIcon,
  MuteIcon,
} from '../components/Icons';
import { PostCard } from '../components/PostCard';
import { BioRichText } from '../components/RichText';
import { PostSkeletonList, ProfileSkeleton, UserRowSkeletonList } from '../components/Skeleton';
import { UserRow } from '../components/UserRow';
import { resolveAssetUrl, withBasePath } from '../lib/basePath';
import { formatFullCount, formatJoinedDate, generateBannerStyle } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { Media, Post, User } from '../types/api';

export interface ProfilePageProps {
  initialView?: 'profile' | 'followers' | 'following';
}

const PROFILE_TABS: ReadonlyArray<{ key: ProfileTab; label: string }> = [
  { key: 'posts', label: 'Posts' },
  { key: 'replies', label: 'Replies' },
  { key: 'media', label: 'Media' },
  { key: 'likes', label: 'Likes' },
];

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

async function copyProfileUrl(url: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(url);
      return true;
    } catch {
      // fallback below
    }
  }
  if (typeof document === 'undefined') return false;
  try {
    const textarea = document.createElement('textarea');
    textarea.value = url;
    textarea.setAttribute('readonly', '');
    textarea.style.position = 'fixed';
    textarea.style.opacity = '0';
    document.body.appendChild(textarea);
    textarea.select();
    const ok = document.execCommand('copy');
    document.body.removeChild(textarea);
    return ok;
  } catch {
    return false;
  }
}

function LockInlineIcon({ size = 16, className }: { size?: number; className?: string }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-label="Protected account"
      className={className}
    >
      <rect
        x="5"
        y="10.5"
        width="14"
        height="10"
        rx="2"
        stroke="currentColor"
        strokeWidth={1.9}
      />
      <path
        d="M8.5 10.5V7.75a3.5 3.5 0 1 1 7 0v2.75"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinecap="round"
      />
    </svg>
  );
}

function EnvelopeInlineIcon({ size = 18, className }: { size?: number; className?: string }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className={className}
    >
      <rect
        x="3"
        y="5.25"
        width="18"
        height="13.5"
        rx="2"
        stroke="currentColor"
        strokeWidth={1.85}
      />
      <path
        d="m4 6.5 8 6.25 8-6.25"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function RSSInlineIcon({ size = 17, className }: { size?: number; className?: string }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className={className}
    >
      <circle cx="6.25" cy="17.75" r="1.75" fill="currentColor" />
      <path
        d="M4.5 11.25a8.25 8.25 0 0 1 8.25 8.25M4.5 5.25a14.25 14.25 0 0 1 14.25 14.25"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinecap="round"
      />
    </svg>
  );
}

function GlobeInlineIcon({ size = 16, className }: { size?: number; className?: string }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className={className}
    >
      <circle cx="12" cy="12" r="8.5" stroke="currentColor" strokeWidth={1.75} />
      <path
        d="M3.75 12h16.5M12 3.5c2.25 2.4 3.5 5.4 3.5 8.5s-1.25 6.1-3.5 8.5c-2.25-2.4-3.5-5.4-3.5-8.5s1.25-6.1 3.5-8.5Z"
        stroke="currentColor"
        strokeWidth={1.6}
      />
    </svg>
  );
}

/**
 * Profile Page (`/:handle`, `/:handle/followers`, `/:handle/following`)
 * - ZERO verification badges/checkmarks, ZERO Website/URL row, ZERO bio linkification.
 * - Protected account padlock, Requested follow state, optional muted monochrome origin_country
 *   (ONLY when superadmin enables show_account_country_tag), Message button, and RSS link.
 * - Four chronological tabs: Posts | Replies | Media (3-column square grid) | Likes.
 * - Followers & Following sub-views with tabs + UserRow lists.
 */
export function ProfilePage({ initialView = 'profile' }: ProfilePageProps) {
  const { handle: rawHandle } = useParams<{ handle: string }>();
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  const handle = (rawHandle ?? '').trim();
  const handleLower = handle.toLowerCase();

  return (
    <ProfilePageContent
      key={`${handleLower}:${currentUserId ?? 'guest'}`}
      handle={handle}
      handleLower={handleLower}
      initialView={initialView}
    />
  );
}

interface ProfilePageContentProps {
  handle: string;
  handleLower: string;
  initialView: 'profile' | 'followers' | 'following';
}

function ProfilePageContent({ handle, handleLower, initialView }: ProfilePageContentProps) {
  const navigate = useNavigate();

  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const storeUser = useAppStore((s) => s.usersByHandle[handleLower]);
  const postsById = useAppStore((s) => s.posts);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const upsertPosts = useAppStore((s) => s.upsertPosts);
  const toggleFollow = useAppStore((s) => s.toggleFollow);
  const toggleMute = useAppStore((s) => s.toggleMute);
  const toggleBlock = useAppStore((s) => s.toggleBlock);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const openLightbox = useAppStore((s) => s.openLightbox);
  const openReportModal = useAppStore((s) => s.openReportModal);
  const addToast = useAppStore((s) => s.addToast);

  // Profile metadata state
  const [fetchedUser, setFetchedUser] = useState<User | null>(null);
  const [loadingUser, setLoadingUser] = useState(true);
  const [userNotFound, setUserNotFound] = useState(false);
  const [userError, setUserError] = useState<string | null>(null);

  // Interactive UI controls
  const [activeTab, setActiveTab] = useState<ProfileTab>('posts');
  const [editModalOpen, setEditModalOpen] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);
  const [hoveringFollow, setHoveringFollow] = useState(false);
  const [hoveringRequested, setHoveringRequested] = useState(false);
  const [hoveringBlock, setHoveringBlock] = useState(false);

  // Profile posts feed state
  const [postIds, setPostIds] = useState<string[]>([]);
  const [postCursor, setPostCursor] = useState<string | undefined>(undefined);
  const [postHasMore, setPostHasMore] = useState(false);
  const [loadingPosts, setLoadingPosts] = useState(false);
  const [loadingMorePosts, setLoadingMorePosts] = useState(false);
  const [postError, setPostError] = useState<string | null>(null);

  // Followers / Following sub-view state
  const [relationUsers, setRelationUsers] = useState<User[]>([]);
  const [relationCursor, setRelationCursor] = useState<string | undefined>(undefined);
  const [relationHasMore, setRelationHasMore] = useState(false);
  const [loadingRelations, setLoadingRelations] = useState(false);
  const [loadingMoreRelations, setLoadingMoreRelations] = useState(false);
  const [relationError, setRelationError] = useState<string | null>(null);

  const menuRef = useRef<HTMLDivElement>(null);
  const sentinelRef = useRef<HTMLDivElement>(null);
  const postReqIdRef = useRef(0);
  const relationReqIdRef = useRef(0);

  const matchingFetchedUser =
    fetchedUser && fetchedUser.handle.toLowerCase() === handleLower ? fetchedUser : null;
  const profileUser = storeUser ?? matchingFetchedUser;
  const currentUserId = currentUser?.id ?? null;
  const profileUserId = profileUser?.id ?? null;
  const profileUserHandle = profileUser?.handle ?? null;
  const isOwnProfile = Boolean(currentUserId && profileUserId && currentUserId === profileUserId);
  const isBlocking = Boolean(profileUser?.is_blocking && !isOwnProfile);
  const isSubView = initialView === 'followers' || initialView === 'following';

  // Outside click / Escape dismissal for ··· profile menu
  useEffect(() => {
    if (!menuOpen) return;

    function handleMouseDown(event: MouseEvent) {
      if (menuRef.current && !menuRef.current.contains(event.target as Node)) {
        setMenuOpen(false);
      }
    }

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        setMenuOpen(false);
      }
    }

    document.addEventListener('mousedown', handleMouseDown);
    window.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handleMouseDown);
      window.removeEventListener('keydown', handleKeyDown);
    };
  }, [menuOpen]);

  // Fetch user profile
  const loadProfile = useCallback(
    async (targetHandle: string, signal?: AbortSignal) => {
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      if (!targetHandle) {
        setFetchedUser(null);
        setUserNotFound(true);
        setLoadingUser(false);
        return;
      }

      setLoadingUser(true);
      setUserNotFound(false);
      setUserError(null);

      try {
        const { user } = await api.getUser(targetHandle, signal);
        if (signal?.aborted || (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) {
          return;
        }
        upsertUsers([user], true);
        setFetchedUser(user);
      } catch (err) {
        if (signal?.aborted || (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) {
          return;
        }
        if (isAPIError(err) && err.status === 404) {
          setUserNotFound(true);
          setFetchedUser(null);
        } else {
          setFetchedUser(null);
          setUserError(isAPIError(err) ? err.message : 'Could not load profile.');
        }
      } finally {
        if (
          !signal?.aborted &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          setLoadingUser(false);
        }
      }
    },
    [upsertUsers],
  );

  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId && config.allow_guest_browsing === false) return;
    const controller = new AbortController();
    void loadProfile(handle, controller.signal);
    return () => controller.abort();
  }, [authChecked, config.allow_guest_browsing, handle, currentUserId, loadProfile]);

  // Fetch profile tab posts
  const fetchUserPosts = useCallback(
    async (
      targetHandle: string,
      tab: ProfileTab,
      mode: 'initial' | 'more',
      cursor?: string,
      signal?: AbortSignal,
    ) => {
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      const reqId = ++postReqIdRef.current;
      if (mode === 'initial') {
        setPostIds([]);
        setPostCursor(undefined);
        setPostHasMore(false);
        setLoadingPosts(true);
        setLoadingMorePosts(false);
        setPostError(null);
      } else {
        setLoadingMorePosts(true);
      }

      try {
        const page = await api.getUserPosts(targetHandle, tab, cursor, 20, signal);
        if (
          signal?.aborted ||
          reqId !== postReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }

        const items = page.items ?? [];
        upsertPosts(items);
        const ids = items.map((p) => p.id);

        if (mode === 'initial') {
          setPostIds(ids);
        } else {
          setPostIds((prev) => mergeUniqueIds(prev, ids));
        }
        setPostCursor(page.next_cursor);
        setPostHasMore(Boolean(page.has_more && page.next_cursor));
        setPostError(null);
      } catch (err) {
        if (
          signal?.aborted ||
          reqId !== postReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setPostError(isAPIError(err) ? err.message : 'Could not load posts.');
      } finally {
        if (
          !signal?.aborted &&
          reqId === postReqIdRef.current &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          setLoadingPosts(false);
          setLoadingMorePosts(false);
        }
      }
    },
    [upsertPosts],
  );

  // Fetch followers / following list
  const fetchRelations = useCallback(
    async (
      targetHandle: string,
      kind: 'followers' | 'following',
      mode: 'initial' | 'more',
      cursor?: string,
      signal?: AbortSignal,
    ) => {
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      const reqId = ++relationReqIdRef.current;
      if (mode === 'initial') {
        setRelationUsers([]);
        setRelationCursor(undefined);
        setRelationHasMore(false);
        setLoadingRelations(true);
        setLoadingMoreRelations(false);
        setRelationError(null);
      } else {
        setLoadingMoreRelations(true);
      }

      try {
        const page =
          kind === 'followers'
            ? await api.getFollowers(targetHandle, cursor, 25, signal)
            : await api.getFollowing(targetHandle, cursor, 25, signal);

        if (
          signal?.aborted ||
          reqId !== relationReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }

        const items = page.items ?? [];
        upsertUsers(items);

        if (mode === 'initial') {
          setRelationUsers(items);
        } else {
          setRelationUsers((prev) => {
            const seen = new Set(prev.map((u) => u.id));
            return [...prev, ...items.filter((u) => !seen.has(u.id))];
          });
        }
        setRelationCursor(page.next_cursor);
        setRelationHasMore(Boolean(page.has_more && page.next_cursor));
        setRelationError(null);
      } catch (err) {
        if (
          signal?.aborted ||
          reqId !== relationReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setRelationError(isAPIError(err) ? err.message : `Could not load ${kind}.`);
      } finally {
        if (
          !signal?.aborted &&
          reqId === relationReqIdRef.current &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          setLoadingRelations(false);
          setLoadingMoreRelations(false);
        }
      }
    },
    [upsertUsers],
  );

  // Trigger posts or followers/following load
  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId && config.allow_guest_browsing === false) return;
    if (!profileUserId || !profileUserHandle || userNotFound) return;

    const controller = new AbortController();
    if (isSubView) {
      void fetchRelations(profileUserHandle, initialView, 'initial', undefined, controller.signal);
    } else if (!isBlocking) {
      void fetchUserPosts(profileUserHandle, activeTab, 'initial', undefined, controller.signal);
    } else {
      postReqIdRef.current += 1;
      setPostIds([]);
      setPostHasMore(false);
      setPostCursor(undefined);
    }

    return () => controller.abort();
  }, [
    authChecked,
    currentUserId,
    config.allow_guest_browsing,
    profileUserId,
    profileUserHandle,
    isSubView,
    initialView,
    isBlocking,
    activeTab,
    userNotFound,
    fetchRelations,
    fetchUserPosts,
  ]);

  // Prepend newly authored posts when viewing own profile Posts tab
  useEffect(() => {
    if (!isOwnProfile || isSubView || activeTab !== 'posts') return;

    function handlePostCreated(event: Event) {
      const custom = event as CustomEvent<Post>;
      const created = custom.detail;
      if (created && !created.in_reply_to_post_id) {
        setPostIds((prev) => mergeUniqueIds([created.id], prev));
      }
    }

    window.addEventListener(POST_CREATED_EVENT, handlePostCreated);
    return () => window.removeEventListener(POST_CREATED_EVENT, handlePostCreated);
  }, [isOwnProfile, isSubView, activeTab]);

  // Infinite scroll sentinel
  useEffect(() => {
    const sentinel = sentinelRef.current;
    if (!sentinel || !profileUserHandle) return;

    if (isSubView) {
      if (!relationHasMore || loadingRelations || loadingMoreRelations || !relationCursor) return;
      const observer = new IntersectionObserver(
        (entries) => {
          if (entries.some((e) => e.isIntersecting)) {
            void fetchRelations(profileUserHandle, initialView, 'more', relationCursor);
          }
        },
        { rootMargin: '320px 0px' },
      );
      observer.observe(sentinel);
      return () => observer.disconnect();
    }

    if (isBlocking || !postHasMore || loadingPosts || loadingMorePosts || !postCursor) return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          void fetchUserPosts(profileUserHandle, activeTab, 'more', postCursor);
        }
      },
      { rootMargin: '320px 0px' },
    );
    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [
    profileUserHandle,
    isSubView,
    initialView,
    isBlocking,
    activeTab,
    relationHasMore,
    loadingRelations,
    loadingMoreRelations,
    relationCursor,
    postHasMore,
    loadingPosts,
    loadingMorePosts,
    postCursor,
    fetchRelations,
    fetchUserPosts,
  ]);

  const visiblePosts: Post[] = useMemo(() => {
    const out: Post[] = [];
    for (const id of postIds) {
      const p = postsById[id];
      if (p) out.push(p);
    }
    return out;
  }, [postIds, postsById]);

  const mediaTiles = useMemo(() => {
    const tiles: Array<{ post: Post; media: Media; index: number }> = [];
    for (const post of visiblePosts) {
      const target = post.repost_of ?? post;
      if (target.media && target.media.length > 0) {
        target.media.forEach((m, idx) => {
          tiles.push({ post: target, media: m, index: idx });
        });
      }
    }
    return tiles;
  }, [visiblePosts]);

  function handleBack() {
    if (isSubView && profileUser) {
      navigate(`/${encodeURIComponent(profileUser.handle)}`);
      return;
    }
    if (window.history.length > 1) {
      navigate(-1);
    } else {
      navigate('/home');
    }
  }

  async function handleCopyProfileLink() {
    if (!profileUser) return;
    setMenuOpen(false);
    const url = `${window.location.origin}${withBasePath(`/${profileUser.handle}`)}`;
    const ok = await copyProfileUrl(url);
    addToast(ok ? 'Copied link to profile' : 'Could not copy profile link', ok ? 'default' : 'error');
  }

  function handleOpenBannerLightbox() {
    if (!profileUser?.banner_url) return;
    openLightbox(
      [
        {
          id: `banner-${profileUser.id}`,
          url: profileUser.banner_url,
          mime_type: 'image/jpeg',
          width: 1500,
          height: 500,
          alt_text: `${profileUser.display_name}'s banner`,
        },
      ],
      0,
    );
  }

  function handleOpenAvatarLightbox() {
    if (!profileUser?.avatar_url) return;
    openLightbox(
      [
        {
          id: `avatar-${profileUser.id}`,
          url: profileUser.avatar_url,
          mime_type: 'image/jpeg',
          width: 400,
          height: 400,
          alt_text: `${profileUser.display_name} (@${profileUser.handle})`,
        },
      ],
      0,
    );
  }

  if (loadingUser && !profileUser) {
    return (
      <div className="flex flex-1 flex-col">
        <div className="tw-sticky-header flex items-center gap-5 px-4">
          <button
            type="button"
            onClick={handleBack}
            aria-label="Back"
            className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <ArrowLeftIcon size={20} />
          </button>
          <span className="text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            Profile
          </span>
        </div>
        <ProfileSkeleton />
      </div>
    );
  }

  if (userNotFound || (!loadingUser && !profileUser)) {
    return (
      <div className="flex flex-1 flex-col">
        <div className="tw-sticky-header flex items-center gap-5 px-4">
          <button
            type="button"
            onClick={handleBack}
            aria-label="Back"
            className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <ArrowLeftIcon size={20} />
          </button>
          <span className="text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            Profile
          </span>
        </div>

        <div className="h-[200px] w-full bg-[var(--bg-tertiary)]" />
        <div className="px-4">
          <div className="-mt-[67px] h-[134px] w-[134px] rounded-full border-4 border-[var(--bg-primary)] bg-[var(--bg-secondary)]" />
          <div className="mt-4 text-[20px] font-extrabold text-[var(--text-primary)]">
            @{handle || 'unknown'}
          </div>
        </div>

        <div className="mx-auto mt-10 flex max-w-[360px] flex-col items-start px-6 text-left">
          <h1 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
            This account doesn&apos;t exist
          </h1>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            {userError ?? 'Try searching for another handle on Explore.'}
          </p>
          <Link
            to="/explore"
            className="mt-5 inline-flex h-[40px] items-center justify-center rounded-full bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Go to Explore
          </Link>
        </div>
      </div>
    );
  }

  if (!profileUser) return null;

  /* ============================================================================
   * Followers / Following Sub-View (`/:handle/followers` | `/:handle/following`)
   * ============================================================================ */
  if (isSubView) {
    return (
      <div className="flex flex-1 flex-col">
        {/* Sticky Back Header */}
        <div className="tw-sticky-header flex items-center gap-5 px-4">
          <button
            type="button"
            onClick={handleBack}
            aria-label={`Back to @${profileUser.handle}`}
            className="flex h-[34px] w-[34px] shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <ArrowLeftIcon size={20} />
          </button>
          <div className="min-w-0">
            <h1 className="m-0 truncate text-[20px] font-bold leading-6 text-[var(--text-primary)]">
              {profileUser.display_name}
            </h1>
            <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
              @{profileUser.handle}
            </div>
          </div>
        </div>

        {/* Followers | Following Tabs */}
        <div
          role="tablist"
          aria-label="Connections"
          className="flex h-[53px] border-b border-[var(--border-primary)]"
        >
          <Link
            to={`/${encodeURIComponent(profileUser.handle)}/followers`}
            role="tab"
            aria-selected={initialView === 'followers'}
            className={`relative flex flex-1 items-center justify-center px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
              initialView === 'followers'
                ? 'font-bold text-[var(--text-primary)]'
                : 'font-medium text-[var(--text-secondary)]'
            }`}
          >
            <span>Followers</span>
            {initialView === 'followers' && (
              <span
                aria-hidden="true"
                className="absolute bottom-0 h-[4px] min-w-[74px] rounded-full bg-[var(--accent)]"
              />
            )}
          </Link>

          <Link
            to={`/${encodeURIComponent(profileUser.handle)}/following`}
            role="tab"
            aria-selected={initialView === 'following'}
            className={`relative flex flex-1 items-center justify-center px-4 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
              initialView === 'following'
                ? 'font-bold text-[var(--text-primary)]'
                : 'font-medium text-[var(--text-secondary)]'
            }`}
          >
            <span>Following</span>
            {initialView === 'following' && (
              <span
                aria-hidden="true"
                className="absolute bottom-0 h-[4px] min-w-[74px] rounded-full bg-[var(--accent)]"
              />
            )}
          </Link>
        </div>

        {loadingRelations ? (
          <UserRowSkeletonList count={6} />
        ) : relationError && relationUsers.length === 0 ? (
          <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
            <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
            <p className="m-0 text-[15px] text-[var(--text-secondary)]">{relationError}</p>
            <button
              type="button"
              onClick={() => void fetchRelations(profileUser.handle, initialView, 'initial')}
              className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
            >
              Try again
            </button>
          </div>
        ) : relationUsers.length === 0 ? (
          <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
            <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
              {initialView === 'followers'
                ? 'Looking for followers?'
                : `@${profileUser.handle} isn't following anyone`}
            </h2>
            <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
              {initialView === 'followers'
                ? `When someone follows @${profileUser.handle}, they'll show up here.`
                : `Once @${profileUser.handle} follows accounts, they'll show up here.`}
            </p>
          </div>
        ) : (
          <section aria-label={initialView === 'followers' ? 'Followers list' : 'Following list'}>
            {relationUsers.map((person) => (
              <UserRow
                key={person.id}
                user={person}
                className="border-b border-[var(--border-primary)]"
              />
            ))}

            {relationHasMore && relationCursor && (
              <div ref={sentinelRef} className="flex flex-col items-center py-5">
                {loadingMoreRelations ? (
                  <span
                    aria-label="Loading more accounts"
                    className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                  />
                ) : (
                  <button
                    type="button"
                    onClick={() =>
                      void fetchRelations(profileUser.handle, initialView, 'more', relationCursor)
                    }
                    className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                  >
                    Load more
                  </button>
                )}
              </div>
            )}
          </section>
        )}
      </div>
    );
  }

  /* ============================================================================
   * Main Profile View (`/:handle`)
   * ============================================================================ */
  const joinedText = formatJoinedDate(profileUser.created_at);
  const showOriginCountry = Boolean(
    config.show_account_country_tag && profileUser.origin_country?.trim(),
  );
  const showRSSLink = config.enable_rss !== false && !profileUser.is_protected;
  const showMessageButton = config.enable_dms !== false && !isOwnProfile && !isBlocking;
  const isProtectedLocked = Boolean(
    profileUser.is_protected && !isOwnProfile && !profileUser.is_following,
  );

  return (
    <div className="flex flex-1 flex-col">
      {/* Sticky Back Header (Display Name + optional private padlock, ZERO verification badges) */}
      <div className="tw-sticky-header flex items-center gap-5 px-4">
        <button
          type="button"
          onClick={handleBack}
          aria-label="Back"
          className="flex h-[34px] w-[34px] shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <ArrowLeftIcon size={20} />
        </button>
        <div className="min-w-0">
          <h1 className="m-0 flex items-center gap-1.5 truncate text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            <span className="truncate">{profileUser.display_name}</span>
            {profileUser.is_protected && (
              <LockInlineIcon
                size={16}
                className="shrink-0 text-[var(--text-secondary)]"
              />
            )}
          </h1>
          <div className="tw-nums text-[13px] leading-4 text-[var(--text-secondary)]">
            {formatFullCount(profileUser.post_count)}{' '}
            {profileUser.post_count === 1 ? 'post' : 'posts'}
          </div>
        </div>
      </div>

      {/* 200px Banner */}
      <div
        style={
          profileUser.banner_url
            ? undefined
            : { background: generateBannerStyle(profileUser.handle) }
        }
        className="relative h-[200px] w-full overflow-hidden bg-[var(--bg-tertiary)] max-[687px]:aspect-[3/1] max-[687px]:h-auto"
      >
        {profileUser.banner_url && (
          <button
            type="button"
            onClick={handleOpenBannerLightbox}
            aria-label={`View ${profileUser.display_name}'s banner image`}
            className="block h-full w-full cursor-pointer border-0 bg-transparent p-0"
          >
            <img
              src={resolveAssetUrl(profileUser.banner_url)}
              alt={`${profileUser.display_name}'s profile banner`}
              className="block h-full w-full object-cover"
            />
          </button>
        )}
      </div>

      {/* Overlapping 134px Avatar + Right-Aligned Action Controls */}
      <div className="px-4 pt-3">
        <div className="flex items-start justify-between gap-3">
          <div className="-mt-[67px] max-[500px]:-mt-[44px]">
            <Avatar
              user={profileUser}
              size={134}
              ring
              onClick={profileUser.avatar_url ? handleOpenAvatarLightbox : undefined}
              className="max-[500px]:!h-[88px] max-[500px]:!w-[88px]"
            />
          </div>

          <div className="flex items-center gap-2">
            {/* Subtle RSS Feed Link (public accounts only, when enable_rss is on) */}
            {showRSSLink && (
              <a
                href={withBasePath(`/${encodeURIComponent(profileUser.handle)}.rss`)}
                target="_blank"
                rel="noopener noreferrer"
                aria-label={`RSS feed for @${profileUser.handle}`}
                title={`RSS feed (${withBasePath(`/${profileUser.handle}.rss`)})`}
                className="flex h-[36px] w-[36px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
              >
                <RSSInlineIcon size={17} />
              </a>
            )}

            {isOwnProfile ? (
              <button
                type="button"
                onClick={() => setEditModalOpen(true)}
                className="inline-flex h-[36px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
              >
                Edit profile
              </button>
            ) : (
              <>
                {/* Overflow Menu (Mute, Block, Copy profile link) */}
                <div ref={menuRef} className="relative">
                  <button
                    type="button"
                    onClick={() => setMenuOpen((prev) => !prev)}
                    aria-haspopup="menu"
                    aria-expanded={menuOpen}
                    aria-label="More profile actions"
                    className="flex h-[36px] w-[36px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <MoreHorizontalIcon size={18} />
                  </button>

                  {menuOpen && (
                    <div
                      role="menu"
                      aria-label="Profile options"
                      className="tw-popover tw-fade-in absolute right-0 top-full z-[var(--z-popover)] mt-1.5 min-w-[220px] overflow-hidden py-1"
                    >
                      <button
                        type="button"
                        role="menuitem"
                        onClick={() => void handleCopyProfileLink()}
                        className="flex w-full items-center gap-3 border-0 bg-transparent px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                      >
                        <LinkIcon size={18} className="shrink-0 text-[var(--text-secondary)]" />
                        <span>Copy profile link</span>
                      </button>

                      <button
                        type="button"
                        role="menuitem"
                        onClick={() => {
                          setMenuOpen(false);
                          void toggleMute(profileUser.handle);
                        }}
                        className="flex w-full items-center gap-3 border-0 bg-transparent px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                      >
                        <MuteIcon size={18} className="shrink-0 text-[var(--text-secondary)]" />
                        <span className="truncate">
                          {profileUser.is_muting ? 'Unmute' : 'Mute'} @{profileUser.handle}
                        </span>
                      </button>

                      <button
                        type="button"
                        role="menuitem"
                        onClick={() => {
                          setMenuOpen(false);
                          void toggleBlock(profileUser.handle);
                        }}
                        className={`flex w-full items-center gap-3 border-0 bg-transparent px-4 py-3 text-left text-[15px] font-bold leading-5 transition-colors ${
                          profileUser.is_blocking
                            ? 'text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                            : 'text-[var(--danger)] hover:bg-[var(--danger-tint)]'
                        }`}
                      >
                        <BlockIcon size={18} className="shrink-0" />
                        <span className="truncate">
                          {profileUser.is_blocking ? 'Unblock' : 'Block'} @{profileUser.handle}
                        </span>
                      </button>

                      {currentUser && (
                        <button
                          type="button"
                          role="menuitem"
                          onClick={() => {
                            setMenuOpen(false);
                            openReportModal({ targetUser: profileUser });
                          }}
                          className="flex w-full items-center gap-3 border-0 bg-transparent px-4 py-3 text-left text-[15px] font-bold leading-5 text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)]"
                        >
                          <AlertCircleIcon size={18} className="shrink-0" />
                          <span className="truncate">Report @{profileUser.handle}</span>
                        </button>
                      )}
                    </div>
                  )}
                </div>

                {/* Direct Message Button (when enable_dms is on) */}
                {showMessageButton && (
                  <button
                    type="button"
                    onClick={() => {
                      if (!currentUser) {
                        openAuthModal('login');
                        return;
                      }
                      navigate(`/messages?with=${encodeURIComponent(profileUser.handle)}`);
                    }}
                    aria-label={`Message @${profileUser.handle}`}
                    title={`Message @${profileUser.handle}`}
                    className="flex h-[36px] w-[36px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <EnvelopeInlineIcon size={18} />
                  </button>
                )}

                {/* Primary Follow / Requested / Following / Blocked Action */}
                {isBlocking ? (
                  <button
                    type="button"
                    onClick={() => void toggleBlock(profileUser.handle)}
                    onMouseEnter={() => setHoveringBlock(true)}
                    onMouseLeave={() => setHoveringBlock(false)}
                    onFocus={() => setHoveringBlock(true)}
                    onBlur={() => setHoveringBlock(false)}
                    className="inline-flex h-[36px] min-w-[104px] items-center justify-center rounded-full border-0 bg-[var(--danger)] px-4 text-[15px] font-bold text-white transition-colors hover:bg-[var(--danger-hover)]"
                  >
                    {hoveringBlock ? 'Unblock' : 'Blocked'}
                  </button>
                ) : profileUser.is_following ? (
                  <button
                    type="button"
                    onClick={() => void toggleFollow(profileUser.handle)}
                    onMouseEnter={() => setHoveringFollow(true)}
                    onMouseLeave={() => setHoveringFollow(false)}
                    onFocus={() => setHoveringFollow(true)}
                    onBlur={() => setHoveringFollow(false)}
                    aria-label={`Unfollow @${profileUser.handle}`}
                    className="tw-following-btn inline-flex items-center justify-center px-4"
                  >
                    {hoveringFollow ? 'Unfollow' : 'Following'}
                  </button>
                ) : profileUser.follow_request_pending ? (
                  <button
                    type="button"
                    onClick={() => void toggleFollow(profileUser.handle)}
                    onMouseEnter={() => setHoveringRequested(true)}
                    onMouseLeave={() => setHoveringRequested(false)}
                    onFocus={() => setHoveringRequested(true)}
                    onBlur={() => setHoveringRequested(false)}
                    aria-label={`Cancel follow request to @${profileUser.handle}`}
                    className="inline-flex h-[36px] min-w-[104px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:border-[var(--danger-border)] hover:bg-[var(--danger-tint)] hover:text-[var(--danger)]"
                  >
                    {hoveringRequested ? 'Cancel' : 'Requested'}
                  </button>
                ) : (
                  <button
                    type="button"
                    onClick={() => void toggleFollow(profileUser.handle)}
                    aria-label={`Follow @${profileUser.handle}`}
                    className="inline-flex h-[36px] min-w-[84px] items-center justify-center rounded-full border-0 bg-[var(--btn-inverted-bg)] px-5 text-[15px] font-bold text-[var(--btn-inverted-text)] transition-colors hover:bg-[var(--btn-inverted-hover)]"
                  >
                    Follow
                  </button>
                )}
              </>
            )}
          </div>
        </div>

        {/* Display Name (ZERO verification badges; subtle private padlock if protected) + @handle */}
        <div className="mt-3">
          <div className="flex items-center gap-1.5 break-words text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
            <span>{profileUser.display_name}</span>
            {profileUser.is_protected && (
              <LockInlineIcon
                size={17}
                className="shrink-0 text-[var(--text-secondary)]"
              />
            )}
          </div>
          <div className="mt-0.5 flex flex-wrap items-center gap-1.5">
            <span className="text-[15px] leading-5 text-[var(--text-secondary)]">
              @{profileUser.handle}
            </span>
            {profileUser.is_followed_by && !isOwnProfile && (
              <span className="inline-flex items-center rounded-[4px] bg-[var(--bg-tertiary)] px-1.5 py-0.5 text-[11px] font-medium leading-3 text-[var(--text-secondary)]">
                Follows you
              </span>
            )}
            {profileUser.is_muting && !isOwnProfile && (
              <span className="inline-flex items-center rounded-[4px] bg-[var(--bg-tertiary)] px-1.5 py-0.5 text-[11px] font-medium leading-3 text-[var(--text-secondary)]">
                Muted
              </span>
            )}
          </div>
        </div>

        {/* Bio via BioRichText (NEVER linkifies URLs) */}
        {profileUser.bio.trim().length > 0 && (
          <div className="mt-3 whitespace-pre-wrap break-words text-[15px] leading-5 text-[var(--text-primary)]">
            <BioRichText bio={profileUser.bio} />
          </div>
        )}

        {/* Location + Optional Muted Monochrome Country Metadata (ONLY when superadmin enables) + Joined Date */}
        <div className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1 text-[15px] leading-5 text-[var(--text-secondary)]">
          {profileUser.location.trim().length > 0 && (
            <span className="inline-flex items-center gap-1">
              <LocationPinIcon size={17} className="shrink-0" />
              <span>{profileUser.location}</span>
            </span>
          )}
          {showOriginCountry && (
            <span
              title="Account origin region"
              className="inline-flex items-center gap-1 font-mono text-[13px] text-[var(--text-secondary)]"
            >
              <GlobeInlineIcon size={15} className="shrink-0" />
              <span>{profileUser.origin_country}</span>
            </span>
          )}
          {joinedText && (
            <span className="inline-flex items-center gap-1">
              <CalendarIcon size={17} className="shrink-0" />
              <span>{joinedText}</span>
            </span>
          )}
        </div>

        {/* Clickable Following & Followers Counts */}
        <div className="mt-3 flex flex-wrap items-center gap-5 pb-3 text-[14px] leading-[18px]">
          <Link
            to={`/${encodeURIComponent(profileUser.handle)}/following`}
            className="inline-flex items-center gap-1 text-[var(--text-secondary)] hover:underline"
          >
            <strong className="tw-nums font-bold text-[var(--text-primary)]">
              {formatFullCount(profileUser.following_count)}
            </strong>
            <span>Following</span>
          </Link>

          <Link
            to={`/${encodeURIComponent(profileUser.handle)}/followers`}
            className="inline-flex items-center gap-1 text-[var(--text-secondary)] hover:underline"
          >
            <strong className="tw-nums font-bold text-[var(--text-primary)]">
              {formatFullCount(profileUser.follower_count)}
            </strong>
            <span>{profileUser.follower_count === 1 ? 'Follower' : 'Followers'}</span>
          </Link>
        </div>
      </div>

      {/* Blocked Placeholder State */}
      {isBlocking ? (
        <div className="mx-auto mt-6 flex max-w-[380px] flex-col items-start border-t border-[var(--border-primary)] px-6 py-10">
          <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
            @{profileUser.handle} is blocked
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            You won&apos;t see posts or replies from @{profileUser.handle}. Unblock them anytime to
            view their timeline again.
          </p>
          <button
            type="button"
            onClick={() => void toggleBlock(profileUser.handle)}
            className="mt-5 inline-flex h-[40px] items-center justify-center rounded-full border-0 bg-[var(--danger)] px-5 text-[15px] font-bold text-white transition-colors hover:bg-[var(--danger-hover)]"
          >
            Unblock @{profileUser.handle}
          </button>
        </div>
      ) : (
        <>
          {/* FOUR TABS: Posts | Replies | Media | Likes */}
          <div
            role="tablist"
            aria-label="Profile sections"
            className="flex h-[53px] border-b border-[var(--border-primary)]"
          >
            {PROFILE_TABS.map((tab) => {
              const selected = activeTab === tab.key;
              return (
                <button
                  key={tab.key}
                  type="button"
                  role="tab"
                  aria-selected={selected}
                  onClick={() => setActiveTab(tab.key)}
                  className={`relative flex flex-1 items-center justify-center border-0 bg-transparent px-2 text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
                    selected
                      ? 'font-bold text-[var(--text-primary)]'
                      : 'font-medium text-[var(--text-secondary)]'
                  }`}
                >
                  <span>{tab.label}</span>
                  {selected && (
                    <span
                      aria-hidden="true"
                      className="absolute bottom-0 h-[4px] min-w-[52px] rounded-full bg-[var(--accent)]"
                    />
                  )}
                </button>
              );
            })}
          </div>

          {/* Tab Content */}
          {loadingPosts ? (
            <PostSkeletonList count={5} />
          ) : postError && visiblePosts.length === 0 ? (
            <div className="mx-auto flex max-w-[380px] flex-col items-center px-6 py-12 text-center">
              <AlertCircleIcon size={32} className="mb-3 text-[var(--danger)]" />
              <p className="m-0 text-[15px] text-[var(--text-secondary)]">{postError}</p>
              <button
                type="button"
                onClick={() => void fetchUserPosts(profileUser.handle, activeTab, 'initial')}
                className="mt-4 inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
              >
                Try again
              </button>
            </div>
          ) : isProtectedLocked ? (
            <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-12">
              <div className="mb-3 flex h-11 w-11 items-center justify-center rounded-full border border-[var(--border-primary)] bg-[var(--bg-secondary)] text-[var(--text-secondary)]">
                <LockInlineIcon size={20} />
              </div>
              <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
                These posts are protected
              </h2>
              <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
                Only approved followers can see @{profileUser.handle}&apos;s posts. Click Follow to
                send a request.
              </p>
            </div>
          ) : activeTab === 'media' ? (
            mediaTiles.length === 0 ? (
              <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-12">
                <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
                  No media yet
                </h2>
                <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
                  Photos posted by @{profileUser.handle} will appear here in a clean square grid.
                </p>
              </div>
            ) : (
              <section aria-label="Media grid">
                <div className="grid grid-cols-3 gap-[2px] p-[2px]">
                  {mediaTiles.map(({ post, media, index }) => (
                    <div
                      key={`${post.id}-${media.id}-${index}`}
                      className="group relative aspect-square overflow-hidden bg-[var(--bg-secondary)]"
                    >
                      <button
                        type="button"
                        onClick={() => openLightbox(post.media, index)}
                        aria-label={media.alt_text || 'Open image in lightbox'}
                        className="block h-full w-full cursor-pointer border-0 bg-transparent p-0"
                      >
                        <img
                          src={resolveAssetUrl(media.url)}
                          alt={media.alt_text || `Photo by @${post.author.handle}`}
                          loading="lazy"
                          className="block h-full w-full object-cover transition-transform duration-200 group-hover:scale-[1.03]"
                        />
                      </button>

                      {media.alt_text.trim().length > 0 && (
                        <span className="pointer-events-none absolute bottom-1.5 left-1.5 rounded-[4px] bg-black/75 px-1.5 py-0.5 text-[11px] font-bold leading-4 text-white">
                          ALT
                        </span>
                      )}

                      <Link
                        to={`/${encodeURIComponent(post.author.handle)}/status/${encodeURIComponent(post.id)}`}
                        aria-label="View post thread"
                        title="View post"
                        className="absolute right-1.5 top-1.5 rounded-full bg-black/70 px-2 py-0.5 text-[11px] font-bold text-white opacity-0 transition-opacity hover:bg-black/90 group-hover:opacity-100 focus-visible:opacity-100"
                      >
                        Post
                      </Link>
                    </div>
                  ))}
                </div>

                {postHasMore && postCursor && (
                  <div ref={sentinelRef} className="flex flex-col items-center py-5">
                    {loadingMorePosts ? (
                      <span
                        aria-label="Loading more media"
                        className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                      />
                    ) : (
                      <button
                        type="button"
                        onClick={() =>
                          void fetchUserPosts(profileUser.handle, 'media', 'more', postCursor)
                        }
                        className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                      >
                        Load more
                      </button>
                    )}
                  </div>
                )}
              </section>
            )
          ) : visiblePosts.length === 0 ? (
            <div className="mx-auto flex max-w-[360px] flex-col items-start px-6 py-12">
              <h2 className="m-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]">
                {activeTab === 'posts'
                  ? `@${profileUser.handle} hasn't posted yet`
                  : activeTab === 'replies'
                    ? 'No replies yet'
                    : 'No likes yet'}
              </h2>
              <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
                {activeTab === 'likes'
                  ? `Posts liked by @${profileUser.handle} will appear here.`
                  : 'When they do, they will show up here in reverse-chronological order.'}
              </p>
            </div>
          ) : (
            <section aria-label={`${profileUser.display_name} ${activeTab}`}>
              {visiblePosts.map((post) => (
                <PostCard
                  key={post.id}
                  post={post}
                  onDeleted={(deletedId) =>
                    setPostIds((prev) => prev.filter((pid) => pid !== deletedId))
                  }
                />
              ))}

              {postHasMore && postCursor && (
                <div ref={sentinelRef} className="flex flex-col items-center py-5">
                  {loadingMorePosts ? (
                    <span
                      aria-label="Loading more posts"
                      className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                    />
                  ) : (
                    <button
                      type="button"
                      onClick={() =>
                        void fetchUserPosts(profileUser.handle, activeTab, 'more', postCursor)
                      }
                      className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                    >
                      Load more
                    </button>
                  )}
                </div>
              )}
            </section>
          )}
        </>
      )}

      {/* Edit Profile Modal (Own Profile Only) */}
      {isOwnProfile && (
        <EditProfileModal
          open={editModalOpen}
          user={profileUser}
          onClose={() => setEditModalOpen(false)}
          onSaved={(updated) => setFetchedUser(updated)}
        />
      )}
    </div>
  );
}
