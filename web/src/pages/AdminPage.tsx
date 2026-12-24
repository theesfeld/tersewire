import { useCallback, useEffect, useRef, useState } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { ArrowLeftIcon } from '../components/Icons';
import { AccountsSection } from '../components/admin/AccountsSection';
import { AdminErrorBanner } from '../components/admin/AdminPrimitives';
import { ContentMediaSection } from '../components/admin/ContentMediaSection';
import { GeoIPFeaturesSection } from '../components/admin/GeoIPFeaturesSection';
import { IdentitySection } from '../components/admin/IdentitySection';
import { ModerationQueueSection } from '../components/admin/ModerationQueueSection';
import { NetworkSection } from '../components/admin/NetworkSection';
import { OverviewSection } from '../components/admin/OverviewSection';
import { RegistrationInvitesSection } from '../components/admin/RegistrationInvitesSection';
import { SecurityRateLimitsSection } from '../components/admin/SecurityRateLimitsSection';
import { SmtpAuditSection } from '../components/admin/SmtpAuditSection';
import { TimelineSection } from '../components/admin/TimelineSection';
import { useAppStore } from '../store/useAppStore';
import type { AdminOverview, InstanceSettings, ServerConfig } from '../types/api';

type AdminTab =
  | 'overview'
  | 'identity'
  | 'network'
  | 'content'
  | 'registration'
  | 'timeline'
  | 'security'
  | 'geoip'
  | 'moderation'
  | 'accounts'
  | 'smtp-audit';

const ALL_ADMIN_TABS: ReadonlyArray<{ id: AdminTab; label: string; staffAllowed?: boolean }> = [
  { id: 'overview', label: 'Overview' },
  { id: 'identity', label: 'Identity' },
  { id: 'network', label: 'Network & TLS' },
  { id: 'content', label: 'Content & Media' },
  { id: 'registration', label: 'Registration' },
  { id: 'timeline', label: 'Timeline' },
  { id: 'security', label: 'Security' },
  { id: 'geoip', label: 'GeoIP & Features' },
  { id: 'moderation', label: 'Moderation', staffAllowed: true },
  { id: 'accounts', label: 'Accounts' },
  { id: 'smtp-audit', label: 'SMTP & Audit' },
];

function GlobeTabIcon({ size = 15 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      <circle cx="12" cy="12" r="9" stroke="currentColor" strokeWidth={1.9} />
      <path
        d="M3.5 9h17M3.5 15h17M12 3a13.5 13.5 0 0 1 0 18M12 3a13.5 13.5 0 0 0 0 18"
        stroke="currentColor"
        strokeWidth={1.65}
      />
    </svg>
  );
}

function isValidAdminTab(raw: string | null): raw is AdminTab {
  return Boolean(raw && ALL_ADMIN_TABS.some((t) => t.id === raw));
}

/**
 * 11-Section Superadmin Control Panel & Moderation Console (`/admin`).
 * - Accessible to `superadmin` (all 11 sections) and `moderator` (Moderation Queue only).
 * - Strictly operational telemetry (zero user reach/engagement analytics, zero public badges).
 */
export function AdminPage() {
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <AdminPageContent key={currentUserId ?? 'guest'} />;
}

