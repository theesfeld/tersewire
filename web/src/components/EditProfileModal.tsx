import {
  useEffect,
  useId,
  useRef,
  useState,
  type ChangeEvent,
  type FormEvent,
} from 'react';
import { createPortal } from 'react-dom';
import { api, isAPIError } from '../api/client';
import { resolveAssetUrl } from '../lib/basePath';
import { containsBioLink, countGraphemes, generateBannerStyle } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { User } from '../types/api';
import { Avatar } from './Avatar';
import { AlertCircleIcon, CameraIcon, CloseIcon } from './Icons';

export interface EditProfileModalProps {
  open: boolean;
  user: User;
  onClose: () => void;
  onSaved?: (user: User) => void;
}

const MAX_DISPLAY_NAME = 50;
const DEFAULT_MAX_BIO = 160;
const MAX_LOCATION = 50;
const ACCEPTED_IMAGE_TYPES = 'image/jpeg,image/png,image/gif,image/webp';

/**
 * X-exact Edit Profile Modal (600px max-width, full-screen on <688px):
 * - Banner preview + camera upload overlay (api.uploadMedia) + clear button
 * - Overlapping 112px Avatar preview + camera upload overlay (api.uploadMedia)
 * - Display Name (max 50), Bio (dynamic config.max_bio_chars with REAL-TIME containsBioLink validation), Location (max 50)
 * - STRICTLY ZERO Website/URL input field anywhere (Anti-Bloat Invariant #4)
 */
