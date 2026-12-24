import type {
  APIError,
  APIErrorCode,
  ActiveTag,
  AdminConfigExport,
  AdminOverview,
  AdminSettingsPatch,
  AuditLogEntry,
  CacheTestResponse,
  CreateInviteDTO,
  CreatePostRequest,
  CreateReportDTO,
  CursorPage,
  DBTestResponse,
  InstanceSettings,
  InviteCode,
  LoginRequest,
  MaintenanceAction,
  MaintenanceResult,
  Media,
  NotificationPage,
  Post,
  RegisterDTO,
  Report,
  ReportStatus,
  ResolveReportDTO,
  RulesResponse,
  SMTPTestRequest,
  SMTPTestResponse,
  ServerConfig,
  SetupCompleteDTO,
  SetupCompleteResponse,
  SetupStatus,
  ThreadResponse,
  UpdateProfileRequest,
  User,
  UserRole,
} from '../types/api';

export type ProfileTab = 'posts' | 'replies' | 'media' | 'likes';
export type NotificationFilter = 'all' | 'mentions';

export interface HealthResponse {
  status: string;
  postgres: string;
  redis: string;
  bootstrap_mode?: boolean;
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

export interface ForceLogoutResponse {
  revoked_sessions: number;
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
  headers?: Record<string, string>;
  signal?: AbortSignal;
  keepalive?: boolean;
}

async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const { method = 'GET', body, formData, headers: extraHeaders, signal, keepalive } = options;

  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...extraHeaders,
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
 * Health, Config & Public Instance Rules
 * ============================================================================ */

export function getConfig(signal?: AbortSignal): Promise<ServerConfig> {
  return request<ServerConfig>('/config', { signal });
}

export function getHealth(signal?: AbortSignal): Promise<HealthResponse> {
  return request<HealthResponse>('/health', { signal });
}

export function getRules(signal?: AbortSignal): Promise<RulesResponse> {
  return request<RulesResponse>('/rules', { signal });
}

/* ============================================================================
 * Moderation Reports (Authenticated Users)
 * ============================================================================ */

export function createReport(dto: CreateReportDTO): Promise<{ report: Report }> {
  return request<{ report: Report }>('/reports', {
    method: 'POST',
    body: dto,
  });
}

/* ============================================================================
 * Auth (Gizmoduck)
 * ============================================================================ */

export function register(dto: RegisterDTO): Promise<AuthResponse> {
  const payload: RegisterDTO = {
    handle: dto.handle,
    display_name: dto.display_name,
    email: dto.email,
    password: dto.password,
  };
  if (dto.invite_code && dto.invite_code.trim() !== '') {
    payload.invite_code = dto.invite_code.trim();
  }
  return request<AuthResponse>('/auth/register', { method: 'POST', body: payload });
}

export function login(dto: LoginRequest): Promise<AuthResponse> {
  return request<AuthResponse>('/auth/login', { method: 'POST', body: dto });
}

export function logout(): Promise<void> {
  return request<void>('/auth/logout', { method: 'POST' });
}

export async function getMe(signal?: AbortSignal): Promise<User | null> {
  try {
    const res = await request<{ user: User | null }>('/auth/me', { signal });
    return res?.user ?? null;
  } catch (err) {
    if (isAPIError(err) && err.status === 401) {
      return null;
    }
    throw err;
  }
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

/* ============================================================================
 * Guided First-Run Setup & Pre-Boot Storage Probes
 * ============================================================================ */

export function getSetupStatus(signal?: AbortSignal): Promise<SetupStatus> {
  return request<SetupStatus>('/setup/status', { signal });
}

export function testSetupDB(databaseUrl: string, setupToken?: string): Promise<DBTestResponse> {
  const trimmedToken = setupToken?.trim();
  return request<DBTestResponse>('/setup/test-db', {
    method: 'POST',
    body: {
      database_url: databaseUrl,
      ...(trimmedToken ? { setup_token: trimmedToken } : {}),
    },
    headers: trimmedToken ? { 'X-Setup-Token': trimmedToken } : undefined,
  });
}

export function testSetupCache(redisUrl: string, setupToken?: string): Promise<CacheTestResponse> {
  const trimmedToken = setupToken?.trim();
  return request<CacheTestResponse>('/setup/test-cache', {
    method: 'POST',
    body: {
      redis_url: redisUrl,
      ...(trimmedToken ? { setup_token: trimmedToken } : {}),
    },
    headers: trimmedToken ? { 'X-Setup-Token': trimmedToken } : undefined,
  });
}

export function completeSetup(dto: SetupCompleteDTO): Promise<SetupCompleteResponse> {
  return request<SetupCompleteResponse>('/setup/complete', {
    method: 'POST',
    body: dto,
  });
}

/* ============================================================================
 * Superadmin & Moderation Control Plane (Operational Only)
 * ============================================================================ */

export function getAdminOverview(signal?: AbortSignal): Promise<AdminOverview> {
  return request<AdminOverview>('/admin/overview', { signal });
}

export function getAdminSettings(
  signal?: AbortSignal,
): Promise<{ settings: InstanceSettings; config: ServerConfig }> {
  return request<{ settings: InstanceSettings; config: ServerConfig }>('/admin/settings', {
    signal,
  });
}

export function updateAdminSettings(
  patch: AdminSettingsPatch,
): Promise<{ settings: InstanceSettings; config: ServerConfig }> {
  return request<{ settings: InstanceSettings; config: ServerConfig }>('/admin/settings', {
    method: 'PATCH',
    body: patch,
  });
}

export function testAdminSMTP(dto: SMTPTestRequest): Promise<SMTPTestResponse> {
  return request<SMTPTestResponse>('/admin/test-smtp', {
    method: 'POST',
    body: dto,
  });
}

export function listInvites(signal?: AbortSignal): Promise<{ invites: InviteCode[] }> {
  return request<{ invites: InviteCode[] }>('/admin/invites', { signal });
}

export function createInvite(dto: CreateInviteDTO): Promise<{ invite: InviteCode }> {
  return request<{ invite: InviteCode }>('/admin/invites', {
    method: 'POST',
    body: dto,
  });
}

export function revokeInvite(code: string): Promise<void> {
  return request<void>(`/admin/invites/${encodeURIComponent(code)}`, {
    method: 'DELETE',
  });
}

export function listAdminUsers(
  q?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<{ users: User[] }> {
  const qs = buildQuery({ q, limit });
  return request<{ users: User[] }>(`/admin/users${qs}`, { signal });
}

export function suspendUser(handle: string): Promise<{ user: User }> {
  return request<{ user: User }>(`/admin/users/${encodeURIComponent(handle)}/suspend`, {
    method: 'POST',
  });
}

export function restoreUser(handle: string): Promise<{ user: User }> {
  return request<{ user: User }>(`/admin/users/${encodeURIComponent(handle)}/restore`, {
    method: 'POST',
  });
}

export function setUserRole(handle: string, role: UserRole): Promise<{ user: User }> {
  return request<{ user: User }>(`/admin/users/${encodeURIComponent(handle)}/role`, {
    method: 'POST',
    body: { role },
  });
}

export function forceLogoutUser(handle: string): Promise<ForceLogoutResponse> {
  return request<ForceLogoutResponse>(`/admin/users/${encodeURIComponent(handle)}/force-logout`, {
    method: 'POST',
  });
}

export function deleteAdminUser(handle: string): Promise<void> {
  return request<void>(`/admin/users/${encodeURIComponent(handle)}`, {
    method: 'DELETE',
  });
}

export function listAdminReports(
  status?: ReportStatus | 'all',
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<Report>> {
  const qs = buildQuery({ status, cursor, limit });
  return request<CursorPage<Report>>(`/admin/reports${qs}`, { signal });
}

export function resolveAdminReport(
  id: string,
  dto: ResolveReportDTO,
): Promise<{ report: Report }> {
  return request<{ report: Report }>(`/admin/reports/${encodeURIComponent(id)}/resolve`, {
    method: 'POST',
    body: dto,
  });
}

export function runMaintenance(action: MaintenanceAction): Promise<MaintenanceResult> {
  return request<MaintenanceResult>(`/admin/maintenance/${encodeURIComponent(action)}`, {
    method: 'POST',
  });
}

export function exportAdminConfig(signal?: AbortSignal): Promise<AdminConfigExport> {
  return request<AdminConfigExport>('/admin/export-config', { signal });
}

export function listAuditLogs(
  action?: string,
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<AuditLogEntry>> {
  const qs = buildQuery({ action, cursor, limit });
  return request<CursorPage<AuditLogEntry>>(`/admin/audit-logs${qs}`, { signal });
}

/**
 * Grouped API client export for ergonomic `api.<method>(...)` usage.
 */
export const api = {
  getConfig,
  getHealth,
  getRules,
  createReport,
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
  getSetupStatus,
  testSetupDB,
  testSetupCache,
  completeSetup,
  getAdminOverview,
  getAdminSettings,
  updateAdminSettings,
  testAdminSMTP,
  listInvites,
  createInvite,
  revokeInvite,
  listAdminUsers,
  suspendUser,
  restoreUser,
  setUserRole,
  forceLogoutUser,
  deleteAdminUser,
  listAdminReports,
  resolveAdminReport,
  runMaintenance,
  exportAdminConfig,
  listAuditLogs,
} as const;
