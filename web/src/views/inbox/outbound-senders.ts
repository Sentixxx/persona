import { useCallback, useEffect, useRef, useState } from "react";
import { api, onCredentialChange } from "../../lib/api";
import { isDone, itemPath, type InboxItem } from "../../lib/inbox";
import { itemHeaders, MANAGER_HEADER, onDefaultManager, otherManager } from "../../lib/manager-choice";
import type { SenderOption } from "../../lib/types";

export const SENDERS_TTL_MS = 30_000;
export const MAX_SENDERS_CACHE_ENTRIES = 100;

export interface InboxSendersResponse {
  options?: SenderOption[];
  default_sender?: string;
}

export interface InboxSendersSnapshot {
  options: SenderOption[];
  defaultSender: string;
}

const EMPTY_SENDERS: InboxSendersSnapshot = { options: [], defaultSender: "" };

interface CacheEntry {
  at: number;
  data: InboxSendersSnapshot;
}

interface InFlightEntry {
  token: number;
  promise: Promise<InboxSendersSnapshot | null>;
}

const cache = new Map<string, CacheEntry>();
const inFlight = new Map<string, InFlightEntry>();
const invalidationListeners = new Map<string, Set<() => void>>();
const focusCleared = new WeakMap<Event, Set<string>>();
let nextToken = 0;

function clearSendersCache(): void {
  cache.clear();
  inFlight.clear();
}

if (typeof onCredentialChange === "function") {
  onCredentialChange(() => {
    clearSendersCache();
  });
}

if (typeof onDefaultManager === "function") {
  onDefaultManager(() => {
    clearSendersCache();
  });
}

function normalizedManager(manager?: string, headers?: Record<string, string>): string {
  const raw = headers?.[MANAGER_HEADER] ?? manager;
  return (typeof otherManager === "function" ? otherManager(raw) : raw) ?? "";
}

function itemScopeKey(itemId: string, manager?: string, headers?: Record<string, string>): string {
  return `${normalizedManager(manager, headers)}\0${itemId}`;
}

function cacheKeyOf(itemId: string, manager?: string, version?: number, headers?: Record<string, string>): string {
  return `${itemScopeKey(itemId, manager, headers)}\0${version === undefined ? "" : String(version)}`;
}

function sanitizeSendersResponse(raw: unknown): InboxSendersSnapshot {
  if (!raw || typeof raw !== "object") return EMPTY_SENDERS;
  const obj = raw as InboxSendersResponse;
  const options = Array.isArray(obj.options)
    ? obj.options.filter((o): o is SenderOption => Boolean(o && typeof o === "object" && typeof o.label === "string"))
    : [];
  const defaultSender = typeof obj.default_sender === "string" ? obj.default_sender : "";
  return { options, defaultSender };
}

function readFreshCache(key: string, now = Date.now()): InboxSendersSnapshot | null {
  const entry = cache.get(key);
  if (!entry) return null;
  if (now - entry.at >= SENDERS_TTL_MS) {
    cache.delete(key);
    return null;
  }
  return entry.data;
}

function writeCache(key: string, data: InboxSendersSnapshot, now = Date.now()): void {
  cache.delete(key);
  while (cache.size >= MAX_SENDERS_CACHE_ENTRIES) {
    const oldest = cache.keys().next().value;
    if (oldest === undefined) break;
    cache.delete(oldest);
  }
  cache.set(key, { at: now, data });
}

/** Whether a raw source name (e.g. on a task draft card before InboxItem loads) is an IM source supporting sender options. */
export function isEligibleSenderSource(source?: string): boolean {
  return source === "lark" || source === "larkcli";
}

/** Whether an open InboxItem is eligible for GET /api/v1/inbox/{id}/senders (mirrors server extractInboxOutboundSpec). */
export function isEligibleInboxSenderItem(item?: InboxItem): boolean {
  if (!item || isDone(item) || item.mail || item.doc || item.moment) return false;
  if (item.source === "lark" && item.lark && !item.connector) {
    return Boolean(item.lark.feed_id?.trim());
  }
  if (item.source === "larkcli" && item.connector?.can_reply) {
    return Boolean(item.connector.thread?.trim());
  }
  return false;
}

