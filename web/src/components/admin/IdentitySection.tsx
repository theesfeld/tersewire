import { useEffect, useState, type FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { api, isAPIError } from '../../api/client';
import { countGraphemes } from '../../lib/text';
import { useAppStore } from '../../store/useAppStore';
import type { AccentColor, InstanceSettings, ServerConfig, ThemeMode } from '../../types/api';
import {
  AdminErrorBanner,
  AdminSaveBar,
  AdminSectionHeading,
  AdminToggleRow,
} from './AdminPrimitives';

const THEME_OPTIONS: ReadonlyArray<{
  value: ThemeMode;
  label: string;
  bg: string;
  text: string;
  border: string;
}> = [
  { value: 'lights-out', label: 'Lights out', bg: '#000000', text: '#E7E9EA', border: '#2F3336' },
  { value: 'dim', label: 'Dim', bg: '#15202B', text: '#F7F9F9', border: '#38444D' },
  { value: 'light', label: 'Light', bg: '#FFFFFF', text: '#0F1419', border: '#CFD9DE' },
];

const ACCENT_OPTIONS: ReadonlyArray<{ value: AccentColor; label: string; hex: string }> = [
  { value: 'blue', label: 'Blue', hex: '#1d9bf0' },
  { value: 'yellow', label: 'Yellow', hex: '#ffd400' },
  { value: 'pink', label: 'Pink', hex: '#f91880' },
  { value: 'purple', label: 'Purple', hex: '#7856ff' },
  { value: 'orange', label: 'Orange', hex: '#ff7a00' },
  { value: 'green', label: 'Green', hex: '#00ba7c' },
];

export interface IdentitySectionProps {
  settings: InstanceSettings;
  onSaved: (res: { settings: InstanceSettings; config: ServerConfig }) => void;
}

export function IdentitySection({ settings, onSaved }: IdentitySectionProps) {
  const addToast = useAppStore((s) => s.addToast);

  const [instanceName, setInstanceName] = useState(settings.instance_name || 'Tersewire');
  const [welcomeHeadline, setWelcomeHeadline] = useState(settings.policies.welcome_headline || '');
  const [welcomeSubheadline, setWelcomeSubheadline] = useState(
    settings.policies.welcome_subheadline || '',
  );
  const [instanceDescription, setInstanceDescription] = useState(
    settings.policies.instance_description || '',
  );
  const [defaultTheme, setDefaultTheme] = useState<ThemeMode>(
    (settings.policies.default_theme as ThemeMode) || 'lights-out',
  );
  const [defaultAccent, setDefaultAccent] = useState<AccentColor>(
    (settings.policies.default_accent as AccentColor) || 'blue',
  );
  const [allowGuestBrowsing, setAllowGuestBrowsing] = useState(
    Boolean(settings.policies.allow_guest_browsing),
  );
  const [contactEmail, setContactEmail] = useState(settings.policies.contact_email || '');
  const [rulesMarkdown, setRulesMarkdown] = useState(settings.policies.rules_markdown || '');

  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setInstanceName(settings.instance_name || 'Tersewire');
    setWelcomeHeadline(settings.policies.welcome_headline || '');
    setWelcomeSubheadline(settings.policies.welcome_subheadline || '');
    setInstanceDescription(settings.policies.instance_description || '');
    setDefaultTheme((settings.policies.default_theme as ThemeMode) || 'lights-out');
    setDefaultAccent((settings.policies.default_accent as AccentColor) || 'blue');
    setAllowGuestBrowsing(Boolean(settings.policies.allow_guest_browsing));
    setContactEmail(settings.policies.contact_email || '');
    setRulesMarkdown(settings.policies.rules_markdown || '');
  }, [settings]);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving) return;

    const trimmedName = instanceName.trim();
    const nameLen = countGraphemes(trimmedName);
    if (nameLen < 1 || nameLen > 60) {
      setError('Instance name must be between 1 and 60 characters.');
      return;
    }

    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) return;

    setSaving(true);
    setError(null);
    try {
      const res = await api.updateAdminSettings({
        instance_name: trimmedName,
        policies: {
          welcome_headline: welcomeHeadline.trim(),
          welcome_subheadline: welcomeSubheadline.trim(),
          instance_description: instanceDescription.trim(),
          default_theme: defaultTheme,
          default_accent: defaultAccent,
          allow_guest_browsing: allowGuestBrowsing,
          contact_email: contactEmail.trim(),
          rules_markdown: rulesMarkdown,
        },
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      onSaved(res);
      addToast('Identity & welcome settings saved');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setError(isAPIError(err) ? err.message : 'Could not save identity settings.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSaving(false);
      }
    }
  }

  return (
    <form onSubmit={handleSubmit} noValidate className="flex flex-col gap-5 px-4 py-5">
      <AdminSectionHeading
        title="Identity & Welcome"
        description="Customize your logged-out welcome screen, default visitor theme, guest browsing, contact email, and public /rules."
        rightSlot={
          <Link
            to="/rules"
            className="inline-flex h-[32px] items-center rounded-full border border-[var(--border-subtle)] px-3.5 text-[12px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
          >
            Preview /rules
          </Link>
        }
      />

      {error && <AdminErrorBanner message={error} />}

      {/* Instance Name */}
      <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
        <div className="flex items-center justify-between text-[12px] leading-4 text-[var(--text-secondary)]">
          <label htmlFor="tw-id-name">Instance name</label>
          <span className="tw-nums">{countGraphemes(instanceName.trim())} / 60</span>
        </div>
        <input
          id="tw-id-name"
          type="text"
          maxLength={60}
          value={instanceName}
          onChange={(e) => setInstanceName(e.target.value)}
          className="mt-0.5 w-full border-0 bg-transparent text-[15px] leading-6 text-[var(--text-primary)] outline-none"
        />
      </div>

      {/* Welcome Headline & Subheadline */}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
          <div className="flex items-center justify-between text-[12px] leading-4 text-[var(--text-secondary)]">
            <label htmlFor="tw-id-headline">Welcome headline</label>
            <span className="tw-nums">{countGraphemes(welcomeHeadline.trim())} / 120</span>
          </div>
          <input
            id="tw-id-headline"
            type="text"
            maxLength={120}
            value={welcomeHeadline}
            onChange={(e) => setWelcomeHeadline(e.target.value)}
            placeholder="Happening now."
            className="mt-0.5 w-full border-0 bg-transparent text-[15px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
          />
        </div>

        <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
          <div className="flex items-center justify-between text-[12px] leading-4 text-[var(--text-secondary)]">
            <label htmlFor="tw-id-contact">Operator contact email</label>
          </div>
          <input
            id="tw-id-contact"
            type="email"
            value={contactEmail}
            onChange={(e) => setContactEmail(e.target.value)}
            placeholder="admin@wire.example.com"
            className="mt-0.5 w-full border-0 bg-transparent font-mono text-[14px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
          />
        </div>
      </div>

      <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
        <div className="flex items-center justify-between text-[12px] leading-4 text-[var(--text-secondary)]">
          <label htmlFor="tw-id-subheadline">Welcome subheadline</label>
          <span className="tw-nums">{countGraphemes(welcomeSubheadline.trim())} / 280</span>
        </div>
        <input
          id="tw-id-subheadline"
          type="text"
          maxLength={280}
          value={welcomeSubheadline}
          onChange={(e) => setWelcomeSubheadline(e.target.value)}
          placeholder="Join today. Reverse-chronological posts, zero algorithms, zero bio links."
          className="mt-0.5 w-full border-0 bg-transparent text-[15px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
        />
      </div>

      <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
        <div className="flex items-center justify-between text-[12px] leading-4 text-[var(--text-secondary)]">
          <label htmlFor="tw-id-desc">Instance description</label>
          <span className="tw-nums">{countGraphemes(instanceDescription.trim())} / 500</span>
        </div>
        <textarea
          id="tw-id-desc"
          rows={2}
          maxLength={500}
          value={instanceDescription}
          onChange={(e) => setInstanceDescription(e.target.value)}
          placeholder="Short description shown on the logged-out welcome page."
          className="mt-0.5 w-full resize-y border-0 bg-transparent text-[14px] leading-5 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
        />
      </div>

      {/* Default Theme */}
      <fieldset className="m-0 border-0 p-0">
        <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
          Default theme (for first-time visitors)
        </legend>
        <div role="radiogroup" aria-label="Default theme" className="grid grid-cols-3 gap-2.5">
          {THEME_OPTIONS.map((opt) => {
            const selected = defaultTheme === opt.value;
            return (
              <button
                key={opt.value}
                type="button"
                role="radio"
                aria-checked={selected}
                onClick={() => setDefaultTheme(opt.value)}
                style={{
                  backgroundColor: opt.bg,
                  color: opt.text,
                  borderColor: selected ? 'var(--accent)' : opt.border,
                }}
                className="flex h-[44px] items-center justify-center gap-2 rounded-[10px] border-2 px-3 text-[13px] font-bold transition-transform active:scale-[0.98]"
              >
                <span
                  aria-hidden="true"
                  style={{
                    borderColor: selected ? 'var(--accent)' : opt.border,
                    backgroundColor: selected ? 'var(--accent)' : 'transparent',
                  }}
                  className="h-3 w-3 shrink-0 rounded-full border-2"
                />
                <span className="truncate">{opt.label}</span>
              </button>
            );
          })}
        </div>
      </fieldset>

      {/* Default Accent */}
      <fieldset className="m-0 border-0 p-0">
        <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
          Default accent color
        </legend>
        <div
          role="radiogroup"
          aria-label="Default accent color"
          className="flex flex-wrap items-center gap-2.5"
        >
          {ACCENT_OPTIONS.map((opt) => {
            const selected = defaultAccent === opt.value;
            return (
              <button
                key={opt.value}
                type="button"
                role="radio"
                aria-checked={selected}
                onClick={() => setDefaultAccent(opt.value)}
                className={`inline-flex h-[36px] items-center gap-2 rounded-full border px-3.5 text-[13px] font-bold transition-colors ${
                  selected
                    ? 'border-[var(--accent)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                    : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] text-[var(--text-secondary)] hover:border-[var(--border-subtle)]'
                }`}
              >
                <span
                  aria-hidden="true"
                  style={{ backgroundColor: opt.hex }}
                  className="h-3.5 w-3.5 rounded-full"
                />
                <span>{opt.label}</span>
              </button>
            );
          })}
        </div>
      </fieldset>

      <AdminToggleRow
        id="tw-id-guest-browsing"
        title="Allow guest browsing"
        description="When disabled, signed-out visitors are kept on the welcome screen (/) and must sign in to browse timelines or search."
        checked={allowGuestBrowsing}
        onChange={setAllowGuestBrowsing}
      />

      {/* Custom /rules Markdown Editor */}
      <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
        <div className="flex items-center justify-between text-[12px] leading-4 text-[var(--text-secondary)]">
          <label htmlFor="tw-id-rules">Custom /rules Markdown</label>
          <span className="tw-nums">{rulesMarkdown.length} / 32000</span>
        </div>
        <textarea
          id="tw-id-rules"
          rows={7}
          maxLength={32000}
          value={rulesMarkdown}
          onChange={(e) => setRulesMarkdown(e.target.value)}
          placeholder={'# Community Rules\n\n1. Be respectful and stay on topic.\n2. No spam or automated noise.'}
          className="mt-1 w-full resize-y border-0 bg-transparent font-mono text-[13px] leading-5 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
        />
        <div className="mt-1 text-[11px] text-[var(--text-secondary)]">
          Rendered safely as pure React elements at /rules (zero raw HTML injection). Supports
          headings, lists, blockquotes, **bold**, *italic*, and `code`.
        </div>
      </div>

      <AdminSaveBar saving={saving} label="Save identity & welcome" />
    </form>
  );
}
