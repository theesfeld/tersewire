import { create } from 'zustand';
import { api, isAPIError } from '../api/client';
import { timelineStream } from '../api/stream';
import { clearPendingViews } from '../hooks/useViewTracker';
import type {
  AccentColor,
  ActiveTag,
  FontSizeMode,
  Media,
  Post,
  RegisterDTO,
  ServerConfig,
  ThemeMode,
  User,
  UserList,
} from '../types/api';

export type FontSize = FontSizeMode;
export type FeedKey = 'following' | 'latest';

export interface LoginResult {
  requires2FA: boolean;
  challengeToken?: string;
  user?: User;
}

export interface AuthModalState {
  open: boolean;
  mode: 'login' | 'signup';
}

export interface ComposeModalState {
  open: boolean;
  replyTo: Post | null;
  quoteOf: Post | null;
}

export interface ReportModalState {
  open: boolean;
  targetPost: Post | null;
  targetUser: User | null;
}

export interface LightboxState {
  media: Media[];
  index: number;
}

export interface ToastItem {
  id: string;
  message: string;
  tone?: 'default' | 'error';
}

export const DEFAULT_SERVER_CONFIG: ServerConfig = {
  name: 'Tersewire',
  max_post_chars: 256,
  max_media_per_post: 4,
  bio_links_allowed: false,
  feed_order: 'reverse_chronological',
  setup_completed: true,
  public_url: '',
  public_domain: '',
  base_path: '',
  registration_mode: 'open',
  db_mode: '',
  cache_mode: '',
  trust_proxy: false,
  auto_tls: false,
  welcome_headline: 'Happening now.',
  welcome_subheadline: 'Join today. Reverse-chronological posts, zero algorithms, zero bio links.',
  instance_description: '',
  default_theme: 'lights-out',
  default_accent: 'blue',
  allow_guest_browsing: true,
  enable_global_latest_tab: true,
  enable_view_counters: true,
  max_bio_chars: 160,
  allow_post_links: true,
  contact_email: '',
  has_rules: false,
  bootstrap_mode: false,
  show_account_country_tag: false,
  enable_post_editing: true,
  post_edit_window_min: 15,
  enable_polls: true,
  enable_2fa: true,
  enable_protected_accounts: true,
  enable_rss: true,
  enable_dms: true,
};

function applyDocumentTitle(cfg: ServerConfig): void {
  if (typeof document === 'undefined') return;
  document.title = cfg.name?.trim() || 'Tersewire';
}

const STORAGE_KEYS = {
  theme: 'tw_theme',
  accent: 'tw_accent',
  fontSize: 'tw_font_size',
} as const;

const THEME_COLORS: Record<ThemeMode, string> = {
  'lights-out': '#000000',
  dim: '#15202B',
  light: '#FFFFFF',
};

const VALID_THEMES = new Set<ThemeMode>(['lights-out', 'dim', 'light']);
const VALID_ACCENTS = new Set<AccentColor>([
  'blue',
  'yellow',
  'pink',
  'purple',
  'orange',
  'green',
]);
const VALID_FONT_SIZES = new Set<FontSize>(['compact', 'default', 'large']);

function hasStoredTheme(): boolean {
  try {
    const value = localStorage.getItem(STORAGE_KEYS.theme) as ThemeMode | null;
    return Boolean(value && VALID_THEMES.has(value));
  } catch {
    return false;
  }
}

function hasStoredAccent(): boolean {
  try {
    const value = localStorage.getItem(STORAGE_KEYS.accent) as AccentColor | null;
    return Boolean(value && VALID_ACCENTS.has(value));
  } catch {
    return false;
  }
}

function readStoredTheme(): ThemeMode {
  try {
    const value = localStorage.getItem(STORAGE_KEYS.theme) as ThemeMode | null;
    if (value && VALID_THEMES.has(value)) return value;
  } catch {
    // Storage unavailable
  }
  return 'lights-out';
}

function readStoredAccent(): AccentColor {
  try {
    const value = localStorage.getItem(STORAGE_KEYS.accent) as AccentColor | null;
    if (value && VALID_ACCENTS.has(value)) return value;
  } catch {
    // Storage unavailable
  }
  return 'blue';
}

function readStoredFontSize(): FontSize {
  try {
    const value = localStorage.getItem(STORAGE_KEYS.fontSize) as FontSize | null;
    if (value && VALID_FONT_SIZES.has(value)) return value;
  } catch {
    // Storage unavailable
  }
  return 'default';
}

function applyThemeToDocument(theme: ThemeMode, persist = true): void {
  if (typeof document === 'undefined') return;
  document.documentElement.dataset.theme = theme;
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) {
    meta.setAttribute('content', THEME_COLORS[theme]);
  }
  if (persist) {
    try {
      localStorage.setItem(STORAGE_KEYS.theme, theme);
    } catch {
      // Storage unavailable
    }
  }
}

function applyAccentToDocument(accent: AccentColor, persist = true): void {
  if (typeof document === 'undefined') return;
  document.documentElement.dataset.accent = accent;
  if (persist) {
    try {
      localStorage.setItem(STORAGE_KEYS.accent, accent);
    } catch {
      // Storage unavailable
    }
  }
}

function applyFontSizeToDocument(fontSize: FontSize): void {
  if (typeof document === 'undefined') return;
  document.documentElement.dataset.fontSize = fontSize;
  try {
    localStorage.setItem(STORAGE_KEYS.fontSize, fontSize);
  } catch {
    // Storage unavailable
  }
}

function normalizeAuthoritativeSelf(user: User): User {
  return {
    ...user,
    auto_delete_days: user.auto_delete_days ?? 0,
    totp_enabled: Boolean(user.totp_enabled),
    is_protected: Boolean(user.is_protected),
    pinned_post_id: user.pinned_post_id ?? null,
    dm_policy: user.dm_policy ?? 'everyone',
  };
}

function setAuthoritativeSelfInMaps(
  usersByHandle: Record<string, User>,
  usersById: Record<string, User>,
  incoming: User,
): User {
  const normalized = normalizeAuthoritativeSelf(incoming);
  if (!normalized.id || !normalized.handle) return normalized;
  const handleKey = normalized.handle.toLowerCase();
  const prev = usersById[normalized.id] ?? usersByHandle[handleKey];
  if (prev && prev.handle.toLowerCase() !== handleKey) {
    delete usersByHandle[prev.handle.toLowerCase()];
  }
  usersById[normalized.id] = normalized;
  usersByHandle[handleKey] = normalized;
  return normalized;
}

