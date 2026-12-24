import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import {
  AlertCircleIcon,
  ArrowLeftIcon,
  BlockIcon,
  ChevronRightIcon,
  DisplayIcon,
  LogoutIcon,
  MuteIcon,
  SettingsIcon,
  TrashIcon,
} from '../components/Icons';
import { UserRowSkeletonList } from '../components/Skeleton';
import { UserRow } from '../components/UserRow';
import { useAppStore } from '../store/useAppStore';
import type {
  DMPolicy,
  FollowRequest,
  MutedWord,
  MutedWordMatchMode,
  MutedWordScope,
  TOTPSetupResponse,
  ThemeMode,
  User,
} from '../types/api';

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

const AUTO_DELETE_OPTIONS: ReadonlyArray<{ value: number; label: string }> = [
  { value: 0, label: 'Off (keep posts forever)' },
  { value: 30, label: 'Delete after 30 days' },
  { value: 90, label: 'Delete after 90 days' },
  { value: 365, label: 'Delete after 365 days' },
];

const DM_POLICY_OPTIONS: ReadonlyArray<{ value: DMPolicy; label: string; hint: string }> = [
  { value: 'everyone', label: 'Everyone', hint: 'Any account on this instance can message you' },
  {
    value: 'following',
    label: 'People you follow',
    hint: 'Only accounts you follow can start a conversation',
  },
  { value: 'nobody', label: 'Nobody', hint: 'Disable incoming direct messages' },
];

function ShieldIcon({ size = 19 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      <path
        d="M12 3 5 6v5.5c0 4.6 3 8.4 7 9.5 4-1.1 7-4.9 7-9.5V6l-7-3Z"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinejoin="round"
      />
    </svg>
  );
}

function LockIcon({ size = 19 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      <rect
        x="4.5"
        y="11"
        width="15"
        height="10"
        rx="2"
        stroke="currentColor"
        strokeWidth={1.85}
      />
      <path
        d="M8 11V7.5a4 4 0 1 1 8 0V11"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinecap="round"
      />
    </svg>
  );
}

