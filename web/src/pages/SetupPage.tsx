import { useEffect, useState, type FormEvent } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { timelineStream } from '../api/stream';
import { BrandMark, BrandMascot } from '../components/BrandAssets';
import {
  AlertCircleIcon,
  EyeIcon,
  EyeOffIcon,
} from '../components/Icons';
import { getBasePath } from '../lib/basePath';
import { countGraphemes } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type {
  CacheTestResponse,
  DBTestResponse,
  RegistrationMode,
  SetupStatus,
} from '../types/api';

type WizardStep = 1 | 2 | 3 | 4 | 5;
type DeploymentMode = 'reverse_proxy' | 'standalone' | 'local';
type StorageChoice = 'embedded' | 'external';

const STEPS: ReadonlyArray<{ id: WizardStep; label: string }> = [
  { id: 1, label: 'Storage' },
  { id: 2, label: 'Superadmin' },
  { id: 3, label: 'Domain' },
  { id: 4, label: 'Starter' },
  { id: 5, label: 'Launch' },
];

const CHAR_PRESETS = [140, 256, 280, 512] as const;

const HANDLE_REGEX = /^[A-Za-z0-9_]{3,30}$/;
const EMAIL_REGEX = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
const RESERVED_HANDLES = new Set([
  'home',
  'explore',
  'notifications',
  'bookmarks',
  'settings',
  'search',
  'api',
  'graphql',
  'media',
  'login',
  'register',
  'logout',
  'admin',
  'setup',
  'rules',
  'compose',
  'i',
  'about',
  'help',
  'signup',
  'signin',
  'me',
  'status',
  'posts',
  'users',
  'timelines',
  'health',
  'config',
  'stream',
]);

const HARD_GUARANTEES = [
  'Strictly reverse-chronological feeds — zero algorithmic ranking or "For You" tabs',
  'Zero links allowed in profile bios — enforced at database, API, and UI layers',
  'Zero verification badges, checkmarks, paid tiers, ads, or AI widgets',
  'Zero user reach or engagement analytics — plain read-only view counters only',
  '100% self-hosted — zero external CDNs, font fetches, or third-party services',
] as const;

function stripPort(host: string): string {
  const trimmed = host.trim();
  if (!trimmed) return '';
  if (trimmed.startsWith('[')) {
    const end = trimmed.indexOf(']');
    return end > 0 ? trimmed.slice(0, end + 1) : trimmed;
  }
  const idx = trimmed.indexOf(':');
  return idx >= 0 ? trimmed.slice(0, idx) : trimmed;
}

function isLocalHostName(host: string): boolean {
  const clean = stripPort(host).toLowerCase();
  return (
    clean === '' ||
    clean === 'localhost' ||
    clean === '127.0.0.1' ||
    clean === '[::1]' ||
    clean === '::1' ||
    clean.endsWith('.local') ||
    clean.startsWith('192.168.') ||
    clean.startsWith('10.')
  );
}

function normalizeDBChoice(mode: string | undefined, localPgAvailable: boolean): StorageChoice {
  const lower = (mode ?? '').toLowerCase();
  if (lower.includes('external')) return 'external';
  if (lower.includes('embedded')) return 'embedded';
  return localPgAvailable ? 'embedded' : 'external';
}

function normalizeCacheChoice(mode: string | undefined): StorageChoice {
  const lower = (mode ?? '').toLowerCase();
  if (lower.includes('external')) return 'external';
  return 'embedded';
}

function formatDBSummary(choice: StorageChoice, activeMode?: string, bootstrapMode?: boolean): string {
  if (!bootstrapMode && activeMode) {
    if (activeMode === 'embedded_postgres') return 'Self-Managed Private PostgreSQL';
    if (activeMode === 'external_postgres') return 'External PostgreSQL';
  }
  return choice === 'embedded' ? 'Self-Managed Private PostgreSQL' : 'External PostgreSQL';
}

function formatCacheSummary(choice: StorageChoice, activeMode?: string, bootstrapMode?: boolean): string {
  if (!bootstrapMode && activeMode) {
    if (activeMode === 'embedded_redis') return 'Built-in In-Process Cache';
    if (activeMode === 'external_redis') return 'External Redis 7';
  }
  return choice === 'embedded' ? 'Built-in In-Process Cache' : 'External Redis 7';
}

function registrationLabel(mode: RegistrationMode): string {
  switch (mode) {
    case 'open':
      return 'Open registration';
    case 'invite_only':
      return 'Invite-only';
    case 'closed':
      return 'Closed';
  }
}

function deploymentLabel(mode: DeploymentMode): string {
  switch (mode) {
    case 'reverse_proxy':
      return 'Behind Reverse Proxy (nginx / Caddy)';
    case 'standalone':
      return 'Direct Standalone';
    case 'local':
      return 'Local / LAN';
  }
}

/**
 * Guided 5-Step First-Run Superadmin Setup Wizard (`/setup`).
 * Supports both zero-DB Pre-Boot Bootstrap Mode (interactive DB & Cache picker + live probes)
 * and Pre-Setup Connected Mode. Automatically redirects to `/home` if setup is already completed.
 */
