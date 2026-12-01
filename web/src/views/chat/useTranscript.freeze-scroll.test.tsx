// @vitest-environment jsdom
// Regression tests for:
// 1. Large-byte WS item chunks (< 100 items, >= 64 KiB) routing through startTransition without delaying small live items.
// 2. skipsCached / empty full replacements uniformly bumping replaceEpoch in both onItems and commitPage.
// 3. loadEarlier committing setEarlierPage inside the same startTransition as setItems so earlierPage never outruns DOM items.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ItemsEvent } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";
import { ITEM_COALESCE_MS } from "../../lib/item-coalescer";
import { writeMemoryPage, clearMemoryPages, clearFeedCache, feedCacheScope } from "../../lib/feed-cache";

const transitionSpy = vi.hoisted(() => ({
  defer: false,
  calls: 0,
  queued: [] as Array<() => void>,
  flush() {
    while (this.queued.length) {
      const fn = this.queued.shift()!;
      fn();
    }
  },
  reset() {
    this.defer = false;
    this.calls = 0;
    this.queued.length = 0;
  },
}));

vi.mock("react", async (orig) => {
  const actual = await orig<typeof import("react")>();
  return {
    ...actual,
    startTransition(fn: () => void) {
      transitionSpy.calls++;
      if (transitionSpy.defer) {
        transitionSpy.queued.push(fn);
        return;
      }
      actual.startTransition(fn);
    },
  };
});

interface Pending {
  url: string;
  resolve: (p: ItemsPage) => void;
  reject: (e: unknown) => void;
}
const calls: Pending[] = [];
const listeners = new Map<string, { items?: (e: ItemsEvent) => void; reconnected?: () => void }>();

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (url: string) => new Promise((resolve, reject) => calls.push({ url, resolve, reject })),
}));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  listenSession: (mid: string, sid: string, h: { items?: (e: ItemsEvent) => void; reconnected?: () => void }) => {
    const k = `${mid}/${sid}`;
    listeners.set(k, h);
    return () => { listeners.delete(k); };
  },
  send: () => {},
}));

import {
  estimateBatchBytes,
  isLargeItemsBatch,
  LARGE_ITEMS_BYTES_THRESHOLD,
  useTranscript,
  type Transcript,
} from "./useTranscript";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let shown: Transcript;

function Probe({ sid }: { sid: string }) {
  shown = useTranscript("m", sid);
  return null;
}

const render = (sid: string) => act(() => root.render(<Probe sid={sid} />));
const item = (id: string, seq: number, text = id, role: Item["role"] = "assistant"): Item => ({ id, seq, role, kind: "text", text });

async function answer(parts: string[], page: ItemsPage) {
  const i = calls.findIndex((c) => parts.every((p) => c.url.includes(p)));
  expect(i, `a pending request for ${parts.join(" ")}`).toBeGreaterThanOrEqual(0);
  const [c] = calls.splice(i, 1);
  await act(async () => c.resolve(page));
}

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
  localStorage.setItem("persona.token", "test-credential");
  clearFeedCache();
  clearMemoryPages();
  calls.length = 0;
  listeners.clear();
  transitionSpy.reset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearMemoryPages();
  clearFeedCache();
  vi.clearAllTimers();
  vi.useRealTimers();
});

