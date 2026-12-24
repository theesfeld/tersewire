import { Link } from 'react-router-dom';
import { TersewireLogo } from '../components/Icons';
import { useAppStore } from '../store/useAppStore';

/**
 * Full-bleed Lights-Out (theme-aware) X-inspired Logged-Out Welcome Screen (`/`).
 * Monumental monochrome geometric mark + bold display headline + crisp anti-BS guarantees.
 */
export function WelcomePage() {
  const config = useAppStore((s) => s.config);
  const openAuthModal = useAppStore((s) => s.openAuthModal);

  const instanceName = config.name?.trim() || 'Tersewire';
  const headline = config.welcome_headline?.trim() || 'Happening now.';
  const subheadline = config.welcome_subheadline?.trim() || 'Join today.';
  const description = config.instance_description?.trim() || '';
  const maxPostChars = config.max_post_chars || 256;
  const registrationMode = config.registration_mode ?? 'open';
  const allowGuestBrowsing = config.allow_guest_browsing !== false;
  const contactEmail = config.contact_email?.trim() || '';

  const guaranteeChips = [
    'Reverse-chronological',
    `${maxPostChars}-char limit`,
    'No bio links',
    'No algorithms',
    'No blue checks',
  ] as const;

  return (
    <div className="flex min-h-[100dvh] flex-col bg-[var(--bg-primary)] text-[var(--text-primary)]">
      {/* Main 2-Column Hero */}
      <main className="mx-auto flex w-full max-w-[1200px] flex-1 flex-col justify-center px-6 py-10 sm:px-10 lg:flex-row lg:items-center lg:gap-12 lg:py-16">
        {/* Left Column: Monumental Geometric Brand Mark */}
        <div className="flex shrink-0 items-center justify-start lg:flex-1 lg:justify-center">
          {/* Mobile logo (52px) */}
          <div className="mb-8 flex items-center text-[var(--text-primary)] lg:hidden">
            <TersewireLogo size={52} aria-label={instanceName} />
          </div>

          {/* Desktop monumental logo (280–340px) */}
          <div className="hidden items-center justify-center text-[var(--text-primary)] lg:flex">
            <TersewireLogo
              aria-label={instanceName}
              className="h-[280px] w-[280px] xl:h-[340px] xl:w-[340px]"
            />
          </div>
        </div>

        {/* Right Column: Headline, Guarantees & Auth CTAs */}
        <div className="flex w-full max-w-[540px] flex-col items-start lg:flex-1">
          <h1
            className="m-0 font-extrabold text-[var(--text-primary)]"
            style={{
              fontSize: 'clamp(2.5rem, 5vw, 4rem)',
              lineHeight: 1.08,
              letterSpacing: '-0.03em',
            }}
          >
            {headline}
          </h1>

          <p className="mb-0 mt-5 text-[22px] font-extrabold leading-7 tracking-tight text-[var(--text-primary)] sm:mt-6 sm:text-[26px] sm:leading-8">
            {subheadline}
          </p>

          {description && (
            <p className="mb-0 mt-3 max-w-[460px] text-[15px] leading-6 text-[var(--text-secondary)]">
              {description}
            </p>
          )}

          {/* Crisp Anti-BS Guarantee Chips */}
          <ul
            aria-label="Instance guarantees"
            className="mb-0 mt-6 flex list-none flex-wrap gap-2 p-0"
          >
            {guaranteeChips.map((chip) => (
              <li
                key={chip}
                className="inline-flex items-center rounded-full border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3 py-1 text-[12px] font-semibold leading-4 text-[var(--text-secondary)]"
              >
                {chip}
              </li>
            ))}
          </ul>

          {/* Action Stack */}
          <div className="mt-8 flex w-full max-w-[320px] flex-col">
            {registrationMode === 'closed' ? (
              <div
                role="status"
                className="flex h-[44px] w-full items-center justify-center rounded-full border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-5 text-[14px] font-semibold text-[var(--text-secondary)]"
              >
                Registration closed
              </div>
            ) : (
              <button
                type="button"
                onClick={() => openAuthModal('signup')}
                className="inline-flex h-[44px] w-full items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
              >
                {registrationMode === 'invite_only'
                  ? 'Create account with invite'
                  : 'Create account'}
              </button>
            )}

            {/* Subtle `or` Divider */}
            <div className="my-4 flex items-center gap-3" aria-hidden="true">
              <span className="h-px flex-1 bg-[var(--border-primary)]" />
              <span className="text-[13px] font-medium text-[var(--text-secondary)]">or</span>
              <span className="h-px flex-1 bg-[var(--border-primary)]" />
            </div>

            <p className="mb-3 mt-0 text-[15px] font-bold leading-5 text-[var(--text-primary)]">
              Already have an account?
            </p>

            <button
              type="button"
              onClick={() => openAuthModal('login')}
              className="inline-flex h-[44px] w-full items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-6 text-[15px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
            >
              Sign in
            </button>

            {allowGuestBrowsing && (
              <Link
                to="/home"
                className="mt-5 inline-flex items-center gap-1.5 self-start text-[15px] font-semibold text-[var(--text-secondary)] transition-colors hover:text-[var(--text-primary)] hover:underline"
              >
                <span>Browse public timeline</span>
                <span aria-hidden="true">&rarr;</span>
              </Link>
            )}
          </div>
        </div>
      </main>

      {/* Minimal Bottom Footer */}
      <footer className="border-t border-[var(--border-primary)] px-6 py-4">
        <div className="mx-auto flex max-w-[1200px] flex-wrap items-center justify-center gap-x-5 gap-y-2 text-[13px] leading-5 text-[var(--text-secondary)]">
          <span className="font-semibold text-[var(--text-primary)]">{instanceName}</span>
          {config.has_rules && (
            <Link to="/rules" className="transition-colors hover:text-[var(--text-primary)] hover:underline">
              Rules
            </Link>
          )}
          {contactEmail && (
            <a
              href={`mailto:${contactEmail}`}
              className="transition-colors hover:text-[var(--text-primary)] hover:underline"
            >
              Contact: {contactEmail}
            </a>
          )}
          <span>Self-hosted &middot; Reverse-chronological</span>
        </div>
      </footer>
    </div>
  );
}
