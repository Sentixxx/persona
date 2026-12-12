// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setPairedToken } from "./api";
import { useScope, useScopedCounts } from "./current-assistant";
import { acceptCountsView, type KeptCountsViews } from "./counts-view";
import { countsEpoch, type CountsView } from "./counts-wire";
import { openFirstScreenGate, openFirstScreenGateForRoute } from "./first-screen-gate";
import { useManagerBadges, useOthersWaiting } from "./manager-attention";
import { chooseManager, resetManagerChoice } from "./manager-choice";
import { resetRoster, setRoster, type ManagerList } from "./managers";
import { pagedAgentList } from "./sidebar-api";
import { useCounts } from "./sessions";
import { connect, getState, reset } from "./store";
import type { Interaction, Session } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const view = (n: number): CountsView => ({ epoch: countsEpoch("run"), rev: 1, as_of: 1, build: "test", counts: { agents_needs_you: { n, more: n } } });
const agent = (id: string, manager: string): Session => ({ machine_id: "mac", session_id: id, manager, title: id, cwd: "/work", status: "idle", state: "needs_you", updated_at: "2026-01-01T00:00:00Z" });
const typedAgent = (id: string, counted: boolean): Session => ({ ...agent(id, "assistant"), view: { phase: "needs_you", rank: 10, counted } });
const personaCard = (id: string): Interaction => ({ id, machine_id: "mac", session_id: "chat", manager: "m-two", kind: "question", created_at: "2026-01-01T00:00:00Z" });
const addPersonaWaiting = () => {
  getState().sessions.mac.push({ ...agent("chat", "m-two"), assistant: true, state: "idle" });
  getState().interactions = [personaCard("owner-question")];
};
const roster: ManagerList = { default: "assistant", managers: [
  { id: "assistant", name: "Personal", online: true, counts_view: true, inbox_needs_you: 1 },
  { id: "m-two", name: "Studio", online: true, counts_view: true, inbox_needs_you: 2 },
] };
const views = (): KeptCountsViews => new Map([["assistant", view(7)], ["m-two", view(3)]]);

