import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent as ReactKeyboardEvent,
} from 'react';
import { createPortal } from 'react-dom';
import { Link, useSearchParams } from 'react-router-dom';
import { api, isAPIError } from '../api/client';
import { Avatar } from '../components/Avatar';
import { BrandMascot } from '../components/BrandAssets';
import {
  AlertCircleIcon,
  ArrowLeftIcon,
  CloseIcon,
  MessagesIcon,
  PlusIcon,
  SearchIcon,
  SendIcon,
} from '../components/Icons';
import { formatExactTime, formatRelativeTime } from '../lib/text';
import { useAppStore } from '../store/useAppStore';
import type { DMConversation, DMMessage, TimelineEvent, User } from '../types/api';

export const DM_MESSAGE_EVENT = 'tersewire:dm_message';
const MAX_DM_CHARS = 2000;

function compareSnowflakeAsc(a: string, b: string): number {
  if (a === b) return 0;
  try {
    const ba = BigInt(a);
    const bb = BigInt(b);
    return ba < bb ? -1 : 1;
  } catch {
    return a.localeCompare(b);
  }
}

function mergeMessagesChronological(existing: DMMessage[], incoming: DMMessage[]): DMMessage[] {
  const byId = new Map<string, DMMessage>();
  for (const m of existing) {
    byId.set(m.id, m);
  }
  for (const m of incoming) {
    byId.set(m.id, m);
  }
  return Array.from(byId.values()).sort((a, b) => compareSnowflakeAsc(a.id, b.id));
}

function upsertConversationAtTop(
  list: DMConversation[],
  conv: DMConversation,
): DMConversation[] {
  const rest = list.filter((c) => c.id !== conv.id);
  return [conv, ...rest];
}

function computeTotalUnread(convs: DMConversation[], fallback?: number): number {
  if (typeof fallback === 'number' && Number.isFinite(fallback)) {
    return Math.max(0, fallback);
  }
  return convs.reduce((sum, c) => sum + Math.max(0, c.unread_count || 0), 0);
}

/**
 * Direct Messages Page (`/messages`)
 * - 1:1 reverse-chronological private messaging with zero outside services.
 * - Desktop 2-pane layout (conversation list left, active chat thread right); responsive single-pane on mobile.
 * - Supports `?with=<handle>` deep links, live SSE `'tersewire:dm_message'` updates, and cursor pagination.
 */
export function MessagesPage() {
  const currentUserId = useAppStore((s) => s.currentUser?.id ?? null);
  return <MessagesPageContent key={currentUserId ?? 'guest'} />;
}

