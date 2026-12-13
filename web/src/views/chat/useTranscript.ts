import { conversationDeleted, onConversationDeleted } from "../../lib/conversation-deleted";
// A session's items: the newest page over HTTP, then live over the WebSocket (docs/protocol/protocol.md "Continuity of items").
import { startTransition, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { api, ApiError, errorText, isAbort, READ_TIMEOUT_MS, sessionHistoryNotFound, sessionPath } from "../../lib/api";
import { sessionLoadError } from "../../lib/session-link";
import { getState, listenSession, markConversationDeleted, send, type ItemsEvent } from "../../lib/store";
import { afterPull, afterPush, FRESH_TALLY, newestItemAt, notLive as tallyNotLive, RevWatch, shouldPull, type StaleTally } from "../../lib/stale-page";
import { insideFold, isAnswerText, isUserInput, mergeItems, segments, withoutFolded } from "../../lib/turns";
import { isEcho, type Sent } from "../../lib/echo";
import { chosenManager } from "../../lib/manager-choice";
import { discardFeedCache, discardMemoryPage, feedCacheScope, readFeedCache, readMemoryPage, writeFeedCache, writeMemoryPage, type FeedCache } from "../../lib/feed-cache";
import type { BranchSummary, Item, ItemsPage } from "../../lib/types";
import { createTextThrottle, type TextThrottle } from "../../ui/stream/throttle";
import { unlandedLive } from "../../lib/live-text";
import { clearLive } from "../../lib/live";
import { endPull, pullKey as gateKeyOf, resetPullGatesForTests, startPull } from "../../lib/pull-gate";
import { archivedNow } from "../../lib/agent-archives";
import { createItemCoalescer, type ItemCoalescer } from "../../lib/item-coalescer";

const PAGE = "turns=2&fold_work=1&lazy_images=1";
/** How often a page checks whether it is behind (a pure comparison; nothing is asked unless it is, lib/stale-page.ts). */
const STALE_TICK_MS = 2000;
// Give the reply item time to follow the idle status when the stream's end event is missing.
const IDLE_PREVIEW_GRACE_MS = 2000;
/** When each session was last asked for what its stream may have lost: kept across remounts, so reopening a page does not ask again at once. */
const lastPulls = new Map<string, number>();
/** After an older page fails, loadEarlier waits this long before asking again (scrolling at the top calls it on every tick), doubling up to the cap. */
const EARLIER_RETRY_MS = 3000;
const EARLIER_RETRY_MAX_MS = 30_000;
/** Coalesce live push cache writes so WS bursts do not serialize the main-chat cache on every frame. */
export const FEED_CACHE_SAVE_MS = 1000;
/** Batches at or above this size commit in a React transition so large backlog frames do not block input. */
const LARGE_ITEMS_BATCH_THRESHOLD = 100;
/** Batches at or above this estimated payload size commit in a React transition so ~512 KiB WS chunks with fewer than 100 items do not freeze the main thread. */
export const LARGE_ITEMS_BYTES_THRESHOLD = 64 * 1024;

function estimateValueBytes(value: unknown, limit: number, depth = 0): number {
  if (limit <= 0 || value == null) return 0;
  if (typeof value === "string") return value.length;
  if (typeof value !== "object" || depth >= 4) return 0;
  let total = 0;
  for (const v of Array.isArray(value) ? value : Object.values(value)) {
    total += estimateValueBytes(v, limit - total, depth + 1);
    if (total >= limit) return total;
  }
  return total;
}

export function estimateBatchBytes(batch: Item[], limit = LARGE_ITEMS_BYTES_THRESHOLD): number {
  let total = 0;
  for (const item of batch) {
    total += (item.text?.length ?? 0) + (item.image?.data?.length ?? 0) + (item.fold?.latest_thinking?.text?.length ?? 0);
    if (total >= limit) return total;
    if (item.tool_input) total += estimateValueBytes(item.tool_input, limit - total);
    if (total >= limit) return total;
  }
  return total;
}

export function isLargeItemsBatch(batch: Item[]): boolean {
  return batch.length >= LARGE_ITEMS_BATCH_THRESHOLD ||
    estimateBatchBytes(batch, LARGE_ITEMS_BYTES_THRESHOLD) >= LARGE_ITEMS_BYTES_THRESHOLD;
}

// Independent newest-page reads still share one commit order across views of a session. Otherwise an older response
// can land after a newer one and roll its own view and the shared page cache back to a stale snapshot.
interface PageReadHub {
  committed: number;
  reading: Set<AbortSignal>;
  listeners: Set<(page: ItemsPage) => void>;
  idle: Set<() => void>;
}
const pageReadHubs = new Map<string, PageReadHub>();
let nextPageReadTicket = 0;

function listenPageReads(key: string, listener: (page: ItemsPage) => void, onIdle: () => void): [PageReadHub, () => void] {
  let hub = pageReadHubs.get(key);
  if (!hub) {
    hub = { committed: 0, reading: new Set(), listeners: new Set(), idle: new Set() };
    pageReadHubs.set(key, hub);
  }
  hub.listeners.add(listener);
  hub.idle.add(onIdle);
  return [hub, () => {
    hub.listeners.delete(listener);
    hub.idle.delete(onIdle);
    if (!hub.listeners.size && pageReadHubs.get(key) === hub) pageReadHubs.delete(key);
  }];
}

function finishPageRead(hub: PageReadHub, signal: AbortSignal): void {
  if (!hub.reading.delete(signal) || hub.reading.size > 0) return;
  for (const fn of [...hub.idle]) fn();
}

function publishPageRead(key: string, ticket: number, page: ItemsPage): void {
  const hub = pageReadHubs.get(key);
  if (!hub || hub.committed > ticket) return;
  hub.committed = ticket;
  for (const listener of [...hub.listeners]) listener(page);
}

function pageReadSuperseded(key: string, ticket: number): boolean {
  return (pageReadHubs.get(key)?.committed ?? 0) > ticket;
}

interface EarlierRead {
  controller: AbortController;
  promise: Promise<symbol | undefined>;
  page?: symbol;
}

export function waitForEarlierRetry(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const settle = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", settle);
      resolve();
    };
    const timer = window.setTimeout(settle, ms);
    signal.addEventListener("abort", settle, { once: true });
  });
}

/** The first page refused because reading it would start the agent: one its engine let go (Paseo's closed and archived
 *  agents), which only a watched chat reads (docs/integrations/paseo.md "Content", #8132). The subscribe that follows
 *  loads it, and its backlog brings the page. */
const isNotLoaded = (e: unknown) => e instanceof ApiError && e.code === "not_loaded";

/** Tests only: forget the asks, as a fresh page load does (each sync case starts its clock at the same moment again). */
export function resetStalePullsForTests() {
  lastPulls.clear();
  resetPullGatesForTests();
}