/** Error codes returned by /suggestion or /reply that mean cached sender options may be stale. */
export function isSenderInvalidationCode(code?: string): boolean {
  return code === "invalid_sender_selection"
    || code === "outbound_sender_changed"
    || code === "inbox_bot_not_in_chat"
    || code === "inbox_source_signed_out";
}

export interface FetchInboxSendersParams {
  itemId: string;
  manager?: string;
  version?: number;
  headers?: Record<string, string>;
  force?: boolean;
}

/** Lazily fetches GET /api/v1/inbox/{id}/senders with 30s TTL cache and in-flight Promise deduplication.
 *  Returns null on network/HTTP failure (e.g. 404 on an older hub) so callers fail open to default send without throwing. */
export function fetchInboxSenders({
  itemId,
  manager,
  version,
  headers,
  force = false,
}: FetchInboxSendersParams): Promise<InboxSendersSnapshot | null> {
  const key = cacheKeyOf(itemId, manager, version, headers);
  if (!force) {
    const cached = readFreshCache(key);
    if (cached) return Promise.resolve(cached);
    const pending = inFlight.get(key);
    if (pending) return pending.promise;
  } else {
    cache.delete(key);
    inFlight.delete(key);
  }

  const token = ++nextToken;
  const query = version !== undefined && Number.isInteger(version) && version >= 0
    ? `?version=${version}`
    : "";
  const reqHeaders = headers ?? itemHeaders(manager);
  const promise = api<InboxSendersResponse>(`${itemPath(itemId)}/senders${query}`, { headers: reqHeaders, dedupe: false })
    .then((res) => {
      const data = sanitizeSendersResponse(res);
      if (inFlight.get(key)?.token === token) {
        inFlight.delete(key);
        writeCache(key, data);
      }
      return data;
    })
    .catch(() => {
      if (inFlight.get(key)?.token === token) {
        inFlight.delete(key);
      }
      return null;
    });

  inFlight.set(key, { token, promise });
  return promise;
}

/** Evicts cached and in-flight sender entries for an inbox item and notifies mounted pickers to refresh. */
export function invalidateInboxSenders(itemId: string, manager?: string): void {
  const scope = itemScopeKey(itemId, manager);
  const prefix = `${scope}\0`;
  for (const key of [...cache.keys()]) {
    if (key.startsWith(prefix)) cache.delete(key);
  }
  for (const key of [...inFlight.keys()]) {
    if (key.startsWith(prefix)) inFlight.delete(key);
  }
  const listeners = invalidationListeners.get(scope);
  if (listeners) {
    for (const notify of [...listeners]) notify();
  }
}

/** Clears all cached sender entries, in-flight trackers, and listeners (test isolation). */
export function resetInboxSendersCacheForTests(): void {
  cache.clear();
  inFlight.clear();
  invalidationListeners.clear();
  nextToken = 0;
}

export interface UseInboxSendersParams {
  itemId?: string;
  manager?: string;
  version?: number;
  headers?: Record<string, string>;
  enabled: boolean;
  /** Re-fetch on window focus so changes made in Settings or chat membership apply immediately. Default true. */
  refreshOnFocus?: boolean;
}

export interface UseInboxSendersResult {
  options: SenderOption[];
  defaultSender: string;
  loading: boolean;
  refresh: () => void;
}

/** React hook that lazily loads GET /api/v1/inbox/{id}/senders only when `enabled` is true.
 *  Ignores stale responses across item/manager/version changes or unmount, keeps callers gated while
 *  loading and unlocks default send after older-hub 404 or empty options, and refreshes on focus or invalidation. */
