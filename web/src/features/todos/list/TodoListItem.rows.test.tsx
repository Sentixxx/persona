// @vitest-environment jsdom
// The default To-dos list's rows (D-5, as Apple's Reminders): line 1 the tick ring (red while overdue), the title (bold
// only where the row asks for the user) and the flag of high priority; line 2 only the exceptions (a state someone acts
// on in its own color, the due date, red once it has passed), so a to-do nobody has to act on with no date is one line
// and says its state to a screen reader only. Rows sit on the list with a hairline between them, none under a
// section's last. The grouping is one button naming it, its menu the choices. The hub is faked; the data made up.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Todo } from "../../../lib/todos";
import type { Session } from "../../../lib/types";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const api = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: (path: string, init?: unknown) => api(path, init),
}));

const { getState } = await import("../../../lib/store");
const { todoDueText } = await import("../../../lib/todos");
const { TodosView } = await import("../../../views/Todos");
const { initI18n, t } = await import("../../../i18n");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const HOUR = 3_600_000;
const iso = (agoMs: number) => new Date(Date.now() - agoMs).toISOString();
const link = (sid: string) => ({ machine_id: "mac", session_id: sid, linked_at: iso(2 * HOUR) });
const agent = (sid: string): Session =>
  ({ machine_id: "mac", session_id: sid, title: `agent ${sid}`, cwd: "/code/a", status: "working", state: "working", updated_at: iso(HOUR) }) as Session;
const todo = (id: string, title: string, patch: Partial<Todo> = {}): Todo => ({ id, title, created_at: iso(5 * HOUR), updated_at: iso(HOUR), ...patch }) as Todo;

const todos: Todo[] = [
  // the owner's own, nothing on it, no date: one line, in bold (the sidebar's badge counts it)
  todo("errand", "Replace the disk in the home server"),
  // a conversation's task with a date ahead: line 2 is the date alone
  todo("dated", "Renew the passport", { origin: "conv", due_at: new Date(Date.now() + 50 * HOUR).toISOString() }),
  // past its due date, high priority
  todo("late", "Pay the invoice", { origin: "conv", due_at: iso(3 * HOUR), priority: "high" }),
  // its Agent at work: Working, in its color
  todo("busy", "Fix the build", { origin: "conv", agents: [link("w")] }),
];
const seed = (patch: Record<string, unknown>) => Object.assign(getState() as unknown as Record<string, unknown>, patch);
const before = { ...getState() };

beforeEach(async () => {
  await initI18n("en");
  api.mockReset();
  api.mockImplementation(async () => ({}));
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  localStorage.clear();
  seed(before);
  await initI18n("zh-Hans");
});

const render = async (selectedId?: string) => {
  seed({ todos, todosLoaded: true, todosSupported: true, todoBoard: null, sessions: { mac: [agent("w")] }, interactions: [], answered: {} });
  await act(async () => root.render(<TodosView selectedId={selectedId} />));
  await flush();
};
const row = (id: string) => host.querySelector<HTMLElement>(`[data-todo="${id}"]`)!;
const line2 = (id: string) => row(id).querySelector<HTMLElement>("[data-testid=todo-row-line2]")!;
const title = (id: string) => row(id).querySelector<HTMLElement>("[data-testid=todo-title]")!;
const tick = (id: string) => row(id).querySelector<HTMLButtonElement>(`button[aria-label="${t("todos.complete_todo")}"]`)!;
/** The text a sighted user reads: what no `sr-only` element holds (the separators' dots left out). */
const seen = (el: Element): string =>
  [...el.childNodes].map((n) => n.nodeType === Node.TEXT_NODE ? n.textContent : n instanceof Element && !n.classList.contains("sr-only") ? seen(n) : "").join("");

