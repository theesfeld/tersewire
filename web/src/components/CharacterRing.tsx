export interface CharacterRingProps {
  /** Current Unicode grapheme count of the composer text. */
  count: number;
  /** Maximum allowed graphemes (from server config, e.g. 256 or 512). */
  max: number;
  className?: string;
}

const VIEWBOX_SIZE = 32;
const CENTER = VIEWBOX_SIZE / 2;
const RADIUS = 13;
const CIRCUMFERENCE = 2 * Math.PI * RADIUS;

/**
 * Pixel-accurate X-style animated SVG circular progress ring for post composers.
 * - count === 0: hidden
 * - remaining > 20: 20px ring with --accent progress arc
 * - 1 <= remaining <= 20: smoothly expands to 30px --warning (#FFD400) ring + remaining number
 * - -9 <= remaining <= 0: 30px --danger (#F4212E) ring + red remaining number
 * - remaining <= -10: hides ring, renders bold red negative count
 */
export function CharacterRing({ count, max, className = '' }: CharacterRingProps) {
  if (count <= 0) {
    return null;
  }

  const safeMax = Math.max(max, 1);
  const remaining = safeMax - count;
  const progress = Math.min(Math.max(count / safeMax, 0), 1);

  const isWarning = remaining <= 20 && remaining >= 1;
  const isDangerRing = remaining <= 0 && remaining >= -9;
  const isOverflowTextOnly = remaining <= -10;
  const isExpanded = isWarning || isDangerRing;

  const ariaLabel =
    remaining >= 0
      ? `${remaining} characters remaining`
      : `${Math.abs(remaining)} characters over limit`;

  if (isOverflowTextOnly) {
    return (
      <div
        role="status"
        aria-live="polite"
        aria-label={ariaLabel}
        className={`tw-nums inline-flex h-[30px] min-w-[30px] items-center justify-center px-1 text-[13px] font-bold leading-none text-[var(--danger)] ${className}`}
      >
        {remaining}
      </div>
    );
  }

  const ringPx = isExpanded ? 30 : 20;
  const strokeWidth = isExpanded ? 2.2 : 3;
  const strokeColor = isDangerRing
    ? 'var(--danger)'
    : isWarning
      ? 'var(--warning)'
      : 'var(--accent)';
  const dashOffset = CIRCUMFERENCE * (1 - progress);

  return (
    <div
      role="status"
      aria-live={isExpanded ? 'polite' : 'off'}
      aria-label={ariaLabel}
      className={`relative inline-flex h-[30px] w-[30px] items-center justify-center ${className}`}
    >
      <svg
        width={ringPx}
        height={ringPx}
        viewBox={`0 0 ${VIEWBOX_SIZE} ${VIEWBOX_SIZE}`}
        aria-hidden="true"
        className="overflow-visible transition-[width,height] duration-150 ease-out"
      >
        <circle
          cx={CENTER}
          cy={CENTER}
          r={RADIUS}
          fill="none"
          stroke="var(--border-primary)"
          strokeWidth={strokeWidth}
        />
        <circle
          cx={CENTER}
          cy={CENTER}
          r={RADIUS}
          fill="none"
          stroke={strokeColor}
          strokeWidth={strokeWidth}
          strokeDasharray={CIRCUMFERENCE}
          strokeDashoffset={dashOffset}
          strokeLinecap="round"
          transform={`rotate(-90 ${CENTER} ${CENTER})`}
          className="transition-[stroke-dashoffset,stroke] duration-100 ease-out"
        />
      </svg>

      {isExpanded && (
        <span
          aria-hidden="true"
          className={`tw-nums pointer-events-none absolute inset-0 flex items-center justify-center text-[12px] font-medium leading-none ${
            isDangerRing ? 'font-bold text-[var(--danger)]' : 'text-[var(--text-secondary)]'
          }`}
        >
          {remaining}
        </span>
      )}
    </div>
  );
}
