/**
 * Tersewire text, formatting, bio-link validation, and local deterministic visual utilities.
 * Zero external services or network requests.
 */

export interface TextSegment {
  type: 'text' | 'mention' | 'hashtag' | 'url';
  value: string;
  display?: string;
}

export interface BioSegment {
  type: 'text' | 'mention' | 'hashtag';
  value: string;
}

/**
 * Shared Intl.Segmenter instance for Unicode grapheme cluster counting.
 */
const graphemeSegmenter: Intl.Segmenter | null =
  typeof Intl !== 'undefined' && typeof Intl.Segmenter === 'function'
    ? new Intl.Segmenter('en', { granularity: 'grapheme' })
    : null;

/**
 * Counts Unicode grapheme clusters after NFC normalization.
 * Matches backend uniseg.GraphemeClusterCount on NFC-normalized text.
 */
export function countGraphemes(text: string): number {
  if (!text) return 0;
  const normalized = text.normalize('NFC');
  if (graphemeSegmenter) {
    let count = 0;
    for (const _ of graphemeSegmenter.segment(normalized)) {
      count += 1;
    }
    return count;
  }
  return Array.from(normalized).length;
}

/**
 * Splits text at a grapheme cluster boundary for the composer's red overflow mirror.
 */
export function sliceByGraphemes(
  text: string,
  limit: number,
): { within: string; overflow: string } {
  if (!text || limit <= 0) {
    return { within: '', overflow: text };
  }
  const normalized = text.normalize('NFC');
  if (graphemeSegmenter) {
    let count = 0;
    let splitIndex = normalized.length;
    for (const seg of graphemeSegmenter.segment(normalized)) {
      if (count === limit) {
        splitIndex = seg.index;
        break;
      }
      count += 1;
    }
    if (count < limit) {
      return { within: normalized, overflow: '' };
    }
    return {
      within: normalized.slice(0, splitIndex),
      overflow: normalized.slice(splitIndex),
    };
  }
  const chars = Array.from(normalized);
  return {
    within: chars.slice(0, limit).join(''),
    overflow: chars.slice(limit).join(''),
  };
}

/**
 * Strict Bio URL / Domain blocker synchronized 1:1 with server `internal/gizmoduck/bio.go`.
 * Blocks http://, https://, ftp://, mailto:, tg://, protocol-relative URLs, www.,
 * punycode (xn--), IPv4 addresses, spoken/obfuscated dots, and bare domains while
 * allowing legitimate code filenames/tech stacks like `Node.js/React`, `main.go`,
 * `index.ts`, `app.py`, `lib.rs`, `styles.css`, and `file.json`.
 */
const BIO_INVISIBLE_CHARS = /(?:\p{Cf}|\u034F|\u180E|[\uFE00-\uFE0F]|[\u{E0100}-\u{E01EF}])/gu;
const BIO_DOT_HOMOGLYPHS = /[\u3002\uFF61\u06D4\u0701\u0702\u2024\uFF0E\uFE52]/g;
const BIO_GLUED_MIDDLE_DOT = /([\p{L}\p{N}])[\u00B7\u2027\u2219\u2022](?=[\p{L}\p{N}])/gu;
const BIO_OBFUSCATED_DOT = /\s*[[({]\s*(?:dot|\.)\s*[\])}]\s*/gi;

const BIO_SCHEME_REGEX =
  /(?:https?|ftps?)\s*:\s*\/\s*\/|mailto\s*:|tg\s*:\/\/|\/\/(?:www\.|[\p{L}\p{N}-]+\.[a-z]{2,})/iu;
const BIO_WWW_REGEX = /(?:^|[^\p{L}\p{N}])www\.[\p{L}\p{N}]/iu;
const BIO_PUNYCODE_REGEX = /xn--[a-z0-9-]+/gi;
const BIO_IPV4_REGEX = /(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})/g;
const BIO_SPOKEN_DOT_REGEX =
  /([\p{L}\p{N}](?:[\p{L}\p{N}-]{0,61}[\p{L}\p{N}])?)\s+dot\s+([a-z]{2,24})/gu;
const BIO_DOMAIN_CANDIDATE_REGEX =
  /((?:[\p{L}\p{N}](?:[\p{L}\p{N}-]{0,61}[\p{L}\p{N}])?\.)+)([a-z]{2,24})(\/[^\s]*)?/gu;

