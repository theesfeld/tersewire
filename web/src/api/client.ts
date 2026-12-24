import type {
  APIError,
  APIErrorCode,
  ActiveTag,
  CreatePostRequest,
  CursorPage,
  LoginRequest,
  Media,
  NotificationPage,
  Post,
  ServerConfig,
  SignupRequest,
  ThreadResponse,
  UpdateProfileRequest,
  User,
} from '../types/api';

export type ProfileTab = 'posts' | 'replies' | 'media' | 'likes';
export type NotificationFilter = 'all' | 'mentions';

export interface HealthResponse {
  status: string;
  postgres: string;
  redis: string;
}

export interface AuthResponse {
  user: User;
  token: string;
}

export interface FollowResponse {
  following: boolean;
}

export interface BlockResponse {
  blocking: boolean;
}

export interface MuteResponse {
  muting: boolean;
}

export interface LikeResponse {
  liked: boolean;
  like_count: number;
}

export interface RepostResponse {
  reposted: boolean;
  repost_count: number;
  repost?: Post;
}

export interface BookmarkResponse {
  bookmarked: boolean;
  bookmark_count: number;
}

export interface RecordViewsResponse {
  accepted: number;
}

export interface UnreadCountResponse {
  unread_count: number;
}

/**
 * Typed API error representing standardized Tersewire HTTP / domain errors.
 */
export class TersewireAPIError extends Error {
  readonly status: number;
  readonly code: APIErrorCode;

  constructor(status: number, code: APIErrorCode, message: string) {
    super(message);
    this.name = 'TersewireAPIError';
    this.status = status;
    this.code = code;
    Object.setPrototypeOf(this, TersewireAPIError.prototype);
  }
}

export function isAPIError(err: unknown): err is TersewireAPIError {
  return err instanceof TersewireAPIError;
}

const API_BASE = '/api/v1';

function defaultErrorCode(status: number): APIErrorCode {
  switch (status) {
    case 401:
      return 'UNAUTHORIZED';
    case 403:
      return 'FORBIDDEN';
    case 404:
      return 'NOT_FOUND';
    case 409:
      return 'CONFLICT';
    case 422:
      return 'VALIDATION_ERROR';
    case 429:
      return 'RATE_LIMITED';
    default:
      return 'INTERNAL_ERROR';
  }
}

function buildQuery(params: Record<string, string | number | undefined>): string {
  const qs = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined && value !== '') {
      qs.set(key, String(value));
    }
  }
  const encoded = qs.toString();
  return encoded ? `?${encoded}` : '';
}

interface RequestOptions {
  method?: 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE';
  body?: unknown;
  formData?: FormData;
  signal?: AbortSignal;
  keepalive?: boolean;
}

async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const { method = 'GET', body, formData, signal, keepalive } = options;

  const headers: Record<string, string> = {
    Accept: 'application/json',
  };

  let fetchBody: BodyInit | undefined;
  if (formData) {
    fetchBody = formData;
  } else if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    fetchBody = JSON.stringify(body);
  }

  let response: Response;
  try {
    response = await fetch(`${API_BASE}${path}`, {
      method,
      credentials: 'include',
      headers,
      body: fetchBody,
      signal,
      keepalive,
    });
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw err;
    }
    throw new TersewireAPIError(
      0,
      'NETWORK_ERROR',
      'Unable to reach Tersewire server. Check your connection and try again.',
    );
  }

  if (response.status === 204) {
    return undefined as T;
  }

  const contentType = response.headers.get('content-type') ?? '';
  const isJson = contentType.includes('application/json');

  let parsed: unknown = null;
  if (isJson) {
    try {
      parsed = await response.json();
    } catch {
      parsed = null;
    }
  }

  if (!response.ok) {
    const apiErr = parsed as Partial<APIError> | null;
    const code = apiErr?.error?.code ?? defaultErrorCode(response.status);
    const message =
      apiErr?.error?.message || response.statusText || `Request failed (${response.status})`;
    throw new TersewireAPIError(response.status, code, message);
  }

  return parsed as T;
}

/* ============================================================================
 * Health & Config
 * ============================================================================ */

export function getConfig(signal?: AbortSignal): Promise<ServerConfig> {
  return request<ServerConfig>('/config', { signal });
}

export function getHealth(signal?: AbortSignal): Promise<HealthResponse> {
  return request<HealthResponse>('/health', { signal });
}

/* ============================================================================
 * Auth (Gizmoduck)
 * ============================================================================ */

export function register(dto: SignupRequest): Promise<AuthResponse> {
  return request<AuthResponse>('/auth/register', { method: 'POST', body: dto });
}

