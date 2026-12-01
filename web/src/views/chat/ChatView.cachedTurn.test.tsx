// @vitest-environment jsdom
// A reload shows the main chat's cached page at once, before the hub's newest page comes (useTranscript). That page can
// be older than the turn's reply: a hub that holds the read (a node connection stalled for 15 s at every main-chat turn
// end, #16214) kept it on screen through several reloads. Until the newest page lands, its unanswered last turn is not
// "No response returned", and Retry is not offered: pressing it sent the question again although the reply existed
// (#16286).
// The real page against a fake hub (sync/fake-hub.ts), as the sync scenarios run it.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";
import { project } from "./sync/project";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover/.test(q), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Readiness", () => ({
  useReadinessGate: () => ({ readiness: null, step: null, blocked: undefined, dialog: null, help() {}, confirm() {} }),
  ReadinessCard: () => null,
  ChatOnlyNote: () => null,
  FailureCard: () => null,
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
}));

const store = await import("../../lib/store");
const { setToken } = await import("../../lib/api");
const { clearFeedCache, feedCacheScope, writeFeedCache, writeMemoryPage } = await import("../../lib/feed-cache");
const { t } = await import("../../i18n");
const { ChatView } = await import("./ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { loadPages } = await import("../../lib/lazy-page");
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const question: Item = { id: "q#0", seq: 10, role: "user", kind: "text", text: "Which cloud credits do I get?", ts: "2026-01-02T03:00:00Z" };
const search: Item = { id: "t#0", seq: 11, role: "assistant", kind: "tool_use", tool_use_id: "toolu_1", tool_name: "WebSearch", ts: "2026-01-02T03:00:05Z" };
const found: Item = { id: "r#0", seq: 12, role: "user", kind: "tool_result", tool_use_id: "toolu_1", text: "Three results", ts: "2026-01-02T03:00:20Z" };
const reply: Item = { id: "a#0", seq: 13, role: "assistant", kind: "text", text: "You get a monthly cloud credit.", ts: "2026-01-02T03:00:52Z" };

const chat = (lines: Item[]): SyncCase => ({
  name: "cached_turn", description: "", chat: { machine_id: MID, session_id: SID, assistant: true }, devices: ["a"],
  start: { hub: { history: "h1", lines, to_seq: lines.at(-1)!.seq, interactions: [], session: { state: "idle" }, event_stream: "e1", event_seq: 0 } },
  steps: [], end: {},
});

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(new Date("2026-01-02T03:05:00Z"));
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  setToken("tok");
  clearFeedCache();
  host = document.createElement("div");
  document.body.appendChild(host);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  store.disconnect();
  store.reset();
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  localStorage.clear();
});

async function settle(ms = 0) {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(i === 0 ? ms : 17);
    });
  }
}

async function connectHub(lines: Item[]) {
  hub = new SyncHub(chat(lines), "a");
  FakeSocket.hub = hub;
  vi.stubGlobal("fetch", hub.fetch);
  store.connect();
  await settle();
}

/** Opens the main chat on a reload: the cached page holds the question and its work, not the reply. */
async function reload(lines: Item[]) {
  await connectHub(lines);
  const scope = feedCacheScope()!;
  expect(writeFeedCache(scope, { machineID: MID, sessionID: SID, items: [question, search, found], hasMore: false, history: "h1" })).toBe(true);
  hub.hold("/items"); // the hub answers the newest page only at the release
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} />));
  await settle(100);
}

const noReply = () => host.textContent?.includes(t("chat-empty-response.no_response")) ?? false;
const retry = () => [...host.querySelectorAll("button")].find((b) => b.textContent === t("chat-lines.retry"));
const shown = () => project(host, []).messages;

describe("a cached page before the hub's newest page", () => {
  it("does not say its last turn has no reply, nor offer Retry, while the newest page is on its way", async () => {
    await reload([question, search, found, reply]);
    expect(shown()).toEqual([{ from: "user", text: question.text, state: "shown" }]);
    expect(noReply()).toBe(false);
    expect(retry()).toBeUndefined();

    // the stall ends: the page brings the reply the cache did not have
    await settle(15_000);
    await act(async () => hub.release("/items"));
    await settle();
    expect(shown()).toEqual([{ from: "user", text: question.text, state: "shown" }, { from: "agent", text: reply.text }]);
    expect(noReply()).toBe(false);
    expect(hub.seen.filter((s) => s.post === "messages")).toEqual([]);
  });

  it("still offers Retry once the newest page shows the turn really ended without a reply", async () => {
    await reload([question, search, found]);
    expect(noReply()).toBe(false);
    await act(async () => hub.release("/items"));
    await settle();
    await act(async () => { await vi.dynamicImportSettled(); }); // the note is a lazy chunk
    expect(noReply()).toBe(true);
    expect(retry()).toBeDefined();
  });

  it("folds cached background rounds on cold start before AssistantInfo arrives", async () => {
    const relayed: Item = {
      id: "r1#0", seq: 8, role: "user", kind: "text",
      text: '<persona-context kind="message-source">{"kind":"conversation","conversation_id":"side-1","title":"Release desk"}</persona-context>\nCheck the release notes.',
      ts: "2026-01-02T02:59:00Z",
    };
    const relayedAnswer: Item = { id: "ra1#0", seq: 9, role: "assistant", kind: "text", text: "Checking.", narration: true, ts: "2026-01-02T02:59:10Z" };
    hub = new SyncHub(chat([relayed, relayedAnswer, question, search, found, reply]), "a");
    FakeSocket.hub = hub;
    vi.stubGlobal("fetch", hub.fetch);
    const scope = feedCacheScope()!;
    expect(store.getState().assistant).toBeNull();
    expect(writeFeedCache(scope, { machineID: MID, sessionID: SID, items: [relayed, relayedAnswer, question, reply], hasMore: false, history: "h1" })).toBe(true);
    hub.hold("/items");
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} />));
    expect(store.getState().assistant).toBeNull();
    expect(shown()).toEqual([{ from: "user", text: question.text, state: "shown" }, { from: "agent", text: reply.text }]);
  });
});

