import { useEffect, useState, type FormEvent } from 'react';
import { api, isAPIError } from '../../api/client';
import { useAppStore } from '../../store/useAppStore';
import type { InstanceSettings, ServerConfig } from '../../types/api';
import {
  AdminErrorBanner,
  AdminLockedNotice,
  AdminNumberField,
  AdminSaveBar,
  AdminSectionHeading,
  AdminToggleRow,
} from './AdminPrimitives';

export interface TimelineSectionProps {
  settings: InstanceSettings;
  onSaved: (res: { settings: InstanceSettings; config: ServerConfig }) => void;
}

export function TimelineSection({ settings, onSaved }: TimelineSectionProps) {
  const addToast = useAppStore((s) => s.addToast);

  const [celebrityThreshold, setCelebrityThreshold] = useState(
    String(settings.policies.fanout_celebrity_threshold || 500),
  );
  const [homeCacheDepth, setHomeCacheDepth] = useState(
    String(settings.policies.home_timeline_cache_depth || 800),
  );
  const [globalCacheDepth, setGlobalCacheDepth] = useState(
    String(settings.policies.global_timeline_cache_depth || 2000),
  );
  const [enableGlobalLatest, setEnableGlobalLatest] = useState(
    Boolean(settings.policies.enable_global_latest_tab),
  );
  const [enableViewCounters, setEnableViewCounters] = useState(
    Boolean(settings.policies.enable_view_counters),
  );
  const [viewDedupHours, setViewDedupHours] = useState(
    String(settings.policies.view_dedup_window_hours || 24),
  );
  const [viewFlushSec, setViewFlushSec] = useState(
    String(settings.policies.view_flush_interval_sec || 2),
  );

  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    setCelebrityThreshold(String(settings.policies.fanout_celebrity_threshold || 500));
    setHomeCacheDepth(String(settings.policies.home_timeline_cache_depth || 800));
    setGlobalCacheDepth(String(settings.policies.global_timeline_cache_depth || 2000));
    setEnableGlobalLatest(Boolean(settings.policies.enable_global_latest_tab));
    setEnableViewCounters(Boolean(settings.policies.enable_view_counters));
    setViewDedupHours(String(settings.policies.view_dedup_window_hours || 24));
    setViewFlushSec(String(settings.policies.view_flush_interval_sec || 2));
  }, [settings]);

  async function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (saving) return;

    const celebrity = Number.parseInt(celebrityThreshold, 10);
    const homeDepth = Number.parseInt(homeCacheDepth, 10);
    const globalDepth = Number.parseInt(globalCacheDepth, 10);
    const dedupHours = Number.parseInt(viewDedupHours, 10);
    const flushSec = Number.parseInt(viewFlushSec, 10);

    if (Number.isNaN(celebrity) || celebrity < 50 || celebrity > 10000) {
      setError('Celebrity fan-out threshold must be between 50 and 10000.');
      return;
    }
    if (Number.isNaN(homeDepth) || homeDepth < 100 || homeDepth > 2000) {
      setError('Home cache depth must be between 100 and 2000.');
      return;
    }
    if (Number.isNaN(globalDepth) || globalDepth < 500 || globalDepth > 5000) {
      setError('Global cache depth must be between 500 and 5000.');
      return;
    }
    if (Number.isNaN(dedupHours) || dedupHours < 1 || dedupHours > 168) {
      setError('View dedup window must be between 1 and 168 hours.');
      return;
    }
    if (Number.isNaN(flushSec) || flushSec < 1 || flushSec > 60) {
      setError('View flush interval must be between 1 and 60 seconds.');
      return;
    }

    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) return;

    setSaving(true);
    setError(null);
    try {
      const res = await api.updateAdminSettings({
        policies: {
          fanout_celebrity_threshold: celebrity,
          home_timeline_cache_depth: homeDepth,
          global_timeline_cache_depth: globalDepth,
          enable_global_latest_tab: enableGlobalLatest,
          enable_view_counters: enableViewCounters,
          view_dedup_window_hours: dedupHours,
          view_flush_interval_sec: flushSec,
        },
      });
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      onSaved(res);
      addToast('Timeline & fan-out settings saved');
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      setError(isAPIError(err) ? err.message : 'Could not save timeline settings.');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSaving(false);
      }
    }
  }

  return (
    <form onSubmit={handleSubmit} noValidate className="flex flex-col gap-5 px-4 py-5">
      <AdminSectionHeading
        title="Timeline & Fan-Out"
        description="Tune hybrid fan-out-on-write thresholds, reverse-chronological cache depth, global Latest visibility, and plain view counters."
      />

      {error && <AdminErrorBanner message={error} />}

      <AdminLockedNotice
        title="Feed order: Strictly reverse-chronological (Snowflake ID DESC)"
        detail="Zero algorithmic ranking, zero 'For You' feed, and zero engagement-weighted sorting."
      />

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
        <AdminNumberField
          id="tw-tl-celebrity"
          label="Celebrity fan-out threshold"
          value={celebrityThreshold}
          onChange={setCelebrityThreshold}
          min={50}
          max={10000}
          hint="50–10000 followers (pull-on-read above)"
        />
        <AdminNumberField
          id="tw-tl-home-depth"
          label="Home cache depth"
          value={homeCacheDepth}
          onChange={setHomeCacheDepth}
          min={100}
          max={2000}
          hint="100–2000 post IDs per user"
        />
        <AdminNumberField
          id="tw-tl-global-depth"
          label="Global cache depth"
          value={globalCacheDepth}
          onChange={setGlobalCacheDepth}
          min={500}
          max={5000}
          hint="500–5000 post IDs in Latest"
        />
      </div>

      <div className="flex flex-col gap-2.5">
        <AdminToggleRow
          id="tw-tl-latest-tab"
          title="Enable Global Latest Tab"
          description="Show the reverse-chronological instance-wide Latest stream alongside Following on /home."
          checked={enableGlobalLatest}
          onChange={setEnableGlobalLatest}
        />
        <AdminToggleRow
          id="tw-tl-view-counters"
          title="Enable Plain View Counters"
          description="Display non-interactive, read-only view counts on posts (never used for ranking or analytics)."
          checked={enableViewCounters}
          onChange={setEnableViewCounters}
        />
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <AdminNumberField
          id="tw-tl-view-dedup"
          label="View dedup window (hours)"
          value={viewDedupHours}
          onChange={setViewDedupHours}
          min={1}
          max={168}
          hint="1–168 hours per viewer/post"
        />
        <AdminNumberField
          id="tw-tl-view-flush"
          label="View flush interval (seconds)"
          value={viewFlushSec}
          onChange={setViewFlushSec}
          min={1}
          max={60}
          hint="1–60 seconds batch writeback"
        />
      </div>

      <AdminSaveBar saving={saving} label="Save timeline & fan-out" />
    </form>
  );
}
