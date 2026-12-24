import { resolveAssetUrl } from '../lib/basePath';
import { useAppStore } from '../store/useAppStore';

export interface BrandMarkProps {
  size?: number;
  className?: string;
  alt?: string;
}

export interface BrandMascotProps {
  size?: number;
  className?: string;
  alt?: string;
}

export interface BrandHeroProps {
  className?: string;
  alt?: string;
}

/**
 * Tersewire Origami Swift-on-Wire Brand Mark.
 * Automatically switches between dark/dim and light variants based on active theme.
 */
export function BrandMark({ size = 28, className, alt = '' }: BrandMarkProps) {
  const theme = useAppStore((s) => s.theme);
  const src = resolveAssetUrl(
    theme === 'light' ? '/brand/logo-mark-light.png' : '/brand/logo-mark-dark.png',
  );

  return (
    <img
      src={src}
      alt={alt}
      aria-hidden={alt ? undefined : true}
      width={size}
      height={size}
      draggable={false}
      decoding="async"
      className={['aspect-square shrink-0 select-none object-contain', className]
        .filter(Boolean)
        .join(' ')}
    />
  );
}

/**
 * "Pip" the Wire Swift Mascot.
 * Renders the theme-aware mascot illustration inside a crisp framed container.
 */
export function BrandMascot({ size = 108, className, alt = '' }: BrandMascotProps) {
  const theme = useAppStore((s) => s.theme);
  const isLight = theme === 'light';
  const src = resolveAssetUrl(isLight ? '/brand/mascot-light.png' : '/brand/mascot-dark.png');

  return (
    <img
      src={src}
      alt={alt}
      aria-hidden={alt ? undefined : true}
      width={size}
      height={size}
      draggable={false}
      decoding="async"
      className={[
        'aspect-square shrink-0 select-none rounded-[20px] border border-[var(--border-primary)] object-contain',
        isLight ? 'bg-[#FFFFFF]' : 'bg-[#000000]',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    />
  );
}

/**
 * Tersewire Wide Brand Hero Banner (16:9).
 * Automatically adapts between dark/dim and light themes.
 */
export function BrandHero({ className, alt = 'Tersewire' }: BrandHeroProps) {
  const theme = useAppStore((s) => s.theme);
  const src = resolveAssetUrl(theme === 'light' ? '/brand/hero-light.png' : '/brand/hero-dark.png');

  return (
    <img
      src={src}
      alt={alt}
      aria-hidden={alt ? undefined : true}
      width={1280}
      height={720}
      draggable={false}
      decoding="async"
      className={[
        'block h-auto w-full select-none rounded-[16px] border border-[var(--border-primary)] object-cover',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
    />
  );
}
