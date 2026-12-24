import type { SVGProps } from 'react';

/**
 * Tersewire Inline SVG Icon Suite
 *
 * 100% local inline SVGs — zero external icon packs, zero network fetches.
 * ZERO verification badges, ZERO checkmarks, ZERO Grok/Premium/Monetization/Analytics icons.
 */

export interface IconProps extends SVGProps<SVGSVGElement> {
  size?: number;
  active?: boolean;
}

function baseProps(size: number, props: SVGProps<SVGSVGElement>): SVGProps<SVGSVGElement> {
  const { width, height, ...rest } = props;
  return {
    width: width ?? size,
    height: height ?? size,
    viewBox: '0 0 24 24',
    fill: 'none',
    'aria-hidden': props['aria-label'] ? undefined : true,
    ...rest,
  };
}

/**
 * Tersewire Brand Mark
 * Two taut parallel horizontal wire rails bridged by twin diagonal signal bars.
 * Bold, minimal, monochrome geometric mark crisp on #000000, #15202B, and #FFFFFF.
 */
export function TersewireLogo({ size = 28, ...props }: IconProps) {
  const { width, height, ...rest } = props;
  return (
    <svg
      width={width ?? size}
      height={height ?? size}
      viewBox="0 0 32 32"
      fill="none"
      aria-hidden={props['aria-label'] ? undefined : true}
      {...rest}
    >
      <path
        d="M3 6.5h26v3.75H3V6.5Zm0 15.25h26v3.75H3v-3.75Zm9.75-11.5h3.9l-4.2 11.5h-3.9l4.2-11.5Zm6.8 0h3.9l-4.2 11.5h-3.9l4.2-11.5Z"
        fill="currentColor"
      />
    </svg>
  );
}

/* ============================================================================
 * Left Navigation Icons (26px standard, outline inactive / filled active)
 * ============================================================================ */

