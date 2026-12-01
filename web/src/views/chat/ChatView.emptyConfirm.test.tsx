// @vitest-environment jsdom
// Before declaring a settled trailing turn "No response returned", ChatView must force one bounded,
// deduplicated full-page reread (readPage) so in-place completions written at an already-covered seq
// (such as Antigravity PLANNER_RESPONSE RUNNING -> DONE) are recovered instead of flashing empty.
// Degraded partial reads and pushes must keep the page stale and never falsely report empty.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, ItemsPage, Session } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";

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
  TaskDock: () => null,
  TaskQuestions: () => null,
}));

const store = await import("../../lib/store");
const { setToken } = await import("../../lib/api");
const { t } = await import("../../i18n");
const { ChatView } = await import("./ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { loadPages } = await import("../../lib/lazy-page");
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const question: Item = { id: "u#0", seq: 10, role: "user", kind: "text", text: "Summarize the logs", ts: "2026-01-02T03:00:00Z" };
const thinking: Item = { id: "p#thinking", seq: 11, role: "assistant", kind: "thinking", text: "Inspecting logs...", ts: "2026-01-02T03:00:01Z" };
const inPlaceAnswer: Item = { id: "p#text", seq: 11, role: "assistant", kind: "text", text: "All checks are green.", ts: "2026-01-02T03:00:02Z" };

function makeCase(session: Partial<Session>, lines: Item[] = [question, thinking]): SyncCase {
  return {
    name: "empty_confirm",
    description: "",
    chat: { machine_id: MID, session_id: SID, assistant: false },
    devices: ["a"],
    start: {
      hub: {
        history: "h1",
        lines,
        to_seq: lines.at(-1)?.seq ?? 0,
        interactions: [],
        session: { state: "working", status: "working", ...session },
        event_stream: "e1",
        event_seq: 0,
      },
    },
    steps: [],
    end: {},
  };
}

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(new Date("2026-01-02T03:05:00Z"));
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  setToken("tok");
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

const noReply = () => host.textContent?.includes(t("chat-empty-response.no_response")) ?? false;
const retryButton = () => [...host.querySelectorAll("button")].find((b) => b.textContent === t("chat-lines.retry"));

describe("ChatView empty-response confirmation reread and partial protection", () => {
  it("recovers an in-place same-seq reply via one full-page readPage on working -> idle without flashing No response returned", async () => {
    hub = new SyncHub(makeCase({ state: "working", status: "working" }), "a");
    FakeSocket.hub = hub;
    let fullPageCalls = 0;
    let holdConfirm: ((res: Response) => void) | undefined;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/items?") && url.includes("turns=")) {
        fullPageCalls++;
        if (fullPageCalls === 2) {
          return new Promise<Response>((resolve) => {
            holdConfirm = resolve;
          });
        }
      }
      return hub.fetch(input, init);
    });

    store.connect();
    await settle();
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} />));
    await settle(100);
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(fullPageCalls).toBe(1);
    expect(noReply()).toBe(false);

    // Session transitions working -> idle while the in-place seq=11 answer was not pushed over WS.
    const current = store.getSession(MID, SID)!;
    await act(async () => {
      hub.push({ type: "sessions", machine_id: MID, sessions: [{ ...current, state: "idle", status: "done", view: { phase: "done", reason: { kind: "seen" }, rank: 40 } }] });
    });
    await settle(20);

    // While the confirming full-page reread is in flight, "No response returned" must stay suppressed.
    expect(fullPageCalls).toBe(2);
    expect(holdConfirm).toBeDefined();
    expect(noReply()).toBe(false);
    expect(retryButton()).toBeUndefined();

    // Confirming readPage returns the in-place completed seq=11 text alongside seq=11 thinking.
    const page: ItemsPage = { items: [question, thinking, inPlaceAnswer], history: "h1", has_more: false, to_seq: 11 };
    await act(async () => {
      holdConfirm!(new Response(JSON.stringify(page), { status: 200, headers: { "Content-Type": "application/json" } }));
    });
    await settle(100);
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(host.textContent).toContain("All checks are green.");
    expect(noReply()).toBe(false);
    expect(retryButton()).toBeUndefined();
    expect(fullPageCalls).toBe(2);
  });

  it("shows No response returned after one bounded full-page reread confirms genuinely empty output, without looping", async () => {
    hub = new SyncHub(makeCase({ state: "working", status: "working" }), "a");
    FakeSocket.hub = hub;
    let fullPageCalls = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/items?") && url.includes("turns=")) fullPageCalls++;
      return hub.fetch(input, init);
    });

    store.connect();
    await settle();
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} />));
    await settle(100);
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(fullPageCalls).toBe(1);

    const current = store.getSession(MID, SID)!;
    await act(async () => {
      hub.push({ type: "sessions", machine_id: MID, sessions: [{ ...current, state: "idle", status: "idle", view: { phase: "idle", reason: { kind: "seen" }, rank: 40 } }] });
    });
    await settle(100);
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(fullPageCalls).toBe(2);
    expect(noReply()).toBe(true);
    expect(retryButton()).toBeDefined();

    // Advancing timers must not trigger any further confirming full-page rereads.
    await settle(5000);
    expect(fullPageCalls).toBe(2);
  });

  it("keeps empty-response suppressed on partial fallback and recovers once after_seq clears partial", async () => {
    hub = new SyncHub(makeCase({ state: "working", status: "working" }), "a");
    FakeSocket.hub = hub;
    let fullPageCalls = 0;
    let degraded = true;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/items?") && url.includes("after_seq=")) {
        const body: ItemsPage = degraded
          ? { items: [], history: "h1", to_seq: 11, partial: true, fallback: true }
          : { items: [], history: "h1", to_seq: 11 };
        return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (url.includes("/items?") && url.includes("turns=")) {
        fullPageCalls++;
        if (fullPageCalls === 1) return hub.fetch(input, init);
        const body: ItemsPage = degraded
          ? { items: [question, thinking], history: "h2-old", has_more: false, to_seq: 11, partial: true, fallback: true }
          : { items: [question, thinking, inPlaceAnswer], history: "h1", has_more: false, to_seq: 11 };
        return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return hub.fetch(input, init);
    });

    store.connect();
    await settle();
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} />));
    await settle(100);
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(fullPageCalls).toBe(1);

    // Transition to idle while hub degrades the confirming readPage to a partial fallback.
    const current = store.getSession(MID, SID)!;
    await act(async () => {
      hub.push({ type: "sessions", machine_id: MID, sessions: [{ ...current, state: "idle", status: "done", view: { phase: "done", reason: { kind: "seen" }, rank: 40 } }] });
    });
    await settle(100);
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(fullPageCalls).toBe(2);
    expect(noReply()).toBe(false);
    expect(retryButton()).toBeUndefined();
    expect(host.querySelector('[data-testid="chat-not-live"]')).not.toBeNull();

    // Hub recovers: gap-fill after_seq=11 returns empty non-partial (cannot see same-seq update),
    // clearing partial -> ChatView forces one bounded full-page reread and recovers the in-place answer.
    degraded = false;
    await settle(2000);
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(fullPageCalls).toBe(3);
    expect(host.textContent).toContain("All checks are green.");
    expect(noReply()).toBe(false);
    expect(retryButton()).toBeUndefined();
  });

  it("does not run an extra full-page reread on initial mount of an already-idle empty session", async () => {
    hub = new SyncHub(makeCase({ state: "idle", status: "idle" }), "a");
    FakeSocket.hub = hub;
    let fullPageCalls = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/items?") && url.includes("turns=")) fullPageCalls++;
      return hub.fetch(input, init);
    });

    store.connect();
    await settle();
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} />));
    await settle(100);
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(fullPageCalls).toBe(1);
    expect(noReply()).toBe(true);
    expect(retryButton()).toBeDefined();
  });
});
