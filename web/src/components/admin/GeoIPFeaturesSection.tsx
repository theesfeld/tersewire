import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ChangeEvent,
  type FormEvent,
  type KeyboardEvent,
} from 'react';
import { api, isAPIError, type GeoIPStatusResponse } from '../../api/client';
import { useAppStore } from '../../store/useAppStore';
import type {
  GeoBlockMode,
  GeoBlockScope,
  GeoIPTestResponse,
  InstanceSettings,
  ServerConfig,
} from '../../types/api';
import { CloseIcon, SearchIcon } from '../Icons';
import {
  AdminErrorBanner,
  AdminNumberField,
  AdminSectionHeading,
  AdminToggleRow,
} from './AdminPrimitives';
import { formatBytes } from './adminUtils';

export interface GeoIPFeaturesSectionProps {
  settings: InstanceSettings;
  config: ServerConfig;
  onSaved: (res: { settings: InstanceSettings; config: ServerConfig }) => void;
}

function normalizeCountryList(codes?: string[] | null): string[] {
  if (!codes || codes.length === 0) return [];
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of codes) {
    const code = raw.trim().toUpperCase();
    if (code.length === 2 && !seen.has(code)) {
      seen.add(code);
      out.push(code);
    }
  }
  return out.sort();
}

function formatEpochDate(epoch?: number): string {
  if (!epoch || !Number.isFinite(epoch) || epoch <= 0) return 'Unknown';
  const d = new Date(epoch * 1000);
  if (Number.isNaN(d.getTime())) return 'Unknown';
  return d.toLocaleDateString(undefined, {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
  });
}

function formatLookupSource(source: string): string {
  switch (source) {
    case 'mmdb':
      return 'Offline MMDB';
    case 'private':
      return 'Private / Loopback IP';
    case 'header':
      return 'Trusted Proxy Header';
    case 'none':
      return 'No Match';
    default:
      return source || 'Unknown';
  }
}

