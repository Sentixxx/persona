// @vitest-environment jsdom
// The To-dos list sent to a set of to-dos by another page (Overview's "N more overdue", lib/todo-only.ts, 2026-12-01):
// just them, under a bar that says how many with Show all; Show all, or leaving the page, brings back the whole list.
// The hub is faked; the data made up.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import type { Todo } from "../lib/todos";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const api = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
vi.mock("../lib/api", async (orig) => ({
  ...(await orig<typeof import("../lib/api")>()),
  api: (path: string, init?: unknown) => api(path, init),
}));

const { getState } = await import("../lib/store");
const { clearOnlyTodos, showOnlyTodos } = await import("../lib/todo-only");
const { navigate } = await import("../lib/router");
const { TodosView } = await import("./Todos");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const stamp = new Date(2026, 10, 1).toISOString();
const todo = (id: string, title: string, due: string): Todo => ({ id, title, due_date: due, created_at: stamp, updated_at: stamp }) as Todo;
const hub = [
  todo("old1", "Expense report", "2026-11-10"),
  todo("old2", "Renew the domain", "2026-11-12"),
  todo("fresh", "Weekly notes", "2099-01-05"),
];
const shown = () => ["Expense report", "Renew the domain", "Weekly notes"].filter((x) => host.textContent?.includes(x));
const render = async () => {
  await act(async () => root.render(<TodosView view="list" />));
  await flush();
};

beforeEach(() => {
  api.mockReset();
  api.mockImplementation(async (path) => (path === "/todos" ? { todos: [...hub] } : path.endsWith("/launchers") ? { launchers: [] } : {}));
  Object.assign(getState() as unknown as Record<string, unknown>, { todos: [...hub], todosLoaded: true, machines: [], sessions: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearOnlyTodos();
});

describe("saved links to another assistant", () => {
  it("keeps the requested calendar range and opens only that assistant's items", async () => {
    const { shownManager } = await import("../lib/manager-choice");
    const original = shownManager();
    api.mockResolvedValueOnce({ todos: [
      { ...hub[0], manager: "home" },
      { ...hub[0], title: "Work report", manager: "work" },
      { ...hub[1], manager: "work" },
    ] });
    await act(async () => root.render(<TodosView manager="work" view="calendar" mode="day" date="2026-11-10" />));
    expect(api).toHaveBeenCalledWith("/todos", expect.objectContaining({ headers: { "X-Persona-Manager": "work" } }));
    expect(shown()).toEqual([]);
    const item = host.querySelector("a")!;
    expect(item.textContent).toBe("Work report");
    expect(item.getAttribute("href")).toBe("/todos?view=calendar&mode=day&date=2026-11-10&id=old1&manager=work");
    expect(shownManager()).toBe(original);
  });

  it("discards a late list from an abandoned manager and never falls back to the shown list", async () => {
    let finish!: (value: unknown) => void;
    api.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    await act(async () => root.render(<TodosView manager="first" />));
    api.mockRejectedValueOnce(new Error("Offline"));
    await act(async () => root.render(<TodosView manager="second" />));
    await act(async () => finish({ todos: hub }));
    expect(host.textContent).toContain(t("todos.load_failed"));
    expect(shown()).toEqual([]);
    expect(api).toHaveBeenCalledTimes(2);
  });
});

describe("the To-dos list sent to a set of to-dos", () => {
  it("shows just them under a bar, and the whole list again after Show all", async () => {
    showOnlyTodos(["old1", "old2"]);
    await render();
    const bar = host.querySelector<HTMLElement>("[data-todos-only]");
    expect(bar?.textContent).toContain(t("todos.only_from_overview", { count: 2 }));
    expect(shown()).toEqual(["Expense report", "Renew the domain"]);

    await act(async () => bar!.querySelector<HTMLButtonElement>("button")!.click());
    await flush();
    expect(host.querySelector("[data-todos-only]")).toBeNull();
    expect(shown()).toEqual(["Expense report", "Renew the domain", "Weekly notes"]);
  });

  it("forgets the set once the page is left, and keeps it while it stays on To-dos", async () => {
    history.replaceState(null, "", "/todos");
    showOnlyTodos(["old1"]);
    await render();
    expect(shown()).toEqual(["Expense report"]);
    // opening one of them is still the To-dos page: the set stays
    act(() => navigate({ name: "todos", id: "old1" }));
    await flush();
    expect(shown()).toEqual(["Expense report"]);
    // another page: gone, and the list is whole when To-dos opens again
    act(() => navigate({ name: "home" }));
    act(() => root.unmount());
    root = createRoot(host);
    await render();
    expect(host.querySelector("[data-todos-only]")).toBeNull();
    expect(shown()).toEqual(["Expense report", "Renew the domain", "Weekly notes"]);
  });
});
