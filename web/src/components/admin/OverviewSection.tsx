import { useState } from 'react';
import { api, isAPIError } from '../../api/client';
import { formatFullCount } from '../../lib/text';
import { useAppStore } from '../../store/useAppStore';
import type { AdminOverview, MaintenanceAction, ServerConfig } from '../../types/api';
import { AdminErrorBanner, AdminSectionHeading } from './AdminPrimitives';
import {
  formatBytes,
  formatEngineLabel,
  formatUptime,
  triggerJsonDownload,
} from './adminUtils';

export interface OverviewSectionProps {
  overview: AdminOverview | null;
  loading: boolean;
  error: string | null;
  config: ServerConfig;
  onRefresh: () => void;
  onOpenModeration: () => void;
}

export function OverviewSection({
  overview,
  loading,
  error,
  config,
  onRefresh,
  onOpenModeration,
}: OverviewSectionProps) {
  const addToast = useAppStore((s) => s.addToast);

  const [runningAction, setRunningAction] = useState<MaintenanceAction | 'export' | null>(null);
  const [maintenanceNotice, setMaintenanceNotice] = useState<string | null>(null);
  const [maintenanceError, setMaintenanceError] = useState<string | null>(null);

  const acquired = overview?.pool?.acquired_conns ?? overview?.pool_acquired_conns ?? 0;
  const idle = overview?.pool?.idle_conns ?? overview?.pool_idle_conns ?? 0;
  const total = overview?.pool?.total_conns ?? overview?.pool_total_conns ?? 0;
  const maxConns = overview?.pool?.max_conns ?? overview?.pool_max_conns ?? 0;
  const acquiredPct = maxConns > 0 ? Math.min(100, Math.round((acquired / maxConns) * 100)) : 0;
  const idlePct =
    maxConns > 0 ? Math.min(100 - acquiredPct, Math.round((idle / maxConns) * 100)) : 0;
  const openReports = overview?.open_reports_count ?? 0;

  async function handleRunMaintenance(action: MaintenanceAction) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (runningAction || !expectedUserId) return;
    setRunningAction(action);
    setMaintenanceError(null);
    setMaintenanceNotice(null);
    try {
      const res = await api.runMaintenance(action);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = res.message || `Completed ${action} (${res.affected} affected)`;
      setMaintenanceNotice(msg);
      addToast(msg);
      onRefresh();
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : `Maintenance action ${action} failed.`;
      setMaintenanceError(msg);
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setRunningAction(null);
      }
    }
  }

  async function handleExportConfig() {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (runningAction || !expectedUserId) return;
    setRunningAction('export');
    setMaintenanceError(null);
    try {
      const payload = await api.exportAdminConfig();
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const stamp = new Date().toISOString().slice(0, 10);
      triggerJsonDownload(payload, `tersewire-config-${stamp}.json`);
      const msg = 'Exported sanitized tersewire-config.json';
      setMaintenanceNotice(msg);
      addToast(msg);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : 'Could not export instance configuration.';
      setMaintenanceError(msg);
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setRunningAction(null);
      }
    }
  }

  return (
    <div className="flex flex-col gap-6 px-4 py-5">
      <AdminSectionHeading
        title="Overview & Maintenance"
        description="Strictly operational server telemetry and one-click maintenance tasks. Zero user reach or engagement analytics."
        rightSlot={
          <button
            type="button"
            disabled={loading}
            onClick={onRefresh}
            className="inline-flex h-[34px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
          >
            {loading ? 'Refreshing…' : 'Refresh'}
          </button>
        }
      />

      {error && <AdminErrorBanner message={error} onRetry={onRefresh} />}

      {/* Operational Metric Cards */}
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
        <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3">
          <div className="text-[12px] text-[var(--text-secondary)]">Total Users</div>
          <div className="tw-nums mt-1 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
            {loading && !overview ? '—' : formatFullCount(overview?.total_users ?? 0)}
          </div>
        </div>

        <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3">
          <div className="text-[12px] text-[var(--text-secondary)]">Active Posts</div>
          <div className="tw-nums mt-1 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
            {loading && !overview ? '—' : formatFullCount(overview?.active_posts ?? 0)}
          </div>
        </div>

        <button
          type="button"
          onClick={onOpenModeration}
          className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3 text-left transition-colors hover:border-[var(--accent)]"
        >
          <div className="flex items-center justify-between gap-2 text-[12px] text-[var(--text-secondary)]">
            <span>Open Reports</span>
            {openReports > 0 && (
              <span className="tw-nums rounded-full bg-[var(--danger)] px-2 py-0.5 text-[11px] font-bold leading-none text-white">
                {openReports}
              </span>
            )}
          </div>
          <div className="tw-nums mt-1 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
            {loading && !overview ? '—' : formatFullCount(openReports)}
          </div>
        </button>

        <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3">
          <div className="text-[12px] text-[var(--text-secondary)]">Media Disk Usage</div>
          <div className="tw-nums mt-1 text-[16px] font-extrabold leading-6 text-[var(--text-primary)]">
            {loading && !overview
              ? '—'
              : `${formatFullCount(overview?.media_file_count ?? 0)} files · ${formatBytes(
                  overview?.media_disk_bytes ?? 0,
                )}`}
          </div>
        </div>

        <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3">
          <div className="text-[12px] text-[var(--text-secondary)]">Database &amp; Cache</div>
          <div className="mt-1 truncate text-[14px] font-bold leading-5 text-[var(--text-primary)]">
            {formatEngineLabel(overview?.db_mode || config.db_mode, 'db')}
          </div>
          <div className="truncate text-[12px] leading-4 text-[var(--text-secondary)]">
            {formatEngineLabel(overview?.cache_mode || config.cache_mode, 'cache')}
          </div>
        </div>

        <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3">
          <div className="text-[12px] text-[var(--text-secondary)]">Uptime &amp; Runtime</div>
          <div className="tw-nums mt-1 truncate text-[16px] font-extrabold leading-6 text-[var(--text-primary)]">
            {loading && !overview ? '—' : formatUptime(overview?.uptime_seconds ?? 0)}
          </div>
          <div className="truncate font-mono text-[12px] leading-4 text-[var(--text-secondary)]">
            {overview?.go_version || 'Go runtime'}
          </div>
        </div>
      </div>

      {/* pgxpool Connection Utilization */}
      <section className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h3 className="m-0 text-[15px] font-bold leading-5 text-[var(--text-primary)]">
              PostgreSQL Connection Pool (pgxpool)
            </h3>
            <p className="mb-0 mt-0.5 text-[12px] text-[var(--text-secondary)]">
              Live acquired, idle, total, and maximum configured pool connections.
            </p>
          </div>
          <span className="tw-nums font-mono text-[13px] font-bold text-[var(--text-primary)]">
            {total} / {maxConns || '—'} ({maxConns > 0 ? Math.round((total / maxConns) * 100) : 0}%)
          </span>
        </div>

        <div
          role="progressbar"
          aria-label="pgxpool utilization"
          aria-valuenow={acquired}
          aria-valuemin={0}
          aria-valuemax={maxConns}
          className="mt-3 flex h-3 w-full overflow-hidden rounded-full bg-[var(--bg-tertiary)]"
        >
          <div
            style={{ width: `${acquiredPct}%` }}
            className="h-full bg-[var(--accent)] transition-all"
            title={`Acquired: ${acquired}`}
          />
          <div
            style={{ width: `${idlePct}%` }}
            className="h-full bg-[var(--border-subtle)] transition-all"
            title={`Idle: ${idle}`}
          />
        </div>

        <div className="tw-nums mt-3 grid grid-cols-2 gap-2 text-[12px] sm:grid-cols-4">
          <div className="flex items-center gap-1.5 text-[var(--text-secondary)]">
            <span className="h-2.5 w-2.5 rounded-full bg-[var(--accent)]" aria-hidden="true" />
            <span>Acquired:</span>
            <strong className="text-[var(--text-primary)]">{acquired}</strong>
          </div>
          <div className="flex items-center gap-1.5 text-[var(--text-secondary)]">
            <span
              className="h-2.5 w-2.5 rounded-full bg-[var(--border-subtle)]"
              aria-hidden="true"
            />
            <span>Idle:</span>
            <strong className="text-[var(--text-primary)]">{idle}</strong>
          </div>
          <div className="text-[var(--text-secondary)]">
            Total: <strong className="text-[var(--text-primary)]">{total}</strong>
          </div>
          <div className="text-[var(--text-secondary)]">
            Max: <strong className="text-[var(--text-primary)]">{maxConns}</strong>
          </div>
        </div>
      </section>

      {/* One-Click Maintenance Operations */}
      <section className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4">
        <h3 className="m-0 text-[15px] font-bold leading-5 text-[var(--text-primary)]">
          Maintenance Operations
        </h3>
        <p className="mb-0 mt-0.5 text-[12px] text-[var(--text-secondary)]">
          Every maintenance action is recorded in the immutable admin audit log.
        </p>

        {maintenanceError && (
          <div className="mt-3">
            <AdminErrorBanner message={maintenanceError} />
          </div>
        )}

        {maintenanceNotice && (
          <div
            role="status"
            className="mt-3 rounded-[10px] border border-[var(--accent)]/40 bg-[var(--accent-tint)] px-3.5 py-2.5 text-[13px] font-medium text-[var(--text-primary)]"
          >
            {maintenanceNotice}
          </div>
        )}

        <div className="mt-4 grid grid-cols-1 gap-2.5 sm:grid-cols-2">
          <button
            type="button"
            disabled={runningAction !== null}
            onClick={() => void handleRunMaintenance('flush-views')}
            className="flex flex-col items-start rounded-[12px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-3 text-left transition-colors hover:border-[var(--accent)] hover:bg-[var(--bg-hover)] disabled:opacity-50"
          >
            <span className="text-[14px] font-bold text-[var(--text-primary)]">
              {runningAction === 'flush-views' ? 'Flushing views…' : 'Flush Pending Views'}
            </span>
            <span className="mt-0.5 text-[12px] text-[var(--text-secondary)]">
              Commit buffered plain view increments from cache to PostgreSQL immediately.
            </span>
          </button>

          <button
            type="button"
            disabled={runningAction !== null}
            onClick={() => void handleRunMaintenance('rebuild-timelines')}
            className="flex flex-col items-start rounded-[12px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-3 text-left transition-colors hover:border-[var(--accent)] hover:bg-[var(--bg-hover)] disabled:opacity-50"
          >
            <span className="text-[14px] font-bold text-[var(--text-primary)]">
              {runningAction === 'rebuild-timelines'
                ? 'Rebuilding timeline…'
                : 'Rebuild Global Timeline Cache'}
            </span>
            <span className="mt-0.5 text-[12px] text-[var(--text-secondary)]">
              Repopulate the reverse-chronological global cache directly from PostgreSQL.
            </span>
          </button>

          <button
            type="button"
            disabled={runningAction !== null}
            onClick={() => void handleRunMaintenance('prune-sessions')}
            className="flex flex-col items-start rounded-[12px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-3 text-left transition-colors hover:border-[var(--accent)] hover:bg-[var(--bg-hover)] disabled:opacity-50"
          >
            <span className="text-[14px] font-bold text-[var(--text-primary)]">
              {runningAction === 'prune-sessions' ? 'Pruning sessions…' : 'Prune Expired Sessions'}
            </span>
            <span className="mt-0.5 text-[12px] text-[var(--text-secondary)]">
              Delete expired authentication session tokens from PostgreSQL.
            </span>
          </button>

          <button
            type="button"
            disabled={runningAction !== null}
            onClick={() => void handleExportConfig()}
            className="flex flex-col items-start rounded-[12px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-3 text-left transition-colors hover:border-[var(--accent)] hover:bg-[var(--bg-hover)] disabled:opacity-50"
          >
            <span className="text-[14px] font-bold text-[var(--text-primary)]">
              {runningAction === 'export' ? 'Exporting JSON…' : 'Export Config JSON'}
            </span>
            <span className="mt-0.5 text-[12px] text-[var(--text-secondary)]">
              Download sanitized instance settings &amp; policies backup (secrets redacted).
            </span>
          </button>
        </div>
      </section>
    </div>
  );
}
