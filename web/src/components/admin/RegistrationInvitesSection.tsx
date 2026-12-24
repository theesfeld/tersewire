import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { api, isAPIError } from '../../api/client';
import { getBasePath } from '../../lib/basePath';
import { LinkIcon, PlusIcon, TrashIcon } from '../Icons';
import { useAppStore } from '../../store/useAppStore';
import type {
  InstanceSettings,
  InviteCode,
  RegistrationMode,
  ServerConfig,
} from '../../types/api';
import {
  AdminErrorBanner,
  AdminListField,
  AdminNumberField,
  AdminSaveBar,
  AdminSectionHeading,
} from './AdminPrimitives';
import {
  formatListInput,
  formatShortDate,
  getInviteState,
  parseListInput,
} from './adminUtils';

const REG_MODES: ReadonlyArray<{
  value: RegistrationMode;
  label: string;
  description: string;
}> = [
  { value: 'open', label: 'Open', description: 'Anyone can register directly.' },
  { value: 'invite_only', label: 'Invite-only', description: 'Requires a valid invite code.' },
  { value: 'closed', label: 'Closed', description: 'No new registrations accepted.' },
];

export interface RegistrationInvitesSectionProps {
  settings: InstanceSettings;
  config: ServerConfig;
  onSaved: (res: { settings: InstanceSettings; config: ServerConfig }) => void;
}