function UploadIcon({ size = 16 }: { size?: number }) {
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
        d="M12 16V4m0 0-4.5 4.5M12 4l4.5 4.5M4 16v2a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-2"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function GlobeBadgeIcon({ size = 18 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      <circle cx="12" cy="12" r="9" stroke="currentColor" strokeWidth={1.85} />
      <path
        d="M3.5 9h17M3.5 15h17M12 3a13.5 13.5 0 0 1 0 18M12 3a13.5 13.5 0 0 0 0 18"
        stroke="currentColor"
        strokeWidth={1.65}
      />
    </svg>
  );
}

export function GeoIPFeaturesSection({
  settings,
  config,
  onSaved,
}: GeoIPFeaturesSectionProps) {
  const addToast = useAppStore((s) => s.addToast);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  // Offline GeoIP status & ISO-3166 country catalog
  const [geoStatus, setGeoStatus] = useState<GeoIPStatusResponse | null>(null);
  const [loadingGeoStatus, setLoadingGeoStatus] = useState(true);
  const [geoStatusError, setGeoStatusError] = useState<string | null>(null);

  // MMDB upload state
  const [uploadingMMDB, setUploadingMMDB] = useState(false);
  const [uploadError, setUploadError] = useState<string | null>(null);

  // Panel A — GeoIP policies draft (all default OFF)
  const [geoBlockEnabled, setGeoBlockEnabled] = useState(
    Boolean(settings.policies.geo_block_enabled),
  );
  const [geoBlockMode, setGeoBlockMode] = useState<GeoBlockMode>(
    settings.policies.geo_block_mode === 'allowlist' ? 'allowlist' : 'blocklist',
  );
  const [geoBlockScope, setGeoBlockScope] = useState<GeoBlockScope>(
    settings.policies.geo_block_scope === 'register' ||
      settings.policies.geo_block_scope === 'write'
      ? settings.policies.geo_block_scope
      : 'all',
  );
  const [geoBlockCountries, setGeoBlockCountries] = useState<string[]>(() =>
    normalizeCountryList(settings.policies.geo_block_countries),
  );
  const [geoBlockTrustHeader, setGeoBlockTrustHeader] = useState(
    Boolean(settings.policies.geo_block_trust_header),
  );
  const [showAccountCountryTag, setShowAccountCountryTag] = useState(
    Boolean(settings.policies.show_account_country_tag),
  );
  const [countrySearch, setCountrySearch] = useState('');

  // Panel B — v2 Platform Feature Toggles draft
  const [enablePostEditing, setEnablePostEditing] = useState(
    settings.policies.enable_post_editing ?? true,
  );
  const [postEditWindowMin, setPostEditWindowMin] = useState(
    String(settings.policies.post_edit_window_min || 15),
  );
  const [enablePolls, setEnablePolls] = useState(settings.policies.enable_polls ?? true);
  const [enable2FA, setEnable2FA] = useState(settings.policies.enable_2fa ?? true);
  const [requireStaff2FA, setRequireStaff2FA] = useState(
    Boolean(settings.policies.require_staff_2fa),
  );
  const [enableProtectedAccounts, setEnableProtectedAccounts] = useState(
    settings.policies.enable_protected_accounts ?? true,
  );
  const [enableRSS, setEnableRSS] = useState(settings.policies.enable_rss ?? true);
  const [enableDMs, setEnableDMs] = useState(settings.policies.enable_dms ?? true);

  // Save state
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);

  // Live IP Test Lookup widget state
  const [testIP, setTestIP] = useState('');
  const [testingIP, setTestingIP] = useState(false);
  const [testIPError, setTestIPError] = useState<string | null>(null);
  const [testResult, setTestResult] = useState<GeoIPTestResponse | null>(null);

  const syncFromSettings = useCallback((nextSettings: InstanceSettings) => {
    const p = nextSettings.policies;
    setGeoBlockEnabled(Boolean(p.geo_block_enabled));
    setGeoBlockMode(p.geo_block_mode === 'allowlist' ? 'allowlist' : 'blocklist');
    setGeoBlockScope(
      p.geo_block_scope === 'register' || p.geo_block_scope === 'write'
        ? p.geo_block_scope
        : 'all',
    );
    setGeoBlockCountries(normalizeCountryList(p.geo_block_countries));
    setGeoBlockTrustHeader(Boolean(p.geo_block_trust_header));
    setShowAccountCountryTag(Boolean(p.show_account_country_tag));
    setEnablePostEditing(p.enable_post_editing ?? true);
    setPostEditWindowMin(String(p.post_edit_window_min || 15));
    setEnablePolls(p.enable_polls ?? true);
    setEnable2FA(p.enable_2fa ?? true);
    setRequireStaff2FA(Boolean(p.require_staff_2fa));
    setEnableProtectedAccounts(p.enable_protected_accounts ?? true);
    setEnableRSS(p.enable_rss ?? true);
    setEnableDMs(p.enable_dms ?? true);
    setSaveError(null);
  }, []);

  useEffect(() => {
    syncFromSettings(settings);
  }, [settings, syncFromSettings]);

  const geoStatusAbortRef = useRef<AbortController | null>(null);
  const geoStatusReqIdRef = useRef(0);

  const loadGeoStatus = useCallback(async () => {
    geoStatusAbortRef.current?.abort();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) {
      geoStatusAbortRef.current = null;
      geoStatusReqIdRef.current += 1;
      setLoadingGeoStatus(false);
      return;
    }
    const controller = new AbortController();
    geoStatusAbortRef.current = controller;
    const reqId = ++geoStatusReqIdRef.current;

    setLoadingGeoStatus(true);
    setGeoStatusError(null);
    try {
      const res = await api.getGeoIPStatus(controller.signal);
      if (
        controller.signal.aborted ||
        reqId !== geoStatusReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setGeoStatus(res);
    } catch (err) {
      if (
        controller.signal.aborted ||
        reqId !== geoStatusReqIdRef.current ||
        (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
      ) {
        return;
      }
      setGeoStatusError(
        isAPIError(err) ? err.message : 'Could not load offline GeoIP status.',
      );
    } finally {
      if (geoStatusAbortRef.current === controller) {
        geoStatusAbortRef.current = null;
      }
      if (
        !controller.signal.aborted &&
        reqId === geoStatusReqIdRef.current &&
        (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
      ) {
        setLoadingGeoStatus(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadGeoStatus();
    return () => {
      geoStatusAbortRef.current?.abort();
      geoStatusAbortRef.current = null;
      geoStatusReqIdRef.current += 1;
    };
  }, [loadGeoStatus]);

  const countriesCatalog = useMemo(() => geoStatus?.countries ?? [], [geoStatus]);

  const countryNameMap = useMemo(() => {
    const map = new Map<string, string>();
    for (const c of countriesCatalog) {
      map.set(c.code.toUpperCase(), c.name);
    }
    return map;
  }, [countriesCatalog]);

  const selectedSet = useMemo(() => new Set(geoBlockCountries), [geoBlockCountries]);

  const filteredCountries = useMemo(() => {
    const q = countrySearch.trim().toLowerCase();
    if (!q) return countriesCatalog;
    return countriesCatalog.filter(
      (c) => c.code.toLowerCase().includes(q) || c.name.toLowerCase().includes(q),
    );
  }, [countriesCatalog, countrySearch]);

  const isDirty = useMemo(() => {
    const p = settings.policies;
    const savedMode: GeoBlockMode =
      p.geo_block_mode === 'allowlist' ? 'allowlist' : 'blocklist';
    const savedScope: GeoBlockScope =
      p.geo_block_scope === 'register' || p.geo_block_scope === 'write'
        ? p.geo_block_scope
        : 'all';
    const savedCountries = normalizeCountryList(p.geo_block_countries);

    if (geoBlockEnabled !== Boolean(p.geo_block_enabled)) return true;
    if (geoBlockMode !== savedMode) return true;
    if (geoBlockScope !== savedScope) return true;
    if (geoBlockTrustHeader !== Boolean(p.geo_block_trust_header)) return true;
    if (showAccountCountryTag !== Boolean(p.show_account_country_tag)) return true;
    if (enablePostEditing !== (p.enable_post_editing ?? true)) return true;
    if (postEditWindowMin !== String(p.post_edit_window_min || 15)) return true;
    if (enablePolls !== (p.enable_polls ?? true)) return true;
    if (enable2FA !== (p.enable_2fa ?? true)) return true;
    if (requireStaff2FA !== Boolean(p.require_staff_2fa)) return true;
    if (enableProtectedAccounts !== (p.enable_protected_accounts ?? true)) return true;
    if (enableRSS !== (p.enable_rss ?? true)) return true;
    if (enableDMs !== (p.enable_dms ?? true)) return true;

    if (geoBlockCountries.length !== savedCountries.length) return true;
    for (let i = 0; i < geoBlockCountries.length; i += 1) {
      if (geoBlockCountries[i] !== savedCountries[i]) return true;
    }
    return false;
  }, [
    settings,
    geoBlockEnabled,
    geoBlockMode,
    geoBlockScope,
    geoBlockCountries,
    geoBlockTrustHeader,
    showAccountCountryTag,
    enablePostEditing,
    postEditWindowMin,
    enablePolls,
    enable2FA,
    requireStaff2FA,
    enableProtectedAccounts,
    enableRSS,
    enableDMs,
  ]);

  function toggleCountry(rawCode: string) {
    const code = rawCode.trim().toUpperCase();
    setGeoBlockCountries((prev) => {
      if (prev.includes(code)) {
        return prev.filter((c) => c !== code);
      }
      return [...prev, code].sort();
    });
  }

  async function handleMMDBFileChange(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0];
    // Reset input value so selecting the same filename again still fires onChange
    event.target.value = '';
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!file || uploadingMMDB || !expectedUserId) return;

    setUploadingMMDB(true);
    setUploadError(null);
    try {
      const updated = await api.uploadGeoIPMMDB(file);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      geoStatusAbortRef.current?.abort();
      geoStatusAbortRef.current = null;
      geoStatusReqIdRef.current += 1;
      setGeoStatus(updated);
      setGeoStatusError(null);
      setLoadingGeoStatus(false);
      addToast('Offline GeoIP MMDB database uploaded and loaded');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : 'Could not upload GeoIP MMDB database.';
      setUploadError(msg);
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setUploadingMMDB(false);
      }
    }
  }

  async function handleTestIP() {
    const trimmed = testIP.trim();
    if (!trimmed) {
      setTestIPError('Enter an IPv4 or IPv6 address to test.');
      return;
    }
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (testingIP || !expectedUserId) return;

    setTestingIP(true);
    setTestIPError(null);
    setTestResult(null);
    try {
      const res = await api.testGeoIPIP(trimmed);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setTestResult(res);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setTestIPError(isAPIError(err) ? err.message : 'Could not test IP address.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setTestingIP(false);
      }
    }
  }

  function handleTestIPKeyDown(event: KeyboardEvent<HTMLInputElement>) {
    if (event.key === 'Enter') {
      event.preventDefault();
      void handleTestIP();
    }
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (saving || !expectedUserId) return;

    const editWin = Number.parseInt(postEditWindowMin, 10);
    if (Number.isNaN(editWin) || editWin < 1 || editWin > 60) {
      setSaveError('Post edit window must be between 1 and 60 minutes.');
      return;
    }

    setSaving(true);
    setSaveError(null);
    try {
      const res = await api.updateAdminSettings({
        policies: {
          geo_block_enabled: geoBlockEnabled,
          geo_block_mode: geoBlockMode,
          geo_block_scope: geoBlockScope,
          geo_block_countries: geoBlockCountries,
          geo_block_trust_header: geoBlockTrustHeader,
          show_account_country_tag: showAccountCountryTag,
          enable_post_editing: enablePostEditing,
          post_edit_window_min: editWin,
          enable_polls: enablePolls,
          enable_2fa: enable2FA,
          require_staff_2fa: requireStaff2FA,
          enable_protected_accounts: enableProtectedAccounts,
          enable_rss: enableRSS,
          enable_dms: enableDMs,
        },
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      onSaved(res);
      addToast('GeoIP & feature policies saved');
      void loadGeoStatus();
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setSaveError(isAPIError(err) ? err.message : 'Could not save GeoIP & feature settings.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSaving(false);
      }
    }
  }

  const trustProxyActive = Boolean(settings.trust_proxy || config.trust_proxy);

  return (
    <form onSubmit={handleSubmit} noValidate className="flex flex-col gap-7 px-4 py-5">
      {saveError && <AdminErrorBanner message={saveError} />}

      {/* ====================================================================
       * Panel A — Offline GeoIP Country Blocking & Origin Tags (Default OFF)
       * ==================================================================== */}
      <section aria-labelledby="tw-admin-geoip-heading" className="flex flex-col gap-4">
        <AdminSectionHeading
          title="Offline GeoIP Country Blocking & Origin Tags"
          description="100% offline IP-to-country lookups using a local .mmdb database — zero external APIs. Country blocking, proxy header trust, and profile country-of-origin tags all default to OFF (superadmin opt-in)."
        />

        {/* Offline .mmdb Database Status Card */}
        <div className="rounded-[14px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="flex min-w-0 items-start gap-2.5">
              <span className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-[var(--bg-tertiary)] text-[var(--text-primary)]">
                <GlobeBadgeIcon size={17} />
              </span>
              <div className="min-w-0">
                <div className="flex flex-wrap items-center gap-2">
                  <h3
                    id="tw-admin-geoip-heading"
                    className="m-0 text-[15px] font-bold leading-5 text-[var(--text-primary)]"
                  >
                    Offline MMDB Database
                  </h3>
                  {loadingGeoStatus ? (
                    <span className="rounded-full bg-[var(--bg-tertiary)] px-2 py-0.5 text-[11px] font-bold text-[var(--text-secondary)]">
                      Checking…
                    </span>
                  ) : geoStatus?.loaded ? (
                    <span className="rounded-full border border-[var(--repost)]/40 bg-[var(--repost-tint)] px-2.5 py-0.5 text-[11px] font-bold text-[var(--repost)]">
                      Loaded
                    </span>
                  ) : (
                    <span className="rounded-full border border-[var(--warning)]/40 bg-[var(--warning)]/15 px-2.5 py-0.5 text-[11px] font-bold text-[var(--warning)]">
                      No .mmdb database uploaded yet
                    </span>
                  )}
                </div>

                {geoStatus?.loaded ? (
                  <dl className="mt-2 grid grid-cols-2 gap-x-5 gap-y-1.5 text-[12px] sm:grid-cols-3">
                    <div>
                      <dt className="text-[var(--text-secondary)]">Database type</dt>
                      <dd className="m-0 font-semibold text-[var(--text-primary)]">
                        {geoStatus.db_type || 'MMDB'}
                      </dd>
                    </div>
                    <div>
                      <dt className="text-[var(--text-secondary)]">File size</dt>
                      <dd className="tw-nums m-0 font-semibold text-[var(--text-primary)]">
                        {formatBytes(geoStatus.size_bytes ?? 0)}
                      </dd>
                    </div>
                    <div>
                      <dt className="text-[var(--text-secondary)]">Build date</dt>
                      <dd className="tw-nums m-0 font-semibold text-[var(--text-primary)]">
                        {formatEpochDate(geoStatus.build_epoch)}
                      </dd>
                    </div>
                    {geoStatus.path && (
                      <div className="col-span-2 sm:col-span-3">
                        <dt className="text-[var(--text-secondary)]">Local path</dt>
                        <dd className="m-0 truncate font-mono text-[11px] text-[var(--text-primary)]">
                          {geoStatus.path}
                        </dd>
                      </div>
                    )}
                  </dl>
                ) : (
                  <p className="mb-0 mt-1.5 text-[13px] leading-5 text-[var(--text-secondary)]">
                    Upload a local MaxMind GeoLite2-Country or DB-IP Country Lite{' '}
                    <code className="rounded bg-[var(--bg-tertiary)] px-1 py-0.5 font-mono text-[12px]">
                      .mmdb
                    </code>{' '}
                    file (max 64 MiB). All lookups execute 100% offline inside Tersewire with zero
                    external network requests.
                  </p>
                )}
              </div>
            </div>

            <div className="shrink-0">
              <input
                ref={fileInputRef}
                type="file"
                accept=".mmdb"
                onChange={(e) => void handleMMDBFileChange(e)}
                className="hidden"
                aria-label="Upload offline GeoIP MMDB file"
              />
              <button
                type="button"
                disabled={uploadingMMDB}
                onClick={() => fileInputRef.current?.click()}
                className="inline-flex h-[36px] items-center gap-2 rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:border-[var(--accent)] hover:bg-[var(--accent-tint)] hover:text-[var(--accent)] disabled:opacity-60"
              >
                <UploadIcon size={15} />
                <span>
                  {uploadingMMDB
                    ? 'Uploading…'
                    : geoStatus?.loaded
                      ? 'Replace .mmdb File'
                      : 'Upload .mmdb File'}
                </span>
              </button>
            </div>
          </div>

          {geoStatusError && (
            <div className="mt-3">
              <AdminErrorBanner
                message={geoStatusError}
                onRetry={() => void loadGeoStatus()}
              />
            </div>
          )}
          {uploadError && (
            <div className="mt-3">
              <AdminErrorBanner message={uploadError} />
            </div>
          )}
        </div>

        {/* GeoIP Country Blocking Toggle (Default OFF) */}
        <AdminToggleRow
          id="tw-geo-block-enabled"
          title="Enable GeoIP Country Blocking (Default: OFF)"
          description="Block or restrict traffic by visitor country using offline IP lookup. Loopback and private LAN IPs, health checks, setup routes, and authenticated superadmin requests are never blocked."
          checked={geoBlockEnabled}
          onChange={setGeoBlockEnabled}
        />

        {/* Mode & Scope Selectors */}
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
            <label
              htmlFor="tw-geo-block-mode"
              className="block text-[12px] font-medium leading-4 text-[var(--text-secondary)]"
            >
              Country filter mode
            </label>
            <select
              id="tw-geo-block-mode"
              value={geoBlockMode}
              onChange={(e) =>
                setGeoBlockMode(e.target.value === 'allowlist' ? 'allowlist' : 'blocklist')
              }
              className="mt-0.5 w-full border-0 bg-[var(--bg-primary)] text-[14px] font-semibold leading-6 text-[var(--text-primary)] outline-none"
            >
              <option value="blocklist">Blocklist (block selected countries)</option>
              <option value="allowlist">Allowlist (allow ONLY selected countries)</option>
            </select>
          </div>

          <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
            <label
              htmlFor="tw-geo-block-scope"
              className="block text-[12px] font-medium leading-4 text-[var(--text-secondary)]"
            >
              Enforcement scope
            </label>
            <select
              id="tw-geo-block-scope"
              value={geoBlockScope}
              onChange={(e) => {
                const v = e.target.value;
                setGeoBlockScope(v === 'register' || v === 'write' ? v : 'all');
              }}
              className="mt-0.5 w-full border-0 bg-[var(--bg-primary)] text-[14px] font-semibold leading-6 text-[var(--text-primary)] outline-none"
            >
              <option value="all">All traffic (except superadmin, setup &amp; health)</option>
              <option value="register">New registrations only</option>
              <option value="write">Writes &amp; interactions only</option>
            </select>
          </div>
        </div>

        {/* Searchable ISO-3166 Country Multi-Picker */}
        <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-3.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <div className="text-[14px] font-bold leading-5 text-[var(--text-primary)]">
                {geoBlockMode === 'allowlist' ? 'Allowed countries' : 'Blocked countries'}{' '}
                <span className="tw-nums font-normal text-[var(--text-secondary)]">
                  ({geoBlockCountries.length} selected)
                </span>
              </div>
              <div className="text-[12px] leading-4 text-[var(--text-secondary)]">
                Select ISO-3166-1 alpha-2 country codes for your{' '}
                {geoBlockMode === 'allowlist' ? 'allowlist' : 'blocklist'}.
              </div>
            </div>
            {geoBlockCountries.length > 0 && (
              <button
                type="button"
                onClick={() => setGeoBlockCountries([])}
                className="rounded-full border border-[var(--border-subtle)] bg-transparent px-3 py-1 text-[12px] font-bold text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
              >
                Clear all
              </button>
            )}
          </div>

          {/* Selected Country Chips */}
          {geoBlockCountries.length > 0 && (
            <div className="mt-3 flex flex-wrap gap-1.5">
              {geoBlockCountries.map((code) => {
                const name = countryNameMap.get(code);
                return (
                  <span
                    key={code}
                    className="inline-flex items-center gap-1.5 rounded-full border border-[var(--accent)]/40 bg-[var(--accent-tint)] pl-2.5 pr-1.5 py-0.5 text-[12px] font-semibold text-[var(--text-primary)]"
                  >
                    <span className="font-mono font-bold text-[var(--accent)]">{code}</span>
                    {name && <span className="max-w-[160px] truncate">{name}</span>}
                    <button
                      type="button"
                      onClick={() => toggleCountry(code)}
                      aria-label={`Remove ${name ? `${name} (${code})` : code}`}
                      className="flex h-4 w-4 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                    >
                      <CloseIcon size={12} />
                    </button>
                  </span>
                );
              })}
            </div>
          )}

          {/* Country Search Input */}
          <div className="mt-3 flex items-center gap-2 rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-1.5 focus-within:border-[var(--accent)]">
            <SearchIcon size={15} className="shrink-0 text-[var(--text-secondary)]" />
            <input
              type="search"
              value={countrySearch}
              onChange={(e) => setCountrySearch(e.target.value)}
              placeholder="Search countries by name or 2-letter ISO code (e.g. US, Germany)…"
              aria-label="Filter countries"
              className="w-full border-0 bg-transparent text-[13px] leading-5 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/70"
            />
          </div>

          {/* Scrollable Country Checkbox List */}
          <div className="mt-2 max-h-[210px] overflow-y-auto rounded-[8px] border border-[var(--border-primary)] bg-[var(--bg-primary)]">
            {loadingGeoStatus && countriesCatalog.length === 0 ? (
              <div className="px-3 py-4 text-center text-[13px] text-[var(--text-secondary)]">
                Loading ISO-3166 country list…
              </div>
            ) : filteredCountries.length === 0 ? (
              <div className="px-3 py-4 text-center text-[13px] text-[var(--text-secondary)]">
                No matching countries found.
              </div>
            ) : (
              <div className="divide-y divide-[var(--border-primary)]">
                {filteredCountries.map((country) => {
                  const code = country.code.toUpperCase();
                  const checked = selectedSet.has(code);
                  return (
                    <label
                      key={code}
                      className={`flex cursor-pointer items-center justify-between gap-3 px-3 py-2 text-[13px] transition-colors hover:bg-[var(--bg-hover)] ${
                        checked ? 'bg-[var(--accent-tint)]/50' : ''
                      }`}
                    >
                      <div className="flex min-w-0 items-center gap-2.5">
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={() => toggleCountry(code)}
                          className="h-4 w-4 shrink-0 accent-[var(--accent)]"
                        />
                        <span className="w-7 shrink-0 font-mono text-[12px] font-bold text-[var(--text-secondary)]">
                          {code}
                        </span>
                        <span className="truncate text-[var(--text-primary)]">{country.name}</span>
                      </div>
                    </label>
                  );
                })}
              </div>
            )}
          </div>
        </div>

        {/* Default-OFF Proxy Header Trust & Account Country-of-Origin Tag Toggles */}
        <div className="flex flex-col gap-2.5">
          <AdminToggleRow
            id="tw-geo-trust-header"
            title="Trust Reverse-Proxy GeoIP Headers (Default: OFF)"
            description={`Also accept X-Geo-Country or GeoIP-Country-Code headers from a trusted reverse proxy when TRUST_PROXY=true (currently ${trustProxyActive ? 'enabled' : 'disabled'} in Network & TLS).`}
            checked={geoBlockTrustHeader}
            onChange={setGeoBlockTrustHeader}
          />
          <AdminToggleRow
            id="tw-geo-origin-tag"
            title="Show Account Country-of-Origin Tag (Default: OFF)"
            description="Show a subtle monochrome 2-letter ISO country code on user profiles, recorded once at signup. Plain operational metadata — never a verification badge."
            checked={showAccountCountryTag}
            onChange={setShowAccountCountryTag}
          />
        </div>

        {/* Live IP Test Lookup Widget */}
        <div className="rounded-[14px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h3 className="m-0 text-[14px] font-bold leading-5 text-[var(--text-primary)]">
                Live IP Test Lookup
              </h3>
              <p className="mb-0 mt-0.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                Test any IPv4 or IPv6 address against the loaded offline MMDB database and currently
                saved geo-blocking rules.
              </p>
            </div>
            {isDirty && (
              <span className="rounded-full bg-[var(--bg-tertiary)] px-2.5 py-0.5 text-[11px] font-semibold text-[var(--text-secondary)]">
                Save rules first to test edits
              </span>
            )}
          </div>

          <div className="mt-3 flex flex-wrap items-center gap-2">
            <input
              type="text"
              value={testIP}
              onChange={(e) => setTestIP(e.target.value)}
              onKeyDown={handleTestIPKeyDown}
              placeholder="e.g. 8.8.8.8 or 2001:4860:4860::8888"
              aria-label="IP address to test"
              className="min-w-[220px] flex-1 rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 py-2 font-mono text-[13px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)] placeholder:text-[var(--text-secondary)]/60"
            />
            <button
              type="button"
              disabled={testingIP}
              onClick={() => void handleTestIP()}
              className="inline-flex h-[38px] shrink-0 items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[13px] font-bold text-[var(--accent)] transition-colors hover:border-[var(--accent)] hover:bg-[var(--accent-tint)] disabled:opacity-50"
            >
              {testingIP ? 'Testing…' : 'Test IP'}
            </button>
          </div>

          {testIPError && (
            <div className="mt-3">
              <AdminErrorBanner message={testIPError} />
            </div>
          )}

          {testResult && (
            <div
              role="status"
              className={`mt-3 rounded-[10px] border px-3.5 py-3 text-[13px] leading-5 ${
                testResult.blocked
                  ? 'border-[var(--danger-border)] bg-[var(--danger-tint)]'
                  : 'border-[var(--repost)]/40 bg-[var(--repost-tint)]'
              }`}
            >
              <div className="flex flex-wrap items-center gap-2">
                <span
                  className={`rounded-full px-2.5 py-0.5 text-[11px] font-extrabold uppercase tracking-wide ${
                    testResult.blocked
                      ? 'bg-[var(--danger)] text-white'
                      : 'bg-[var(--repost)] text-black'
                  }`}
                >
                  {testResult.blocked ? 'BLOCK' : 'ALLOW'}
                </span>
                <span className="font-mono text-[13px] font-bold text-[var(--text-primary)]">
                  {testResult.ip}
                </span>
                <span className="text-[var(--text-secondary)]">→</span>
                <span className="font-semibold text-[var(--text-primary)]">
                  {testResult.country_code
                    ? `${testResult.country_code}${testResult.country_name ? ` · ${testResult.country_name}` : ''}`
                    : testResult.source === 'private'
                      ? 'Private / Loopback'
                      : 'Unmapped'}
                </span>
                <span className="ml-auto rounded bg-[var(--bg-primary)]/70 px-2 py-0.5 text-[11px] font-medium text-[var(--text-secondary)]">
                  {formatLookupSource(testResult.source)}
                </span>
              </div>
              {testResult.reason && (
                <div className="mt-1.5 text-[12px] text-[var(--text-primary)]">
                  {testResult.reason}
                </div>
              )}
            </div>
          )}
        </div>
      </section>

      {/* ====================================================================
       * Panel B — Platform Feature Toggles (v2 Power Features)
       * ==================================================================== */}
      <section
        aria-labelledby="tw-admin-features-heading"
        className="flex flex-col gap-4 border-t border-[var(--border-primary)] pt-6"
      >
        <div id="tw-admin-features-heading">
          <AdminSectionHeading
            title="Platform Feature Toggles"
            description="Control v2 capabilities instance-wide. Reverse-chronological order, zero algorithms, and zero monetization remain strictly enforced."
          />
        </div>

        <div className="flex flex-col gap-2.5">
          <AdminToggleRow
            id="tw-feat-post-editing"
            title="Allow Post Editing"
            description="Let authors edit their posts within the edit window below. Every edit records a public revision audit trail."
            checked={enablePostEditing}
            onChange={setEnablePostEditing}
          />

          <div className="sm:max-w-[280px]">
            <AdminNumberField
              id="tw-feat-edit-window"
              label="Post edit window (minutes)"
              value={postEditWindowMin}
              onChange={setPostEditWindowMin}
              min={1}
              max={60}
              hint="1–60 minutes after publishing"
            />
          </div>

          <AdminToggleRow
            id="tw-feat-polls"
            title="Native Polls"
            description="Allow interactive 2-to-4-option polls attached to posts (duration 1 hour to 7 days)."
            checked={enablePolls}
            onChange={setEnablePolls}
          />

          <AdminToggleRow
            id="tw-feat-2fa"
            title="Two-Factor Authentication (Offline TOTP)"
            description="Allow users to enroll local RFC 6238 authenticator apps with server-generated offline QR codes and one-time recovery codes."
            checked={enable2FA}
            onChange={setEnable2FA}
          />

          <AdminToggleRow
            id="tw-feat-require-staff-2fa"
            title="Require 2FA for Admins & Moderators (Default: OFF)"
            description="Prevent superadmin and moderator accounts from disabling 2FA once enabled."
            checked={requireStaff2FA}
            onChange={setRequireStaff2FA}
            disabled={!enable2FA}
          />

          <AdminToggleRow
            id="tw-feat-protected"
            title="Protected / Locked Accounts & Follow Requests"
            description="Allow users to protect their posts so only approved followers can view them, with an incoming follow-request inbox."
            checked={enableProtectedAccounts}
            onChange={setEnableProtectedAccounts}
          />

          <AdminToggleRow
            id="tw-feat-rss"
            title="Native RSS 2.0 Feeds"
            description="Serve native RSS 2.0 XML feeds for public profiles, hashtags, and public chronological lists."
            checked={enableRSS}
            onChange={setEnableRSS}
          />

          <AdminToggleRow
            id="tw-feat-dms"
            title="1:1 Direct Messages"
            description="Enable private 1:1 direct message threads governed by each user's DM privacy policy."
            checked={enableDMs}
            onChange={setEnableDMs}
          />
        </div>
      </section>

      {/* Dirty-State Save / Reset Bar */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-t border-[var(--border-primary)] pt-4">
        <span className="text-[12px] leading-4 text-[var(--text-secondary)]">
          {isDirty
            ? 'You have unsaved GeoIP or feature policy changes.'
            : 'All GeoIP and feature policies match the live server configuration.'}
        </span>

        <div className="flex items-center gap-2.5">
          <button
            type="button"
            disabled={!isDirty || saving}
            onClick={() => syncFromSettings(settings)}
            className="inline-flex h-[40px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[14px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:pointer-events-none disabled:opacity-45"
          >
            Reset
          </button>
          <button
            type="submit"
            disabled={!isDirty || saving}
            className="inline-flex h-[40px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:pointer-events-none disabled:opacity-50"
          >
            {saving ? 'Saving…' : 'Save GeoIP & features'}
          </button>
        </div>
      </div>
    </form>
  );
}