describe("large-byte WS chunk transition protection", () => {
  it("classifies large-byte batches (< 100 items) as large while keeping small incremental batches synchronous", () => {
    const small = [item("a1", 1, "hello"), item("a2", 2, "world")];
    expect(estimateBatchBytes(small)).toBe(10);
    expect(isLargeItemsBatch(small)).toBe(false);

    const largeText = Array.from({ length: 8 }, (_, i) => item(`t${i}`, i + 1, "x".repeat(10_000)));
    expect(largeText.length).toBeLessThan(100);
    expect(estimateBatchBytes(largeText)).toBeGreaterThanOrEqual(LARGE_ITEMS_BYTES_THRESHOLD);
    expect(isLargeItemsBatch(largeText)).toBe(true);

    const largeToolInput: Item[] = [
      { id: "ti1", seq: 1, role: "assistant", kind: "tool_use", tool_name: "write", tool_input: { content: "y".repeat(LARGE_ITEMS_BYTES_THRESHOLD) } },
    ];
    expect(isLargeItemsBatch(largeToolInput)).toBe(true);
  });

  it("routes large-byte WS chunks (< 100 items) through startTransition without regressing small live pushes", async () => {
    render("ws-large");
    await answer(["/m/ws-large/items?", "turns=2"], { items: [item("i1", 1, "init")], has_more: false, to_seq: 1 });
    const push = listeners.get("m/ws-large")?.items!;
    expect(push).toBeDefined();

    // Small incremental WS item stays synchronous (does not invoke startTransition).
    transitionSpy.calls = 0;
    act(() => push({ machine_id: "m", session_id: "ws-large", items: [item("i2", 2, "short live chunk")], from_seq: 2, to_seq: 2 }));
    expect(transitionSpy.calls).toBe(0);
    expect(shown.items.map((i) => i.id)).toEqual(["i1", "i2"]);

    // Large-byte WS chunk (~80 KiB across only 8 items) routes through startTransition once coalescer flushes.
    transitionSpy.defer = true;
    const bigChunk = Array.from({ length: 8 }, (_, idx) => item(`big-${idx}`, 3 + idx, "z".repeat(10_000)));
    act(() => push({ machine_id: "m", session_id: "ws-large", items: bigChunk, from_seq: 3, to_seq: 10 }));
    act(() => { vi.advanceTimersByTime(ITEM_COALESCE_MS); });
    expect(transitionSpy.calls).toBe(1);
    expect(shown.items.map((i) => i.id)).toEqual(["i1", "i2"]);

    act(() => transitionSpy.flush());
    expect(shown.items.map((i) => i.id)).toEqual(["i1", "i2", ...bigChunk.map((i) => i.id)]);

    // Large-byte WS chunk containing a critical (user) item flushes coalescer immediately yet still uses startTransition.
    const bigCriticalChunk = [
      item("big-u", 11, "u".repeat(10_000), "user"),
      ...Array.from({ length: 7 }, (_, idx) => item(`big2-${idx}`, 12 + idx, "w".repeat(10_000))),
    ];
    act(() => push({ machine_id: "m", session_id: "ws-large", items: bigCriticalChunk, from_seq: 11, to_seq: 18 }));
    expect(transitionSpy.calls).toBe(2);
    act(() => transitionSpy.flush());
    expect(shown.items.at(-1)?.id).toBe("big2-6");
  });
});

describe("skipsCached and empty full replacement replaceEpoch", () => {
  it("increments replaceEpoch in commitPage when HTTP newest page skips cached items", async () => {
    writeMemoryPage(feedCacheScope(), {
      machineID: "m",
      sessionID: "skip-http",
      items: [item("old-1", 1), item("old-2", 2)],
      hasMore: true,
    });
    render("skip-http");
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.items.map((i) => i.id)).toEqual(["old-1", "old-2"]);

    await answer(["/m/skip-http/items?", "turns=2"], {
      items: [item("new-50", 50), item("new-51", 51)],
      has_more: true,
      to_seq: 51,
    });
    expect(shown.replaceEpoch).toBe(1);
    expect(shown.items.map((i) => i.id)).toEqual(["new-50", "new-51"]);
  });

  it("increments replaceEpoch in onItems when WS replay skips cached items", async () => {
    writeMemoryPage(feedCacheScope(), {
      machineID: "m",
      sessionID: "skip-ws",
      items: [item("old-1", 1), item("old-2", 2)],
      hasMore: true,
    });
    render("skip-ws");
    expect(shown.replaceEpoch).toBe(0);
    const push = listeners.get("m/skip-ws")?.items!;
    expect(push).toBeDefined();

    act(() => push({
      machine_id: "m",
      session_id: "skip-ws",
      items: [item("new-60", 60), item("new-61", 61)],
      has_more: true,
      from_seq: 60,
      to_seq: 61,
    }));
    expect(shown.replaceEpoch).toBe(1);
    expect(shown.items.map((i) => i.id)).toEqual(["new-60", "new-61"]);
  });

  it("increments replaceEpoch when an empty authoritative page clears non-empty cached items", async () => {
    writeMemoryPage(feedCacheScope(), {
      machineID: "m",
      sessionID: "clear-http",
      items: [item("old-1", 1)],
      hasMore: false,
    });
    render("clear-http");
    expect(shown.replaceEpoch).toBe(0);

    await answer(["/m/clear-http/items?", "turns=2"], {
      items: [],
      has_more: false,
      to_seq: 0,
    });
    expect(shown.replaceEpoch).toBe(1);
    expect(shown.items).toEqual([]);
  });
});

