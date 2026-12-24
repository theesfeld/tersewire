import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import { api, isAPIError } from '../../api/client';
import { useAppStore } from '../../store/useAppStore';
import type {
  AuditLogEntry,
  InstanceSettings,
  SMTPTestResponse,
  ServerConfig,
} from '../../types/api';
import {
  AdminErrorBanner,
  AdminNumberField,
  AdminSaveBar,
  AdminSectionHeading,
  AdminToggleRow,
} from './AdminPrimitives';
import { formatDateTime } from './adminUtils';

const MASKED_SENTINEL = '********';

const AUDIT_ACTION_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: '', label: 'All actions' },
  { value: 'settings.update', label: 'settings.update' },
  { value: 'invite.create', label: 'invite.create' },
  { value: 'invite.revoke', label: 'invite.revoke' },
  { value: 'user.suspend', label: 'user.suspend' },
  { value: 'user.restore', label: 'user.restore' },
  { value: 'user.role_change', label: 'user.role_change' },
  { value: 'user.force_logout', label: 'user.force_logout' },
  { value: 'user.delete', label: 'user.delete' },
  { value: 'report.resolve', label: 'report.resolve' },
  { value: 'maintenance.flush_views', label: 'maintenance.flush_views' },
  { value: 'maintenance.rebuild_timelines', label: 'maintenance.rebuild_timelines' },
  { value: 'maintenance.prune_sessions', label: 'maintenance.prune_sessions' },
];

export interface SmtpAuditSectionProps {
  settings: InstanceSettings;
  onSaved: (res: { settings: InstanceSettings; config: ServerConfig }) => void;
}

