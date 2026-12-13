// @vitest-environment jsdom
// The classic to-do page (todos_v2 off) after Apple Reminders (D-6): a completion ring left of the title that closes and
// reopens it through the list's own request, with Undo; under the title only when it was made, its state only when it
// is not the plain "Not started"; empty sections as one row of "+" chips under the notes instead of headed boxes of
// explanation (the explanation in the chip's tip), each opening what that section's add button or the section itself
// opened; a section with something in it drawn as before. The hub is faked; the data made up.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Todo, TodoDecision } from "../../../lib/todos";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const api = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: (path: string, init?: unknown) => api(path, init),
}));

const { t } = await import("../../../i18n");
const { getState } = await import("../../../lib/store");
const { TodosView } = await import("../../../views/Todos");
const { Toasts } = await import("../../../ui/atoms");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const click = async (el: Element | undefined | null) => {
  expect(el, "element").toBeTruthy();
  await act(async () => (el as HTMLElement).click());
  await flush();
};
const $ = <T extends Element = HTMLElement>(selector: string) => document.querySelector<T>(selector);
const writes = () =>
  api.mock.calls.filter(([, init]) => (init as { method?: string } | undefined)?.method === "PATCH").map(([path, init]) => [path, (init as { json?: unknown }).json]);
const chips = () => [...document.querySelectorAll<HTMLButtonElement>("[data-testid=todo-detail-add-chips] button")].map((b) => b.dataset.testid);
const tip = (chip: HTMLElement | null) => document.getElementById(chip!.getAttribute("aria-describedby")!)?.textContent;

const iso = (agoMs: number) => new Date(Date.now() - agoMs).toISOString();
const decision: TodoDecision = {
  id: "d1", todo_id: "t2", question: "Which drive?", choice: "The larger one", reason: "", source: "manual",
  source_machine: "", source_session: "", source_message: "", supersedes_id: "", superseded_by: "", created_at: iso(60_000),
};
let hub: Todo[] = [];
const seed = (patch: Record<string, unknown>) => Object.assign(getState() as unknown as Record<string, unknown>, patch);
const before = { ...getState() };
const open = async (id: string) => {
  await act(async () => root.render(<><TodosView selectedId={id} /><Toasts /></>));
  await flush();
};