export function login(dto: LoginRequest): Promise<AuthResponse> {
  return request<AuthResponse>('/auth/login', { method: 'POST', body: dto });
}

export function logout(): Promise<void> {
  return request<void>('/auth/logout', { method: 'POST' });
}

export function getMe(signal?: AbortSignal): Promise<{ user: User }> {
  return request<{ user: User }>('/auth/me', { signal });
}

/* ============================================================================
 * Users & Profiles (Gizmoduck)
 * ============================================================================ */

export function getUser(handle: string, signal?: AbortSignal): Promise<{ user: User }> {
  return request<{ user: User }>(`/users/${encodeURIComponent(handle)}`, { signal });
}

export function updateMe(dto: UpdateProfileRequest): Promise<{ user: User }> {
  return request<{ user: User }>('/users/me', { method: 'PATCH', body: dto });
}

export function getUserPosts(
  handle: string,
  tab: ProfileTab = 'posts',
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<Post>> {
  const qs = buildQuery({ tab, cursor, limit });
  return request<CursorPage<Post>>(`/users/${encodeURIComponent(handle)}/posts${qs}`, { signal });
}

export function getFollowers(
  handle: string,
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<User>> {
  const qs = buildQuery({ cursor, limit });
  return request<CursorPage<User>>(`/users/${encodeURIComponent(handle)}/followers${qs}`, {
    signal,
  });
}

export function getFollowing(
  handle: string,
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<User>> {
  const qs = buildQuery({ cursor, limit });
  return request<CursorPage<User>>(`/users/${encodeURIComponent(handle)}/following${qs}`, {
    signal,
  });
}

export function getMutedUsers(
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<User>> {
  const qs = buildQuery({ cursor, limit });
  return request<CursorPage<User>>(`/users/me/muted${qs}`, { signal });
}

export function getBlockedUsers(
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<User>> {
  const qs = buildQuery({ cursor, limit });
  return request<CursorPage<User>>(`/users/me/blocked${qs}`, { signal });
}

/* ============================================================================
 * Social Graph (Flock)
 * ============================================================================ */

export function followUser(handle: string): Promise<FollowResponse> {
  return request<FollowResponse>(`/users/${encodeURIComponent(handle)}/follow`, {
    method: 'POST',
  });
}

export function unfollowUser(handle: string): Promise<FollowResponse> {
  return request<FollowResponse>(`/users/${encodeURIComponent(handle)}/follow`, {
    method: 'DELETE',
  });
}

export function blockUser(handle: string): Promise<BlockResponse> {
  return request<BlockResponse>(`/users/${encodeURIComponent(handle)}/block`, {
    method: 'POST',
  });
}

export function unblockUser(handle: string): Promise<BlockResponse> {
  return request<BlockResponse>(`/users/${encodeURIComponent(handle)}/block`, {
    method: 'DELETE',
  });
}

export function muteUser(handle: string): Promise<MuteResponse> {
  return request<MuteResponse>(`/users/${encodeURIComponent(handle)}/mute`, {
    method: 'POST',
  });
}

export function unmuteUser(handle: string): Promise<MuteResponse> {
  return request<MuteResponse>(`/users/${encodeURIComponent(handle)}/mute`, {
    method: 'DELETE',
  });
}

/* ============================================================================
 * Posts (Tweetypie)
 * ============================================================================ */

export function createPost(dto: CreatePostRequest): Promise<{ post: Post }> {
  return request<{ post: Post }>('/posts', { method: 'POST', body: dto });
}

export function getThread(
  postId: string,
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<ThreadResponse> {
  const qs = buildQuery({ cursor, limit });
  return request<ThreadResponse>(`/posts/${encodeURIComponent(postId)}${qs}`, { signal });
}

export function deletePost(postId: string): Promise<void> {
  return request<void>(`/posts/${encodeURIComponent(postId)}`, { method: 'DELETE' });
}

/* ============================================================================
 * Timelines (TLS — Pure Reverse-Chronological)
 * ============================================================================ */

export function getFollowingTimeline(
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<Post>> {
  const qs = buildQuery({ cursor, limit });
  return request<CursorPage<Post>>(`/timelines/following${qs}`, { signal });
}

export function getLatestTimeline(
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<Post>> {
  const qs = buildQuery({ cursor, limit });
  return request<CursorPage<Post>>(`/timelines/latest${qs}`, { signal });
}

/* ============================================================================
 * Engagement & Plain View Counter
 * ============================================================================ */

export function likePost(id: string): Promise<LikeResponse> {
  return request<LikeResponse>(`/posts/${encodeURIComponent(id)}/like`, { method: 'POST' });
}

export function unlikePost(id: string): Promise<LikeResponse> {
  return request<LikeResponse>(`/posts/${encodeURIComponent(id)}/like`, { method: 'DELETE' });
}

export function repostPost(id: string): Promise<RepostResponse> {
  return request<RepostResponse>(`/posts/${encodeURIComponent(id)}/repost`, { method: 'POST' });
}

export function unrepostPost(id: string): Promise<RepostResponse> {
  return request<RepostResponse>(`/posts/${encodeURIComponent(id)}/repost`, { method: 'DELETE' });
}

export function bookmarkPost(id: string): Promise<BookmarkResponse> {
  return request<BookmarkResponse>(`/posts/${encodeURIComponent(id)}/bookmark`, { method: 'POST' });
}

export function unbookmarkPost(id: string): Promise<BookmarkResponse> {
  return request<BookmarkResponse>(`/posts/${encodeURIComponent(id)}/bookmark`, {
    method: 'DELETE',
  });
}

export function getBookmarks(
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<Post>> {
  const qs = buildQuery({ cursor, limit });
  return request<CursorPage<Post>>(`/bookmarks${qs}`, { signal });
}

export function clearBookmarks(): Promise<void> {
  return request<void>('/bookmarks', { method: 'DELETE' });
}

export function recordViews(
  postIds: string[],
  options?: { keepalive?: boolean },
): Promise<RecordViewsResponse> {
  return request<RecordViewsResponse>('/posts/views', {
    method: 'POST',
    body: { post_ids: postIds },
    keepalive: options?.keepalive,
  });
}

/* ============================================================================
 * Search & Explore (Earlybird)
 * ============================================================================ */

export function searchPosts(
  q: string,
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<Post>> {
  const qs = buildQuery({ q, type: 'latest', cursor, limit });
  return request<CursorPage<Post>>(`/search${qs}`, { signal });
}

export function searchPeople(
  q: string,
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<User>> {
  const qs = buildQuery({ q, type: 'people', cursor, limit });
  return request<CursorPage<User>>(`/search${qs}`, { signal });
}

export function getActiveTags(
  limit?: number,
  signal?: AbortSignal,
): Promise<{ tags: ActiveTag[] }> {
  const qs = buildQuery({ limit });
  return request<{ tags: ActiveTag[] }>(`/explore/tags${qs}`, { signal });
}

/* ============================================================================
 * Media (Local Disk)
 * ============================================================================ */

export function uploadMedia(file: File, altText?: string): Promise<{ media: Media }> {
  const formData = new FormData();
  formData.append('file', file);
  if (altText !== undefined && altText !== '') {
    formData.append('alt_text', altText);
  }
  return request<{ media: Media }>('/media', {
    method: 'POST',
    formData,
  });
}

/* ============================================================================
 * Notifications
 * ============================================================================ */

export function getNotifications(
  filter: NotificationFilter = 'all',
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<NotificationPage> {
  const qs = buildQuery({ filter, cursor, limit });
  return request<NotificationPage>(`/notifications${qs}`, { signal });
}

export function getUnreadNotificationCount(
  signal?: AbortSignal,
): Promise<UnreadCountResponse> {
  return request<UnreadCountResponse>('/notifications/unread-count', { signal });
}

export function markNotificationsRead(maxId?: string): Promise<UnreadCountResponse> {
  const body = maxId ? { up_to_id: maxId } : {};
  return request<UnreadCountResponse>('/notifications/read', {
    method: 'POST',
    body,
  });
}

/**
 * Grouped API client export for ergonomic `api.<method>(...)` usage.
 */
export const api = {
  getConfig,
  getHealth,
  register,
  login,
  logout,
  getMe,
  getUser,
  updateMe,
  getUserPosts,
  getFollowers,
  getFollowing,
  getMutedUsers,
  getBlockedUsers,
  followUser,
  unfollowUser,
  blockUser,
  unblockUser,
  muteUser,
  unmuteUser,
  createPost,
  getThread,
  deletePost,
  getFollowingTimeline,
  getLatestTimeline,
  likePost,
  unlikePost,
  repostPost,
  unrepostPost,
  bookmarkPost,
  unbookmarkPost,
  getBookmarks,
  clearBookmarks,
  recordViews,
  searchPosts,
  searchPeople,
  getActiveTags,
  uploadMedia,
  getNotifications,
  getUnreadNotificationCount,
  markNotificationsRead,
} as const;
