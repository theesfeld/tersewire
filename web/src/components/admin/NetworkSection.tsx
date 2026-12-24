import { useEffect, useMemo, useState, type FormEvent } from 'react';
import { api, isAPIError } from '../../api/client';
import { useAppStore } from '../../store/useAppStore';
import type { InstanceSettings, ServerConfig } from '../../types/api';
import {
  AdminErrorBanner,
  AdminListField,
  AdminSaveBar,
  AdminSectionHeading,
  AdminToggleRow,
} from './AdminPrimitives';
import {
  formatListInput,
  generateCaddyfile,
  generateHAProxyConfig,
  generateNginxConfig,
  generateSystemdUnit,
  parseListInput,
} from './adminUtils';

type SnippetKind = 'caddy' | 'nginx' | 'haproxy' | 'systemd';
type CookieSameSite = 'lax' | 'strict' | 'none';

const SNIPPET_TABS: ReadonlyArray<{ id: SnippetKind; label: string; filename: string }> = [
  { id: 'caddy', label: 'Caddyfile', filename: 'Caddyfile' },
  { id: 'nginx', label: 'nginx', filename: 'tersewire.conf' },
  { id: 'haproxy', label: 'HAProxy', filename: 'haproxy.cfg' },
  { id: 'systemd', label: 'systemd', filename: 'tersewire.service' },
];

const COOKIE_SAME_SITE_OPTIONS: ReadonlyArray<{
  value: CookieSameSite;
  label: string;
  description: string;
}> = [
  {
    value: 'lax',
    label: 'SameSite=Lax',
    description: 'Recommended — preserves login on external links.',
  },
  {
    value: 'strict',
    label: 'SameSite=Strict',
    description: 'Strictest CSRF isolation — top-level links drop cookies.',
  },
  {
    value: 'none',
    label: 'SameSite=None',
    description: 'None (cross-site — automatically enforces Secure over HTTPS)',
  },
];

function normalizeCookieSameSite(raw?: string): CookieSameSite {
  const value = raw?.trim().toLowerCase();
  if (value === 'strict' || value === 'none') {
    return value;
  }
  return 'lax';
}

export interface NetworkSectionProps {
  settings: InstanceSettings;
  config: ServerConfig;
  onSaved: (res: { settings: InstanceSettings; config: ServerConfig }) => void;
}