beforeEach(() => {
  hub = [
    { id: "t1", title: "Renew the passport", created_at: iso(7_200_000), updated_at: iso(3_600_000), agents: [] },
    { id: "t2", title: "Back up the photos", created_at: iso(7_200_000), updated_at: iso(3_600_000), agents: [],
      thread: { channel: "feishu", chat_id: "oc_test", thread_id: "omt_test", title: "Backups" } },
  ];
  api.mockReset();
  api.mockImplementation(async (path, init) => {
    const request = init as { method?: string; json?: { done?: boolean } } | undefined;
    const own = /^\/todos\/(t\d)$/.exec(path);
    if (own && request?.method === "PATCH") {
      const i = hub.findIndex((td) => td.id === own[1]);
      hub[i] = { ...hub[i], done_at: request.json?.done ? new Date().toISOString() : null };
      return { todo: hub[i] };
    }
    if (path === "/todos" && !request?.method) return { todos: [...hub] };
    const decisions = /^\/todos\/(t\d)\/decisions/.exec(path);
    if (decisions) return { decisions: decisions[1] === "t2" ? [decision] : [] };
    return path.endsWith("/launchers") ? { launchers: [] } : {};
  });
  seed({ todos: [...hub], todosLoaded: true, machines: [], sessions: {}, features: ["todo_threads"] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  seed(before);
  vi.restoreAllMocks();
});

describe("the classic to-do page", () => {
  it("keeps a missing session with an open task but moves it to history on completion", async () => {
    const agent = { machine_id: "computer", session_id: "worker", title: "Report review", linked_at: iso(3600000) };
    hub[0].agents = [agent];
    hub[1].agents = [agent];
    hub[1].done_at = iso(60000);
    await open("t1");
    expect($("[data-testid=todo-agent-title]")?.textContent).toBe(agent.title);
    expect($("[data-testid=todo-current-agents]")?.textContent).not.toContain(t("todos.ended"));
    await open("t2");
    expect($("[data-testid=todo-agent-card]")).toBeNull();
    expect($("[data-testid=todo-current-agents] button[aria-expanded]")?.getAttribute("aria-expanded")).toBe("true");
    expect($("[data-testid=todo-current-agents]")?.textContent).toContain(agent.title);
    expect($("[data-testid=todo-current-agents]")?.textContent).toContain(t("todos.ended"));
    await click($("[data-testid=todo-current-agents] button[aria-expanded]"));
    expect($("[data-testid=todo-current-agents]")?.textContent).not.toContain(agent.title);
    await open("t1");
    await open("t2");
    expect($("[data-testid=todo-current-agents]")?.textContent).toContain(agent.title);
    expect(writes()).toEqual([]);
  });

  it("completes it from the ring left of its title through the list's request, with Undo, and reopens it the same way", async () => {
    await open("t1");
    const ring = () => $<HTMLButtonElement>("[data-testid=todo-detail-done]");
    expect(ring()?.getAttribute("aria-label")).toBe(t("todos.complete"));
    await click(ring());
    expect(writes()).toEqual([["/todos/t1", { done: true }]]);
    expect(getState().todos.find((td) => td.id === "t1")?.done_at).toBeTruthy();
    expect(document.body.textContent).toContain(t("todos.completed"));
    expect(ring()?.getAttribute("aria-label")).toBe(t("todos.reopen_todo"));
    const undo = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent === t("lib-agents.undo")).pop();
    await click(undo);
    expect(writes()).toEqual([["/todos/t1", { done: true }], ["/todos/t1", { done: false }]]);
    expect(getState().todos.find((td) => td.id === "t1")?.done_at).toBeNull();
    expect(ring()?.getAttribute("aria-label")).toBe(t("todos.complete"));
  });

  it("says under the title only when it was made while it is not started", async () => {
    await open("t1");
    const meta = $("[data-testid=todo-detail-meta]")!;
    expect($("[data-testid=todo-detail-status]")).toBeNull();
    expect(meta.textContent).not.toContain(t("todos.agent_count", { count: 0 }));
    expect(meta.textContent).toContain(t("todos.created_at", { time: "" }).trim());
  });

  it("draws no Agents section without one: its chip hands it to an agent while open, and once done opens the section saying why not", async () => {
    await open("t1");
    expect($("[data-testid=todo-current-agents]")).toBeNull();
    const chip = () => $<HTMLButtonElement>("[data-testid=todo-add-chip-agent]");
    expect(chip()?.textContent).toBe(t("todos.detail_chip_agent"));
    expect(tip(chip())).toBe(t("todos.no_agents"));
    await click(chip());
    await vi.waitFor(() => expect($("[role=dialog]")).toBeTruthy());
    await act(async () => $("[role=dialog]")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    await flush();

    await click($("[data-testid=todo-detail-done]"));
    expect(tip(chip())).toBe(t("todos.no_agents_done"));
    await click(chip());
    expect(chip()).toBeNull();
    expect($("[data-testid=todo-current-agents]")?.textContent).toContain(t("todos.no_agents_done"));
  });

  it("puts its empty sections in one row of \"+\" chips with their explanations as tips, and draws one with content as before", async () => {
    await open("t1");
    expect($("[data-testid=todo-thread]")).toBeNull();
    expect($("[data-testid=todo-decisions]")).toBeNull();
    expect($("[data-workspace-naming]")).toBeNull();
    expect(tip($("[data-testid=todo-add-chip-topic]"))).toBe(t("todos.thread_empty"));
    expect(tip($("[data-testid=todo-add-chip-decision]"))).toBe(t("todos.decisions_empty"));
    expect(tip($("[data-testid=todo-add-chip-naming]"))).toBe(t("workspace-naming.scope"));
    // in the row's order in the markup (and so the tab order), whichever section answered first: the sources' list is
    // a lazy chunk, so it answers last here
    await vi.waitFor(() => expect($("[data-testid=todo-add-chip-source]")).toBeTruthy());
    expect(chips()).toEqual(["todo-add-chip-source", "todo-add-chip-topic", "todo-add-chip-decision", "todo-add-chip-agent", "todo-add-chip-naming"]);

    // the decision chip is Add decision: its dialog
    await click($("[data-testid=todo-add-chip-decision]"));
    expect($("[role=dialog]")?.querySelector("#decision-question")).toBeTruthy();

    // a to-do with a topic and a decision draws both sections as before, and keeps only the empty ones as chips
    await open("t2");
    expect($("[data-testid=todo-thread]")?.textContent).toContain("Backups");
    expect($("[data-testid=todo-decisions]")?.textContent).toContain("Which drive?");
    expect($("[data-testid=todo-decisions]")?.textContent).toContain(t("todos.decisions_section", { count: 1 }));
    expect(chips()).not.toContain("todo-add-chip-topic");
    expect(chips()).not.toContain("todo-add-chip-decision");
    expect(chips()).toContain("todo-add-chip-naming");
  });

  it("opens the topic section from its chip, as it read before", async () => {
    await open("t1");
    await click($("[data-testid=todo-add-chip-topic]"));
    expect($("[data-testid=todo-add-chip-topic]")).toBeNull();
    expect($("[data-testid=todo-thread]")?.textContent).toContain(t("todos.thread_empty"));
  });
});
