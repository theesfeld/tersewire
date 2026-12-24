import { withBasePath } from '../lib/basePath';
import type { TimelineEvent } from '../types/api';

export type StreamListener = (event: TimelineEvent) => void;
export type StreamStatus = 'idle' | 'connecting' | 'open' | 'reconnecting';
export type StatusListener = (status: StreamStatus) => void;

const STREAM_PATH = '/api/v1/stream';
const INITIAL_RECONNECT_MS = 1000;
const MAX_RECONNECT_MS = 15000;
const NAMED_EVENTS = ['new_post', 'notification', 'post_deleted', 'dm_message'] as const;

/**
 * Resilient singleton SSE manager for `/api/v1/stream`.
 * Automatically connects when the first subscriber registers, handles exponential
 * backoff reconnection, and tears down cleanly when all subscribers unsubscribe.
 */
export class TimelineStreamManager {
  private source: EventSource | null = null;
  private readonly listeners = new Set<StreamListener>();
  private readonly statusListeners = new Set<StatusListener>();
  private status: StreamStatus = 'idle';
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private reconnectDelayMs = INITIAL_RECONNECT_MS;
  private onlineListenerAttached = false;

  private readonly handleOnline = (): void => {
    if (this.listeners.size > 0 && this.status !== 'open') {
      this.reconnectDelayMs = INITIAL_RECONNECT_MS;
      this.clearReconnectTimer();
      this.openConnection();
    }
  };

  subscribe(listener: StreamListener): () => void {
    this.listeners.add(listener);

    if (this.listeners.size === 1) {
      this.attachOnlineListener();
      this.openConnection();
    }

    return () => {
      this.listeners.delete(listener);
      if (this.listeners.size === 0) {
        this.disconnect();
      }
    };
  }

  subscribeStatus(listener: StatusListener): () => void {
    this.statusListeners.add(listener);
    listener(this.status);
    return () => {
      this.statusListeners.delete(listener);
    };
  }

  getStatus(): StreamStatus {
    return this.status;
  }

  /**
   * Forces a fresh SSE connection (e.g., after login/logout so the backend
   * attaches or detaches the authenticated user's notification channel).
   */
  reconnect(): void {
    if (this.listeners.size === 0) {
      return;
    }
    this.closeSource();
    this.clearReconnectTimer();
    this.reconnectDelayMs = INITIAL_RECONNECT_MS;
    this.openConnection();
  }

  disconnect(): void {
    this.clearReconnectTimer();
    this.closeSource();
    this.detachOnlineListener();
    this.reconnectDelayMs = INITIAL_RECONNECT_MS;
    this.setStatus('idle');
  }

  private setStatus(next: StreamStatus): void {
    if (this.status === next) return;
    this.status = next;
    for (const listener of this.statusListeners) {
      try {
        listener(next);
      } catch {
        // Isolate subscriber errors
      }
    }
  }

  private openConnection(): void {
    if (typeof EventSource === 'undefined') {
      return;
    }
    if (this.listeners.size === 0) {
      return;
    }

    this.closeSource();
    this.setStatus(this.status === 'reconnecting' ? 'reconnecting' : 'connecting');

    const source = new EventSource(withBasePath(STREAM_PATH), { withCredentials: true });
    this.source = source;

    source.onopen = () => {
      if (this.source !== source) return;
      this.reconnectDelayMs = INITIAL_RECONNECT_MS;
      this.setStatus('open');
    };

    const handleRawEvent = (fallbackType: string) => (ev: Event) => {
      if (this.source !== source) return;
      const msg = ev as MessageEvent<string>;
      if (!msg.data) return;

      let parsed: TimelineEvent;
      try {
        const raw = JSON.parse(msg.data) as Partial<TimelineEvent>;
        if (!raw || typeof raw !== 'object') return;
        parsed = {
          ...raw,
          type: raw.type ?? fallbackType,
        };
      } catch {
        return;
      }

      this.emit(parsed);
    };

    for (const eventName of NAMED_EVENTS) {
      source.addEventListener(eventName, handleRawEvent(eventName));
    }

    // Fallback for unnamed SSE messages carrying a JSON `{ type }` payload
    source.onmessage = handleRawEvent('message');

    source.onerror = () => {
      if (this.source !== source) return;
      // Close the failing EventSource so we control backoff cleanly without tight loops
      this.closeSource();
      this.scheduleReconnect();
    };
  }

  private emit(event: TimelineEvent): void {
    for (const listener of this.listeners) {
      try {
        listener(event);
      } catch {
        // Keep stream healthy if a single consumer throws
      }
    }
  }

  private scheduleReconnect(): void {
    if (this.listeners.size === 0) {
      this.setStatus('idle');
      return;
    }

    this.setStatus('reconnecting');
    this.clearReconnectTimer();

    const jitter = Math.floor(Math.random() * 400);
    const delay = Math.min(this.reconnectDelayMs, MAX_RECONNECT_MS) + jitter;
    this.reconnectDelayMs = Math.min(this.reconnectDelayMs * 2, MAX_RECONNECT_MS);

    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      this.openConnection();
    }, delay);
  }

  private closeSource(): void {
    if (this.source) {
      this.source.onopen = null;
      this.source.onmessage = null;
      this.source.onerror = null;
      this.source.close();
      this.source = null;
    }
  }

  private clearReconnectTimer(): void {
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
  }

  private attachOnlineListener(): void {
    if (typeof window !== 'undefined' && !this.onlineListenerAttached) {
      window.addEventListener('online', this.handleOnline);
      this.onlineListenerAttached = true;
    }
  }

  private detachOnlineListener(): void {
    if (typeof window !== 'undefined' && this.onlineListenerAttached) {
      window.removeEventListener('online', this.handleOnline);
      this.onlineListenerAttached = false;
    }
  }
}

export const timelineStream = new TimelineStreamManager();

export function subscribeToStream(listener: StreamListener): () => void {
  return timelineStream.subscribe(listener);
}
