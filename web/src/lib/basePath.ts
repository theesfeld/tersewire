/**
 * Reads the reverse-proxy sub-path injected by the backend SPA handler
 * via `<meta name="tersewire-base-path" content="/wire" />`.
 *
 * Returns `""` when hosted at root, or a normalized leading-slash path
 * without a trailing slash (e.g. `"/wire"`).
 */
export function getBasePath(): string {
  if (typeof document === 'undefined') {
    return '';
  }
  const meta = document.querySelector<HTMLMetaElement>('meta[name="tersewire-base-path"]');
  const raw = meta?.content?.trim() ?? '';
  if (!raw || raw === '/') {
    return '';
  }
  const withLeadingSlash = raw.startsWith('/') ? raw : `/${raw}`;
  return withLeadingSlash.replace(/\/+$/, '');
}

/**
 * Prefixes an application-relative path with the active `BASE_PATH`.
 * Avoids double-prefixing if `path` already begins with `basePath`.
 */
export function withBasePath(path: string): string {
  const base = getBasePath();
  const normalizedPath = path.startsWith('/') ? path : `/${path}`;
  if (!base) {
    return normalizedPath;
  }
  if (normalizedPath === base || normalizedPath.startsWith(`${base}/`)) {
    return normalizedPath;
  }
  return `${base}${normalizedPath}`;
}

/**
 * Resolves an asset/media URL against the active `BASE_PATH` when it is
 * root-relative (starts with a single `/`), while preserving empty strings,
 * absolute URLs (`http://`, `https://`, protocol-relative `//`), `data:`,
 * `blob:`, and relative paths as-is.
 */
export function resolveAssetUrl(url: string | null | undefined): string {
  const trimmed = url?.trim() ?? '';
  if (!trimmed) {
    return '';
  }
  if (/^(?:https?:\/\/|\/\/|data:|blob:)/i.test(trimmed)) {
    return trimmed;
  }
  if (trimmed.startsWith('/')) {
    return withBasePath(trimmed);
  }
  return trimmed;
}