function cleanUsersForAccountSwitch(usersById: Record<string, User>): {
  usersByHandle: Record<string, User>;
  usersById: Record<string, User>;
} {
  const nextUsersByHandle: Record<string, User> = {};
  const nextUsersById: Record<string, User> = {};
  for (const user of Object.values(usersById)) {
    const cleaned: User = {
      ...user,
      role: undefined,
      suspended_at: undefined,
      is_following: undefined,
      is_followed_by: undefined,
      follow_request_pending: undefined,
      dm_policy: undefined,
      auto_delete_days: undefined,
      totp_enabled: undefined,
      is_blocking: undefined,
      is_muting: undefined,
    };
    nextUsersById[cleaned.id] = cleaned;
    nextUsersByHandle[cleaned.handle.toLowerCase()] = cleaned;
  }
  return { usersByHandle: nextUsersByHandle, usersById: nextUsersById };
}

function mergeUser(existing: User | undefined, incoming: User, authoritative = false): User {
  if (!existing) {
    if (!authoritative) return incoming;
    return {
      ...incoming,
      is_protected: Boolean(incoming.is_protected),
      follow_request_pending: Boolean(incoming.follow_request_pending),
      pinned_post_id: incoming.pinned_post_id ?? null,
    };
  }
  return {
    ...existing,
    ...incoming,
    origin_country:
      incoming.origin_country !== undefined ? incoming.origin_country : existing.origin_country,
    is_protected: authoritative
      ? Boolean(incoming.is_protected)
      : incoming.is_protected !== undefined
        ? incoming.is_protected
        : existing.is_protected,
    follow_request_pending: authoritative
      ? Boolean(incoming.follow_request_pending)
      : incoming.follow_request_pending !== undefined
        ? incoming.follow_request_pending
        : existing.follow_request_pending,
    pinned_post_id: authoritative
      ? (incoming.pinned_post_id ?? null)
      : incoming.pinned_post_id !== undefined
        ? incoming.pinned_post_id
        : existing.pinned_post_id,
    dm_policy: incoming.dm_policy !== undefined ? incoming.dm_policy : existing.dm_policy,
    auto_delete_days:
      incoming.auto_delete_days !== undefined
        ? incoming.auto_delete_days
        : existing.auto_delete_days,
    totp_enabled:
      incoming.totp_enabled !== undefined ? incoming.totp_enabled : existing.totp_enabled,
    role: incoming.role !== undefined ? incoming.role : existing.role,
    suspended_at: incoming.suspended_at !== undefined ? incoming.suspended_at : existing.suspended_at,
    is_following: incoming.is_following !== undefined ? incoming.is_following : existing.is_following,
    is_followed_by:
      incoming.is_followed_by !== undefined ? incoming.is_followed_by : existing.is_followed_by,
    is_blocking: incoming.is_blocking !== undefined ? incoming.is_blocking : existing.is_blocking,
    is_muting: incoming.is_muting !== undefined ? incoming.is_muting : existing.is_muting,
  };
}

function addUserToMaps(
  usersByHandle: Record<string, User>,
  usersById: Record<string, User>,
  incoming: User | undefined,
  authoritative = false,
): User | undefined {
  if (!incoming || !incoming.id || !incoming.handle) return incoming;
  const handleKey = incoming.handle.toLowerCase();
  const prev = usersById[incoming.id] ?? usersByHandle[handleKey];
  const merged = mergeUser(prev, incoming, authoritative);

  // Clean up old handle key if the user somehow changed handle
  if (prev && prev.handle.toLowerCase() !== handleKey) {
    delete usersByHandle[prev.handle.toLowerCase()];
  }

  usersById[merged.id] = merged;
  usersByHandle[handleKey] = merged;
  return merged;
}

function patchPostInMap(
  posts: Record<string, Post>,
  targetId: string,
  updater: (post: Post) => Post,
): Record<string, Post> {
  const target = posts[targetId];
  if (!target) return posts;

  const updatedTarget = updater(target);
  const next: Record<string, Post> = {
    ...posts,
    [targetId]: updatedTarget,
  };

  // Sync any embedded repost_of / quote_of snapshots pointing to targetId
  for (const [id, entry] of Object.entries(next)) {
    if (id === targetId) continue;
    let changed = false;
    let nextRepostOf = entry.repost_of;
    let nextQuoteOf = entry.quote_of;

    if (entry.repost_of?.id === targetId) {
      nextRepostOf = updatedTarget;
      changed = true;
    }
    if (entry.quote_of?.id === targetId) {
      nextQuoteOf = updatedTarget;
      changed = true;
    }

    if (changed) {
      next[id] = {
        ...entry,
        repost_of: nextRepostOf,
        quote_of: nextQuoteOf,
      };
    }
  }

  return next;
}

function getErrorMessage(err: unknown, fallback: string): string {
  if (isAPIError(err) && err.message) {
    return err.message;
  }
  if (err instanceof Error && err.message) {
    return err.message;
  }
  return fallback;
}

const inFlightActions = new Set<string>();
const toastTimers = new Map<string, ReturnType<typeof setTimeout>>();
let toastCounter = 0;

export interface AppState {
  // Server config & auth
  config: ServerConfig;
  currentUser: User | null;
  authChecked: boolean;
  authModal: AuthModalState;

  // Display preferences
  theme: ThemeMode;
  accent: AccentColor;
  fontSize: FontSize;

  // Normalized entities
  posts: Record<string, Post>;
  usersByHandle: Record<string, User>;
  usersById: Record<string, User>;

  // Live counters & explore state
  pendingNewPosts: { following: number; latest: number };
  unreadNotifications: number;
  unreadDMs: number;
  activeTags: ActiveTag[];
  pinnedLists: UserList[];

  // Global modals, overlays & focus
  composeModal: ComposeModalState;
  reportModal: ReportModalState;
  displayModalOpen: boolean;
  shortcutsModalOpen: boolean;
  lightbox: LightboxState | null;
  toasts: ToastItem[];
  focusedPostId: string | null;

  // Auth modal, config & user setters
  openAuthModal: (mode?: 'login' | 'signup') => void;
  closeAuthModal: () => void;
  setCurrentUser: (user: User | null) => void;
  setConfig: (cfg: ServerConfig) => void;

