// @vitest-environment jsdom
// Ticking a to-do on the calendar (#18857): its tick is the list's completion, not a request of its own: the hub's
// PATCH with `done`, at once, with Undo in the toast, which opens it again. The hub is faked; the data made up.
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
const { dayKey } = await import("../lib/todo-calendar");
const { TodosView } = await import("./Todos");
const { Toasts } = await import("../ui/atoms");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const click = async (el: Element | undefined | null) => {
  expect(el, "element").toBeTruthy();
  await act(async () => (el as HTMLElement).click());
  await flush();
};
const writes = () =>
  api.mock.calls.filter(([, init]) => (init as { method?: string } | undefined)?.method === "PATCH").map(([path, init]) => [path, (init as { json?: unknown }).json]);
const tick = (id: string) => document.querySelector<HTMLElement>(`[data-testid="todo-calendar-tick"][data-todo-id="${id}"]`);

const today = new Date();
const stamp = new Date(today.getFullYear(), today.getMonth(), today.getDate(), 0, 5).toISOString();
let hub: Todo[] = [];
const seed = (patch: Record<string, unknown>) => Object.assign(getState() as unknown as Record<string, unknown>, patch);
const before = { ...getState() };

beforeEach(async () => {
  hub = [{ id: "t1", title: "Send the invitations", due_date: dayKey(today.getTime()), created_at: stamp, updated_at: stamp }];
  api.mockReset();
  api.mockImplementation(async (path, init) => {
    const request = init as { method?: string; json?: { done: boolean } } | undefined;
    if (path === "/todos/t1" && request?.method === "PATCH") {
      hub[0] = { ...hub[0], done_at: request.json?.done ? new Date().toISOString() : null };
      return { todo: hub[0] };
    }
    if (path === "/todos" && !request?.method) return { todos: [...hub] };
    return path.endsWith("/launchers") ? { launchers: [] } : {};
  });
  localStorage.setItem("persona.todos.calendar.showDone", "1");
  seed({ todos: [...hub], todosLoaded: true, machines: [], sessions: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root.render(<><TodosView view="calendar" mode="day" date={dayKey(today.getTime())} /><Toasts /></>));
  await flush();
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  localStorage.removeItem("persona.todos.calendar.showDone");
  seed(before);
  vi.restoreAllMocks();
});

describe("ticking a to-do on the calendar", () => {
  it("completes it through the list's own request, with Undo in the toast", async () => {
    expect(tick("t1")?.getAttribute("aria-checked")).toBe("false");
    await click(tick("t1"));
    expect(writes()).toEqual([["/todos/t1", { done: true }]]);
    expect(getState().todos[0].done_at).toBeTruthy();
    expect(document.body.textContent).toContain(t("todos.completed"));
    expect(tick("t1")?.getAttribute("aria-checked")).toBe("true");
    // the calendar stays: nothing opened beside it
    expect(document.querySelector('[data-testid="todo-calendar-detail"]')).toBeNull();
    const undo = [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent === t("lib-agents.undo")).pop();
    await click(undo);
    expect(writes()).toEqual([["/todos/t1", { done: true }], ["/todos/t1", { done: false }]]);
    expect(getState().todos[0].done_at).toBeNull();
    expect(tick("t1")?.getAttribute("aria-checked")).toBe("false");
  });
});