export function SmtpAuditSection({ settings, onSaved }: SmtpAuditSectionProps) {
  const addToast = useAppStore((s) => s.addToast);

  // SMTP form state
  const [smtpEnabled, setSmtpEnabled] = useState(Boolean(settings.policies.smtp_enabled));
  const [smtpHost, setSmtpHost] = useState(settings.policies.smtp_host || '');
  const [smtpPort, setSmtpPort] = useState(String(settings.policies.smtp_port || 587));
  const [smtpUsername, setSmtpUsername] = useState(settings.policies.smtp_username || '');
  const [smtpPassword, setSmtpPassword] = useState(settings.policies.smtp_password || '');
  const [passwordEdited, setPasswordEdited] = useState(false);
  const [smtpFrom, setSmtpFrom] = useState(settings.policies.smtp_from || '');
  const [smtpTls, setSmtpTls] = useState(Boolean(settings.policies.smtp_tls));

  const [savingSmtp, setSavingSmtp] = useState(false);
  const [smtpError, setSmtpError] = useState<string | null>(null);
  const [testingSmtp, setTestingSmtp] = useState(false);
  const [smtpTestResult, setSmtpTestResult] = useState<SMTPTestResponse | null>(null);

  // Audit Log state
  const [actionFilter, setActionFilter] = useState('');
  const [auditEntries, setAuditEntries] = useState<AuditLogEntry[]>([]);
  const [auditCursor, setAuditCursor] = useState<string | undefined>(undefined);
  const [auditHasMore, setAuditHasMore] = useState(false);
  const [loadingAudit, setLoadingAudit] = useState(true);
  const [loadingMoreAudit, setLoadingMoreAudit] = useState(false);
  const [auditError, setAuditError] = useState<string | null>(null);

  useEffect(() => {
    setSmtpEnabled(Boolean(settings.policies.smtp_enabled));
    setSmtpHost(settings.policies.smtp_host || '');
    setSmtpPort(String(settings.policies.smtp_port || 587));
    setSmtpUsername(settings.policies.smtp_username || '');
    setSmtpPassword(settings.policies.smtp_password || '');
    setPasswordEdited(false);
    setSmtpFrom(settings.policies.smtp_from || '');
    setSmtpTls(Boolean(settings.policies.smtp_tls));
  }, [settings]);

  const actionFilterRef = useRef(actionFilter);
  const auditAbortRef = useRef<AbortController | null>(null);
  const auditReqIdRef = useRef(0);

  useEffect(() => {
    actionFilterRef.current = actionFilter;
  }, [actionFilter]);

  const loadAuditLogs = useCallback(
    async (action: string, mode: 'initial' | 'more', cursor?: string) => {
      auditAbortRef.current?.abort();
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      if (!expectedUserId) {
        auditAbortRef.current = null;
        auditReqIdRef.current += 1;
        setLoadingAudit(false);
        setLoadingMoreAudit(false);
        return;
      }

      const controller = new AbortController();
      auditAbortRef.current = controller;
      const reqId = ++auditReqIdRef.current;

      if (mode === 'initial') {
        setLoadingAudit(true);
        setLoadingMoreAudit(false);
        setAuditError(null);
      } else {
        setLoadingMoreAudit(true);
      }

      try {
        const page = await api.listAuditLogs(action || undefined, cursor, 30, controller.signal);
        if (
          controller.signal.aborted ||
          reqId !== auditReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        const items = page.items ?? [];
        if (mode === 'initial') {
          setAuditEntries(items);
        } else {
          setAuditEntries((prev) => {
            const seen = new Set(prev.map((e) => e.id));
            return [...prev, ...items.filter((e) => !seen.has(e.id))];
          });
        }
        setAuditCursor(page.next_cursor);
        setAuditHasMore(Boolean(page.has_more && page.next_cursor));
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== auditReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setAuditError(isAPIError(err) ? err.message : 'Could not load audit log.');
      } finally {
        if (auditAbortRef.current === controller) {
          auditAbortRef.current = null;
        }
        if (
          !controller.signal.aborted &&
          reqId === auditReqIdRef.current &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          setLoadingAudit(false);
          setLoadingMoreAudit(false);
        }
      }
    },
    [],
  );

  useEffect(() => {
    void loadAuditLogs(actionFilter, 'initial');
    return () => {
      auditAbortRef.current?.abort();
      auditAbortRef.current = null;
      auditReqIdRef.current += 1;
    };
  }, [actionFilter, loadAuditLogs]);

  async function handleSaveSmtp(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (savingSmtp || !expectedUserId) return;

    const portNum = Number.parseInt(smtpPort, 10);
    if (Number.isNaN(portNum) || portNum < 1 || portNum > 65535) {
      setSmtpError('SMTP port must be between 1 and 65535.');
      return;
    }

    setSavingSmtp(true);
    setSmtpError(null);
    try {
      const passwordPatch =
        passwordEdited && smtpPassword !== MASKED_SENTINEL
          ? { smtp_password: smtpPassword }
          : {};

      const res = await api.updateAdminSettings({
        policies: {
          smtp_enabled: smtpEnabled,
          smtp_host: smtpHost.trim(),
          smtp_port: portNum,
          smtp_username: smtpUsername.trim(),
          ...passwordPatch,
          smtp_from: smtpFrom.trim(),
          smtp_tls: smtpTls,
        },
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      onSaved(res);
      setPasswordEdited(false);
      addToast('Self-hosted SMTP settings saved');
      void loadAuditLogs(actionFilterRef.current, 'initial');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setSmtpError(isAPIError(err) ? err.message : 'Could not save SMTP settings.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSavingSmtp(false);
      }
    }
  }

  async function handleTestSmtp() {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (testingSmtp || !expectedUserId) return;
    const portNum = Number.parseInt(smtpPort, 10);
    if (Number.isNaN(portNum) || portNum < 1 || portNum > 65535) {
      setSmtpError('Enter a valid SMTP port (1–65535) before testing.');
      return;
    }

    setTestingSmtp(true);
    setSmtpError(null);
    setSmtpTestResult(null);
    try {
      const res = await api.testAdminSMTP({
        host: smtpHost.trim() || undefined,
        port: portNum,
        username: smtpUsername.trim() || undefined,
        password:
          passwordEdited && smtpPassword !== MASKED_SENTINEL ? smtpPassword : undefined,
        tls: smtpTls,
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setSmtpTestResult(res);
      if (res.ok) {
        addToast(`SMTP verified (${res.latency_ms}ms)`);
      } else {
        addToast(res.error || 'SMTP connection failed', 'error');
      }
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : 'Could not test SMTP connection.';
      setSmtpError(msg);
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setTestingSmtp(false);
      }
    }
  }

  return (
    <div className="flex flex-col gap-7 px-4 py-5">
      {/* Self-Hosted SMTP Configuration */}
      <form onSubmit={handleSaveSmtp} noValidate className="flex flex-col gap-4">
        <AdminSectionHeading
          title="Self-Hosted SMTP (Optional)"
          description="Connect your own local or self-hosted SMTP relay. Zero third-party SaaS mail providers required."
          rightSlot={
            <button
              type="button"
              disabled={testingSmtp}
              onClick={() => void handleTestSmtp()}
              className="inline-flex h-[34px] items-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[13px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)] disabled:opacity-50"
            >
              {testingSmtp ? 'Testing…' : 'Test SMTP Connection'}
            </button>
          }
        />

        {smtpError && <AdminErrorBanner message={smtpError} />}

        {smtpTestResult && (
          <div
            role="status"
            className={`rounded-[12px] border px-3.5 py-2.5 text-[13px] leading-5 ${
              smtpTestResult.ok
                ? 'border-[var(--repost)]/40 bg-[var(--repost-tint)] text-[var(--text-primary)]'
                : 'border-[var(--danger-border)] bg-[var(--danger-tint)] text-[var(--danger)]'
            }`}
          >
            <strong>{smtpTestResult.ok ? 'Connection OK' : 'Connection failed'}</strong>
            <span className="tw-nums ml-2 text-[12px] opacity-80">
              ({smtpTestResult.latency_ms} ms)
            </span>
            {smtpTestResult.message && <span> — {smtpTestResult.message}</span>}
            {smtpTestResult.error && <span> — {smtpTestResult.error}</span>}
          </div>
        )}

        <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
          <AdminToggleRow
            id="tw-smtp-enabled"
            title="Enable Self-Hosted SMTP"
            description="Activate outbound transactional mail via your own relay."
            checked={smtpEnabled}
            onChange={setSmtpEnabled}
          />
          <AdminToggleRow
            id="tw-smtp-tls"
            title="Use TLS / STARTTLS"
            description="Encrypt SMTP transport (implicit TLS on 465, STARTTLS on 587)."
            checked={smtpTls}
            onChange={setSmtpTls}
          />
        </div>

        <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
          <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)] sm:col-span-2">
            <label
              htmlFor="tw-smtp-host"
              className="block text-[12px] font-medium leading-4 text-[var(--text-secondary)]"
            >
              SMTP Host
            </label>
            <input
              id="tw-smtp-host"
              type="text"
              value={smtpHost}
              onChange={(e) => setSmtpHost(e.target.value)}
              placeholder="mail.example.com"
              className="mt-0.5 w-full border-0 bg-transparent font-mono text-[14px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
            />
          </div>

          <AdminNumberField
            id="tw-smtp-port"
            label="SMTP Port"
            value={smtpPort}
            onChange={setSmtpPort}
            min={1}
            max={65535}
          />
        </div>

        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
            <label
              htmlFor="tw-smtp-user"
              className="block text-[12px] font-medium leading-4 text-[var(--text-secondary)]"
            >
              SMTP Username
            </label>
            <input
              id="tw-smtp-user"
              type="text"
              autoComplete="off"
              value={smtpUsername}
              onChange={(e) => setSmtpUsername(e.target.value)}
              placeholder="noreply@example.com"
              className="mt-0.5 w-full border-0 bg-transparent font-mono text-[14px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
            />
          </div>

          <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
            <div className="flex items-center justify-between text-[12px] leading-4 text-[var(--text-secondary)]">
              <label htmlFor="tw-smtp-pass">SMTP Password</label>
              {!passwordEdited && smtpPassword === MASKED_SENTINEL && (
                <span className="text-[11px] text-[var(--accent)]">Stored (masked)</span>
              )}
            </div>
            <input
              id="tw-smtp-pass"
              type="password"
              autoComplete="new-password"
              value={smtpPassword}
              onFocus={() => {
                if (!passwordEdited && smtpPassword === MASKED_SENTINEL) {
                  setSmtpPassword('');
                  setPasswordEdited(true);
                }
              }}
              onChange={(e) => {
                setSmtpPassword(e.target.value);
                setPasswordEdited(true);
              }}
              placeholder={MASKED_SENTINEL}
              className="mt-0.5 w-full border-0 bg-transparent font-mono text-[14px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
            />
          </div>
        </div>

        <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
          <label
            htmlFor="tw-smtp-from"
            className="block text-[12px] font-medium leading-4 text-[var(--text-secondary)]"
          >
            From address
          </label>
          <input
            id="tw-smtp-from"
            type="text"
            value={smtpFrom}
            onChange={(e) => setSmtpFrom(e.target.value)}
            placeholder="Tersewire <noreply@example.com>"
            className="mt-0.5 w-full border-0 bg-transparent font-mono text-[14px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
          />
        </div>

        <AdminSaveBar
          saving={savingSmtp}
          label="Save SMTP settings"
          hint="Existing masked password is preserved unless you type a new one."
        />
      </form>

      {/* Immutable Audit Log */}
      <section className="flex flex-col gap-3 border-t border-[var(--border-primary)] pt-5">
        <AdminSectionHeading
          title="Immutable Audit Log"
          description="Append-only trail of every superadmin and moderator action with timestamp, actor, target, summary, and client IP."
          rightSlot={
            <div className="flex items-center gap-2">
              <select
                aria-label="Filter audit logs by action"
                value={actionFilter}
                onChange={(e) => {
                  const next = e.target.value;
                  actionFilterRef.current = next;
                  setActionFilter(next);
                }}
                className="h-[32px] rounded-full border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3 text-[12px] font-bold text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
              >
                {AUDIT_ACTION_OPTIONS.map((opt) => (
                  <option key={opt.value || 'all'} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>
              <button
                type="button"
                disabled={loadingAudit}
                onClick={() => void loadAuditLogs(actionFilter, 'initial')}
                className="inline-flex h-[32px] items-center rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[12px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)] disabled:opacity-50"
              >
                Refresh
              </button>
            </div>
          }
        />

        {auditError && (
          <AdminErrorBanner
            message={auditError}
            onRetry={() => void loadAuditLogs(actionFilter, 'initial')}
          />
        )}

        {loadingAudit ? (
          <div className="py-8 text-center text-[13px] text-[var(--text-secondary)]">
            Loading audit log…
          </div>
        ) : auditEntries.length === 0 ? (
          <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-4 py-8 text-center text-[13px] text-[var(--text-secondary)]">
            No audit log entries found for this filter.
          </div>
        ) : (
          <>
            <div className="overflow-x-auto rounded-[12px] border border-[var(--border-primary)]">
              <table className="w-full border-collapse text-left text-[12px]">
                <thead>
                  <tr className="border-b border-[var(--border-primary)] bg-[var(--bg-secondary)] text-[11px] uppercase tracking-wide text-[var(--text-secondary)]">
                    <th className="px-3 py-2.5 font-bold">Time</th>
                    <th className="px-3 py-2.5 font-bold">Actor</th>
                    <th className="px-3 py-2.5 font-bold">Action</th>
                    <th className="px-3 py-2.5 font-bold">Target</th>
                    <th className="px-3 py-2.5 font-bold">Summary</th>
                    <th className="px-3 py-2.5 font-bold">IP</th>
                  </tr>
                </thead>
                <tbody>
                  {auditEntries.map((entry) => (
                    <tr
                      key={entry.id}
                      className="border-b border-[var(--border-primary)] last:border-b-0 hover:bg-[var(--bg-post-hover)]"
                    >
                      <td className="tw-nums whitespace-nowrap px-3 py-2.5 text-[var(--text-secondary)]">
                        {formatDateTime(entry.created_at)}
                      </td>
                      <td className="whitespace-nowrap px-3 py-2.5 font-semibold text-[var(--text-primary)]">
                        @{entry.actor_handle || entry.actor_id}
                      </td>
                      <td className="whitespace-nowrap px-3 py-2.5">
                        <code className="rounded-[4px] bg-[var(--bg-secondary)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--accent)]">
                          {entry.action}
                        </code>
                      </td>
                      <td className="whitespace-nowrap px-3 py-2.5 font-mono text-[11px] text-[var(--text-secondary)]">
                        {entry.target_type}
                        {entry.target_id ? `:${entry.target_id}` : ''}
                      </td>
                      <td className="min-w-[180px] px-3 py-2.5 text-[var(--text-primary)]">
                        {entry.summary}
                      </td>
                      <td className="tw-nums whitespace-nowrap px-3 py-2.5 font-mono text-[11px] text-[var(--text-secondary)]">
                        {entry.ip_address || '—'}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            {auditHasMore && auditCursor && (
              <div className="flex justify-center pt-1">
                <button
                  type="button"
                  disabled={loadingMoreAudit}
                  onClick={() => void loadAuditLogs(actionFilter, 'more', auditCursor)}
                  className="inline-flex h-[34px] items-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[12px] font-bold text-[var(--accent)] hover:bg-[var(--accent-tint)] disabled:opacity-50"
                >
                  {loadingMoreAudit ? 'Loading…' : 'Load more audit entries'}
                </button>
              </div>
            )}
          </>
        )}
      </section>
    </div>
  );
}
