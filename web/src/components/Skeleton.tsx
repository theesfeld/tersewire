export interface PostSkeletonProps {
  /** Optional media placeholder block matching single-image aspect. */
  withMedia?: boolean;
  className?: string;
}

export interface SkeletonListProps {
  count?: number;
  className?: string;
}

/**
 * Shimmer loading skeleton matching PostCard geometry (40px avatar + 3 lines + action bar)
 * to eliminate cumulative layout shift while feeds hydrate.
 */
export function PostSkeleton({ withMedia = false, className = '' }: PostSkeletonProps) {
  return (
    <div
      aria-hidden="true"
      className={`border-b border-[var(--border-primary)] px-4 py-3 ${className}`}
    >
      <div className="flex gap-3">
        {/* 40px Avatar */}
        <div className="tw-skeleton h-10 w-10 shrink-0 rounded-full bg-[var(--bg-secondary)]" />

        {/* Right Content Column */}
        <div className="min-w-0 flex-1">
          {/* Author Name + @handle + timestamp */}
          <div className="mb-2 flex items-center gap-2">
            <div className="tw-skeleton h-3.5 w-28 rounded-full bg-[var(--bg-tertiary)]" />
            <div className="tw-skeleton h-3.5 w-20 rounded-full bg-[var(--bg-secondary)]" />
            <div className="tw-skeleton h-3 w-8 rounded-full bg-[var(--bg-secondary)]" />
          </div>

          {/* 3 Body Lines */}
          <div className="space-y-2">
            <div className="tw-skeleton h-3.5 w-[94%] rounded-full bg-[var(--bg-tertiary)]" />
            <div className="tw-skeleton h-3.5 w-[82%] rounded-full bg-[var(--bg-tertiary)]" />
            <div className="tw-skeleton h-3.5 w-[56%] rounded-full bg-[var(--bg-secondary)]" />
          </div>

          {/* Optional Media Placeholder */}
          {withMedia && (
            <div className="tw-skeleton mt-3 aspect-[16/9] w-full rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-secondary)]" />
          )}

          {/* Action Bar Row */}
          <div className="mt-3.5 flex items-center justify-between pr-4">
            <div className="tw-skeleton h-4 w-10 rounded-full bg-[var(--bg-secondary)]" />
            <div className="tw-skeleton h-4 w-10 rounded-full bg-[var(--bg-secondary)]" />
            <div className="tw-skeleton h-4 w-10 rounded-full bg-[var(--bg-secondary)]" />
            <div className="tw-skeleton h-4 w-10 rounded-full bg-[var(--bg-secondary)]" />
            <div className="flex items-center gap-2">
              <div className="tw-skeleton h-4 w-5 rounded-full bg-[var(--bg-secondary)]" />
              <div className="tw-skeleton h-4 w-5 rounded-full bg-[var(--bg-secondary)]" />
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}

/**
 * Convenience stack of PostSkeletons for initial feed loading.
 */
export function PostSkeletonList({ count = 5, className = '' }: SkeletonListProps) {
  return (
    <div role="status" aria-label="Loading posts" className={className}>
      {Array.from({ length: count }, (_, idx) => (
        <PostSkeleton key={idx} withMedia={idx === 1} />
      ))}
    </div>
  );
}

/**
 * Shimmer loading skeleton matching the Profile header, banner, overlapping 134px avatar,
 * bio/metadata rows, tabs, and initial feed cards.
 */
export function ProfileSkeleton({ className = '' }: { className?: string }) {
  return (
    <div role="status" aria-label="Loading profile" className={className}>
      <div aria-hidden="true">
        {/* Banner (200px desktop / 3:1 mobile) */}
        <div className="tw-skeleton h-[200px] w-full bg-[var(--bg-tertiary)] max-[687px]:h-auto max-[687px]:aspect-[3/1]" />

        {/* Avatar + Action Row */}
        <div className="px-4 pt-3">
          <div className="flex items-start justify-between">
            <div className="tw-skeleton -mt-[67px] h-[134px] w-[134px] rounded-full border-4 border-[var(--bg-primary)] bg-[var(--bg-secondary)] max-[500px]:-mt-[44px] max-[500px]:h-[88px] max-[500px]:w-[88px]" />
            <div className="tw-skeleton h-9 w-[108px] rounded-full bg-[var(--bg-tertiary)]" />
          </div>

          {/* Display Name & @handle */}
          <div className="mt-3 space-y-2">
            <div className="tw-skeleton h-5 w-44 rounded-full bg-[var(--bg-tertiary)]" />
            <div className="tw-skeleton h-3.5 w-28 rounded-full bg-[var(--bg-secondary)]" />
          </div>

          {/* Bio Lines */}
          <div className="mt-3.5 space-y-2">
            <div className="tw-skeleton h-3.5 w-[88%] rounded-full bg-[var(--bg-tertiary)]" />
            <div className="tw-skeleton h-3.5 w-[64%] rounded-full bg-[var(--bg-secondary)]" />
          </div>

          {/* Location + Joined Metadata */}
          <div className="mt-3.5 flex items-center gap-4">
            <div className="tw-skeleton h-3.5 w-28 rounded-full bg-[var(--bg-secondary)]" />
            <div className="tw-skeleton h-3.5 w-36 rounded-full bg-[var(--bg-secondary)]" />
          </div>

          {/* Following / Followers Counts */}
          <div className="mt-3.5 flex items-center gap-5 pb-3">
            <div className="tw-skeleton h-3.5 w-24 rounded-full bg-[var(--bg-tertiary)]" />
            <div className="tw-skeleton h-3.5 w-24 rounded-full bg-[var(--bg-tertiary)]" />
          </div>
        </div>

        {/* 4 Profile Tabs */}
        <div className="grid h-[53px] grid-cols-4 items-center border-b border-[var(--border-primary)] px-4">
          <div className="tw-skeleton mx-auto h-3.5 w-12 rounded-full bg-[var(--bg-tertiary)]" />
          <div className="tw-skeleton mx-auto h-3.5 w-14 rounded-full bg-[var(--bg-secondary)]" />
          <div className="tw-skeleton mx-auto h-3.5 w-12 rounded-full bg-[var(--bg-secondary)]" />
          <div className="tw-skeleton mx-auto h-3.5 w-12 rounded-full bg-[var(--bg-secondary)]" />
        </div>

        {/* Feed Preview */}
        <PostSkeleton />
        <PostSkeleton />
      </div>
    </div>
  );
}

/**
 * Shimmer loading skeleton for user list rows (People search, Followers, Following, Muted/Blocked).
 */
export function UserRowSkeleton({ className = '' }: { className?: string }) {
  return (
    <div
      aria-hidden="true"
      className={`flex items-start gap-3 border-b border-[var(--border-primary)] px-4 py-3 ${className}`}
    >
      {/* 40px Avatar */}
      <div className="tw-skeleton h-10 w-10 shrink-0 rounded-full bg-[var(--bg-secondary)]" />

      {/* Identity + Bio */}
      <div className="min-w-0 flex-1">
        <div className="flex items-center justify-between gap-3">
          <div className="space-y-1.5">
            <div className="tw-skeleton h-3.5 w-32 rounded-full bg-[var(--bg-tertiary)]" />
            <div className="tw-skeleton h-3 w-24 rounded-full bg-[var(--bg-secondary)]" />
          </div>
          <div className="tw-skeleton h-8 w-[90px] shrink-0 rounded-full bg-[var(--bg-tertiary)]" />
        </div>
        <div className="tw-skeleton mt-2.5 h-3.5 w-[78%] rounded-full bg-[var(--bg-secondary)]" />
      </div>
    </div>
  );
}

/**
 * Convenience stack of UserRowSkeletons.
 */
export function UserRowSkeletonList({ count = 6, className = '' }: SkeletonListProps) {
  return (
    <div role="status" aria-label="Loading accounts" className={className}>
      {Array.from({ length: count }, (_, idx) => (
        <UserRowSkeleton key={idx} />
      ))}
    </div>
  );
}
