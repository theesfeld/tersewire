import { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { api, isAPIError } from '../../api/client';
import { Avatar } from '../Avatar';
import { SearchIcon } from '../Icons';
import { formatFullCount } from '../../lib/text';
import { useAppStore } from '../../store/useAppStore';
import type { User, UserRole } from '../../types/api';
import { AdminErrorBanner, AdminSectionHeading } from './AdminPrimitives';
import { formatShortDate } from './adminUtils';

const ROLE_OPTIONS: ReadonlyArray<{ value: UserRole; label: string }> = [
  { value: 'user', label: 'User' },
  { value: 'moderator', label: 'Moderator' },
  { value: 'superadmin', label: 'Superadmin' },
];

export interface AccountsSectionProps {
  onAccountMutated?: () => void;
}

export function AccountsSection({ onAccountMutated }: AccountsSectionProps) {
  const currentUser = useAppStore((s) => s.currentUser);
  const addToast = useAppStore((s) => s.addToast);

  const [query, setQuery] = useState('');
  const [users, setUsers] = useState<User[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [mutatingHandle, setMutatingHandle] = useState<string | null>(null);
  const [confirmDeleteHandle, setConfirmDeleteHandle] = useState<string | null>(null);

  useEffect(() => {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) {
      setUsers([]);
      setLoading(false);
      return;
    }
    const controller = new AbortController();
    setLoading(true);
    setError(null);

    const timer = window.setTimeout(() => {
      api
        .listAdminUsers(query.trim() || undefined, 50, controller.signal)
        .then((res) => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setUsers(Array.isArray(res.users) ? res.users : []);
          }
        })
        .catch((err) => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setError(isAPIError(err) ? err.message : 'Could not load accounts.');
          }
        })
        .finally(() => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setLoading(false);
          }
        });
    }, 180);

    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [query]);

  async function handleRoleChange(user: User, nextRole: UserRole) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (mutatingHandle || !expectedUserId) return;
    setMutatingHandle(user.handle);
    setError(null);
    try {
      const { user: updated } = await api.setUserRole(user.handle, nextRole);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setUsers((prev) => prev.map((u) => (u.id === user.id ? updated : u)));
      addToast(`Updated @${user.handle} role to ${nextRole}`);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : `Could not change role for @${user.handle}.`;
      setError(msg);
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setMutatingHandle(null);
      }
    }
  }

  async function handleForceLogout(user: User) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (mutatingHandle || !expectedUserId) return;
    setMutatingHandle(user.handle);
    setError(null);
    try {
      const res = await api.forceLogoutUser(user.handle);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(
        `Revoked ${res.revoked_sessions} active session${res.revoked_sessions === 1 ? '' : 's'} for @${user.handle}`,
      );
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : `Could not force logout @${user.handle}.`;
      setError(msg);
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setMutatingHandle(null);
      }
    }
  }

  async function handleToggleSuspend(user: User) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (mutatingHandle || user.role === 'superadmin' || !expectedUserId) return;
    const isSuspended = Boolean(user.suspended_at);
    setMutatingHandle(user.handle);
    setError(null);
    try {
      const { user: updated } = isSuspended
        ? await api.restoreUser(user.handle)
        : await api.suspendUser(user.handle);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setUsers((prev) => prev.map((u) => (u.id === user.id ? updated : u)));
      addToast(isSuspended ? `Restored @${user.handle}` : `Suspended @${user.handle}`);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err)
        ? err.message
        : `Could not ${isSuspended ? 'restore' : 'suspend'} @${user.handle}.`;
      setError(msg);
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setMutatingHandle(null);
      }
    }
  }

  async function handleDeleteAccount(user: User) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (mutatingHandle || !expectedUserId) return;
    setMutatingHandle(user.handle);
    setError(null);
    try {
      await api.deleteAdminUser(user.handle);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setUsers((prev) => prev.filter((u) => u.id !== user.id));
      setConfirmDeleteHandle(null);
      addToast(`Deleted account @${user.handle}`);
      onAccountMutated?.();
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : `Could not delete @${user.handle}.`;
      setError(msg);
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setMutatingHandle(null);
      }
    }
  }

  return (
    <div className="flex flex-col gap-5 px-4 py-5">
      <AdminSectionHeading
        title="Accounts"
        description="Search accounts, assign internal staff permissions, revoke sessions, suspend/restore, or permanently delete accounts. Internal roles are NEVER shown on public profiles."
      />

      {/* Debounced Search Input */}
      <div className="flex h-[42px] items-center gap-2.5 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-4 focus-within:border-[var(--accent)] focus-within:bg-[var(--bg-primary)]">
        <SearchIcon size={17} className="shrink-0 text-[var(--text-secondary)]" />
        <input
          type="search"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          aria-label="Search accounts by handle or name"
          placeholder="Search accounts by @handle or display name…"
          className="w-full border-0 bg-transparent text-[14px] text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]"
        />
      </div>

      {error && <AdminErrorBanner message={error} />}

      {loading ? (
        <div className="py-10 text-center text-[14px] text-[var(--text-secondary)]">
          Loading accounts…
        </div>
      ) : users.length === 0 ? (
        <div className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-5 py-10 text-center text-[14px] text-[var(--text-secondary)]">
          {query.trim() ? `No accounts matching "${query.trim()}".` : 'No accounts found.'}
        </div>
      ) : (
        <div className="flex flex-col gap-3">
          {users.map((user) => {
            const isSelf = currentUser?.id === user.id;
            const currentRole: UserRole = user.role ?? 'user';
            const isSuperadminAccount = currentRole === 'superadmin';
            const isSuspended = Boolean(user.suspended_at);
            const isBusy = mutatingHandle === user.handle;
            const confirmingDelete = confirmDeleteHandle === user.handle;

            return (
              <div
                key={user.id}
                className="flex flex-col gap-3 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4"
              >
                <div className="flex items-start justify-between gap-3">
                  <div className="flex min-w-0 items-center gap-3">
                    <Link to={`/${encodeURIComponent(user.handle)}`} className="shrink-0">
                      <Avatar user={user} size={40} />
                    </Link>
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Link
                          to={`/${encodeURIComponent(user.handle)}`}
                          className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)] hover:underline"
                        >
                          {user.display_name}
                        </Link>

                        {/* Strictly internal role badge — rendered ONLY inside /admin */}
                        {user.role && (
                          <span
                            className={`rounded-full px-2 py-0.5 text-[10px] font-extrabold uppercase tracking-wide ${
                              user.role === 'superadmin'
                                ? 'bg-[var(--accent-tint)] text-[var(--accent)]'
                                : 'bg-[var(--repost-tint)] text-[var(--repost)]'
                            }`}
                          >
                            {user.role}
                          </span>
                        )}

                        {isSuspended && (
                          <span className="rounded-full bg-[var(--danger-tint)] px-2 py-0.5 text-[10px] font-extrabold uppercase tracking-wide text-[var(--danger)]">
                            Suspended
                          </span>
                        )}

                        {isSelf && (
                          <span className="rounded-full bg-[var(--bg-tertiary)] px-2 py-0.5 text-[10px] font-bold uppercase text-[var(--text-secondary)]">
                            You
                          </span>
                        )}
                      </div>

                      <div className="mt-0.5 flex flex-wrap items-center gap-x-2 text-[13px] text-[var(--text-secondary)]">
                        <span>@{user.handle}</span>
                        <span>·</span>
                        <span className="tw-nums">{formatFullCount(user.post_count)} posts</span>
                        <span>·</span>
                        <span>Joined {formatShortDate(user.created_at)}</span>
                      </div>
                    </div>
                  </div>
                </div>

                {/* Action Row */}
                <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-primary)] pt-3">
                  {/* Role Selector */}
                  <div className="flex items-center gap-2">
                    <label
                      htmlFor={`tw-role-${user.id}`}
                      className="text-[12px] font-semibold text-[var(--text-secondary)]"
                    >
                      Role:
                    </label>
                    <select
                      id={`tw-role-${user.id}`}
                      disabled={isBusy || isSelf}
                      value={currentRole}
                      onChange={(e) => void handleRoleChange(user, e.target.value as UserRole)}
                      className="h-[30px] rounded-full border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 text-[12px] font-bold text-[var(--text-primary)] outline-none focus:border-[var(--accent)] disabled:opacity-50"
                    >
                      {ROLE_OPTIONS.map((opt) => (
                        <option key={opt.value} value={opt.value}>
                          {opt.label}
                        </option>
                      ))}
                    </select>
                  </div>

                  {/* Force Logout, Suspend/Restore, Delete Account (inline confirm) */}
                  <div className="flex flex-wrap items-center gap-1.5">
                    <button
                      type="button"
                      disabled={isBusy}
                      onClick={() => void handleForceLogout(user)}
                      className="inline-flex h-[30px] items-center rounded-full border border-[var(--border-subtle)] bg-transparent px-3 text-[12px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
                    >
                      Force Logout
                    </button>

                    {!isSuperadminAccount && !isSelf && (
                      <button
                        type="button"
                        disabled={isBusy}
                        onClick={() => void handleToggleSuspend(user)}
                        className={`inline-flex h-[30px] items-center rounded-full border px-3 text-[12px] font-bold transition-colors disabled:opacity-50 ${
                          isSuspended
                            ? 'border-[var(--border-subtle)] bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                            : 'border-[var(--danger-border)] bg-transparent text-[var(--danger)] hover:bg-[var(--danger-tint)]'
                        }`}
                      >
                        {isSuspended ? 'Restore' : 'Suspend'}
                      </button>
                    )}

                    {!isSuperadminAccount && !isSelf && (
                      confirmingDelete ? (
                        <div className="flex items-center gap-1.5 rounded-full border border-[var(--danger-border)] bg-[var(--danger-tint)] px-2 py-0.5">
                          <span className="pl-1 text-[11px] font-bold text-[var(--danger)]">
                            Delete?
                          </span>
                          <button
                            type="button"
                            disabled={isBusy}
                            onClick={() => void handleDeleteAccount(user)}
                            className="inline-flex h-[24px] items-center rounded-full border-0 bg-[var(--danger)] px-2.5 text-[11px] font-bold text-white hover:bg-[var(--danger-hover)] disabled:opacity-50"
                          >
                            Confirm
                          </button>
                          <button
                            type="button"
                            disabled={isBusy}
                            onClick={() => setConfirmDeleteHandle(null)}
                            className="inline-flex h-[24px] items-center rounded-full border-0 bg-transparent px-2 text-[11px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                          >
                            Cancel
                          </button>
                        </div>
                      ) : (
                        <button
                          type="button"
                          disabled={isBusy}
                          onClick={() => setConfirmDeleteHandle(user.handle)}
                          className="inline-flex h-[30px] items-center rounded-full border border-[var(--danger-border)] bg-transparent px-3 text-[12px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)] disabled:opacity-50"
                        >
                          Delete
                        </button>
                      )
                    )}
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
