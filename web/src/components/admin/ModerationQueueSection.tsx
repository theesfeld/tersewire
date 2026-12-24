import { useCallback, useEffect, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { api, isAPIError } from '../../api/client';
import { useAppStore } from '../../store/useAppStore';
import type { Report, ReportStatus, ResolveReportAction } from '../../types/api';
import { AdminErrorBanner, AdminSectionHeading } from './AdminPrimitives';
import { formatDateTime } from './adminUtils';

type ReportFilter = ReportStatus | 'all';

const FILTER_OPTIONS: ReadonlyArray<{ id: ReportFilter; label: string }> = [
  { id: 'open', label: 'Open' },
  { id: 'resolved', label: 'Resolved' },
  { id: 'dismissed', label: 'Dismissed' },
  { id: 'all', label: 'All' },
];

export interface ModerationQueueSectionProps {
  onReportResolved?: () => void;
}

export function ModerationQueueSection({ onReportResolved }: ModerationQueueSectionProps) {
  const addToast = useAppStore((s) => s.addToast);

  const [statusFilter, setStatusFilter] = useState<ReportFilter>('open');
  const [reports, setReports] = useState<Report[]>([]);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notesById, setNotesById] = useState<Record<string, string>>({});
  const [resolvingId, setResolvingId] = useState<string | null>(null);

  const statusFilterRef = useRef<ReportFilter>(statusFilter);
  const abortRef = useRef<AbortController | null>(null);
  const reqIdRef = useRef(0);

  useEffect(() => {
    statusFilterRef.current = statusFilter;
  }, [statusFilter]);

  const fetchReports = useCallback(
    async (filter: ReportFilter, mode: 'initial' | 'more', cursor?: string) => {
      abortRef.current?.abort();
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      if (!expectedUserId) {
        abortRef.current = null;
        reqIdRef.current += 1;
        setLoading(false);
        setLoadingMore(false);
        return;
      }

      const controller = new AbortController();
      abortRef.current = controller;
      const reqId = ++reqIdRef.current;

      if (mode === 'initial') {
        setLoading(true);
        setLoadingMore(false);
        setError(null);
      } else {
        setLoadingMore(true);
      }

      try {
        const page = await api.listAdminReports(filter, cursor, 30, controller.signal);
        if (
          controller.signal.aborted ||
          reqId !== reqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        const items = page.items ?? [];
        if (mode === 'initial') {
          setReports(items);
        } else {
          setReports((prev) => {
            const seen = new Set(prev.map((r) => r.id));
            return [...prev, ...items.filter((r) => !seen.has(r.id))];
          });
        }
        setNextCursor(page.next_cursor);
        setHasMore(Boolean(page.has_more && page.next_cursor));
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== reqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        setError(isAPIError(err) ? err.message : 'Could not load moderation queue.');
      } finally {
        if (abortRef.current === controller) {
          abortRef.current = null;
        }
        if (
          !controller.signal.aborted &&
          reqId === reqIdRef.current &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          setLoading(false);
          setLoadingMore(false);
        }
      }
    },
    [],
  );

  useEffect(() => {
    void fetchReports(statusFilter, 'initial');
    return () => {
      abortRef.current?.abort();
      abortRef.current = null;
      reqIdRef.current += 1;
    };
  }, [statusFilter, fetchReports]);

  async function handleResolve(report: Report, action: ResolveReportAction) {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (resolvingId || !expectedUserId) return;
    setResolvingId(report.id);
    setError(null);
    const note = (notesById[report.id] ?? '').trim();

    try {
      const { report: updated } = await api.resolveAdminReport(report.id, {
        action,
        resolution_note: note,
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;

      const currentFilter = statusFilterRef.current;
      setReports((prev) => {
        if (
          currentFilter === 'open' ||
          (currentFilter !== 'all' && currentFilter !== updated.status)
        ) {
          return prev.filter((r) => r.id !== report.id);
        }
        return prev.map((r) => (r.id === report.id ? updated : r));
      });

      const actionLabel =
        action === 'dismiss'
          ? 'Report dismissed'
          : action === 'delete_post'
            ? 'Post deleted & report resolved'
            : action === 'suspend_user'
              ? 'User suspended & report resolved'
              : 'Post deleted & user suspended';

      addToast(actionLabel);
      onReportResolved?.();
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : 'Could not resolve report.';
      setError(msg);
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setResolvingId(null);
      }
    }
  }

  return (
    <div className="flex flex-col gap-5 px-4 py-5">
      <AdminSectionHeading
        title="Moderation Queue"
        description="Review user-submitted reports and resolve them with audited moderation actions."
        rightSlot={
          <button
            type="button"
            disabled={loading}
            onClick={() => void fetchReports(statusFilter, 'initial')}
            className="inline-flex h-[32px] items-center rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[12px] font-bold text-[var(--text-primary)] hover:bg-[var(--bg-hover)] disabled:opacity-50"
          >
            Refresh
          </button>
        }
      />

      {/* Filter Pills */}
      <div role="tablist" aria-label="Filter reports by status" className="flex flex-wrap gap-2">
        {FILTER_OPTIONS.map((opt) => {
          const active = statusFilter === opt.id;
          return (
            <button
              key={opt.id}
              type="button"
              role="tab"
              aria-selected={active}
              onClick={() => {
                statusFilterRef.current = opt.id;
                setStatusFilter(opt.id);
              }}
              className={`h-[34px] rounded-full border px-4 text-[13px] font-bold transition-colors ${
                active
                  ? 'border-[var(--accent)] bg-[var(--accent)] text-[var(--accent-text-on)]'
                  : 'border-[var(--border-subtle)] bg-transparent text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
              }`}
            >
              {opt.label}
            </button>
          );
        })}
      </div>

      {error && (
        <AdminErrorBanner
          message={error}
          onRetry={() => void fetchReports(statusFilter, 'initial')}
        />
      )}

      {loading ? (
        <div className="py-10 text-center text-[14px] text-[var(--text-secondary)]">
          Loading reports…
        </div>
      ) : reports.length === 0 ? (
        <div className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-5 py-10 text-center">
          <div className="text-[16px] font-bold text-[var(--text-primary)]">
            {statusFilter === 'open' ? 'Moderation queue is clear' : 'No reports match this filter'}
          </div>
          <p className="mb-0 mt-1 text-[13px] text-[var(--text-secondary)]">
            {statusFilter === 'open'
              ? 'All open user reports have been handled.'
              : 'Try switching to another status filter.'}
          </p>
        </div>
      ) : (
        <div className="flex flex-col gap-3">
          {reports.map((report) => {
            const isOpen = report.status === 'open';
            const isBusy = resolvingId === report.id;
            const hasPost = Boolean(report.target_post_id);
            const hasUser = Boolean(report.target_user_id || report.target_user_handle);

            return (
              <article
                key={report.id}
                className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4"
              >
                {/* Header: Status, Reason, Reporter, Timestamp */}
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <span
                      className={`rounded-full px-2.5 py-0.5 text-[11px] font-bold uppercase ${
                        isOpen
                          ? 'bg-[var(--danger-tint)] text-[var(--danger)]'
                          : report.status === 'resolved'
                            ? 'bg-[var(--repost-tint)] text-[var(--repost)]'
                            : 'bg-[var(--bg-tertiary)] text-[var(--text-secondary)]'
                      }`}
                    >
                      {report.status}
                    </span>
                    <span className="rounded-full border border-[var(--border-subtle)] px-2.5 py-0.5 text-[11px] font-bold uppercase text-[var(--text-primary)]">
                      {report.reason}
                    </span>
                    <span className="text-[12px] text-[var(--text-secondary)]">
                      Reported by{' '}
                      {report.reporter_handle ? (
                        <Link
                          to={`/${encodeURIComponent(report.reporter_handle)}`}
                          className="font-semibold text-[var(--accent)] hover:underline"
                        >
                          @{report.reporter_handle}
                        </Link>
                      ) : (
                        <span className="font-mono">{report.reporter_id}</span>
                      )}
                    </span>
                  </div>

                  <time
                    dateTime={report.created_at}
                    className="tw-nums text-[12px] text-[var(--text-secondary)]"
                  >
                    {formatDateTime(report.created_at)}
                  </time>
                </div>

                {/* Target Post &/or User */}
                <div className="mt-3 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-primary)] p-3">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-[13px]">
                    <span className="text-[var(--text-secondary)]">
                      Target account:{' '}
                      {report.target_user_handle ? (
                        <Link
                          to={`/${encodeURIComponent(report.target_user_handle)}`}
                          className="font-bold text-[var(--text-primary)] hover:underline"
                        >
                          @{report.target_user_handle}
                        </Link>
                      ) : report.target_user_id ? (
                        <span className="font-mono text-[var(--text-primary)]">
                          {report.target_user_id}
                        </span>
                      ) : (
                        '—'
                      )}
                    </span>

                    {report.target_post_id && (
                      <Link
                        to={`/post/${encodeURIComponent(report.target_post_id)}`}
                        className="text-[12px] font-bold text-[var(--accent)] hover:underline"
                      >
                        View post #{report.target_post_id}
                      </Link>
                    )}
                  </div>

                  {report.target_post_body && (
                    <p className="mb-0 mt-2 whitespace-pre-wrap break-words border-l-2 border-[var(--border-subtle)] pl-3 text-[14px] leading-5 text-[var(--text-primary)]">
                      {report.target_post_body}
                    </p>
                  )}
                </div>

                {/* Reporter Details */}
                {report.details && (
                  <div className="mt-2.5 text-[13px] leading-5 text-[var(--text-secondary)]">
                    <strong className="text-[var(--text-primary)]">Details:</strong> {report.details}
                  </div>
                )}

                {/* Resolution Info or Action Controls */}
                {isOpen ? (
                  <div className="mt-3.5 flex flex-col gap-2.5 border-t border-[var(--border-primary)] pt-3">
                    <input
                      type="text"
                      maxLength={300}
                      disabled={isBusy}
                      value={notesById[report.id] ?? ''}
                      onChange={(e) =>
                        setNotesById((prev) => ({ ...prev, [report.id]: e.target.value }))
                      }
                      placeholder="Optional resolution note (recorded in audit log)…"
                      className="h-[36px] w-full rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 text-[13px] text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60 focus:border-[var(--accent)]"
                    />
                    <div className="flex flex-wrap items-center gap-2">
                      <button
                        type="button"
                        disabled={isBusy}
                        onClick={() => void handleResolve(report, 'dismiss')}
                        className="inline-flex h-[32px] items-center rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[12px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
                      >
                        Dismiss
                      </button>

                      {hasPost && (
                        <button
                          type="button"
                          disabled={isBusy}
                          onClick={() => void handleResolve(report, 'delete_post')}
                          className="inline-flex h-[32px] items-center rounded-full border border-[var(--danger-border)] bg-transparent px-3.5 text-[12px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)] disabled:opacity-50"
                        >
                          Delete Post
                        </button>
                      )}

                      {hasUser && (
                        <button
                          type="button"
                          disabled={isBusy}
                          onClick={() => void handleResolve(report, 'suspend_user')}
                          className="inline-flex h-[32px] items-center rounded-full border border-[var(--danger-border)] bg-transparent px-3.5 text-[12px] font-bold text-[var(--danger)] transition-colors hover:bg-[var(--danger-tint)] disabled:opacity-50"
                        >
                          Suspend User
                        </button>
                      )}

                      {hasPost && hasUser && (
                        <button
                          type="button"
                          disabled={isBusy}
                          onClick={() => void handleResolve(report, 'delete_and_suspend')}
                          className="inline-flex h-[32px] items-center rounded-full border-0 bg-[var(--danger)] px-3.5 text-[12px] font-bold text-white transition-colors hover:bg-[var(--danger-hover)] disabled:opacity-50"
                        >
                          Delete &amp; Suspend
                        </button>
                      )}
                    </div>
                  </div>
                ) : (
                  <div className="mt-3 border-t border-[var(--border-primary)] pt-2.5 text-[12px] text-[var(--text-secondary)]">
                    Handled by{' '}
                    <strong className="text-[var(--text-primary)]">
                      {report.resolved_by_handle ? `@${report.resolved_by_handle}` : 'staff'}
                    </strong>
                    {report.resolved_at ? ` · ${formatDateTime(report.resolved_at)}` : ''}
                    {report.resolution_note ? ` — "${report.resolution_note}"` : ''}
                  </div>
                )}
              </article>
            );
          })}

          {hasMore && nextCursor && (
            <div className="flex justify-center pt-2">
              <button
                type="button"
                disabled={loadingMore}
                onClick={() => void fetchReports(statusFilter, 'more', nextCursor)}
                className="inline-flex h-[36px] items-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[13px] font-bold text-[var(--accent)] hover:bg-[var(--accent-tint)] disabled:opacity-50"
              >
                {loadingMore ? 'Loading…' : 'Load more reports'}
              </button>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