export function useInboxSenders({
  itemId,
  manager,
  version,
  headers,
  enabled,
  refreshOnFocus = true,
}: UseInboxSendersParams): UseInboxSendersResult {
  const effectiveManager = normalizedManager(manager, headers);
  const activeKey = enabled && itemId ? cacheKeyOf(itemId, effectiveManager, version) : "";
  const [state, setState] = useState<{ key: string; data: InboxSendersSnapshot; loading: boolean }>(() => {
    if (!activeKey) return { key: "", data: EMPTY_SENDERS, loading: false };
    const cached = readFreshCache(activeKey);
    return cached
      ? { key: activeKey, data: cached, loading: false }
      : { key: activeKey, data: EMPTY_SENDERS, loading: true };
  });

  const seqRef = useRef(0);
  const headersRef = useRef(headers);
  headersRef.current = headers;

  const load = useCallback((force: boolean) => {
    if (!enabled || !itemId || !activeKey) return;
    const seq = ++seqRef.current;
    if (!force) {
      const cached = readFreshCache(activeKey);
      if (cached) {
        setState((prev) => (prev.key === activeKey && !prev.loading && prev.data === cached ? prev : { key: activeKey, data: cached, loading: false }));
        return;
      }
    }
    setState((prev) => ({
      key: activeKey,
      data: prev.key === activeKey ? prev.data : EMPTY_SENDERS,
      loading: true,
    }));
    void fetchInboxSenders({
      itemId,
      manager: effectiveManager || undefined,
      version,
      headers: headersRef.current,
      force,
    }).then((data) => {
      if (seqRef.current !== seq) return;
      setState((prev) => {
        if (data === null) {
          // On failure (e.g. older server 404 or transient network blip), keep existing same-key options if any,
          // or stay empty so default send is never broken on legacy hubs.
          return {
            key: activeKey,
            data: prev.key === activeKey ? prev.data : EMPTY_SENDERS,
            loading: false,
          };
        }
        return { key: activeKey, data, loading: false };
      });
    });
  }, [activeKey, effectiveManager, enabled, itemId, version]);

  useEffect(() => {
    if (!enabled || !itemId || !activeKey) {
      seqRef.current++;
      setState((prev) => (prev.key === "" && !prev.loading && prev.data === EMPTY_SENDERS ? prev : { key: "", data: EMPTY_SENDERS, loading: false }));
      return;
    }
    load(false);
    const scope = itemScopeKey(itemId, effectiveManager);
    // invalidateInboxSenders already evicted cache & inFlight before notifying; share one fresh request across siblings.
    const onInvalidate = () => load(false);
    let set = invalidationListeners.get(scope);
    if (!set) {
      set = new Set();
      invalidationListeners.set(scope, set);
    }
    set.add(onInvalidate);
    const onFocus = (e: Event) => {
      let cleared = focusCleared.get(e);
      if (!cleared) {
        cleared = new Set();
        focusCleared.set(e, cleared);
      }
      if (!cleared.has(activeKey)) {
        cleared.add(activeKey);
        cache.delete(activeKey);
        inFlight.delete(activeKey);
      }
      load(false);
    };
    if (refreshOnFocus && typeof window !== "undefined") {
      window.addEventListener("focus", onFocus);
    }
    return () => {
      seqRef.current++;
      set?.delete(onInvalidate);
      if (set && set.size === 0) invalidationListeners.delete(scope);
      if (refreshOnFocus && typeof window !== "undefined") {
        window.removeEventListener("focus", onFocus);
      }
    };
  }, [activeKey, effectiveManager, enabled, itemId, load, refreshOnFocus]);

  const refresh = useCallback(() => {
    load(true);
  }, [load]);

  const current = state.key === activeKey
    ? state
    : activeKey
      ? { data: readFreshCache(activeKey) ?? EMPTY_SENDERS, loading: !readFreshCache(activeKey) }
      : { data: EMPTY_SENDERS, loading: false };

  return {
    options: current.data.options,
    defaultSender: current.data.defaultSender,
    loading: current.loading,
    refresh,
  };
}
