import { useEffect, useState, type FormEvent } from 'react';
import { api, isAPIError } from '../../api/client';
import { useAppStore } from '../../store/useAppStore';
import type { InstanceSettings, ServerConfig } from '../../types/api';
import {
  AdminErrorBanner,
  AdminListField,
  AdminNumberField,
  AdminSaveBar,
  AdminSectionHeading,
} from './AdminPrimitives';
import { formatListInput, parseListInput } from './adminUtils';

export interface SecurityRateLimitsSectionProps {
  settings: InstanceSettings;
  onSaved: (res: { settings: InstanceSettings; config: ServerConfig }) => void;
}

export function SecurityRateLimitsSection({ settings, onSaved }: SecurityRateLimitsSectionProps) {
  const addToast = useAppStore((s) => s.addToast);

  const [rateLimitRps, setRateLimitRps] = useState(String(settings.policies.rate_limit_rps || 100));
  const [postsPerHour, setPostsPerHour] = useState(
    String(settings.policies.posts_per_hour_limit ?? 60),
  );
  const [repliesPerHour, setRepliesPerHour] = useState(
    String(settings.policies.replies_per_hour_limit ?? 120),
  );
  const [followsPerHour, setFollowsPerHour] = useState(
    String(settings.policies.follows_per_hour_limit ?? 100),
  );
  const [loginAttempts15m, setLoginAttempts15m] = useState(
    String(settings.policies.login_attempts_per_15m || 15),
  );
  const [sessionTtlHours, setSessionTtlHours] = useState(
    String(settings.policies.session_ttl_hours || 720),
  );
  const [maxSessionsPerUser, setMaxSessionsPerUser] = useState(
    String(settings.policies.max_sessions_per_user || 10),
  );
  const [newAccountCooldownMin, setNewAccountCooldownMin] = useState(
    String(settings.policies.new_account_cooldown_min ?? 0),
  );
  const [blockedIpsText, setBlockedIpsText] = useState(
    formatListInput(settings.policies.blocked_ips),
  );
  const [allowedIpsText, setAllowedIpsText] = useState(
    formatListInput(settings.policies.allowed_ips),
  );

  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setRateLimitRps(String(settings.policies.rate_limit_rps || 100));
    setPostsPerHour(String(settings.policies.posts_per_hour_limit ?? 60));
    setRepliesPerHour(String(settings.policies.replies_per_hour_limit ?? 120));
    setFollowsPerHour(String(settings.policies.follows_per_hour_limit ?? 100));
    setLoginAttempts15m(String(settings.policies.login_attempts_per_15m || 15));
    setSessionTtlHours(String(settings.policies.session_ttl_hours || 720));
    setMaxSessionsPerUser(String(settings.policies.max_sessions_per_user || 10));
    setNewAccountCooldownMin(String(settings.policies.new_account_cooldown_min ?? 0));
    setBlockedIpsText(formatListInput(settings.policies.blocked_ips));
    setAllowedIpsText(formatListInput(settings.policies.allowed_ips));
  }, [settings]);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving) return;

    const rps = Number.parseInt(rateLimitRps, 10);
    const postsHr = Number.parseInt(postsPerHour, 10);
    const repliesHr = Number.parseInt(repliesPerHour, 10);
    const followsHr = Number.parseInt(followsPerHour, 10);
    const loginAtt = Number.parseInt(loginAttempts15m, 10);
    const ttlHrs = Number.parseInt(sessionTtlHours, 10);
    const maxSess = Number.parseInt(maxSessionsPerUser, 10);
    const cooldownMin = Number.parseInt(newAccountCooldownMin, 10);

    if (Number.isNaN(rps) || rps < 1 || rps > 10000) {
      setError('Global rate limit RPS must be between 1 and 10000.');
      return;
    }
    if (Number.isNaN(postsHr) || postsHr < 0 || postsHr > 100000) {
      setError('Posts per hour limit must be between 0 and 100000.');
      return;
    }
    if (Number.isNaN(repliesHr) || repliesHr < 0 || repliesHr > 100000) {
      setError('Replies per hour limit must be between 0 and 100000.');
      return;
    }
    if (Number.isNaN(followsHr) || followsHr < 0 || followsHr > 100000) {
      setError('Follows per hour limit must be between 0 and 100000.');
      return;
    }
    if (Number.isNaN(loginAtt) || loginAtt < 1 || loginAtt > 1000) {
      setError('Login attempts per 15m must be between 1 and 1000.');
      return;
    }
    if (Number.isNaN(ttlHrs) || ttlHrs < 1 || ttlHrs > 8760) {
      setError('Session TTL hours must be between 1 and 8760.');
      return;
    }
    if (Number.isNaN(maxSess) || maxSess < 1 || maxSess > 100) {
      setError('Max sessions per user must be between 1 and 100.');
      return;
    }
    if (Number.isNaN(cooldownMin) || cooldownMin < 0 || cooldownMin > 10080) {
      setError('New account cooldown must be between 0 and 10080 minutes.');
      return;
    }

    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) return;

    setSaving(true);
    setError(null);
    try {
      const res = await api.updateAdminSettings({
        policies: {
          rate_limit_rps: rps,
          posts_per_hour_limit: postsHr,
          replies_per_hour_limit: repliesHr,
          follows_per_hour_limit: followsHr,
          login_attempts_per_15m: loginAtt,
          session_ttl_hours: ttlHrs,
          max_sessions_per_user: maxSess,
          new_account_cooldown_min: cooldownMin,
          blocked_ips: parseListInput(blockedIpsText),
          allowed_ips: parseListInput(allowedIpsText),
        },
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      onSaved(res);
      addToast('Rate limits & security policies saved (hot-reloaded)');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setError(isAPIError(err) ? err.message : 'Could not save security settings.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSaving(false);
      }
    }
  }

  return (
    <form onSubmit={handleSubmit} noValidate className="flex flex-col gap-5 px-4 py-5">
      <AdminSectionHeading
        title="Rate Limits & Security"
        description="Hot-reload global API throttling, per-action hourly budgets, session lifetimes, cooldowns, and live IP/CIDR rules."
      />

      {error && <AdminErrorBanner message={error} />}

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <AdminNumberField
          id="tw-sec-rps"
          label="Global Rate Limit RPS (live hot-reloaded)"
          value={rateLimitRps}
          onChange={setRateLimitRps}
          min={1}
          max={10000}
          hint="Requests/sec per IP; updates live limiter immediately"
        />
        <AdminNumberField
          id="tw-sec-login"
          label="Login attempts per 15 min"
          value={loginAttempts15m}
          onChange={setLoginAttempts15m}
          min={1}
          max={1000}
          hint="1–1000 attempts per 15-minute window"
        />
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
        <AdminNumberField
          id="tw-sec-posts-hr"
          label="Posts / hour"
          value={postsPerHour}
          onChange={setPostsPerHour}
          min={0}
          max={100000}
          hint="0 = unlimited"
        />
        <AdminNumberField
          id="tw-sec-replies-hr"
          label="Replies / hour"
          value={repliesPerHour}
          onChange={setRepliesPerHour}
          min={0}
          max={100000}
          hint="0 = unlimited"
        />
        <AdminNumberField
          id="tw-sec-follows-hr"
          label="Follows / hour"
          value={followsPerHour}
          onChange={setFollowsPerHour}
          min={0}
          max={100000}
          hint="0 = unlimited"
        />
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
        <AdminNumberField
          id="tw-sec-session-ttl"
          label="Session TTL (hours)"
          value={sessionTtlHours}
          onChange={setSessionTtlHours}
          min={1}
          max={8760}
          hint="1–8760 hrs (720 = 30d)"
        />
        <AdminNumberField
          id="tw-sec-max-sessions"
          label="Max sessions / user"
          value={maxSessionsPerUser}
          onChange={setMaxSessionsPerUser}
          min={1}
          max={100}
          hint="1–100 concurrent sessions"
        />
        <AdminNumberField
          id="tw-sec-cooldown"
          label="New account cooldown (min)"
          value={newAccountCooldownMin}
          onChange={setNewAccountCooldownMin}
          min={0}
          max={10080}
          hint="0 disables posting delay"
        />
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <AdminListField
          id="tw-sec-blocked-ips"
          label="Live IP Blocklist (IP or CIDR)"
          value={blockedIpsText}
          onChange={setBlockedIpsText}
          rows={4}
          placeholder={'203.0.113.42\n198.51.100.0/24'}
          hint="Requests from matching IPs/CIDRs are immediately rejected with 403."
        />
        <AdminListField
          id="tw-sec-allowed-ips"
          label="Live IP Allowlist (IP or CIDR)"
          value={allowedIpsText}
          onChange={setAllowedIpsText}
          rows={4}
          placeholder={'10.0.0.0/8\n192.168.1.0/24'}
          hint="Caution: when non-empty, ONLY listed IPs/CIDRs can reach this instance."
        />
      </div>

      <AdminSaveBar
        saving={saving}
        label="Save rate limits & security"
        hint="Global RPS and IP blocklist/allowlist take effect immediately without restarting."
      />
    </form>
  );
}