class Socket {
  static OPEN = 1;
  static last: Socket;
  readyState = Socket.OPEN;
  onmessage?: (event: { data: string }) => void;
  constructor() { Socket.last = this; }
  send() {}
  close() { this.readyState = 3; }
  push(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
}

let host: HTMLDivElement;
let root: Root;
let whole: ReturnType<typeof useCounts>;
let scoped: ReturnType<typeof useScopedCounts>;
let badges: Record<string, number>;
let othersWaiting: boolean;
let paged: boolean;
let hubRoster: ManagerList;
let completeRows: Session[];
let completeReads: string[];
function WholeProbe() {
  whole = useCounts();
  return null;
}
function ScopedProbe() {
  scoped = useScopedCounts();
  return null;
}
function SwitcherProbe() {
  paged = pagedAgentList({ bounded: true, byTodo: false, todosSupported: true, stored: "machine", several: useScope().several, pins: { sessions: [], spaces: [] } });
  badges = useManagerBadges();
  othersWaiting = useOthersWaiting();
  return null;
}
const render = async (probe = <><WholeProbe /><ScopedProbe /><SwitcherProbe /></>) => {
  await act(async () => { root.render(probe); });
};
const seed = () => {
  Object.assign(getState(), {
    features: ["counts_view"], countsViews: views(), loaded: true,
    sessions: { mac: [agent("one", "assistant"), agent("two", "m-two")] }, sessionSummaries: [], interactions: [],
  });
};

beforeEach(() => {
  localStorage.clear();
  credentialOwner();
  hubRoster = roster;
  completeRows = [];
  completeReads = [];
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname.endsWith("/sessions") && url.searchParams.get("summary") === "0" && !url.searchParams.has("session_id")) {
      completeReads.push(url.search);
      return Promise.resolve(Response.json({ sessions: completeRows, remove: [], has_more: false, total: completeRows.length, revision: "catalog" }));
    }
    return Promise.resolve(Response.json(url.pathname.endsWith("/managers") ? hubRoster : {}));
  }));
  resetRoster();
  resetManagerChoice();
  setRoster(roster);
  seed();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  resetRoster();
  resetManagerChoice();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("canonical counts view consumption", () => {
  it("clears counts on a credential change and ignores them on read-only connections", async () => {
    getState().readOnlySession = true;
    await render(<WholeProbe />);
    expect(whole.badge).toBe(2);
    await act(async () => setPairedToken("new-device"));
    expect(getState().countsViews.size).toBe(0);
  });

  it("prefers server counts and keeps single/multi-assistant switching consistent", async () => {
    await render();
    expect(whole.badge).toBe(10); // title, favicon and desktop source: both managers
    expect(scoped.badge).toBe(7); // the default assistant's Overview and shell switch

    await act(async () => chooseManager("m-two"));
    expect(whole.badge).toBe(10);
    expect(scoped.badge).toBe(3);

    await act(async () => chooseManager(null));
    expect(scoped.badge).toBe(7);
  });

  it("keeps a Persona conversation card in the switcher count and avatar waiting dot", async () => {
    setRoster({ ...roster, managers: roster.managers.map((m) => m.id === "m-two" ? { ...m, inbox_needs_you: 0 } : m) });
    getState().countsViews = new Map([["assistant", view(7)], ["m-two", view(0)]]);
    getState().sessions = { mac: [{ ...agent("chat", "m-two"), assistant: true, state: "idle" }] };
    getState().interactions = [personaCard("owner-question")];
    await render();
    expect(badges["m-two"]).toBe(1);
    expect(othersWaiting).toBe(true);
  });

  it("keeps the latest valid view until the manager starts a new epoch", () => {
    const latest = acceptCountsView(views(), "assistant", { ...view(11), rev: 2 });
    expect(acceptCountsView(latest, "assistant", view(5))).toBe(latest);
    expect(acceptCountsView(latest, "assistant", { ...view(-1), rev: 3 })).toBe(latest);
    expect(acceptCountsView(latest, "assistant", null)).toBe(latest);
    const next = acceptCountsView(latest, "assistant", { ...view(0), epoch: "next" });
    expect(next.get("assistant")?.counts.agents_needs_you?.n).toBe(0);
  });

  it("keeps the existing local calculation on an old hub", async () => {
    addPersonaWaiting();
    getState().features = [];
    await render();
    expect(whole.badge).toBe(2);
    expect(scoped.badge).toBe(1);
    expect(badges).toEqual({ assistant: 2, "m-two": 4 });
    await act(async () => chooseManager("m-two"));
    expect(scoped.badge).toBe(1);
    expect(badges["m-two"]).toBe(4);
  });

  it("does not mix a server count with another manager's missing view", async () => {
    getState().countsViews = new Map([["assistant", view(7)]]);
    await render();
    expect(whole.badge).toBe(2); // the whole scope falls back as one number
    expect(scoped.badge).toBe(7); // the default assistant alone has a complete view
    await act(async () => chooseManager("m-two"));
    expect(scoped.badge).toBe(1);
  });

  it("drops a kept view when an online manager explicitly loses the capability", async () => {
    setRoster({ ...roster, managers: roster.managers.map((m) => m.id === "m-two" ? { ...m, counts_view: undefined } : m) });
    expect(getState().countsViews.has("m-two")).toBe(false);
    await render();
    expect(whole.badge).toBe(2);
    await act(async () => chooseManager("m-two"));
    expect(scoped.badge).toBe(1);
    expect(badges["m-two"]).toBe(3);
  });
});