export function HomeIcon({ size = 26, active = false, ...props }: IconProps) {
  if (active) {
    return (
      <svg {...baseProps(size, props)}>
        <path
          d="M21.591 7.146L12.52 1.157c-.316-.21-.724-.21-1.04 0l-9.071 5.99c-.26.173-.409.456-.409.757v13.183c0 .502.418.913.929.913H9.14c.51 0 .929-.41.929-.913v-7.075h3.909v7.075c0 .502.417.913.928.913h6.165c.511 0 .929-.41.929-.913V7.904c0-.301-.158-.584-.408-.758Z"
          fill="currentColor"
        />
      </svg>
    );
  }
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M12 2.9 3.75 8.35V20.5h5.5v-6.75h5.5v6.75h5.5V8.35L12 2.9Z"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function ExploreIcon({ size = 26, active = false, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <circle
        cx="10.75"
        cy="10.75"
        r="7.25"
        stroke="currentColor"
        strokeWidth={active ? 2.75 : 2}
      />
      <path
        d="M16.2 16.2 21 21"
        stroke="currentColor"
        strokeWidth={active ? 2.75 : 2}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function NotificationsIcon({ size = 26, active = false, ...props }: IconProps) {
  if (active) {
    return (
      <svg {...baseProps(size, props)}>
        <path
          d="M12 2.25a6.75 6.75 0 0 0-6.75 6.75v3.52c0 .93-.35 1.83-.98 2.52L2.88 16.5a1 1 0 0 0 .74 1.67h16.76a1 1 0 0 0 .74-1.67l-1.39-1.46a3.67 3.67 0 0 1-.98-2.52V9A6.75 6.75 0 0 0 12 2.25Z"
          fill="currentColor"
        />
        <path
          d="M9.5 19.5a2.5 2.5 0 0 0 5 0h-5Z"
          fill="currentColor"
        />
      </svg>
    );
  }
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M18.25 12.6V9a6.25 6.25 0 1 0-12.5 0v3.6c0 1.04-.39 2.04-1.08 2.82L3.5 16.75h17l-1.17-1.33a4.25 4.25 0 0 1-1.08-2.82Z"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinejoin="round"
      />
      <path
        d="M9.5 19.25a2.5 2.5 0 0 0 5 0"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function BookmarksIcon({ size = 26, active = false, ...props }: IconProps) {
  if (active) {
    return (
      <svg {...baseProps(size, props)}>
        <path
          d="M5.5 3.75A1.75 1.75 0 0 1 7.25 2h9.5a1.75 1.75 0 0 1 1.75 1.75v17.34a.75.75 0 0 1-1.19.61L12 17.85l-5.31 3.85a.75.75 0 0 1-1.19-.61V3.75Z"
          fill="currentColor"
        />
      </svg>
    );
  }
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M6.25 3.75A1.25 1.25 0 0 1 7.5 2.5h9a1.25 1.25 0 0 1 1.25 1.25v16.6l-5.75-4.17-5.75 4.17V3.75Z"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function ProfileIcon({ size = 26, active = false, ...props }: IconProps) {
  if (active) {
    return (
      <svg {...baseProps(size, props)}>
        <circle cx="12" cy="7.25" r="4.25" fill="currentColor" />
        <path
          d="M4.25 20.25c0-3.87 3.47-6.75 7.75-6.75s7.75 2.88 7.75 6.75c0 .69-.56 1.25-1.25 1.25H5.5c-.69 0-1.25-.56-1.25-1.25Z"
          fill="currentColor"
        />
      </svg>
    );
  }
  return (
    <svg {...baseProps(size, props)}>
      <circle cx="12" cy="7.5" r="3.75" stroke="currentColor" strokeWidth={1.9} />
      <path
        d="M4.75 20.25c0-3.45 3.25-6 7.25-6s7.25 2.55 7.25 6"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function DisplayIcon({ size = 26, active = false, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M4 7h16M4 12h16M4 17h16"
        stroke="currentColor"
        strokeWidth={active ? 2.4 : 1.9}
        strokeLinecap="round"
      />
      <circle
        cx="9"
        cy="7"
        r="2.25"
        fill={active ? 'currentColor' : 'var(--bg-primary)'}
        stroke="currentColor"
        strokeWidth={1.9}
      />
      <circle
        cx="15.5"
        cy="12"
        r="2.25"
        fill={active ? 'currentColor' : 'var(--bg-primary)'}
        stroke="currentColor"
        strokeWidth={1.9}
      />
      <circle
        cx="10.5"
        cy="17"
        r="2.25"
        fill={active ? 'currentColor' : 'var(--bg-primary)'}
        stroke="currentColor"
        strokeWidth={1.9}
      />
    </svg>
  );
}

export function SettingsIcon({ size = 24, active = false, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <circle
        cx="12"
        cy="12"
        r="3"
        stroke="currentColor"
        strokeWidth={active ? 2.3 : 1.85}
      />
      <path
        d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.08a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.08a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"
        stroke="currentColor"
        strokeWidth={active ? 2.2 : 1.8}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

/* ============================================================================
 * Post Action Bar Icons (18.75px feed / 22px detail)
 * ============================================================================ */

export function ReplyIcon({ size = 19, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M1.751 10c0-4.42 3.584-8 8.005-8h4.366c4.49 0 8.129 3.64 8.129 8.13 0 2.96-1.607 5.68-4.196 7.11l-8.054 4.46v-3.69h-.067c-4.49.1-8.183-3.51-8.183-8.01Z"
        stroke="currentColor"
        strokeWidth={1.75}
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function RepostIcon({ size = 19, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M4.5 3.88 8.93 8.05H5.5v7.45c0 1.1.9 2 2 2H13v2H7.5a4 4 0 0 1-4-4V8.05H.07L4.5 3.88ZM16.5 6.5H11v-2h5.5a4 4 0 0 1 4 4v7.45h3.43l-4.43 4.17-4.43-4.17h3.43V8.5c0-1.1-.9-2-2-2Z"
        fill="currentColor"
      />
    </svg>
  );
}

export function LikeIcon({ size = 19, active = false, ...props }: IconProps) {
  if (active) {
    return (
      <svg {...baseProps(size, props)}>
        <path
          d="M20.884 13.19c-1.351 2.48-4.001 5.12-8.379 7.67l-.503.3-.504-.3c-4.379-2.55-7.029-5.19-8.382-7.67-1.36-2.5-1.41-4.86-.514-6.67.887-1.79 2.647-2.91 4.601-3.01 1.651-.09 3.368.56 4.798 2.01 1.429-1.45 3.146-2.1 4.796-2.01 1.954.1 3.714 1.22 4.601 3.01.896 1.81.846 4.17-.514 6.67Z"
          fill="currentColor"
        />
      </svg>
    );
  }
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M16.697 5.5c-1.222-.06-2.679.51-3.89 2.16l-.805 1.09-.806-1.09C9.984 6.01 8.526 5.44 7.304 5.5c-1.243.07-2.349.78-2.91 1.91-.552 1.12-.633 2.78.479 4.82 1.074 1.97 3.257 4.27 7.129 6.61 3.87-2.34 6.052-4.64 7.126-6.61 1.111-2.04 1.03-3.7.477-4.82-.561-1.13-1.666-1.84-2.908-1.91Z"
        stroke="currentColor"
        strokeWidth={1.75}
        strokeLinejoin="round"
      />
    </svg>
  );
}

/**
 * Plain Read-Only View Counter Icon (3 vertical bars).
 * Strictly read-only indicator — never opens an analytics modal.
 */
export function ViewsIcon({ size = 19, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M8.75 21V3h2v18h-2ZM18 21V8.5h2V21h-2ZM4 21l.004-10h2L6 21H4Zm9.248 0v-7h2v7h-2Z"
        fill="currentColor"
      />
    </svg>
  );
}

export function BookmarkIcon({ size = 19, active = false, ...props }: IconProps) {
  return <BookmarksIcon size={size} active={active} {...props} />;
}

export function ShareIcon({ size = 19, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M12 3.25v11.5m0-11.5-4.25 4.25M12 3.25l4.25 4.25M4.5 14.25v4a2 2 0 0 0 2 2h11a2 2 0 0 0 2-2v-4"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function QuoteIcon({ size = 19, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M14.23 2.854c.98-.977 2.56-.977 3.54 0l3.38 3.378c.97.977.97 2.559 0 3.536L9.91 21H3v-6.914L14.23 2.854Z"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinejoin="round"
      />
      <path d="M12.5 5 19 11.5" stroke="currentColor" strokeWidth={1.8} />
    </svg>
  );
}

/* ============================================================================
 * Composer, Media & Utility Icons
 * ============================================================================ */

export function ComposeIcon({ size = 24, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M20.25 3.75c-4.5 0-8.6 2.75-10.75 7.25H6.25l1.5 2.75-2.5 2.5h3.5l-2 4.25 4.25-2v.5c4.75-1.5 8.5-5.75 9.25-11.25l-3.5 1 3.5-5Z"
        fill="currentColor"
      />
      <path
        d="M6.5 3.5v5M4 6h5"
        stroke="currentColor"
        strokeWidth={2}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function ImageIcon({ size = 20, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <rect
        x="3"
        y="4"
        width="18"
        height="16"
        rx="2.5"
        stroke="currentColor"
        strokeWidth={1.8}
      />
      <circle cx="8.75" cy="9.25" r="1.5" fill="currentColor" />
      <path
        d="M3.5 17 8.5 12.25l3.75 3.5 2.75-2.5 5.5 4.75"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function EmojiIcon({ size = 20, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <circle cx="12" cy="12" r="9" stroke="currentColor" strokeWidth={1.8} />
      <circle cx="9" cy="10" r="1.2" fill="currentColor" />
      <circle cx="15" cy="10" r="1.2" fill="currentColor" />
      <path
        d="M8.5 14.5c.9 1.35 2.15 2 3.5 2s2.6-.65 3.5-2"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function CloseIcon({ size = 20, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M6 6l12 12M18 6 6 18"
        stroke="currentColor"
        strokeWidth={2}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function MoreHorizontalIcon({ size = 19, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <circle cx="5" cy="12" r="1.75" fill="currentColor" />
      <circle cx="12" cy="12" r="1.75" fill="currentColor" />
      <circle cx="19" cy="12" r="1.75" fill="currentColor" />
    </svg>
  );
}

export function ArrowLeftIcon({ size = 20, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M19 12H5m0 0 6-6m-6 6 6 6"
        stroke="currentColor"
        strokeWidth={2}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function ChevronLeftIcon({ size = 22, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M15 5 8 12l7 7"
        stroke="currentColor"
        strokeWidth={2.2}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function ChevronRightIcon({ size = 22, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M9 5l7 7-7 7"
        stroke="currentColor"
        strokeWidth={2.2}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function SearchIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <circle cx="10.75" cy="10.75" r="7" stroke="currentColor" strokeWidth={1.9} />
      <path
        d="M16 16l4.75 4.75"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function LocationPinIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M12 21s6.5-5.35 6.5-11A6.5 6.5 0 1 0 5.5 10c0 5.65 6.5 11 6.5 11Z"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinejoin="round"
      />
      <circle cx="12" cy="10" r="2.25" stroke="currentColor" strokeWidth={1.8} />
    </svg>
  );
}

export function CalendarIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <rect
        x="3.5"
        y="4.5"
        width="17"
        height="16"
        rx="2"
        stroke="currentColor"
        strokeWidth={1.8}
      />
      <path
        d="M8 2.5v3.5M16 2.5v3.5M3.5 9.5h17"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function CameraIcon({ size = 20, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M4 8.5A2 2 0 0 1 6 6.5h2.1l1.4-2h5l1.4 2H18a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2v-9Z"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinejoin="round"
      />
      <circle cx="12" cy="13" r="3.25" stroke="currentColor" strokeWidth={1.8} />
    </svg>
  );
}

export function TrashIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M4.5 6.5h15M9.5 6.5V4.5a1 1 0 0 1 1-1h3a1 1 0 0 1 1 1v2M6.5 6.5l.8 12.5a1.5 1.5 0 0 0 1.5 1.4h6.4a1.5 1.5 0 0 0 1.5-1.4l.8-12.5"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function LinkIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M10.5 13.5a4 4 0 0 0 5.66 0l2.34-2.34a4 4 0 0 0-5.66-5.66l-1.3 1.3"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinecap="round"
      />
      <path
        d="M13.5 10.5a4 4 0 0 0-5.66 0L5.5 12.84a4 4 0 0 0 5.66 5.66l1.3-1.3"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function MuteIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M11 5 6.5 9H3.5v6h3L11 19V5Z"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinejoin="round"
      />
      <path
        d="M15.5 9.5 20.5 14.5M20.5 9.5 15.5 14.5"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function BlockIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <circle cx="12" cy="12" r="8.5" stroke="currentColor" strokeWidth={1.85} />
      <path d="M6.2 6.2 17.8 17.8" stroke="currentColor" strokeWidth={1.85} />
    </svg>
  );
}

export function EyeIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M2.5 12s3.5-6.5 9.5-6.5S21.5 12 21.5 12s-3.5 6.5-9.5 6.5S2.5 12 2.5 12Z"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinejoin="round"
      />
      <circle cx="12" cy="12" r="2.75" stroke="currentColor" strokeWidth={1.8} />
    </svg>
  );
}

export function EyeOffIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M3 3l18 18M10.5 10.7A2.75 2.75 0 0 0 13.3 13.5M6.3 6.6C4 8.2 2.5 12 2.5 12s3.5 6.5 9.5 6.5c1.7 0 3.3-.4 4.6-1.1M9.5 5.8c.8-.2 1.6-.3 2.5-.3 6 0 9.5 6.5 9.5 6.5a16.5 16.5 0 0 1-2.8 3.6"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function KeyboardIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <rect
        x="2.5"
        y="5.5"
        width="19"
        height="13"
        rx="2"
        stroke="currentColor"
        strokeWidth={1.8}
      />
      <path
        d="M6.5 9.5h1M10 9.5h1M13.5 9.5h1M17 9.5h1M6.5 12.5h1M10 12.5h1M13.5 12.5h1M17 12.5h1M8 15.5h8"
        stroke="currentColor"
        strokeWidth={1.8}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function ClockIcon({ size = 16, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <circle cx="12" cy="12" r="8.5" stroke="currentColor" strokeWidth={1.85} />
      <path
        d="M12 7.5v4.75l3 1.75"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function LogoutIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M10 4.5H5.5a1.5 1.5 0 0 0-1.5 1.5v12a1.5 1.5 0 0 0 1.5 1.5H10M15.5 8l4 4-4 4M19.5 12H9.5"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

export function PlusIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M12 5v14M5 12h14"
        stroke="currentColor"
        strokeWidth={2}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function AlertCircleIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <circle cx="12" cy="12" r="9" stroke="currentColor" strokeWidth={1.85} />
      <path
        d="M12 8v4.5M12 16h.01"
        stroke="currentColor"
        strokeWidth={2}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function HashIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M5 9h14M4 15h14M10 4 8 20M16 4l-2 16"
        stroke="currentColor"
        strokeWidth={1.9}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function SunIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <circle cx="12" cy="12" r="4" stroke="currentColor" strokeWidth={1.85} />
      <path
        d="M12 2.5v2M12 19.5v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2.5 12h2M19.5 12h2M4.93 19.07l1.41-1.41M17.66 6.34l1.41-1.41"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinecap="round"
      />
    </svg>
  );
}

export function MoonIcon({ size = 18, ...props }: IconProps) {
  return (
    <svg {...baseProps(size, props)}>
      <path
        d="M20.2 14.2A8.5 8.5 0 0 1 9.8 3.8a8.5 8.5 0 1 0 10.4 10.4Z"
        stroke="currentColor"
        strokeWidth={1.85}
        strokeLinejoin="round"
      />
    </svg>
  );
}