export function SetupPage() {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();

  const setCurrentUser = useAppStore((s) => s.setCurrentUser);
  const setConfig = useAppStore((s) => s.setConfig);
  const addToast = useAppStore((s) => s.addToast);
  const fetchActiveTags = useAppStore((s) => s.fetchActiveTags);

  const [loadingStatus, setLoadingStatus] = useState(true);
  const [statusError, setStatusError] = useState<string | null>(null);
  const [status, setStatus] = useState<SetupStatus | null>(null);
  const [step, setStep] = useState<WizardStep>(1);

  // Step 1: Setup Token, Database & Cache
  const [setupToken, setSetupToken] = useState(() => searchParams.get('token')?.trim() ?? '');
  const [dbMode, setDbMode] = useState<StorageChoice>('embedded');
  const [databaseUrl, setDatabaseUrl] = useState('');
  const [cacheMode, setCacheMode] = useState<StorageChoice>('embedded');
  const [redisUrl, setRedisUrl] = useState('');
  const [testingDb, setTestingDb] = useState(false);
  const [dbTestResult, setDbTestResult] = useState<DBTestResponse | null>(null);
  const [dbTestRequestError, setDbTestRequestError] = useState<string | null>(null);
  const [testingCache, setTestingCache] = useState(false);
  const [cacheTestResult, setCacheTestResult] = useState<CacheTestResponse | null>(null);
  const [cacheTestRequestError, setCacheTestRequestError] = useState<string | null>(null);
  const [step1Attempted, setStep1Attempted] = useState(false);

  // Step 2: Superadmin Account
  const [displayName, setDisplayName] = useState('');
  const [handle, setHandle] = useState('');
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [step2Attempted, setStep2Attempted] = useState(false);

  // Step 3: Domain, Welcome Screen & Rules
  const [instanceName, setInstanceName] = useState('Tersewire');
  const [welcomeHeadline, setWelcomeHeadline] = useState('Happening now.');
  const [publicDomain, setPublicDomain] = useState('');
  const [publicUrl, setPublicUrl] = useState('');
  const [deploymentMode, setDeploymentMode] = useState<DeploymentMode>('local');
  const [trustProxy, setTrustProxy] = useState(false);
  const [autoTls, setAutoTls] = useState(false);
  const [maxPostChars, setMaxPostChars] = useState(256);
  const [charInput, setCharInput] = useState('256');
  const [registrationMode, setRegistrationMode] = useState<RegistrationMode>('open');
  const [allowGuestBrowsing, setAllowGuestBrowsing] = useState(true);
  const [step3Attempted, setStep3Attempted] = useState(false);

  // Step 4: Starter Content
  const [seedDemo, setSeedDemo] = useState(true);

  // Step 5: Submission state
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);

  // Keep token synced if query param is present
  useEffect(() => {
    const paramToken = searchParams.get('token')?.trim();
    if (paramToken) {
      setSetupToken(paramToken);
    }
  }, [searchParams]);

  // Fetch initial setup status on mount
  useEffect(() => {
    const controller = new AbortController();
    setLoadingStatus(true);
    setStatusError(null);

    api
      .getSetupStatus(controller.signal)
      .then((res) => {
        if (controller.signal.aborted) return;

        if (res.setup_completed) {
          navigate('/home', { replace: true });
          return;
        }

        setStatus(res);

        const localPg = Boolean(res.local_postgres_available);
        setDbMode(normalizeDBChoice(res.db_mode, localPg));
        setCacheMode(normalizeCacheChoice(res.cache_mode));

        const browserHost = typeof window !== 'undefined' ? window.location.host : '';
        const browserOrigin = typeof window !== 'undefined' ? window.location.origin : '';
        const detectedHost = res.detected_host || browserHost;
        const detectedDomain = res.public_domain || stripPort(detectedHost);
        const basePath = getBasePath();
        const fallbackOrigin = (res.detected_origin || browserOrigin).replace(/\/+$/, '');
        const fallbackPublicUrl =
          fallbackOrigin && basePath && !fallbackOrigin.endsWith(basePath)
            ? `${fallbackOrigin}${basePath}`
            : fallbackOrigin;
        const detectedOrigin = res.public_url || fallbackPublicUrl;

        setInstanceName(res.instance_name || 'Tersewire');
        setPublicDomain(detectedDomain);
        setPublicUrl(detectedOrigin);

        const initialMaxChars =
          res.max_post_chars >= 64 && res.max_post_chars <= 512 ? res.max_post_chars : 256;
        setMaxPostChars(initialMaxChars);
        setCharInput(String(initialMaxChars));

        if (
          res.registration_mode === 'open' ||
          res.registration_mode === 'invite_only' ||
          res.registration_mode === 'closed'
        ) {
          setRegistrationMode(res.registration_mode);
        }

        if (res.trust_proxy) {
          setDeploymentMode('reverse_proxy');
          setTrustProxy(true);
          setAutoTls(false);
        } else if (res.auto_tls || !isLocalHostName(detectedDomain)) {
          setDeploymentMode(isLocalHostName(detectedDomain) ? 'local' : 'standalone');
          setTrustProxy(false);
          setAutoTls(Boolean(res.auto_tls));
        } else {
          setDeploymentMode('local');
          setTrustProxy(false);
          setAutoTls(false);
        }
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        setStatusError(
          isAPIError(err) ? err.message : 'Unable to reach Tersewire setup endpoint.',
        );
      })
      .finally(() => {
        if (!controller.signal.aborted) {
          setLoadingStatus(false);
        }
      });

    return () => controller.abort();
  }, [navigate]);

  const isBootstrapMode = Boolean(status?.bootstrap_mode);
  const localPostgresAvailable = Boolean(status?.local_postgres_available);
  const tokenRequired = status ? status.setup_token_required : true;
  const trimmedToken = setupToken.trim();
  const trimmedDatabaseUrl = databaseUrl.trim();
  const trimmedRedisUrl = redisUrl.trim();

  // Step 1 validation (Setup Token, Database & Cache)
  const tokenError =
    step1Attempted && tokenRequired && trimmedToken.length === 0
      ? 'Setup token is required'
      : null;

  const dbChoiceError =
    step1Attempted && isBootstrapMode && dbMode === 'embedded' && !localPostgresAvailable
      ? 'Local PostgreSQL binaries are not available on this host. Select External PostgreSQL and provide a connection URL.'
      : null;

  const databaseUrlError =
    step1Attempted && isBootstrapMode && dbMode === 'external' && trimmedDatabaseUrl.length === 0
      ? 'PostgreSQL connection URL is required'
      : null;

  const redisUrlError =
    step1Attempted && isBootstrapMode && cacheMode === 'external' && trimmedRedisUrl.length === 0
      ? 'Redis URL is required when External Redis is selected'
      : null;

  const step1Valid =
    (!tokenRequired || trimmedToken.length > 0) &&
    (!isBootstrapMode ||
      ((dbMode === 'embedded' ? localPostgresAvailable : trimmedDatabaseUrl.length > 0) &&
        (cacheMode === 'embedded' || trimmedRedisUrl.length > 0)));

  // Step 2 validation (Superadmin Account)
  const trimmedDisplayName = displayName.trim();
  const displayNameLen = countGraphemes(trimmedDisplayName);
  const cleanHandle = handle.trim().replace(/^@+/, '');
  const cleanEmail = email.trim();

  const displayNameError =
    step2Attempted && (displayNameLen < 1 || displayNameLen > 50)
      ? displayNameLen < 1
        ? 'Display name is required'
        : 'Display name must be 50 characters or fewer'
      : null;

  let handleError: string | null = null;
  if (step2Attempted) {
    if (cleanHandle.length === 0) {
      handleError = 'Handle is required';
    } else if (!HANDLE_REGEX.test(cleanHandle)) {
      handleError = 'Use 3–30 letters, numbers, or underscores';
    } else if (RESERVED_HANDLES.has(cleanHandle.toLowerCase())) {
      handleError = 'This handle is reserved';
    }
  }

  const emailError =
    step2Attempted && !EMAIL_REGEX.test(cleanEmail) ? 'Enter a valid email address' : null;

  const passwordError =
    step2Attempted && password.length < 8 ? 'Password must be at least 8 characters' : null;

  const step2Valid =
    displayNameLen >= 1 &&
    displayNameLen <= 50 &&
    HANDLE_REGEX.test(cleanHandle) &&
    !RESERVED_HANDLES.has(cleanHandle.toLowerCase()) &&
    EMAIL_REGEX.test(cleanEmail) &&
    password.length >= 8;

  // Step 3 validation (Domain, Welcome Screen & Rules)
  const trimmedInstanceName = instanceName.trim();
  const instanceNameLen = countGraphemes(trimmedInstanceName);
  const trimmedWelcomeHeadline = welcomeHeadline.trim();
  const welcomeHeadlineLen = countGraphemes(trimmedWelcomeHeadline);
  const trimmedDomain = stripPort(publicDomain);
  const trimmedPublicUrl = publicUrl.trim();

  const instanceNameError =
    step3Attempted && (instanceNameLen < 1 || instanceNameLen > 60)
      ? instanceNameLen < 1
        ? 'Instance name is required'
        : 'Instance name must be 60 characters or fewer'
      : null;

  const welcomeHeadlineError =
    step3Attempted && (welcomeHeadlineLen < 1 || welcomeHeadlineLen > 120)
      ? welcomeHeadlineLen < 1
        ? 'Welcome headline is required'
        : 'Welcome headline must be 120 characters or fewer'
      : null;

  const charLimitError =
    step3Attempted && (Number.isNaN(maxPostChars) || maxPostChars < 64 || maxPostChars > 512)
      ? 'Character limit must be between 64 and 512'
      : null;

  let publicUrlError: string | null = null;
  if (step3Attempted && trimmedPublicUrl !== '') {
    try {
      const parsed = new URL(trimmedPublicUrl);
      if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
        publicUrlError = 'Public URL must start with http:// or https://';
      }
    } catch {
      publicUrlError = 'Enter a valid http:// or https:// URL';
    }
  }

  const step3Valid =
    instanceNameLen >= 1 &&
    instanceNameLen <= 60 &&
    welcomeHeadlineLen >= 1 &&
    welcomeHeadlineLen <= 120 &&
    !Number.isNaN(maxPostChars) &&
    maxPostChars >= 64 &&
    maxPostChars <= 512 &&
    (trimmedPublicUrl === '' ||
      (() => {
        try {
          const parsed = new URL(trimmedPublicUrl);
          return parsed.protocol === 'http:' || parsed.protocol === 'https:';
        } catch {
          return false;
        }
      })());

  async function handleTestDB() {
    if (testingDb) return;
    setDbTestResult(null);
    setDbTestRequestError(null);

    if (tokenRequired && !trimmedToken) {
      setStep1Attempted(true);
      setDbTestRequestError('Enter your one-time setup token above before testing connections.');
      return;
    }
    if (!trimmedDatabaseUrl) {
      setDbTestRequestError('Enter a PostgreSQL DSN first.');
      return;
    }

    setTestingDb(true);
    try {
      const res = await api.testSetupDB(trimmedDatabaseUrl, trimmedToken || undefined);
      setDbTestResult(res);
    } catch (err) {
      setDbTestRequestError(
        isAPIError(err) ? err.message : 'Unable to probe PostgreSQL connection.',
      );
    } finally {
      setTestingDb(false);
    }
  }

  async function handleTestCache() {
    if (testingCache) return;
    setCacheTestResult(null);
    setCacheTestRequestError(null);

    if (tokenRequired && !trimmedToken) {
      setStep1Attempted(true);
      setCacheTestRequestError('Enter your one-time setup token above before testing connections.');
      return;
    }
    if (!trimmedRedisUrl) {
      setCacheTestRequestError('Enter a Redis URL first.');
      return;
    }

    setTestingCache(true);
    try {
      const res = await api.testSetupCache(trimmedRedisUrl, trimmedToken || undefined);
      setCacheTestResult(res);
    } catch (err) {
      setCacheTestRequestError(
        isAPIError(err) ? err.message : 'Unable to probe Redis connection.',
      );
    } finally {
      setTestingCache(false);
    }
  }

  function handleSelectDeploymentMode(mode: DeploymentMode) {
    setDeploymentMode(mode);
    if (mode === 'reverse_proxy') {
      setTrustProxy(true);
      setAutoTls(false);
    } else if (mode === 'standalone') {
      setTrustProxy(false);
    } else {
      setTrustProxy(false);
      setAutoTls(false);
    }
  }

  function handleCharPreset(value: number) {
    setMaxPostChars(value);
    setCharInput(String(value));
  }

  function handleCharInputChange(raw: string) {
    setCharInput(raw);
    const parsed = Number.parseInt(raw, 10);
    if (!Number.isNaN(parsed)) {
      setMaxPostChars(parsed);
    } else {
      setMaxPostChars(Number.NaN);
    }
  }

  function handleNextStep(event?: FormEvent) {
    event?.preventDefault();
    setSubmitError(null);

    if (step === 1) {
      setStep1Attempted(true);
      if (!step1Valid) return;
      setStep(2);
      return;
    }

    if (step === 2) {
      setStep2Attempted(true);
      if (!step2Valid) return;
      setStep(3);
      return;
    }

    if (step === 3) {
      setStep3Attempted(true);
      if (!step3Valid) return;
      setStep(4);
      return;
    }

    if (step === 4) {
      setStep(5);
    }
  }

  async function handleCompleteSetup() {
    if (submitting) return;
    setStep1Attempted(true);
    setStep2Attempted(true);
    setStep3Attempted(true);

    if (!step1Valid) {
      setStep(1);
      return;
    }
    if (!step2Valid) {
      setStep(2);
      return;
    }
    if (!step3Valid) {
      setStep(3);
      return;
    }

    setSubmitting(true);
    setSubmitError(null);

    try {
      const res = await api.completeSetup({
        setup_token: trimmedToken,
        handle: cleanHandle,
        email: cleanEmail.toLowerCase(),
        password,
        display_name: trimmedDisplayName,
        instance_name: trimmedInstanceName,
        public_url: trimmedPublicUrl,
        public_domain: trimmedDomain,
        max_post_chars: maxPostChars,
        registration_mode: registrationMode,
        trust_proxy: trustProxy,
        auto_tls: autoTls,
        seed_demo: seedDemo,
        welcome_headline: trimmedWelcomeHeadline,
        allow_guest_browsing: allowGuestBrowsing,
        ...(isBootstrapMode
          ? {
              db_mode: dbMode,
              database_url: dbMode === 'external' ? trimmedDatabaseUrl : undefined,
              cache_mode: cacheMode,
              redis_url: cacheMode === 'external' ? trimmedRedisUrl : undefined,
            }
          : {}),
      });

      let finalConfig = res.config;

      // Persist welcome_headline & allow_guest_browsing via authenticated superadmin PATCH
      // so customized Step 3 choices take effect immediately in live instance_settings.config_json.
      if (
        trimmedWelcomeHeadline !== (res.config.welcome_headline || 'Happening now.') ||
        allowGuestBrowsing !== res.config.allow_guest_browsing
      ) {
        try {
          const patched = await api.updateAdminSettings({
            policies: {
              welcome_headline: trimmedWelcomeHeadline,
              allow_guest_browsing: allowGuestBrowsing,
            },
          });
          finalConfig = patched.config;
        } catch {
          // Non-fatal: setup itself succeeded; operator can also update in /admin.
        }
      }

      setCurrentUser(res.user);
      setConfig(finalConfig);
      timelineStream.reconnect();
      void fetchActiveTags();
      addToast(`${finalConfig.name || 'Tersewire'} is ready — signed in as @${res.user.handle}`);
      navigate('/home', { replace: true });
    } catch (err) {
      if (isAPIError(err)) {
        if (err.code === 'SETUP_COMPLETED') {
          navigate('/home', { replace: true });
          return;
        }
        setSubmitError(err.message || 'Could not complete setup.');
        if (err.code === 'INVALID_SETUP_TOKEN') {
          setStep(1);
        }
      } else {
        setSubmitError(err instanceof Error ? err.message : 'Could not complete setup.');
      }
    } finally {
      setSubmitting(false);
    }
  }

  const dataDirHint = status?.data_dir || './data';
  const dbSummary = formatDBSummary(dbMode, status?.db_mode, isBootstrapMode);
  const cacheSummary = formatCacheSummary(cacheMode, status?.cache_mode, isBootstrapMode);

  return (
    <div className="min-h-[100dvh] bg-[var(--bg-primary)] text-[var(--text-primary)]">
      <div className="mx-auto flex min-h-[100dvh] w-full max-w-[720px] flex-col px-4 py-8 sm:px-6 sm:py-12">
        {/* Header & Welcome Banner */}
        <header className="flex flex-col items-center gap-4 rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-5 py-5 text-center sm:flex-row sm:items-center sm:justify-between sm:px-6 sm:text-left">
          <div className="flex flex-col items-center gap-3 sm:flex-row sm:items-center sm:gap-4">
            <div className="flex h-14 w-14 shrink-0 items-center justify-center rounded-2xl border border-[var(--border-primary)] bg-[var(--bg-primary)]">
              <BrandMark size={38} alt="Tersewire" />
            </div>
            <div className="min-w-0">
              <h1 className="m-0 text-[24px] font-extrabold leading-7 tracking-tight text-[var(--text-primary)] sm:text-[26px]">
                Set up Tersewire
              </h1>
              <p className="mb-0 mt-1 max-w-[440px] text-[14px] leading-5 text-[var(--text-secondary)]">
                Configure your storage engine, create your superadmin account, customize your domain
                and welcome screen, and launch your self-hosted timeline.
              </p>
            </div>
          </div>
          <BrandMascot size={88} className="shrink-0" />
        </header>

        {/* 5-Step Progress Stepper */}
        <nav aria-label="Setup steps" className="mt-8">
          <ol className="m-0 grid list-none grid-cols-5 gap-1.5 p-0 sm:gap-2">
            {STEPS.map((item) => {
              const isCurrent = step === item.id;
              const isDone = step > item.id;
              const canJump = isDone && !submitting;
              return (
                <li key={item.id}>
                  <button
                    type="button"
                    disabled={!canJump}
                    onClick={() => {
                      if (canJump) {
                        setSubmitError(null);
                        setStep(item.id);
                      }
                    }}
                    className={`flex w-full flex-col gap-1.5 rounded-[12px] border px-2 py-2.5 text-left transition-colors sm:px-2.5 ${
                      isCurrent
                        ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                        : isDone
                          ? 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:bg-[var(--bg-hover)]'
                          : 'border-[var(--border-primary)] bg-transparent opacity-60'
                    } ${canJump ? 'cursor-pointer' : 'cursor-default'}`}
                  >
                    <div className="flex items-center gap-1.5">
                      <span
                        className={`tw-nums flex h-5 w-5 shrink-0 items-center justify-center rounded-full text-[11px] font-bold ${
                          isCurrent
                            ? 'bg-[var(--accent)] text-[var(--accent-text-on)]'
                            : isDone
                              ? 'bg-[var(--btn-inverted-bg)] text-[var(--btn-inverted-text)]'
                              : 'border border-[var(--border-subtle)] text-[var(--text-secondary)]'
                        }`}
                      >
                        {item.id}
                      </span>
                      <span
                        className={`truncate text-[12px] font-bold leading-4 max-[460px]:hidden ${
                          isCurrent || isDone
                            ? 'text-[var(--text-primary)]'
                            : 'text-[var(--text-secondary)]'
                        }`}
                      >
                        {item.label}
                      </span>
                    </div>
                  </button>
                </li>
              );
            })}
          </ol>
        </nav>

        {/* Main Card */}
        <main className="mt-6 flex-1">
          <div className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-primary)] p-5 sm:p-7">
            {loadingStatus ? (
              <div className="flex flex-col items-center justify-center py-12 text-center">
                <div className="h-7 w-7 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]" />
                <p className="mb-0 mt-3 text-[14px] text-[var(--text-secondary)]">
                  Checking instance status…
                </p>
              </div>
            ) : statusError ? (
              <div
                role="alert"
                className="flex flex-col items-start gap-3 rounded-[12px] border border-[var(--danger-border)] bg-[var(--danger-tint)] p-4 text-[14px] text-[var(--danger)]"
              >
                <div className="flex items-start gap-2.5">
                  <AlertCircleIcon size={18} className="mt-0.5 shrink-0" />
                  <span>{statusError}</span>
                </div>
                <button
                  type="button"
                  onClick={() => window.location.reload()}
                  className="inline-flex h-[36px] items-center rounded-full border border-[var(--danger-border)] bg-transparent px-4 text-[13px] font-bold text-[var(--danger)] hover:bg-[var(--danger-tint)]"
                >
                  Retry
                </button>
              </div>
            ) : (
              <>
                {submitError && (
                  <div
                    role="alert"
                    className="mb-5 flex items-start gap-2.5 rounded-[12px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3.5 py-3 text-[14px] leading-5 text-[var(--danger)]"
                  >
                    <AlertCircleIcon size={18} className="mt-0.5 shrink-0" />
                    <span>{submitError}</span>
                  </div>
                )}

                {/* STEP 1: DATABASE & CACHE */}
                {step === 1 && (
                  <form onSubmit={handleNextStep} noValidate className="flex flex-col gap-5">
                    <div className="flex flex-wrap items-start justify-between gap-2">
                      <div>
                        <h2 className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
                          1. Database &amp; Cache
                        </h2>
                        <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
                          {isBootstrapMode
                            ? 'Enter your setup token and select your PostgreSQL database and timeline cache. Tersewire hot-swaps live with zero restart.'
                            : 'Verify your setup token and review your active local database and cache engines.'}
                        </p>
                      </div>
                      <span className="inline-flex items-center rounded-full border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3 py-1 text-[12px] font-semibold text-[var(--text-secondary)]">
                        {isBootstrapMode ? 'Pre-Boot Bootstrap Mode' : 'Connected Pre-Setup Mode'}
                      </span>
                    </div>

                    {/* One-time Setup Token (prominent at top of Step 1) */}
                    <div>
                      <div
                        className={`rounded-[4px] border px-3 py-2 ${
                          tokenError
                            ? 'border-[var(--danger)]'
                            : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                        }`}
                      >
                        <label
                          htmlFor="tw-setup-token"
                          className={`block text-[12px] leading-4 ${
                            tokenError ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                          }`}
                        >
                          One-time Setup Token {tokenRequired ? '(required)' : '(optional)'}
                        </label>
                        <input
                          id="tw-setup-token"
                          type="text"
                          autoComplete="off"
                          spellCheck={false}
                          value={setupToken}
                          onChange={(e) => {
                            setSetupToken(e.target.value);
                            if (submitError) setSubmitError(null);
                          }}
                          placeholder="Paste token from startup banner"
                          className="mt-0.5 w-full border-0 bg-transparent font-mono text-[15px] leading-6 text-[var(--text-primary)] outline-none placeholder:font-sans placeholder:text-[var(--text-secondary)]/60"
                        />
                      </div>
                      <p className="mb-0 mt-1.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                        Found in server startup logs or{' '}
                        <code className="font-mono text-[var(--text-primary)]">
                          {dataDirHint}/setup-token
                        </code>
                        . Used to authorize live connection probes and complete setup.
                      </p>
                      {tokenError && (
                        <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                          {tokenError}
                        </p>
                      )}
                    </div>

                    {!isBootstrapMode && (
                      <div
                        role="status"
                        className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-4 py-3 text-[13px] leading-5 text-[var(--text-secondary)]"
                      >
                        Storage engines are already connected at startup:{' '}
                        <strong className="text-[var(--text-primary)]">{dbSummary}</strong> &amp;{' '}
                        <strong className="text-[var(--text-primary)]">{cacheSummary}</strong>.
                      </div>
                    )}

                    {/* Database Engine Picker */}
                    <fieldset className="m-0 border-0 p-0">
                      <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
                        Primary Database (PostgreSQL)
                      </legend>
                      <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                        <button
                          type="button"
                          disabled={!isBootstrapMode}
                          onClick={() => {
                            setDbMode('embedded');
                            setDbTestResult(null);
                            setDbTestRequestError(null);
                          }}
                          className={`flex flex-col items-start rounded-[12px] border p-3.5 text-left transition-colors ${
                            dbMode === 'embedded'
                              ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                              : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                          } ${!isBootstrapMode ? 'cursor-default opacity-90' : ''}`}
                        >
                          <div className="flex w-full items-center justify-between gap-2">
                            <span className="text-[14px] font-bold text-[var(--text-primary)]">
                              Self-Managed Private PostgreSQL
                            </span>
                          </div>
                          <span
                            className={`mt-1.5 inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-bold ${
                              localPostgresAvailable
                                ? 'bg-[var(--repost-tint)] text-[var(--repost)]'
                                : 'bg-[var(--bg-tertiary)] text-[var(--text-secondary)]'
                            }`}
                          >
                            {localPostgresAvailable
                              ? 'Available locally'
                              : 'Not installed on host'}
                          </span>
                          <span className="mt-1.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                            Automatic private PostgreSQL cluster stored inside{' '}
                            <code className="font-mono">{dataDirHint}</code>.
                          </span>
                        </button>

                        <button
                          type="button"
                          disabled={!isBootstrapMode}
                          onClick={() => {
                            setDbMode('external');
                            setDbTestResult(null);
                            setDbTestRequestError(null);
                          }}
                          className={`flex flex-col items-start rounded-[12px] border p-3.5 text-left transition-colors ${
                            dbMode === 'external'
                              ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                              : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                          } ${!isBootstrapMode ? 'cursor-default opacity-90' : ''}`}
                        >
                          <span className="text-[14px] font-bold text-[var(--text-primary)]">
                            External PostgreSQL
                          </span>
                          <span className="mt-1.5 inline-flex items-center rounded-full bg-[var(--bg-tertiary)] px-2 py-0.5 text-[11px] font-bold text-[var(--text-secondary)]">
                            PostgreSQL 14+ DSN
                          </span>
                          <span className="mt-1.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                            Connect to your own self-hosted PostgreSQL instance with automatic SQL
                            migrations.
                          </span>
                        </button>
                      </div>

                      {dbChoiceError && (
                        <p role="alert" className="mb-0 mt-2 text-[13px] text-[var(--danger)]">
                          {dbChoiceError}
                        </p>
                      )}

                      {dbMode === 'external' && isBootstrapMode && (
                        <div className="mt-3 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-3.5">
                          <label
                            htmlFor="tw-setup-db-url"
                            className="block text-[12px] font-semibold leading-4 text-[var(--text-secondary)]"
                          >
                            PostgreSQL Connection URL (DSN)
                          </label>
                          <div className="mt-1.5 flex flex-col gap-2 sm:flex-row">
                            <input
                              id="tw-setup-db-url"
                              type="text"
                              autoComplete="off"
                              spellCheck={false}
                              value={databaseUrl}
                              onChange={(e) => {
                                setDatabaseUrl(e.target.value);
                                setDbTestResult(null);
                                setDbTestRequestError(null);
                              }}
                              placeholder="postgres://user:password@127.0.0.1:5432/tersewire?sslmode=disable"
                              className="h-[40px] w-full min-w-0 flex-1 rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 font-mono text-[13px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)] placeholder:text-[var(--text-secondary)]/60"
                            />
                            <button
                              type="button"
                              disabled={testingDb}
                              onClick={() => void handleTestDB()}
                              className="inline-flex h-[40px] shrink-0 items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
                            >
                              {testingDb ? 'Testing…' : 'Test Connection'}
                            </button>
                          </div>

                          {databaseUrlError && (
                            <p role="alert" className="mb-0 mt-1.5 text-[13px] text-[var(--danger)]">
                              {databaseUrlError}
                            </p>
                          )}

                          {dbTestRequestError && (
                            <p role="alert" className="mb-0 mt-2 text-[13px] text-[var(--danger)]">
                              {dbTestRequestError}
                            </p>
                          )}

                          {dbTestResult && (
                            <div
                              role={dbTestResult.ok ? 'status' : 'alert'}
                              className={`mt-2.5 rounded-[8px] border px-3 py-2 text-[13px] leading-5 ${
                                dbTestResult.ok
                                  ? 'border-[var(--repost)]/40 bg-[var(--repost-tint)] text-[var(--repost)]'
                                  : 'border-[var(--danger-border)] bg-[var(--danger-tint)] text-[var(--danger)]'
                              }`}
                            >
                              {dbTestResult.ok ? (
                                <span className="tw-nums font-semibold">
                                  Connected ({dbTestResult.latency_ms} ms)
                                  {dbTestResult.version ? ` · ${dbTestResult.version}` : ''}
                                </span>
                              ) : (
                                <span>
                                  Connection failed ({dbTestResult.latency_ms} ms):{' '}
                                  {dbTestResult.error || 'Unable to reach PostgreSQL'}
                                </span>
                              )}
                            </div>
                          )}
                        </div>
                      )}
                    </fieldset>

                    {/* Cache Engine Picker */}
                    <fieldset className="m-0 border-0 p-0">
                      <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
                        Timeline Cache &amp; SSE Bus
                      </legend>
                      <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                        <button
                          type="button"
                          disabled={!isBootstrapMode}
                          onClick={() => {
                            setCacheMode('embedded');
                            setCacheTestResult(null);
                            setCacheTestRequestError(null);
                          }}
                          className={`flex flex-col items-start rounded-[12px] border p-3.5 text-left transition-colors ${
                            cacheMode === 'embedded'
                              ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                              : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                          } ${!isBootstrapMode ? 'cursor-default opacity-90' : ''}`}
                        >
                          <span className="text-[14px] font-bold text-[var(--text-primary)]">
                            Built-in In-Process Cache
                          </span>
                          <span className="mt-1.5 inline-flex items-center rounded-full bg-[var(--repost-tint)] px-2 py-0.5 text-[11px] font-bold text-[var(--repost)]">
                            Zero install
                          </span>
                          <span className="mt-1.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                            Embedded in-process timeline ZSETs, view buffering, and live SSE
                            Pub/Sub.
                          </span>
                        </button>

                        <button
                          type="button"
                          disabled={!isBootstrapMode}
                          onClick={() => {
                            setCacheMode('external');
                            setCacheTestResult(null);
                            setCacheTestRequestError(null);
                          }}
                          className={`flex flex-col items-start rounded-[12px] border p-3.5 text-left transition-colors ${
                            cacheMode === 'external'
                              ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                              : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                          } ${!isBootstrapMode ? 'cursor-default opacity-90' : ''}`}
                        >
                          <span className="text-[14px] font-bold text-[var(--text-primary)]">
                            External Redis 7
                          </span>
                          <span className="mt-1.5 inline-flex items-center rounded-full bg-[var(--bg-tertiary)] px-2 py-0.5 text-[11px] font-bold text-[var(--text-secondary)]">
                            Optional scale-out
                          </span>
                          <span className="mt-1.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                            Connect to your own Redis 7 server for shared timeline caches and SSE
                            Pub/Sub.
                          </span>
                        </button>
                      </div>

                      {cacheMode === 'external' && isBootstrapMode && (
                        <div className="mt-3 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-3.5">
                          <label
                            htmlFor="tw-setup-redis-url"
                            className="block text-[12px] font-semibold leading-4 text-[var(--text-secondary)]"
                          >
                            Redis URL
                          </label>
                          <div className="mt-1.5 flex flex-col gap-2 sm:flex-row">
                            <input
                              id="tw-setup-redis-url"
                              type="text"
                              autoComplete="off"
                              spellCheck={false}
                              value={redisUrl}
                              onChange={(e) => {
                                setRedisUrl(e.target.value);
                                setCacheTestResult(null);
                                setCacheTestRequestError(null);
                              }}
                              placeholder="redis://127.0.0.1:6379/0"
                              className="h-[40px] w-full min-w-0 flex-1 rounded-[8px] border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3 font-mono text-[13px] text-[var(--text-primary)] outline-none focus:border-[var(--accent)] placeholder:text-[var(--text-secondary)]/60"
                            />
                            <button
                              type="button"
                              disabled={testingCache}
                              onClick={() => void handleTestCache()}
                              className="inline-flex h-[40px] shrink-0 items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-4 text-[13px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
                            >
                              {testingCache ? 'Testing…' : 'Test Connection'}
                            </button>
                          </div>

                          {redisUrlError && (
                            <p role="alert" className="mb-0 mt-1.5 text-[13px] text-[var(--danger)]">
                              {redisUrlError}
                            </p>
                          )}

                          {cacheTestRequestError && (
                            <p role="alert" className="mb-0 mt-2 text-[13px] text-[var(--danger)]">
                              {cacheTestRequestError}
                            </p>
                          )}

                          {cacheTestResult && (
                            <div
                              role={cacheTestResult.ok ? 'status' : 'alert'}
                              className={`mt-2.5 rounded-[8px] border px-3 py-2 text-[13px] leading-5 ${
                                cacheTestResult.ok
                                  ? 'border-[var(--repost)]/40 bg-[var(--repost-tint)] text-[var(--repost)]'
                                  : 'border-[var(--danger-border)] bg-[var(--danger-tint)] text-[var(--danger)]'
                              }`}
                            >
                              {cacheTestResult.ok ? (
                                <span className="tw-nums font-semibold">
                                  Connected ({cacheTestResult.latency_ms} ms)
                                </span>
                              ) : (
                                <span>
                                  Connection failed ({cacheTestResult.latency_ms} ms):{' '}
                                  {cacheTestResult.error || 'Unable to reach Redis'}
                                </span>
                              )}
                            </div>
                          )}
                        </div>
                      )}
                    </fieldset>

                    <div className="mt-2 flex justify-end">
                      <button
                        type="submit"
                        className="inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--btn-inverted-bg)] px-6 text-[15px] font-bold text-[var(--btn-inverted-text)] transition-colors hover:bg-[var(--btn-inverted-hover)]"
                      >
                        Continue to Superadmin
                      </button>
                    </div>
                  </form>
                )}

                {/* STEP 2: SUPERADMIN ACCOUNT */}
                {step === 2 && (
                  <form onSubmit={handleNextStep} noValidate className="flex flex-col gap-4">
                    <div>
                      <h2 className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
                        2. Create Superadmin Account
                      </h2>
                      <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
                        Create the primary administrator account for this instance. Roles are
                        strictly internal and never shown as public badges.
                      </p>
                    </div>

                    {/* Display Name */}
                    <div>
                      <div
                        className={`rounded-[4px] border px-3 py-2 ${
                          displayNameError
                            ? 'border-[var(--danger)]'
                            : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                        }`}
                      >
                        <div className="flex items-center justify-between text-[12px] leading-4">
                          <label
                            htmlFor="tw-setup-name"
                            className={
                              displayNameError
                                ? 'text-[var(--danger)]'
                                : 'text-[var(--text-secondary)]'
                            }
                          >
                            Display name
                          </label>
                          <span className="tw-nums text-[var(--text-secondary)]">
                            {displayNameLen} / 50
                          </span>
                        </div>
                        <input
                          id="tw-setup-name"
                          type="text"
                          autoComplete="name"
                          maxLength={60}
                          value={displayName}
                          onChange={(e) => setDisplayName(e.target.value)}
                          placeholder="Ada Lovelace"
                          className="mt-0.5 w-full border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                        />
                      </div>
                      {displayNameError && (
                        <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                          {displayNameError}
                        </p>
                      )}
                    </div>

                    {/* Handle */}
                    <div>
                      <div
                        className={`rounded-[4px] border px-3 py-2 ${
                          handleError
                            ? 'border-[var(--danger)]'
                            : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                        }`}
                      >
                        <div className="flex items-center justify-between text-[12px] leading-4">
                          <label
                            htmlFor="tw-setup-handle"
                            className={
                              handleError ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                            }
                          >
                            Handle
                          </label>
                          <span className="tw-nums text-[var(--text-secondary)]">
                            {cleanHandle.length} / 30
                          </span>
                        </div>
                        <div className="mt-0.5 flex items-center">
                          <span className="select-none text-[16px] text-[var(--text-secondary)]">
                            @
                          </span>
                          <input
                            id="tw-setup-handle"
                            type="text"
                            autoComplete="username"
                            maxLength={30}
                            value={handle}
                            onChange={(e) => setHandle(e.target.value.replace(/^@+/, ''))}
                            placeholder="operator"
                            className="w-full min-w-0 border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                          />
                        </div>
                      </div>
                      {handleError && (
                        <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                          {handleError}
                        </p>
                      )}
                    </div>

                    {/* Email */}
                    <div>
                      <div
                        className={`rounded-[4px] border px-3 py-2 ${
                          emailError
                            ? 'border-[var(--danger)]'
                            : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                        }`}
                      >
                        <label
                          htmlFor="tw-setup-email"
                          className={`block text-[12px] leading-4 ${
                            emailError ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                          }`}
                        >
                          Email
                        </label>
                        <input
                          id="tw-setup-email"
                          type="email"
                          autoComplete="email"
                          value={email}
                          onChange={(e) => setEmail(e.target.value)}
                          placeholder="operator@example.com"
                          className="mt-0.5 w-full border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                        />
                      </div>
                      {emailError && (
                        <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                          {emailError}
                        </p>
                      )}
                    </div>

                    {/* Password */}
                    <div>
                      <div
                        className={`rounded-[4px] border px-3 py-2 ${
                          passwordError
                            ? 'border-[var(--danger)]'
                            : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                        }`}
                      >
                        <label
                          htmlFor="tw-setup-password"
                          className={`block text-[12px] leading-4 ${
                            passwordError
                              ? 'text-[var(--danger)]'
                              : 'text-[var(--text-secondary)]'
                          }`}
                        >
                          Password (min 8 characters)
                        </label>
                        <div className="mt-0.5 flex items-center gap-2">
                          <input
                            id="tw-setup-password"
                            type={showPassword ? 'text' : 'password'}
                            autoComplete="new-password"
                            value={password}
                            onChange={(e) => setPassword(e.target.value)}
                            placeholder="At least 8 characters"
                            className="w-full min-w-0 border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                          />
                          <button
                            type="button"
                            onClick={() => setShowPassword((prev) => !prev)}
                            aria-label={showPassword ? 'Hide password' : 'Show password'}
                            className="flex h-7 w-7 shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                          >
                            {showPassword ? <EyeOffIcon size={18} /> : <EyeIcon size={18} />}
                          </button>
                        </div>
                      </div>
                      {passwordError && (
                        <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                          {passwordError}
                        </p>
                      )}
                    </div>

                    <div className="mt-2 flex items-center justify-between gap-3">
                      <button
                        type="button"
                        onClick={() => setStep(1)}
                        className="inline-flex h-[44px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                      >
                        Back
                      </button>
                      <button
                        type="submit"
                        className="inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--btn-inverted-bg)] px-6 text-[15px] font-bold text-[var(--btn-inverted-text)] transition-colors hover:bg-[var(--btn-inverted-hover)]"
                      >
                        Continue to Domain &amp; Rules
                      </button>
                    </div>
                  </form>
                )}

                {/* STEP 3: DOMAIN, WELCOME SCREEN & RULES */}
                {step === 3 && (
                  <form onSubmit={handleNextStep} noValidate className="flex flex-col gap-5">
                    <div>
                      <h2 className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
                        3. Domain, Welcome Screen &amp; Rules
                      </h2>
                      <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
                        Configure your instance identity, logged-out welcome headline, domain, proxy
                        mode, character limit, and access rules. Everything stays live-editable in{' '}
                        <code className="font-mono text-[var(--text-primary)]">/admin</code>.
                      </p>
                    </div>

                    {/* Instance Name & Welcome Headline */}
                    <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                      <div>
                        <div
                          className={`rounded-[4px] border px-3 py-2 ${
                            instanceNameError
                              ? 'border-[var(--danger)]'
                              : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                          }`}
                        >
                          <div className="flex items-center justify-between text-[12px] leading-4">
                            <label
                              htmlFor="tw-setup-instance-name"
                              className={
                                instanceNameError
                                  ? 'text-[var(--danger)]'
                                  : 'text-[var(--text-secondary)]'
                              }
                            >
                              Instance name
                            </label>
                            <span className="tw-nums text-[var(--text-secondary)]">
                              {instanceNameLen} / 60
                            </span>
                          </div>
                          <input
                            id="tw-setup-instance-name"
                            type="text"
                            maxLength={60}
                            value={instanceName}
                            onChange={(e) => setInstanceName(e.target.value)}
                            placeholder="Tersewire"
                            className="mt-0.5 w-full border-0 bg-transparent text-[15px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                          />
                        </div>
                        {instanceNameError && (
                          <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                            {instanceNameError}
                          </p>
                        )}
                      </div>

                      <div>
                        <div
                          className={`rounded-[4px] border px-3 py-2 ${
                            welcomeHeadlineError
                              ? 'border-[var(--danger)]'
                              : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                          }`}
                        >
                          <div className="flex items-center justify-between text-[12px] leading-4">
                            <label
                              htmlFor="tw-setup-welcome-headline"
                              className={
                                welcomeHeadlineError
                                  ? 'text-[var(--danger)]'
                                  : 'text-[var(--text-secondary)]'
                              }
                            >
                              Welcome headline
                            </label>
                            <span className="tw-nums text-[var(--text-secondary)]">
                              {welcomeHeadlineLen} / 120
                            </span>
                          </div>
                          <input
                            id="tw-setup-welcome-headline"
                            type="text"
                            maxLength={120}
                            value={welcomeHeadline}
                            onChange={(e) => setWelcomeHeadline(e.target.value)}
                            placeholder="Happening now."
                            className="mt-0.5 w-full border-0 bg-transparent text-[15px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                          />
                        </div>
                        {welcomeHeadlineError && (
                          <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                            {welcomeHeadlineError}
                          </p>
                        )}
                      </div>
                    </div>

                    {/* Domain + Public URL */}
                    <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                      <div className="rounded-[4px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
                        <label
                          htmlFor="tw-setup-domain"
                          className="block text-[12px] leading-4 text-[var(--text-secondary)]"
                        >
                          Public domain or subdomain
                        </label>
                        <input
                          id="tw-setup-domain"
                          type="text"
                          value={publicDomain}
                          onChange={(e) => setPublicDomain(e.target.value)}
                          placeholder="wire.example.com"
                          className="mt-0.5 w-full border-0 bg-transparent font-mono text-[14px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                        />
                      </div>

                      <div>
                        <div
                          className={`rounded-[4px] border px-3 py-2 ${
                            publicUrlError
                              ? 'border-[var(--danger)]'
                              : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                          }`}
                        >
                          <label
                            htmlFor="tw-setup-url"
                            className={`block text-[12px] leading-4 ${
                              publicUrlError
                                ? 'text-[var(--danger)]'
                                : 'text-[var(--text-secondary)]'
                            }`}
                          >
                            Public URL
                          </label>
                          <input
                            id="tw-setup-url"
                            type="url"
                            value={publicUrl}
                            onChange={(e) => setPublicUrl(e.target.value)}
                            placeholder="https://wire.example.com"
                            className="mt-0.5 w-full border-0 bg-transparent font-mono text-[14px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                          />
                        </div>
                        {publicUrlError && (
                          <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                            {publicUrlError}
                          </p>
                        )}
                      </div>
                    </div>

                    {/* Deployment Mode */}
                    <fieldset className="m-0 border-0 p-0">
                      <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
                        Deployment mode
                      </legend>
                      <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                        {(
                          [
                            {
                              id: 'reverse_proxy',
                              title: 'Reverse Proxy',
                              desc: 'Behind nginx / Caddy (trusts proxy headers)',
                            },
                            {
                              id: 'standalone',
                              title: 'Direct Standalone',
                              desc: 'Public server listening directly on HTTP/HTTPS',
                            },
                            {
                              id: 'local',
                              title: 'Local / LAN',
                              desc: 'Localhost, home lab, or private network',
                            },
                          ] as const
                        ).map((opt) => {
                          const selected = deploymentMode === opt.id;
                          return (
                            <button
                              key={opt.id}
                              type="button"
                              onClick={() => handleSelectDeploymentMode(opt.id)}
                              className={`flex flex-col items-start rounded-[12px] border p-3 text-left transition-colors ${
                                selected
                                  ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                                  : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                              }`}
                            >
                              <span className="text-[14px] font-bold text-[var(--text-primary)]">
                                {opt.title}
                              </span>
                              <span className="mt-0.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                                {opt.desc}
                              </span>
                            </button>
                          );
                        })}
                      </div>
                    </fieldset>

                    {/* Character Limit */}
                    <fieldset className="m-0 border-0 p-0">
                      <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
                        Post character limit (64–512 graphemes)
                      </legend>
                      <div className="flex flex-wrap items-center gap-2">
                        {CHAR_PRESETS.map((preset) => {
                          const selected = maxPostChars === preset;
                          return (
                            <button
                              key={preset}
                              type="button"
                              onClick={() => handleCharPreset(preset)}
                              className={`tw-nums h-[36px] rounded-full border px-4 text-[14px] font-bold transition-colors ${
                                selected
                                  ? 'border-[var(--accent)] bg-[var(--accent)] text-[var(--accent-text-on)]'
                                  : 'border-[var(--border-subtle)] bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                              }`}
                            >
                              {preset}
                            </button>
                          );
                        })}

                        <div className="ml-auto flex items-center gap-2">
                          <label
                            htmlFor="tw-setup-max-chars"
                            className="text-[13px] text-[var(--text-secondary)]"
                          >
                            Custom:
                          </label>
                          <input
                            id="tw-setup-max-chars"
                            type="number"
                            min={64}
                            max={512}
                            value={charInput}
                            onChange={(e) => handleCharInputChange(e.target.value)}
                            className="tw-nums h-[36px] w-[88px] rounded-[8px] border border-[var(--border-subtle)] bg-transparent px-2.5 text-[14px] font-bold text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
                          />
                        </div>
                      </div>
                      {charLimitError && (
                        <p role="alert" className="mb-0 mt-1.5 text-[13px] text-[var(--danger)]">
                          {charLimitError}
                        </p>
                      )}
                    </fieldset>

                    {/* Registration Mode */}
                    <fieldset className="m-0 border-0 p-0">
                      <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
                        Account registration policy
                      </legend>
                      <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                        {(
                          [
                            {
                              id: 'open',
                              title: 'Open',
                              desc: 'Anyone can register an account',
                            },
                            {
                              id: 'invite_only',
                              title: 'Invite-only',
                              desc: 'Requires a superadmin invite code',
                            },
                            {
                              id: 'closed',
                              title: 'Closed',
                              desc: 'No new public sign-ups allowed',
                            },
                          ] as const
                        ).map((opt) => {
                          const selected = registrationMode === opt.id;
                          return (
                            <button
                              key={opt.id}
                              type="button"
                              onClick={() => setRegistrationMode(opt.id)}
                              className={`flex flex-col items-start rounded-[12px] border p-3 text-left transition-colors ${
                                selected
                                  ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                                  : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                              }`}
                            >
                              <span className="text-[14px] font-bold text-[var(--text-primary)]">
                                {opt.title}
                              </span>
                              <span className="mt-0.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                                {opt.desc}
                              </span>
                            </button>
                          );
                        })}
                      </div>
                    </fieldset>

                    {/* Allow Guest Browsing Toggle */}
                    <div className="flex items-center justify-between gap-4 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-4 py-3.5">
                      <div>
                        <div className="text-[14px] font-bold text-[var(--text-primary)]">
                          Allow guest browsing
                        </div>
                        <div className="mt-0.5 text-[12px] leading-4 text-[var(--text-secondary)]">
                          Show a &ldquo;Browse public timeline&rdquo; link on the welcome screen so
                          logged-out visitors can read public posts.
                        </div>
                      </div>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={allowGuestBrowsing}
                        aria-label="Allow guest browsing"
                        onClick={() => setAllowGuestBrowsing((prev) => !prev)}
                        className={`relative inline-flex h-[26px] w-[46px] shrink-0 items-center rounded-full border-0 p-0.5 transition-colors ${
                          allowGuestBrowsing ? 'bg-[var(--accent)]' : 'bg-[var(--border-subtle)]'
                        }`}
                      >
                        <span
                          aria-hidden="true"
                          className={`block h-[22px] w-[22px] rounded-full bg-white transition-transform ${
                            allowGuestBrowsing ? 'translate-x-[20px]' : 'translate-x-0'
                          }`}
                        />
                      </button>
                    </div>

                    <div className="mt-2 flex items-center justify-between gap-3">
                      <button
                        type="button"
                        onClick={() => setStep(2)}
                        className="inline-flex h-[44px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                      >
                        Back
                      </button>
                      <button
                        type="submit"
                        className="inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--btn-inverted-bg)] px-6 text-[15px] font-bold text-[var(--btn-inverted-text)] transition-colors hover:bg-[var(--btn-inverted-hover)]"
                      >
                        Continue to Starter Content
                      </button>
                    </div>
                  </form>
                )}

                {/* STEP 4: STARTER CONTENT */}
                {step === 4 && (
                  <form onSubmit={handleNextStep} className="flex flex-col gap-5">
                    <div>
                      <h2 className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
                        4. Starter Content
                      </h2>
                      <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
                        Choose whether to populate a starter chronological timeline or launch with a
                        completely empty slate.
                      </p>
                    </div>

                    {/* Starter Timeline Toggle */}
                    <fieldset className="m-0 border-0 p-0">
                      <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
                        Initial timeline content
                      </legend>
                      <div className="flex flex-col gap-2.5">
                        <button
                          type="button"
                          onClick={() => setSeedDemo(true)}
                          className={`flex items-start gap-3 rounded-[12px] border p-4 text-left transition-colors ${
                            seedDemo
                              ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                              : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                          }`}
                        >
                          <span
                            aria-hidden="true"
                            className={`mt-0.5 flex h-4 w-4 shrink-0 items-center justify-center rounded-full border-2 ${
                              seedDemo
                                ? 'border-[var(--accent)] bg-[var(--accent)]'
                                : 'border-[var(--border-subtle)]'
                            }`}
                          />
                          <div>
                            <div className="text-[14px] font-bold text-[var(--text-primary)]">
                              Populate starter chronological timeline (8 demo accounts &amp; 32
                              sample posts)
                            </div>
                            <div className="mt-0.5 text-[13px] leading-4 text-[var(--text-secondary)]">
                              Generates local PNG assets, threads, quotes, and reposts so the wire
                              is immediately alive.
                            </div>
                          </div>
                        </button>

                        <button
                          type="button"
                          onClick={() => setSeedDemo(false)}
                          className={`flex items-start gap-3 rounded-[12px] border p-4 text-left transition-colors ${
                            !seedDemo
                              ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                              : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                          }`}
                        >
                          <span
                            aria-hidden="true"
                            className={`mt-0.5 flex h-4 w-4 shrink-0 items-center justify-center rounded-full border-2 ${
                              !seedDemo
                                ? 'border-[var(--accent)] bg-[var(--accent)]'
                                : 'border-[var(--border-subtle)]'
                            }`}
                          />
                          <div>
                            <div className="text-[14px] font-bold text-[var(--text-primary)]">
                              Start completely empty
                            </div>
                            <div className="mt-0.5 text-[13px] leading-4 text-[var(--text-secondary)]">
                              Begin with only your superadmin account and a clean chronological
                              slate.
                            </div>
                          </div>
                        </button>
                      </div>
                    </fieldset>

                    {/* Hard Guarantees */}
                    <div className="rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4">
                      <div className="text-[13px] font-bold text-[var(--text-primary)]">
                        Tersewire Hard Guarantees
                      </div>
                      <ul className="mb-0 mt-2 space-y-1.5 pl-4 text-[13px] leading-5 text-[var(--text-secondary)]">
                        {HARD_GUARANTEES.map((line) => (
                          <li key={line}>{line}</li>
                        ))}
                      </ul>
                    </div>

                    <div className="mt-2 flex items-center justify-between gap-3">
                      <button
                        type="button"
                        onClick={() => setStep(3)}
                        className="inline-flex h-[44px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
                      >
                        Back
                      </button>
                      <button
                        type="submit"
                        className="inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--btn-inverted-bg)] px-6 text-[15px] font-bold text-[var(--btn-inverted-text)] transition-colors hover:bg-[var(--btn-inverted-hover)]"
                      >
                        Review &amp; Launch
                      </button>
                    </div>
                  </form>
                )}

                {/* STEP 5: REVIEW & LAUNCH */}
                {step === 5 && (
                  <div className="flex flex-col gap-5">
                    <div>
                      <h2 className="m-0 text-[20px] font-extrabold leading-6 text-[var(--text-primary)]">
                        5. Review &amp; Launch
                      </h2>
                      <p className="mb-0 mt-1 text-[14px] leading-5 text-[var(--text-secondary)]">
                        Confirm your configuration below. Completing setup permanently invalidates
                        the one-time setup token and signs you in as superadmin.
                      </p>
                    </div>

                    <dl className="m-0 overflow-hidden rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] text-[14px]">
                      <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Storage Engine</dt>
                        <dd className="m-0 text-right font-bold text-[var(--text-primary)]">
                          {dbSummary} &middot; {cacheSummary}
                        </dd>
                      </div>
                      <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Superadmin</dt>
                        <dd className="m-0 text-right font-bold text-[var(--text-primary)]">
                          {trimmedDisplayName} (@{cleanHandle})
                        </dd>
                      </div>
                      <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Instance Name</dt>
                        <dd className="m-0 text-right font-bold text-[var(--text-primary)]">
                          {trimmedInstanceName}
                        </dd>
                      </div>
                      <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Welcome Headline</dt>
                        <dd className="m-0 truncate text-right font-bold text-[var(--text-primary)]">
                          {trimmedWelcomeHeadline}
                        </dd>
                      </div>
                      <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Public Domain / URL</dt>
                        <dd className="m-0 truncate text-right font-mono text-[13px] font-semibold text-[var(--text-primary)]">
                          {trimmedPublicUrl || trimmedDomain || 'Auto-detected'}
                        </dd>
                      </div>
                      <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Deployment Mode</dt>
                        <dd className="m-0 text-right font-bold text-[var(--text-primary)]">
                          {deploymentLabel(deploymentMode)}
                        </dd>
                      </div>
                      <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Post Limit</dt>
                        <dd className="tw-nums m-0 text-right font-bold text-[var(--text-primary)]">
                          {maxPostChars} characters
                        </dd>
                      </div>
                      <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Registration</dt>
                        <dd className="m-0 text-right font-bold text-[var(--text-primary)]">
                          {registrationLabel(registrationMode)}
                        </dd>
                      </div>
                      <div className="flex items-center justify-between gap-4 border-b border-[var(--border-primary)] px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Guest Browsing</dt>
                        <dd className="m-0 text-right font-bold text-[var(--text-primary)]">
                          {allowGuestBrowsing ? 'Enabled' : 'Disabled (sign-in required)'}
                        </dd>
                      </div>
                      <div className="flex items-center justify-between gap-4 px-4 py-3">
                        <dt className="text-[var(--text-secondary)]">Starter Timeline</dt>
                        <dd className="m-0 text-right font-bold text-[var(--text-primary)]">
                          {seedDemo ? '8 demo accounts & 32 sample posts' : 'Start completely empty'}
                        </dd>
                      </div>
                    </dl>

                    <div className="mt-2 flex items-center justify-between gap-3">
                      <button
                        type="button"
                        disabled={submitting}
                        onClick={() => setStep(4)}
                        className="inline-flex h-[44px] items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-5 text-[15px] font-bold text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
                      >
                        Back
                      </button>
                      <button
                        type="button"
                        disabled={submitting}
                        onClick={() => void handleCompleteSetup()}
                        className="inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:pointer-events-none disabled:opacity-60"
                      >
                        {submitting ? 'Completing setup…' : 'Complete Setup & Launch'}
                      </button>
                    </div>
                  </div>
                )}
              </>
            )}
          </div>
        </main>
      </div>
    </div>
  );
}