describe("navigation badge catalog reads", () => {
  it("waits for advertised counts past first messages without reading the complete catalog", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("WebSocket", Socket);
    hubRoster = { default: "m-two", managers: [
      { ...roster.managers[1], default: true },
      { ...roster.managers[0], builtin: true, hide: true, hidden: true },
    ] };
    setRoster(hubRoster);
    Object.assign(getState(), { features: [], countsViews: new Map(), sessions: {}, loaded: false });
    openFirstScreenGateForRoute({ name: "persona" });
    try {
      await render(<><WholeProbe /><ScopedProbe /></>);
      await act(async () => {
        connect();
        Socket.last.push({ type: "hello", features: ["sessions_list", "sessions_lookup", "agent_view", "counts_view"] });
        await vi.advanceTimersByTimeAsync(100);
      });
      expect(completeReads).toEqual([]);

      await act(async () => openFirstScreenGate());
      expect(completeReads).toEqual([]);

      await act(async () => {
        Socket.last.push({ type: "counts", manager: "m-two", view: view(7) });
        await vi.advanceTimersByTimeAsync(100);
      });
      expect(scoped).toMatchObject({ badge: 7, quietCounted: false });
      expect(whole.badge).toBe(0);

      await act(async () => {
        Socket.last.push({ type: "counts", manager: "assistant", view: view(0) });
        await vi.advanceTimersByTimeAsync(100);
      });
      expect(whole).toMatchObject({ badge: 7, quietCounted: false });
      expect(completeReads).toEqual([]);
    } finally {
      await act(async () => openFirstScreenGate());
    }
  });

  it("uses a canonical zero badge without reading the complete catalog", async () => {
    hubRoster = { ...roster, managers: roster.managers.slice(0, 1) };
    setRoster(hubRoster);
    Object.assign(getState(), {
      features: ["sessions_list", "counts_view"],
      countsViews: new Map([["assistant", view(0)]]),
      sessionSummaries: [typedAgent("summary", true)],
    });
    await render(<><WholeProbe /><ScopedProbe /></>);
    expect(whole).toMatchObject({ badge: 0, quietCounted: false });
    expect(scoped).toMatchObject({ badge: 0, quietCounted: false });
    expect(completeReads).toEqual([]);
  });

  it("waits for the roster on a hub that advertises counts views", async () => {
    setRoster(null);
    Object.assign(getState(), {
      features: ["sessions_list", "agent_view", "counts_view"],
      countsViews: views(),
    });
    await render(<WholeProbe />);
    expect(completeReads).toEqual([]);
    await act(async () => setRoster(hubRoster));
    expect(whole).toMatchObject({ badge: 10, quietCounted: false });
    expect(completeReads).toEqual([]);
  });

  it("uses the selected assistant's canonical badge when another assistant is missing its view", async () => {
    Object.assign(getState(), {
      features: ["sessions_list", "counts_view"],
      countsViews: new Map([["assistant", view(7)]]),
      sessionSummaries: [typedAgent("summary", true)],
    });
    await render(<ScopedProbe />);
    expect(scoped).toMatchObject({ badge: 7, quietCounted: false });
    expect(completeReads).toEqual([]);
  });

  it.each([
    { scenario: "a paging hub without counts views", features: ["sessions_list"], countsView: true },
    { scenario: "an online manager without counts views", features: ["sessions_list", "counts_view"], countsView: false },
    { scenario: "an offline manager without a kept view", features: ["sessions_list", "counts_view"], countsView: false, online: false },
    { scenario: "a view without the Agents count", features: ["sessions_list", "counts_view"], countsView: true, received: { ...view(0), counts: {} } },
  ])("reads and counts the complete catalog with $scenario", async ({ features, countsView, online = true, received }) => {
    hubRoster = { ...roster, managers: [{ ...roster.managers[0], online, counts_view: countsView }] };
    setRoster(hubRoster);
    const summary = typedAgent("summary", false);
    completeRows = [summary, typedAgent("beyond-first-page", true)];
    Object.assign(getState(), {
      features,
      countsViews: received ? new Map([["assistant", received]]) : new Map(),
      sessionSummaries: [summary],
    });
    await render(<><WholeProbe /><ScopedProbe /></>);
    expect(completeReads).toEqual(["?summary=0&limit=200"]);
    expect(whole).toMatchObject({ badge: 1, quietCounted: false });
    expect(scoped).toMatchObject({ badge: 1, quietCounted: false });
  });
});

describe("assistant switcher badge catalog reads", () => {
  beforeEach(async () => {
    hubRoster = { default: "m-two", managers: [
      { id: "m-two", name: "Studio", online: true, default: true },
      { id: "assistant", name: "Personal", online: true, builtin: true, hide: true, hidden: true },
    ] };
    setRoster(hubRoster);
    completeRows = [typedAgent("waiting", true)];
    Object.assign(getState(), { features: ["sessions_list"], countsViews: new Map(), sessions: {} });
    await act(async () => openFirstScreenGate());
  });

  it("skips the complete catalog when the built-in assistant is hidden", async () => {
    await render(<SwitcherProbe />);
    expect(paged).toBe(true);
    expect(completeReads).toEqual([]);
    expect(badges).toEqual({});
    expect(othersWaiting).toBe(false);
  });

  it("reads the complete catalog and counts badges when the built-in assistant becomes visible", async () => {
    await render(<SwitcherProbe />);
    hubRoster = {
      ...hubRoster,
      managers: hubRoster.managers.map((manager) => manager.builtin ? { ...manager, hidden: undefined, inbox_needs_you: 1 } : manager),
    };
    await act(async () => setRoster(hubRoster));
    expect(paged).toBe(false);
    expect(completeReads).toEqual(["?summary=0&limit=200"]);
    expect(badges).toEqual({ "m-two": 0, assistant: 2 });
    expect(othersWaiting).toBe(true);
  });
});
