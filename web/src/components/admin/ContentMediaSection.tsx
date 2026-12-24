import { useEffect, useState, type FormEvent } from 'react';
import { api, isAPIError } from '../../api/client';
import { useAppStore } from '../../store/useAppStore';
import type { InstanceSettings, ServerConfig } from '../../types/api';
import {
  AdminErrorBanner,
  AdminListField,
  AdminLockedNotice,
  AdminNumberField,
  AdminSaveBar,
  AdminSectionHeading,
  AdminToggleRow,
} from './AdminPrimitives';
import { formatListInput, parseListInput } from './adminUtils';

const CHAR_PRESETS = [140, 256, 280, 512] as const;

export interface ContentMediaSectionProps {
  settings: InstanceSettings;
  onSaved: (res: { settings: InstanceSettings; config: ServerConfig }) => void;
}

export function ContentMediaSection({ settings, onSaved }: ContentMediaSectionProps) {
  const addToast = useAppStore((s) => s.addToast);

  const [maxPostChars, setMaxPostChars] = useState(String(settings.max_post_chars || 256));
  const [maxBioChars, setMaxBioChars] = useState(String(settings.policies.max_bio_chars || 160));
  const [allowPostLinks, setAllowPostLinks] = useState(Boolean(settings.policies.allow_post_links));
  const [maxMediaPerPost, setMaxMediaPerPost] = useState(
    String(settings.policies.max_media_per_post ?? 4),
  );
  const [maxMediaSizeMB, setMaxMediaSizeMB] = useState(
    String(settings.policies.max_media_size_mb || 10),
  );
  const [allowJpeg, setAllowJpeg] = useState(Boolean(settings.policies.allow_jpeg));
  const [allowPng, setAllowPng] = useState(Boolean(settings.policies.allow_png));
  const [allowWebp, setAllowWebp] = useState(Boolean(settings.policies.allow_webp));
  const [allowGif, setAllowGif] = useState(Boolean(settings.policies.allow_gif));
  const [stripExif, setStripExif] = useState(Boolean(settings.policies.strip_exif));
  const [maxAltTextChars, setMaxAltTextChars] = useState(
    String(settings.policies.max_alt_text_chars ?? 1000),
  );
  const [maxHashtags, setMaxHashtags] = useState(
    String(settings.policies.max_hashtags_per_post ?? 10),
  );
  const [maxMentions, setMaxMentions] = useState(
    String(settings.policies.max_mentions_per_post ?? 10),
  );
  const [blockedKeywordsText, setBlockedKeywordsText] = useState(
    formatListInput(settings.policies.blocked_keywords),
  );
  const [blockedDomainsText, setBlockedDomainsText] = useState(
    formatListInput(settings.policies.blocked_post_domains),
  );

  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setMaxPostChars(String(settings.max_post_chars || 256));
    setMaxBioChars(String(settings.policies.max_bio_chars || 160));
    setAllowPostLinks(Boolean(settings.policies.allow_post_links));
    setMaxMediaPerPost(String(settings.policies.max_media_per_post ?? 4));
    setMaxMediaSizeMB(String(settings.policies.max_media_size_mb || 10));
    setAllowJpeg(Boolean(settings.policies.allow_jpeg));
    setAllowPng(Boolean(settings.policies.allow_png));
    setAllowWebp(Boolean(settings.policies.allow_webp));
    setAllowGif(Boolean(settings.policies.allow_gif));
    setStripExif(Boolean(settings.policies.strip_exif));
    setMaxAltTextChars(String(settings.policies.max_alt_text_chars ?? 1000));
    setMaxHashtags(String(settings.policies.max_hashtags_per_post ?? 10));
    setMaxMentions(String(settings.policies.max_mentions_per_post ?? 10));
    setBlockedKeywordsText(formatListInput(settings.policies.blocked_keywords));
    setBlockedDomainsText(formatListInput(settings.policies.blocked_post_domains));
  }, [settings]);

  const parsedPostChars = Number.parseInt(maxPostChars, 10);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving) return;

    const postChars = Number.parseInt(maxPostChars, 10);
    const bioChars = Number.parseInt(maxBioChars, 10);
    const mediaPerPost = Number.parseInt(maxMediaPerPost, 10);
    const uploadMB = Number.parseInt(maxMediaSizeMB, 10);
    const altChars = Number.parseInt(maxAltTextChars, 10);
    const hashtags = Number.parseInt(maxHashtags, 10);
    const mentions = Number.parseInt(maxMentions, 10);

    if (Number.isNaN(postChars) || postChars < 64 || postChars > 512) {
      setError('Post character limit must be between 64 and 512.');
      return;
    }
    if (Number.isNaN(bioChars) || bioChars < 1 || bioChars > 160) {
      setError('Max bio length must be between 1 and 160 characters.');
      return;
    }
    if (Number.isNaN(mediaPerPost) || mediaPerPost < 0 || mediaPerPost > 4) {
      setError('Max media per post must be between 0 and 4.');
      return;
    }
    if (Number.isNaN(uploadMB) || uploadMB < 1 || uploadMB > 25) {
      setError('Max upload size must be between 1 and 25 MB.');
      return;
    }
    if (Number.isNaN(altChars) || altChars < 0 || altChars > 1000) {
      setError('Max alt-text length must be between 0 and 1000.');
      return;
    }
    if (Number.isNaN(hashtags) || hashtags < 0 || hashtags > 50) {
      setError('Max hashtags per post must be between 0 and 50.');
      return;
    }
    if (Number.isNaN(mentions) || mentions < 0 || mentions > 50) {
      setError('Max mentions per post must be between 0 and 50.');
      return;
    }

    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) return;

    setSaving(true);
    setError(null);
    try {
      const res = await api.updateAdminSettings({
        max_post_chars: postChars,
        policies: {
          max_bio_chars: bioChars,
          allow_post_links: allowPostLinks,
          max_media_per_post: mediaPerPost,
          max_media_size_mb: uploadMB,
          allow_jpeg: allowJpeg,
          allow_png: allowPng,
          allow_webp: allowWebp,
          allow_gif: allowGif,
          strip_exif: stripExif,
          max_alt_text_chars: altChars,
          max_hashtags_per_post: hashtags,
          max_mentions_per_post: mentions,
          blocked_keywords: parseListInput(blockedKeywordsText),
          blocked_post_domains: parseListInput(blockedDomainsText),
        },
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      onSaved(res);
      addToast('Content & media policies saved');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setError(isAPIError(err) ? err.message : 'Could not save content & media policies.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSaving(false);
      }
    }
  }

  return (
    <form onSubmit={handleSubmit} noValidate className="flex flex-col gap-5 px-4 py-5">
      <AdminSectionHeading
        title="Content & Media"
        description="Control post length, media upload caps, image formats, EXIF stripping, entity limits, and content filters."
      />

      {error && <AdminErrorBanner message={error} />}

      <AdminLockedNotice
        title="Bio links: Strictly forbidden (core invariant)"
        detail="Profile bios reject URLs and domains at the database, API, and frontend layers. This cannot be disabled."
      />

      {/* Post Character Limit with 140 / 256 / 280 / 512 Presets */}
      <fieldset className="m-0 border-0 p-0">
        <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
          Post character limit (64–512 graphemes)
        </legend>
        <div className="flex flex-wrap items-center gap-2">
          {CHAR_PRESETS.map((preset) => {
            const selected = parsedPostChars === preset;
            return (
              <button
                key={preset}
                type="button"
                onClick={() => setMaxPostChars(String(preset))}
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
            <label htmlFor="tw-cm-chars" className="text-[13px] text-[var(--text-secondary)]">
              Custom:
            </label>
            <input
              id="tw-cm-chars"
              type="number"
              min={64}
              max={512}
              value={maxPostChars}
              onChange={(e) => setMaxPostChars(e.target.value)}
              className="tw-nums h-[36px] w-[86px] rounded-[8px] border border-[var(--border-subtle)] bg-transparent px-2.5 text-[14px] font-semibold text-[var(--text-primary)] outline-none focus:border-[var(--accent)]"
            />
          </div>
        </div>
      </fieldset>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
        <AdminNumberField
          id="tw-cm-bio"
          label="Max bio length"
          value={maxBioChars}
          onChange={setMaxBioChars}
          min={1}
          max={160}
          hint="1–160 characters"
        />
        <AdminNumberField
          id="tw-cm-media-count"
          label="Max media per post"
          value={maxMediaPerPost}
          onChange={setMaxMediaPerPost}
          min={0}
          max={4}
          hint="0 disables uploads; max 4"
        />
        <AdminNumberField
          id="tw-cm-upload-mb"
          label="Max upload size (MB)"
          value={maxMediaSizeMB}
          onChange={setMaxMediaSizeMB}
          min={1}
          max={25}
          hint="1–25 MB per file"
        />
      </div>

      {/* Allowed Media Formats */}
      <fieldset className="m-0 border-0 p-0">
        <legend className="mb-2 text-[13px] font-bold text-[var(--text-primary)]">
          Allowed image formats
        </legend>
        <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
          {[
            { id: 'tw-fmt-jpeg', label: 'JPEG', checked: allowJpeg, set: setAllowJpeg },
            { id: 'tw-fmt-png', label: 'PNG', checked: allowPng, set: setAllowPng },
            { id: 'tw-fmt-webp', label: 'WebP', checked: allowWebp, set: setAllowWebp },
            { id: 'tw-fmt-gif', label: 'GIF', checked: allowGif, set: setAllowGif },
          ].map((fmt) => (
            <label
              key={fmt.id}
              htmlFor={fmt.id}
              className="flex cursor-pointer items-center justify-between gap-2 rounded-[10px] border border-[var(--border-primary)] bg-[var(--bg-secondary)] px-3 py-2.5 text-[14px] font-bold text-[var(--text-primary)] hover:border-[var(--border-subtle)]"
            >
              <span>{fmt.label}</span>
              <input
                id={fmt.id}
                type="checkbox"
                checked={fmt.checked}
                onChange={(e) => fmt.set(e.target.checked)}
                className="h-4 w-4 accent-[var(--accent)]"
              />
            </label>
          ))}
        </div>
      </fieldset>

      <div className="flex flex-col gap-2.5">
        <AdminToggleRow
          id="tw-cm-post-links"
          title="Allow links in posts"
          description="Permit http/https links inside post bodies. Bio links remain strictly forbidden regardless."
          checked={allowPostLinks}
          onChange={setAllowPostLinks}
        />
        <AdminToggleRow
          id="tw-cm-exif"
          title="Strip EXIF & image metadata"
          description="Re-encode uploaded JPEG/PNG photos to remove camera GPS and device EXIF metadata."
          checked={stripExif}
          onChange={setStripExif}
        />
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
        <AdminNumberField
          id="tw-cm-alt"
          label="Max alt-text length"
          value={maxAltTextChars}
          onChange={setMaxAltTextChars}
          min={0}
          max={1000}
          hint="0–1000 characters"
        />
        <AdminNumberField
          id="tw-cm-hashtags"
          label="Max hashtags / post"
          value={maxHashtags}
          onChange={setMaxHashtags}
          min={0}
          max={50}
          hint="0 = unlimited"
        />
        <AdminNumberField
          id="tw-cm-mentions"
          label="Max mentions / post"
          value={maxMentions}
          onChange={setMaxMentions}
          min={0}
          max={50}
          hint="0 = unlimited"
        />
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <AdminListField
          id="tw-cm-keywords"
          label="Blocked keywords (comma or newline)"
          value={blockedKeywordsText}
          onChange={setBlockedKeywordsText}
          placeholder={'spam-phrase\nprohibited-term'}
          hint="Case-insensitive substring check on new posts."
        />
        <AdminListField
          id="tw-cm-domains"
          label="Blocked post domains (comma or newline)"
          value={blockedDomainsText}
          onChange={setBlockedDomainsText}
          placeholder={'spam.example\nphishing.test'}
          hint="Posts linking to these domains (or subdomains) are rejected."
        />
      </div>

      <AdminSaveBar saving={saving} label="Save content & media" />
    </form>
  );
}