  // Display setters
  setTheme: (theme: ThemeMode) => void;
  setAccent: (accent: AccentColor) => void;
  setFontSize: (fontSize: FontSize) => void;

  // Entity mutations
  upsertPosts: (posts: Post[]) => void;
  upsertUsers: (users: User[], authoritative?: boolean) => void;
  removePost: (postId: string) => void;

  // Lifecycle & auth actions
  bootstrap: () => Promise<void>;
  login: (identifier: string, password: string) => Promise<LoginResult>;
  login2FA: (challengeToken: string, code: string) => Promise<User>;
  register: (dto: RegisterDTO) => Promise<User>;
  logout: () => Promise<void>;

  // Optimistic post & social actions
  toggleLike: (postId: string) => Promise<void>;
  toggleRepost: (postId: string) => Promise<void>;
  toggleBookmark: (postId: string) => Promise<void>;
  deletePost: (postId: string) => Promise<void>;
  toggleFollow: (handle: string) => Promise<void>;
  toggleMute: (handle: string) => Promise<void>;
  toggleBlock: (handle: string) => Promise<void>;

  // Live counters, tags & pinned lists
  bumpPendingNewPosts: (feed: FeedKey, delta?: number) => void;
  clearPendingNewPosts: (feed: FeedKey) => void;
  setUnreadNotifications: (n: number) => void;
  setUnreadDMs: (n: number) => void;
  fetchActiveTags: () => Promise<void>;
  fetchPinnedLists: () => Promise<void>;

  // Global modals, overlays & focus
  openCompose: (opts?: { replyTo?: Post | null; quoteOf?: Post | null }) => void;
  closeCompose: () => void;
  openReportModal: (opts: { targetPost?: Post | null; targetUser?: User | null }) => void;
  closeReportModal: () => void;
  setDisplayModalOpen: (v: boolean) => void;
  setShortcutsModalOpen: (v: boolean) => void;
  openLightbox: (media: Media[], index?: number) => void;
  closeLightbox: () => void;
  addToast: (message: string, tone?: 'default' | 'error') => string;
  dismissToast: (id: string) => void;
  setFocusedPostId: (id: string | null) => void;
}

