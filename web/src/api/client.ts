import { withBasePath } from '../lib/basePath';
import type {
  APIError,
  APIErrorCode,
  AccountSettingsPatch,
  ActiveTag,
  AddMutedWordDTO,
  AdminConfigExport,
  AdminOverview,
  AdminSettingsPatch,
  AuditLogEntry,
  BookmarkFolder,
  CacheTestResponse,
  CountryInfo,
  CreateInviteDTO,
  CreateListDTO,
  CreatePostRequest,
  CreateReportDTO,
  CreateStarterPackDTO,
  CursorPage,
  DBTestResponse,
  DMConversation,
  DMMessage,
  DraftDTO,
  FollowRequest,
  GeoIPStatus,
  GeoIPTestResponse,
  InstanceSettings,
  InviteCode,
  LoginRequest,
  LoginResponse,
  MaintenanceAction,
  MaintenanceResult,
  Media,
  MutedWord,
  NotificationPage,
  Poll,
  Post,
  PostDraft,
  PostEdit,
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
  StarterPack,
  TOTPSetupResponse,
  ThreadResponse,
  TimelineMarker,
  UpdateListDTO,
  UpdateProfileRequest,
  User,
  UserList,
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
  requested?: boolean;
}

export interface GeoIPStatusResponse extends GeoIPStatus {
  countries: CountryInfo[];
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

const API_BASE_PATH = '/api/v1';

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
    response = await fetch(`${withBasePath(API_BASE_PATH)}${path}`, {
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

export function login(dto: LoginRequest): Promise<LoginResponse> {
  return request<LoginResponse>('/auth/login', { method: 'POST', body: dto });
}

export function verify2FA(challengeToken: string, code: string): Promise<AuthResponse> {
  return request<AuthResponse>('/auth/2fa/verify', {
    method: 'POST',
    body: { challenge_token: challengeToken, code },
  });
}

export function begin2FASetup(): Promise<TOTPSetupResponse> {
  return request<TOTPSetupResponse>('/auth/2fa/setup', { method: 'POST' });
}

export function confirm2FASetup(code: string): Promise<{ recovery_codes: string[] }> {
  return request<{ recovery_codes: string[] }>('/auth/2fa/confirm', {
    method: 'POST',
    body: { code },
  });
}

export function disable2FA(password: string, code: string): Promise<void> {
  return request<void>('/auth/2fa/disable', {
    method: 'POST',
    body: { password, code },
  });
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
  folderId?: string,
  q?: string,
  signal?: AbortSignal,
): Promise<CursorPage<Post>> {
  const qs = buildQuery({ cursor, limit, folder_id: folderId, q });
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

/* ============================================================================
 * Tersewire v2 — Account Privacy, Export, Follow Requests & Pinning
 * ============================================================================ */

export function updateAccountSettings(patch: AccountSettingsPatch): Promise<{ user: User }> {
  return request<{ user: User }>('/users/me/settings', {
    method: 'PATCH',
    body: patch,
  });
}

export async function downloadAccountExport(): Promise<Blob> {
  let response: Response;
  try {
    response = await fetch(`${withBasePath(API_BASE_PATH)}/me/export`, {
      method: 'GET',
      credentials: 'include',
      headers: { Accept: 'application/json' },
    });
  } catch {
    throw new TersewireAPIError(
      0,
      'NETWORK_ERROR',
      'Unable to reach Tersewire server. Check your connection and try again.',
    );
  }

  if (!response.ok) {
    let parsed: Partial<APIError> | null = null;
    try {
      parsed = (await response.json()) as Partial<APIError>;
    } catch {
      parsed = null;
    }
    const code = parsed?.error?.code ?? defaultErrorCode(response.status);
    const message =
      parsed?.error?.message || response.statusText || `Export failed (${response.status})`;
    throw new TersewireAPIError(response.status, code, message);
  }

  const blob = await response.blob();
  if (typeof document !== 'undefined') {
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = 'tersewire-export.json';
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  return blob;
}

export function listFollowRequests(
  signal?: AbortSignal,
): Promise<{ requests: FollowRequest[] }> {
  return request<{ requests: FollowRequest[] }>('/follow-requests', { signal });
}

export function approveFollowRequest(handle: string): Promise<{ approved: boolean }> {
  return request<{ approved: boolean }>(
    `/follow-requests/${encodeURIComponent(handle)}/approve`,
    { method: 'POST' },
  );
}

export function declineFollowRequest(handle: string): Promise<void> {
  return request<void>(`/follow-requests/${encodeURIComponent(handle)}`, {
    method: 'DELETE',
  });
}

export function pinPost(id: string): Promise<{ pinned_post_id: string }> {
  return request<{ pinned_post_id: string }>(`/posts/${encodeURIComponent(id)}/pin`, {
    method: 'POST',
  });
}

export function unpinPost(id: string): Promise<void> {
  return request<void>(`/posts/${encodeURIComponent(id)}/pin`, {
    method: 'DELETE',
  });
}

/* ============================================================================
 * Tersewire v2 — Post Editing & Native Polls
 * ============================================================================ */

export function editPost(id: string, body: string): Promise<{ post: Post }> {
  return request<{ post: Post }>(`/posts/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: { body },
  });
}

export function getPostHistory(
  id: string,
  signal?: AbortSignal,
): Promise<{ edits: PostEdit[] }> {
  return request<{ edits: PostEdit[] }>(`/posts/${encodeURIComponent(id)}/history`, {
    signal,
  });
}

export function votePoll(postId: string, optionPosition: number): Promise<{ poll: Poll }> {
  return request<{ poll: Poll }>(`/posts/${encodeURIComponent(postId)}/poll/vote`, {
    method: 'POST',
    body: { option_position: optionPosition },
  });
}

/* ============================================================================
 * Tersewire v2 — Muted Words
 * ============================================================================ */

export function listMutedWords(signal?: AbortSignal): Promise<{ muted_words: MutedWord[] }> {
  return request<{ muted_words: MutedWord[] }>('/me/muted-words', { signal });
}

export function addMutedWord(dto: AddMutedWordDTO): Promise<{ muted_word: MutedWord }> {
  return request<{ muted_word: MutedWord }>('/me/muted-words', {
    method: 'POST',
    body: dto,
  });
}

export function deleteMutedWord(id: string): Promise<void> {
  return request<void>(`/me/muted-words/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

/* ============================================================================
 * Tersewire v2 — Bookmark Folders
 * ============================================================================ */

export function listBookmarkFolders(
  signal?: AbortSignal,
): Promise<{ folders: BookmarkFolder[] }> {
  return request<{ folders: BookmarkFolder[] }>('/bookmark-folders', { signal });
}

export function createBookmarkFolder(name: string): Promise<{ folder: BookmarkFolder }> {
  return request<{ folder: BookmarkFolder }>('/bookmark-folders', {
    method: 'POST',
    body: { name },
  });
}

export function renameBookmarkFolder(
  id: string,
  name: string,
): Promise<{ folder: BookmarkFolder }> {
  return request<{ folder: BookmarkFolder }>(`/bookmark-folders/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: { name },
  });
}

export function deleteBookmarkFolder(id: string): Promise<void> {
  return request<void>(`/bookmark-folders/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

export function assignBookmarkFolder(postId: string, folderId: string | null): Promise<void> {
  return request<void>(`/bookmarks/${encodeURIComponent(postId)}`, {
    method: 'PATCH',
    body: { folder_id: folderId },
  });
}

/* ============================================================================
 * Tersewire v2 — Drafts & Scheduled Posts
 * ============================================================================ */

export function listDrafts(signal?: AbortSignal): Promise<{ drafts: PostDraft[] }> {
  return request<{ drafts: PostDraft[] }>('/drafts', { signal });
}

export function createDraft(dto: DraftDTO): Promise<{ draft: PostDraft }> {
  return request<{ draft: PostDraft }>('/drafts', {
    method: 'POST',
    body: dto,
  });
}

export function updateDraft(id: string, dto: DraftDTO): Promise<{ draft: PostDraft }> {
  return request<{ draft: PostDraft }>(`/drafts/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: dto,
  });
}

export function deleteDraft(id: string): Promise<void> {
  return request<void>(`/drafts/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

/* ============================================================================
 * Tersewire v2 — Chronological Lists & Pinned Lists
 * ============================================================================ */

export function listLists(
  owner?: string,
  signal?: AbortSignal,
): Promise<{ lists: UserList[] }> {
  const qs = buildQuery({ owner });
  return request<{ lists: UserList[] }>(`/lists${qs}`, { signal });
}

export function listPinnedLists(signal?: AbortSignal): Promise<{ lists: UserList[] }> {
  return request<{ lists: UserList[] }>('/lists/pinned', { signal });
}

export function createList(dto: CreateListDTO): Promise<{ list: UserList }> {
  return request<{ list: UserList }>('/lists', {
    method: 'POST',
    body: dto,
  });
}

export function getList(
  id: string,
  signal?: AbortSignal,
): Promise<{ list: UserList; members?: User[] }> {
  return request<{ list: UserList; members?: User[] }>(`/lists/${encodeURIComponent(id)}`, {
    signal,
  });
}

export function updateList(id: string, dto: UpdateListDTO): Promise<{ list: UserList }> {
  return request<{ list: UserList }>(`/lists/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: dto,
  });
}

export function deleteList(id: string): Promise<void> {
  return request<void>(`/lists/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

export function addListMember(id: string, handle: string): Promise<void> {
  return request<void>(
    `/lists/${encodeURIComponent(id)}/members/${encodeURIComponent(handle)}`,
    { method: 'POST' },
  );
}

export function removeListMember(id: string, handle: string): Promise<void> {
  return request<void>(
    `/lists/${encodeURIComponent(id)}/members/${encodeURIComponent(handle)}`,
    { method: 'DELETE' },
  );
}

export function pinList(id: string): Promise<void> {
  return request<void>(`/lists/${encodeURIComponent(id)}/pin`, { method: 'POST' });
}

export function unpinList(id: string): Promise<void> {
  return request<void>(`/lists/${encodeURIComponent(id)}/pin`, { method: 'DELETE' });
}

export function getListTimeline(
  id: string,
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<Post>> {
  const qs = buildQuery({ cursor, limit });
  return request<CursorPage<Post>>(`/lists/${encodeURIComponent(id)}/timeline${qs}`, {
    signal,
  });
}

/* ============================================================================
 * Tersewire v2 — Starter Packs
 * ============================================================================ */

export function listStarterPacks(
  signal?: AbortSignal,
): Promise<{ starter_packs: StarterPack[] }> {
  return request<{ starter_packs: StarterPack[] }>('/starter-packs', { signal });
}

export function createStarterPack(
  dto: CreateStarterPackDTO,
): Promise<{ starter_pack: StarterPack }> {
  return request<{ starter_pack: StarterPack }>('/starter-packs', {
    method: 'POST',
    body: dto,
  });
}

export function getStarterPack(
  slug: string,
  signal?: AbortSignal,
): Promise<{ starter_pack: StarterPack }> {
  return request<{ starter_pack: StarterPack }>(
    `/starter-packs/${encodeURIComponent(slug)}`,
    { signal },
  );
}

export function followAllStarterPack(
  slug: string,
): Promise<{ followed: number; requested?: number }> {
  return request<{ followed: number; requested?: number }>(
    `/starter-packs/${encodeURIComponent(slug)}/follow-all`,
    { method: 'POST' },
  );
}

export function deleteStarterPack(id: string): Promise<void> {
  return request<void>(`/starter-packs/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

/* ============================================================================
 * Tersewire v2 — Timeline Read-Position Markers
 * ============================================================================ */

export function getTimelineMarker(
  feed: string,
  signal?: AbortSignal,
): Promise<{ marker: TimelineMarker | null }> {
  const qs = buildQuery({ feed });
  return request<{ marker: TimelineMarker | null }>(`/timelines/marker${qs}`, { signal });
}

export function setTimelineMarker(
  feed: string,
  postId: string,
): Promise<{ marker: TimelineMarker }> {
  return request<{ marker: TimelineMarker }>('/timelines/marker', {
    method: 'PUT',
    body: { feed_key: feed, last_read_post_id: postId },
  });
}

/* ============================================================================
 * Tersewire v2 — Private 1:1 Direct Messages
 * ============================================================================ */

export function listDMConversations(
  signal?: AbortSignal,
): Promise<{ conversations: DMConversation[]; unread_count?: number }> {
  return request<{ conversations: DMConversation[]; unread_count?: number }>('/dms', {
    signal,
  });
}

export function openDMWith(handle: string): Promise<{ conversation: DMConversation }> {
  return request<{ conversation: DMConversation }>(
    `/dms/with/${encodeURIComponent(handle)}`,
    { method: 'POST' },
  );
}

export function listDMMessages(
  convId: string,
  cursor?: string,
  limit?: number,
  signal?: AbortSignal,
): Promise<CursorPage<DMMessage>> {
  const qs = buildQuery({ cursor, limit });
  return request<CursorPage<DMMessage>>(
    `/dms/${encodeURIComponent(convId)}/messages${qs}`,
    { signal },
  );
}

export function sendDMMessage(
  convId: string,
  body: string,
): Promise<{ message: DMMessage }> {
  return request<{ message: DMMessage }>(
    `/dms/${encodeURIComponent(convId)}/messages`,
    {
      method: 'POST',
      body: { body },
    },
  );
}

export function markDMRead(convId: string, lastMsgId: string): Promise<void> {
  return request<void>(`/dms/${encodeURIComponent(convId)}/read`, {
    method: 'POST',
    body: { last_message_id: lastMsgId },
  });
}

/* ============================================================================
 * Tersewire v2 — Offline GeoIP Admin Control Plane
 * ============================================================================ */

export function getGeoIPStatus(signal?: AbortSignal): Promise<GeoIPStatusResponse> {
  return request<GeoIPStatusResponse>('/admin/geoip/status', { signal });
}

export function uploadGeoIPMMDB(file: File): Promise<GeoIPStatusResponse> {
  const formData = new FormData();
  formData.append('file', file);
  return request<GeoIPStatusResponse>('/admin/geoip/upload', {
    method: 'POST',
    formData,
  });
}

export function testGeoIPIP(ip: string): Promise<GeoIPTestResponse> {
  return request<GeoIPTestResponse>('/admin/geoip/test', {
    method: 'POST',
    body: { ip },
  });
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
  verify2FA,
  begin2FASetup,
  confirm2FASetup,
  disable2FA,
  logout,
  getMe,
  getUser,
  updateMe,
  updateAccountSettings,
  downloadAccountExport,
  getUserPosts,
  getFollowers,
  getFollowing,
  getMutedUsers,
  getBlockedUsers,
  followUser,
  unfollowUser,
  listFollowRequests,
  approveFollowRequest,
  declineFollowRequest,
  blockUser,
  unblockUser,
  muteUser,
  unmuteUser,
  createPost,
  editPost,
  getPostHistory,
  votePoll,
  pinPost,
  unpinPost,
  getThread,
  deletePost,
  getFollowingTimeline,
  getLatestTimeline,
  getTimelineMarker,
  setTimelineMarker,
  likePost,
  unlikePost,
  repostPost,
  unrepostPost,
  bookmarkPost,
  unbookmarkPost,
  getBookmarks,
  clearBookmarks,
  listBookmarkFolders,
  createBookmarkFolder,
  renameBookmarkFolder,
  deleteBookmarkFolder,
  assignBookmarkFolder,
  listMutedWords,
  addMutedWord,
  deleteMutedWord,
  listDrafts,
  createDraft,
  updateDraft,
  deleteDraft,
  listLists,
  listPinnedLists,
  createList,
  getList,
  updateList,
  deleteList,
  addListMember,
  removeListMember,
  pinList,
  unpinList,
  getListTimeline,
  listStarterPacks,
  createStarterPack,
  getStarterPack,
  followAllStarterPack,
  deleteStarterPack,
  listDMConversations,
  openDMWith,
  listDMMessages,
  sendDMMessage,
  markDMRead,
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
  getGeoIPStatus,
  uploadGeoIPMMDB,
  testGeoIPIP,
} as const;