describe("loadEarlier startTransition and earlierPage synchronization", () => {
  it("defers earlierPage until the prepended items transition commits", async () => {
    render("earlier-sync");
    await answer(["/m/earlier-sync/items?", "turns=2"], {
      items: [item("cur-200", 200), item("cur-201", 201)],
      has_more: true,
      to_seq: 201,
    });

    transitionSpy.defer = true;
    let pagePromise!: Promise<symbol | undefined>;
    act(() => { pagePromise = shown.loadEarlier(); });

    const bigOlder = Array.from({ length: 8 }, (_, idx) => item(`old-${idx}`, 100 + idx, "a".repeat(10_000)));
    await answer(["/m/earlier-sync/items?", "before_seq=200"], {
      items: bigOlder,
      has_more: true,
    });
    const returnedPage = await act(async () => pagePromise);
    expect(returnedPage).toBeTypeOf("symbol");

    // Before the transition commits, neither items nor earlierPage may advance.
    expect(shown.items.map((i) => i.id)).toEqual(["cur-200", "cur-201"]);
    expect(shown.earlierPage).toBeUndefined();

    // Once the transition commits, both items and earlierPage land together.
    act(() => transitionSpy.flush());
    expect(shown.items.map((i) => i.id)).toEqual([...bigOlder.map((i) => i.id), "cur-200", "cur-201"]);
    expect(shown.earlierPage).toBe(returnedPage);
  });
});