export const useAppStore = create<AppState>((set, get) => ({
  config: DEFAULT_SERVER_CONFIG,
  currentUser: null,
  authChecked: false,
  authModal: { open: false, mode: 'login' },

  theme: readStoredTheme(),
  accent: readStoredAccent(),
  fontSize: readStoredFontSize(),

  posts: {},
  usersByHandle: {},
  usersById: {},

  pendingNewPosts: { following: 0, latest: 0 },
  unreadNotifications: 0,
  unreadDMs: 0,
  activeTags: [],
  pinnedLists: [],

  composeModal: { open: false, replyTo: null, quoteOf: null },
  reportModal: { open: false, targetPost: null, targetUser: null },
  displayModalOpen: false,
  shortcutsModalOpen: false,
  lightbox: null,
  toasts: [],
  focusedPostId: null,

  openAuthModal: (mode = 'login') => set({ authModal: { open: true, mode } }),

  closeAuthModal: () =>
    set((state) => ({
      authModal: { ...state.authModal, open: false },
    })),

  setCurrentUser: (user) =>
    set((state) => {
      if (!user) {
        return { currentUser: null };
      }
      const usersByHandle = { ...state.usersByHandle };
      const usersById = { ...state.usersById };
      const normalized = setAuthoritativeSelfInMaps(usersByHandle, usersById, user);
      return {
        currentUser: normalized,
        usersByHandle,
        usersById,
      };
    }),

  setConfig: (cfg) => {
    const merged: ServerConfig = {
      ...DEFAULT_SERVER_CONFIG,
      ...cfg,
    };
    applyDocumentTitle(merged);
    set((state) => ({
      config: merged,
      ...(merged.enable_global_latest_tab === false && state.pendingNewPosts.latest !== 0
        ? { pendingNewPosts: { ...state.pendingNewPosts, latest: 0 } }
        : {}),
    }));
  },

  setTheme: (theme) => {
    applyThemeToDocument(theme);
    set({ theme });
  },

  setAccent: (accent) => {
    applyAccentToDocument(accent);
    set({ accent });
  },

  setFontSize: (fontSize) => {
    applyFontSizeToDocument(fontSize);
    set({ fontSize });
  },

  upsertUsers: (users, authoritative = false) => {
    if (users.length === 0) return;
    set((state) => {
      const usersByHandle = { ...state.usersByHandle };
      const usersById = { ...state.usersById };
      let currentUser = state.currentUser;

      for (const user of users) {
        const merged = addUserToMaps(usersByHandle, usersById, user, authoritative);
        if (merged && currentUser && merged.id === currentUser.id) {
          currentUser = merged;
        }
      }

      return { usersByHandle, usersById, currentUser };
    });
  },

  upsertPosts: (incomingPosts) => {
    if (incomingPosts.length === 0) return;
    set((state) => {
      const posts = { ...state.posts };
      const usersByHandle = { ...state.usersByHandle };
      const usersById = { ...state.usersById };
      let currentUser = state.currentUser;

      const normalizeAndInsert = (post: Post): Post => {
        const normalizedAuthor =
          addUserToMaps(usersByHandle, usersById, post.author) ?? post.author;
        if (normalizedAuthor && currentUser && normalizedAuthor.id === currentUser.id) {
          currentUser = normalizedAuthor;
        }

        let normalizedRepostOf = post.repost_of;
        if (post.repost_of) {
          normalizedRepostOf = normalizeAndInsert(post.repost_of);
        }

        let normalizedQuoteOf = post.quote_of;
        if (post.quote_of) {
          normalizedQuoteOf = normalizeAndInsert(post.quote_of);
        }

        const normalized: Post = {
          ...post,
          author: normalizedAuthor,
          repost_of: normalizedRepostOf,
          quote_of: normalizedQuoteOf,
        };
        posts[normalized.id] = normalized;
        return normalized;
      };

      for (const post of incomingPosts) {
        if (post && post.id) {
          normalizeAndInsert(post);
        }
      }

      return { posts, usersByHandle, usersById, currentUser };
    });
  },

  removePost: (postId) => {
    set((state) => {
      const posts = { ...state.posts };
      let changed = false;

      if (postId in posts) {
        delete posts[postId];
        changed = true;
      }

      // Remove pure repost wrappers referencing the deleted post
      for (const [id, entry] of Object.entries(posts)) {
        if (entry.repost_of_id === postId) {
          delete posts[id];
          changed = true;
        } else if (entry.quote_of_id === postId && entry.quote_of) {
          posts[id] = { ...entry, quote_of: undefined };
          changed = true;
        }
      }

      if (!changed && state.focusedPostId !== postId) {
        return state;
      }

      return {
        posts,
        focusedPostId: state.focusedPostId === postId ? null : state.focusedPostId,
      };
    });
  },

  bootstrap: async () => {
    const [configRes, meRes] = await Promise.allSettled([
      api.getConfig(),
      api.getMe(),
    ]);

    const nextConfig: ServerConfig =
      configRes.status === 'fulfilled' && configRes.value
        ? { ...DEFAULT_SERVER_CONFIG, ...configRes.value }
        : DEFAULT_SERVER_CONFIG;

    applyDocumentTitle(nextConfig);

    // Apply operator-configured default theme/accent when visitor hasn't explicitly chosen one
    let nextTheme: ThemeMode | undefined;
    if (
      !hasStoredTheme() &&
      nextConfig.default_theme &&
      VALID_THEMES.has(nextConfig.default_theme as ThemeMode)
    ) {
      nextTheme = nextConfig.default_theme as ThemeMode;
      applyThemeToDocument(nextTheme, false);
    }

    let nextAccent: AccentColor | undefined;
    if (
      !hasStoredAccent() &&
      nextConfig.default_accent &&
      VALID_ACCENTS.has(nextConfig.default_accent as AccentColor)
    ) {
      nextAccent = nextConfig.default_accent as AccentColor;
      applyAccentToDocument(nextAccent, false);
    }

    const nextUser =
      meRes.status === 'fulfilled' && meRes.value ? meRes.value : null;

    const canFetchActiveTags =
      nextConfig.setup_completed !== false &&
      (nextUser !== null || nextConfig.allow_guest_browsing !== false);

    set((state) => {
      const usersByHandle = { ...state.usersByHandle };
      const usersById = { ...state.usersById };
      const normalizedUser = nextUser
        ? setAuthoritativeSelfInMaps(usersByHandle, usersById, nextUser)
        : null;

      return {
        config: nextConfig,
        ...(nextConfig.enable_global_latest_tab === false && state.pendingNewPosts.latest !== 0
          ? { pendingNewPosts: { ...state.pendingNewPosts, latest: 0 } }
          : {}),
        ...(nextTheme ? { theme: nextTheme } : {}),
        ...(nextAccent ? { accent: nextAccent } : {}),
        currentUser: normalizedUser,
        authChecked: true,
        ...(canFetchActiveTags ? {} : { activeTags: [] }),
        usersByHandle,
        usersById,
      };
    });

    if (canFetchActiveTags) {
      void get().fetchActiveTags();
    }

    if (nextUser) {
      const expectedUserId = nextUser.id;
      api
        .getUnreadNotificationCount()
        .then(({ unread_count }) => {
          if (get().currentUser?.id !== expectedUserId) return;
          set({ unreadNotifications: unread_count });
        })
        .catch(() => {
          // Non-critical during bootstrap
        });
      void get().fetchPinnedLists();
      if (nextConfig.enable_dms !== false) {
        api
          .listDMConversations()
          .then((res) => {
            if (get().currentUser?.id !== expectedUserId) return;
            const total =
              typeof res.unread_count === 'number'
                ? res.unread_count
                : (res.conversations ?? []).reduce((sum, c) => sum + (c.unread_count || 0), 0);
            set({ unreadDMs: Math.max(0, total) });
          })
          .catch(() => {
            // Non-critical during bootstrap
          });
      }
    }
  },

  login: async (identifier, password) => {
    const res = await api.login({ identifier, password });
    if (res.requires_2fa && res.challenge_token) {
      return {
        requires2FA: true,
        challengeToken: res.challenge_token,
      };
    }

    const user = res.user;
    if (!user) {
      throw new Error('Unexpected login response from server');
    }

    clearPendingViews();
    set((state) => {
      const { usersByHandle, usersById } = cleanUsersForAccountSwitch(state.usersById);
      const normalized = setAuthoritativeSelfInMaps(usersByHandle, usersById, user);
      return {
        currentUser: normalized,
        authChecked: true,
        authModal: { ...state.authModal, open: false },
        posts: {},
        usersByHandle,
        usersById,
        pinnedLists: [],
        unreadNotifications: 0,
        unreadDMs: 0,
        pendingNewPosts: { following: 0, latest: 0 },
        composeModal: { open: false, replyTo: null, quoteOf: null },
        reportModal: { open: false, targetPost: null, targetUser: null },
        lightbox: null,
        focusedPostId: null,
      };
    });

    const expectedUserId = user.id;
    timelineStream.reconnect();
    api
      .getUnreadNotificationCount()
      .then(({ unread_count }) => {
        if (get().currentUser?.id !== expectedUserId) return;
        set({ unreadNotifications: unread_count });
      })
      .catch(() => {});
    void get().fetchActiveTags();
    void get().fetchPinnedLists();
    if (get().config.enable_dms !== false) {
      api
        .listDMConversations()
        .then((dmRes) => {
          if (get().currentUser?.id !== expectedUserId) return;
          const total =
            typeof dmRes.unread_count === 'number'
              ? dmRes.unread_count
              : (dmRes.conversations ?? []).reduce((sum, c) => sum + (c.unread_count || 0), 0);
          set({ unreadDMs: Math.max(0, total) });
        })
        .catch(() => {});
    }

    return { requires2FA: false, user };
  },

  login2FA: async (challengeToken, code) => {
    const { user } = await api.verify2FA(challengeToken, code);
    clearPendingViews();
    set((state) => {
      const { usersByHandle, usersById } = cleanUsersForAccountSwitch(state.usersById);
      const normalized = setAuthoritativeSelfInMaps(usersByHandle, usersById, user);
      return {
        currentUser: normalized,
        authChecked: true,
        authModal: { ...state.authModal, open: false },
        posts: {},
        usersByHandle,
        usersById,
        pinnedLists: [],
        unreadNotifications: 0,
        unreadDMs: 0,
        pendingNewPosts: { following: 0, latest: 0 },
        composeModal: { open: false, replyTo: null, quoteOf: null },
        reportModal: { open: false, targetPost: null, targetUser: null },
        lightbox: null,
        focusedPostId: null,
      };
    });

    const expectedUserId = user.id;
    timelineStream.reconnect();
    api
      .getUnreadNotificationCount()
      .then(({ unread_count }) => {
        if (get().currentUser?.id !== expectedUserId) return;
        set({ unreadNotifications: unread_count });
      })
      .catch(() => {});
    void get().fetchActiveTags();
    void get().fetchPinnedLists();
    if (get().config.enable_dms !== false) {
      api
        .listDMConversations()
        .then((dmRes) => {
          if (get().currentUser?.id !== expectedUserId) return;
          const total =
            typeof dmRes.unread_count === 'number'
              ? dmRes.unread_count
              : (dmRes.conversations ?? []).reduce((sum, c) => sum + (c.unread_count || 0), 0);
          set({ unreadDMs: Math.max(0, total) });
        })
        .catch(() => {});
    }

    return user;
  },

  register: async (dto) => {
    const { user } = await api.register(dto);
    clearPendingViews();
    set((state) => {
      const { usersByHandle, usersById } = cleanUsersForAccountSwitch(state.usersById);
      const normalized = setAuthoritativeSelfInMaps(usersByHandle, usersById, user);
      return {
        currentUser: normalized,
        authChecked: true,
        authModal: { ...state.authModal, open: false },
        posts: {},
        usersByHandle,
        usersById,
        pinnedLists: [],
        unreadNotifications: 0,
        unreadDMs: 0,
        pendingNewPosts: { following: 0, latest: 0 },
        composeModal: { open: false, replyTo: null, quoteOf: null },
        reportModal: { open: false, targetPost: null, targetUser: null },
        lightbox: null,
        focusedPostId: null,
      };
    });

    timelineStream.reconnect();
    void get().fetchActiveTags();
    void get().fetchPinnedLists();
    return user;
  },

  logout: async () => {
    clearPendingViews();

    try {
      await api.logout();
    } catch {
      // Clear local session state even if server session already expired
    }

    clearPendingViews();

    const fetchedConfig = await api.getConfig().catch(() => null);
    const latestConfig: ServerConfig = fetchedConfig
      ? { ...DEFAULT_SERVER_CONFIG, ...fetchedConfig }
      : get().config;
    applyDocumentTitle(latestConfig);

    const guestsDisallowed = latestConfig.allow_guest_browsing === false;
    if (guestsDisallowed) {
      timelineStream.disconnect();
    }

    set((state) => {
      const { usersByHandle, usersById } = cleanUsersForAccountSwitch(state.usersById);

      return {
        config: latestConfig,
        currentUser: null,
        unreadNotifications: 0,
        unreadDMs: 0,
        activeTags: guestsDisallowed ? [] : state.activeTags,
        pinnedLists: [],
        pendingNewPosts: {
          following: 0,
          latest: guestsDisallowed ? 0 : state.pendingNewPosts.latest,
        },
        composeModal: { open: false, replyTo: null, quoteOf: null },
        reportModal: { open: false, targetPost: null, targetUser: null },
        lightbox: null,
        focusedPostId: null,
        posts: {},
        usersByHandle,
        usersById,
      };
    });

    get().addToast('Signed out');
  },

  toggleLike: async (postId) => {
    const state = get();
    if (!state.currentUser) {
      state.openAuthModal('login');
      return;
    }

    const post = state.posts[postId];
    if (!post) return;

    const actionKey = `like:${postId}`;
    if (inFlightActions.has(actionKey)) return;
    inFlightActions.add(actionKey);

    const expectedUserId = state.currentUser.id;
    const prevLiked = post.liked;
    const prevCount = post.like_count;
    const nextLiked = !prevLiked;
    const nextCount = Math.max(0, prevCount + (nextLiked ? 1 : -1));

    set((s) => ({
      posts: patchPostInMap(s.posts, postId, (p) => ({
        ...p,
        liked: nextLiked,
        like_count: nextCount,
      })),
    }));

    try {
      const res = nextLiked ? await api.likePost(postId) : await api.unlikePost(postId);
      if (get().currentUser?.id !== expectedUserId) return;
      set((s) => ({
        posts: patchPostInMap(s.posts, postId, (p) => ({
          ...p,
          liked: res.liked,
          like_count: res.like_count,
        })),
      }));
    } catch (err) {
      if (get().currentUser?.id !== expectedUserId) return;
      set((s) => ({
        posts: patchPostInMap(s.posts, postId, (p) => ({
          ...p,
          liked: prevLiked,
          like_count: prevCount,
        })),
      }));
      if (isAPIError(err) && err.status === 401) {
        get().openAuthModal('login');
      } else {
        get().addToast(getErrorMessage(err, 'Could not update like'), 'error');
      }
    } finally {
      inFlightActions.delete(actionKey);
    }
  },

  toggleRepost: async (postId) => {
    const state = get();
    if (!state.currentUser) {
      state.openAuthModal('login');
      return;
    }

    const post = state.posts[postId];
    if (!post) return;

    const actionKey = `repost:${postId}`;
    if (inFlightActions.has(actionKey)) return;
    inFlightActions.add(actionKey);

    const expectedUserId = state.currentUser.id;
    const prevReposted = post.reposted;
    const prevCount = post.repost_count;
    const nextReposted = !prevReposted;
    const nextCount = Math.max(0, prevCount + (nextReposted ? 1 : -1));

    set((s) => ({
      posts: patchPostInMap(s.posts, postId, (p) => ({
        ...p,
        reposted: nextReposted,
        repost_count: nextCount,
      })),
    }));

    try {
      const res = nextReposted ? await api.repostPost(postId) : await api.unrepostPost(postId);
      if (get().currentUser?.id !== expectedUserId) return;
      if (res.repost) {
        get().upsertPosts([res.repost]);
      }
      set((s) => ({
        posts: patchPostInMap(s.posts, postId, (p) => ({
          ...p,
          reposted: res.reposted,
          repost_count: res.repost_count,
        })),
      }));
    } catch (err) {
      if (get().currentUser?.id !== expectedUserId) return;
      set((s) => ({
        posts: patchPostInMap(s.posts, postId, (p) => ({
          ...p,
          reposted: prevReposted,
          repost_count: prevCount,
        })),
      }));
      if (isAPIError(err) && err.status === 401) {
        get().openAuthModal('login');
      } else {
        get().addToast(getErrorMessage(err, 'Could not update repost'), 'error');
      }
    } finally {
      inFlightActions.delete(actionKey);
    }
  },

  toggleBookmark: async (postId) => {
    const state = get();
    if (!state.currentUser) {
      state.openAuthModal('login');
      return;
    }

    const post = state.posts[postId];
    if (!post) return;

    const actionKey = `bookmark:${postId}`;
    if (inFlightActions.has(actionKey)) return;
    inFlightActions.add(actionKey);

    const expectedUserId = state.currentUser.id;
    const prevBookmarked = post.bookmarked;
    const prevCount = post.bookmark_count;
    const nextBookmarked = !prevBookmarked;
    const nextCount = Math.max(0, prevCount + (nextBookmarked ? 1 : -1));

    set((s) => ({
      posts: patchPostInMap(s.posts, postId, (p) => ({
        ...p,
        bookmarked: nextBookmarked,
        bookmark_count: nextCount,
      })),
    }));

    try {
      const res = nextBookmarked
        ? await api.bookmarkPost(postId)
        : await api.unbookmarkPost(postId);
      if (get().currentUser?.id !== expectedUserId) return;
      set((s) => ({
        posts: patchPostInMap(s.posts, postId, (p) => ({
          ...p,
          bookmarked: res.bookmarked,
          bookmark_count: res.bookmark_count,
        })),
      }));
      get().addToast(res.bookmarked ? 'Added to your Bookmarks' : 'Removed from your Bookmarks');
    } catch (err) {
      if (get().currentUser?.id !== expectedUserId) return;
      set((s) => ({
        posts: patchPostInMap(s.posts, postId, (p) => ({
          ...p,
          bookmarked: prevBookmarked,
          bookmark_count: prevCount,
        })),
      }));
      if (isAPIError(err) && err.status === 401) {
        get().openAuthModal('login');
      } else {
        get().addToast(getErrorMessage(err, 'Could not update bookmark'), 'error');
      }
    } finally {
      inFlightActions.delete(actionKey);
    }
  },

  deletePost: async (postId) => {
    const state = get();
    if (!state.currentUser) {
      state.openAuthModal('login');
      return;
    }

    const actionKey = `delete:${postId}`;
    if (inFlightActions.has(actionKey)) return;
    inFlightActions.add(actionKey);

    const expectedUserId = state.currentUser.id;
    const prevPost = state.posts[postId];
    const prevCurrentUser = state.currentUser;
    const isOwnPost = prevPost && prevPost.author_id === prevCurrentUser.id;

    // Optimistically remove
    state.removePost(postId);
    if (isOwnPost) {
      const decremented: User = {
        ...prevCurrentUser,
        post_count: Math.max(0, prevCurrentUser.post_count - 1),
      };
      get().setCurrentUser(decremented);
    }

    try {
      await api.deletePost(postId);
      if (get().currentUser?.id !== expectedUserId) return;
      get().addToast('Your post was deleted');
    } catch (err) {
      if (get().currentUser?.id !== expectedUserId) return;
      if (prevPost) {
        get().upsertPosts([prevPost]);
      }
      if (isOwnPost) {
        get().setCurrentUser(prevCurrentUser);
      }
      if (isAPIError(err) && err.status === 401) {
        get().openAuthModal('login');
      } else {
        get().addToast(getErrorMessage(err, 'Could not delete post'), 'error');
      }
    } finally {
      inFlightActions.delete(actionKey);
    }
  },

  toggleFollow: async (handle) => {
    const state = get();
    if (!state.currentUser) {
      state.openAuthModal('login');
      return;
    }

    const handleKey = handle.toLowerCase();
    if (state.currentUser.handle.toLowerCase() === handleKey) {
      return;
    }

    const actionKey = `follow:${handleKey}`;
    if (inFlightActions.has(actionKey)) return;
    inFlightActions.add(actionKey);

    const expectedUserId = state.currentUser.id;
    const target = state.usersByHandle[handleKey];
    const prevFollowing = Boolean(target?.is_following);
    const prevPending = Boolean(target?.follow_request_pending);
    const isProtectedFollow =
      !prevFollowing &&
      !prevPending &&
      Boolean(target?.is_protected) &&
      state.config.enable_protected_accounts !== false;
    const isCancelRequest = !prevFollowing && prevPending;
    const isUnfollow = prevFollowing;
    const isNormalFollow = !prevFollowing && !prevPending && !isProtectedFollow;

    const prevTarget = target;
    const prevMe = state.currentUser;

    // Optimistic update
    set((s) => {
      const usersByHandle = { ...s.usersByHandle };
      const usersById = { ...s.usersById };
      let currentUser = s.currentUser;

      if (target) {
        let updatedTarget: User;
        if (isCancelRequest) {
          updatedTarget = {
            ...target,
            is_following: false,
            follow_request_pending: false,
          };
        } else if (isProtectedFollow) {
          updatedTarget = {
            ...target,
            is_following: false,
            follow_request_pending: true,
          };
        } else {
          const nextFollowing = isNormalFollow;
          updatedTarget = {
            ...target,
            is_following: nextFollowing,
            follow_request_pending: false,
            follower_count: Math.max(0, target.follower_count + (nextFollowing ? 1 : -1)),
          };
        }
        usersByHandle[handleKey] = updatedTarget;
        usersById[updatedTarget.id] = updatedTarget;
      }

      if (currentUser && (isNormalFollow || isUnfollow)) {
        const delta = isNormalFollow ? 1 : -1;
        const updatedMe: User = {
          ...currentUser,
          following_count: Math.max(0, currentUser.following_count + delta),
        };
        currentUser = updatedMe;
        usersByHandle[updatedMe.handle.toLowerCase()] = updatedMe;
        usersById[updatedMe.id] = updatedMe;
      }

      return { usersByHandle, usersById, currentUser };
    });

    try {
      const res =
        isUnfollow || isCancelRequest
          ? await api.unfollowUser(handle)
          : await api.followUser(handle);

      if (get().currentUser?.id !== expectedUserId) return;

      const serverFollowing = Boolean(res.following);
      const serverRequested = Boolean(res.requested);

      set((s) => {
        const usersByHandle = { ...s.usersByHandle };
        const usersById = { ...s.usersById };
        let currentUser = s.currentUser;

        const currentTarget = s.usersByHandle[handleKey];
        if (currentTarget) {
          let followerCount = currentTarget.follower_count;
          // Reconcile if optimistic assumption differed from server (e.g. target turned protected)
          if (isNormalFollow && !serverFollowing && prevTarget) {
            followerCount = prevTarget.follower_count;
          } else if (isProtectedFollow && serverFollowing && prevTarget) {
            followerCount = prevTarget.follower_count + 1;
          }
          const synced: User = {
            ...currentTarget,
            is_following: serverFollowing,
            follow_request_pending: serverRequested,
            follower_count: followerCount,
          };
          usersByHandle[handleKey] = synced;
          usersById[synced.id] = synced;
        }

        if (currentUser) {
          if (isNormalFollow && !serverFollowing) {
            const restoredMe: User = {
              ...currentUser,
              following_count: prevMe.following_count,
            };
            currentUser = restoredMe;
            usersByHandle[restoredMe.handle.toLowerCase()] = restoredMe;
            usersById[restoredMe.id] = restoredMe;
          } else if (isProtectedFollow && serverFollowing) {
            const incrementedMe: User = {
              ...currentUser,
              following_count: prevMe.following_count + 1,
            };
            currentUser = incrementedMe;
            usersByHandle[incrementedMe.handle.toLowerCase()] = incrementedMe;
            usersById[incrementedMe.id] = incrementedMe;
          }
        }

        return { usersByHandle, usersById, currentUser };
      });

      if (isCancelRequest) {
        get().addToast(`Cancelled follow request to @${handle}`);
      } else if (serverRequested && !serverFollowing) {
        get().addToast(`Follow request sent to @${handle}`);
      }
    } catch (err) {
      if (get().currentUser?.id !== expectedUserId) return;

      // Rollback
      set((s) => {
        const usersByHandle = { ...s.usersByHandle };
        const usersById = { ...s.usersById };
        if (prevTarget) {
          usersByHandle[handleKey] = prevTarget;
          usersById[prevTarget.id] = prevTarget;
        }
        usersByHandle[prevMe.handle.toLowerCase()] = prevMe;
        usersById[prevMe.id] = prevMe;
        return { usersByHandle, usersById, currentUser: prevMe };
      });

      if (isAPIError(err) && err.status === 401) {
        get().openAuthModal('login');
      } else {
        get().addToast(getErrorMessage(err, 'Could not update follow status'), 'error');
      }
    } finally {
      inFlightActions.delete(actionKey);
    }
  },

  toggleMute: async (handle) => {
    const state = get();
    if (!state.currentUser) {
      state.openAuthModal('login');
      return;
    }

    const handleKey = handle.toLowerCase();
    if (state.currentUser.handle.toLowerCase() === handleKey) {
      return;
    }

    const actionKey = `mute:${handleKey}`;
    if (inFlightActions.has(actionKey)) return;
    inFlightActions.add(actionKey);

    const expectedUserId = state.currentUser.id;
    const target = state.usersByHandle[handleKey];
    const prevMuting = Boolean(target?.is_muting);
    const nextMuting = !prevMuting;
    const prevTarget = target;

    if (target) {
      set((s) => {
        const usersByHandle = { ...s.usersByHandle };
        const usersById = { ...s.usersById };
        const updated: User = { ...target, is_muting: nextMuting };
        usersByHandle[handleKey] = updated;
        usersById[updated.id] = updated;
        return { usersByHandle, usersById };
      });
    }

    try {
      const res = nextMuting ? await api.muteUser(handle) : await api.unmuteUser(handle);
      if (get().currentUser?.id !== expectedUserId) return;
      set((s) => {
        const currentTarget = s.usersByHandle[handleKey];
        if (!currentTarget) return s;
        const usersByHandle = { ...s.usersByHandle };
        const usersById = { ...s.usersById };
        const synced: User = { ...currentTarget, is_muting: res.muting };
        usersByHandle[handleKey] = synced;
        usersById[synced.id] = synced;
        return { usersByHandle, usersById };
      });
      get().addToast(res.muting ? `Muted @${handle}` : `Unmuted @${handle}`);
    } catch (err) {
      if (get().currentUser?.id !== expectedUserId) return;
      if (prevTarget) {
        set((s) => {
          const usersByHandle = { ...s.usersByHandle };
          const usersById = { ...s.usersById };
          usersByHandle[handleKey] = prevTarget;
          usersById[prevTarget.id] = prevTarget;
          return { usersByHandle, usersById };
        });
      }
      if (isAPIError(err) && err.status === 401) {
        get().openAuthModal('login');
      } else {
        get().addToast(getErrorMessage(err, 'Could not update mute status'), 'error');
      }
    } finally {
      inFlightActions.delete(actionKey);
    }
  },

  toggleBlock: async (handle) => {
    const state = get();
    if (!state.currentUser) {
      state.openAuthModal('login');
      return;
    }

    const handleKey = handle.toLowerCase();
    if (state.currentUser.handle.toLowerCase() === handleKey) {
      return;
    }

    const actionKey = `block:${handleKey}`;
    if (inFlightActions.has(actionKey)) return;
    inFlightActions.add(actionKey);

    const expectedUserId = state.currentUser.id;
    const target = state.usersByHandle[handleKey];
    const prevBlocking = Boolean(target?.is_blocking);
    const nextBlocking = !prevBlocking;
    const prevTarget = target;
    const prevMe = state.currentUser;

    // Optimistic update: blocking atomically removes mutual follows
    set((s) => {
      const usersByHandle = { ...s.usersByHandle };
      const usersById = { ...s.usersById };
      let currentUser = s.currentUser;

      if (target) {
        const wasFollowing = Boolean(target.is_following);
        const wasFollowedBy = Boolean(target.is_followed_by);
        const updatedTarget: User = {
          ...target,
          is_blocking: nextBlocking,
          is_following: nextBlocking ? false : target.is_following,
          is_followed_by: nextBlocking ? false : target.is_followed_by,
          follower_count:
            nextBlocking && wasFollowing
              ? Math.max(0, target.follower_count - 1)
              : target.follower_count,
          following_count:
            nextBlocking && wasFollowedBy
              ? Math.max(0, target.following_count - 1)
              : target.following_count,
        };
        usersByHandle[handleKey] = updatedTarget;
        usersById[updatedTarget.id] = updatedTarget;

        if (currentUser && nextBlocking && (wasFollowing || wasFollowedBy)) {
          const updatedMe: User = {
            ...currentUser,
            following_count: wasFollowing
              ? Math.max(0, currentUser.following_count - 1)
              : currentUser.following_count,
            follower_count: wasFollowedBy
              ? Math.max(0, currentUser.follower_count - 1)
              : currentUser.follower_count,
          };
          currentUser = updatedMe;
          usersByHandle[updatedMe.handle.toLowerCase()] = updatedMe;
          usersById[updatedMe.id] = updatedMe;
        }
      }

      return { usersByHandle, usersById, currentUser };
    });

    try {
      const res = nextBlocking ? await api.blockUser(handle) : await api.unblockUser(handle);
      if (get().currentUser?.id !== expectedUserId) return;
      set((s) => {
        const currentTarget = s.usersByHandle[handleKey];
        if (!currentTarget) return s;
        const usersByHandle = { ...s.usersByHandle };
        const usersById = { ...s.usersById };
        const synced: User = {
          ...currentTarget,
          is_blocking: res.blocking,
          is_following: res.blocking ? false : currentTarget.is_following,
          is_followed_by: res.blocking ? false : currentTarget.is_followed_by,
        };
        usersByHandle[handleKey] = synced;
        usersById[synced.id] = synced;
        return { usersByHandle, usersById };
      });
      get().addToast(res.blocking ? `Blocked @${handle}` : `Unblocked @${handle}`);
    } catch (err) {
      if (get().currentUser?.id !== expectedUserId) return;
      set((s) => {
        const usersByHandle = { ...s.usersByHandle };
        const usersById = { ...s.usersById };
        if (prevTarget) {
          usersByHandle[handleKey] = prevTarget;
          usersById[prevTarget.id] = prevTarget;
        }
        usersByHandle[prevMe.handle.toLowerCase()] = prevMe;
        usersById[prevMe.id] = prevMe;
        return { usersByHandle, usersById, currentUser: prevMe };
      });

      if (isAPIError(err) && err.status === 401) {
        get().openAuthModal('login');
      } else {
        get().addToast(getErrorMessage(err, 'Could not update block status'), 'error');
      }
    } finally {
      inFlightActions.delete(actionKey);
    }
  },

  bumpPendingNewPosts: (feed, delta = 1) =>
    set((state) => {
      if (feed === 'latest' && state.config.enable_global_latest_tab === false) {
        return state;
      }
      return {
        pendingNewPosts: {
          ...state.pendingNewPosts,
          [feed]: Math.max(0, state.pendingNewPosts[feed] + delta),
        },
      };
    }),

  clearPendingNewPosts: (feed) =>
    set((state) => {
      if (state.pendingNewPosts[feed] === 0) return state;
      return {
        pendingNewPosts: {
          ...state.pendingNewPosts,
          [feed]: 0,
        },
      };
    }),

  setUnreadNotifications: (n) => set({ unreadNotifications: Math.max(0, n) }),

  setUnreadDMs: (n) => set({ unreadDMs: Math.max(0, n) }),

  fetchActiveTags: async () => {
    const { config, currentUser } = get();
    if (
      config.setup_completed === false ||
      (!currentUser && config.allow_guest_browsing === false)
    ) {
      set({ activeTags: [] });
      return;
    }
    try {
      const { tags } = await api.getActiveTags();
      const latest = get();
      if (
        latest.config.setup_completed === false ||
        (!latest.currentUser && latest.config.allow_guest_browsing === false)
      ) {
        return;
      }
      set({ activeTags: Array.isArray(tags) ? tags : [] });
    } catch {
      // Preserve previously loaded tags on transient network error
    }
  },

  fetchPinnedLists: async () => {
    const expectedUserId = get().currentUser?.id;
    if (!expectedUserId) {
      set({ pinnedLists: [] });
      return;
    }
    try {
      const { lists } = await api.listPinnedLists();
      if (get().currentUser?.id !== expectedUserId) return;
      set({ pinnedLists: Array.isArray(lists) ? lists : [] });
    } catch {
      // Preserve previously loaded pinned lists on transient error
    }
  },

  openCompose: (opts) => {
    const state = get();
    if (!state.currentUser) {
      state.openAuthModal('login');
      return;
    }
    set({
      composeModal: {
        open: true,
        replyTo: opts?.replyTo ?? null,
        quoteOf: opts?.quoteOf ?? null,
      },
    });
  },

  closeCompose: () =>
    set({
      composeModal: { open: false, replyTo: null, quoteOf: null },
    }),

  openReportModal: (opts) => {
    const state = get();
    if (!state.currentUser) {
      state.openAuthModal('login');
      return;
    }
    set({
      reportModal: {
        open: true,
        targetPost: opts.targetPost ?? null,
        targetUser: opts.targetUser ?? null,
      },
    });
  },

  closeReportModal: () =>
    set({
      reportModal: { open: false, targetPost: null, targetUser: null },
    }),

  setDisplayModalOpen: (v) => set({ displayModalOpen: v }),

  setShortcutsModalOpen: (v) => set({ shortcutsModalOpen: v }),

  openLightbox: (media, index = 0) => {
    if (!media || media.length === 0) return;
    const clampedIndex = Math.max(0, Math.min(index, media.length - 1));
    set({ lightbox: { media, index: clampedIndex } });
  },

  closeLightbox: () => set({ lightbox: null }),

  addToast: (message, tone = 'default') => {
    toastCounter += 1;
    const id = `tw-toast-${Date.now()}-${toastCounter}`;
    const durationMs = tone === 'error' ? 4500 : 3000;

    set((state) => {
      const next = [...state.toasts, { id, message, tone }];
      // Cap simultaneous toasts to keep UI crisp
      return { toasts: next.slice(-4) };
    });

    const timer = setTimeout(() => {
      toastTimers.delete(id);
      get().dismissToast(id);
    }, durationMs);
    toastTimers.set(id, timer);

    return id;
  },

  dismissToast: (id) => {
    const timer = toastTimers.get(id);
    if (timer !== undefined) {
      clearTimeout(timer);
      toastTimers.delete(id);
    }
    set((state) => ({
      toasts: state.toasts.filter((t) => t.id !== id),
    }));
  },

  setFocusedPostId: (id) => set({ focusedPostId: id }),
}));