const UNICODE_ALNUM_REGEX = /[\p{L}\p{N}]/u;
const UNICODE_WORD_REGEX = /[\p{L}\p{N}_]/u;

const BIO_BLOCKED_TLDS = new Set([
  'com', 'org', 'net', 'io', 'co', 'ai', 'dev', 'app',
  'gg', 'me', 'tv', 'xyz', 'ly', 'cc', 'sh', 'to',
  'uk', 'de', 'jp', 'fr', 'ca', 'au', 'in', 'br', 'ru',
  'info', 'biz', 'edu', 'gov', 'social', 'site', 'online',
  'store', 'tech', 'cloud', 'link', 'bio', 'page', 'so',
  'vc', 'is', 'fm', 'news', 'blog', 'shop', 'pro', 'live',
  'world', 'studio', 'design', 'agency', 'media', 'press',
  'works', 'space', 'zone', 'club', 'vip', 'us', 'eu',
  'nl', 'se', 'ch', 'it', 'es', 'pl', 'kr', 'cn',
  'tw', 'hk', 'sg', 'nz',
  // Common link-shortener and country TLDs
  'ee', 'gl', 'be', 'cx', 'im', 'ac', 'my', 'cz',
  'fi', 'no', 'dk', 'at', 'pt', 'ie', 'mx', 'ar',
  'cl', 'za', 'id',
]);

// Matches server `codeFileExtensions` in internal/gizmoduck/bio.go so strings like
// "Node.js/React" or "app.py/3.12" do not false-positive on the generic domain.tld/path rule.
const BIO_CODE_FILE_EXTENSIONS = new Set([
  'js', 'ts', 'jsx', 'tsx', 'mjs', 'cjs',
  'py', 'go', 'rs', 'rb', 'cpp', 'hpp',
  'java', 'kt', 'swift', 'css', 'scss', 'html',
  'xml', 'json', 'yaml', 'yml', 'toml', 'md',
  'txt', 'csv', 'sql',
]);

function isAsciiAlphaNum(ch: string | undefined): boolean {
  if (!ch) return false;
  const code = ch.charCodeAt(0);
  return (
    (code >= 48 && code <= 57) ||
    (code >= 65 && code <= 90) ||
    (code >= 97 && code <= 122)
  );
}

function prevCodePointAt(
  text: string,
  index: number,
): { char: string; start: number } | null {
  if (index <= 0) return null;
  const lo = text.charCodeAt(index - 1);
  if (lo >= 0xdc00 && lo <= 0xdfff && index >= 2) {
    const hi = text.charCodeAt(index - 2);
    if (hi >= 0xd800 && hi <= 0xdbff) {
      return { char: text.slice(index - 2, index), start: index - 2 };
    }
  }
  return { char: text[index - 1], start: index - 1 };
}

function nextCodePointAt(text: string, index: number): string | null {
  if (index >= text.length) return null;
  const cp = text.codePointAt(index);
  return cp === undefined ? null : String.fromCodePoint(cp);
}

function isUnicodeAlphaNum(ch: string | null | undefined): boolean {
  return Boolean(ch && UNICODE_ALNUM_REGEX.test(ch));
}

function hasPrecedingDomainContinuation(text: string, start: number): boolean {
  const prev = prevCodePointAt(text, start);
  if (!prev) return false;
  if (isUnicodeAlphaNum(prev.char)) {
    return true;
  }
  if (prev.char === '-') {
    const beforeHyphen = prevCodePointAt(text, prev.start);
    return Boolean(beforeHyphen && isUnicodeAlphaNum(beforeHyphen.char));
  }
  return false;
}

function normalizeForBioLinkDetection(bio: string): string {
  const nfkc = bio.replace(BIO_INVISIBLE_CHARS, '').normalize('NFKC');
  return nfkc
    .replace(BIO_DOT_HOMOGLYPHS, '.')
    .replace(BIO_GLUED_MIDDLE_DOT, '$1.')
    .replace(BIO_OBFUSCATED_DOT, '.');
}

function hasBioPunycode(lower: string): boolean {
  BIO_PUNYCODE_REGEX.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = BIO_PUNYCODE_REGEX.exec(lower)) !== null) {
    if (!hasPrecedingDomainContinuation(lower, match.index)) {
      return true;
    }
  }
  return false;
}