describe("degraded partial fallback generation protection", () => {
  it("preserves committed items and history when commitPage receives a partial older-generation fallback", async () => {
    render("partial-old-gen");
    await answer(["/m/partial-old-gen/items?", "turns=2"], {
      items: [item("new-200", 200, "latest question", "user"), item("new-201", 201, "latest reply")],
      history: "gen-new",
      has_more: true,
      to_seq: 201,
    });
    expect(shown.history).toBe("gen-new");
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.notLive).toBe(false);

    // Reconnect triggers a refresh readPage(false) that times out on the node and falls back to an older
    // Postgres generation marked fallback: true.
    const h = listeners.get("m/partial-old-gen")!;
    act(() => h.reconnected?.());
    await answer(["/m/partial-old-gen/items?", "turns=2"], {
      items: [item("ancient-10", 10, "old question", "user"), item("ancient-11", 11, "old reply")],
      history: "gen-old",
      has_more: true,
      to_seq: 11,
      partial: true,
      fallback: true,
    });

    // Must keep the current transcript and generation without wiping, bumping replaceEpoch, or jumping back.
    expect(shown.items.map((i) => i.id)).toEqual(["new-200", "new-201"]);
    expect(shown.history).toBe("gen-new");
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.partial).toBe(true);
    expect(shown.notLive).toBe(true);

    // Queued gap fill queries after the preserved gen-new cursor (201), not the stale gen-old cursor (11).
    await act(async () => { await vi.advanceTimersByTimeAsync(1600); });
    expect(calls.some((c) => c.url.includes("after_seq=201"))).toBe(true);

    // A partial cross-generation pull must also not trigger rewritten() or wipe items.
    await answer(["/m/partial-old-gen/items?", "after_seq=201"], {
      items: [item("ancient-11", 11, "old reply")],
      history: "gen-old",
      to_seq: 11,
      partial: true,
      fallback: true,
    });
    expect(shown.items.map((i) => i.id)).toEqual(["new-200", "new-201"]);
    expect(shown.history).toBe("gen-new");
    expect(shown.replacing).toBe(false);
    expect(shown.notLive).toBe(true);
  });

  it("does not loop rewritten() or wipe items when a rewrite readPage receives a stale partial fallback", async () => {
    render("partial-rewrite-fallback");
    await answer(["/m/partial-rewrite-fallback/items?", "turns=2"], {
      items: [item("cur-50", 50, "current turn", "user"), item("cur-51", 51, "current reply")],
      history: "gen-2",
      has_more: true,
      to_seq: 51,
    });

    // Authoritative WS push announces gen-3 -> enters replacing mode while keeping gen-2 visible.
    const push = listeners.get("m/partial-rewrite-fallback")?.items!;
    act(() => push({
      machine_id: "m",
      session_id: "partial-rewrite-fallback",
      items: [item("next-1", 1, "gen3 live")],
      history: "gen-3",
      to_seq: 1,
    }));
    expect(shown.replacing).toBe(true);
    expect(shown.items.map((i) => i.id)).toEqual(["cur-50", "cur-51"]);

    // Rewrite readPage falls back to stale gen-1 partial page: must not loop readPage or wipe items.
    await answer(["/m/partial-rewrite-fallback/items?", "turns=2"], {
      items: [item("old-1", 1, "stale gen1")],
      history: "gen-1",
      has_more: false,
      to_seq: 1,
      partial: true,
      fallback: true,
    });
    expect(calls).toHaveLength(0);
    expect(shown.replacing).toBe(false);
    expect(shown.partial).toBe(true);
    expect(shown.notLive).toBe(true);
    expect(shown.items.map((i) => i.id)).toEqual(["cur-50", "cur-51"]);
    expect(shown.history).toBe("gen-2");

    // Restored covered cursor schedules gap fill; once the node recovers with authoritative gen-3, it rewrites cleanly.
    await act(async () => { await vi.advanceTimersByTimeAsync(1600); });
    await answer(["/m/partial-rewrite-fallback/items?", "after_seq=51"], {
      items: [],
      history: "gen-3",
      to_seq: 1,
    });
    expect(shown.replacing).toBe(true);
    await answer(["/m/partial-rewrite-fallback/items?", "turns=2"], {
      items: [item("next-1", 1, "gen3 authoritative")],
      history: "gen-3",
      has_more: false,
      to_seq: 1,
    });
    expect(shown.replacing).toBe(false);
    expect(shown.partial).toBe(false);
    expect(shown.notLive).toBe(false);
    expect(shown.history).toBe("gen-3");
    expect(shown.items.map((i) => i.id)).toEqual(["next-1"]);
  });
});

describe("atomic replaceEpoch with startTransition in onItems", () => {
  it("defers replaceEpoch and hasMore inside the same startTransition as setItems for large skipping WS replays", async () => {
    writeMemoryPage(feedCacheScope(), {
      machineID: "m",
      sessionID: "skip-ws-large",
      items: [item("old-1", 1), item("old-2", 2)],
      hasMore: false,
    });
    render("skip-ws-large");
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.hasMore).toBe(false);
    expect(shown.items.map((i) => i.id)).toEqual(["old-1", "old-2"]);

    const push = listeners.get("m/skip-ws-large")?.items!;
    expect(push).toBeDefined();

    transitionSpy.defer = true;
    const bigReplay = Array.from({ length: 8 }, (_, idx) => item(`big-new-${idx}`, 60 + idx, "b".repeat(10_000)));
    expect(isLargeItemsBatch(bigReplay)).toBe(true);

    act(() => push({
      machine_id: "m",
      session_id: "skip-ws-large",
      items: bigReplay,
      has_more: true,
      from_seq: 60,
      to_seq: 67,
    }));

    // Before the transition commits, replaceEpoch, hasMore, and items must all remain unchanged so
    // ChatView cannot prematurely consume historyRewritten on stale items.
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.hasMore).toBe(false);
    expect(shown.items.map((i) => i.id)).toEqual(["old-1", "old-2"]);

    // Flushing the transition commits replaceEpoch, hasMore, and the new items atomically together.
    act(() => transitionSpy.flush());
    expect(shown.replaceEpoch).toBe(1);
    expect(shown.hasMore).toBe(true);
    expect(shown.items.map((i) => i.id)).toEqual(bigReplay.map((i) => i.id));
  });
});