export function NetworkSection({ settings, config, onSaved }: NetworkSectionProps) {
  const addToast = useAppStore((s) => s.addToast);

  const [publicDomain, setPublicDomain] = useState(settings.public_domain || '');
  const [publicUrl, setPublicUrl] = useState(settings.public_url || '');
  const [trustProxy, setTrustProxy] = useState(Boolean(settings.trust_proxy));
  const [autoTls, setAutoTls] = useState(Boolean(settings.auto_tls));
  const [corsOriginsText, setCorsOriginsText] = useState(
    formatListInput(settings.policies.allowed_cors_origins),
  );
  const [cookieSameSite, setCookieSameSite] = useState<CookieSameSite>(() =>
    normalizeCookieSameSite(settings.policies.cookie_same_site),
  );
  const [forceHttpsCookies, setForceHttpsCookies] = useState(
    Boolean(settings.policies.force_https_cookies),
  );

  const [snippetTab, setSnippetTab] = useState<SnippetKind>('caddy');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setPublicDomain(settings.public_domain || '');
    setPublicUrl(settings.public_url || '');
    setTrustProxy(Boolean(settings.trust_proxy));
    setAutoTls(Boolean(settings.auto_tls));
    setCorsOriginsText(formatListInput(settings.policies.allowed_cors_origins));
    setCookieSameSite(normalizeCookieSameSite(settings.policies.cookie_same_site));
    setForceHttpsCookies(Boolean(settings.policies.force_https_cookies));
  }, [settings]);

  const effectiveDomain = useMemo(() => {
    const raw = (publicDomain || config.public_domain).trim();
    if (raw) return raw;
    if (typeof window !== 'undefined' && window.location.hostname) {
      return window.location.hostname === 'localhost'
        ? 'wire.example.com'
        : window.location.hostname;
    }
    return 'wire.example.com';
  }, [publicDomain, config.public_domain]);

  const effectivePublicUrl = useMemo(() => {
    const raw = (publicUrl || config.public_url).trim();
    if (raw) return raw.replace(/\/+$/, '');
    return `https://${effectiveDomain}`;
  }, [publicUrl, config.public_url, effectiveDomain]);

  const basePath = config.base_path || '';
  const maxUploadMB = settings.policies.max_media_size_mb || 10;

  const snippetContent = useMemo(() => {
    switch (snippetTab) {
      case 'caddy':
        return generateCaddyfile(effectiveDomain, basePath);
      case 'nginx':
        return generateNginxConfig(effectiveDomain, basePath, maxUploadMB);
      case 'haproxy':
        return generateHAProxyConfig(effectiveDomain, basePath);
      case 'systemd':
        return generateSystemdUnit(
          effectiveDomain,
          effectivePublicUrl,
          basePath,
          trustProxy,
          autoTls,
        );
    }
  }, [snippetTab, effectiveDomain, effectivePublicUrl, basePath, maxUploadMB, trustProxy, autoTls]);

  async function handleCopySnippet() {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    const meta = SNIPPET_TABS.find((t) => t.id === snippetTab);
    try {
      await navigator.clipboard.writeText(snippetContent);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast(`Copied ${meta?.label ?? 'snippet'} config`);
    } catch {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      addToast('Clipboard unavailable in this browser', 'error');
    }
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (saving || !expectedUserId) return;

    const trimmedUrl = publicUrl.trim();
    if (trimmedUrl !== '') {
      try {
        const parsed = new URL(trimmedUrl);
        if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
          setError('Canonical Public URL must start with http:// or https://.');
          return;
        }
      } catch {
        setError('Enter a valid Canonical Public URL (e.g. https://wire.example.com).');
        return;
      }
    }

    setSaving(true);
    setError(null);
    try {
      const res = await api.updateAdminSettings({
        public_domain: publicDomain.trim(),
        public_url: trimmedUrl,
        trust_proxy: trustProxy,
        auto_tls: autoTls,
        policies: {
          allowed_cors_origins: parseListInput(corsOriginsText),
          cookie_same_site: cookieSameSite,
          force_https_cookies: forceHttpsCookies,
        },
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      onSaved(res);
      addToast('Domain, network & TLS settings saved');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setError(isAPIError(err) ? err.message : 'Could not save network settings.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSaving(false);
      }
    }
  }

  return (
    <div className="flex flex-col gap-6 px-4 py-5">
      <form onSubmit={handleSubmit} noValidate className="flex flex-col gap-5">
        <AdminSectionHeading
          title="Domain, Network & TLS"
          description="Configure your public domain or subdomain, reverse proxy headers, CORS origins, and session cookie transport policy."
        />

        {error && <AdminErrorBanner message={error} />}

        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
            <label
              htmlFor="tw-net-domain"
              className="block text-[12px] font-medium leading-4 text-[var(--text-secondary)]"
            >
              Public domain / subdomain
            </label>
            <input
              id="tw-net-domain"
              type="text"
              value={publicDomain}
              onChange={(e) => setPublicDomain(e.target.value)}
              placeholder="wire.example.com"
              className="mt-0.5 w-full border-0 bg-transparent font-mono text-[14px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
            />
          </div>

          <div className="rounded-[8px] border border-[var(--border-subtle)] px-3 py-2 focus-within:border-[var(--accent)]">
            <label
              htmlFor="tw-net-url"
              className="block text-[12px] font-medium leading-4 text-[var(--text-secondary)]"
            >
              Canonical public URL
            </label>
            <input
              id="tw-net-url"
              type="url"
              value={publicUrl}
              onChange={(e) => setPublicUrl(e.target.value)}
              placeholder="https://wire.example.com"
              className="mt-0.5 w-full border-0 bg-transparent font-mono text-[14px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
            />
          </div>
        </div>

        {/* Base Path (startup env indicator) */}
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3.5 py-3">
          <div>
            <div className="text-[13px] font-bold text-[var(--text-primary)]">
              Mounted Base Path
            </div>
            <div className="text-[12px] text-[var(--text-secondary)]">
              Configured at process boot via the <code className="font-mono">BASE_PATH</code>{' '}
              environment variable.
            </div>
          </div>
          <code className="rounded-[6px] border border-[var(--border-primary)] bg-[var(--bg-primary)] px-2.5 py-1 font-mono text-[13px] font-bold text-[var(--text-primary)]">
            {basePath || '/'}
          </code>
        </div>

        <div className="flex flex-col gap-2.5">
          <AdminToggleRow
            id="tw-net-trust-proxy"
            title="Behind Reverse Proxy (trust_proxy)"
            description="Honor X-Forwarded-For / X-Real-IP and X-Forwarded-Proto headers from Caddy, nginx, or HAProxy."
            checked={trustProxy}
            onChange={setTrustProxy}
          />
          <AdminToggleRow
            id="tw-net-auto-tls"
            title="Built-in Automatic HTTPS (auto_tls)"
            description="Enable native ACME TLS certificate provisioning on ports 80/443 when running without a reverse proxy."
            checked={autoTls}
            onChange={setAutoTls}
          />
          <AdminToggleRow
            id="tw-net-force-https"
            title="Force HTTPS Cookies (Secure flag)"
            description="Always set the Secure attribute on session cookies even behind TLS-terminating proxies."
            checked={forceHttpsCookies}
            onChange={setForceHttpsCookies}
          />
        </div>

        {/* Cookie SameSite */}
        <fieldset className="m-0 border-0 p-0">
          <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
            Session Cookie SameSite
          </legend>
          <div
            role="radiogroup"
            aria-label="Cookie SameSite"
            className="grid grid-cols-1 gap-2.5 sm:grid-cols-3"
          >
            {COOKIE_SAME_SITE_OPTIONS.map((option) => {
              const selected = cookieSameSite === option.value;
              return (
                <button
                  key={option.value}
                  type="button"
                  role="radio"
                  aria-checked={selected}
                  onClick={() => setCookieSameSite(option.value)}
                  className={`flex flex-col items-start rounded-[12px] border px-3.5 py-2.5 text-left transition-colors ${
                    selected
                      ? 'border-[var(--accent)] bg-[var(--accent-tint)]'
                      : 'border-[var(--border-primary)] bg-[var(--bg-secondary)] hover:border-[var(--border-subtle)]'
                  }`}
                >
                  <span className="text-[14px] font-bold text-[var(--text-primary)]">
                    {option.label}
                  </span>
                  <span className="text-[12px] text-[var(--text-secondary)]">
                    {option.description}
                  </span>
                </button>
              );
            })}
          </div>
        </fieldset>

        <AdminListField
          id="tw-net-cors"
          label="Allowed CORS Origins (comma or newline separated)"
          value={corsOriginsText}
          onChange={setCorsOriginsText}
          placeholder={'https://wire.example.com\nhttps://app.example.com'}
          hint="Leave blank for same-origin only. Use full origins with http:// or https://."
        />

        <AdminSaveBar saving={saving} label="Save network & TLS" />
      </form>

      {/* Live-Generated Reverse Proxy & systemd Snippets */}
      <section className="rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] p-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h3 className="m-0 text-[15px] font-bold leading-5 text-[var(--text-primary)]">
              Live-Generated Deployment Configs
            </h3>
            <p className="mb-0 mt-0.5 text-[12px] text-[var(--text-secondary)]">
              Pre-filled for <code className="font-mono text-[var(--text-primary)]">{effectiveDomain}</code>
              {basePath ? ` (${basePath})` : ''} with SSE zero-buffering enabled.
            </p>
          </div>
          <button
            type="button"
            onClick={() => void handleCopySnippet()}
            className="inline-flex h-[32px] items-center rounded-full border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 text-[12px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)]"
          >
            Copy snippet
          </button>
        </div>

        <div
          role="tablist"
          aria-label="Deployment config templates"
          className="mt-3 flex flex-wrap gap-1.5"
        >
          {SNIPPET_TABS.map((t) => {
            const active = snippetTab === t.id;
            return (
              <button
                key={t.id}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => setSnippetTab(t.id)}
                className={`rounded-full border px-3 py-1 text-[12px] font-bold transition-colors ${
                  active
                    ? 'border-[var(--accent)] bg-[var(--accent)] text-[var(--accent-text-on)]'
                    : 'border-[var(--border-subtle)] bg-[var(--bg-primary)] text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                }`}
              >
                {t.label}
              </button>
            );
          })}
        </div>

        <pre className="mb-0 mt-3 overflow-x-auto rounded-[12px] border border-[var(--border-primary)] bg-[var(--bg-primary)] p-3.5 font-mono text-[12px] leading-5 text-[var(--text-primary)]">
          <code>{snippetContent}</code>
        </pre>
      </section>
    </div>
  );
}