export function RegistrationInvitesSection({
  settings,
  config,
  onSaved,
}: RegistrationInvitesSectionProps) {
  const addToast = useAppStore((s) => s.addToast);

  // Policy form state
  const [registrationMode, setRegistrationMode] = useState<RegistrationMode>(
    settings.registration_mode || 'open',
  );
  const [minHandleLength, setMinHandleLength] = useState(
    String(settings.policies.min_handle_length || 3),
  );
  const [minPasswordLength, setMinPasswordLength] = useState(
    String(settings.policies.min_password_length || 8),
  );
  const [reservedHandlesText, setReservedHandlesText] = useState(
    formatListInput(settings.policies.reserved_handles),
  );
  const [allowedEmailDomainsText, setAllowedEmailDomainsText] = useState(
    formatListInput(settings.policies.allowed_email_domains),
  );
  const [blockedEmailDomainsText, setBlockedEmailDomainsText] = useState(
    formatListInput(settings.policies.blocked_email_domains),
  );
  const [defaultFollowsText, setDefaultFollowsText] = useState(
    formatListInput(settings.policies.default_follow_handles),
  );
  const [saving, setSaving] = useState(false);
  const [policyError, setPolicyError] = useState<string | null>(null);

  // Invite manager state
  const [invites, setInvites] = useState<InviteCode[]>([]);
  const [loadingInvites, setLoadingInvites] = useState(true);
  const [invitesError, setInvitesError] = useState<string | null>(null);
  const [inviteNote, setInviteNote] = useState('');
  const [inviteMaxUses, setInviteMaxUses] = useState('1');
  const [inviteTtlHours, setInviteTtlHours] = useState('0');
  const [creatingInvite, setCreatingInvite] = useState(false);
  const [revokingCode, setRevokingCode] = useState<string | null>(null);

  useEffect(() => {
    setRegistrationMode(settings.registration_mode || 'open');
    setMinHandleLength(String(settings.policies.min_handle_length || 3));
    setMinPasswordLength(String(settings.policies.min_password_length || 8));
    setReservedHandlesText(formatListInput(settings.policies.reserved_handles));
    setAllowedEmailDomainsText(formatListInput(settings.policies.allowed_email_domains));
    setBlockedEmailDomainsText(formatListInput(settings.policies.blocked_email_domains));
    setDefaultFollowsText(formatListInput(settings.policies.default_follow_handles));
  }, [settings]);

  const invitesAbortRef = useRef<AbortController | null>(null);
  const invitesReqIdRef = useRef(0);

  const loadInvites = useCallback(async () => {
    invitesAbortRef.current?.abort();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) {
      invitesAbortRef.current = null;
      invitesReqIdRef.current += 1;
      setLoadingInvites(false);
      return;
    }

    const controller = new AbortController();
    invitesAbortRef.current = controller;
    const reqId = ++invitesReqIdRef.current;

    setLoadingInvites(true);
    setInvitesError(null);
    try {
      const res = await api.listInvites(controller.signal);
      if (
        controller.signal.aborted ||
        reqId !== invitesReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setInvites(Array.isArray(res.invites) ? res.invites : []);
    } catch (err) {
      if (
        controller.signal.aborted ||
        reqId !== invitesReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setInvitesError(isAPIError(err) ? err.message : 'Could not load invite codes.');
    } finally {
      if (invitesAbortRef.current === controller) {
        invitesAbortRef.current = null;
      }
      if (
        !controller.signal.aborted &&
        reqId === invitesReqIdRef.current &&
        (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
      ) {
        setLoadingInvites(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadInvites();
    return () => {
      invitesAbortRef.current?.abort();
      invitesAbortRef.current = null;
      invitesReqIdRef.current += 1;
    };
  }, [loadInvites]);

  const inviteBaseOrigin = useMemo(() => {
    const configBase = (config.base_path ?? '').trim();
    const normalizedConfigBase =
      configBase && configBase !== '/'
        ? (configBase.startsWith('/') ? configBase : `/${configBase}`).replace(/\/+$/, '')
        : '';
    const basePath = getBasePath() || normalizedConfigBase;
    const raw = config.public_url?.trim().replace(/\/+$/, '');
    if (raw) {
      if (basePath && !raw.endsWith(basePath)) {
        return `${raw}${basePath}`;
      }
      return raw;
    }
    if (typeof window !== 'undefined') {
      return `${window.location.origin}${basePath}`;
    }
    return basePath;
  }, [config.public_url, config.base_path]);

  async function handleCopy(text: string, label: string) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    try {
      await navigator.clipboard.writeText(text);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(`Copied ${label}`);
    } catch {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast('Clipboard unavailable in this browser', 'error');
    }
  }

  async function handleSavePolicies(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (saving || !expectedUserId) return;

    const minHandle = Number.parseInt(minHandleLength, 10);
    const minPass = Number.parseInt(minPasswordLength, 10);

    if (Number.isNaN(minHandle) || minHandle < 1 || minHandle > 30) {
      setPolicyError('Minimum handle length must be between 1 and 30.');
      return;
    }
    if (Number.isNaN(minPass) || minPass < 6 || minPass > 128) {
      setPolicyError('Minimum password length must be between 6 and 128.');
      return;
    }

    setSaving(true);
    setPolicyError(null);
    try {
      const res = await api.updateAdminSettings({
        registration_mode: registrationMode,
        policies: {
          min_handle_length: minHandle,
          min_password_length: minPass,
          reserved_handles: parseListInput(reservedHandlesText),
          allowed_email_domains: parseListInput(allowedEmailDomainsText),
          blocked_email_domains: parseListInput(blockedEmailDomainsText),
          default_follow_handles: parseListInput(defaultFollowsText),
        },
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      onSaved(res);
      addToast('Registration & onboarding policies saved');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setPolicyError(isAPIError(err) ? err.message : 'Could not save registration settings.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSaving(false);
      }
    }
  }

  async function handleCreateInvite(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (creatingInvite || !expectedUserId) return;

    const maxUsesNum = Number.parseInt(inviteMaxUses, 10);
    const ttlHoursNum = Number.parseInt(inviteTtlHours, 10);
    if (Number.isNaN(maxUsesNum) || maxUsesNum < 1 || maxUsesNum > 10000) {
      setInvitesError('Max uses must be between 1 and 10000.');
      return;
    }
    if (Number.isNaN(ttlHoursNum) || ttlHoursNum < 0 || ttlHoursNum > 8760) {
      setInvitesError('Expiry hours must be between 0 (never) and 8760.');
      return;
    }

    setCreatingInvite(true);
    setInvitesError(null);
    try {
      const res = await api.createInvite({
        note: inviteNote.trim(),
        max_uses: maxUsesNum,
        ttl_hours: ttlHoursNum,
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setInvites((prev) => [res.invite, ...prev]);
      setInviteNote('');
      setInviteMaxUses('1');
      setInviteTtlHours('0');
      addToast(`Created invite code ${res.invite.code}`);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setInvitesError(isAPIError(err) ? err.message : 'Could not create invite code.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setCreatingInvite(false);
      }
    }
  }

  async function handleRevokeInvite(code: string) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (revokingCode || !expectedUserId) return;
    setRevokingCode(code);
    setInvitesError(null);
    try {
      await api.revokeInvite(code);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const nowIso = new Date().toISOString();
      setInvites((prev) =>
        prev.map((inv) => (inv.code === code ? { ...inv, revoked_at: nowIso } : inv)),
      );
      addToast(`Revoked invite ${code}`);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setInvitesError(isAPIError(err) ? err.message : 'Could not revoke invite code.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setRevokingCode(null);
      }
    }
  }

  return (
    <div className="flex flex-col gap-6 px-4 py-5">
      <form onSubmit={handleSavePolicies} noValidate className="flex flex-col gap-5">
        <AdminSectionHeading
          title="Registration & Invites"
          description="Control who can sign up, handle/password minimums, email domain allow/block lists, starter follows, and invite codes."
        />

        {policyError && <AdminErrorBanner message={policyError} />}

        {/* Registration Mode */}
        <fieldset className="m-0 border-0 p-0">
          <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
            Registration mode
          </legend>
          <div
            role="radiogroup"
            aria-label="Registration mode"
            className="grid grid-cols-1 gap-2.5 sm:grid-cols-3"
          >
            {REG_MODES.map((opt) => {
              const selected = registrationMode === opt.value;
              return (
                <button
                  key={opt.value}
                  type="button"
                  role="radio"
                  aria-checked={selected}
                  onClick={() => setRegistrationMode(opt.value)}
                  className={`flex flex-col items-start rounded-[12px] border px-3.5 py-3 text-left transition-colors ${
                    selected
                      ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                      : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                  }`}
                >
                  <span className="text-[14px] font-bold text-[var(--text-primary)]">
                    {opt.label}
                  </span>
                  <span className="mt-0.5 text-[12px] text-[var(--text-secondary)]">
                    {opt.description}
                  </span>
                </button>
              );
            })}
          </div>
        </fieldset>

        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <AdminNumberField
            id="tw-reg-min-handle"
            label="Min handle length"
            value={minHandleLength}
            onChange={setMinHandleLength}
            min={1}
            max={30}
            hint="1–30 characters"
          />
          <AdminNumberField
            id="tw-reg-min-pass"
            label="Min password length"
            value={minPasswordLength}
            onChange={setMinPasswordLength}
            min={6}
            max={128}
            hint="6–128 characters"
          />
        </div>

        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <AdminListField
            id="tw-reg-reserved"
            label="Reserved handles"
            value={reservedHandlesText}
            onChange={setReservedHandlesText}
            placeholder={'admin\nsupport\nsecurity'}
            hint="Comma or newline separated (leading @ stripped)."
          />
          <AdminListField
            id="tw-reg-starter"
            label="Default chronological starter follows"
            value={defaultFollowsText}
            onChange={setDefaultFollowsText}
            placeholder={'operator\nannouncements'}
            hint="Handles newly registered accounts automatically follow."
          />
        </div>

        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <AdminListField
            id="tw-reg-allow-email"
            label="Allowed email domains (whitelist)"
            value={allowedEmailDomainsText}
            onChange={setAllowedEmailDomainsText}
            placeholder={'company.com\nlab.org'}
            hint="If non-empty, only emails from these domains can register."
          />
          <AdminListField
            id="tw-reg-block-email"
            label="Blocked email domains (blacklist)"
            value={blockedEmailDomainsText}
            onChange={setBlockedEmailDomainsText}
            placeholder={'disposable.test\nspammail.example'}
            hint="Registrations from these email domains are rejected."
          />
        </div>

        <AdminSaveBar saving={saving} label="Save registration policies" />
      </form>

      {/* Invite Code Manager */}
      <section className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h3 className="m-0 text-[16px] font-extrabold leading-5 text-[var(--text-primary)]">
              Invite Code Manager
            </h3>
            <p className="mb-0 mt-0.5 text-[12px] text-[var(--text-secondary)]">
              Create single- or multi-use invite codes and shareable <code>/?invite=...</code> links.
            </p>
          </div>
          <button
            type="button"
            disabled={loadingInvites}
            onClick={() => void loadInvites()}
            className="inline-flex h-[32px] items-center rounded-full border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 text-[12px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)] disabled:opacity-50"
          >
            Refresh
          </button>
        </div>

        {invitesError && (
          <div className="mt-3">
            <AdminErrorBanner message={invitesError} />
          </div>
        )}

        <form
          onSubmit={handleCreateInvite}
          noValidate
          className="mt-4 grid grid-cols-1 gap-3 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-primary)] p-3.5 sm:grid-cols-12"
        >
          <div className="sm:col-span-5">
            <label htmlFor="tw-inv-note" className="block text-[11px] text-[var(--text-secondary)]">
              Note (optional)
            </label>
            <input
              id="tw-inv-note"
              type="text"
              maxLength={120}
              value={inviteNote}
              onChange={(e) => setInviteNote(e.target.value)}
              placeholder="e.g. Friends batch"
              className="mt-1 h-[36px] w-full rounded-[6px] border border-[var(--border-subtle)] bg-transparent px-2.5 text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
            />
          </div>

          <div className="sm:col-span-2">
            <label
              htmlFor="tw-inv-uses"
              className="block text-[11px] text-[var(--text-secondary)]"
            >
              Max uses
            </label>
            <input
              id="tw-inv-uses"
              type="number"
              min={1}
              max={10000}
              value={inviteMaxUses}
              onChange={(e) => setInviteMaxUses(e.target.value)}
              className="tw-nums mt-1 h-[36px] w-full rounded-[6px] border border-[var(--border-subtle)] bg-transparent px-2.5 text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
            />
          </div>

          <div className="sm:col-span-2">
            <label htmlFor="tw-inv-ttl" className="block text-[11px] text-[var(--text-secondary)]">
              TTL hrs (0=∞)
            </label>
            <input
              id="tw-inv-ttl"
              type="number"
              min={0}
              max={8760}
              value={inviteTtlHours}
              onChange={(e) => setInviteTtlHours(e.target.value)}
              className="tw-nums mt-1 h-[36px] w-full rounded-[6px] border border-[var(--border-subtle)] bg-transparent px-2.5 text-[14px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
            />
          </div>

          <div className="flex items-end sm:col-span-3">
            <button
              type="submit"
              disabled={creatingInvite}
              className="inline-flex h-[36px] w-full items-center justify-center gap-1.5 rounded-full border-0 bg-[var(--accent)] px-4 text-[13px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
            >
              <PlusIcon size={15} />
              <span>{creatingInvite ? 'Creating…' : 'Create invite'}</span>
            </button>
          </div>
        </form>

        <div className="mt-4 flex flex-col gap-2">
          {loadingInvites && invites.length === 0 ? (
            <div className="py-6 text-center text-[13px] text-[var(--text-secondary)]">
              Loading invite codes…
            </div>
          ) : invites.length === 0 ? (
            <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-primary)] px-4 py-6 text-center text-[13px] text-[var(--text-secondary)]">
              No invite codes created yet.
            </div>
          ) : (
            invites.map((inv) => {
              const state = getInviteState(inv);
              const inviteLink = `${inviteBaseOrigin}/?invite=${encodeURIComponent(inv.code)}`;
              const isRevoking = revokingCode === inv.code;
              return (
                <div
                  key={inv.code}
                  className="flex flex-wrap items-center justify-between gap-3 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-primary)] px-3.5 py-3"
                >
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <code className="font-mono text-[14px] font-bold text-[var(--text-primary)]">
                        {inv.code}
                      </code>
                      <span
                        className={`rounded-full px-2 py-0.5 text-[11px] font-bold uppercase ${
                          state === 'active'
                            ? 'bg-[var(--repost-tint)] text-[var(--repost)]'
                            : 'bg-[var(--bg-tertiary)] text-[var(--text-secondary)]'
                        }`}
                      >
                        {state}
                      </span>
                      <span className="tw-nums text-[12px] text-[var(--text-secondary)]">
                        {inv.use_count} / {inv.max_uses} uses
                      </span>
                    </div>
                    <div className="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[12px] text-[var(--text-secondary)]">
                      {inv.note && <span className="text-[var(--text-primary)]">{inv.note}</span>}
                      <span>Expires: {formatShortDate(inv.expires_at)}</span>
                      <span>Created: {formatShortDate(inv.created_at)}</span>
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => void handleCopy(inv.code, `code ${inv.code}`)}
                      className="inline-flex h-[30px] items-center rounded-full border border-[var(--border-subtle)] bg-transparent px-3 text-[12px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                    >
                      Copy code
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleCopy(inviteLink, 'invite link')}
                      className="inline-flex h-[30px] items-center gap-1 rounded-full border border-[var(--border-subtle)] bg-transparent px-3 text-[12px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
                    >
                      <LinkIcon size={13} />
                      <span>Copy link</span>
                    </button>
                    {state === 'active' && (
                      <button
                        type="button"
                        disabled={isRevoking}
                        onClick={() => void handleRevokeInvite(inv.code)}
                        className="inline-flex h-[30px] items-center gap-1 rounded-full border border-[var(--danger-border)] bg-transparent px-3 text-[12px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)] disabled:opacity-50"
                      >
                        <TrashIcon size={13} />
                        <span>{isRevoking ? 'Revoking…' : 'Revoke'}</span>
                      </button>
                    )}
                  </div>
                </div>
              );
            })
          )}
        </div>
      </section>
    </div>
  );
}
