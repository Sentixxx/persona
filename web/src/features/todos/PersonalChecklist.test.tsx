// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { PersonalChecklist } from "./PersonalChecklist";

const backend = vi.hoisted(() => ({
  list: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  file: vi.fn(),
  projects: vi.fn(),
}));

vi.mock("../../core/module-host", async (original) => ({ ...await original<object>(), moduleOn: () => true }));
vi.mock("../../lib/api", async (original) => ({ ...await original<object>(), api: backend.list }));
vi.mock("../../lib/todos", async (original) => ({
  ...await original<object>(),
  createTodo: backend.create,
  updateTodo: backend.update,
}));
vi.mock("../../lib/projects", async (original) => ({
  ...await original<object>(),
  listProjects: backend.projects,
  filePersonalTodoInProject: backend.file,
}));
vi.mock("../../lib/store", async (original) => ({
  ...await original<object>(),
  refreshTodos: vi.fn(),
}));

const open = { id: "todo_1", title: "Pick up keys", item_type: "personal", due_group: "today",
  due_date: "2026-12-12", created_at: "2026-12-01", updated_at: "2026-12-02" };
const closed = { ...open, id: "todo_2", title: "Return books", done_at: "2026-12-02" };
const work = { ...open, id: "todo_3", title: "Release", item_type: "task" };

let host: HTMLDivElement;
let root: ReturnType<typeof createRoot>;

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  backend.list.mockResolvedValue({ todos: [open, closed, work] });
  await act(async () => root.render(<PersonalChecklist />));
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.resetAllMocks();
});

function button(text: string): HTMLButtonElement {
  const hit = [...document.querySelectorAll("button")].find((candidate) => candidate.textContent?.trim() === text);
  if (!hit) throw new Error(`Missing button ${text}`);
  return hit;
}

it("uses the personal list, displays due groups, and folds completed items", () => {
  expect(backend.list).toHaveBeenCalledWith("/todos", expect.objectContaining({ query: { item_type: "personal" } }));
  expect(host.textContent).toContain("Pick up keys");
  expect(host.textContent).toContain("Today");
  expect(host.querySelector("time")?.dateTime).toBe("2026-12-12");
  expect(host.textContent).not.toContain("Release");
  expect(host.querySelector("details")?.open).toBe(false);
  expect(host.querySelector("details")?.textContent).toContain("Return books");
});

it("quick-adds a personal item and completes it", async () => {
  const added = { ...open, id: "todo_4", title: "Water plants", due_date: undefined, due_group: "none" };
  backend.create.mockResolvedValue(added);
  backend.list.mockResolvedValueOnce({ todos: [added, open, closed] });
  const input = host.querySelector<HTMLInputElement>('input[aria-label="Add a checklist item"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Water plants");
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => host.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
  expect(backend.create).toHaveBeenCalledWith("Water plants", undefined, undefined, { plan: { item_type: "personal" } });
  expect(input.value).toBe("");
  const completed = { ...added, done_at: "2026-12-03" };
  backend.update.mockResolvedValue(completed);
  backend.list.mockResolvedValueOnce({ todos: [completed, open, closed] });
  await act(async () => host.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());
  expect(backend.update).toHaveBeenCalledWith(added.id, { done: true }, expect.any(String));
  expect(host.querySelector("details")?.textContent).toContain("Water plants");
});

it("files the existing item and removes it from Personal after receipt", async () => {
  backend.projects.mockResolvedValue([{ id: "planning", name: "Planning", status: "active" }]);
  await act(async () => button("File in project").click());
  backend.file.mockResolvedValue(undefined);
  backend.list.mockResolvedValueOnce({ todos: [closed] });
  await act(async () => button("Planning").click());
  expect(backend.file).toHaveBeenCalledWith("planning", open.id, expect.any(Object));
  expect(host.textContent).not.toContain("Pick up keys");
});