function MessagesPageContent() {
  const [searchParams, setSearchParams] = useSearchParams();

  const config = useAppStore((s) => s.config);
  const currentUser = useAppStore((s) => s.currentUser);
  const authChecked = useAppStore((s) => s.authChecked);
  const openAuthModal = useAppStore((s) => s.openAuthModal);
  const setUnreadDMs = useAppStore((s) => s.setUnreadDMs);
  const upsertUsers = useAppStore((s) => s.upsertUsers);
  const addToast = useAppStore((s) => s.addToast);

  const dmsEnabled = config.enable_dms !== false;

  // Conversations list state
  const [conversations, setConversations] = useState<DMConversation[]>([]);
  const [hasLoadedConvs, setHasLoadedConvs] = useState(false);
  const [loadingConvs, setLoadingConvs] = useState(true);
  const [convsError, setConvsError] = useState<string | null>(null);
  const [activeConvId, setActiveConvId] = useState<string | null>(null);

  // Active thread messages state (oldest at top, newest at bottom)
  const [messages, setMessages] = useState<DMMessage[]>([]);
  const [loadingMsgs, setLoadingMsgs] = useState(false);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [olderCursor, setOlderCursor] = useState<string | undefined>(undefined);
  const [hasOlder, setHasOlder] = useState(false);
  const [threadError, setThreadError] = useState<string | null>(null);

  // Composer state
  const [draftBody, setDraftBody] = useState('');
  const [sending, setSending] = useState(false);
  const [sendError, setSendError] = useState<string | null>(null);

  // New Message modal state
  const [newMsgOpen, setNewMsgOpen] = useState(false);
  const [handleInput, setHandleInput] = useState('');
  const [peopleSuggestions, setPeopleSuggestions] = useState<User[]>([]);
  const [searchingPeople, setSearchingPeople] = useState(false);
  const [startingConv, setStartingConv] = useState(false);
  const [newMsgError, setNewMsgError] = useState<string | null>(null);

  const scrollContainerRef = useRef<HTMLDivElement>(null);
  const composerRef = useRef<HTMLTextAreaElement>(null);
  const activeConvIdRef = useRef<string | null>(null);
  const conversationsRef = useRef<DMConversation[]>(conversations);
  const hasLoadedConvsRef = useRef(false);
  const lastMarkedReadByConvRef = useRef<Map<string, string>>(new Map());
  const convsReqIdRef = useRef(0);
  const convsAbortRef = useRef<AbortController | null>(null);
  const threadReqIdRef = useRef(0);
  const threadControllersRef = useRef<Set<AbortController>>(new Set());
  const shouldScrollBottomRef = useRef(false);
  const preserveScrollRef = useRef<{ prevHeight: number; prevTop: number } | null>(null);
  const handledWithParamRef = useRef<string | null>(null);

  const currentUserId = currentUser?.id ?? null;

  const abortThreadRequests = useCallback(() => {
    for (const c of threadControllersRef.current) {
      c.abort();
    }
    threadControllersRef.current.clear();
  }, []);

  const selectConversation = useCallback((convId: string | null) => {
    activeConvIdRef.current = convId;
    setActiveConvId(convId);
  }, []);

  useEffect(() => {
    activeConvIdRef.current = activeConvId;
  }, [activeConvId]);

  useEffect(() => {
    conversationsRef.current = conversations;
  }, [conversations]);

  useEffect(() => {
    const markedReadByConv = lastMarkedReadByConvRef.current;
    return () => {
      activeConvIdRef.current = null;
      convsReqIdRef.current += 1;
      threadReqIdRef.current += 1;
      convsAbortRef.current?.abort();
      convsAbortRef.current = null;
      abortThreadRequests();
      markedReadByConv.clear();
    };
  }, [abortThreadRequests]);

  // Keep global unread DM badge synced outside state updaters (avoids cross-component setState during render)
  useEffect(() => {
    if (!hasLoadedConvs || !currentUserId || !dmsEnabled) return;
    setUnreadDMs(computeTotalUnread(conversations));
  }, [hasLoadedConvs, currentUserId, dmsEnabled, conversations, setUnreadDMs]);

  const activeConversation = conversations.find((c) => c.id === activeConvId) ?? null;

  const markConversationRead = useCallback(async (convId: string, latestMsgId?: string) => {
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) return;
    try {
      await api.markDMRead(convId, latestMsgId ?? '');
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const prevRead = lastMarkedReadByConvRef.current.get(convId);
      if (latestMsgId) {
        if (!prevRead || compareSnowflakeAsc(latestMsgId, prevRead) > 0) {
          lastMarkedReadByConvRef.current.set(convId, latestMsgId);
        }
      } else if (prevRead === undefined) {
        lastMarkedReadByConvRef.current.set(convId, '');
      }
      setConversations((prev) =>
        prev.map((c) => (c.id === convId ? { ...c, unread_count: 0 } : c)),
      );
    } catch {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      // Non-critical read cursor error
    }
  }, []);

  const loadConversations = useCallback(
    async (silent = false) => {
      convsAbortRef.current?.abort();
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      if (!expectedUserId || !dmsEnabled) {
        convsAbortRef.current = null;
        convsReqIdRef.current += 1;
        setConversations([]);
        hasLoadedConvsRef.current = false;
        setHasLoadedConvs(false);
        setLoadingConvs(false);
        return;
      }

      const controller = new AbortController();
      convsAbortRef.current = controller;
      const reqId = ++convsReqIdRef.current;

      if (!silent) {
        setLoadingConvs(true);
        setConvsError(null);
      }

      try {
        const res = await api.listDMConversations(controller.signal);
        if (
          controller.signal.aborted ||
          reqId !== convsReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }

        const convs = Array.isArray(res.conversations) ? res.conversations : [];
        const users: User[] = [];
        for (const c of convs) {
          if (c.other_user) users.push(c.other_user);
        }
        if (users.length > 0) {
          upsertUsers(users);
        }

        setConversations((prev) => {
          const prevById = new Map<string, DMConversation>();
          for (const c of prev) {
            prevById.set(c.id, c);
          }

          const activeId = activeConvIdRef.current;

          const merged = convs.map((incoming) => {
            const existing = prevById.get(incoming.id);
            let resolved = incoming;
            if (
              existing?.last_message_id &&
              (!incoming.last_message_id ||
                compareSnowflakeAsc(existing.last_message_id, incoming.last_message_id) > 0)
            ) {
              resolved = existing;
            }

            if (activeId && resolved.id === activeId && resolved.unread_count > 0) {
              const markedReadId = lastMarkedReadByConvRef.current.get(activeId);
              if (
                markedReadId !== undefined &&
                (!resolved.last_message_id ||
                  (markedReadId !== '' &&
                    compareSnowflakeAsc(resolved.last_message_id, markedReadId) <= 0))
              ) {
                resolved = { ...resolved, unread_count: 0 };
              }
            }

            return resolved;
          });

          if (activeId && !merged.some((c) => c.id === activeId)) {
            const activeLocal = prevById.get(activeId);
            if (activeLocal) {
              merged.unshift(activeLocal);
            }
          }

          return merged;
        });
        hasLoadedConvsRef.current = true;
        setHasLoadedConvs(true);
        setConvsError(null);
        setLoadingConvs(false);
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== convsReqIdRef.current ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        if (!silent || !hasLoadedConvsRef.current) {
          setConvsError(
            isAPIError(err) ? err.message : 'Could not load conversations.',
          );
        }
      } finally {
        if (convsAbortRef.current === controller) {
          convsAbortRef.current = null;
        }
        if (
          !controller.signal.aborted &&
          reqId === convsReqIdRef.current &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          setLoadingConvs(false);
        }
      }
    },
    [dmsEnabled, upsertUsers],
  );

  const loadMessages = useCallback(
    async (convId: string, mode: 'initial' | 'older' | 'refresh', cursor?: string) => {
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      if (!expectedUserId || !dmsEnabled) return;

      if (mode === 'initial') {
        abortThreadRequests();
      }
      const controller = new AbortController();
      threadControllersRef.current.add(controller);
      const reqId = mode === 'initial' ? ++threadReqIdRef.current : threadReqIdRef.current;

      if (mode === 'initial') {
        setLoadingMsgs(true);
        setLoadingOlder(false);
        setThreadError(null);
        setSendError(null);
        setMessages([]);
        setOlderCursor(undefined);
        setHasOlder(false);
      } else if (mode === 'older') {
        setLoadingOlder(true);
        const container = scrollContainerRef.current;
        if (container) {
          preserveScrollRef.current = {
            prevHeight: container.scrollHeight,
            prevTop: container.scrollTop,
          };
        }
      }

      try {
        const page = await api.listDMMessages(convId, cursor, 50, controller.signal);
        if (
          controller.signal.aborted ||
          reqId !== threadReqIdRef.current ||
          activeConvIdRef.current !== convId ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }

        const batch = Array.isArray(page.items) ? page.items : [];
        const chronological = [...batch].sort((a, b) => compareSnowflakeAsc(a.id, b.id));

        if (mode === 'initial') {
          shouldScrollBottomRef.current = true;
          setMessages(chronological);
          setOlderCursor(page.next_cursor);
          setHasOlder(Boolean(page.has_more && page.next_cursor));
        } else if (mode === 'older') {
          setMessages((prev) => mergeMessagesChronological(chronological, prev));
          setOlderCursor(page.next_cursor);
          setHasOlder(Boolean(page.has_more && page.next_cursor));
        } else {
          // Live SSE refresh: merge newest page while preserving any older loaded messages
          shouldScrollBottomRef.current = true;
          setMessages((prev) => mergeMessagesChronological(prev, chronological));
        }

        const newestMsg = chronological[chronological.length - 1];
        if (mode === 'initial' || mode === 'refresh') {
          if (newestMsg) {
            setConversations((prev) => {
              const target = prev.find((c) => c.id === convId);
              if (!target) return prev;
              const isNewerOrSame =
                !target.last_message_id ||
                compareSnowflakeAsc(newestMsg.id, target.last_message_id) >= 0;
              const updated: DMConversation = isNewerOrSame
                ? {
                    ...target,
                    last_message_id: newestMsg.id,
                    last_message: newestMsg,
                    last_message_at: newestMsg.created_at,
                    unread_count: 0,
                  }
                : {
                    ...target,
                    unread_count: 0,
                  };
              return mode === 'refresh' && isNewerOrSame
                ? upsertConversationAtTop(prev, updated)
                : prev.map((c) => (c.id === convId ? updated : c));
            });
            await markConversationRead(convId, newestMsg.id);
          } else if (mode === 'initial') {
            await markConversationRead(convId);
          }
        }
      } catch (err) {
        if (
          controller.signal.aborted ||
          reqId !== threadReqIdRef.current ||
          activeConvIdRef.current !== convId ||
          (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId
        ) {
          return;
        }
        const msg = isAPIError(err) ? err.message : 'Could not load messages.';
        if (mode === 'initial') {
          setThreadError(msg);
        } else {
          addToast(msg, 'error');
        }
      } finally {
        threadControllersRef.current.delete(controller);
        if (
          !controller.signal.aborted &&
          (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
        ) {
          if (mode === 'initial' && reqId === threadReqIdRef.current) {
            setLoadingMsgs(false);
          } else if (
            mode === 'older' &&
            reqId === threadReqIdRef.current &&
            activeConvIdRef.current === convId
          ) {
            setLoadingOlder(false);
          }
        }
      }
    },
    [abortThreadRequests, addToast, dmsEnabled, markConversationRead],
  );

  // Initial conversations load
  useEffect(() => {
    if (!authChecked) return;
    if (!currentUserId || !dmsEnabled) {
      convsAbortRef.current?.abort();
      convsAbortRef.current = null;
      abortThreadRequests();
      convsReqIdRef.current += 1;
      threadReqIdRef.current += 1;
      activeConvIdRef.current = null;
      setActiveConvId(null);
      setConversations([]);
      hasLoadedConvsRef.current = false;
      setHasLoadedConvs(false);
      setLoadingConvs(false);
      setConvsError(null);
      setMessages([]);
      setOlderCursor(undefined);
      setHasOlder(false);
      setThreadError(null);
      setSendError(null);
      return;
    }
    void loadConversations(false);
    return () => {
      convsAbortRef.current?.abort();
      convsAbortRef.current = null;
      convsReqIdRef.current += 1;
    };
  }, [authChecked, currentUserId, dmsEnabled, loadConversations, abortThreadRequests]);

  // Handle `?with=<handle>` query parameter to open or start a conversation
  const withHandleParam = searchParams.get('with')?.trim() ?? '';
  useEffect(() => {
    if (!withHandleParam) {
      handledWithParamRef.current = null;
      return;
    }
    if (!authChecked || !currentUserId || !dmsEnabled) {
      return;
    }
    const cleanHandle = withHandleParam.replace(/^@+/, '').trim();
    if (!cleanHandle) return;
    const lowerHandle = cleanHandle.toLowerCase();
    if (handledWithParamRef.current === lowerHandle) return;
    handledWithParamRef.current = lowerHandle;

    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!expectedUserId) return;

    let cancelled = false;
    let settled = false;
    api
      .openDMWith(cleanHandle)
      .then(({ conversation }) => {
        if (cancelled || (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) {
          return;
        }
        settled = true;
        if (!conversation) return;
        if (conversation.other_user) {
          upsertUsers([conversation.other_user]);
        }
        setConversations((prev) => upsertConversationAtTop(prev, conversation));
        selectConversation(conversation.id);
        setSearchParams({}, { replace: true });
      })
      .catch((err) => {
        if (cancelled || (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) {
          return;
        }
        settled = true;
        const msg = isAPIError(err)
          ? err.message
          : `Could not open conversation with @${cleanHandle}.`;
        addToast(msg, 'error');
        setSearchParams({}, { replace: true });
      });

    return () => {
      cancelled = true;
      if (!settled && handledWithParamRef.current === lowerHandle) {
        handledWithParamRef.current = null;
      }
    };
  }, [
    authChecked,
    currentUserId,
    dmsEnabled,
    withHandleParam,
    selectConversation,
    setSearchParams,
    upsertUsers,
    addToast,
  ]);

  // Load active thread whenever activeConvId changes
  useEffect(() => {
    if (!activeConvId || !currentUserId || !dmsEnabled) {
      abortThreadRequests();
      setMessages([]);
      setOlderCursor(undefined);
      setHasOlder(false);
      setThreadError(null);
      return;
    }
    void loadMessages(activeConvId, 'initial');
    return () => {
      abortThreadRequests();
      threadReqIdRef.current += 1;
    };
  }, [activeConvId, currentUserId, dmsEnabled, loadMessages, abortThreadRequests]);

  // Auto-scroll to bottom on initial load / new message, or preserve scroll position when loading older
  useLayoutEffect(() => {
    const container = scrollContainerRef.current;
    if (!container) return;

    if (preserveScrollRef.current) {
      const { prevHeight, prevTop } = preserveScrollRef.current;
      preserveScrollRef.current = null;
      const delta = container.scrollHeight - prevHeight;
      container.scrollTop = prevTop + Math.max(0, delta);
      return;
    }

    if (shouldScrollBottomRef.current) {
      shouldScrollBottomRef.current = false;
      container.scrollTop = container.scrollHeight;
    }
  }, [messages]);

  // Live SSE listener for incoming `dm_message` events (zero polling)
  useEffect(() => {
    if (!currentUserId || !dmsEnabled) return;

    let cancelled = false;

    function handleIncomingDM(event: Event) {
      const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
      if (!expectedUserId) return;

      const custom = event as CustomEvent<TimelineEvent | undefined>;
      const detail = custom.detail;
      const openConvId = activeConvIdRef.current;

      if (openConvId) {
        const active = conversationsRef.current.find((c) => c.id === openConvId);
        const peerId = active?.other_user?.id;
        if (!detail?.author_id || !peerId || detail.author_id === peerId) {
          void (async () => {
            await loadMessages(openConvId, 'refresh');
            if (cancelled || (useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) {
              return;
            }
            await loadConversations(true);
          })();
          return;
        }
      }

      // Refresh conversation list for non-active conversations
      void loadConversations(true);
    }

    window.addEventListener(DM_MESSAGE_EVENT, handleIncomingDM);
    return () => {
      cancelled = true;
      window.removeEventListener(DM_MESSAGE_EVENT, handleIncomingDM);
    };
  }, [currentUserId, dmsEnabled, loadConversations, loadMessages]);

  // Debounced people search inside the New Message modal
  useEffect(() => {
    if (!newMsgOpen) {
      setPeopleSuggestions([]);
      setSearchingPeople(false);
      return;
    }

    const clean = handleInput.trim().replace(/^@+/, '');
    if (!clean) {
      setPeopleSuggestions([]);
      setSearchingPeople(false);
      return;
    }

    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    const controller = new AbortController();
    setSearchingPeople(true);

    const timer = window.setTimeout(() => {
      api
        .searchPeople(clean, undefined, 6, controller.signal)
        .then((page) => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            const filtered = (page.items ?? []).filter((u) => u.id !== currentUserId);
            setPeopleSuggestions(filtered);
            setSearchingPeople(false);
          }
        })
        .catch(() => {
          if (
            !controller.signal.aborted &&
            (useAppStore.getState().currentUser?.id ?? null) === expectedUserId
          ) {
            setPeopleSuggestions([]);
            setSearchingPeople(false);
          }
        });
    }, 180);

    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [newMsgOpen, handleInput, currentUserId]);

  // Escape handler for New Message modal
  useEffect(() => {
    if (!newMsgOpen) return;
    function onKeyDown(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        event.preventDefault();
        setNewMsgOpen(false);
      }
    }
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [newMsgOpen]);

  async function handleStartConversationWith(rawHandle: string) {
    const clean = rawHandle.trim().replace(/^@+/, '');
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!clean || startingConv || !expectedUserId) return;
    setStartingConv(true);
    setNewMsgError(null);
    try {
      const { conversation } = await api.openDMWith(clean);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      if (conversation.other_user) {
        upsertUsers([conversation.other_user]);
      }
      setConversations((prev) => upsertConversationAtTop(prev, conversation));
      selectConversation(conversation.id);
      setNewMsgOpen(false);
      setHandleInput('');
      setPeopleSuggestions([]);
      window.setTimeout(() => composerRef.current?.focus(), 60);
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const msg = isAPIError(err) ? err.message : `Could not message @${clean}.`;
      setNewMsgError(msg);
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setStartingConv(false);
      }
    }
  }

  async function handleNewMessageSubmit(event: FormEvent) {
    event.preventDefault();
    await handleStartConversationWith(handleInput);
  }

  async function handleSendMessage(event?: FormEvent) {
    event?.preventDefault();
    const targetConvId = activeConvId;
    const expectedUserId = useAppStore.getState().currentUser?.id ?? null;
    if (!targetConvId || sending || !expectedUserId) return;
    const trimmed = draftBody.trim();
    if (!trimmed) return;
    if (trimmed.length > MAX_DM_CHARS) {
      setSendError(`Message cannot exceed ${MAX_DM_CHARS} characters.`);
      return;
    }

    setSending(true);
    setSendError(null);
    try {
      const { message } = await api.sendDMMessage(targetConvId, trimmed);
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      const prevRead = lastMarkedReadByConvRef.current.get(targetConvId);
      if (!prevRead || compareSnowflakeAsc(message.id, prevRead) > 0) {
        lastMarkedReadByConvRef.current.set(targetConvId, message.id);
      }
      if (activeConvIdRef.current === targetConvId) {
        shouldScrollBottomRef.current = true;
        setMessages((prev) => mergeMessagesChronological(prev, [message]));
        setDraftBody('');
      }

      // Update conversation preview and move to top
      setConversations((prev) => {
        const target = prev.find((c) => c.id === targetConvId);
        if (!target) return prev;
        const updated: DMConversation = {
          ...target,
          last_message_id: message.id,
          last_message: message,
          last_message_at: message.created_at,
          unread_count: 0,
        };
        return upsertConversationAtTop(prev, updated);
      });
    } catch (err) {
      if ((useAppStore.getState().currentUser?.id ?? null) !== expectedUserId) return;
      let msg = 'Could not send message.';
      if (isAPIError(err)) {
        if (err.code === 'DM_DISABLED') {
          msg = 'Direct messages are currently disabled on this instance.';
        } else if (err.status === 403 || err.code === 'FORBIDDEN' || err.code === 'BLOCKED') {
          msg = err.message || 'You cannot send messages to this account based on their DM settings.';
        } else {
          msg = err.message;
        }
      }
      if (activeConvIdRef.current === targetConvId) {
        setSendError(msg);
      }
      addToast(msg, 'error');
    } finally {
      if ((useAppStore.getState().currentUser?.id ?? null) === expectedUserId) {
        setSending(false);
      }
    }
  }

  function handleComposerKeyDown(event: ReactKeyboardEvent<HTMLTextAreaElement>) {
    if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) {
      event.preventDefault();
      void handleSendMessage();
    }
  }

  // Disabled instance notice
  if (!dmsEnabled) {
    return (
      <div className="flex flex-1 flex-col">
        <div className="tw-sticky-header flex items-center px-4">
          <h1 className="m-0 text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            Messages
          </h1>
        </div>
        <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
          <div className="mb-4 flex h-12 w-12 items-center justify-center rounded-full bg-[var(--bg-secondary)] text-[var(--text-secondary)]">
            <MessagesIcon size={24} />
          </div>
          <h2 className="m-0 text-[24px] font-extrabold leading-7 text-[var(--text-primary)]">
            Direct Messages are disabled
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            The administrator of this instance has turned off private Direct Messages.
          </p>
        </div>
      </div>
    );
  }

  // Guest guard
  if (authChecked && !currentUser) {
    return (
      <div className="flex flex-1 flex-col">
        <div className="tw-sticky-header flex items-center px-4">
          <h1 className="m-0 text-[20px] font-bold leading-6 text-[var(--text-primary)]">
            Messages
          </h1>
        </div>
        <div className="mx-auto flex max-w-[380px] flex-col items-start px-6 py-12">
          <BrandMascot size={108} className="mb-5" />
          <h2 className="m-0 text-[31px] font-extrabold leading-[36px] text-[var(--text-primary)]">
            Welcome to your inbox
          </h2>
          <p className="mb-0 mt-2 text-[15px] leading-5 text-[var(--text-secondary)]">
            Sign in to send and receive private 1:1 messages with other accounts on this instance.
          </p>
          <button
            type="button"
            onClick={() => openAuthModal('login')}
            className="mt-6 inline-flex h-[44px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-6 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
          >
            Sign in
          </button>
        </div>
      </div>
    );
  }

  const charsLeft = MAX_DM_CHARS - draftBody.length;
  const activePeer = activeConversation?.other_user;

  return (
    <div className="flex h-[100dvh] flex-1 flex-col overflow-hidden max-[687px]:h-[calc(100dvh-var(--sticky-header-height)-var(--mobile-nav-height)-env(safe-area-inset-bottom,0px))]">
      {/* 2-Pane Responsive Split */}
      <div className="flex min-h-0 flex-1 flex-row">
        {/* Left Pane: Conversation List (always visible on >=688px; hidden on mobile when thread is open) */}
        <section
          aria-label="Conversations"
          className={`flex min-h-0 flex-col border-r border-[var(--border-primary)] max-[687px]:border-r-0 ${
            activeConvId
              ? 'hidden min-[688px]:flex min-[688px]:w-[235px] min-[688px]:shrink-0'
              : 'flex w-full min-[688px]:w-[235px] min-[688px]:shrink-0'
          }`}
        >
          <div className="flex h-[53px] shrink-0 items-center justify-between gap-2 border-b border-[var(--border-primary)] px-3.5">
            <h1 className="m-0 truncate text-[19px] font-bold leading-6 text-[var(--text-primary)]">
              Messages
            </h1>
            <button
              type="button"
              onClick={() => {
                setNewMsgError(null);
                setHandleInput('');
                setNewMsgOpen(true);
              }}
              aria-label="New message"
              title="New message"
              className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-full border-0 bg-[var(--accent)] text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
            >
              <PlusIcon size={17} />
            </button>
          </div>

          <div className="min-h-0 flex-1 overflow-y-auto">
            {loadingConvs ? (
              <div className="space-y-3 p-3.5" role="status" aria-label="Loading conversations">
                {Array.from({ length: 5 }, (_, idx) => (
                  <div key={idx} className="flex items-center gap-2.5">
                    <div className="tw-skeleton h-10 w-10 shrink-0 rounded-full bg-[var(--bg-secondary)]" />
                    <div className="min-w-0 flex-1 space-y-1.5">
                      <div className="tw-skeleton h-3.5 w-24 rounded-full bg-[var(--bg-tertiary)]" />
                      <div className="tw-skeleton h-3 w-32 rounded-full bg-[var(--bg-secondary)]" />
                    </div>
                  </div>
                ))}
              </div>
            ) : convsError ? (
              <div className="flex flex-col items-center px-4 py-10 text-center">
                <AlertCircleIcon size={26} className="mb-2 text-[var(--danger)]" />
                <p className="m-0 text-[13px] text-[var(--text-secondary)]">{convsError}</p>
                <button
                  type="button"
                  onClick={() => void loadConversations(false)}
                  className="mt-3 rounded-full border-0 bg-[var(--accent)] px-4 py-1.5 text-[13px] font-bold text-[var(--accent-text-on)]"
                >
                  Retry
                </button>
              </div>
            ) : conversations.length === 0 ? (
              <div className="flex flex-col items-start px-4 py-10">
                <p className="m-0 text-[16px] font-bold text-[var(--text-primary)]">
                  No messages yet
                </p>
                <p className="mb-0 mt-1 text-[13px] leading-[18px] text-[var(--text-secondary)]">
                  Start a private 1:1 conversation with any user who accepts direct messages.
                </p>
                <button
                  type="button"
                  onClick={() => {
                    setNewMsgError(null);
                    setHandleInput('');
                    setNewMsgOpen(true);
                  }}
                  className="mt-4 inline-flex h-[36px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-4 text-[14px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
                >
                  New message
                </button>
              </div>
            ) : (
              <ul className="m-0 list-none p-0">
                {conversations.map((conv) => {
                  const isActive = conv.id === activeConvId;
                  const peer = conv.other_user;
                  const unread = conv.unread_count > 0;
                  const preview = conv.last_message?.body ?? 'No messages yet';
                  const timeStr = conv.last_message_at
                    ? formatRelativeTime(conv.last_message_at)
                    : '';

                  return (
                    <li key={conv.id}>
                      <button
                        type="button"
                        onClick={() => selectConversation(conv.id)}
                        aria-current={isActive ? 'true' : undefined}
                        className={`flex w-full items-start gap-2.5 border-0 border-b border-[var(--border-primary)] px-3 py-3 text-left transition-colors ${
                          isActive
                            ? 'bg-[var(--bg-secondary)] shadow-[inset_3px_0_0_var(--accent)]'
                            : 'bg-transparent hover:bg-[var(--bg-post-hover)]'
                        }`}
                      >
                        <Avatar user={peer} size={38} hoverOverlay={false} />
                        <div className="min-w-0 flex-1">
                          <div className="flex items-center justify-between gap-1">
                            <span className="truncate text-[14px] font-bold leading-4 text-[var(--text-primary)]">
                              {peer?.display_name ?? 'Account'}
                            </span>
                            {timeStr && (
                              <span className="tw-nums shrink-0 text-[11px] text-[var(--text-secondary)]">
                                {timeStr}
                              </span>
                            )}
                          </div>
                          <div className="truncate text-[12px] leading-4 text-[var(--text-secondary)]">
                            @{peer?.handle ?? 'unknown'}
                          </div>
                          <div className="mt-1 flex items-center justify-between gap-1.5">
                            <p
                              className={`m-0 truncate text-[13px] leading-4 ${
                                unread
                                  ? 'font-bold text-[var(--text-primary)]'
                                  : 'text-[var(--text-secondary)]'
                              }`}
                            >
                              {conv.last_message?.sender_id === currentUser?.id ? 'You: ' : ''}
                              {preview}
                            </p>
                            {unread && (
                              <span className="tw-nums inline-flex h-[18px] min-w-[18px] shrink-0 items-center justify-center rounded-full bg-[var(--accent)] px-1 text-[11px] font-bold text-[var(--accent-text-on)]">
                                {conv.unread_count > 99 ? '99+' : conv.unread_count}
                              </span>
                            )}
                          </div>
                        </div>
                      </button>
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        </section>

        {/* Right Pane: Active Chat Thread */}
        <section
          aria-label="Conversation thread"
          className={`min-h-0 min-w-0 flex-1 flex-col ${
            activeConvId ? 'flex' : 'hidden min-[688px]:flex'
          }`}
        >
          {!activeConvId ? (
            <div className="flex flex-1 flex-col items-start justify-center px-6 py-10">
              <h2 className="m-0 text-[24px] font-extrabold leading-7 text-[var(--text-primary)]">
                Select a message
              </h2>
              <p className="mb-0 mt-2 text-[14px] leading-5 text-[var(--text-secondary)]">
                Choose from your existing conversations or start a new private 1:1 thread.
              </p>
              <button
                type="button"
                onClick={() => {
                  setNewMsgError(null);
                  setHandleInput('');
                  setNewMsgOpen(true);
                }}
                className="mt-5 inline-flex h-[42px] items-center justify-center rounded-full border-0 bg-[var(--accent)] px-5 text-[15px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)]"
              >
                New message
              </button>
            </div>
          ) : (
            <>
              {/* Thread Header */}
              <div className="flex h-[53px] shrink-0 items-center gap-2.5 border-b border-[var(--border-primary)] px-3">
                <button
                  type="button"
                  onClick={() => selectConversation(null)}
                  aria-label="Back to conversations"
                  className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] transition-colors hover:bg-[var(--bg-hover)] min-[688px]:hidden"
                >
                  <ArrowLeftIcon size={20} />
                </button>

                {activePeer ? (
                  <Link
                    to={`/${encodeURIComponent(activePeer.handle)}`}
                    className="flex min-w-0 items-center gap-2.5 rounded-full py-1 pr-2 transition-colors hover:bg-[var(--bg-hover)]"
                  >
                    <Avatar user={activePeer} size={32} hoverOverlay={false} />
                    <div className="min-w-0">
                      <div className="truncate text-[15px] font-bold leading-5 text-[var(--text-primary)]">
                        {activePeer.display_name}
                      </div>
                      <div className="truncate text-[12px] leading-4 text-[var(--text-secondary)]">
                        @{activePeer.handle}
                      </div>
                    </div>
                  </Link>
                ) : (
                  <span className="text-[15px] font-bold text-[var(--text-primary)]">
                    Conversation
                  </span>
                )}
              </div>

              {/* Scrollable Messages Area */}
              <div
                ref={scrollContainerRef}
                className="min-h-0 flex-1 overflow-y-auto px-3.5 py-4"
              >
                {loadingMsgs ? (
                  <div className="flex flex-1 items-center justify-center py-12">
                    <span
                      aria-label="Loading messages"
                      className="h-6 w-6 animate-spin rounded-full border-2 border-[var(--border-primary)] border-t-[var(--accent)]"
                    />
                  </div>
                ) : threadError ? (
                  <div className="flex flex-col items-center py-10 text-center">
                    <AlertCircleIcon size={26} className="mb-2 text-[var(--danger)]" />
                    <p className="m-0 text-[14px] text-[var(--text-secondary)]">{threadError}</p>
                    <button
                      type="button"
                      onClick={() => void loadMessages(activeConvId, 'initial')}
                      className="mt-3 rounded-full border-0 bg-[var(--accent)] px-4 py-1.5 text-[13px] font-bold text-[var(--accent-text-on)]"
                    >
                      Try again
                    </button>
                  </div>
                ) : (
                  <>
                    {hasOlder && olderCursor && (
                      <div className="mb-4 flex justify-center">
                        <button
                          type="button"
                          disabled={loadingOlder}
                          onClick={() =>
                            void loadMessages(activeConvId, 'older', olderCursor)
                          }
                          className="inline-flex h-8 items-center justify-center rounded-full border border-[var(--border-subtle)] bg-transparent px-3.5 text-[13px] font-bold text-[var(--accent)] transition-colors hover:bg-[var(--accent-tint)] disabled:opacity-50"
                        >
                          {loadingOlder ? 'Loading…' : 'Load older messages'}
                        </button>
                      </div>
                    )}

                    {messages.length === 0 ? (
                      <div className="flex flex-col items-center py-10 text-center">
                        {activePeer && (
                          <Avatar user={activePeer} size={52} hoverOverlay={false} />
                        )}
                        <p className="mb-0 mt-3 text-[15px] font-bold text-[var(--text-primary)]">
                          {activePeer ? activePeer.display_name : 'Start chatting'}
                        </p>
                        {activePeer && (
                          <p className="m-0 text-[13px] text-[var(--text-secondary)]">
                            @{activePeer.handle}
                          </p>
                        )}
                        <p className="mb-0 mt-2 max-w-[260px] text-[13px] text-[var(--text-secondary)]">
                          Send the first message below. Messages are ordered chronologically.
                        </p>
                      </div>
                    ) : (
                      <div className="flex flex-col gap-2.5">
                        {messages.map((msg) => {
                          const isMine = msg.sender_id === currentUser?.id;
                          return (
                            <div
                              key={msg.id}
                              className={`flex flex-col ${isMine ? 'items-end' : 'items-start'}`}
                            >
                              <div
                                className={`max-w-[85%] whitespace-pre-wrap break-words rounded-[18px] px-3.5 py-2 text-[14px] leading-5 ${
                                  isMine
                                    ? 'rounded-br-[4px] bg-[var(--accent)] text-[var(--accent-text-on)]'
                                    : 'rounded-bl-[4px] bg-[var(--bg-tertiary)] text-[var(--text-primary)]'
                                }`}
                              >
                                {msg.body}
                              </div>
                              <time
                                dateTime={msg.created_at}
                                title={formatExactTime(msg.created_at)}
                                className="mt-1 px-1 text-[11px] text-[var(--text-secondary)]"
                              >
                                {formatRelativeTime(msg.created_at)}
                              </time>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </>
                )}
              </div>

              {/* Error Banner (e.g. DM_DISABLED / 403 policy rejection) */}
              {sendError && (
                <div
                  role="alert"
                  className="mx-3 mb-2 flex items-center justify-between gap-2 rounded-[10px] border border-[var(--danger-border)] bg-[var(--danger-tint)] px-3 py-2 text-[13px] text-[var(--danger)]"
                >
                  <span>{sendError}</span>
                  <button
                    type="button"
                    onClick={() => setSendError(null)}
                    aria-label="Dismiss error"
                    className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full border-0 bg-transparent text-current"
                  >
                    <CloseIcon size={13} />
                  </button>
                </div>
              )}

              {/* Composer */}
              <form
                onSubmit={(event) => void handleSendMessage(event)}
                className="shrink-0 border-t border-[var(--border-primary)] p-2.5"
              >
                <div className="flex items-end gap-2 rounded-[20px] border border-[var(--border-subtle)] bg-[var(--bg-secondary)] px-3 py-1.5 focus-within:border-[var(--accent)] focus-within:bg-[var(--bg-primary)]">
                  <textarea
                    ref={composerRef}
                    rows={1}
                    maxLength={MAX_DM_CHARS}
                    value={draftBody}
                    onChange={(event) => {
                      setDraftBody(event.target.value);
                      if (sendError) setSendError(null);
                    }}
                    onKeyDown={handleComposerKeyDown}
                    placeholder="Start a new message"
                    aria-label="Message text"
                    disabled={sending}
                    className="max-h-[120px] min-h-[24px] flex-1 resize-none border-0 bg-transparent py-1 text-[14px] leading-5 text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]"
                  />
                  <button
                    type="submit"
                    disabled={sending || draftBody.trim().length === 0}
                    aria-label="Send message"
                    className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full border-0 bg-[var(--accent)] text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-40"
                  >
                    <SendIcon size={15} />
                  </button>
                </div>
                <div className="mt-1 flex items-center justify-between px-2 text-[11px] text-[var(--text-secondary)]">
                  <span>Enter to send · Shift+Enter for new line</span>
                  {draftBody.length > 1600 && (
                    <span
                      className={`tw-nums ${
                        charsLeft < 50 ? 'font-bold text-[var(--danger)]' : ''
                      }`}
                    >
                      {charsLeft} left
                    </span>
                  )}
                </div>
              </form>
            </>
          )}
        </section>
      </div>

      {/* New Message Modal */}
      {newMsgOpen &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-labelledby="tw-new-dm-title"
            onClick={() => setNewMsgOpen(false)}
            className="tw-fade-in fixed inset-0 z-[100] flex items-center justify-center bg-[var(--bg-backdrop)] p-4"
          >
            <div
              onClick={(event) => event.stopPropagation()}
              className="w-full max-w-[440px] overflow-hidden rounded-[16px] border border-[var(--border-primary)] bg-[var(--bg-elevated)] shadow-[var(--shadow-popover)]"
            >
              <div className="flex items-center justify-between border-b border-[var(--border-primary)] px-4 py-3">
                <div className="flex items-center gap-3">
                  <button
                    type="button"
                    onClick={() => setNewMsgOpen(false)}
                    aria-label="Close"
                    className="flex h-8 w-8 items-center justify-center rounded-full border-0 bg-transparent text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                  >
                    <CloseIcon size={18} />
                  </button>
                  <h2
                    id="tw-new-dm-title"
                    className="m-0 text-[18px] font-bold text-[var(--text-primary)]"
                  >
                    New message
                  </h2>
                </div>
              </div>

              <form onSubmit={(event) => void handleNewMessageSubmit(event)} className="p-4">
                <div className="flex items-center gap-2 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-primary)] px-3.5 py-2 focus-within:border-[var(--accent)]">
                  <SearchIcon size={17} className="shrink-0 text-[var(--text-secondary)]" />
                  <input
                    type="text"
                    value={handleInput}
                    autoFocus
                    onChange={(event) => {
                      setHandleInput(event.target.value);
                      if (newMsgError) setNewMsgError(null);
                    }}
                    placeholder="Enter @handle or search people"
                    aria-label="Recipient handle"
                    className="w-full min-w-0 border-0 bg-transparent text-[14px] text-[var(--text-primary)] outline-none placeholder:text-[var(--text-secondary)]"
                  />
                  <button
                    type="submit"
                    disabled={startingConv || handleInput.trim().replace(/^@+/, '').length === 0}
                    className="h-7 shrink-0 rounded-full border-0 bg-[var(--accent)] px-3.5 text-[13px] font-bold text-[var(--accent-text-on)] transition-colors hover:bg-[var(--accent-hover)] disabled:opacity-50"
                  >
                    {startingConv ? 'Opening…' : 'Next'}
                  </button>
                </div>

                {newMsgError && (
                  <p role="alert" className="mb-0 mt-2.5 text-[13px] text-[var(--danger)]">
                    {newMsgError}
                  </p>
                )}

                <div className="mt-3 max-h-[260px] overflow-y-auto">
                  {searchingPeople && peopleSuggestions.length === 0 ? (
                    <p className="m-0 px-2 py-3 text-[13px] text-[var(--text-secondary)]">
                      Searching accounts…
                    </p>
                  ) : peopleSuggestions.length > 0 ? (
                    <div className="flex flex-col">
                      {peopleSuggestions.map((person) => (
                        <button
                          key={person.id}
                          type="button"
                          disabled={startingConv}
                          onClick={() => void handleStartConversationWith(person.handle)}
                          className="flex w-full items-center gap-3 rounded-[10px] border-0 bg-transparent px-2.5 py-2 text-left transition-colors hover:bg-[var(--bg-hover)] disabled:opacity-50"
                        >
                          <Avatar user={person} size={36} hoverOverlay={false} />
                          <div className="min-w-0 flex-1">
                            <div className="truncate text-[14px] font-bold leading-5 text-[var(--text-primary)]">
                              {person.display_name}
                            </div>
                            <div className="truncate text-[13px] leading-4 text-[var(--text-secondary)]">
                              @{person.handle}
                            </div>
                          </div>
                        </button>
                      ))}
                    </div>
                  ) : handleInput.trim().length > 0 ? (
                    <p className="m-0 px-2 py-2 text-[13px] text-[var(--text-secondary)]">
                      Press Next to open a conversation with @{handleInput.trim().replace(/^@+/, '')}.
                    </p>
                  ) : (
                    <p className="m-0 px-2 py-2 text-[13px] text-[var(--text-secondary)]">
                      Type a handle to search accounts or start a conversation directly.
                    </p>
                  )}
                </div>
              </form>
            </div>
          </div>,
          document.body,
        )}
    </div>
  );
}
