import { useEffect, useId, useState, type FormEvent } from 'react';
import { createPortal } from 'react-dom';
import { isAPIError } from '../api/client';
import { countGraphemes } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import { Avatar } from './Avatar';
import { AlertCircleIcon, CloseIcon, EyeIcon, EyeOffIcon, TersewireLogo } from './Icons';

export interface AuthModalProps {
  /** Optional controlled open state; defaults to store `authModal.open`. */
  open?: boolean;
  /** Optional controlled initial mode; defaults to store `authModal.mode`. */
  mode?: 'login' | 'signup';
  /** Optional close handler; defaults to store `closeAuthModal`. */
  onClose?: () => void;
}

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

const DEMO_PASSWORD = 'tersewire-demo';

const DEMO_ACCOUNTS = [
  { handle: 'ada', displayName: 'Ada Lovelace' },
  { handle: 'linus', displayName: 'Linus Lindqvist' },
  { handle: 'karen', displayName: 'Karen Okafor' },
  { handle: 'diego', displayName: 'Diego Morales' },
  { handle: 'maya', displayName: 'Maya Chen' },
] as const;

function formatBackendError(err: unknown, fallback: string): string {
  if (isAPIError(err)) {
    if (err.code === 'UNAUTHORIZED') {
      return err.message || 'Invalid handle/email or password.';
    }
    if (err.code === 'CONFLICT') {
      return err.message || 'That handle or email is already registered.';
    }
    if (err.code === 'RATE_LIMITED') {
      return err.message || 'Too many attempts. Please wait a moment and try again.';
    }
    return err.message || fallback;
  }
  if (err instanceof Error && err.message) {
    return err.message;
  }
  return fallback;
}

/**
 * Clean X-style Authentication Modal (600px max-width) with Log in & Create account tabs,
 * live validation, clear backend error reporting, and 1-click Demo accounts quick-sign-in.
 */