function DownloadIcon({ size = 18 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      <path
        d="M12 4v11.5m0 0-4.25-4.25M12 15.5l4.25-4.25M4.5 16.5v2a2 2 0 0 0 2 2h11a2 2 0 0 0 2-2v-2"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function normalizeDMPolicy(raw?: string): DMPolicy {
  if (raw === 'following' || raw === 'nobody') return raw;
  return 'everyone';
}

function normalizeAutoDeleteDays(raw?: number): number {
  if (raw === 30 || raw === 90 || raw === 365) return raw;
  return 0;
}

function formatMatchModeLabel(mode: string): string {
  switch (mode) {
    case 'whole_word':
      return 'Whole word';
    case 'hashtag':
      return 'Hashtag';
    default:
      return 'Contains';
  }
}

function formatScopeLabel(scope: string): string {
  switch (scope) {
    case 'timelines':
      return 'Timelines only';
    case 'notifications':
      return 'Notifications only';
    default:
      return 'Timelines & Notifications';
  }
}

function formatMuteExpiry(expiresAt?: string | null): string {
  if (!expiresAt) return 'Forever';
  const d = new Date(expiresAt);
  if (Number.isNaN(d.getTime())) return 'Expires soon';
  return `Expires ${d.toLocaleDateString(undefined, {
    month: 'short',
    day: 'numeric',
    year: 'numeric',
  })}`;
}

function SettingsInlineError({ message }: { message: string }) {
  return (
    <div
      role="alert"
      className="mt-3 flex items-start gap-2 rounded-[10px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3 py-2.5 text-[13px] leading-5 text-[var(--danger)]"
    >
      <AlertCircleIcon size={16} className="mt-0.5 shrink-0" />
      <span>{message}</span>
    </div>
  );
}

/**
 * Tersewire v2 Settings Page (`/settings`)
 * - Display quick theme switcher + button to open DisplayModal
 * - Privacy & Protected Account (lock posts, DM policy, auto-delete, pending follow requests)
 * - Two-Factor Authentication (offline TOTP QR setup, recovery codes, disable)
 * - Muted Words & Phrases (list, add with match mode / scope / expiry, remove)
 * - Muted & Blocked accounts lists
 * - Data Portability (self-service full JSON account export)
 * - Staff Control Plane links + Account & Guarantees + Session Control
 */
export function SettingsPage() {
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <SettingsPageContent key={currentUserId ?? 'guest'} />;
}

function SettingsPageContent() {
  const navigate = useNavigate();

  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const theme = useAppStore((s) => s.theme);
  const setTheme = useAppStore((s) => s.setTheme);
  const setDisplayModalOpen = useAppStore((s) => s.setDisplayModalOpen);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const setCurrentUser = useAppStore((s) => s.setCurrentUser);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const toggleMute = useAppStore((s) => s.toggleMute);
  const toggleBlock = useAppStore((s) => s.toggleBlock);
  const logout = useAppStore((s) => s.logout);
  const addToast = useAppStore((s) => s.addToast);

  // Muted & blocked accounts
  const [mutedUsers, setMutedUsers] = useState<User[]>([]);
  const [blockedUsers, setBlockedUsers] = useState<User[]>([]);
  const [loadingSafety, setLoadingSafety] = useState(false);
  const [safetyError, setSafetyError] = useState<string | null>(null);
  const [loggingOut, setLoggingOut] = useState(false);

  // Privacy & protected account settings
  const [isProtected, setIsProtected] = useState(Boolean(currentUser?.is_protected));
  const [dmPolicy, setDmPolicy] = useState<DMPolicy>(normalizeDMPolicy(currentUser?.dm_policy));
  const [autoDeleteDays, setAutoDeleteDays] = useState<number>(
    normalizeAutoDeleteDays(currentUser?.auto_delete_days),
  );
  const [savingPrivacy, setSavingPrivacy] = useState(false);
  const [privacyError, setPrivacyError] = useState<string | null>(null);

  // Pending follow requests
  const [followRequests, setFollowRequests] = useState<FollowRequest[]>([]);
  const [loadingFollowRequests, setLoadingFollowRequests] = useState(false);
  const [followRequestsError, setFollowRequestsError] = useState<string | null>(null);
  const [actingRequestHandle, setActingRequestHandle] = useState<string | null>(null);

  // Two-Factor Authentication (offline TOTP)
  const [totpSetup, setTotpSetup] = useState<TOTPSetupResponse | null>(null);
  const [starting2FA, setStarting2FA] = useState(false);
  const [confirmCode, setConfirmCode] = useState('');
  const [confirming2FA, setConfirming2FA] = useState(false);
  const [recoveryCodes, setRecoveryCodes] = useState<string[] | null>(null);
  const [showDisable2FA, setShowDisable2FA] = useState(false);
  const [disablePassword, setDisablePassword] = useState('');
  const [disableCode, setDisableCode] = useState('');
  const [disabling2FA, setDisabling2FA] = useState(false);
  const [twoFAError, setTwoFAError] = useState<string | null>(null);

  // Muted words
  const [mutedWords, setMutedWords] = useState<MutedWord[]>([]);
  const [loadingMutedWords, setLoadingMutedWords] = useState(false);
  const [mutedWordsError, setMutedWordsError] = useState<string | null>(null);
  const [newPhrase, setNewPhrase] = useState('');
  const [newMatchMode, setNewMatchMode] = useState<MutedWordMatchMode>('contains');
  const [newScope, setNewScope] = useState<MutedWordScope>('both');
  const [newDurationHours, setNewDurationHours] = useState<string>('');
  const [addingMutedWord, setAddingMutedWord] = useState(false);
  const [removingMutedWordId, setRemovingMutedWordId] = useState<string | null>(null);

  // Data portability export
  const [exportingData, setExportingData] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);

  // Sync privacy draft when currentUser changes
  useEffect(() => {
    setIsProtected(Boolean(currentUser?.is_protected));
    setDmPolicy(normalizeDMPolicy(currentUser?.dm_policy));
    setAutoDeleteDays(normalizeAutoDeleteDays(currentUser?.auto_delete_days));
  }, [currentUser?.id, currentUser?.is_protected, currentUser?.dm_policy, currentUser?.auto_delete_days]);

  const privacyDirty = useMemo(() => {
    if (!currentUser) return false;
    return (
      isProtected !== Boolean(currentUser.is_protected) ||
      dmPolicy !== normalizeDMPolicy(currentUser.dm_policy) ||
      autoDeleteDays !== normalizeAutoDeleteDays(currentUser.auto_delete_days)
    );
  }, [currentUser, isProtected, dmPolicy, autoDeleteDays]);

  const loadSafetyLists = useCallback(
    async (signal?: AbortSignal) => {
      const expectedUserId = useAppStore.getState().currentUser?.id;
      if (!expectedUserId) {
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
        if (signal?.aborted || useAppStore.getState().currentUser?.id !== expectedUserId) return;

        const muted = (mutedRes.items ?? []).map((u) => ({ ...u, is_muting: true }));
        const blocked = (blockedRes.items ?? []).map((u) => ({ ...u, is_blocking: true }));
        upsertUsers([...muted, ...blocked]);
        setMutedUsers(muted);
        setBlockedUsers(blocked);
      } catch (err) {
        if (signal?.aborted || useAppStore.getState().currentUser?.id !== expectedUserId) return;
        setSafetyError(isAPIError(err) ? err.message : 'Could not load muted & blocked accounts.');
      } finally {
        if (!signal?.aborted && useAppStore.getState().currentUser?.id === expectedUserId) {
          setLoadingSafety(false);
        }
      }
    },
    [upsertUsers],
  );

  const loadFollowRequests = useCallback(
    async (signal?: AbortSignal) => {
      const expectedUserId = useAppStore.getState().currentUser?.id;
      if (!expectedUserId) {
        setFollowRequests([]);
        return;
      }

      setLoadingFollowRequests(true);
      setFollowRequestsError(null);
      try {
        const res = await api.listFollowRequests(signal);
        if (signal?.aborted || useAppStore.getState().currentUser?.id !== expectedUserId) return;
        const list = res.requests ?? [];
        const requesters = list
          .map((r) => r.requester)
          .filter((u): u is User => Boolean(u));
        if (requesters.length > 0) {
          upsertUsers(requesters);
        }
        setFollowRequests(list);
      } catch (err) {
        if (signal?.aborted || useAppStore.getState().currentUser?.id !== expectedUserId) return;
        setFollowRequestsError(
          isAPIError(err) ? err.message : 'Could not load pending follow requests.',
        );
      } finally {
        if (!signal?.aborted && useAppStore.getState().currentUser?.id === expectedUserId) {
          setLoadingFollowRequests(false);
        }
      }
    },
    [upsertUsers],
  );

  const loadMutedWords = useCallback(async (signal?: AbortSignal) => {
    const expectedUserId = useAppStore.getState().currentUser?.id;
    if (!expectedUserId) {
      setMutedWords([]);
      return;
    }

    setLoadingMutedWords(true);
    setMutedWordsError(null);
    try {
      const res = await api.listMutedWords(signal);
      if (signal?.aborted || useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setMutedWords(res.muted_words ?? []);
    } catch (err) {
      if (signal?.aborted || useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setMutedWordsError(isAPIError(err) ? err.message : 'Could not load muted words.');
    } finally {
      if (!signal?.aborted && useAppStore.getState().currentUser?.id === expectedUserId) {
        setLoadingMutedWords(false);
      }
    }
  }, []);

  const currentUserId = currentUser?.id;

  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId) {
      setMutedUsers([]);
      setBlockedUsers([]);
      setFollowRequests([]);
      setMutedWords([]);
      setTotpSetup(null);
      setRecoveryCodes(null);
      return;
    }

    const controller = new AbortController();
    void loadSafetyLists(controller.signal);
    void loadFollowRequests(controller.signal);
    void loadMutedWords(controller.signal);
    return () => controller.abort();
  }, [authChecked, currentUserId, loadSafetyLists, loadFollowRequests, loadMutedWords]);

  async function refreshCurrentUser(expectedUserId: string) {
    try {
      const me = await api.getMe();
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      if (me && me.id === expectedUserId) {
        setCurrentUser(me);
      }
    } catch {
      // Non-critical refresh failure
    }
  }

  /* ---- Privacy & Follow Requests Handlers ---- */

  async function handleSavePrivacy(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!currentUser || savingPrivacy) return;

    const expectedUserId = currentUser.id;
    setSavingPrivacy(true);
    setPrivacyError(null);
    try {
      const patch: {
        is_protected?: boolean;
        dm_policy?: DMPolicy;
        auto_delete_days: number;
      } = {
        auto_delete_days: autoDeleteDays,
      };
      if (config.enable_protected_accounts !== false || !isProtected) {
        patch.is_protected = isProtected;
      }
      if (config.enable_dms !== false) {
        patch.dm_policy = dmPolicy;
      }
      const res = await api.updateAccountSettings(patch);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setCurrentUser(res.user);
      addToast('Privacy settings saved');
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setPrivacyError(isAPIError(err) ? err.message : 'Could not save privacy settings.');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setSavingPrivacy(false);
      }
    }
  }

  async function handleApproveFollowRequest(req: FollowRequest) {
    const expectedUserId = currentUser?.id;
    const handle = req.requester?.handle;
    if (!expectedUserId || !handle || actingRequestHandle) return;
    setActingRequestHandle(handle);
    setFollowRequestsError(null);
    try {
      await api.approveFollowRequest(handle);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setFollowRequests((prev) => prev.filter((item) => item.requester_id !== req.requester_id));
      addToast(`Approved @${handle}'s follow request`);
      void refreshCurrentUser(expectedUserId);
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setFollowRequestsError(
        isAPIError(err) ? err.message : `Could not approve @${handle}'s request.`,
      );
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setActingRequestHandle(null);
      }
    }
  }

  async function handleDeclineFollowRequest(req: FollowRequest) {
    const expectedUserId = currentUser?.id;
    const handle = req.requester?.handle;
    if (!expectedUserId || !handle || actingRequestHandle) return;
    setActingRequestHandle(handle);
    setFollowRequestsError(null);
    try {
      await api.declineFollowRequest(handle);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setFollowRequests((prev) => prev.filter((item) => item.requester_id !== req.requester_id));
      addToast(`Declined @${handle}'s follow request`);
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setFollowRequestsError(
        isAPIError(err) ? err.message : `Could not decline @${handle}'s request.`,
      );
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setActingRequestHandle(null);
      }
    }
  }

  /* ---- Two-Factor Authentication Handlers ---- */

  async function handleBegin2FA() {
    if (!currentUser || starting2FA) return;
    const expectedUserId = currentUser.id;
    setStarting2FA(true);
    setTwoFAError(null);
    setRecoveryCodes(null);
    try {
      const res = await api.begin2FASetup();
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setTotpSetup(res);
      setConfirmCode('');
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setTwoFAError(isAPIError(err) ? err.message : 'Could not start 2FA enrollment.');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setStarting2FA(false);
      }
    }
  }

  async function handleConfirm2FA(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!currentUser || confirming2FA) return;
    const trimmed = confirmCode.replace(/\s+/g, '');
    if (!trimmed) {
      setTwoFAError('Enter the 6-digit verification code from your authenticator app.');
      return;
    }

    const expectedUserId = currentUser.id;
    setConfirming2FA(true);
    setTwoFAError(null);
    try {
      const res = await api.confirm2FASetup(trimmed);
      const latestUser = useAppStore.getState().currentUser;
      if (latestUser?.id !== expectedUserId) return;
      setRecoveryCodes(res.recovery_codes ?? []);
      setTotpSetup(null);
      setConfirmCode('');
      setCurrentUser({ ...latestUser, totp_enabled: true });
      addToast('Two-factor authentication enabled');
      void refreshCurrentUser(expectedUserId);
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setTwoFAError(isAPIError(err) ? err.message : 'Invalid verification code. Try again.');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setConfirming2FA(false);
      }
    }
  }

  async function handleDisable2FA(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!currentUser || disabling2FA) return;
    if (!disablePassword) {
      setTwoFAError('Enter your current password to disable 2FA.');
      return;
    }
    const trimmedCode = disableCode.trim();
    if (!trimmedCode) {
      setTwoFAError('Enter a 6-digit authenticator code or recovery code.');
      return;
    }

    const expectedUserId = currentUser.id;
    setDisabling2FA(true);
    setTwoFAError(null);
    try {
      await api.disable2FA(disablePassword, trimmedCode);
      const latestUser = useAppStore.getState().currentUser;
      if (latestUser?.id !== expectedUserId) return;
      setCurrentUser({ ...latestUser, totp_enabled: false });
      setDisablePassword('');
      setDisableCode('');
      setShowDisable2FA(false);
      setRecoveryCodes(null);
      addToast('Two-factor authentication disabled');
      void refreshCurrentUser(expectedUserId);
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setTwoFAError(isAPIError(err) ? err.message : 'Could not disable 2FA.');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setDisabling2FA(false);
      }
    }
  }

  async function handleCopyText(text: string, label: string) {
    try {
      await navigator.clipboard.writeText(text);
      addToast(`Copied ${label}`);
    } catch {
      addToast('Clipboard unavailable in this browser', 'error');
    }
  }

  function handleDownloadRecoveryCodes() {
    if (!recoveryCodes || recoveryCodes.length === 0) return;
    const handle = currentUser?.handle || 'account';
    const content = [
      `${config.name} Two-Factor Recovery Codes (@${handle})`,
      `Generated: ${new Date().toISOString()}`,
      '',
      'Each code can be used once if you lose access to your authenticator app:',
      '',
      ...recoveryCodes,
      '',
    ].join('\n');
    const blob = new Blob([content], { type: 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = `tersewire-recovery-codes-${handle}.txt`;
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
    addToast('Recovery codes downloaded');
  }

  /* ---- Muted Words Handlers ---- */

  async function handleAddMutedWord(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!currentUser || addingMutedWord) return;
    const trimmed = newPhrase.trim();
    if (!trimmed) {
      setMutedWordsError('Enter a word, phrase, or hashtag to mute.');
      return;
    }

    const expectedUserId = currentUser.id;
    setAddingMutedWord(true);
    setMutedWordsError(null);
    try {
      const durationHours = newDurationHours ? Number.parseInt(newDurationHours, 10) : undefined;
      const res = await api.addMutedWord({
        phrase: trimmed,
        match_mode: newMatchMode,
        scope: newScope,
        duration_hours: durationHours,
      });
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      if (res.muted_word) {
        setMutedWords((prev) => [
          res.muted_word,
          ...prev.filter((w) => w.id !== res.muted_word.id),
        ]);
      }
      setNewPhrase('');
      addToast('Muted word added');
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setMutedWordsError(isAPIError(err) ? err.message : 'Could not add muted word.');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setAddingMutedWord(false);
      }
    }
  }

  async function handleDeleteMutedWord(word: MutedWord) {
    const expectedUserId = currentUser?.id;
    if (!expectedUserId || removingMutedWordId) return;
    setRemovingMutedWordId(word.id);
    setMutedWordsError(null);
    try {
      await api.deleteMutedWord(word.id);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setMutedWords((prev) => prev.filter((w) => w.id !== word.id));
      addToast('Muted word removed');
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setMutedWordsError(isAPIError(err) ? err.message : 'Could not remove muted word.');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setRemovingMutedWordId(null);
      }
    }
  }

  /* ---- Muted / Blocked Account Handlers ---- */

  async function handleUnmute(user: User) {
    const expectedUserId = currentUser?.id;
    if (!expectedUserId) return;
    await toggleMute(user.handle);
    if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
    const updated = useAppStore.getState().usersByHandle[user.handle.toLowerCase()];
    if (!updated?.is_muting) {
      setMutedUsers((prev) => prev.filter((u) => u.id !== user.id));
    }
  }

  async function handleUnblock(user: User) {
    const expectedUserId = currentUser?.id;
    if (!expectedUserId) return;
    await toggleBlock(user.handle);
    if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
    const updated = useAppStore.getState().usersByHandle[user.handle.toLowerCase()];
    if (!updated?.is_blocking) {
      setBlockedUsers((prev) => prev.filter((u) => u.id !== user.id));
    }
  }

  /* ---- Data Portability Export Handler ---- */

  async function handleExportAccount() {
    if (!currentUser || exportingData) return;
    const expectedUserId = currentUser.id;
    setExportingData(true);
    setExportError(null);
    try {
      await api.downloadAccountExport();
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      addToast('Account archive downloaded');
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : 'Could not download account archive.';
      setExportError(msg);
      addToast(msg, 'error');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setExportingData(false);
      }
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

  function scrollToSection(id: string) {
    const el = document.getElementById(id);
    if (el) {
      el.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }
  }

  const feedOrderLabel =
    config.feed_order === 'reverse_chronological' ? 'Reverse-chronological' : config.feed_order;
  const show2FASection = config.enable_2fa !== false || Boolean(currentUser?.totp_enabled);

  const quickNavItems = [
    { id: 'tw-settings-display', label: 'Display' },
    { id: 'tw-settings-privacy', label: 'Privacy' },
    ...(show2FASection ? [{ id: 'tw-settings-2fa', label: '2FA' }] : []),
    { id: 'tw-settings-muted-words', label: 'Muted words' },
    { id: 'tw-settings-muted', label: 'Accounts' },
    { id: 'tw-settings-data', label: 'Your data' },
  ];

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

      {/* Quick-Jump Section Bar */}
      <nav
        aria-label="Settings sections"
        className="flex gap-1.5 overflow-x-auto border-b border-[var(--border-primary)] px-4 py-2.5 [scrollbar-width:thin]"
      >
        {quickNavItems.map((item) => (
          <button
            key={item.id}
            type="button"
            onClick={() => scrollToSection(item.id)}
            className="inline-flex h-[30px] shrink-0 items-center rounded-full border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3 text-[12px] font-bold text-[var(--text-secondary)] transition-colors hover:border-[var(--accent)] hover:text-[var(--text-primary)]"
          >
            {item.label}
          </button>
        ))}
      </nav>

      {/* 1. Display Section */}
      <section
        id="tw-settings-display"
        aria-labelledby="tw-settings-display-heading"
        className="scroll-mt-16 border-b border-[var(--border-primary)] px-4 py-5"
      >
        <div className="flex items-center justify-between gap-3">
          <div>
            <h2
              id="tw-settings-display-heading"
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

      {/* 2. Privacy & Protected Account */}
      <section
        id="tw-settings-privacy"
        aria-labelledby="tw-settings-privacy-heading"
        className="scroll-mt-16 border-b border-[var(--border-primary)] py-5"
      >
        <div className="px-4">
          <div className="flex items-center gap-2">
            <LockIcon size={19} />
            <h2
              id="tw-settings-privacy-heading"
              className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
            >
              Privacy &amp; Protected Account
            </h2>
          </div>
          <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
            Control who can view your posts, send you direct messages, and how long your posts stay
            online.
          </p>

          {!currentUser ? (
            <p className="mb-0 mt-3 text-[14px] text-[var(--text-secondary)]">
              Sign in to manage privacy, follow requests, direct messages, and auto-delete settings.
            </p>
          ) : (
            <form onSubmit={handleSavePrivacy} className="mt-4 flex flex-col gap-3.5">
              {/* Protect your posts toggle */}
              {(config.enable_protected_accounts !== false || isProtected) && (
                <label
                  htmlFor="tw-privacy-protected"
                  className="flex cursor-pointer items-center justify-between gap-4 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3 transition-colors hover:border-[var(--border-subtle)]"
                >
                  <div className="min-w-0">
                    <div className="text-[14px] font-bold leading-5 text-[var(--text-primary)]">
                      Protect your posts
                    </div>
                    <div className="mt-0.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                      Only approved followers can see your posts; new followers must send a request.
                    </div>
                  </div>
                  <input
                    id="tw-privacy-protected"
                    type="checkbox"
                    checked={isProtected}
                    onChange={(e) => setIsProtected(e.target.checked)}
                    className="h-[18px] w-[18px] shrink-0 accent-[var(--accent)]"
                  />
                </label>
              )}

              {/* Direct Messages policy */}
              {config.enable_dms !== false && (
                <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3">
                  <label
                    htmlFor="tw-privacy-dm-policy"
                    className="block text-[14px] font-bold leading-5 text-[var(--text-primary)]"
                  >
                    Direct Messages
                  </label>
                  <select
                    id="tw-privacy-dm-policy"
                    value={dmPolicy}
                    onChange={(e) => setDmPolicy(normalizeDMPolicy(e.target.value))}
                    className="mt-1.5 w-full rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2 text-[14px] font-semibold text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  >
                    {DM_POLICY_OPTIONS.map((opt) => (
                      <option key={opt.value} value={opt.value}>
                        {opt.label} — {opt.hint}
                      </option>
                    ))}
                  </select>
                </div>
              )}

              {/* Auto-Delete Old Posts */}
              <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3">
                <label
                  htmlFor="tw-privacy-auto-delete"
                  className="block text-[14px] font-bold leading-5 text-[var(--text-primary)]"
                >
                  Auto-Delete Old Posts
                </label>
                <select
                  id="tw-privacy-auto-delete"
                  value={autoDeleteDays}
                  onChange={(e) =>
                    setAutoDeleteDays(normalizeAutoDeleteDays(Number.parseInt(e.target.value, 10)))
                  }
                  className="mt-1.5 w-full rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2 text-[14px] font-semibold text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                >
                  {AUTO_DELETE_OPTIONS.map((opt) => (
                    <option key={opt.value} value={opt.value}>
                      {opt.label}
                    </option>
                  ))}
                </select>
                <p className="mb-0 mt-1.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                  Pinned posts are always preserved and never automatically deleted.
                </p>
              </div>

              {privacyError && <SettingsInlineError message={privacyError} />}

              <div className="flex items-center justify-end">
                <button
                  type="submit"
                  disabled={savingPrivacy || !privacyDirty}
                  className="inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:pointer-events-none disabled:opacity-50"
                >
                  {savingPrivacy ? 'Saving…' : 'Save privacy settings'}
                </button>
              </div>
            </form>
          )}
        </div>

        {/* Pending Follow Requests Inbox */}
        {currentUser && (
          <div className="mt-5 border-t border-[var(--border-primary)] pt-4">
            <div className="flex items-center justify-between gap-2 px-4">
              <div className="flex items-center gap-2">
                <h3 className="m-0 text-[15px] font-extrabold leading-5 text-[var(--text-primary)]">
                  Pending follow requests
                </h3>
                {followRequests.length > 0 && (
                  <span className="tw-nums rounded-full bg-[var(--accent)] px-2 py-0.5 text-[11px] font-extrabold leading-none text-[var(--accent-text-on)]">
                    {followRequests.length}
                  </span>
                )}
              </div>
            </div>

            {loadingFollowRequests ? (
              <div className="mt-2">
                <UserRowSkeletonList count={1} />
              </div>
            ) : followRequestsError ? (
              <div className="px-4">
                <SettingsInlineError message={followRequestsError} />
              </div>
            ) : followRequests.length === 0 ? (
              <p className="mb-0 mt-1.5 px-4 text-[13px] text-[var(--text-secondary)]">
                No pending follow requests.
              </p>
            ) : (
              <div className="mt-2">
                {followRequests.map((req) => {
                  const requester = req.requester;
                  if (!requester) return null;
                  const busy = actingRequestHandle === requester.handle;
                  return (
                    <UserRow
                      key={req.requester_id}
                      user={requester}
                      showBio={false}
                      actionSlot={
                        <div className="flex items-center gap-2">
                          <button
                            type="button"
                            disabled={busy}
                            onClick={() => void handleApproveFollowRequest(req)}
                            className="inline-flex h-[32px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-3.5 text-[13px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
                          >
                            Approve
                          </button>
                          <button
                            type="button"
                            disabled={busy}
                            onClick={() => void handleDeclineFollowRequest(req)}
                            className="inline-flex h-[32px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
                          >
                            Decline
                          </button>
                        </div>
                      }
                    />
                  );
                })}
              </div>
            )}
          </div>
        )}
      </section>

      {/* 3. Two-Factor Authentication (TOTP 2FA) */}
      {show2FASection && (
        <section
          id="tw-settings-2fa"
          aria-labelledby="tw-settings-2fa-heading"
          className="scroll-mt-16 border-b border-[var(--border-primary)] px-4 py-5"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <ShieldIcon size={19} />
              <h2
                id="tw-settings-2fa-heading"
                className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
              >
                Two-Factor Authentication (TOTP)
              </h2>
            </div>

            {currentUser && (
              <span
                className={`rounded-full px-2.5 py-0.5 text-[12px] font-bold ${
                  currentUser.totp_enabled
                    ? 'border border-[var(--repost)]/40 bg-[var(--repost-tint)] text-[var(--repost)]'
                    : 'border border-[var(--border-primary)] bg-[var(--bg-tertiary)] text-[var(--text-secondary)]'
                }`}
              >
                {currentUser.totp_enabled ? 'Enabled' : 'Disabled'}
              </span>
            )}
          </div>

          <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
            Protect your account with an RFC 6238 authenticator app. QR codes are generated 100%
            offline by this server.
          </p>

          {Boolean(currentUser) && twoFAError && <SettingsInlineError message={twoFAError} />}

          {/* One-time Recovery Codes Panel (shown right after confirming 2FA) */}
          {Boolean(currentUser) && recoveryCodes && recoveryCodes.length > 0 && (
            <div className="mt-4 rounded-[14px] border border-[var(--warning)]/50 bg-[var(--bg-secondary)] p-4">
              <div className="text-[14px] font-extrabold text-[var(--warning)]">
                Save your one-time recovery codes now
              </div>
              <p className="mb-0 mt-1 text-[13px] leading-5 text-[var(--text-secondary)]">
                These 8 recovery codes will not be shown again. Store them in a password manager or
                safe offline location in case you lose access to your authenticator device.
              </p>

              <div className="mt-3 grid grid-cols-2 gap-2">
                {recoveryCodes.map((code) => (
                  <div
                    key={code}
                    className="rounded-[8px] border border-[var(--border-primary)] bg-[var(--bg-primary)] px-3 py-2 text-center font-mono text-[13px] font-bold tracking-wider text-[var(--text-primary)]"
                  >
                    {code}
                  </div>
                ))}
              </div>

              <div className="mt-3 flex flex-wrap items-center gap-2">
                <button
                  type="button"
                  onClick={() => void handleCopyText(recoveryCodes.join('\n'), 'recovery codes')}
                  className="inline-flex h-[34px] items-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                >
                  Copy all codes
                </button>
                <button
                  type="button"
                  onClick={handleDownloadRecoveryCodes}
                  className="inline-flex h-[34px] items-center gap-1.5 rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                >
                  <DownloadIcon size={15} />
                  <span>Download (.txt)</span>
                </button>
                <button
                  type="button"
                  onClick={() => setRecoveryCodes(null)}
                  className="ml-auto inline-flex h-[34px] items-center rounded-full border-0 bg-[var(--accent)] px-4 text-[13px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
                >
                  I&apos;ve saved these codes
                </button>
              </div>
            </div>
          )}

          {!currentUser ? (
            <p className="mb-0 mt-3 text-[14px] text-[var(--text-secondary)]">
              Sign in to configure two-factor authentication.
            </p>
          ) : !currentUser.totp_enabled ? (
            !totpSetup ? (
              <div className="mt-4">
                <button
                  type="button"
                  disabled={starting2FA}
                  onClick={() => void handleBegin2FA()}
                  className="inline-flex h-[38px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
                >
                  {starting2FA ? 'Generating secret…' : 'Enable 2FA'}
                </button>
              </div>
            ) : (
              <form
                onSubmit={handleConfirm2FA}
                className="mt-4 flex flex-col gap-4 rounded-[14px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4"
              >
                <div className="flex flex-col items-start gap-4 sm:flex-row">
                  {totpSetup.qr_data_uri && (
                    <div className="shrink-0 rounded-[12px] border border-[var(--border-primary)] bg-white p-2">
                      <img
                        src={totpSetup.qr_data_uri}
                        alt="Offline TOTP two-factor authentication QR code"
                        className="block h-[168px] w-[168px]"
                      />
                    </div>
                  )}

                  <div className="min-w-0 flex-1">
                    <div className="text-[14px] font-bold text-[var(--text-primary)]">
                      1. Scan with your authenticator app
                    </div>
                    <p className="mb-0 mt-1 text-[13px] leading-5 text-[var(--text-secondary)]">
                      Scan the offline QR code or enter the manual secret key below in any standard
                      TOTP authenticator app.
                    </p>

                    <div className="mt-3 rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2">
                      <div className="text-[11px] font-semibold uppercase tracking-wide text-[var(--text-secondary)]">
                        Manual secret key
                      </div>
                      <div className="mt-1 flex items-center justify-between gap-2">
                        <code className="break-all font-mono text-[13px] font-bold text-[var(--text-primary)]">
                          {totpSetup.secret}
                        </code>
                        <button
                          type="button"
                          onClick={() => void handleCopyText(totpSetup.secret, '2FA secret')}
                          className="shrink-0 rounded-full border border-[var(--border-subtle)] bg-transparent px-3 py-1 text-[12px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                        >
                          Copy
                        </button>
                      </div>
                    </div>
                  </div>
                </div>

                <div className="border-t border-[var(--border-primary)] pt-3">
                  <label
                    htmlFor="tw-2fa-confirm-code"
                    className="block text-[14px] font-bold text-[var(--text-primary)]"
                  >
                    2. Enter 6-digit verification code
                  </label>
                  <div className="mt-2 flex flex-wrap items-center gap-2.5">
                    <input
                      id="tw-2fa-confirm-code"
                      type="text"
                      inputMode="numeric"
                      autoComplete="one-time-code"
                      maxLength={8}
                      value={confirmCode}
                      onChange={(e) => setConfirmCode(e.target.value)}
                      placeholder="123456"
                      className="w-[160px] rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2 font-mono text-[16px] font-bold tracking-widest text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                    />
                    <button
                      type="submit"
                      disabled={confirming2FA}
                      className="inline-flex h-[40px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
                    >
                      {confirming2FA ? 'Verifying…' : 'Verify & Enable'}
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setTotpSetup(null);
                        setConfirmCode('');
                        setTwoFAError(null);
                      }}
                      className="inline-flex h-[40px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[14px] font-bold text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                    >
                      Cancel
                    </button>
                  </div>
                </div>
              </form>
            )
          ) : (
            <div className="mt-4">
              {!showDisable2FA ? (
                <button
                  type="button"
                  onClick={() => {
                    setShowDisable2FA(true);
                    setTwoFAError(null);
                  }}
                  className="inline-flex h-[38px] items-center justify-center rounded-full border border-[var(--danger-border)] bg-transparent px-5 text-[14px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)]"
                >
                  Disable 2FA
                </button>
              ) : (
                <form
                  onSubmit={handleDisable2FA}
                  className="flex flex-col gap-3 rounded-[14px] border border-[var(--danger-border)] bg-[var(--bg-secondary)] p-4"
                >
                  <div className="text-[14px] font-bold text-[var(--text-primary)]">
                    Disable Two-Factor Authentication
                  </div>
                  <p className="m-0 text-[13px] leading-5 text-[var(--text-secondary)]">
                    Confirm your current password and enter a 6-digit authenticator code (or a
                    one-time recovery code).
                  </p>

                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <div>
                      <label
                        htmlFor="tw-2fa-disable-password"
                        className="block text-[12px] font-medium text-[var(--text-secondary)]"
                      >
                        Current password
                      </label>
                      <input
                        id="tw-2fa-disable-password"
                        type="password"
                        autoComplete="current-password"
                        value={disablePassword}
                        onChange={(e) => setDisablePassword(e.target.value)}
                        className="mt-1 w-full rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2 text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                      />
                    </div>

                    <div>
                      <label
                        htmlFor="tw-2fa-disable-code"
                        className="block text-[12px] font-medium text-[var(--text-secondary)]"
                      >
                        6-digit code or recovery code
                      </label>
                      <input
                        id="tw-2fa-disable-code"
                        type="text"
                        autoComplete="one-time-code"
                        value={disableCode}
                        onChange={(e) => setDisableCode(e.target.value)}
                        placeholder="123456"
                        className="mt-1 w-full rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2 font-mono text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                      />
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center gap-2 pt-1">
                    <button
                      type="submit"
                      disabled={disabling2FA}
                      className="inline-flex h-[36px] items-center justify-center rounded-full border-0 bg-[var(--danger)] px-5 text-[13px] font-bold text-white transition-colors hover:bg-[var(--danger-hover)] disabled:opacity-50"
                    >
                      {disabling2FA ? 'Disabling…' : 'Confirm Disable 2FA'}
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setShowDisable2FA(false);
                        setDisablePassword('');
                        setDisableCode('');
                        setTwoFAError(null);
                      }}
                      className="inline-flex h-[36px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[13px] font-bold text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                    >
                      Cancel
                    </button>
                  </div>
                </form>
              )}
            </div>
          )}
        </section>
      )}

      {/* 4. Muted Words & Phrases */}
      <section
        id="tw-settings-muted-words"
        aria-labelledby="tw-settings-muted-words-heading"
        className="scroll-mt-16 border-b border-[var(--border-primary)] px-4 py-5"
      >
        <div className="flex items-center gap-2">
          <MuteIcon size={19} className="text-[var(--text-secondary)]" />
          <h2
            id="tw-settings-muted-words-heading"
            className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
          >
            Muted words &amp; phrases
          </h2>
        </div>
        <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
          Filter out posts or notifications containing specific words, phrases, or hashtags.
        </p>

        {!currentUser ? (
          <p className="mb-0 mt-3 text-[14px] text-[var(--text-secondary)]">
            Sign in to manage muted words and phrases.
          </p>
        ) : (
          <>
            <form
              onSubmit={handleAddMutedWord}
              className="mt-4 flex flex-col gap-3 rounded-[14px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-3.5"
            >
              <div>
                <label
                  htmlFor="tw-muted-word-phrase"
                  className="block text-[12px] font-medium text-[var(--text-secondary)]"
                >
                  Word, phrase, or #hashtag
                </label>
                <input
                  id="tw-muted-word-phrase"
                  type="text"
                  maxLength={100}
                  value={newPhrase}
                  onChange={(e) => setNewPhrase(e.target.value)}
                  placeholder="e.g. spoilers or #topic"
                  className="mt-1 w-full rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2 text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)] placeholder:text-[var(--text-secondary)]/60"
                />
              </div>

              <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
                <div>
                  <label
                    htmlFor="tw-muted-word-mode"
                    className="block text-[12px] font-medium text-[var(--text-secondary)]"
                  >
                    Match mode
                  </label>
                  <select
                    id="tw-muted-word-mode"
                    value={newMatchMode}
                    onChange={(e) => setNewMatchMode(e.target.value as MutedWordMatchMode)}
                    className="mt-1 w-full rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2.5 py-2 text-[13px] font-semibold text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  >
                    <option value="contains">Contains</option>
                    <option value="whole_word">Whole word</option>
                    <option value="hashtag">Hashtag</option>
                  </select>
                </div>

                <div>
                  <label
                    htmlFor="tw-muted-word-scope"
                    className="block text-[12px] font-medium text-[var(--text-secondary)]"
                  >
                    Scope
                  </label>
                  <select
                    id="tw-muted-word-scope"
                    value={newScope}
                    onChange={(e) => setNewScope(e.target.value as MutedWordScope)}
                    className="mt-1 w-full rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2.5 py-2 text-[13px] font-semibold text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  >
                    <option value="both">Timelines &amp; Notifications</option>
                    <option value="timelines">Timelines only</option>
                    <option value="notifications">Notifications only</option>
                  </select>
                </div>

                <div>
                  <label
                    htmlFor="tw-muted-word-duration"
                    className="block text-[12px] font-medium text-[var(--text-secondary)]"
                  >
                    Duration
                  </label>
                  <select
                    id="tw-muted-word-duration"
                    value={newDurationHours}
                    onChange={(e) => setNewDurationHours(e.target.value)}
                    className="mt-1 w-full rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-2.5 py-2 text-[13px] font-semibold text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                  >
                    <option value="">Forever</option>
                    <option value="24">24 hours</option>
                    <option value="168">7 days</option>
                    <option value="720">30 days</option>
                  </select>
                </div>
              </div>

              <div className="flex justify-end">
                <button
                  type="submit"
                  disabled={addingMutedWord || newPhrase.trim().length === 0}
                  className="inline-flex h-[36px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[13px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:pointer-events-none disabled:opacity-50"
                >
                  {addingMutedWord ? 'Adding…' : 'Add muted word'}
                </button>
              </div>
            </form>

            {mutedWordsError && <SettingsInlineError message={mutedWordsError} />}

            {loadingMutedWords ? (
              <div className="mt-3 text-[13px] text-[var(--text-secondary)]">
                Loading muted words…
              </div>
            ) : mutedWords.length === 0 ? (
              <p className="mb-0 mt-3 text-[13px] text-[var(--text-secondary)]">
                You haven&apos;t muted any words or phrases yet.
              </p>
            ) : (
              <ul className="mt-3 divide-y divide-[var(--border-primary)] overflow-hidden rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-0">
                {mutedWords.map((word) => (
                  <li
                    key={word.id}
                    className="flex items-center justify-between gap-3 px-3.5 py-3"
                  >
                    <div className="min-w-0">
                      <div className="truncate text-[14px] font-bold text-[var(--text-primary)]">
                        {word.phrase}
                      </div>
                      <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[12px] text-[var(--text-secondary)]">
                        <span className="rounded bg-[var(--bg-tertiary)] px-1.5 py-0.5 text-[11px] font-medium">
                          {formatMatchModeLabel(word.match_mode)}
                        </span>
                        <span className="rounded bg-[var(--bg-tertiary)] px-1.5 py-0.5 text-[11px] font-medium">
                          {formatScopeLabel(word.scope)}
                        </span>
                        <span>· {formatMuteExpiry(word.expires_at)}</span>
                      </div>
                    </div>

                    <button
                      type="button"
                      disabled={removingMutedWordId === word.id}
                      onClick={() => void handleDeleteMutedWord(word)}
                      aria-label={`Remove muted word ${word.phrase}`}
                      className="inline-flex h-[32px] shrink-0 items-center gap-1.5 rounded-full border border-[var(--border-subtle)] bg-transparent px-3 text-[12px] font-bold text-[var(--text-secondary)] transition-colors hover:border-[var(--danger-border)] hover:bg-[var(--danger-tint)] hover:text-[var(--danger)] disabled:opacity-50"
                    >
                      <TrashIcon size={14} />
                      <span>Remove</span>
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </>
        )}
      </section>

      {/* 5. Muted Accounts */}
      <section
        id="tw-settings-muted"
        aria-labelledby="tw-settings-muted-heading"
        className="scroll-mt-16 border-b border-[var(--border-primary)] py-5"
      >
        <div className="flex items-center gap-2 px-4">
          <MuteIcon size={19} className="text-[var(--text-secondary)]" />
          <h2
            id="tw-settings-muted-heading"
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

      {/* 6. Blocked Accounts */}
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

      {/* 7. Data Portability (Your Data) */}
      <section
        id="tw-settings-data"
        aria-labelledby="tw-settings-data-heading"
        className="scroll-mt-16 border-b border-[var(--border-primary)] px-4 py-5"
      >
        <div className="flex items-center gap-2">
          <DownloadIcon size={19} />
          <h2
            id="tw-settings-data-heading"
            className="m-0 text-[18px] font-extrabold leading-6 text-[var(--text-primary)]"
          >
            Data Portability (Your Data)
          </h2>
        </div>
        <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
          Download a complete, self-service JSON archive of your profile, posts, bookmarks, folders,
          lists, muted words, followers, and following.
        </p>

        {Boolean(currentUser) && exportError && <SettingsInlineError message={exportError} />}

        {!currentUser ? (
          <p className="mb-0 mt-3 text-[14px] text-[var(--text-secondary)]">
            Sign in to download your account archive.
          </p>
        ) : (
          <div className="mt-4">
            <button
              type="button"
              disabled={exportingData}
              onClick={() => void handleExportAccount()}
              className="inline-flex h-[40px] items-center gap-2 rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--text-primary)] transition-colors hover:border-[var(--accent)] hover:bg-[var(--accent-tint)] hover:text-[var(--accent)] disabled:opacity-50"
            >
              <DownloadIcon size={17} />
              <span>
                {exportingData
                  ? 'Preparing archive…'
                  : 'Download Full Account Archive (JSON)'}
              </span>
            </button>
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
            Manage policies, welcome screen, TLS/proxy configs, offline GeoIP, features, invites,
            moderation, accounts, and audit logs.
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
                  Overview · Identity · Network · Content · GeoIP &amp; Features · Moderation · Audit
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

      {/* 8. Account & Guarantees Card */}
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