export interface Transcript {
  items: Item[];
  /** Identity of the currently loaded history, independent of how many earlier pages are visible. */
  history?: string;
  /** Monotonic counter bumped whenever a full-page replacement commits (e.g. history rewrite or gap-fill fallback). */
  replaceEpoch?: number;
  /** Monotonic counter bumped whenever a newest-page read without a fallback commits. */
  pageEpoch?: number;
  /** True when live pushes or after_seq pulls arrived/recovered after the last newest-page read without a fallback. */
  liveUpdatedAfterPage?: boolean;
  /** A history rewrite / full-page replacement is currently in flight. */
  replacing?: boolean;
  loading: boolean;
  /** The hub's first page came or failed: until then a cached page says nothing about what went in since. */
  firstRead: boolean;
  /** The latest page came from a degraded durable-history fallback (`ItemsPage.fallback`) and may lag behind live items. */
  partial?: boolean;
  error: string;
  hasMore: boolean;
  loadingEarlier: boolean;
  /** Identifies the last older page applied to items. */
  earlierPage?: symbol;
  /** Returns the page's identity if older items were queued. Navigation may wait out a failed read's backoff. */
  loadEarlier: (options?: { waitForRetry: boolean }) => Promise<symbol | undefined>;
  expandFold: (fold: Item) => Promise<boolean | void>;
  /** The reply as it is written, before the transcript has it: the headless assistant's, or an agent's as Claude shows it
   *  (a Claude session Persona started; docs/integrations/claude-integration.md "Live replies"). "" for none. */
  streaming: string;
  /** The stream ended while its final transcript item is still on the way. */
  streamEnded?: boolean;
  /** Transcript cursor when the reply preview arrived. A newer user echo belongs to a different turn. */
  streamEndedThrough?: number;
  /** The stream keeps losing items (the page got them by asking): say so, with a reload. */
  notLive: boolean;
  /** A user-triggered reload is currently in flight. */
  reloading?: boolean;
  /** Detached rewound branches at the tail when no replacement message has been sent yet (#18238). */
  tailBranches?: BranchSummary[];
  reload: () => void;
  /** Silent background page read (no spinner or WS resubscribe unless history changed). */
  refresh?: () => Promise<void> | void;
}

/** One delta: the reply so far is throttled; "" (the turn's end) goes out at once and drops what was pending. */
export function applyDelta(t: TextThrottle, text: string): void {
  if (text) t.push(text);
  else t.flush("");
}

export interface TranscriptCache {
  scope: string;
  manager?: string;
}

/** Without `cache` (any chat but the main conversation) the page comes from this tab's memory. */
function cachedPage(mid: string, sid: string, cache?: TranscriptCache): FeedCache | null {
  if (!cache) return readMemoryPage(feedCacheScope(), mid, sid);
  const page = readFeedCache(cache.scope);
  return page?.machineID === mid && page.sessionID === sid && (page.manager ?? "") === (cache.manager ?? "") ? page : null;
}

/** `updatedAt` and `rev`: the session's `updated_at` and `rev` from the list (a subagent's `updated_at` from its parent's;
 *  it has no rev), what the stale-page check compares; the hub's `revs` event moves the rev too.
 *  `assistant`: a Persona conversation hands the preview over to the latest saved reply. An Agent's transcript
 *  replaces its live words by their start. */
const NO_TAIL_BRANCHES: BranchSummary[] = [];