function AdminPageContent() {
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();

  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const setConfig = useAppStore((s) => s.setConfig);
  const openAuthModal = useAppStore((s) => s.openAuthModal);

  const isSuperadmin = currentUser?.role === 'superadmin';
  const isModerator = currentUser?.role === 'moderator';
  const isStaff = isSuperadmin || isModerator;

  const visibleTabs = isSuperadmin
    ? ALL_ADMIN_TABS
    : ALL_ADMIN_TABS.filter((t) => t.staffAllowed);

  const queryTab = searchParams.get('tab');
  const [tab, setTab] = useState<AdminTab>(() => {
    if (isValidAdminTab(queryTab)) return queryTab;
    return isModerator ? 'moderation' : 'overview';
  });

  // Enforce moderator-only restriction when role settles
  useEffect(() => {
    if (!authChecked) return;
    if (isModerator && tab !== 'moderation') {
      setTab('moderation');
    } else if (isSuperadmin && isValidAdminTab(queryTab) && queryTab !== tab) {
      setTab(queryTab);
    }
  }, [authChecked, isModerator, isSuperadmin, queryTab, tab]);

  const [overview, setOverview] = useState<AdminOverview | null>(null);
  const [loadingOverview, setLoadingOverview] = useState(false);
  const [overviewError, setOverviewError] = useState<string | null>(null);

  const [settings, setSettings] = useState<InstanceSettings | null>(null);
  const [loadingSettings, setLoadingSettings] = useState(false);
  const [settingsError, setSettingsError] = useState<string | null>(null);

  const overviewAbortRef = useRef<AbortController | null>(null);
  const overviewReqIdRef = useRef(0);
  const settingsAbortRef = useRef<AbortController | null>(null);
  const settingsReqIdRef = useRef(0);

  // Abort any in-flight admin fetches on unmount
  useEffect(() => {
    return () => {
      overviewAbortRef.current?.abort();
      overviewAbortRef.current = null;
      overviewReqIdRef.current += 1;
      settingsAbortRef.current?.abort();
      settingsAbortRef.current = null;
      settingsReqIdRef.current += 1;
    };
  }, []);

  const loadOverview = useCallback(async () => {
    const activeUser = useAppStore.getState().currentUser;
    if (!activeUser || activeUser.role !== 'superadmin') {
      overviewAbortRef.current?.abort();
      overviewAbortRef.current = null;
      overviewReqIdRef.current += 1;
      setOverview(null);
      setOverviewError(null);
      setLoadingOverview(false);
      return;
    }

    const expectedUserId = activeUser.id;
    overviewAbortRef.current?.abort();
    const controller = new AbortController();
    overviewAbortRef.current = controller;
    const reqId = ++overviewReqIdRef.current;

    setLoadingOverview(true);
    setOverviewError(null);
    try {
      const data = await api.getAdminOverview(controller.signal);
      const latestUser = useAppStore.getState().currentUser;
      if (
        controller.signal.aborted ||
        reqId !== overviewReqIdRef.current ||
        latestUser?.id !== expectedUserId ||
        latestUser.role !== 'superadmin'
      ) {
        return;
      }
      setOverview(data);
    } catch (err) {
      const latestUser = useAppStore.getState().currentUser;
      if (
        controller.signal.aborted ||
        reqId !== overviewReqIdRef.current ||
        latestUser?.id !== expectedUserId ||
        latestUser.role !== 'superadmin'
      ) {
        return;
      }
      setOverviewError(isAPIError(err) ? err.message : 'Could not load operational telemetry.');
    } finally {
      if (overviewAbortRef.current === controller) {
        overviewAbortRef.current = null;
      }
      const latestUser = useAppStore.getState().currentUser;
      if (
        !controller.signal.aborted &&
        reqId === overviewReqIdRef.current &&
        latestUser?.id === expectedUserId &&
        latestUser.role === 'superadmin'
      ) {
        setLoadingOverview(false);
      }
    }
  }, []);

  const loadSettings = useCallback(async () => {
    const activeUser = useAppStore.getState().currentUser;
    if (!activeUser || activeUser.role !== 'superadmin') {
      settingsAbortRef.current?.abort();
      settingsAbortRef.current = null;
      settingsReqIdRef.current += 1;
      setSettings(null);
      setSettingsError(null);
      setLoadingSettings(false);
      return;
    }

    const expectedUserId = activeUser.id;
    settingsAbortRef.current?.abort();
    const controller = new AbortController();
    settingsAbortRef.current = controller;
    const reqId = ++settingsReqIdRef.current;

    setLoadingSettings(true);
    setSettingsError(null);
    try {
      const res = await api.getAdminSettings(controller.signal);
      const latestUser = useAppStore.getState().currentUser;
      if (
        controller.signal.aborted ||
        reqId !== settingsReqIdRef.current ||
        latestUser?.id !== expectedUserId ||
        latestUser.role !== 'superadmin'
      ) {
        return;
      }
      setSettings(res.settings);
      setConfig(res.config);
    } catch (err) {
      const latestUser = useAppStore.getState().currentUser;
      if (
        controller.signal.aborted ||
        reqId !== settingsReqIdRef.current ||
        latestUser?.id !== expectedUserId ||
        latestUser.role !== 'superadmin'
      ) {
        return;
      }
      setSettingsError(isAPIError(err) ? err.message : 'Could not load instance settings.');
    } finally {
      if (settingsAbortRef.current === controller) {
        settingsAbortRef.current = null;
      }
      const latestUser = useAppStore.getState().currentUser;
      if (
        !controller.signal.aborted &&
        reqId === settingsReqIdRef.current &&
        latestUser?.id === expectedUserId &&
        latestUser.role === 'superadmin'
      ) {
        setLoadingSettings(false);
      }
    }
  }, [setConfig]);

  useEffect(() => {
    if (!isSuperadmin) {
      overviewAbortRef.current?.abort();
      overviewAbortRef.current = null;
      overviewReqIdRef.current += 1;
      settingsAbortRef.current?.abort();
      settingsAbortRef.current = null;
      settingsReqIdRef.current += 1;
      setOverview(null);
      setSettings(null);
      setOverviewError(null);
      setSettingsError(null);
      setLoadingOverview(false);
      setLoadingSettings(false);
      return;
    }
    if (!authChecked) return;

    void loadOverview();
    void loadSettings();
    return () => {
      overviewAbortRef.current?.abort();
      overviewAbortRef.current = null;
      overviewReqIdRef.current += 1;
      settingsAbortRef.current?.abort();
      settingsAbortRef.current = null;
      settingsReqIdRef.current += 1;
    };
  }, [authChecked, isSuperadmin, loadOverview, loadSettings]);

  const handleSettingsSaved = useCallback(
    (res: { settings: InstanceSettings; config: ServerConfig }) => {
      if (useAppStore.getState().currentUser?.role !== 'superadmin') return;
      setSettings(res.settings);
      setConfig(res.config);
    },
    [setConfig],
  );

  function selectTab(next: AdminTab) {
    if (!isSuperadmin && next !== 'moderation') return;
    setTab(next);
    setSearchParams(next === 'overview' ? {} : { tab: next }, { replace: true });
  }

  function handleBack() {
    if (window.history.length > 1) {
      navigate(-1);
    } else {
      navigate('/settings');
    }
  }

  if (!authChecked) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center py-20">
        <div className="h-7 w-7 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]" />
      </div>
    );
  }

  if (!isStaff) {
    return (
      <div className="flex flex-1 flex-col">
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
            Instance Administration
          </h1>
        </div>

        <div className="mx-auto flex max-w-[400px] flex-1 flex-col items-start justify-center px-6 py-16">
          <h2 className="m-0 text-[24px] font-extrabold leading-7 text-[var(--text-primary)]">
            Staff access required
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            {currentUser
              ? 'This control panel is restricted to instance superadmins and moderators.'
              : 'Sign in with a superadmin or moderator account to access instance administration.'}
          </p>
          <div className="mt-6 flex items-center gap-3">
            {!currentUser && (
              <button
                type="button"
                onClick={() => openAuthModal('login')}
                className="inline-flex h-[42px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
              >
                Sign in
              </button>
            )}
            <Link
              to="/home"
              className="inline-flex h-[42px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-6 text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
            >
              Back to Home
            </Link>
          </div>
        </div>
      </div>
    );
  }

  const activeTab: AdminTab = isSuperadmin ? tab : 'moderation';
  const openReportsCount = overview?.open_reports_count ?? 0;

  const needsSettings =
    isSuperadmin &&
    (activeTab === 'identity' ||
      activeTab === 'network' ||
      activeTab === 'content' ||
      activeTab === 'registration' ||
      activeTab === 'timeline' ||
      activeTab === 'security' ||
      activeTab === 'geoip' ||
      activeTab === 'smtp-audit');

  return (
    <div className="flex flex-1 flex-col pb-12">
      {/* Sticky Header */}
      <div className="tw-sticky-header flex items-center gap-4 px-4">
        <button
          type="button"
          onClick={handleBack}
          aria-label="Back"
          className="flex h-[34px] w-[34px] shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
        >
          <ArrowLeftIcon size={20} />
        </button>
        <div className="min-w-0 flex-1">
          <h1 className="m-0 truncate text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            {isSuperadmin ? 'Instance Administration' : 'Moderation Queue'}
          </h1>
          <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
            {config.name} · {isSuperadmin ? 'Superadmin Control Panel' : 'Moderator Console'}
          </div>
        </div>
      </div>

      {/* Horizontal Scrollable 11-Section Tab Bar */}
      <nav
        aria-label="Administration sections"
        className="border-b border-[var(--border-primary)] bg-[var(--bg-primary)]"
      >
        <div
          role="tablist"
          className="flex overflow-x-auto px-2 [scrollbar-width:thin]"
        >
          {visibleTabs.map((item) => {
            const active = activeTab === item.id;
            const showReportBadge = item.id === 'moderation' && openReportsCount > 0;
            return (
              <button
                key={item.id}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => selectTab(item.id)}
                className={`relative flex h-[48px] shrink-0 items-center justify-center gap-1.5 whitespace-nowrap border-0 bg-transparent px-3.5 text-[14px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
                  active
                    ? 'font-bold text-[var(--text-primary)]'
                    : 'font-medium text-[var(--text-secondary)]'
                }`}
              >
                {item.id === 'geoip' && <GlobeTabIcon size={15} />}
                <span>{item.label}</span>
                {showReportBadge && (
                  <span className="tw-nums rounded-full bg-[var(--danger)] px-1.5 py-0.5 text-[10px] font-extrabold leading-none text-white">
                    {openReportsCount}
                  </span>
                )}
                {active && (
                  <span
                    aria-hidden="true"
                    className="absolute bottom-0 left-3 right-3 h-[3px] rounded-full bg-[var(--accent)]"
                  />
                )}
              </button>
            );
          })}
        </div>
      </nav>

      {/* Active Section Content */}
      {needsSettings && !settings ? (
        <div className="px-4 py-8">
          {settingsError ? (
            <AdminErrorBanner message={settingsError} onRetry={() => void loadSettings()} />
          ) : loadingSettings ? (
            <div className="flex flex-col items-center justify-center gap-3 py-12">
              <div className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]" />
              <span className="text-[13px] text-[var(--text-secondary)]">
                Loading instance policies…
              </span>
            </div>
          ) : null}
        </div>
      ) : (
        <>
          {activeTab === 'overview' && isSuperadmin && (
            <OverviewSection
              overview={overview}
              loading={loadingOverview}
              error={overviewError}
              config={config}
              onRefresh={() => void loadOverview()}
              onOpenModeration={() => selectTab('moderation')}
            />
          )}

          {activeTab === 'identity' && isSuperadmin && settings && (
            <IdentitySection settings={settings} onSaved={handleSettingsSaved} />
          )}

          {activeTab === 'network' && isSuperadmin && settings && (
            <NetworkSection settings={settings} config={config} onSaved={handleSettingsSaved} />
          )}

          {activeTab === 'content' && isSuperadmin && settings && (
            <ContentMediaSection settings={settings} onSaved={handleSettingsSaved} />
          )}

          {activeTab === 'registration' && isSuperadmin && settings && (
            <RegistrationInvitesSection
              settings={settings}
              config={config}
              onSaved={handleSettingsSaved}
            />
          )}

          {activeTab === 'timeline' && isSuperadmin && settings && (
            <TimelineSection settings={settings} onSaved={handleSettingsSaved} />
          )}

          {activeTab === 'security' && isSuperadmin && settings && (
            <SecurityRateLimitsSection settings={settings} onSaved={handleSettingsSaved} />
          )}

          {activeTab === 'geoip' && isSuperadmin && settings && (
            <GeoIPFeaturesSection
              settings={settings}
              config={config}
              onSaved={handleSettingsSaved}
            />
          )}

          {activeTab === 'moderation' && (
            <ModerationQueueSection
              onReportResolved={isSuperadmin ? () => void loadOverview() : undefined}
            />
          )}

          {activeTab === 'accounts' && isSuperadmin && (
            <AccountsSection onAccountMutated={() => void loadOverview()} />
          )}

          {activeTab === 'smtp-audit' && isSuperadmin && settings && (
            <SmtpAuditSection settings={settings} onSaved={handleSettingsSaved} />
          )}
        </>
      )}
    </div>
  );
}