function hasBioIPv4(text: string): boolean {
  BIO_IPV4_REGEX.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = BIO_IPV4_REGEX.exec(text)) !== null) {
    const start = match.index;
    const end = start + match[0].length;
    if (start > 0 && (isAsciiAlphaNum(text[start - 1]) || text[start - 1] === '.')) {
      continue;
    }
    if (end < text.length && (isAsciiAlphaNum(text[end]) || text[end] === '.')) {
      continue;
    }
    const octets = [match[1], match[2], match[3], match[4]].map((s) => Number(s));
    if (octets.every((n) => Number.isInteger(n) && n >= 0 && n <= 255)) {
      return true;
    }
  }
  return false;
}

function hasBioSpokenDomain(lower: string): boolean {
  BIO_SPOKEN_DOT_REGEX.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = BIO_SPOKEN_DOT_REGEX.exec(lower)) !== null) {
    const start = match.index;
    const end = start + match[0].length;
    if (hasPrecedingDomainContinuation(lower, start)) {
      continue;
    }
    if (isUnicodeAlphaNum(nextCodePointAt(lower, end))) {
      continue;
    }
    if (BIO_BLOCKED_TLDS.has(match[2])) {
      return true;
    }
  }
  return false;
}

function hasBioBareDomain(lower: string): boolean {
  BIO_DOMAIN_CANDIDATE_REGEX.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = BIO_DOMAIN_CANDIDATE_REGEX.exec(lower)) !== null) {
    const start = match.index;
    const end = start + match[0].length;
    if (hasPrecedingDomainContinuation(lower, start)) {
      continue;
    }

    const tld = match[2];
    const hasSlash = Boolean(match[3] && match[3].length > 0);

    if (!hasSlash && isUnicodeAlphaNum(nextCodePointAt(lower, end))) {
      continue;
    }

    if (BIO_BLOCKED_TLDS.has(tld)) {
      return true;
    }

    if (hasSlash && !BIO_CODE_FILE_EXTENSIONS.has(tld)) {
      return true;
    }
  }
  return false;
}

/**
 * Returns true if a bio contains any URL, scheme, www prefix, punycode, IPv4,
 * bare domain, or obfuscated dot domain (matching server `gizmoduck.ValidateBio`).
 */
export function containsBioLink(bio: string): boolean {
  if (!bio) return false;
  const cleaned = normalizeForBioLinkDetection(bio);
  if (!cleaned) return false;

  if (BIO_SCHEME_REGEX.test(cleaned) || BIO_WWW_REGEX.test(cleaned)) {
    return true;
  }

  if (hasBioIPv4(cleaned)) {
    return true;
  }

  const lower = cleaned.toLowerCase();
  if (hasBioPunycode(lower) || hasBioSpokenDomain(lower)) {
    return true;
  }

  return hasBioBareDomain(lower);
}

/**
 * Formats a URL for compact X-style display: strips protocol and www., truncates at 30 chars.
 */
function formatUrlDisplay(rawUrl: string): string {
  const stripped = rawUrl.replace(/^https?:\/\/(?:www\.)?/i, '').replace(/\/$/, '');
  if (stripped.length <= 30) {
    return stripped;
  }
  return `${stripped.slice(0, 29)}\u2026`;
}

/**
 * Strips trailing sentence punctuation from a matched URL while keeping balanced parentheses.
 */