export function AuthModal({ open: openProp, mode: modeProp, onClose: onCloseProp }: AuthModalProps) {
  const storeAuthModal = useAppStore((s) => s.authModal);
  const storeCloseAuthModal = useAppStore((s) => s.closeAuthModal);
  const login = useAppStore((s) => s.login);
  const register = useAppStore((s) => s.register);
  const addToast = useAppStore((s) => s.addToast);

  const open = openProp ?? storeAuthModal.open;
  const initialMode = modeProp ?? storeAuthModal.mode;
  const onClose = onCloseProp ?? storeCloseAuthModal;

  const [tab, setTab] = useState<'login' | 'signup'>(initialMode);

  // Log in state
  const [identifier, setIdentifier] = useState('');
  const [loginPassword, setLoginPassword] = useState('');
  const [showLoginPassword, setShowLoginPassword] = useState(false);

  // Create account state
  const [displayName, setDisplayName] = useState('');
  const [handle, setHandle] = useState('');
  const [email, setEmail] = useState('');
  const [signupPassword, setSignupPassword] = useState('');
  const [showSignupPassword, setShowSignupPassword] = useState(false);
  const [signupTouched, setSignupTouched] = useState({
    displayName: false,
    handle: false,
    email: false,
    password: false,
  });

  // Shared submission state
  const [submitting, setSubmitting] = useState(false);
  const [demoLoadingHandle, setDemoLoadingHandle] = useState<string | null>(null);
  const [errorMessage, setErrorMessage] = useState<string | null>(null);

  const titleId = useId();

  // Sync active tab and clear stale errors whenever modal opens or requested mode changes
  useEffect(() => {
    if (open) {
      setTab(initialMode);
      setErrorMessage(null);
      setDemoLoadingHandle(null);
    }
  }, [open, initialMode]);

  // Body scroll lock & Escape handler
  useEffect(() => {
    if (!open) return;

    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';

    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        onClose();
      }
    }

    window.addEventListener('keydown', handleKeyDown, { capture: true });
    return () => {
      document.body.style.overflow = prevOverflow;
      window.removeEventListener('keydown', handleKeyDown, { capture: true });
    };
  }, [open, onClose]);

  if (!open || typeof document === 'undefined') {
    return null;
  }

  // Signup live field validation
  const trimmedName = displayName.trim();
  const nameLen = countGraphemes(trimmedName);
  const cleanHandle = handle.trim().replace(/^@+/, '');
  const cleanEmail = email.trim();

  const nameError =
    signupTouched.displayName && (nameLen === 0 || nameLen > 50)
      ? nameLen === 0
        ? 'Display name is required'
        : 'Display name must be 50 characters or fewer'
      : null;

  let handleError: string | null = null;
  if (signupTouched.handle && cleanHandle.length > 0) {
    if (!HANDLE_REGEX.test(cleanHandle)) {
      handleError = 'Use 3–30 letters, numbers, or underscores';
    } else if (RESERVED_HANDLES.has(cleanHandle.toLowerCase())) {
      handleError = 'This handle is reserved';
    }
  } else if (signupTouched.handle && cleanHandle.length === 0) {
    handleError = 'Handle is required';
  }

  const emailError =
    signupTouched.email && !EMAIL_REGEX.test(cleanEmail)
      ? 'Enter a valid email address'
      : null;

  const passwordError =
    signupTouched.password && signupPassword.length < 8
      ? 'Password must be at least 8 characters'
      : null;

  const canSubmitLogin =
    identifier.trim().length > 0 && loginPassword.length > 0 && !submitting;

  const canSubmitSignup =
    nameLen >= 1 &&
    nameLen <= 50 &&
    HANDLE_REGEX.test(cleanHandle) &&
    !RESERVED_HANDLES.has(cleanHandle.toLowerCase()) &&
    EMAIL_REGEX.test(cleanEmail) &&
    signupPassword.length >= 8 &&
    !submitting;

  async function handleLoginSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!canSubmitLogin) return;

    setErrorMessage(null);
    setSubmitting(true);
    try {
      const user = await login(identifier.trim(), loginPassword);
      addToast(`Signed in as @${user.handle}`);
      onClose();
    } catch (err) {
      setErrorMessage(formatBackendError(err, 'Could not sign in. Please try again.'));
    } finally {
      setSubmitting(false);
    }
  }

  async function handleDemoLogin(demoHandle: string) {
    if (submitting) return;
    setTab('login');
    setIdentifier(`@${demoHandle}`);
    setLoginPassword(DEMO_PASSWORD);
    setErrorMessage(null);
    setSubmitting(true);
    setDemoLoadingHandle(demoHandle);
    try {
      const user = await login(demoHandle, DEMO_PASSWORD);
      addToast(`Signed in as @${user.handle}`);
      onClose();
    } catch (err) {
      setErrorMessage(
        formatBackendError(
          err,
          `Could not sign in as @${demoHandle}. Verify demo seed data is loaded.`,
        ),
      );
    } finally {
      setSubmitting(false);
      setDemoLoadingHandle(null);
    }
  }

  async function handleSignupSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSignupTouched({
      displayName: true,
      handle: true,
      email: true,
      password: true,
    });
    if (!canSubmitSignup) return;

    setErrorMessage(null);
    setSubmitting(true);
    try {
      const user = await register({
        display_name: trimmedName,
        handle: cleanHandle,
        email: cleanEmail.toLowerCase(),
        password: signupPassword,
      });
      addToast(`Welcome to Tersewire, @${user.handle}`);
      onClose();
    } catch (err) {
      setErrorMessage(formatBackendError(err, 'Could not create account. Please try again.'));
    } finally {
      setSubmitting(false);
    }
  }

  function switchTab(next: 'login' | 'signup') {
    setTab(next);
    setErrorMessage(null);
  }

  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      onClick={onClose}
      className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4 max-[687px]:p-0"
    >
      <div
        onClick={(event) => event.stopPropagation()}
        className="flex max-h-[90dvh] w-full max-w-[600px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)] max-[687px]:h-[100dvh] max-[687px]:max-h-[100dvh] max-[687px]:max-w-none max-[687px]:rounded-none max-[687px]:border-0"
      >
        {/* Modal Top Bar */}
        <div className="grid h-[53px] shrink-0 grid-cols-[44px_1fr_44px] items-center px-3">
          <button
            type="button"
            onClick={onClose}
            aria-label="Close"
            className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
          >
            <CloseIcon size={20} />
          </button>

          <div className="flex items-center justify-center text-[var(--text-primary)]">
            <TersewireLogo size={28} />
          </div>

          <div aria-hidden="true" />
        </div>

        {/* Mode Tabs */}
        <div
          role="tablist"
          aria-label="Authentication mode"
          className="flex shrink-0 border-b border-[var(--border-primary)]"
        >
          <button
            type="button"
            role="tab"
            aria-selected={tab === 'login'}
            onClick={() => switchTab('login')}
            className={`relative flex h-[48px] flex-1 items-center justify-center border-0 bg-transparent text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
              tab === 'login'
                ? 'font-bold text-[var(--text-primary)]'
                : 'font-medium text-[var(--text-secondary)]'
            }`}
          >
            <span>Log in</span>
            {tab === 'login' && (
              <span className="absolute bottom-0 h-[4px] w-[64px] rounded-full bg-[var(--accent)]" />
            )}
          </button>

          <button
            type="button"
            role="tab"
            aria-selected={tab === 'signup'}
            onClick={() => switchTab('signup')}
            className={`relative flex h-[48px] flex-1 items-center justify-center border-0 bg-transparent text-[15px] leading-5 transition-colors hover:bg-[var(--bg-hover)] ${
              tab === 'signup'
                ? 'font-bold text-[var(--text-primary)]'
                : 'font-medium text-[var(--text-secondary)]'
            }`}
          >
            <span>Create account</span>
            {tab === 'signup' && (
              <span className="absolute bottom-0 h-[4px] w-[112px] rounded-full bg-[var(--accent)]" />
            )}
          </button>
        </div>

        {/* Body */}
        <div className="overflow-y-auto px-6 py-6 sm:px-14">
          <h2
            id={titleId}
            className="mb-5 mt-0 text-[26px] font-extrabold leading-8 text-[var(--text-primary)]"
          >
            {tab === 'login' ? 'Sign in to Tersewire' : 'Create your account'}
          </h2>

          {errorMessage && (
            <div
              role="alert"
              className="mb-4 flex items-start gap-2.5 rounded-[12px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3.5 py-3 text-[14px] leading-5 text-[var(--danger)]"
            >
              <AlertCircleIcon size={18} className="mt-0.5 shrink-0" />
              <span>{errorMessage}</span>
            </div>
          )}

          {tab === 'login' ? (
            <form onSubmit={handleLoginSubmit} noValidate className="flex flex-col gap-4">
              {/* Identifier */}
              <div className="rounded-[4px] border border-[var(--border-subtle)] bg-transparent px-3 py-2 focus-within:border-[var(--accent)]">
                <label
                  htmlFor="tw-login-identifier"
                  className="block text-[12px] leading-4 text-[var(--text-secondary)]"
                >
                  Handle or email
                </label>
                <input
                  id="tw-login-identifier"
                  type="text"
                  autoComplete="username"
                  autoFocus
                  value={identifier}
                  onChange={(event) => {
                    setIdentifier(event.target.value);
                    if (errorMessage) setErrorMessage(null);
                  }}
                  placeholder="@ada or ada@tersewire.local"
                  className="mt-0.5 w-full border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                />
              </div>

              {/* Password */}
              <div className="rounded-[4px] border border-[var(--border-subtle)] bg-transparent px-3 py-2 focus-within:border-[var(--accent)]">
                <label
                  htmlFor="tw-login-password"
                  className="block text-[12px] leading-4 text-[var(--text-secondary)]"
                >
                  Password
                </label>
                <div className="mt-0.5 flex items-center gap-2">
                  <input
                    id="tw-login-password"
                    type={showLoginPassword ? 'text' : 'password'}
                    autoComplete="current-password"
                    value={loginPassword}
                    onChange={(event) => {
                      setLoginPassword(event.target.value);
                      if (errorMessage) setErrorMessage(null);
                    }}
                    placeholder="Enter your password"
                    className="w-full min-w-0 border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                  />
                  <button
                    type="button"
                    onClick={() => setShowLoginPassword((prev) => !prev)}
                    aria-label={showLoginPassword ? 'Hide password' : 'Show password'}
                    className="flex h-7 w-7 shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                  >
                    {showLoginPassword ? <EyeOffIcon size={18} /> : <EyeIcon size={18} />}
                  </button>
                </div>
              </div>

              <button
                type="submit"
                disabled={!canSubmitLogin}
                className="mt-2 h-[44px] w-full rounded-full border-0 bg-[var(--btn-inverted-bg)] text-[15px] font-bold text-[var(--btn-inverted-text)] transition-colors hover:bg-[var(--btn-inverted-hover)] disabled:pointer-events-none disabled:opacity-50"
              >
                {submitting && !demoLoadingHandle ? 'Signing in…' : 'Log in'}
              </button>

              {/* 1-Click Demo Accounts */}
              <div className="mt-4 border-t border-[var(--border-primary)] pt-5">
                <div className="flex items-baseline justify-between gap-2">
                  <span className="text-[13px] font-bold uppercase tracking-wider text-[var(--text-secondary)]">
                    Demo accounts
                  </span>
                  <span className="font-mono text-[12px] text-[var(--text-secondary)]">
                    1-click sign in · pw: {DEMO_PASSWORD}
                  </span>
                </div>

                <div className="mt-3 grid grid-cols-1 gap-2 sm:grid-cols-2">
                  {DEMO_ACCOUNTS.map((demo) => {
                    const isLoadingThis = demoLoadingHandle === demo.handle;
                    return (
                      <button
                        key={demo.handle}
                        type="button"
                        disabled={submitting}
                        onClick={() => void handleDemoLogin(demo.handle)}
                        className="flex items-center gap-2.5 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3 py-2 text-left transition-colors hover:border-[var(--accent)] hover:bg-[var(--bg-hover)] disabled:opacity-60"
                      >
                        <Avatar
                          handle={demo.handle}
                          displayName={demo.displayName}
                          size={32}
                          hoverOverlay={false}
                        />
                        <div className="min-w-0 flex-1">
                          <div className="truncate text-[14px] font-bold leading-4 text-[var(--text-primary)]">
                            {demo.displayName}
                          </div>
                          <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
                            {isLoadingThis ? 'Signing in…' : `@${demo.handle}`}
                          </div>
                        </div>
                      </button>
                    );
                  })}
                </div>
              </div>

              <p className="mb-0 mt-3 text-[14px] text-[var(--text-secondary)]">
                Don&apos;t have an account?{' '}
                <button
                  type="button"
                  onClick={() => switchTab('signup')}
                  className="border-0 bg-transparent p-0 font-semibold text-[var(--accent)] hover:underline"
                >
                  Create account
                </button>
              </p>
            </form>
          ) : (
            <form onSubmit={handleSignupSubmit} noValidate className="flex flex-col gap-4">
              {/* Display Name */}
              <div>
                <div
                  className={`rounded-[4px] border px-3 py-2 ${
                    nameError
                      ? 'border-[var(--danger)]'
                      : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                  }`}
                >
                  <div className="flex items-center justify-between text-[12px] leading-4">
                    <label
                      htmlFor="tw-signup-name"
                      className={nameError ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'}
                    >
                      Display name
                    </label>
                    <span
                      className={`tw-nums ${
                        nameLen > 50 ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                      }`}
                    >
                      {nameLen} / 50
                    </span>
                  </div>
                  <input
                    id="tw-signup-name"
                    type="text"
                    autoComplete="name"
                    autoFocus
                    maxLength={60}
                    value={displayName}
                    onChange={(event) => {
                      setDisplayName(event.target.value);
                      if (errorMessage) setErrorMessage(null);
                    }}
                    onBlur={() => setSignupTouched((prev) => ({ ...prev, displayName: true }))}
                    placeholder="Your name"
                    className="mt-0.5 w-full border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                  />
                </div>
                {nameError && (
                  <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                    {nameError}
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
                      htmlFor="tw-signup-handle"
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
                    <span className="select-none text-[16px] text-[var(--text-secondary)]">@</span>
                    <input
                      id="tw-signup-handle"
                      type="text"
                      autoComplete="username"
                      maxLength={30}
                      value={handle}
                      onChange={(event) => {
                        setHandle(event.target.value.replace(/^@+/, ''));
                        if (errorMessage) setErrorMessage(null);
                      }}
                      onBlur={() => setSignupTouched((prev) => ({ ...prev, handle: true }))}
                      placeholder="your_handle"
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
                    htmlFor="tw-signup-email"
                    className={`block text-[12px] leading-4 ${
                      emailError ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    Email
                  </label>
                  <input
                    id="tw-signup-email"
                    type="email"
                    autoComplete="email"
                    value={email}
                    onChange={(event) => {
                      setEmail(event.target.value);
                      if (errorMessage) setErrorMessage(null);
                    }}
                    onBlur={() => setSignupTouched((prev) => ({ ...prev, email: true }))}
                    placeholder="you@example.org"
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
                    htmlFor="tw-signup-password"
                    className={`block text-[12px] leading-4 ${
                      passwordError ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    Password (min 8 characters)
                  </label>
                  <div className="mt-0.5 flex items-center gap-2">
                    <input
                      id="tw-signup-password"
                      type={showSignupPassword ? 'text' : 'password'}
                      autoComplete="new-password"
                      value={signupPassword}
                      onChange={(event) => {
                        setSignupPassword(event.target.value);
                        if (errorMessage) setErrorMessage(null);
                      }}
                      onBlur={() => setSignupTouched((prev) => ({ ...prev, password: true }))}
                      placeholder="At least 8 characters"
                      className="w-full min-w-0 border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                    />
                    <button
                      type="button"
                      onClick={() => setShowSignupPassword((prev) => !prev)}
                      aria-label={showSignupPassword ? 'Hide password' : 'Show password'}
                      className="flex h-7 w-7 shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                    >
                      {showSignupPassword ? <EyeOffIcon size={18} /> : <EyeIcon size={18} />}
                    </button>
                  </div>
                </div>
                {passwordError && (
                  <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                    {passwordError}
                  </p>
                )}
              </div>

              <button
                type="submit"
                disabled={!canSubmitSignup}
                className="mt-2 h-[44px] w-full rounded-full border-0 bg-[var(--accent)] text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:pointer-events-none disabled:opacity-50"
              >
                {submitting ? 'Creating account…' : 'Create account'}
              </button>

              <p className="mb-0 mt-2 text-[14px] text-[var(--text-secondary)]">
                Already have an account?{' '}
                <button
                  type="button"
                  onClick={() => switchTab('login')}
                  className="border-0 bg-transparent p-0 font-semibold text-[var(--accent)] hover:underline"
                >
                  Log in
                </button>
              </p>
            </form>
          )}
        </div>
      </div>
    </div>,
    document.body,
  );
}