describe("the default list's rows (D-5)", () => {
  it("draws a to-do nobody has to act on, with no date, as its title alone, its state for a screen reader", async () => {
    await render();
    expect(line2("errand").className).toBe("sr-only");
    const status = row("errand").querySelector<HTMLElement>("[data-testid=todo-status-line]")!;
    expect(status.className).toBe("sr-only");
    expect(status.textContent).toContain(t("todos.not_handed"));
    // the badge counts it: its title is bold, the badge's words a screen reader's
    expect(title("errand").className).toContain("font-semibold");
    expect(row("errand").querySelector("[data-testid=todo-owner-mark]")?.className).toBe("sr-only");
  });

  it("says a date alone on line 2, at normal weight, the state still unseen", async () => {
    await render();
    const dated = todos.find((td) => td.id === "dated")!;
    expect(line2("dated").className).not.toContain("sr-only");
    expect(seen(line2("dated"))).toBe(todoDueText(dated));
    expect(line2("dated").querySelector("[data-testid=todo-due]")!.className).not.toContain("text-red");
    expect(row("dated").querySelector<HTMLElement>("[data-testid=todo-status-line]")!.className).toBe("sr-only");
    expect(title("dated").className).toContain("font-normal");
    expect(tick("dated").className).toContain("border-line-strong");
    expect(tick("dated").className).not.toContain("border-red");
  });

  it("marks an overdue to-do by a red ring and a red date, the words a screen reader's", async () => {
    await render();
    const late = todos.find((td) => td.id === "late")!;
    const due = line2("late").querySelector<HTMLElement>("[data-testid=todo-due]")!;
    expect(due.className).toContain("text-red");
    expect(due.dataset.overdue).toBe("true");
    expect(seen(due)).toBe(todoDueText(late));
    expect(due.querySelector(".sr-only")?.textContent).toBe(t("todos.was_due", { when: todoDueText(late)! }));
    expect(tick("late").className).toContain("border-red");
    expect(tick("late").dataset.overdue).toBe("true");
    // no calendar mark and no "Was due" in sight: the red date says it
    expect(seen(line2("late"))).not.toContain(t("todos.was_due", { when: "" }).trim());
    expect(line2("late").querySelector("svg")).toBeNull();
  });

  it("puts the flag of high priority at the end of line 1", async () => {
    await render();
    const flag = row("late").querySelector<HTMLElement>("[data-testid=todo-priority-high]")!;
    expect(flag.getAttribute("aria-label")).toBe(t("todos.priority_high"));
    expect(flag.className).toContain("text-orange");
    expect(flag.closest("[data-testid=todo-row-line2]")).toBeNull();
    expect(title("late").parentElement!.lastElementChild!.contains(flag)).toBe(true);
    expect(row("busy").querySelector("[data-testid=todo-priority-high]")).toBeNull();
  });

  it("says a state someone acts on in its own color, its Agents for a screen reader", async () => {
    await render();
    const status = row("busy").querySelector<HTMLElement>("[data-testid=todo-status-line]")!;
    expect(status.className).not.toContain("sr-only");
    const word = status.querySelector<HTMLElement>("[data-testid=todo-status]")!;
    expect(word.className).toContain("text-orange");
    expect(seen(status)).toBe(word.textContent);
    expect(status.textContent).toContain(t("todos.agent_count", { count: 1 }));
    expect(title("busy").className).toContain("font-normal");
  });

  it("sits rows on the list: a hairline under each but a section's last, the selected one tinted", async () => {
    await render("busy");
    expect(row("busy").className).toContain("bg-accent/10");
    expect(row("busy").lastElementChild!.className).toContain("border-transparent");
    expect(row("errand").className).toContain("hover:bg-hover");
    expect(row("errand").lastElementChild!.className).toContain("border-line");
    // the section's rows hide the last hairline with one selector (so a reorder redraws no row): it finds the last body
    for (const section of host.querySelectorAll<HTMLElement>("[data-testid=todo-section]")) {
      const rows = section.querySelector<HTMLElement>("[data-testid=todo-triage-row]")!.parentElement!;
      expect(rows.className).toContain("[&>:last-child>[data-todo]:last-child>:last-child]:border-transparent");
      const last = [...rows.querySelectorAll<HTMLElement>("[data-todo]")].at(-1)!;
      expect([...rows.querySelectorAll(":scope > :last-child > [data-todo]:last-child > :last-child")]).toEqual([last.lastElementChild]);
    }
  });
});

describe("the default list's grouping (D-5)", () => {
  it("is one button naming the grouping, its menu the choices, picked as before", async () => {
    await render();
    const trigger = host.querySelector<HTMLButtonElement>("[data-testid=todos-grouping-trigger]")!;
    expect([...host.querySelectorAll("[role=radio]")].map((r) => r.textContent)).not.toContain(t("todos.grouping_status"));
    expect(host.querySelector("[data-testid=todos-grouping-label]")?.textContent).toBe(t("todos.grouping_status"));
    expect(trigger.getAttribute("aria-haspopup")).toBe("menu");
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    await act(async () => trigger.click());
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    const items = () => [...document.querySelectorAll<HTMLElement>("[role=menuitemradio]")];
    expect(items().map((b) => [b.textContent?.trim(), b.getAttribute("aria-checked")])).toEqual([
      [t("todos.grouping_status"), "true"],
      [t("todos.grouping_folder"), "false"],
    ]);
    await act(async () => items()[1].click());
    expect(items()).toHaveLength(0);
    expect(localStorage.getItem("persona.todos.grouping")).toBe("folder");
    expect(host.querySelector<HTMLElement>("[data-testid=todos-grouping-menu]")?.dataset.grouping).toBe("folder");
    expect(host.querySelector("[data-testid=todos-grouping-label]")?.textContent).toBe(t("todos.grouping_folder"));
    expect(host.querySelector("[data-testid=todo-group]")).not.toBeNull();
    expect(host.querySelector("[data-testid=todo-section]")).toBeNull();
  });
});