function trimTrailingUrlPunctuation(raw: string): { url: string; trailing: string } {
  let url = raw;
  let trailing = '';

  while (url.length > 0) {
    const last = url[url.length - 1];
    if (last === ')') {
      const opens = (url.match(/\(/g) || []).length;
      const closes = (url.match(/\)/g) || []).length;
      if (closes > opens) {
        url = url.slice(0, -1);
        trailing = last + trailing;
        continue;
      }
      break;
    }
    if (/[.,!?:;'"\]\u2026]/.test(last)) {
      url = url.slice(0, -1);
      trailing = last + trailing;
      continue;
    }
    break;
  }

  return { url, trailing };
}

// Matches URLs (aligned with internal/tweetypie/entities.go), @mentions (1-30 chars), or Unicode #hashtags (1-100 chars)
const POST_TOKEN_REGEX =
  /(https?:\/\/[^\s<>"{}|\\^[\]`]+|@[a-zA-Z0-9_]{1,30}|#[\p{L}\p{N}_]{1,100})/gu;
const BIO_TOKEN_REGEX = /(@[a-zA-Z0-9_]{1,30}|#[\p{L}\p{N}_]{1,100})/gu;

function pushTextSegment<T extends { type: string; value: string }>(
  segments: T[],
  text: string,
): void {
  if (!text) return;
  const prev = segments[segments.length - 1];
  if (prev && prev.type === 'text') {
    prev.value += text;
  } else {
    segments.push({ type: 'text', value: text } as T);
  }
}

/**
 * Tokenizes a post body into plain text, @mentions, #hashtags, and https?:// URLs.
 */
export function tokenizePostBody(text: string): TextSegment[] {
  if (!text) return [];
  const segments: TextSegment[] = [];
  let lastIndex = 0;

  POST_TOKEN_REGEX.lastIndex = 0;
  let match: RegExpExecArray | null;

  while ((match = POST_TOKEN_REGEX.exec(text)) !== null) {
    const matchStart = match.index;
    const raw = match[0];

    if (matchStart > lastIndex) {
      pushTextSegment(segments, text.slice(lastIndex, matchStart));
    }

    if (raw.startsWith('http://') || raw.startsWith('https://')) {
      const { url, trailing } = trimTrailingUrlPunctuation(raw);
      if (url.length > 8) {
        segments.push({
          type: 'url',
          value: url,
          display: formatUrlDisplay(url),
        });
        if (trailing) {
          pushTextSegment(segments, trailing);
        }
      } else {
        pushTextSegment(segments, raw);
      }
    } else if (raw.startsWith('@')) {
      // Ensure @mention is not embedded inside an email or word
      const prev = prevCodePointAt(text, matchStart);
      if (prev && UNICODE_WORD_REGEX.test(prev.char)) {
        pushTextSegment(segments, raw);
      } else {
        segments.push({ type: 'mention', value: raw.slice(1) });
      }
    } else if (raw.startsWith('#')) {
      const prev = prevCodePointAt(text, matchStart);
      const tag = raw.slice(1);
      if (
        (prev && (UNICODE_WORD_REGEX.test(prev.char) || prev.char === '#')) ||
        !UNICODE_ALNUM_REGEX.test(tag)
      ) {
        pushTextSegment(segments, raw);
      } else {
        segments.push({ type: 'hashtag', value: tag });
      }
    }

    lastIndex = matchStart + raw.length;
  }

  if (lastIndex < text.length) {
    pushTextSegment(segments, text.slice(lastIndex));
  }

  return segments;
}

/**
 * Tokenizes a user bio into plain text, @mentions, and #hashtags ONLY.
 * NEVER linkifies URLs (Prime Directive: zero bio links).
 */
export function tokenizeBio(text: string): BioSegment[] {
  if (!text) return [];
  const segments: BioSegment[] = [];
  let lastIndex = 0;

  BIO_TOKEN_REGEX.lastIndex = 0;
  let match: RegExpExecArray | null;

  while ((match = BIO_TOKEN_REGEX.exec(text)) !== null) {
    const matchStart = match.index;
    const raw = match[0];

    if (matchStart > lastIndex) {
      pushTextSegment(segments, text.slice(lastIndex, matchStart));
    }

    const prev = prevCodePointAt(text, matchStart);
    if (raw.startsWith('@')) {
      if (prev && UNICODE_WORD_REGEX.test(prev.char)) {
        pushTextSegment(segments, raw);
      } else {
        segments.push({ type: 'mention', value: raw.slice(1) });
      }
    } else if (raw.startsWith('#')) {
      const tag = raw.slice(1);
      if (
        (prev && (UNICODE_WORD_REGEX.test(prev.char) || prev.char === '#')) ||
        !UNICODE_ALNUM_REGEX.test(tag)
      ) {
        pushTextSegment(segments, raw);
      } else {
        segments.push({ type: 'hashtag', value: tag });
      }
    }

    lastIndex = matchStart + raw.length;
  }

  if (lastIndex < text.length) {
    pushTextSegment(segments, text.slice(lastIndex));
  }

  return segments;
}

const SHORT_MONTHS = [
  'Jan',
  'Feb',
  'Mar',
  'Apr',
  'May',
  'Jun',
  'Jul',
  'Aug',
  'Sep',
  'Oct',
  'Nov',
  'Dec',
] as const;

const LONG_MONTHS = [
  'January',
  'February',
  'March',
  'April',
  'May',
  'June',
  'July',
  'August',
  'September',
  'October',
  'November',
  'December',
] as const;

/**
 * Formats an ISO timestamp into X-style relative time:
 * "now", "12s", "5m", "3h", "Dec 23", or "Dec 23, 2025".
 */
export function formatRelativeTime(iso: string, now: Date = new Date()): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';

  const diffSeconds = Math.floor((now.getTime() - date.getTime()) / 1000);

  if (diffSeconds < 5) return 'now';
  if (diffSeconds < 60) return `${diffSeconds}s`;

  const diffMinutes = Math.floor(diffSeconds / 60);
  if (diffMinutes < 60) return `${diffMinutes}m`;

  const diffHours = Math.floor(diffMinutes / 60);
  if (diffHours < 24) return `${diffHours}h`;

  const month = SHORT_MONTHS[date.getMonth()];
  const day = date.getDate();

  if (date.getFullYear() === now.getFullYear()) {
    return `${month} ${day}`;
  }
  return `${month} ${day}, ${date.getFullYear()}`;
}

/**
 * Formats an ISO timestamp into X-style exact detail time:
 * "3:42 PM · Dec 23, 2026"
 */
export function formatExactTime(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';

  const rawHours = date.getHours();
  const period = rawHours >= 12 ? 'PM' : 'AM';
  const hours = rawHours % 12 || 12;
  const minutes = String(date.getMinutes()).padStart(2, '0');
  const month = SHORT_MONTHS[date.getMonth()];
  const day = date.getDate();
  const year = date.getFullYear();

  return `${hours}:${minutes} ${period} \u00B7 ${month} ${day}, ${year}`;
}

/**
 * Formats a user creation ISO timestamp for profile headers:
 * "Joined December 2026"
 */
export function formatJoinedDate(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';
  return `Joined ${LONG_MONTHS[date.getMonth()]} ${date.getFullYear()}`;
}

/**
 * Compact X-style count formatting ("1.2K", "4.5M", "1.1B").
 * Hides 0 (returns "") by default for clean action bars; pass { showZero: true } to render "0".
 */
export function formatCount(
  n: number,
  options?: { showZero?: boolean },
): string {
  if (!Number.isFinite(n) || n <= 0) {
    return options?.showZero ? '0' : '';
  }

  const value = Math.floor(n);
  if (value < 1000) {
    return String(value);
  }
  if (value < 1_000_000) {
    const k = Math.floor((value / 1000) * 10) / 10;
    return `${Number.isInteger(k) ? k.toFixed(0) : k.toFixed(1)}K`;
  }
  if (value < 1_000_000_000) {
    const m = Math.floor((value / 1_000_000) * 10) / 10;
    return `${Number.isInteger(m) ? m.toFixed(0) : m.toFixed(1)}M`;
  }
  const b = Math.floor((value / 1_000_000_000) * 10) / 10;
  return `${Number.isInteger(b) ? b.toFixed(0) : b.toFixed(1)}B`;
}

/**
 * Full comma-delimited count for thread detail strips (e.g. "1,420").
 */
export function formatFullCount(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '0';
  return Math.floor(n).toLocaleString('en-US');
}

/* ============================================================================
 * Deterministic Local SVG Avatars & Geometric Banners (Zero External URLs)
 * ============================================================================ */

function fnv1aHash(input: string): number {
  let hash = 2166136261;
  for (let i = 0; i < input.length; i += 1) {
    hash ^= input.charCodeAt(i);
    hash = Math.imul(hash, 16777619);
  }
  return hash >>> 0;
}

const AVATAR_PALETTES: ReadonlyArray<readonly [string, string]> = [
  ['#1D9BF0', '#0C5EA8'], // Signal Blue
  ['#00BA7C', '#00734D'], // Emerald
  ['#7856FF', '#492BB8'], // Indigo Violet
  ['#F91880', '#A30B52'], // Magenta Rose
  ['#FF7A00', '#B34F00'], // Amber Orange
  ['#0EA5E9', '#0369A1'], // Sky Cyan
  ['#10B981', '#047857'], // Jade
  ['#8B5CF6', '#5B21B6'], // Royal Purple
  ['#EF4444', '#991B1B'], // Crimson
  ['#14B8A6', '#0F766E'], // Teal
  ['#D97706', '#92400E'], // Ochre
  ['#6366F1', '#3730A3'], // Periwinkle
];

function extractInitials(handle: string, displayName: string): string {
  const source = (displayName || handle || '?').trim();
  const words = source.split(/[\s_-]+/).filter(Boolean);

  if (words.length >= 2) {
    const first = Array.from(words[0])[0] ?? '';
    const second = Array.from(words[1])[0] ?? '';
    return (first + second).toUpperCase();
  }

  const chars = Array.from(source.replace(/^@+/, ''));
  return chars.slice(0, 2).join('').toUpperCase() || '?';
}

function escapeXml(str: string): string {
  return str
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

const avatarCache = new Map<string, string>();

/**
 * Generates a deterministic, crisp local SVG data URI avatar with high-contrast initials.
 * Cached in memory for 60fps virtualized list rendering. Zero external URLs.
 */
export function generateAvatarDataUri(handle: string, displayName: string = ''): string {
  const key = `${handle.toLowerCase()}|${displayName}`;
  const cached = avatarCache.get(key);
  if (cached) return cached;

  const hash = fnv1aHash(handle.toLowerCase() || displayName || 'tersewire');
  const [c1, c2] = AVATAR_PALETTES[hash % AVATAR_PALETTES.length];
  const initials = escapeXml(extractInitials(handle, displayName));
  const angle = (hash % 4) * 90 + 135;
  const fontSize = initials.length > 1 ? 34 : 40;

  const svg = [
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" width="96" height="96">`,
    `<defs><linearGradient id="g" gradientTransform="rotate(${angle} 0.5 0.5)">`,
    `<stop offset="0%" stop-color="${c1}"/><stop offset="100%" stop-color="${c2}"/>`,
    `</linearGradient></defs>`,
    `<rect width="96" height="96" fill="url(#g)"/>`,
    `<circle cx="78" cy="18" r="34" fill="#ffffff" fill-opacity="0.09"/>`,
    `<circle cx="16" cy="84" r="26" fill="#000000" fill-opacity="0.14"/>`,
    `<text x="50%" y="52%" dominant-baseline="central" text-anchor="middle" `,
    `fill="#FFFFFF" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Roboto,Helvetica,Arial,sans-serif" `,
    `font-size="${fontSize}" font-weight="700" letter-spacing="-0.5">${initials}</text>`,
    `</svg>`,
  ].join('');

  const uri = `data:image/svg+xml;utf8,${encodeURIComponent(svg)}`;
  if (avatarCache.size > 500) {
    avatarCache.clear();
  }
  avatarCache.set(key, uri);
  return uri;
}

const BANNER_ACCENTS: ReadonlyArray<readonly [string, string, string]> = [
  ['#0B192C', '#122E4A', 'rgba(29, 155, 240, 0.24)'],
  ['#0B1F1A', '#103B2F', 'rgba(0, 186, 124, 0.22)'],
  ['#16112B', '#271E4F', 'rgba(120, 86, 255, 0.24)'],
  ['#240E1A', '#42162E', 'rgba(249, 24, 128, 0.22)'],
  ['#24160B', '#452811', 'rgba(255, 122, 0, 0.22)'],
  ['#111820', '#1E293B', 'rgba(56, 189, 248, 0.20)'],
  ['#18181B', '#27272A', 'rgba(161, 161, 170, 0.18)'],
  ['#0F1E22', '#173840', 'rgba(20, 184, 166, 0.22)'],
];

/**
 * Generates a deterministic, subtle geometric CSS background string for profiles
 * without a custom banner image. Zero external URLs.
 */
export function generateBannerStyle(handle: string): string {
  const hash = fnv1aHash((handle || 'tersewire').toLowerCase());
  const [base1, base2, glow] = BANNER_ACCENTS[hash % BANNER_ACCENTS.length];
  const angle = 115 + (hash % 50);
  const posX = 20 + (hash % 60);
  const posY = 25 + ((hash >> 4) % 50);

  return [
    `radial-gradient(circle at ${posX}% ${posY}%, ${glow} 0%, transparent 58%)`,
    `repeating-linear-gradient(${angle}deg, rgba(255, 255, 255, 0.03) 0px, rgba(255, 255, 255, 0.03) 1px, transparent 1px, transparent 22px)`,
    `linear-gradient(135deg, ${base1} 0%, ${base2} 100%)`,
  ].join(', ');
}