export function useTranscript(mid: string, sid: string, opts: {
  starting?: boolean;
  updatedAt?: string;
  rev?: number;
  cache?: TranscriptCache;
  assistant?: boolean;
  idle?: boolean;
  /** The optimistic input where a new preview would appear. */
  pendingInput?: () => Sent | undefined;
  readOnly?: boolean;
  onFirstItemsRead?: () => void;
} = {}): Transcript {
  const [initial] = useState(() => cachedPage(mid, sid, opts.cache));
  const [items, setItems] = useState<Item[]>(initial?.items ?? []);
  const [loading, setLoading] = useState(!initial);
  const [firstRead, setFirstRead] = useState(false);
  const [partial, setPartial] = useState(false);
  const [error, setError] = useState("");
  // The latest page's read is unanswered or said its computer can't find this history (#11450): no older page is read,
  // which would answer an empty one, end paging and take the error away.
  const historyMissing = useRef(false);
  const [hasMore, setHasMore] = useState(initial?.hasMore ?? false);
  const hasMoreRef = useRef(hasMore);
  const updateHasMore = useCallback((next: boolean) => {
    hasMoreRef.current = next;
    setHasMore(next);
  }, []);
  const [loadingEarlier, setLoadingEarlier] = useState(false);
  const [earlierPage, setEarlierPage] = useState<symbol>();
  const [replaceEpoch, setReplaceEpoch] = useState(0);
  const [pageEpoch, setPageEpoch] = useState(0);
  const [liveUpdatedAfterPage, setLiveUpdatedAfterPage] = useState(false);
  const [streaming, setStreaming] = useState("");
  const [streamEndedThrough, setStreamEndedThrough] = useState<number>();
  const settleIdlePreview = useRef<((preview: string) => void) | undefined>(undefined);
  const reread = useRef<(silent?: boolean) => Promise<void>>(() => Promise.resolve());
  const replacing = useRef(false);
  const [isReplacing, setIsReplacing] = useState(false);
  const setReplacing = useCallback((next: boolean) => {
    replacing.current = next;
    setIsReplacing(next);
  }, []);
  const [notLive, setNotLive] = useState(false);
  const [reloading, setReloading] = useState(false);
  const [tailBranches, setTailBranches] = useState<BranchSummary[]>(NO_TAIL_BRANCHES);
  const cacheScope = opts.cache?.scope;
  const cacheManager = opts.cache?.manager ?? "";
  const memoryScope = cacheScope ? null : feedCacheScope();
  // This is only the latest page and its live additions, never older pages or expanded folds.
  const snapshot = useRef<{ scope: string; page: FeedCache } | null>(initial && cacheScope ? { scope: cacheScope, page: initial } : null);
  const updatedAt = useRef(opts.updatedAt);
  updatedAt.current = opts.updatedAt;
  const rev = useRef(opts.rev);
  rev.current = opts.rev;
  const revWatch = useRef<RevWatch | null>(null); // the shown conversation's, for the list's rev as it changes
  const covered = useRef(0); // the last transcript line we have without a gap
  const history = useRef("");
  const itemsRef = useRef<Item[]>([]);
  itemsRef.current = items;
  const pendingInput = useRef(opts.pendingInput);
  pendingInput.current = opts.pendingInput;
  const activeSessionKey = useRef("");
  const preservedSameSession = useRef<{ key: string; items: Item[]; history: string; hasMore: boolean } | null>(null);
  const gapTimer = useRef<number | undefined>(undefined);
  // Bumped whenever the shown conversation starts over (another session, or the file was rewritten): an older page or a
  // fold asked for before that is dropped when it lands, so it never merges into the conversation shown by then.
  const generation = useRef(0);
  const earlierInFlight = useRef<EarlierRead | null>(null);
  const expanded = useRef(new Map<string, Item["fold"]>());
  const rewrite = useRef<(history?: string) => void>(() => {}); // the effect's cache invalidation, shared with older-page reads below
  // The back-off after a failed older page: when loadEarlier may ask again, and how long the last wait was.
  const earlierRetryAt = useRef(0);
  const earlierWait = useRef(0);
  // The live text (the whole message so far: the assistant's about every 80 ms, an agent's a batch of lines at a time;
  // "" when it ends) re-renders the chat at most once per throttle interval (ui/stream/throttle.ts), the last one never
  // dropped; the end and the reply's item at once. Only the newest items touch it: an older page or an opened fold is
  // never the reply being written.
  const deltas = useRef<TextThrottle>(null!);
  deltas.current ??= createTextThrottle(setStreaming);
  const assistant = Boolean(opts.assistant);
  // Read-only audit views page over HTTP but never subscribe/unsubscribe or otherwise act as the visible chat.
  const readOnly = opts.readOnly === true;
  // an agent's last delta as it came, and what of it the page shows (lib/live-text.ts)
  const liveRaw = useRef("");
  const liveShown = useRef("");
  const coalescer = useRef<ItemCoalescer | null>(null);

  const apply = useCallback((batch: Item[], after?: () => void) => {
    if (!batch.length) {
      after?.();
      return;
    }
    if (isLargeItemsBatch(batch)) {
      startTransition(() => {
        setItems((have) => mergeItems(have, batch));
        after?.();
      });
      return;
    }
    setItems((have) => mergeItems(have, batch));
    after?.();
  }, []);

  const invalidateHistoryReads = useCallback(() => {
    generation.current++;
    expanded.current.clear();
    const earlier = earlierInFlight.current;
    earlierInFlight.current = null;
    earlier?.controller.abort();
    earlierRetryAt.current = 0;
    earlierWait.current = 0;
  }, []);

  useLayoutEffect(() => {
    // A caller arriving after HTTP completes but before these items commit still joins that page.
    if (earlierPage && earlierInFlight.current?.page === earlierPage) earlierInFlight.current = null;
  }, [earlierPage]);

  useLayoutEffect(() => {
    let dead = false;
    let pageRequest = 0;
    let onFirstItemsRead = opts.onFirstItemsRead;
    let subscribed = false;
    let replacementReplay: ItemsEvent | undefined;
    let pendingDelta: string | undefined;
    let pendingEnd = false;
    let savePending = false;
    let saveTimer: number | undefined;
    let saveIdle: number | undefined;
    const cancelSave = () => {
      savePending = false;
      if (saveTimer !== undefined) {
        clearTimeout(saveTimer);
        saveTimer = undefined;
      }
      if (saveIdle !== undefined) {
        window.cancelIdleCallback?.(saveIdle);
        saveIdle = undefined;
      }
    };
    setReplacing(false);
    const pageReadKey = sessionPath(mid, sid);
    const ctl = new AbortController();
    let pullCtl: AbortController | undefined;
    let pendingGapFill = false;
    let afterCoalescedItems: (() => void) | undefined;
    const itemCoalescer = createItemCoalescer((batch) => {
      const after = afterCoalescedItems;
      afterCoalescedItems = undefined;
      apply(batch, after);
    });
    coalescer.current = itemCoalescer;
    // Older pages and folds still on their way were asked for from what is shown now: they must not land on what replaces it.
    const disownReads = () => {
      invalidateHistoryReads();
      setEarlierPage(undefined);
      setLoadingEarlier(false);
    };
    const offDeleted = onConversationDeleted((machine, session) => {
      if (machine !== mid || session !== sid) return;
      dead = true;
      cancelSave();
      pendingGapFill = false;
      finishPageRead(pageHub, ctl.signal);
      pullCtl?.abort();
      ctl.abort();
      itemCoalescer.cancel();
      if (coalescer.current === itemCoalescer) coalescer.current = null;
      disownReads();
      snapshot.current = null;
      preservedSameSession.current = null;
      clearTimeout(emptyConfirmTimer);
      emptyConfirmTimer = undefined;
      emptyConfirmKey = "";
      setItems([]);
      setTailBranches(NO_TAIL_BRANCHES);
      setStreaming("");
      deltas.current.cancel();
      if (!readOnly) send({ type: "unsubscribe", machine_id: mid, session_id: sid });
    });
    disownReads();
    const kept = snapshot.current;
    const cached = cacheScope && kept?.scope === cacheScope && kept.page.machineID === mid && kept.page.sessionID === sid && (kept.page.manager ?? "") === cacheManager
      ? kept.page : cachedPage(mid, sid, opts.cache);
    const sessionKey = `${cacheScope ?? memoryScope ?? feedCacheScope() ?? ""}\0${cacheManager}\0${mid}\0${sid}`;
    const sameSession = activeSessionKey.current === sessionKey && preservedSameSession.current?.key === sessionKey
      ? preservedSameSession.current : null;
    activeSessionKey.current = sessionKey;
    preservedSameSession.current = null;
    const seed = sameSession ?? cached;
    setItems(seed?.items ?? []);
    setTailBranches(NO_TAIL_BRANCHES);
    setLoading(!seed);
    setFirstRead(false);
    setPartial(false);
    setPageEpoch(0);
    setLiveUpdatedAfterPage(false);
    setError("");
    historyMissing.current = false;
    updateHasMore(seed?.hasMore ?? false);
    setStreamEndedThrough(undefined);
    deltas.current.flush("");
    liveRaw.current = liveShown.current = "";
    covered.current = 0;
    history.current = seed?.history ?? "";
    setNotLive(false);
    setReloading(false);
    let tally: StaleTally = FRESH_TALLY;
    let lastArrival = Date.now();
    let visibleSince = 0;
    let reloadInFlight: Promise<void> | null = null;
    let emptyConfirmTimer: number | undefined;
    let emptyConfirmKey = "";
    let hasTailBranches = false;
    const applyTailBranches = (next: BranchSummary[]) => {
      const normalized = next.length ? next : NO_TAIL_BRANCHES;
      hasTailBranches = normalized.length > 0;
      setTailBranches(normalized);
    };
    let ready = false; // the newest read has settled
    let authoritative = false;
    let everAuthoritative = Boolean(sameSession?.history); // a newest page was actually received for this history
    let partialPage = false; // the newest committed page came from a degraded durable fallback
    let pulling = false;
    let checkedFor: string | undefined;
    // Starts from the rev the first read below covers: a move heard while that read is on its way is asked about.
    const revs = new RevWatch(rev.current);
    revWatch.current = revs;
    const pullKey = `${mid}/${sid}`;
    let latest = seed?.items ?? [];
    let latestMore = seed?.hasMore ?? false;
    let pendingItems: Item[] = []; // pushes after the HTTP request started win over its answer
    let pendingSpans: { from?: number; to?: number; first?: number; last?: number; more?: boolean }[] = [];
    let pendingHistory = "";
    // The first read was refused as not_loaded (isNotLoaded): the chat keeps loading until the subscribe's items come,
    // instead of showing the refusal for the second or three the load takes (#8321). It shows the refusal, with Retry,
    // only when none came within a read's time (this timer): past the hub's own limits for a backlog (the watch's, then
    // the read's), so a backlog the hub could not read shows then too.
    let refused: number | undefined;
    const endRefused = (error = "") => {
      clearTimeout(refused);
      refused = undefined;
      setError(error);
      setLoading(false);
      setFirstRead(true);
    };
    const recovered = () => {
      historyMissing.current = false;
      setError("");
    };
    const markPartial = (gapFill = false) => {
      partialPage = true;
      setPartial(true);
      setNotLive(true);
      if (gapFill) {
        cancelSave();
        if (covered.current > 0) queueGapFill();
      }
    };
    const clearPending = (nextHistory = "") => {
      replacementReplay = undefined;
      pendingItems = [];
      pendingSpans = [];
      pendingHistory = nextHistory;
      pendingDelta = undefined;
      pendingEnd = false;
    };
    // The newest page may start after everything the cached one holds, with turns missing between them: showing both
    // would hide that hole, so the page takes over and older history loads on scroll.
    const skipsCached = (page: Item[]) => page.length > 0 && page[0].seq > (seed?.items.at(-1)?.seq ?? Infinity);
    const save = () => {
      if (!cacheScope) {
        writeMemoryPage(memoryScope, { machineID: mid, sessionID: sid, items: latest, hasMore: latestMore, history: history.current || undefined });
        return;
      }
      if ((chosenManager() ?? "") !== cacheManager) return;
      // The store may have accepted a new main before React unmounts this chat. Its old request must not
      // recreate the discarded cache in that interval, even though the credential scope is unchanged.
      const assistant = getState().assistant;
      if (assistant && (assistant.main !== sid || assistant.machine_id !== mid)) return;
      const page: FeedCache = { machineID: mid, sessionID: sid, manager: cacheManager, items: latest, hasMore: latestMore, history: history.current || undefined };
      snapshot.current = { scope: cacheScope, page };
      writeFeedCache(cacheScope, page);
    };
    const flushSave = () => {
      const pending = savePending;
      cancelSave();
      if (!pending || dead || replacing.current || !ready) return;
      save();
    };
    const scheduleSave = () => {
      savePending = true;
      if (saveTimer !== undefined || saveIdle !== undefined) return;
      saveTimer = window.setTimeout(() => {
        saveTimer = undefined;
        if (!savePending || dead || replacing.current || !ready) return;
        if (typeof window.requestIdleCallback === "function") {
          saveIdle = window.requestIdleCallback(() => {
            saveIdle = undefined;
            flushSave();
          }, { timeout: FEED_CACHE_SAVE_MS });
        } else {
          flushSave();
        }
      }, FEED_CACHE_SAVE_MS);
    };
    const recordPending = (e: Pick<ItemsEvent, "items" | "from_seq" | "to_seq" | "more_after">) => {
      const b = e.items ?? [];
      pendingItems = mergeItems(pendingItems, b);
      if (b.length || e.from_seq !== undefined || e.to_seq !== undefined || e.more_after) {
        pendingSpans.push({ from: e.from_seq, to: e.to_seq, first: b[0]?.seq, last: b.at(-1)?.seq, more: e.more_after });
      }
    };
    const remember = (batch: Item[], gap = false) => {
      latest = mergeItems(latest, batch);
      if (gap) cancelSave();
      else if (ready) scheduleSave(); // a page with a hole is not kept: the fill saves once it is closed
    };
    // Keep this session's last committed view on screen while the new history is read. Old answers to
    // page, fold and gap reads cannot join it. The socket keeps collecting pushes for the replacement.
    const rewritten = (nextHistory = "") => {
      disownReads();
      cancelSave();
      itemCoalescer.cancel();
      setReplacing(true);
      authoritative = false;
      ready = false;
      latest = [];
      clearPending(nextHistory);
      pendingGapFill = false;
      pullCtl?.abort();
      clearTimeout(gapTimer.current);
      gapTimer.current = undefined;
      if (cacheScope) discardFeedCache(cacheScope);
      else discardMemoryPage(memoryScope, mid, sid);
      snapshot.current = null;
      void readPage(!subscribed);
    };
    rewrite.current = rewritten;

    // The live text against the newest items, after they changed (`batch`) or a delta came: the assistant's ends at
    // its reply's item; an agent's shows what of its message the latest one does not hold (lib/live-text.ts).
    const isTurnWork = (item: Item) =>
      item.role === "assistant" || item.kind === "tool_use" || item.kind === "tool_result" || item.kind === "thinking" || item.kind === "fold";
    const savedReply = (rows: readonly Item[], prior?: Item) => {
      // Narration before later work belongs in the tool summary. A late tool result by itself can
      // follow a finished reply. The item cursor can also advance without carrying the reply.
      const tail = rows.findLast((item) => isAnswerText(item) || item.kind === "tool_use" ||
        item.kind === "thinking" || item.kind === "fold" || item.wake || (!item.queued && isUserInput(item)));
      return tail && isAnswerText(tail) && !tail.narration && !tail.codex_heartbeat_quiet &&
        (tail.id !== prior?.id || tail.text !== prior?.text) ? tail : undefined;
    };
    let liveThrough = 0;
    let liveEnded = false;
    let liveInput: string | undefined;
    let liveInputClientMsgId: string | undefined;
    let livePendingInput: Sent | undefined;
    let livePriorAnswer: Item | undefined;
    const echoesPendingInput = (sent: Sent | undefined, input: Item, rows: Item[]) => {
      if (!sent) return false;
      if (input.client_msg_id && sent.id) return input.client_msg_id === sent.id;
      // Without a tag on both sides, use the sending bubble's words, attachments and time check.
      const record = input.id.split("#")[0];
      const blocks = rows.filter((item) => !item.queued &&
        isUserInput(item) && item.id.split("#")[0] === record);
      const user = segments(blocks).at(-1)?.user;
      return user !== undefined && isEcho(sent, user);
    };
    const forgetLive = () => {
      liveEnded = false;
      liveInput = undefined;
      liveInputClientMsgId = undefined;
      livePendingInput = undefined;
      livePriorAnswer = undefined;
      liveRaw.current = liveShown.current = "";
    };
    const publishLive = () => {
      deltas.current.flush(liveShown.current);
      setStreamEndedThrough(liveEnded ? liveThrough : undefined);
    };
    const commitLiveWithItems = (batch: Item[]) => {
      afterCoalescedItems = publishLive;
      itemCoalescer.push(batch, true);
      // With no buffered items, the coalescer has nothing to publish.
      if (afterCoalescedItems) {
        afterCoalescedItems = undefined;
        publishLive();
      }
    };
    const endLive = () => {
      forgetLive();
      publishLive();
    };
    const settleLive = () => {
      // A replay can arrive after its reply. Compare against the rendered transcript so retiring it
      // cannot get ahead of a saved item that is still queued for a React transition.
      const reply = assistant && !livePendingInput ? savedReply(itemsRef.current) : undefined;
      const alreadySaved = Boolean(reply && !unlandedLive(liveRaw.current, [reply]));
      if (alreadySaved) endLive();
      else {
        liveEnded = true;
        publishLive();
      }
      return alreadySaved;
    };
    settleIdlePreview.current = (preview) => {
      // The stream throttle may already hold newer text than the value that armed this timer.
      if (dead || liveShown.current !== preview || liveEnded) return;
      if (settleLive()) return;
      // A newest-page read can recover a missing reply even at an already covered sequence.
      if (replacing.current || pageHub.reading.size) return;
      void reread.current(true);
    };
    // Preserve an active or ended live preview across a history rotation (such as tail graduation)
    // when the replacement page still ends on the same unanswered turn.
    const reconcileLiveOnReplace = (nextItems: Item[], pageToSeq: number) => {
      if (!liveRaw.current || !nextItems.length || pendingDelta) return endLive();
      const lastInputIdx = nextItems.findLastIndex((i) => !i.queued && isUserInput(i));
      if (lastInputIdx < 0) return endLive();
      const lastInput = nextItems[lastInputIdx];
      const inputMessage = lastInput.id.split("#")[0];
      const tail = nextItems.slice(lastInputIdx + 1);
      const pendingEcho = echoesPendingInput(livePendingInput, lastInput, nextItems);
      if (livePendingInput !== undefined && !pendingEcho) {
        if (lastInput.seq <= liveThrough) return;
        return endLive();
      }
      const matchesInput = liveInput === undefined
        ? (!liveEnded || pendingEcho || tail.some(isTurnWork))
        : (inputMessage === liveInput || (liveInputClientMsgId !== undefined && lastInput.client_msg_id === liveInputClientMsgId));
      const answered = assistant ? savedReply(tail, livePriorAnswer) : !unlandedLive(liveRaw.current, nextItems);
      if (!matchesInput || answered) return endLive();
      liveInput = inputMessage;
      liveInputClientMsgId = lastInput.client_msg_id ?? (pendingEcho ? livePendingInput?.id : undefined);
      livePendingInput = undefined;
      livePriorAnswer = savedReply(tail);
      liveThrough = Math.max(pageToSeq, nextItems.at(-1)?.seq ?? lastInput.seq);
      if (liveEnded) setStreamEndedThrough(liveThrough);
    };
    // Update the projection now; its publication shares the items' React priority.
    const matchLiveItems = (batch: Item[]): boolean => {
      if (!liveRaw.current || !batch.length) return false;
      let updated = false;
      // A preview without an input can claim a late echo. Once bound, the next input supersedes it,
      // even when the previous turn's end marker has not arrived yet.
      const input = batch.findLast((i) => i.seq > liveThrough && !i.queued && isUserInput(i));
      if (input) {
        const message = input.id.split("#")[0];
        const pendingEcho = echoesPendingInput(livePendingInput, input, latest);
        const anotherInput = livePendingInput !== undefined ? !pendingEcho :
          message !== liveInput && (liveInput !== undefined ||
            (liveEnded && !batch.some((i) => i.seq >= input.seq && i.id !== input.id && isTurnWork(i))));
        if (anotherInput) {
          forgetLive();
          return true;
        }
        liveInput = message;
        liveInputClientMsgId = input.client_msg_id ?? (pendingEcho ? livePendingInput?.id : undefined);
        livePendingInput = undefined;
        livePriorAnswer = undefined;
        liveThrough = input.seq;
        updated = liveEnded;
      }
      if (assistant) {
        const reply = savedReply(latest, livePriorAnswer);
        if (reply && batch.some((i) => i.id === reply.id)) {
          forgetLive();
          return true;
        }
        return updated;
      }
      const want = unlandedLive(liveRaw.current, latest);
      if (!want) {
        forgetLive();
        return true;
      }
      if (want === liveShown.current) return updated;
      liveShown.current = want;
      return true;
    };
    const onDelta = (text: string) => {
      if (dead) return;
      if (replacing.current) {
        if (text) pendingDelta = text;
        pendingEnd = !text;
        return;
      }
      lastArrival = Date.now();
      if (text && tally !== FRESH_TALLY) {
        tally = afterPush(tally);
        if (!partialPage) setNotLive(false);
      }
      if (!text) {
        if (!liveRaw.current || liveEnded) return;
        // The end marker settles the preview's activity. The saved reply or a newer turn owns its removal.
        settleLive();
        return;
      }
      if (liveEnded && text === liveRaw.current) return;
      if (!liveRaw.current || liveEnded) {
        liveThrough = Math.max(covered.current, latest.at(-1)?.seq ?? 0);
        const boundary = latest.findLast((item) => !item.queued &&
          (isUserInput(item) || isAnswerText(item)));
        livePendingInput = pendingInput.current?.();
        liveInput = !livePendingInput && boundary && isUserInput(boundary) ? boundary.id.split("#")[0] : undefined;
        liveInputClientMsgId = liveInput ? boundary?.client_msg_id : undefined;
        livePriorAnswer = boundary && !isUserInput(boundary) ? boundary : undefined;
      }
      liveEnded = false;
      setStreamEndedThrough(undefined);
      liveRaw.current = text;
      const want = assistant ? text : unlandedLive(text, latest);
      const shown = liveShown.current;
      liveShown.current = want;
      if (!want) forgetLive();
      if (want !== text) {
        if (want !== shown) commitLiveWithItems([]);
        else itemCoalescer.flush();
      } else if (want !== shown) {
        applyDelta(deltas.current, want);
      }
    };
    const replayLive = (text: string | undefined, ended: boolean, read: Item[] = []) => {
      // The replacement page can already contain the reply whose terminal snapshot was buffered during the read.
      if (text) {
        const outgoing = pendingInput.current?.();
        const input = outgoing && read.findLast((item) => !item.queued && isUserInput(item));
        const sameTurn = !outgoing || (input && echoesPendingInput(outgoing, input, read));
        const reply = ended && assistant && sameTurn ? savedReply(read) : undefined;
        if (!reply || unlandedLive(text, [reply])) onDelta(text);
      }
      if (ended) onDelta("");
    };

    const subscribe = () => {
      if (readOnly || dead || conversationDeleted(mid, sid)) return;
      send({ type: "subscribe", machine_id: mid, session_id: sid, since_seq: (!replacing.current && covered.current) || undefined, lazy_images: true, fold_work: true });
      subscribed = true;
    };

    // Items after what we have, a page at a time (past 8 the newest page is cheaper); how many of them were new.
    const pull = async (): Promise<number> => {
      const version = pageRequest;
      const sent = revs.sending();
      const sig = (pullCtl = new AbortController()).signal;
      let fresh = 0;
      for (let n = 0; n < 8 && !dead && !sig.aborted; n++) {
        const p = await api<ItemsPage>(`${pageReadKey}/items?after_seq=${covered.current}&lazy_images=1`, { signal: sig, dedupe: false });
        if (dead || version !== pageRequest || sig.aborted) return fresh;
        const isFallback = Boolean(p.fallback);
        if (p.history && history.current && p.history !== history.current) {
          if (isFallback) { markPartial(); return fresh; }
          rewritten(p.history);
          return fresh;
        }
        const got = p.items ?? [];
        // Not what the stream brought while this was on its way or already delivered past a gap: not a miss.
        const knownIds = new Set(latest.map((i) => i.id));
        fresh += got.filter((i) => i.seq > covered.current && !knownIds.has(i.id)).length;
        remember(got, Boolean(p.more_after) || isFallback);
        if (got.length) {
          itemCoalescer.flush();
          apply(got, matchLiveItems(got) ? publishLive : undefined);
          setLiveUpdatedAfterPage(true);
        }
        if (p.to_seq) covered.current = Math.max(covered.current, p.to_seq);
        lastArrival = Date.now();
        if (isFallback) { markPartial(); return fresh; }
        if (!p.more_after) {
          const recoveredPartial = partialPage;
          partialPage = false;
          setPartial(false);
          authoritative = everAuthoritative = true;
          revs.answered(sent);
          if (recoveredPartial) {
            setLiveUpdatedAfterPage(true);
            if (!got.length) scheduleSave();
            if (!tallyNotLive(tally)) setNotLive(false);
          }
          return fresh;
        }
      }
      if (!dead && version === pageRequest && !sig.aborted) rewritten(history.current);
      return fresh;
    };
    // Every automatic read of what came after goes through the session's gate (lib/pull-gate.ts): one at a time across
    // this tab's views of the session, and after a failure the next waits longer (#13677).
    const gateKey = gateKeyOf("after", mid, sid);
    const pullBlocked = () => dead || !ready || replacing.current || pageHub.reading.size > 0;
    const gatedPull = (): Promise<number> | undefined => {
      if (pullBlocked() || startPull(gateKey, Date.now()) > 0) return undefined;
      return pull().then(
        (fresh) => { endPull(gateKey, "ok", Date.now()); return fresh; },
        (e: unknown) => { endPull(gateKey, isAbort(e) ? "aborted" : "failed", Date.now()); throw e; },
      );
    };
    const queueGapFill = () => {
      if (dead || replacing.current) return;
      // Defer gap fills discovered while any readPage() is in flight (including commitPage() itself) until reads settle.
      if (!ready || pageHub.reading.size > 0) {
        pendingGapFill = true;
        return;
      }
      pendingGapFill = false;
      // Schedule once per gap so frequent pushes cannot postpone the fill.
      gapTimer.current ??= window.setTimeout(() => {
        gapTimer.current = undefined;
        if (dead || replacing.current) return;
        if (!ready || pageHub.reading.size > 0) {
          pendingGapFill = true;
          return;
        }
        void gatedPull()?.catch(() => {});
      }, 1500);
    };
    const keepExpanded = (batch: Item[]) => batch.filter(i => {
      const open = expanded.current.get(i.id);
      return !open || !i.fold || open.through_seq !== i.fold.through_seq || open.through_id !== i.fold.through_id;
    });

    // The safety net (lib/stale-page.ts): the list says the transcript grew past what we hold and no push came. Not while
    // a refused first read waits for the backlog, while any view of this session is already running readPage(), or before
    // a first page/replay established an authoritative cursor (avoiding after_seq=0 full scans after a slow timeout).
    const checkStale = () => {
      if (pullBlocked() || refused || (!authoritative && !covered.current)) return;
      const now = Date.now();
      const asked = updatedAt.current;
      if (!shouldPull({
        updatedAt: asked, lastItemAt: newestItemAt(itemsRef.current), revUnread: revs.unread || partialPage, revMovedAt: revs.movedAt, lastArrival,
        visibleSince, lastPull: lastPulls.get(pullKey) ?? 0, checkedFor, now, visible: document.visibilityState === "visible", pulling,
      })) return;
      // An archived session gets no new lines: nothing to catch up on, and on a slow link every ask costs (#13677).
      if (archivedNow(mid, sid)) return;
      const asking = gatedPull();
      if (!asking) return; // another view of it is asking, or the last ask failed and the wait is not over
      lastPulls.set(pullKey, now);
      pulling = true;
      asking
        .then((fresh) => {
          if (!partialPage) checkedFor = asked;
          tally = afterPull(tally, partialPage ? "failed" : fresh > 0 ? "found" : "empty", Date.now());
        })
        .catch((e) => {
          if (!isAbort(e)) tally = afterPull(tally, "failed", Date.now());
        })
        .finally(() => {
          pulling = false;
          // The next ask is timed from when this one ended: a slow ask (29.5 s) no longer lets the next go at once.
          lastPulls.set(pullKey, Date.now());
          if (!dead) setNotLive(partialPage || tallyNotLive(tally));
        });
    };
    const staleTimer = window.setInterval(checkStale, STALE_TICK_MS);
    const onVisibility = () => {
      if (document.visibilityState === "hidden") flushSave();
      else visibleSince = Date.now();
    };
    document.addEventListener("visibilitychange", onVisibility);
    window.addEventListener("pagehide", flushSave);

    const onItems = (e: ItemsEvent) => {
      if (dead) return;
      const known = replacing.current ? pendingHistory : history.current;
      if (e.history && known && e.history !== known) {
        if (e.fallback && itemsRef.current.length > 0) { markPartial(true); return; }
        if (!replacing.current && e.has_more !== undefined && !e.fallback) {
          commitPage(e, true);
          endRefused();
          return;
        }
        rewritten(e.history);
      }
      if (replacing.current) {
        if (e.history) pendingHistory = e.history;
        // A replay counted back from the end can stand in for the replacement's page, so it must name that
        // history. Older nodes tag no span (hub itemSpan): their pre-page backlog (from_seq 0, possibly empty)
        // may still describe the superseded file, and accepting it would flash the kept view back to old items
        // and merge them into the replacement as pending pushes. Split at the frame budget, only the first
        // chunk carries has_more while every chunk keeps backlog, so that flag drops the continuations too.
        // The replacement's own page or a replay carrying its token settles the history.
        if ((e.has_more !== undefined || e.backlog) && !e.history) return;
        recordPending(e);
        if (e.has_more !== undefined && !e.fallback) replacementReplay = e;
        if (ready && replacementReplay) {
          // A failed/refused GET may recover from the authoritative newest page on the socket.
          commitPage(replacementReplay, true);
          endRefused();
        }
        return;
      }
      const batch = e.items ?? [];
      if (e.fallback && itemsRef.current.length > 0 && e.has_more !== undefined && batch.length > 0 && batch[batch.length - 1].seq < itemsRef.current[0].seq) {
        markPartial(true);
        return;
      }
      if (e.history) history.current = e.history;
      if (!ready && e.history) pendingHistory = e.history;
      if (refused) endRefused(); // the watch brings the chat its first read could not
      let visible = batch;
      const replay = e.has_more !== undefined && authoritative;
      let replacedCache = false;
      let commitReplay: (() => void) | undefined;
      if (e.has_more !== undefined) {
        latestMore = e.has_more;
        recovered();
        // The first replay can stand in for a failed read. Later replays describe only the newest two turns.
        const skips = !replay && skipsCached(batch);
        replacedCache = skips;
        if (skips) itemCoalescer.cancel();
        else itemCoalescer.flush();
        if (skips) disownReads();
        latest = skips ? [] : withoutFolded(latest, batch);
        if (replay) visible = keepExpanded(batch);
        if (!e.fallback) authoritative = everAuthoritative = true;
        if (skips || visible.length) {
          const update = (have: Item[]) => mergeItems(skips ? [] : withoutFolded(have, visible), visible);
          commitReplay = () => {
            if (!replay) updateHasMore(latestMore);
            if (skips) setReplaceEpoch((n) => n + 1);
            setItems(update);
          };
        } else if (!replay) {
          updateHasMore(latestMore);
        }
      }
      const gap = !replacedCache && covered.current > 0 && ((e.from_seq ?? covered.current) > covered.current || (replay && batch.length > 0 && batch[0].seq > covered.current + 1));
      const clearedPartial = partialPage && !e.fallback && !gap && !e.more_after && e.has_more !== undefined;
      if (e.fallback) {
        partialPage = true;
        setPartial(true);
        setNotLive(true);
        cancelSave();
      } else if (clearedPartial) {
        partialPage = false;
        setPartial(false);
      }
      if (!ready) recordPending(e);
      remember(e.items ?? [], gap || partialPage);
      const liveHandoff = matchLiveItems(batch);
      if (commitReplay) {
        const commitItems = commitReplay;
        const commit = () => {
          commitItems();
          if (liveHandoff) publishLive();
        };
        if (isLargeItemsBatch(visible)) startTransition(commit);
        else commit();
      }
      lastArrival = Date.now();
      if (e.items?.length && tally !== FRESH_TALLY) {
        tally = afterPush(tally); // the stream works
      }
      if (!partialPage && !gap && !tallyNotLive(tally) && (clearedPartial || e.items?.length || e.has_more !== undefined)) {
        setNotLive(false);
      }
      const tail = (e as ItemsPage).tail_branches;
      if (tail !== undefined) applyTailBranches(tail);
      else if (e.has_more === undefined && batch.some((i) => isUserInput(i) && !i.queued)) {
        const hadTail = hasTailBranches;
        applyTailBranches(NO_TAIL_BRANCHES);
        if (hadTail) void reread.current(true);
      }
      if (e.has_more === undefined) {
        if (batch.length) setLiveUpdatedAfterPage(true);
        if (liveHandoff) commitLiveWithItems(visible);
        else itemCoalescer.push(visible);
      }
      if (!gap && e.to_seq && (ready || authoritative)) covered.current = Math.max(replacedCache ? 0 : covered.current, e.to_seq);
      if (gap || e.more_after || (e.fallback && covered.current > 0)) queueGapFill();
    };

    const off = listenSession(mid, sid, {
      items: onItems,
      delta: onDelta,
      rev: (r) => {
        if (!dead) revs.heard(r, Date.now());
      },
      // Every hello (the first one too) resubscribes from what the chat has. Before the first page is in that is
      // nothing: a subscribe without since_seq has the hub read and send that whole page again, while the read
      // below is on its way (a page load opens the socket and reads at once). The read subscribes when it is done.
      watchCursor: () => subscribed && !dead && !replacing.current ? covered.current : undefined,
      reconnected: () => {
        if (ready || replacing.current) {
          subscribe();
          // A shorter, rewritten file may have no rows after our old cursor.
          if (ready) void readPage(false);
        }
      },
    });

    function commitPage(p: ItemsPage, fromWs = false) {
      const isFallback = Boolean(p.fallback);
      const batch = p.items ?? [];
      const changed = Boolean(p.history && history.current && p.history !== history.current);
      if (isFallback && itemsRef.current.length > 0 && (
        changed ||
        (p.history && pendingHistory && p.history !== pendingHistory) ||
        (!replacing.current && batch.length > 0 && batch[batch.length - 1].seq < itemsRef.current[0].seq)
      )) {
        setReplacing(false);
        if (!latest.length) latest = itemsRef.current;
        clearPending();
        markPartial(true);
        return;
      }
      const active = authoritative && !replacing.current && !changed;
      const skips = !active && skipsCached(batch);
      const replace = replacing.current || changed || (!batch.length && !isFallback) || skips;
      if (!fromWs && !isFallback && (authoritative || everAuthoritative) && itemsRef.current.length > 0 &&
          batch.length === 0 && pendingItems.length === 0 && !p.history?.endsWith(":cut:0")) {
        const confirmKey = `${p.history ?? ""}|${p.to_seq ?? 0}`;
        if (emptyConfirmKey !== confirmKey) {
          emptyConfirmKey = confirmKey;
          const hadDelta = pendingDelta;
          const hadEnd = pendingEnd;
          clearPending();
          setNotLive(true);
          setReplacing(false);
          clearTimeout(emptyConfirmTimer);
          emptyConfirmTimer = window.setTimeout(() => {
            emptyConfirmTimer = undefined;
            if (!dead) void readPage(false);
          }, 350);
          if (hadDelta) {
            onDelta(hadDelta);
            if (hadEnd) onDelta("");
          } else if (hadEnd && liveRaw.current) onDelta("");
          return;
        }
      }
      emptyConfirmKey = "";
      clearTimeout(emptyConfirmTimer);
      emptyConfirmTimer = undefined;
      const buffered = replace ? (itemCoalescer.cancel(), []) : itemCoalescer.drain();
      const gap = active && !replace && batch.length > 0 && batch[0].seq > covered.current + 1;
      if (replace) disownReads();
      if (replacing.current || changed || skips || (!batch.length && !isFallback && itemsRef.current.length > 0)) {
        setReplaceEpoch((n) => n + 1);
      }
      const keepPushes = !(changed && !replacing.current && pendingHistory !== p.history);
      const pushes = keepPushes ? pendingItems : [];
      const spans = keepPushes ? pendingSpans : [];
      const refreshed = (have: Item[], page: Item[]) => mergeItems(mergeItems(replace ? [] : withoutFolded(have, page), page), withoutFolded(pushes, page));
      const visible = active ? keepExpanded(batch) : batch;
      setItems(have => refreshed(buffered.length ? mergeItems(have, buffered) : have, visible));
      if (p.tail_branches !== undefined) applyTailBranches(p.tail_branches);
      else if (replace) applyTailBranches(NO_TAIL_BRANCHES);
      latest = refreshed(latest, batch);
      latestMore = Boolean(p.has_more);
      if (replace || !active) updateHasMore(latestMore);
      history.current = p.history || pendingHistory || history.current;
      if (replacing.current || changed) reconcileLiveOnReplace(latest, p.to_seq ?? 0);
      setReplacing(false);
      partialPage = isFallback;
      setPartial(isFallback);
      if (!isFallback) {
        authoritative = everAuthoritative = true;
        setPageEpoch((n) => n + 1);
        setLiveUpdatedAfterPage(false);
      }
      recovered();
      const hadDelta = pendingDelta;
      const hadEnd = pendingEnd;
      clearPending();
      const pageTo = p.to_seq ?? Math.max(0, ...batch.map((i) => i.seq));
      let nextCovered = Math.max(replace ? 0 : covered.current, pageTo);
      let pendingGap = false;
      if (!isFallback && spans.length) {
        spans.sort((a, b) => (a.from ?? (a.first !== undefined ? a.first - 1 : 0)) - (b.from ?? (b.first !== undefined ? b.first - 1 : 0)));
        for (const s of spans) {
          if (s.from !== undefined) {
            if (s.from > nextCovered) { pendingGap = true; break; }
            if (s.to !== undefined) nextCovered = Math.max(nextCovered, s.to);
          } else if (s.first !== undefined) {
            if (s.first > nextCovered + 1) { pendingGap = true; break; }
            nextCovered = Math.max(nextCovered, s.to ?? s.last ?? 0);
          } else if (s.to !== undefined && s.to > nextCovered) {
            pendingGap = true; break;
          }
          if (s.more) pendingGap = true;
        }
      }
      if (!isFallback && !replace && !active && seed?.items.some((i) => i.seq <= nextCovered) && latest.some((i) => i.seq > nextCovered + 1)) pendingGap = true;
      if (isFallback) {
        setNotLive(true);
        cancelSave();
        covered.current = nextCovered;
        if (covered.current > 0) queueGapFill();
      } else if (gap || pendingGap) {
        if (!gap) covered.current = nextCovered;
        cancelSave();
        queueGapFill();
      } else {
        pendingGapFill = false;
        cancelSave();
        covered.current = nextCovered;
        save();
        if (!tallyNotLive(tally)) setNotLive(false);
      }
      if (matchLiveItems(batch)) publishLive();
      replayLive(hadDelta, hadEnd, batch);
    }

    const [pageHub, offPageReads] = listenPageReads(pageReadKey, (p) => {
      if (dead) return;
      if (!p.fallback && pendingHistory && p.history && pendingHistory !== p.history) {
        rewritten(); // Take a fresh snapshot after both conflicting observations.
        return;
      }
      commitPage(p);
    }, () => {
      if (pendingGapFill && !pullBlocked()) queueGapFill();
    });

    async function readPage(openWatch = true, options?: { forceResubscribe?: boolean }) {
      const before = history.current;
      const sent = revs.sending();
      const asked = updatedAt.current;
      const version = ++pageRequest;
      const ticket = ++nextPageReadTicket;
      ready = false;
      pendingGapFill = false;
      pullCtl?.abort();
      clearTimeout(gapTimer.current);
      gapTimer.current = undefined;
      historyMissing.current = true;
      if (!itemsRef.current.length && !liveRaw.current) setLoading(true);
      clearTimeout(refused);
      refused = undefined;
      if (dead) return;
      pageHub.reading.add(ctl.signal);
      try {
        const p = await api<ItemsPage>(`${pageReadKey}/items?${PAGE}`, { signal: ctl.signal, dedupe: false });
        if (dead || version !== pageRequest) return;
        publishPageRead(pageReadKey, ticket, p);
        if (dead || version !== pageRequest) return;
        if (p.fallback || emptyConfirmTimer !== undefined) {
          setNotLive(true);
        } else {
          revs.answered(sent);
          checkedFor = asked;
          tally = FRESH_TALLY;
          setNotLive(false);
        }
      } catch (e) {
        if (dead || version !== pageRequest) return;
        if (!pageReadSuperseded(pageReadKey, ticket)) {
          if (e instanceof ApiError && e.code === "conversation_deleted") { markConversationDeleted(mid, sid); return; }
          if (opts.starting) recovered();
          // A subscribe may already have supplied the page while the HTTP read was pending.
          if (replacing.current && replacementReplay) {
            commitPage(replacementReplay, true);
            endRefused();
          } else {
            if (replacing.current) {
              setReplacing(false);
              if (!latest.length && itemsRef.current.length) latest = itemsRef.current;
              setNotLive(true);
            }
            if (!opts.starting) {
              const text = sessionLoadError(errorText(e));
              historyMissing.current = sessionHistoryNotFound(e);
              if (isNotLoaded(e)) refused = window.setTimeout(() => endRefused(text), READ_TIMEOUT_MS);
              else setError(text);
            }
          }
        }
      } finally {
        if (!dead && version === pageRequest) {
          // Even a refused first page can release the sidebar while the transcript recovers.
          if (onFirstItemsRead && !ctl.signal.aborted) {
            onFirstItemsRead();
            onFirstItemsRead = undefined;
          }
          if (!refused) { setLoading(false); setFirstRead(true); }
          lastArrival = Date.now();
          ready = true;
        }
        if (version === pageRequest) finishPageRead(pageHub, ctl.signal);
      }
      if (!dead && version === pageRequest && (openWatch || before !== history.current)) {
        if (options?.forceResubscribe && subscribed && !readOnly && !conversationDeleted(mid, sid)) {
          send({ type: "unsubscribe", machine_id: mid, session_id: sid });
          subscribed = false;
        }
        subscribe();
      }
    }
    let pendingSilent = false;
    let pendingSilentPromise: Promise<void> | null = null;
    let resolvePendingSilent: (() => void) | null = null;
    reread.current = (silent = false) => {
      if (dead) return Promise.resolve();
      if (reloadInFlight) {
        if (silent) {
          pendingSilent = true;
          if (!pendingSilentPromise) {
            pendingSilentPromise = new Promise<void>((resolve) => {
              resolvePendingSilent = resolve;
            });
          }
          return pendingSilentPromise;
        }
        return reloadInFlight;
      }
      if (!silent) setReloading(true);
      const run = readPage(!silent, silent ? undefined : { forceResubscribe: true }).finally(() => {
        if (reloadInFlight === run) reloadInFlight = null;
        if (!dead && !silent) setReloading(false);
        if (!dead && pendingSilent) {
          pendingSilent = false;
          const done = resolvePendingSilent;
          pendingSilentPromise = null;
          resolvePendingSilent = null;
          void reread.current(true).finally(() => done?.());
        } else if (resolvePendingSilent) {
          const done = resolvePendingSilent;
          pendingSilentPromise = null;
          resolvePendingSilent = null;
          done();
        }
      });
      reloadInFlight = run;
      return run;
    };
    void readPage();

    return () => {
      flushSave();
      preservedSameSession.current = !dead && itemsRef.current.length > 0 ? {
        key: sessionKey, items: itemsRef.current, history: history.current, hasMore: hasMoreRef.current,
      } : null;
      clearTimeout(emptyConfirmTimer);
      emptyConfirmTimer = undefined;
      dead = true;
      resolvePendingSilent?.();
      pendingSilentPromise = null;
      resolvePendingSilent = null;
      invalidateHistoryReads();
      pendingGapFill = false;
      finishPageRead(pageHub, ctl.signal);
      pullCtl?.abort();
      ctl.abort();
      offDeleted();
      off();
      offPageReads();
      clearTimeout(refused);
      itemCoalescer.cancel();
      settleIdlePreview.current = undefined;
      if (coalescer.current === itemCoalescer) coalescer.current = null;
      deltas.current.cancel();
      clearTimeout(gapTimer.current);
      gapTimer.current = undefined; // the next session's first gap starts its own
      clearInterval(staleTimer);
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("pagehide", flushSave);
      clearLive(mid, sid);
      if (!readOnly) send({ type: "unsubscribe", machine_id: mid, session_id: sid });
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mid, sid, cacheScope, memoryScope, cacheManager, assistant, readOnly, invalidateHistoryReads, updateHasMore]);

  useLayoutEffect(() => {
    if (!opts.idle || !streaming || streamEndedThrough !== undefined) return;
    const timer = window.setTimeout(() => settleIdlePreview.current?.(streaming), IDLE_PREVIEW_GRACE_MS);
    return () => clearTimeout(timer);
  }, [mid, sid, opts.idle, streaming, streamEndedThrough]);

  // After the effect above, which starts each conversation's watch from the rev it has then.
  useEffect(() => {
    revWatch.current?.heard(opts.rev, Date.now());
  }, [opts.rev]);

  const loadEarlier = useCallback<Transcript["loadEarlier"]>((options) => {
    if (replacing.current || conversationDeleted(mid, sid)) return Promise.resolve(undefined);
    if (earlierInFlight.current) return earlierInFlight.current.promise;
    const delay = earlierRetryAt.current - Date.now();
    if (!itemsRef.current.length || !hasMoreRef.current || historyMissing.current || (delay > 0 && !options?.waitForRetry)) return Promise.resolve(undefined);
    const read: EarlierRead = { controller: new AbortController(), promise: Promise.resolve(undefined) };
    earlierInFlight.current = read;
    setLoadingEarlier(true);
    read.promise = (async () => {
      const { signal } = read.controller;
      const current = () => earlierInFlight.current === read && !signal.aborted && !historyMissing.current;
      try {
        if (delay > 0) await waitForEarlierRetry(delay, signal);
        if (!current() || !hasMoreRef.current) return;
        const first = itemsRef.current[0];
        if (!first) return;
        const p = await api<ItemsPage>(`${sessionPath(mid, sid)}/items?${PAGE}&before_seq=${first.seq}`, { signal });
        if (!current()) return;
        if (p.history && history.current && p.history !== history.current) {
          if (p.fallback) {
            setPartial(true);
            setNotLive(true);
            return;
          }
          rewrite.current(p.history);
          return;
        }
        const older = p.items ?? [];
        const prepended = older.some((item) => item.seq < first.seq);
        if (prepended) read.page = Symbol();
        const commitEarlierPage = () => {
          if (read.page) setEarlierPage(read.page);
        };
        if (older.length) {
          coalescer.current?.flush();
          apply(older, commitEarlierPage);
        } else {
          commitEarlierPage();
        }
        updateHasMore(Boolean(p.has_more));
        setError("");
        earlierRetryAt.current = 0;
        earlierWait.current = 0;
        if (read.page) return read.page;
      } catch (e) {
        if (!current()) return;
        // Kept in state for the caller to show; the next try waits instead of firing on every scroll tick.
        earlierWait.current = Math.min(earlierWait.current ? earlierWait.current * 2 : EARLIER_RETRY_MS, EARLIER_RETRY_MAX_MS);
        earlierRetryAt.current = Date.now() + earlierWait.current;
        setError(sessionLoadError(errorText(e)));
      } finally {
        if (earlierInFlight.current === read) {
          if (!read.page) earlierInFlight.current = null;
          setLoadingEarlier(false);
        }
      }
    })();
    return read.promise;
  }, [mid, sid, apply, updateHasMore]);

  const expandFold = useCallback(
    async (fold: Item): Promise<boolean> => {
      if (replacing.current) return false;
      if (!fold.fold) return true;
      const gen = generation.current;
      let from = fold.seq;
      const out: Item[] = [];
      let complete = false;
      for (let n = 0; n < 20; n++) {
        const p = await api<ItemsPage>(`${sessionPath(mid, sid)}/items?from_seq=${from}&through_seq=${fold.fold.through_seq}&lazy_images=1`);
        if (gen !== generation.current) return false;
        const batch = p.items ?? [];
        out.push(...batch);
        if (!p.more || !batch.length) {
          complete = !p.more;
          break;
        }
        from = batch[batch.length - 1].seq + 1;
      }
      // from_seq..through_seq is line-granular, so boundary lines can carry blocks of an adjacent fold (#13859).
      const expandedItems = out.filter((i) => insideFold(i, fold));
      const resolved = complete && expandedItems.length > 0;
      if (resolved) expanded.current.set(fold.id, fold.fold);
      if (expandedItems.length) {
        coalescer.current?.flush();
        apply(expandedItems);
      }
      // The closeout's evidence reader needs to know a capped or superseded read; existing fold UI keeps the partial steps.
      return resolved;
    },
    [mid, sid, apply],
  );

  return { items, history: history.current, replaceEpoch, pageEpoch, liveUpdatedAfterPage, replacing: isReplacing, loading, firstRead, partial, error, hasMore, loadingEarlier, earlierPage,
    loadEarlier, expandFold, streaming, streamEnded: streamEndedThrough !== undefined, streamEndedThrough, notLive, reloading, tailBranches, reload: () => { void reread.current(false); }, refresh: () => reread.current(true) };
}
