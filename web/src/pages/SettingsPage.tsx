import { useCallback, useEffect, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import {
  ArrowLeftIcon,
  BlockIcon,
  ChevronRightIcon,
  DisplayIcon,
  LogoutIcon,
  MuteIcon,
  SettingsIcon,
} from '../components/Icons';
import { UserRowSkeletonList } from '../components/Skeleton';
import { UserRow } from '../components/UserRow';
import { useAppStore } from '../store/useAppStore';
import type { ThemeMode, User } from '../types/api';

const QUICK_THEMES: ReadonlyArray<{
  value: ThemeMode;
  label: string;
  bg: string;
  text: string;
  border: string;
}> = [
  { value: 'light', label: 'Light', bg: '#FFFFFF', text: '#0F1419', border: '#CFD9DE' },
  { value: 'dim', label: 'Dim', bg: '#15202B', text: '#F7F9F9', border: '#38444D' },
  { value: 'lights-out', label: 'Lights out', bg: '#000000', text: '#E7E9EA', border: '#2F3336' },
];

/**
 * Minimal X-style Settings Page (`/settings`)
 * - Display quick theme switcher + button to open DisplayModal
 * - Muted accounts list with Unmute action
 * - Blocked accounts list with Unblock action
 * - Account & Guarantees card summarizing live `/api/v1/config` invariants + Log out
 */
export function SettingsPage() {
  const navigate = useNavigate();

  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const theme = useAppStore((s) => s.theme);
  const setTheme = useAppStore((s) => s.setTheme);
  const setDisplayModalOpen = useAppStore((s) => s.setDisplayModalOpen);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const toggleMute = useAppStore((s) => s.toggleMute);
  const toggleBlock = useAppStore((s) => s.toggleBlock);
  const logout = useAppStore((s) => s.logout);

  const [mutedUsers, setMutedUsers] = useState<User[]>([]);
  const [blockedUsers, setBlockedUsers] = useState<User[]>([]);
  const [loadingSafety, setLoadingSafety] = useState(false);
  const [safetyError, setSafetyError] = useState<string | null>(null);
  const [loggingOut, setLoggingOut] = useState(false);

  const loadSafetyLists = useCallback(
    async (signal?: AbortSignal) => {
      if (!useAppStore.getState().currentUser) {
        setMutedUsers([]);
        setBlockedUsers([]);
        return;
      }

      setLoadingSafety(true);
      setSafetyError(null);
      try {
        const [mutedRes, blockedRes] = await Promise.all([
          api.getMutedUsers(undefined, 50, signal),
          api.getBlockedUsers(undefined, 50, signal),
        ]);
        if (signal?.aborted) return;

        const muted = (mutedRes.items ?? []).map((u) => ({ ...u, is_muting: true }));
        const blocked = (blockedRes.items ?? []).map((u) => ({ ...u, is_blocking: true }));
        upsertUsers([...muted, ...blocked]);
        setMutedUsers(muted);
        setBlockedUsers(blocked);
      } catch (err) {
        if (signal?.aborted) return;
        setSafetyError(isAPIError(err) ? err.message : 'Could not load muted & blocked accounts.');
      } finally {
        if (!signal?.aborted) {
          setLoadingSafety(false);
        }
      }
    },
    [upsertUsers],
  );

  useEffect(() => {
    if (!authChecked) return;
    if (!currentUser) {
      setMutedUsers([]);
      setBlockedUsers([]);
      return;
    }

    const controller = new AbortController();
    void loadSafetyLists(controller.signal);
    return () => controller.abort();
  }, [authChecked, currentUser, loadSafetyLists]);

  async function handleUnmute(user: User) {
    await toggleMute(user.handle);
    const updated = useAppStore.getState().usersByHandle[user.handle.toLowerCase()];
    if (!updated?.is_muting) {
      setMutedUsers((prev) => prev.filter((u) => u.id !== user.id));
    }
  }

  async function handleUnblock(user: User) {
    await toggleBlock(user.handle);
    const updated = useAppStore.getState().usersByHandle[user.handle.toLowerCase()];
    if (!updated?.is_blocking) {
      setBlockedUsers((prev) => prev.filter((u) => u.id !== user.id));
    }
  }

  async function handleLogout() {
    if (loggingOut) return;
    setLoggingOut(true);
    try {
      await logout();
      navigate('/home');
    } finally {
      setLoggingOut(false);
    }
  }

  function handleBack() {
    if (window.history.length > 1) {
      navigate(-1);
    } else {
      navigate('/home');
    }
  }

  const feedOrderLabel =
    config.feed_order === 'reverse_chronological' ? 'Reverse-chronological' : config.feed_order;

  return (
    <div className="flex flex-1 flex-col pb-12">
      {/* Sticky Header */}
      <div className="tw-sticky-header flex items-center gap-5 px-4">
        <button
          type="button"
          onClick={handleBack}
          aria-label="Back"
          className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <ArrowLeftIcon size={20} />
        </button>
        <h1 className="m-0 text-[20px] font-bold leading-6 text-[var(--text-primary)]">
          Settings
        </h1>
      </div>

      {/* 1. Display Section */}
      <section
        aria-labelledby="tw-settings-display"
        className="border-b border-[var(--border-primary)] px-4 py-5"
      >
        <div className="flex items-center justify-between gap-3">
          <div>
            <h2
              id="tw-settings-display"
              className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
            >
              Display
            </h2>
            <p className="mb-0 mt-0.5 text-[14px] leading-5 text-[var(--text-secondary)]">
              Manage your background theme, accent color, and text size.
            </p>
          </div>

          <button
            type="button"
            onClick={() => setDisplayModalOpen(true)}
            className="inline-flex h-[36px] shrink-0 items-center gap-2 rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[14px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <DisplayIcon size={17} />
            <span>Customize</span>
          </button>
        </div>

        <div
          role="radiogroup"
          aria-label="Quick theme switcher"
          className="mt-4 grid grid-cols-3 gap-2.5"
        >
          {QUICK_THEMES.map((option) => {
            const selected = theme === option.value;
            return (
              <button
                key={option.value}
                type="button"
                role="radio"
                aria-checked={selected}
                onClick={() => setTheme(option.value)}
                style={{
                  backgroundColor: option.bg,
                  color: option.text,
                  borderColor: selected ? 'var(--accent)' : option.border,
                }}
                className="flex h-[48px] items-center justify-center gap-2 rounded-[10px] border-2 px-3 text-[14px] font-bold transition-transform active:scale-[0.98]"
              >
                <span
                  aria-hidden="true"
                  style={{
                    borderColor: selected ? 'var(--accent)' : option.border,
                    backgroundColor: selected ? 'var(--accent)' : 'transparent',
                  }}
                  className="h-3.5 w-3.5 shrink-0 rounded-full border-2"
                />
                <span className="truncate">{option.label}</span>
              </button>
            );
          })}
        </div>
      </section>

      {/* 2. Muted Accounts */}
      <section
        aria-labelledby="tw-settings-muted"
        className="border-b border-[var(--border-primary)] py-5"
      >
        <div className="flex items-center gap-2 px-4">
          <MuteIcon size={19} className="text-[var(--text-secondary)]" />
          <h2
            id="tw-settings-muted"
            className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
          >
            Muted accounts
          </h2>
        </div>

        {!currentUser ? (
          <p className="mb-0 mt-2 px-4 text-[14px] text-[var(--text-secondary)]">
            Sign in to manage muted accounts.
          </p>
        ) : loadingSafety ? (
          <div className="mt-2">
            <UserRowSkeletonList count={2} />
          </div>
        ) : safetyError ? (
          <p className="mb-0 mt-2 px-4 text-[14px] text-[var(--danger)]">{safetyError}</p>
        ) : mutedUsers.length === 0 ? (
          <p className="mb-0 mt-2 px-4 text-[14px] text-[var(--text-secondary)]">
            You haven&apos;t muted any accounts.
          </p>
        ) : (
          <div className="mt-2">
            {mutedUsers.map((user) => (
              <UserRow
                key={user.id}
                user={user}
                showBio={false}
                actionSlot={
                  <button
                    type="button"
                    onClick={() => void handleUnmute(user)}
                    className="inline-flex h-[32px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    Unmute
                  </button>
                }
              />
            ))}
          </div>
        )}
      </section>

      {/* 3. Blocked Accounts */}
      <section
        aria-labelledby="tw-settings-blocked"
        className="border-b border-[var(--border-primary)] py-5"
      >
        <div className="flex items-center gap-2 px-4">
          <BlockIcon size={19} className="text-[var(--text-secondary)]" />
          <h2
            id="tw-settings-blocked"
            className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
          >
            Blocked accounts
          </h2>
        </div>

        {!currentUser ? (
          <p className="mb-0 mt-2 px-4 text-[14px] text-[var(--text-secondary)]">
            Sign in to manage blocked accounts.
          </p>
        ) : loadingSafety ? (
          <div className="mt-2">
            <UserRowSkeletonList count={2} />
          </div>
        ) : safetyError ? (
          <p className="mb-0 mt-2 px-4 text-[14px] text-[var(--danger)]">{safetyError}</p>
        ) : blockedUsers.length === 0 ? (
          <p className="mb-0 mt-2 px-4 text-[14px] text-[var(--text-secondary)]">
            You haven&apos;t blocked any accounts.
          </p>
        ) : (
          <div className="mt-2">
            {blockedUsers.map((user) => (
              <UserRow
                key={user.id}
                user={user}
                showBio={false}
                actionSlot={
                  <button
                    type="button"
                    onClick={() => void handleUnblock(user)}
                    className="inline-flex h-[32px] items-center justify-center rounded-full border-0 bg-[var(--danger)] px-4 text-[13px] font-bold text-white transition-colors hover:bg-[var(--danger-hover)]"
                  >
                    Unblock
                  </button>
                }
              />
            ))}
          </div>
        )}
      </section>

      {/* Staff Control Plane: Superadmin Console or Moderator Queue */}
      {currentUser?.role === 'superadmin' && (
        <section
          aria-labelledby="tw-settings-admin"
          className="border-b border-[var(--border-primary)] px-4 py-5"
        >
          <h2
            id="tw-settings-admin"
            className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
          >
            Instance Administration
          </h2>
          <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
            Manage policies, welcome screen, TLS/proxy configs, invites, moderation, accounts, and audit logs.
          </p>

          <Link
            to="/admin"
            className="mt-4 flex items-center justify-between gap-4 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-4 py-3.5 transition-colors hover:border-[var(--accent)] hover:bg-[var(--bg-hover)]"
          >
            <div className="flex min-w-0 items-center gap-3">
              <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-full bg-[var(--accent-tint)] text-[var(--accent)]">
                <SettingsIcon size={20} />
              </span>
              <div className="min-w-0">
                <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                  Open Superadmin Console
                </div>
                <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
                  Overview · Identity · Network · Content · Moderation · Accounts · Audit
                </div>
              </div>
            </div>
            <ChevronRightIcon size={20} className="shrink-0 text-[var(--text-secondary)]" />
          </Link>
        </section>
      )}

      {currentUser?.role === 'moderator' && (
        <section
          aria-labelledby="tw-settings-moderation"
          className="border-b border-[var(--border-primary)] px-4 py-5"
        >
          <h2
            id="tw-settings-moderation"
            className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
          >
            Moderation Queue
          </h2>
          <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
            Review open user reports and take audited moderation actions.
          </p>

          <Link
            to="/admin"
            className="mt-4 flex items-center justify-between gap-4 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-4 py-3.5 transition-colors hover:border-[var(--accent)] hover:bg-[var(--bg-hover)]"
          >
            <div className="flex min-w-0 items-center gap-3">
              <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-full bg-[var(--accent-tint)] text-[var(--accent)]">
                <SettingsIcon size={20} />
              </span>
              <div className="min-w-0">
                <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                  Open Moderation Queue
                </div>
                <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
                  Review reported posts and accounts
                </div>
              </div>
            </div>
            <ChevronRightIcon size={20} className="shrink-0 text-[var(--text-secondary)]" />
          </Link>
        </section>
      )}

      {/* 4. Account & Guarantees Card */}
      <section aria-labelledby="tw-settings-guarantees" className="px-4 py-5">
        <h2
          id="tw-settings-guarantees"
          className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
        >
          Account &amp; Guarantees
        </h2>
        <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
          Live server invariants enforced by {config.name}.
        </p>

        <dl className="mt-4 overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)]">
          <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3 text-[14px]">
            <dt className="text-[var(--text-secondary)]">Feed order</dt>
            <dd className="m-0 font-bold text-[var(--text-primary)]">{feedOrderLabel}</dd>
          </div>
          <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3 text-[14px]">
            <dt className="text-[var(--text-secondary)]">Post limit</dt>
            <dd className="tw-nums m-0 font-bold text-[var(--text-primary)]">
              {config.max_post_chars} characters
            </dd>
          </div>
          <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3 text-[14px]">
            <dt className="text-[var(--text-secondary)]">Bio links</dt>
            <dd className="m-0 font-bold text-[var(--text-primary)]">
              {config.bio_links_allowed ? 'Allowed' : 'Disabled'}
            </dd>
          </div>
          <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3 text-[14px]">
            <dt className="text-[var(--text-secondary)]">Media per post</dt>
            <dd className="tw-nums m-0 font-bold text-[var(--text-primary)]">
              Up to {config.max_media_per_post} images
            </dd>
          </div>
          <div className="flex items-center justify-between gap-4 px-4 py-3 text-[14px]">
            <dt className="text-[var(--text-secondary)]">Algorithms / Monetization / Badges</dt>
            <dd className="m-0 font-bold text-[var(--text-primary)]">None</dd>
          </div>
        </dl>

        {config.has_rules && (
          <Link
            to="/rules"
            className="mt-4 flex items-center justify-between gap-4 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-4 py-3.5 transition-colors hover:border-[var(--accent)] hover:bg-[var(--bg-hover)]"
          >
            <div className="min-w-0">
              <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                Instance Rules
              </div>
              <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
                Read community rules and operator guidelines for {config.name}
              </div>
            </div>
            <ChevronRightIcon size={20} className="shrink-0 text-[var(--text-secondary)]" />
          </Link>
        )}

        {/* Session Control */}
        <div className="mt-5 flex flex-wrap items-center justify-between gap-3 rounded-[16px] border border-[var(--border-primary)] px-4 py-3.5">
          {currentUser ? (
            <>
              <div className="min-w-0">
                <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                  {currentUser.display_name}
                </div>
                <div className="truncate text-[14px] leading-5 text-[var(--text-secondary)]">
                  Signed in as @{currentUser.handle}
                </div>
              </div>

              <button
                type="button"
                disabled={loggingOut}
                onClick={() => void handleLogout()}
                className="inline-flex h-[38px] shrink-0 items-center gap-2 rounded-full border border-[var(--danger-border)] bg-transparent px-4 text-[14px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)] disabled:opacity-60"
              >
                <LogoutIcon size={17} />
                <span>{loggingOut ? 'Logging out…' : 'Log out'}</span>
              </button>
            </>
          ) : (
            <>
              <div className="text-[14px] text-[var(--text-secondary)]">
                Browsing as guest (read-only)
              </div>
              <button
                type="button"
                onClick={() => openAuthModal('login')}
                className="inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
              >
                Sign in
              </button>
            </>
          )}
        </div>
      </section>
    </div>
  );
}