describe("reading a cached tail while the newest page arrives", () => {
  const olderQuestion: Item = { ...question, id: "older-q#0", seq: 8, text: "An earlier question" };
  const olderReply: Item = { ...reply, id: "older-a#0", seq: 9, text: "An earlier reply" };
  const updatedReply = { ...reply, text: "You get a monthly credit. Here are the details." };
  const rows = (el: Element) => [...el.querySelectorAll("[data-line]")].map((line) => line.firstElementChild!);

  async function openCachedTail(assistant: boolean) {
    await connectHub([olderQuestion, olderReply, question, updatedReply]);
    const scope = feedCacheScope()!;
    const cached = { machineID: MID, sessionID: SID, items: [question, reply], hasMore: true, history: "h1" };
    if (assistant) expect(writeFeedCache(scope, cached)).toBe(true);
    else writeMemoryPage(scope, cached);
    hub.hold("/items");
    const fetch = vi.fn(hub.fetch);
    vi.stubGlobal("fetch", fetch);
    const earlierReads = () => fetch.mock.calls.filter(([input]) => String(input).includes("before_seq="));

    // A tall exchange is scrollable on its own. The refresh also grows the reply at the bottom of it.
    const rowHeight = (row: Element) => row.textContent?.includes(updatedReply.text) ? 1620 : 1600;
    const height = (lines: Element[]) => lines.reduce((sum, row) => sum + rowHeight(row), 0);
    const viewport = 480;
    let top = 0;
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(function (this: HTMLElement) {
      return height(rows(this));
    });
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(viewport);
    vi.spyOn(HTMLElement.prototype, "scrollTop", "get").mockImplementation(() => top);
    vi.spyOn(HTMLElement.prototype, "scrollTop", "set").mockImplementation(function (this: HTMLElement, value) {
      top = Math.max(0, Math.min(value, height(rows(this)) - viewport));
    });
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      const scroller = this.closest("[data-chat-scroll]");
      if (scroller === this) return new DOMRect(0, 0, 800, viewport);
      const lines = scroller && rows(scroller);
      const index = lines?.indexOf(this) ?? -1;
      return lines && index >= 0 ? new DOMRect(0, height(lines.slice(0, index)) - top, 800, rowHeight(this)) : new DOMRect();
    });

    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant={assistant} mainCache={assistant ? { scope } : undefined} inPage />));
    const scroller = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    expect(shown().map((m) => m.text)).toEqual([question.text, reply.text]);
    return { scroller, earlierReads };
  }

  it.each(["HTTP page", "WebSocket replay"])("keeps the reading row and offset when the %s prepends an overlapping page", async (source) => {
    const assistant = source === "HTTP page";
    const { scroller, earlierReads } = await openCachedTail(assistant);
    expect(scroller.scrollTop).toBe(1120);
    // Also exercise a first upward scroll before the initial pin's scroll event has been dispatched.
    if (assistant) act(() => scroller.dispatchEvent(new Event("scroll")));

    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -60, bubbles: true }));
      scroller.scrollTop -= 60;
      scroller.dispatchEvent(new Event("scroll"));
    });
    const offset = rows(scroller)[0].getBoundingClientRect().top;
    expect(offset).toBe(-1060);
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();
    expect(earlierReads()).toEqual([]);

    await act(async () => {
      if (assistant) hub.release("/items");
      else hub.push({ type: "items", machine_id: MID, session_id: SID, backlog: true, ...hub.truth.latest(2) });
    });
    await settle();

    expect(shown().map((m) => m.text)).toEqual([olderQuestion.text, olderReply.text, question.text, updatedReply.text]);
    expect(scroller.scrollTop).toBe(2660);
    expect(rows(scroller)[1].getBoundingClientRect().top).toBe(offset);
    act(() => scroller.dispatchEvent(new Event("scroll")));
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();
    expect(earlierReads()).toEqual([]);
  });

  it("lands on a kept handoff row when the overlapping page brings it in", async () => {
    history.replaceState({ chatPlace: { end: false, line: `seg:${olderQuestion.id}`, offset: -450 } }, "");
    const { scroller } = await openCachedTail(true);
    await act(async () => hub.release("/items"));
    await settle();

    expect(rows(scroller)[0].textContent).toContain(olderQuestion.text);
    expect(rows(scroller)[0].getBoundingClientRect().top).toBe(-450);
  });
});