export function EditProfileModal({ open, user, onClose, onSaved }: EditProfileModalProps) {
  const configMaxBio = useAppStore((s) => s.config.max_bio_chars);
  const currentUser = useAppStore((s) => s.currentUser);
  const setCurrentUser = useAppStore((s) => s.setCurrentUser);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const addToast = useAppStore((s) => s.addToast);

  const maxBio = configMaxBio > 0 ? configMaxBio : DEFAULT_MAX_BIO;

  const [displayName, setDisplayName] = useState(user.display_name);
  const [bio, setBio] = useState(user.bio);
  const [location, setLocation] = useState(user.location);
  const [avatarUrl, setAvatarUrl] = useState(user.avatar_url);
  const [bannerUrl, setBannerUrl] = useState(user.banner_url);

  const [uploadingBanner, setUploadingBanner] = useState(false);
  const [uploadingAvatar, setUploadingAvatar] = useState(false);
  const [saving, setSaving] = useState(false);
  const [bioServerError, setBioServerError] = useState<string | null>(null);
  const [generalError, setGeneralError] = useState<string | null>(null);

  const bannerInputRef = useRef<HTMLInputElement>(null);
  const avatarInputRef = useRef<HTMLInputElement>(null);
  const titleId = useId();
  const bioErrorId = useId();

  const wasOpenRef = useRef(false);

  // Re-hydrate local draft state only when modal transitions from closed -> open
  useEffect(() => {
    if (!open) {
      wasOpenRef.current = false;
      return;
    }
    if (wasOpenRef.current) return;
    wasOpenRef.current = true;
    setDisplayName(user.display_name);
    setBio(user.bio);
    setLocation(user.location);
    setAvatarUrl(user.avatar_url);
    setBannerUrl(user.banner_url);
    setUploadingBanner(false);
    setUploadingAvatar(false);
    setSaving(false);
    setBioServerError(null);
    setGeneralError(null);
  }, [open, user]);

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

  const trimmedName = displayName.trim();
  const nameLen = countGraphemes(trimmedName);
  const bioLen = countGraphemes(bio);
  const locationLen = countGraphemes(location);

  const nameEmpty = nameLen === 0;
  const nameTooLong = nameLen > MAX_DISPLAY_NAME;
  const bioHasLink = containsBioLink(bio);
  const bioTooLong = bioLen > maxBio;
  const locationTooLong = locationLen > MAX_LOCATION;

  const activeBioError = bioHasLink
    ? 'Links are not allowed in bios'
    : bioTooLong
      ? `Bio must be ${maxBio} characters or fewer`
      : bioServerError;

  const canSave =
    !saving &&
    !uploadingBanner &&
    !uploadingAvatar &&
    !nameEmpty &&
    !nameTooLong &&
    !bioHasLink &&
    !bioTooLong &&
    !locationTooLong;

  async function handleBannerFileChange(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (!file || !currentUser) return;

    const expectedUserId = currentUser.id;
    setGeneralError(null);
    setUploadingBanner(true);
    try {
      const { media } = await api.uploadMedia(file);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setBannerUrl(media.url);
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : 'Failed to upload banner image.';
      setGeneralError(msg);
      addToast(msg, 'error');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setUploadingBanner(false);
      }
    }
  }

  async function handleAvatarFileChange(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (!file || !currentUser) return;

    const expectedUserId = currentUser.id;
    setGeneralError(null);
    setUploadingAvatar(true);
    try {
      const { media } = await api.uploadMedia(file);
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      setAvatarUrl(media.url);
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : 'Failed to upload avatar image.';
      setGeneralError(msg);
      addToast(msg, 'error');
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setUploadingAvatar(false);
      }
    }
  }

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!canSave || !currentUser) return;

    const expectedUserId = currentUser.id;
    setSaving(true);
    setGeneralError(null);
    setBioServerError(null);

    try {
      const { user: updated } = await api.updateMe({
        display_name: trimmedName,
        bio: bio.trim(),
        location: location.trim(),
        avatar_url: avatarUrl,
        banner_url: bannerUrl,
      });

      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;

      setCurrentUser(updated);
      upsertUsers([updated]);
      addToast('Profile updated');
      onSaved?.(updated);
      onClose();
    } catch (err) {
      if (useAppStore.getState().currentUser?.id !== expectedUserId) return;
      if (isAPIError(err) && err.code === 'BIO_LINKS_FORBIDDEN') {
        setBioServerError(err.message || 'Links are not allowed in bios');
      } else if (isAPIError(err)) {
        setGeneralError(err.message || 'Could not update profile.');
      } else {
        setGeneralError('Could not update profile. Please try again.');
      }
    } finally {
      if (useAppStore.getState().currentUser?.id === expectedUserId) {
        setSaving(false);
      }
    }
  }

  return createPortal(
    <div
      role="dialog"
      aria-modal="true"
      aria-labelledby={titleId}
      onClick={onClose}
      className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4 max-[687px]:p-0"
    >
      <form
        onSubmit={handleSubmit}
        noValidate
        onClick={(event) => event.stopPropagation()}
        className="flex max-h-[90dvh] w-full max-w-[600px] flex-col overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)] max-[687px]:h-[100dvh] max-[687px]:max-h-[100dvh] max-[687px]:max-w-none max-[687px]:rounded-none max-[687px]:border-0"
      >
        {/* Sticky 53px Header */}
        <div className="flex h-[53px] shrink-0 items-center justify-between border-b border-[var(--border-primary)] px-4">
          <div className="flex items-center gap-5">
            <button
              type="button"
              onClick={onClose}
              aria-label="Close edit profile"
              className="flex h-[34px] w-[34px] items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)]"
            >
              <CloseIcon size={20} />
            </button>
            <h2
              id={titleId}
              className="m-0 text-[20px] font-bold leading-6 text-[var(--text-primary)]"
            >
              Edit profile
            </h2>
          </div>

          <button
            type="submit"
            disabled={!canSave}
            className="h-[32px] rounded-full border-0 bg-[var(--btn-inverted-bg)] px-4 text-[14px] font-bold leading-none text-[var(--btn-inverted-text)] transition-colors hover:bg-[var(--btn-inverted-hover)] disabled:pointer-events-none disabled:opacity-50"
          >
            {saving ? 'Saving…' : 'Save'}
          </button>
        </div>

        {/* Scrollable Body */}
        <div className="overflow-y-auto pb-8">
          {/* Banner Preview + Upload Overlay */}
          <div
            style={bannerUrl ? undefined : { background: generateBannerStyle(user.handle) }}
            className="relative h-[200px] w-full overflow-hidden bg-[var(--bg-tertiary)] max-[687px]:aspect-[3/1] max-[687px]:h-auto"
          >
            {bannerUrl && (
              <img
                src={resolveAssetUrl(bannerUrl)}
                alt="Profile banner preview"
                className="block h-full w-full object-cover"
              />
            )}

            <div className="absolute inset-0 flex items-center justify-center gap-4 bg-black/30">
              <button
                type="button"
                disabled={uploadingBanner}
                onClick={() => bannerInputRef.current?.click()}
                aria-label="Upload banner photo"
                title="Add photo"
                className="flex h-[44px] w-[44px] items-center justify-center rounded-full border-0 bg-[rgba(15,20,25,0.75)] text-white transition-colors hover:bg-[rgba(39,44,48,0.85)] disabled:opacity-60"
              >
                <CameraIcon size={22} />
              </button>

              {bannerUrl && (
                <button
                  type="button"
                  disabled={uploadingBanner}
                  onClick={() => setBannerUrl('')}
                  aria-label="Remove banner photo"
                  title="Remove banner"
                  className="flex h-[44px] w-[44px] items-center justify-center rounded-full border-0 bg-[rgba(15,20,25,0.75)] text-white transition-colors hover:bg-[rgba(39,44,48,0.85)] disabled:opacity-60"
                >
                  <CloseIcon size={20} />
                </button>
              )}
            </div>

            {uploadingBanner && (
              <div className="absolute bottom-2 right-3 rounded-full bg-black/75 px-2.5 py-1 text-[12px] font-semibold text-white">
                Uploading banner…
              </div>
            )}

            <input
              ref={bannerInputRef}
              type="file"
              accept={ACCEPTED_IMAGE_TYPES}
              onChange={(event) => void handleBannerFileChange(event)}
              className="hidden"
            />
          </div>

          {/* Overlapping Avatar Preview + Upload Overlay */}
          <div className="flex items-end justify-between px-4">
            <div className="relative -mt-[56px] inline-flex">
              <Avatar
                user={user}
                src={avatarUrl}
                size={112}
                ring
                hoverOverlay={false}
              />

              <div className="absolute inset-[4px] flex items-center justify-center rounded-full bg-black/30">
                <button
                  type="button"
                  disabled={uploadingAvatar}
                  onClick={() => avatarInputRef.current?.click()}
                  aria-label="Upload avatar photo"
                  title="Change avatar"
                  className="flex h-[42px] w-[42px] items-center justify-center rounded-full border-0 bg-[rgba(15,20,25,0.75)] text-white transition-colors hover:bg-[rgba(39,44,48,0.85)] disabled:opacity-60"
                >
                  <CameraIcon size={20} />
                </button>
              </div>

              <input
                ref={avatarInputRef}
                type="file"
                accept={ACCEPTED_IMAGE_TYPES}
                onChange={(event) => void handleAvatarFileChange(event)}
                className="hidden"
              />
            </div>

            {avatarUrl && (
              <button
                type="button"
                disabled={uploadingAvatar}
                onClick={() => setAvatarUrl('')}
                className="mb-1 rounded-full border border-[var(--border-subtle)] bg-transparent px-3 py-1 text-[13px] font-semibold text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
              >
                Reset avatar
              </button>
            )}
          </div>

          {uploadingAvatar && (
            <p className="mb-0 mt-2 px-4 text-[13px] text-[var(--text-secondary)]">
              Uploading avatar…
            </p>
          )}

          {/* Form Fields (Display Name, Bio, Location — ZERO Website/URL field) */}
          <div className="mt-5 flex flex-col gap-5 px-4">
            {generalError && (
              <div
                role="alert"
                className="flex items-start gap-2.5 rounded-[12px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3.5 py-3 text-[14px] leading-5 text-[var(--danger)]"
              >
                <AlertCircleIcon size={18} className="mt-0.5 shrink-0" />
                <span>{generalError}</span>
              </div>
            )}

            {/* Display Name */}
            <div>
              <div
                className={`rounded-[4px] border px-3 py-2 transition-colors ${
                  nameEmpty || nameTooLong
                    ? 'border-[var(--danger)]'
                    : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                }`}
              >
                <div className="flex items-center justify-between text-[12px] leading-4">
                  <label
                    htmlFor="tw-edit-display-name"
                    className={
                      nameEmpty || nameTooLong
                        ? 'text-[var(--danger)]'
                        : 'text-[var(--text-secondary)]'
                    }
                  >
                    Name
                  </label>
                  <span
                    className={`tw-nums ${
                      nameTooLong ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {nameLen} / {MAX_DISPLAY_NAME}
                  </span>
                </div>
                <input
                  id="tw-edit-display-name"
                  type="text"
                  value={displayName}
                  onChange={(event) => {
                    setDisplayName(event.target.value);
                    if (generalError) setGeneralError(null);
                  }}
                  maxLength={MAX_DISPLAY_NAME + 10}
                  required
                  className="mt-0.5 w-full border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none"
                />
              </div>
              {nameEmpty && (
                <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                  Name can&apos;t be blank
                </p>
              )}
              {nameTooLong && (
                <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                  Name must be {MAX_DISPLAY_NAME} characters or fewer
                </p>
              )}
            </div>

            {/* Bio with Real-Time No-Links Enforcement */}
            <div>
              <div
                className={`rounded-[4px] border px-3 py-2 transition-colors ${
                  activeBioError
                    ? 'border-[var(--danger)]'
                    : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                }`}
              >
                <div className="flex items-center justify-between text-[12px] leading-4">
                  <label
                    htmlFor="tw-edit-bio"
                    className={
                      activeBioError ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                    }
                  >
                    Bio
                  </label>
                  <span
                    className={`tw-nums ${
                      bioTooLong ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {bioLen} / {maxBio}
                  </span>
                </div>
                <textarea
                  id="tw-edit-bio"
                  rows={3}
                  value={bio}
                  aria-invalid={Boolean(activeBioError)}
                  aria-describedby={activeBioError ? bioErrorId : undefined}
                  onChange={(event) => {
                    setBio(event.target.value);
                    if (bioServerError) setBioServerError(null);
                    if (generalError) setGeneralError(null);
                  }}
                  placeholder="Tell people about yourself (no links)"
                  className="mt-0.5 w-full resize-none border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                />
              </div>

              {activeBioError ? (
                <p
                  id={bioErrorId}
                  role="alert"
                  className="mb-0 mt-1.5 flex items-center gap-1.5 text-[13px] font-medium text-[var(--danger)]"
                >
                  <AlertCircleIcon size={15} className="shrink-0" />
                  <span>{activeBioError}</span>
                </p>
              ) : (
                <p className="mb-0 mt-1 text-[12px] leading-4 text-[var(--text-secondary)]">
                  @mentions and #hashtags are allowed. Links and URLs are not permitted in bios.
                </p>
              )}
            </div>

            {/* Location */}
            <div>
              <div
                className={`rounded-[4px] border px-3 py-2 transition-colors ${
                  locationTooLong
                    ? 'border-[var(--danger)]'
                    : 'border-[var(--border-subtle)] focus-within:border-[var(--accent)]'
                }`}
              >
                <div className="flex items-center justify-between text-[12px] leading-4">
                  <label
                    htmlFor="tw-edit-location"
                    className={
                      locationTooLong ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                    }
                  >
                    Location
                  </label>
                  <span
                    className={`tw-nums ${
                      locationTooLong ? 'text-[var(--danger)]' : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {locationLen} / {MAX_LOCATION}
                  </span>
                </div>
                <input
                  id="tw-edit-location"
                  type="text"
                  value={location}
                  onChange={(event) => {
                    setLocation(event.target.value);
                    if (generalError) setGeneralError(null);
                  }}
                  maxLength={MAX_LOCATION + 10}
                  placeholder="City, region, or wherever you are"
                  className="mt-0.5 w-full border-0 bg-transparent text-[16px] leading-6 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]/60"
                />
              </div>
              {locationTooLong && (
                <p role="alert" className="mb-0 mt-1 text-[13px] text-[var(--danger)]">
                  Location must be {MAX_LOCATION} characters or fewer
                </p>
              )}
            </div>
          </div>
        </div>
      </form>
    </div>,
    document.body,
  );
}
